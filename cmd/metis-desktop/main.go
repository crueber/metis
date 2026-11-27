package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/config"
)

var (
	version = "0.1.0-dev"
	commit  = "unknown"
)

const maxWailsRedirectHops = 5

func resolveDataDir(getenv func(string) string, userConfigDir func() (string, error)) (string, error) {
	if getenv != nil {
		if dir := getenv("METIS_DATA_DIR"); dir != "" {
			return dir, nil
		}
	}
	base, err := userConfigDir()
	if err != nil {
		return "", fmt.Errorf("resolve user config dir: %w", err)
	}
	return filepath.Join(base, "Metis"), nil
}

func newDesktopStandaloneApp(ctx context.Context, dataDir, buildVersion, buildCommit string) (*app.App, error) {
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeStandalone
	cfg.DataDir = dataDir
	cfg.DBURL = filepath.Join(dataDir, "metis.db")
	cfg.Mailer = "noop"
	return app.NewStandaloneApp(ctx, cfg, app.Options{
		Build:  buildVersion,
		Commit: buildCommit,
	})
}

func newDesktopHandler(standaloneApp *app.App) http.Handler {
	return wailsRedirectHandler(standaloneApp.Handler())
}

// wailsRedirectHandler resolves same-origin relative redirects in-process so macOS WKURLSchemeHandler
// (which does not follow 301/302/303/307/308 redirects returned by AssetOptions.Handler) receives
// the destination document instead of rendering Go's redirect fallback HTML.
func wailsRedirectHandler(next http.Handler) http.Handler {
	if next == nil {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			http.NotFound(w, r)
		})
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if shouldBypassWailsRedirect(r) {
			next.ServeHTTP(w, r)
			return
		}

		var reqBody []byte
		if r.Body != nil && r.Body != http.NoBody && r.Method != http.MethodGet && r.Method != http.MethodHead {
			var err error
			reqBody, err = io.ReadAll(r.Body)
			_ = r.Body.Close()
			if err != nil {
				http.Error(w, "failed to read request body", http.StatusBadRequest)
				return
			}
		}

		curReq := cloneRequestForHop(r, reqBody, r.Method != http.MethodGet && r.Method != http.MethodHead)
		var priorSetCookies []string

		for hop := 0; hop <= maxWailsRedirectHops; hop++ {
			rec := newBufferedResponseWriter()
			next.ServeHTTP(rec, curReq)

			status := rec.status
			if status == 0 {
				status = http.StatusOK
			}

			if !isRedirectStatus(status) || hop == maxWailsRedirectHops {
				writeBufferedResponse(w, priorSetCookies, rec)
				return
			}

			loc := rec.header.Get("Location")
			targetURL, ok := parseSameOriginRelativeLocation(loc)
			if !ok {
				writeBufferedResponse(w, priorSetCookies, rec)
				return
			}

			hopCookies := rec.header.Values("Set-Cookie")
			if len(hopCookies) > 0 {
				priorSetCookies = append(priorSetCookies, hopCookies...)
				parsedResp := &http.Response{Header: rec.header}
				for _, c := range parsedResp.Cookies() {
					curReq.AddCookie(c)
				}
			}

			curReq = nextHopRequest(curReq, status, targetURL, reqBody)
		}
	})
}

func shouldBypassWailsRedirect(r *http.Request) bool {
	if r.Header.Get("Upgrade") != "" {
		return true
	}
	if strings.HasPrefix(r.URL.Path, "/api/") {
		return true
	}
	ct := strings.ToLower(r.Header.Get("Content-Type"))
	if strings.Contains(ct, "application/json") {
		return true
	}
	accept := strings.ToLower(r.Header.Get("Accept"))
	if strings.Contains(accept, "application/json") && !strings.Contains(accept, "text/html") {
		return true
	}
	return false
}

func isRedirectStatus(status int) bool {
	switch status {
	case http.StatusMovedPermanently,
		http.StatusFound,
		http.StatusSeeOther,
		http.StatusTemporaryRedirect,
		http.StatusPermanentRedirect:
		return true
	default:
		return false
	}
}

func parseSameOriginRelativeLocation(loc string) (*url.URL, bool) {
	if loc == "" || !strings.HasPrefix(loc, "/") || strings.HasPrefix(loc, "//") {
		return nil, false
	}
	u, err := url.Parse(loc)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
		return nil, false
	}
	return u, true
}

