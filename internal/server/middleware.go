package server

import (
	"bufio"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/view"
)

const (
	maxJSONBodyBytes = 256 * 1024 // 256 KB default body cap
	maxFormBodyBytes = 256 * 1024
	gzipMinBytes     = 1024 // gzip responses > 1 KB for compressible content types
)

var gzipWriterPool = sync.Pool{
	New: func() any {
		gz, _ := gzip.NewWriterLevel(io.Discard, gzip.DefaultCompression)
		return gz
	},
}

type requestIDCtxKey struct{}
type routeLabelCtxKey struct{}

type routeLabelHolder struct {
	label string
}

// WithRequestID attaches requestID to ctx.
func withRequestID(ctx context.Context, requestID string) context.Context {
	return context.WithValue(ctx, requestIDCtxKey{}, requestID)
}

// RequestIDFromContext returns the request ID stored in ctx, or "".
func RequestIDFromContext(ctx context.Context) string {
	v, _ := ctx.Value(requestIDCtxKey{}).(string)
	return v
}

func withRouteLabelHolder(ctx context.Context) (context.Context, *routeLabelHolder) {
	h := &routeLabelHolder{}
	return context.WithValue(ctx, routeLabelCtxKey{}, h), h
}

func setRouteLabel(ctx context.Context, label string) {
	if h, ok := ctx.Value(routeLabelCtxKey{}).(*routeLabelHolder); ok && h != nil {
		h.label = label
	}
}

type statusRecorder struct {
	http.ResponseWriter
	status      int
	bytes       int
	wroteHeader bool
}

func (sr *statusRecorder) WriteHeader(code int) {
	if sr.wroteHeader {
		return
	}
	sr.status = code
	sr.wroteHeader = true
	sr.ResponseWriter.WriteHeader(code)
}

func (sr *statusRecorder) Write(p []byte) (int, error) {
	if !sr.wroteHeader {
		sr.WriteHeader(http.StatusOK)
	}
	n, err := sr.ResponseWriter.Write(p)
	sr.bytes += n
	return n, err
}

