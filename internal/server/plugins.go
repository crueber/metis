package server

import (
	"crypto/sha256"
	"encoding/hex"
	"log/slog"
	"net/http"
	"os"
	"path"
	"path/filepath"
	"strings"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/web"
)

var allowedPluginAssetMIME = map[string]string{
	".js":    "application/javascript; charset=utf-8",
	".css":   "text/css; charset=utf-8",
	".svg":   "image/svg+xml",
	".woff2": "font/woff2",
}

func loadBlockPlugins(dataDir string, logger *slog.Logger) ([]block.PluginManifest, map[string]block.PluginManifest, map[string]string) {
	var all []block.PluginManifest
	byType := make(map[string]block.PluginManifest)
	diskDirs := make(map[string]string)

	emb, err := block.DiscoverEmbeddedPlugins(web.FS, "static/blocks")
	if err != nil && logger != nil {
		logger.Warn("embedded block plugin discovery failed", "error", err)
	}
	for _, m := range emb {
		if _, dup := byType[m.Type]; dup {
			continue
		}
		byType[m.Type] = m
		all = append(all, m)
	}

	if strings.TrimSpace(dataDir) != "" {
		diskList, dirs, derr := block.DiscoverDiskPlugins(filepath.Join(dataDir, "plugins"))
		if derr != nil && logger != nil {
			logger.Warn("disk block plugin discovery failed", "error", derr)
		}
		for _, m := range diskList {
			if _, dup := byType[m.Type]; dup {
				if logger != nil {
					logger.Warn("skipping duplicate disk block plugin type", "type", m.Type, "id", m.ID)
				}
				continue
			}
			byType[m.Type] = m
			all = append(all, m)
			if dir, ok := dirs[m.ID]; ok {
				diskDirs[m.ID] = dir
			}
		}
	}
	return all, byType, diskDirs
}

func (s *Server) handlePluginAsset(w http.ResponseWriter, r *http.Request) {
	rel := strings.TrimPrefix(r.URL.Path, "/plugins/")
	if rel == "" || strings.Contains(rel, "\\") || strings.Contains(rel, "\x00") {
		http.NotFound(w, r)
		return
	}
	parts := strings.SplitN(rel, "/", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		http.NotFound(w, r)
		return
	}
	pluginID, subPath := parts[0], path.Clean("/"+parts[1])
	subPath = strings.TrimPrefix(subPath, "/")
	if subPath == "" || subPath == "." || strings.HasPrefix(subPath, "..") {
		http.NotFound(w, r)
		return
	}
	ext := strings.ToLower(path.Ext(subPath))
	mimeType, ok := allowedPluginAssetMIME[ext]
	if !ok {
		http.NotFound(w, r)
		return
	}
	rootDir, ok := s.pluginDirs[pluginID]
	if !ok || rootDir == "" {
		http.NotFound(w, r)
		return
	}
	fullPath := filepath.Join(rootDir, filepath.FromSlash(subPath))
	resolved, err := filepath.EvalSymlinks(fullPath)
	if err != nil || !strings.HasPrefix(resolved, rootDir+string(filepath.Separator)) {
		http.NotFound(w, r)
		return
	}
	data, err := os.ReadFile(resolved) // #nosec G304,G703 -- resolved path is strictly confined inside operator-owned rootDir via EvalSymlinks + prefix check
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sum := sha256.Sum256(data)
	etag := `"` + hex.EncodeToString(sum[:]) + `"`
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "no-cache")
	if inm := r.Header.Get("If-None-Match"); inm != "" && matchETag(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	w.Header().Set("Content-Type", mimeType)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(data) // #nosec G705 -- serving operator-installed plugin asset with allowlisted MIME type and nosniff
}