func cloneRequestForHop(r *http.Request, body []byte, includeBody bool) *http.Request {
	cloned := r.Clone(r.Context())
	cloned.RequestURI = ""
	if includeBody && len(body) > 0 {
		cloned.Body = io.NopCloser(bytes.NewReader(body))
		cloned.ContentLength = int64(len(body))
		cloned.GetBody = func() (io.ReadCloser, error) {
			return io.NopCloser(bytes.NewReader(body)), nil
		}
	} else {
		cloned.Body = nil
		cloned.GetBody = nil
		cloned.ContentLength = 0
	}
	return cloned
}

func nextHopRequest(prev *http.Request, status int, target *url.URL, origBody []byte) *http.Request {
	preserveBody := false
	nextMethod := prev.Method
	if status == http.StatusTemporaryRedirect || status == http.StatusPermanentRedirect {
		preserveBody = nextMethod != http.MethodGet && nextMethod != http.MethodHead && len(origBody) > 0
	} else if nextMethod != http.MethodGet && nextMethod != http.MethodHead {
		nextMethod = http.MethodGet
	}

	nextReq := cloneRequestForHop(prev, origBody, preserveBody)
	nextReq.Method = nextMethod
	if !preserveBody {
		nextReq.Header.Del("Content-Length")
		nextReq.Header.Del("Content-Type")
	}

	nextURL := *prev.URL
	nextURL.Path = target.Path
	nextURL.RawPath = target.RawPath
	nextURL.RawQuery = target.RawQuery
	nextURL.Fragment = ""
	nextReq.URL = &nextURL
	return nextReq
}

type bufferedResponseWriter struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func newBufferedResponseWriter() *bufferedResponseWriter {
	return &bufferedResponseWriter{header: make(http.Header)}
}

func (b *bufferedResponseWriter) Header() http.Header { return b.header }

func (b *bufferedResponseWriter) WriteHeader(code int) {
	if b.status == 0 {
		b.status = code
	}
}

func (b *bufferedResponseWriter) Write(p []byte) (int, error) {
	if b.status == 0 {
		b.status = http.StatusOK
	}
	return b.body.Write(p)
}

func writeBufferedResponse(w http.ResponseWriter, priorSetCookies []string, rec *bufferedResponseWriter) {
	dst := w.Header()
	for _, sc := range priorSetCookies {
		dst.Add("Set-Cookie", sc)
	}
	for k, vals := range rec.header {
		if http.CanonicalHeaderKey(k) == "Set-Cookie" {
			for _, v := range vals {
				dst.Add("Set-Cookie", v)
			}
			continue
		}
		dst.Del(k)
		for _, v := range vals {
			dst.Add(k, v)
		}
	}
	status := rec.status
	if status == 0 {
		status = http.StatusOK
	}
	w.WriteHeader(status)
	if rec.body.Len() > 0 {
		_, _ = w.Write(rec.body.Bytes())
	}
}

func newWailsOptions(standaloneApp *app.App) application.Options {
	return application.Options{
		Name:        "Metis",
		Description: "Local-first personal knowledge management and workspace app",
		Assets: application.AssetOptions{
			Handler: newDesktopHandler(standaloneApp),
		},
		OnShutdown: func() {
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = standaloneApp.Close(ctx)
		},
	}
}

func mainWindowOptions(initialURL string) application.WebviewWindowOptions {
	if initialURL == "" {
		initialURL = "/"
	}
	return application.WebviewWindowOptions{
		Name:      "main",
		Title:     "Metis",
		Width:     1280,
		Height:    800,
		MinWidth:  360,
		MinHeight: 540,
		URL:       initialURL,
	}
}

func main() {
	dataDir, err := resolveDataDir(os.Getenv, os.UserConfigDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop data dir error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, version, commit)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop startup error: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = standaloneApp.Close(closeCtx)
	}()

	wailsApp := application.New(newWailsOptions(standaloneApp))
	unsubRealtime := standaloneApp.RegisterLocalRealtimeSink(func(ev string, payload any) {
		wailsApp.Event.Emit(ev, payload)
	})
	defer unsubRealtime()

	wailsApp.Window.NewWithOptions(mainWindowOptions(standaloneApp.DefaultHomePath()))

	if err := wailsApp.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop runtime error: %v\n", err)
		os.Exit(1)
	}
}
