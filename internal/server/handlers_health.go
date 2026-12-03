package server

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"mime"
	"net/http"
	"path"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/web"
)

type staticAsset struct {
	data        []byte
	contentType string
	etag        string
	immutable   bool
}

func loadStaticAssets() (map[string]staticAsset, error) {
	assets := make(map[string]staticAsset)
	err := fs.WalkDir(web.FS, "static", func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		data, err := fs.ReadFile(web.FS, p)
		if err != nil {
			return err
		}
		sum := sha256.Sum256(data)
		etag := `"` + hex.EncodeToString(sum[:]) + `"`
		urlPath := "/" + p
		assets[urlPath] = staticAsset{
			data:        data,
			contentType: detectStaticContentType(p),
			etag:        etag,
			immutable:   strings.HasPrefix(urlPath, "/static/fonts/"),
		}
		return nil
	})
	return assets, err
}

func detectStaticContentType(filePath string) string {
	ext := strings.ToLower(path.Ext(filePath))
	switch ext {
	case ".css":
		return "text/css; charset=utf-8"
	case ".js", ".mjs":
		return "application/javascript; charset=utf-8"
	case ".woff2":
		return "font/woff2"
	case ".woff":
		return "font/woff"
	case ".svg":
		return "image/svg+xml"
	case ".png":
		return "image/png"
	case ".ico":
		return "image/x-icon"
	case ".jpg", ".jpeg":
		return "image/jpeg"
	default:
		if mt := mime.TypeByExtension(ext); mt != "" {
			return mt
		}
		return "application/octet-stream"
	}
}

func (s *Server) handleStatic(w http.ResponseWriter, r *http.Request) {
	s.serveStaticAsset(w, r, path.Clean(r.URL.Path))
}

func (s *Server) handleFavicon(w http.ResponseWriter, r *http.Request) {
	s.serveStaticAsset(w, r, "/static/favicon.ico")
}

func (s *Server) serveStaticAsset(w http.ResponseWriter, r *http.Request, cleaned string) {
	asset, ok := s.static[cleaned]
	if !ok {
		http.NotFound(w, r)
		return
	}

	w.Header().Set("ETag", asset.etag)
	if asset.immutable {
		w.Header().Set("Cache-Control", "public, max-age=31536000, immutable")
	} else {
		w.Header().Set("Cache-Control", "no-cache")
	}

	if inm := r.Header.Get("If-None-Match"); inm != "" && matchETag(inm, asset.etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	w.Header().Set("Content-Type", asset.contentType)
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(asset.data)
}

func matchETag(header, etag string) bool {
	for _, candidate := range strings.Split(header, ",") {
		trimmed := strings.TrimSpace(candidate)
		if trimmed == "*" || trimmed == etag || trimmed == "W/"+etag {
			return true
		}
	}
	return false
}

func (s *Server) handleHealthz(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte("ok"))
}

type readyzResponse struct {
	Status string            `json:"status"`
	Checks map[string]string `json:"checks"`
}

func (s *Server) handleReadyz(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 3*time.Second)
	defer cancel()

	searchKey := "fts5"
	if s.deps.Store.Dialect() == store.DialectPostgres {
		searchKey = "search"
	}

	checks := map[string]string{
		"db":         "ok",
		searchKey:    "ok",
		"migrations": "ok",
	}
	ready := true

	if err := s.deps.Store.Reader().PingContext(ctx); err != nil {
		checks["db"] = "error"
		ready = false
		s.logger.Error("readyz db reader ping failed", "request_id", RequestIDFromContext(r.Context()), "error", err)
	} else if err := s.deps.Store.Writer().PingContext(ctx); err != nil {
		checks["db"] = "error"
		ready = false
		s.logger.Error("readyz db writer ping failed", "request_id", RequestIDFromContext(r.Context()), "error", err)
	}

	if err := s.deps.Store.VerifyFTS5(ctx); err != nil {
		checks[searchKey] = "error"
		ready = false
		s.logger.Error("readyz search check failed", "request_id", RequestIDFromContext(r.Context()), "check", searchKey, "error", err)
	}

	if err := s.deps.Store.VerifyMigrationChecksums(ctx); err != nil {
		checks["migrations"] = "error"
		ready = false
		s.logger.Error("readyz migration checksum check failed", "request_id", RequestIDFromContext(r.Context()), "error", err)
	}

	status := http.StatusOK
	respStatus := "ready"
	if !ready {
		status = http.StatusServiceUnavailable
		respStatus = "not_ready"
	}

	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(readyzResponse{
		Status: respStatus,
		Checks: checks,
	})
}