func (sr *statusRecorder) Flush() {
	if f, ok := sr.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

func (sr *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	if h, ok := sr.ResponseWriter.(http.Hijacker); ok {
		return h.Hijack()
	}
	return nil, nil, errors.New("response writer does not implement http.Hijacker")
}

func (sr *statusRecorder) Unwrap() http.ResponseWriter {
	return sr.ResponseWriter
}

type gzipResponseWriter struct {
	w           http.ResponseWriter
	req         *http.Request
	status      int
	wroteHeader bool
	decided     bool
	compress    bool
	buf         bytes.Buffer
	gw          *gzip.Writer
}

func newGzipResponseWriter(w http.ResponseWriter, r *http.Request) *gzipResponseWriter {
	return &gzipResponseWriter{
		w:      w,
		req:    r,
		status: http.StatusOK,
	}
}

func (g *gzipResponseWriter) Header() http.Header {
	return g.w.Header()
}

func (g *gzipResponseWriter) WriteHeader(code int) {
	if g.wroteHeader {
		return
	}
	g.status = code
	g.wroteHeader = true
}

func (g *gzipResponseWriter) Write(p []byte) (int, error) {
	if !g.wroteHeader {
		g.WriteHeader(http.StatusOK)
	}
	if g.decided {
		if g.compress {
			return g.gw.Write(p)
		}
		return g.w.Write(p)
	}

	g.buf.Write(p)
	if g.buf.Len() <= gzipMinBytes {
		return len(p), nil
	}

	g.decide(false)
	return len(p), nil
}

func (g *gzipResponseWriter) decide(eof bool) {
	if g.decided {
		return
	}
	g.decided = true

	shouldCompress := g.shouldGzip(eof)
	if !shouldCompress {
		g.compress = false
		g.w.WriteHeader(g.status)
		if g.buf.Len() > 0 {
			// #nosec G705 -- flushes bytes already produced by the wrapped handler; no request input concatenated
			_, _ = g.w.Write(g.buf.Bytes())
			g.buf.Reset()
		}
		return
	}

	g.compress = true
	g.w.Header().Set("Content-Encoding", "gzip")
	g.w.Header().Add("Vary", "Accept-Encoding")
	g.w.Header().Del("Content-Length")
	if etag := g.w.Header().Get("ETag"); etag != "" && !strings.HasPrefix(etag, "W/") {
		g.w.Header().Set("ETag", "W/"+etag)
	}
	g.w.WriteHeader(g.status)
	gw := gzipWriterPool.Get().(*gzip.Writer)
	gw.Reset(g.w)
	g.gw = gw
	if g.buf.Len() > 0 {
		_, _ = g.gw.Write(g.buf.Bytes())
		g.buf.Reset()
	}
}

func (g *gzipResponseWriter) shouldGzip(eof bool) bool {
	if g.status == http.StatusNoContent || g.status == http.StatusNotModified || g.status < 200 {
		return false
	}
	if g.w.Header().Get("Content-Encoding") != "" {
		return false
	}
	if g.req.Header.Get("Range") != "" {
		return false
	}
	if !acceptsGzip(g.req.Header.Get("Accept-Encoding")) {
		return false
	}
	if eof && g.buf.Len() <= gzipMinBytes {
		return false
	}
	return isGzipContentType(g.w.Header().Get("Content-Type"))
}

func (g *gzipResponseWriter) Close() {
	if !g.wroteHeader && g.buf.Len() == 0 {
		return
	}
	if !g.decided {
		g.decide(true)
	}
	if g.gw != nil {
		if g.compress {
			_ = g.gw.Close()
		}
		g.gw.Reset(io.Discard)
		gzipWriterPool.Put(g.gw)
		g.gw = nil
	}
}

func (g *gzipResponseWriter) Unwrap() http.ResponseWriter {
	return g.w
}

func (g *gzipResponseWriter) Flush() {
	if !g.decided {
		g.decide(false)
	}
	if g.compress && g.gw != nil {
		_ = g.gw.Flush()
	}
	if f, ok := g.w.(http.Flusher); ok {
		f.Flush()
	}
}

func acceptsGzip(header string) bool {
	for _, part := range strings.Split(header, ",") {
		enc := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
		if strings.EqualFold(enc, "gzip") {
			return true
		}
	}
	return false
}

func isGzipContentType(ct string) bool {
	media := strings.ToLower(strings.TrimSpace(strings.SplitN(ct, ";", 2)[0]))
	switch media {
	case "text/html",
		"text/css",
		"application/javascript",
		"text/javascript",
		"application/json",
		"application/problem+json",
		"image/svg+xml",
		"text/plain",
		"text/markdown":
		return true
	default:
		return false
	}
}

func isPublicRoutePath(p string) bool {
	return strings.HasPrefix(p, "/pub/") || strings.HasPrefix(p, "/s/")
}

func (s *Server) withMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()

		// Apply security headers globally so 404s, 405s, error responses, and HTML fragments are always covered.
		view.WriteSecurityHeaders(w, isPublicRoutePath(r.URL.Path), s.deps.Config.Dev)

		reqID := ""
		if s.isTrustedProxyPeer(r) {
			if candidate := strings.TrimSpace(r.Header.Get("X-Request-Id")); ids.IsValid(candidate) {
				reqID = candidate
			}
		}
		if reqID == "" {
			reqID = ids.NewRequestID()
		}

		ctx := withRequestID(r.Context(), reqID)
		ctx, labelHolder := withRouteLabelHolder(ctx)
		r = r.WithContext(ctx)
		w.Header().Set("X-Request-Id", reqID)

		rec := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
		isWSUpgrade := strings.EqualFold(r.Header.Get("Upgrade"), "websocket")
		var gzw *gzipResponseWriter
		var targetW http.ResponseWriter = rec
		if !isWSUpgrade {
			gzw = newGzipResponseWriter(rec, r)
			targetW = gzw
		}

		defer func() {
			if recovered := recover(); recovered != nil {
				if gzw != nil {
					gzw.buf.Reset()
					gzw.decided = true
					gzw.compress = false
				}
				s.logger.Error("http handler panic",
					"request_id", reqID,
					"method", r.Method,
					"route", routeOrFallback(labelHolder.label, r.URL.Path),
					"panic", fmt.Sprintf("%v", recovered),
				)
				if !rec.wroteHeader {
					view.WriteSecurityHeaders(rec, false, s.deps.Config.Dev)
					if wantsJSON(r) {
						writeProblem(rec, r, http.StatusInternalServerError, "internal", "Internal Server Error", "An unexpected error occurred.", true, nil)
					} else {
						s.renderErrorPage(rec, http.StatusInternalServerError, "Internal Server Error", "An unexpected error occurred.")
					}
				}
			}

			if gzw != nil {
				gzw.Close()
			}

			dur := time.Since(start)
			routeLabel := routeOrFallback(labelHolder.label, r.URL.Path)
			s.metrics.IncCounterWithLabels("metis_http_requests_total", metrics.Labels{
				"method": r.Method,
				"route":  routeLabel,
				"status": strconv.Itoa(rec.status),
			})
			s.metrics.ObserveHistogramWithLabels("metis_http_request_duration_seconds", metrics.Labels{
				"method": r.Method,
				"route":  routeLabel,
			}, dur.Seconds())

			var userID, wsID string
			if p, ok := auth.PrincipalFromContext(r.Context()); ok {
				userID = p.UserID
				wsID = p.WorkspaceID
			}

			level := slog.LevelInfo
			if r.URL.Path == "/healthz" || r.URL.Path == "/readyz" {
				level = slog.LevelDebug
			} else if rec.status >= 500 {
				level = slog.LevelError
			}

			traceID := reqID
			if s.isTrustedProxyPeer(r) {
				if tid := strings.TrimSpace(r.Header.Get("X-Trace-Id")); len(tid) >= 8 && len(tid) <= 64 {
					traceID = tid
				}
			}

			// Never log raw query strings, cookies, tokens, passwords, or request bodies.
			s.logger.Log(r.Context(), level, "http request",
				"request_id", reqID,
				"trace_id", traceID,
				"route", routeLabel,
				"method", r.Method,
				"status", rec.status,
				"duration_ms", dur.Milliseconds(),
				"bytes", rec.bytes,
				"workspace_id", wsID,
				"user_id", userID,
			)
		}()

		// Apply 256 KB cap on JSON payloads before dispatching (3 MiB for CSV JSON import).
		if isJSONRequest(r) && r.Body != nil {
			limit := int64(maxJSONBodyBytes)
			if r.URL.Path == "/api/v1/collections/import-csv" {
				limit = 3 << 20
			}
			r.Body = http.MaxBytesReader(gzw, r.Body, limit)
		}

		next.ServeHTTP(targetW, r)
	})
}

func isJSONRequest(r *http.Request) bool {
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.HasPrefix(ct, "application/json") {
		return true
	}
	return strings.HasPrefix(r.URL.Path, "/api/") && r.Method != http.MethodGet && r.Method != http.MethodHead && !strings.HasPrefix(ct, "multipart/form-data")
}

func routeOrFallback(matched, rawPath string) string {
	if matched != "" {
		return matched
	}
	if strings.HasPrefix(rawPath, "/static/") {
		return "/static/*"
	}
	if strings.HasPrefix(rawPath, "/plugins/") {
		return "/plugins/*"
	}
	return "not_found"
}

// readLimitedForm parses an HTML form body capped at maxFormBodyBytes.
// Returns false and writes an error response if the body is too large or malformed.
func (s *Server) parseLimitedForm(w http.ResponseWriter, r *http.Request) bool {
	if r.Body != nil {
		r.Body = http.MaxBytesReader(w, r.Body, maxFormBodyBytes)
	}
	if err := r.ParseForm(); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			s.writeErrorResponse(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", "Request body exceeds the maximum allowed size.", false)
			return false
		}
		s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Malformed form submission.", false)
		return false
	}
	return true
}

// readLimitedJSON reads a JSON body up to maxJSONBodyBytes and writes 413 on overflow.
func (s *Server) readLimitedJSON(w http.ResponseWriter, r *http.Request) ([]byte, bool) {
	if r.Body == nil {
		return nil, true
	}
	if ct := strings.TrimSpace(r.Header.Get("Content-Type")); ct != "" && r.ContentLength != 0 {
		low := strings.ToLower(ct)
		if !strings.HasPrefix(low, "application/json") && !strings.HasPrefix(low, "application/problem+json") {
			writeProblem(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Unsupported Media Type", "Content-Type must be application/json.", false, nil)
			return nil, false
		}
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBodyBytes)
	data, err := io.ReadAll(r.Body)
	if err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", "Request body exceeds 256 KB limit.", false, nil)
			return nil, false
		}
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Failed to read request body.", false, nil)
		return nil, false
	}
	return data, true
}
