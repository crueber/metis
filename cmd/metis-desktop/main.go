package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/wailsapp/wails/v3/pkg/application"
	"github.com/wailsapp/wails/v3/pkg/events"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/updater"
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
	cfg.FederationAllowPrivateNetwork = true
	if raw := strings.TrimSpace(os.Getenv("METIS_FEDERATION_ALLOW_PRIVATE_NETWORK")); raw != "" {
		switch strings.ToLower(raw) {
		case "0", "false", "no", "off":
			cfg.FederationAllowPrivateNetwork = false
		case "1", "true", "yes", "on":
			cfg.FederationAllowPrivateNetwork = true
		}
	}
	standaloneApp, err := app.NewStandaloneApp(ctx, cfg, app.Options{
		Build:  buildVersion,
		Commit: buildCommit,
	})
	if err != nil {
		return nil, err
	}
	configureDesktopUpdater(standaloneApp, buildVersion)
	return standaloneApp, nil
}

func newDesktopHandler(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string)) http.Handler {
	oauthCoord := newDesktopOAuthCoordinator(standaloneApp, openURL)
	return newDesktopHandlerWithOAuth(standaloneApp, oauthCoord, openFile, openURL, printPage, saveFile, onTempDir)
}

func newDesktopHandlerWithOAuth(standaloneApp *app.App, oauthCoord *desktopOAuthCoordinator, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string)) http.Handler {
	return newDesktopHandlerWithBridges(standaloneApp, oauthCoord, nil, openFile, openURL, printPage, saveFile, onTempDir)
}

func newDesktopHandlerWithBridges(standaloneApp *app.App, oauthCoord *desktopOAuthCoordinator, rtBridge *desktopRemoteRealtimeBridge, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string)) http.Handler {
	return newDesktopHandlerWithBridgesAndQuit(standaloneApp, oauthCoord, rtBridge, openFile, openURL, printPage, saveFile, onTempDir, nil)
}

func newDesktopHandlerWithBridgesAndQuit(standaloneApp *app.App, oauthCoord *desktopOAuthCoordinator, rtBridge *desktopRemoteRealtimeBridge, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string), quitApp func()) http.Handler {
	return newDesktopHandlerWithBridgesAndLifecycle(standaloneApp, oauthCoord, rtBridge, openFile, openURL, printPage, saveFile, onTempDir, quitApp, nil)
}

func newDesktopHandlerWithBridgesAndLifecycle(standaloneApp *app.App, oauthCoord *desktopOAuthCoordinator, rtBridge *desktopRemoteRealtimeBridge, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string), quitApp func(), armRestart func(string, bool)) http.Handler {
	return newDesktopHandlerWithBridgesAndWindows(standaloneApp, oauthCoord, rtBridge, openFile, openURL, printPage, saveFile, onTempDir, quitApp, armRestart, nil, nil)
}

func newDesktopHandlerWithBridgesAndWindows(standaloneApp *app.App, oauthCoord *desktopOAuthCoordinator, rtBridge *desktopRemoteRealtimeBridge, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string), quitApp func(), armRestart func(string, bool), newWindow func(string) error, closeWindow func() error) http.Handler {
	var verifyCSRF func(string) bool
	if standaloneApp != nil {
		verifyCSRF = standaloneApp.VerifyStandaloneCSRFToken
	}
	base := desktopFileOpenHandlerWithCSRF(wailsRedirectHandler(standaloneApp.Handler()), openFile, openURL, printPage, saveFile, onTempDir, verifyCSRF)
	withWindows := desktopWindowMiddleware(base, newWindow, closeWindow, verifyCSRF)
	withOAuth := desktopOAuthMiddleware(withWindows, oauthCoord, verifyCSRF)
	withRT := desktopRealtimeMiddleware(withOAuth, rtBridge, verifyCSRF)
	return desktopUpdaterMiddleware(withRT, quitApp, armRestart, verifyCSRF)
}

func desktopWindowMiddleware(next http.Handler, newWindow func(string) error, closeWindow func() error, verifyCSRF func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/_desktop/window/new":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024+1))
			if err != nil {
				http.Error(w, "invalid request body", http.StatusBadRequest)
				return
			}
			if len(raw) > 8*1024 {
				http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
				return
			}
			var body struct {
				Path string `json:"path"`
			}
			if len(bytes.TrimSpace(raw)) > 0 {
				if err := json.Unmarshal(raw, &body); err != nil {
					http.Error(w, "invalid json", http.StatusBadRequest)
					return
				}
			}
			path := strings.TrimSpace(body.Path)
			if path == "" {
				path = "/"
			}
			if !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") {
				http.Error(w, "invalid window path", http.StatusBadRequest)
				return
			}
			if u, perr := url.Parse(path); perr != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
				http.Error(w, "invalid window path", http.StatusBadRequest)
				return
			}
			if newWindow == nil {
				http.Error(w, "desktop window creation unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := newWindow(path); err != nil {
				http.Error(w, "unable to create window", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true, "path": path})
			return
		case "/_desktop/window/close":
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyCSRF) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			if closeWindow == nil {
				http.Error(w, "desktop window close unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := closeWindow(); err != nil {
				http.Error(w, "unable to close window", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
			return
		default:
			next.ServeHTTP(w, r)
		}
	})
}

func desktopOAuthMiddleware(next http.Handler, oauthCoord *desktopOAuthCoordinator, verifyCSRF func(string) bool) http.Handler {
	oauthHandler := desktopOAuthHTTPHandler(oauthCoord, verifyCSRF)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_desktop/remotes/oauth/") {
			oauthHandler.ServeHTTP(w, r)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func desktopRealtimeMiddleware(next http.Handler, rtBridge *desktopRemoteRealtimeBridge, verifyCSRF func(string) bool) http.Handler {
	rtHandler := desktopRealtimeHTTPHandler(rtBridge, verifyCSRF)
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/_desktop/realtime/") {
			rtHandler.ServeHTTP(w, r)
			return
		}
		if rtBridge != nil && r.Method == http.MethodGet && (r.URL.Path == "/" || strings.HasPrefix(r.URL.Path, "/w/")) {
			rtBridge.Subscribe("", "", nil, 0, "")
		}
		next.ServeHTTP(w, r)
	})
}

func verifyDesktopSameOriginOnly(r *http.Request) bool {
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && sfs != "same-origin" && sfs != "none" {
		return false
	}
	if origin := strings.TrimSpace(r.Header.Get("Origin")); origin != "" {
		u, err := url.Parse(origin)
		if err != nil || u.Host == "" {
			return false
		}
		allowedHost := strings.EqualFold(u.Host, r.Host) || strings.EqualFold(u.Host, "wails.localhost")
		allowedScheme := u.Scheme == "wails" || u.Scheme == "http" || u.Scheme == "https"
		if !allowedHost || !allowedScheme {
			return false
		}
	}
	return true
}

func verifyDesktopSameOriginAndCSRF(r *http.Request, verifyStandalone func(string) bool) bool {
	if !verifyDesktopSameOriginOnly(r) {
		return false
	}
	hdrTok := strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	if hdrTok == "" {
		return false
	}
	if verifyStandalone != nil && verifyStandalone(hdrTok) {
		return true
	}
	var cookieTok string
	for _, name := range []string{"__Host-metis_csrf", "metis_csrf"} {
		if c, err := r.Cookie(name); err == nil && strings.TrimSpace(c.Value) != "" {
			cookieTok = strings.TrimSpace(c.Value)
			break
		}
	}
	return cookieTok != "" && subtle.ConstantTimeCompare([]byte(hdrTok), []byte(cookieTok)) == 1
}

func desktopFileOpenHandler(next http.Handler, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string)) http.Handler {
	return desktopFileOpenHandlerWithCSRF(next, openFile, openURL, printPage, saveFile, onTempDir, nil)
}

func desktopFileOpenHandlerWithCSRF(next http.Handler, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), onTempDir func(string), verifyStandalone func(string) bool) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/_desktop/print" {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyStandalone) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			if printPage == nil {
				http.Error(w, "desktop print unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := printPage(); err != nil {
				http.Error(w, "unable to print page", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"printed": true})
			return
		}
		if r.URL.Path == "/_desktop/open-url" {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyStandalone) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			raw, err := io.ReadAll(io.LimitReader(r.Body, 8*1024))
			if err != nil {
				http.Error(w, "invalid request body", http.StatusBadRequest)
				return
			}
			var body struct {
				URL string `json:"url"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			u, err := url.Parse(strings.TrimSpace(body.URL))
			if err != nil || (u.Scheme != "https" && u.Scheme != "http" && u.Scheme != "mailto") {
				http.Error(w, "disallowed url scheme", http.StatusBadRequest)
				return
			}
			if openURL == nil {
				http.Error(w, "desktop url opener unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := openURL(u.String()); err != nil {
				http.Error(w, "unable to open url", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"opened": true})
			return
		}
		if r.URL.Path == "/_desktop/open-png" {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyStandalone) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			const maxPNGBytes = 25 << 20
			raw, err := io.ReadAll(io.LimitReader(r.Body, maxPNGBytes+1))
			if err != nil {
				http.Error(w, "invalid request body", http.StatusBadRequest)
				return
			}
			if len(raw) > maxPNGBytes {
				http.Error(w, "png payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			pngMagic := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}
			if len(raw) < len(pngMagic) || !bytes.Equal(raw[:len(pngMagic)], pngMagic) {
				http.Error(w, "unsupported media type: expected png", http.StatusUnsupportedMediaType)
				return
			}
			name := resolveSafeDesktopFilename("", r.URL.Query().Get("filename"))
			if !strings.HasSuffix(strings.ToLower(name), ".png") {
				name += ".png"
			}
			tmpDir, err := os.MkdirTemp("", "metis-open-*")
			if err != nil {
				http.Error(w, "unable to prepare temp file", http.StatusInternalServerError)
				return
			}
			if onTempDir != nil {
				onTempDir(tmpDir)
			}
			tmpPath := filepath.Join(tmpDir, name)
			if err := os.WriteFile(tmpPath, raw, 0o600); err != nil {
				_ = os.RemoveAll(tmpDir)
				http.Error(w, "unable to write temp file", http.StatusInternalServerError)
				return
			}
			if openFile == nil {
				_ = os.RemoveAll(tmpDir)
				http.Error(w, "desktop file opener unavailable", http.StatusServiceUnavailable)
				return
			}
			if err := openFile(tmpPath); err != nil {
				_ = os.RemoveAll(tmpDir)
				http.Error(w, "unable to open file", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"opened": true, "name": name})
			return
		}
		if r.URL.Path == "/_desktop/save-svg" {
			if r.Method != http.MethodPost {
				http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
				return
			}
			if !verifyDesktopSameOriginAndCSRF(r, verifyStandalone) {
				http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
				return
			}
			const maxSVGBytes = 5 << 20
			const maxSVGReqBytes = maxSVGBytes + 64*1024
			raw, err := io.ReadAll(io.LimitReader(r.Body, maxSVGReqBytes+1))
			if err != nil {
				http.Error(w, "invalid request body", http.StatusBadRequest)
				return
			}
			if len(raw) > maxSVGReqBytes {
				http.Error(w, "svg payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			var body struct {
				Filename string `json:"filename"`
				SVG      string `json:"svg"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				http.Error(w, "invalid json", http.StatusBadRequest)
				return
			}
			if len(body.SVG) > maxSVGBytes {
				http.Error(w, "svg payload too large", http.StatusRequestEntityTooLarge)
				return
			}
			svgBytes, errStatus, errMsg := validateDesktopSVGPayload(body.SVG)
			if errStatus != 0 {
				http.Error(w, errMsg, errStatus)
				return
			}
			if saveFile == nil {
				http.Error(w, "desktop save dialog unavailable", http.StatusServiceUnavailable)
				return
			}
			name := resolveSafeDesktopFilename("", body.Filename)
			if !strings.HasSuffix(strings.ToLower(name), ".svg") {
				name += ".svg"
			}
			destPath, serr := saveFile(name)
			if serr != nil {
				http.Error(w, "unable to save file", http.StatusInternalServerError)
				return
			}
			destPath = strings.TrimSpace(destPath)
			if destPath == "" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"saved": false, "cancelled": true})
				return
			}
			if err := writeFileAtomic(destPath, svgBytes, 0o600); err != nil {
				http.Error(w, "unable to write saved svg", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"saved": true, "path": destPath, "name": filepath.Base(destPath)})
			return
		}
		if r.URL.Path != "/_desktop/open-file" {
			next.ServeHTTP(w, r)
			return
		}
		if r.Method != http.MethodPost {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if !verifyDesktopSameOriginAndCSRF(r, verifyStandalone) {
			http.Error(w, "forbidden: invalid origin or csrf token", http.StatusForbidden)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 16*1024))
		if err != nil {
			http.Error(w, "invalid request body", http.StatusBadRequest)
			return
		}
		var body struct {
			Path     string `json:"path"`
			Filename string `json:"filename"`
			Save     bool   `json:"save"`
		}
		if err := json.Unmarshal(raw, &body); err != nil {
			http.Error(w, "invalid json", http.StatusBadRequest)
			return
		}
		targetURL, ok := parseAllowedDesktopDownloadPath(body.Path)
		if !ok {
			http.Error(w, "invalid file path", http.StatusBadRequest)
			return
		}

		subReq := r.Clone(r.Context())
		subReq.Method = http.MethodGet
		subReq.Body = nil
		subReq.ContentLength = 0
		subReq.RequestURI = ""
		subURL := *r.URL
		subURL.Path = targetURL.Path
		subURL.RawPath = targetURL.RawPath
		subURL.RawQuery = targetURL.RawQuery
		subURL.Fragment = ""
		subReq.URL = &subURL

		rec := newBufferedResponseWriter()
		next.ServeHTTP(rec, subReq)
		status := rec.status
		if status == 0 {
			status = http.StatusOK
		}
		if status != http.StatusOK {
			writeBufferedResponse(w, nil, rec)
			return
		}

		name := resolveSafeDesktopFilename(rec.header.Get("Content-Disposition"), body.Filename)
		if body.Save && saveFile != nil {
			destPath, serr := saveFile(name)
			if serr != nil {
				http.Error(w, "unable to save file", http.StatusInternalServerError)
				return
			}
			destPath = strings.TrimSpace(destPath)
			if destPath == "" {
				w.Header().Set("Content-Type", "application/json; charset=utf-8")
				w.WriteHeader(http.StatusOK)
				_ = json.NewEncoder(w).Encode(map[string]any{"saved": false, "cancelled": true})
				return
			}
			// #nosec G304 -- destPath is explicitly chosen by the user via the native Save dialog
			if err := os.WriteFile(destPath, rec.body.Bytes(), 0o600); err != nil {
				http.Error(w, "unable to write saved file", http.StatusInternalServerError)
				return
			}
			w.Header().Set("Content-Type", "application/json; charset=utf-8")
			w.WriteHeader(http.StatusOK)
			_ = json.NewEncoder(w).Encode(map[string]any{"saved": true, "path": destPath, "name": filepath.Base(destPath)})
			return
		}
		tmpDir, err := os.MkdirTemp("", "metis-open-*")
		if err != nil {
			http.Error(w, "unable to prepare temp file", http.StatusInternalServerError)
			return
		}
		if onTempDir != nil {
			onTempDir(tmpDir)
		}
		tmpPath := filepath.Join(tmpDir, name)
		if err := os.WriteFile(tmpPath, rec.body.Bytes(), 0o600); err != nil {
			_ = os.RemoveAll(tmpDir)
			http.Error(w, "unable to write temp file", http.StatusInternalServerError)
			return
		}
		if openFile == nil {
			_ = os.RemoveAll(tmpDir)
			http.Error(w, "desktop file opener unavailable", http.StatusServiceUnavailable)
			return
		}
		if err := openFile(tmpPath); err != nil {
			_ = os.RemoveAll(tmpDir)
			http.Error(w, "unable to open file", http.StatusInternalServerError)
			return
		}

		w.Header().Set("Content-Type", "application/json; charset=utf-8")
		w.WriteHeader(http.StatusOK)
		_ = json.NewEncoder(w).Encode(map[string]any{"opened": true, "name": name})
	})
}

func validateDesktopSVGPayload(rawSVG string) ([]byte, int, string) {
	trimmed := strings.TrimSpace(rawSVG)
	trimmed = strings.TrimPrefix(trimmed, "\xef\xbb\xbf")
	trimmed = strings.TrimSpace(trimmed)
	if strings.HasPrefix(strings.ToLower(trimmed), "<?xml") {
		if end := strings.Index(trimmed, "?>"); end >= 0 {
			trimmed = strings.TrimSpace(trimmed[end+2:])
		}
	}
	lower := strings.ToLower(trimmed)
	if !(strings.HasPrefix(lower, "<svg>") || strings.HasPrefix(lower, "<svg ") || strings.HasPrefix(lower, "<svg\t") || strings.HasPrefix(lower, "<svg\n") || strings.HasPrefix(lower, "<svg\r")) || !strings.Contains(lower, "</svg>") {
		return nil, http.StatusUnsupportedMediaType, "unsupported media type: expected svg"
	}
	if strings.Contains(lower, "<script") {
		return nil, http.StatusUnprocessableEntity, "svg contains disallowed script element"
	}
	return []byte(trimmed), 0, ""
}

func writeFileAtomic(destPath string, data []byte, perm os.FileMode) error {
	dir := filepath.Dir(destPath)
	tmp, err := os.CreateTemp(dir, ".metis-save-*")
	if err != nil {
		return err
	}
	tmpPath := tmp.Name()
	cleanup := true
	defer func() {
		if cleanup {
			_ = os.Remove(tmpPath)
		}
	}()
	if _, err := tmp.Write(data); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Chmod(perm); err != nil {
		_ = tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	// #nosec G304 -- destPath is explicitly chosen by the user via the native Save dialog
	if err := os.Rename(tmpPath, destPath); err != nil {
		return err
	}
	cleanup = false
	return nil
}

func parseAllowedDesktopDownloadPath(raw string) (*url.URL, bool) {
	u, ok := parseSameOriginRelativeLocation(strings.TrimSpace(raw))
	if !ok || strings.Contains(u.Path, "..") {
		return nil, false
	}
	subPath := u.Path
	if strings.HasPrefix(subPath, "/r/") {
		rest := strings.TrimPrefix(subPath, "/r/")
		slash := strings.IndexByte(rest, '/')
		if slash <= 0 {
			return nil, false
		}
		subPath = rest[slash:]
	}
	if strings.HasPrefix(subPath, "/f/") || strings.HasPrefix(subPath, "/api/v1/files/") || strings.HasPrefix(subPath, "/api/v1/exports/") || strings.Contains(subPath, "/export") {
		return u, true
	}
	return nil, false
}

func resolveSafeDesktopFilename(contentDisposition, fallback string) string {
	var cand string
	if contentDisposition != "" {
		if _, params, err := mime.ParseMediaType(contentDisposition); err == nil && params["filename"] != "" {
			cand = params["filename"]
		}
	}
	if cand == "" {
		cand = fallback
	}
	base := filepath.Base(strings.TrimSpace(cand))
	var b strings.Builder
	for _, r := range base {
		if r < 32 || r == '/' || r == '\\' || r == ':' || r == '"' {
			continue
		}
		b.WriteRune(r)
	}
	out := strings.TrimSpace(b.String())
	if out == "" || out == "." || out == ".." {
		return "download"
	}
	return out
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

func newWailsOptions(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error)) application.Options {
	return newWailsOptionsWithEmit(standaloneApp, openFile, openURL, printPage, saveFile, nil)
}

func newWailsOptionsWithEmit(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), emitEvent func(string, any)) application.Options {
	return newWailsOptionsWithHooks(standaloneApp, openFile, openURL, printPage, saveFile, emitEvent, nil)
}

func newWailsOptionsWithHooks(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), emitEvent func(string, any), quitApp func()) application.Options {
	return newWailsOptionsWithLifecycle(standaloneApp, openFile, openURL, printPage, saveFile, emitEvent, quitApp, nil, nil, nil)
}

func newWailsOptionsWithLifecycle(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), emitEvent func(string, any), quitApp func(), armRestart func(string, bool), onBeforeShutdown func(), postShutdown func()) application.Options {
	return newWailsOptionsWithWindows(standaloneApp, openFile, openURL, printPage, saveFile, emitEvent, quitApp, armRestart, onBeforeShutdown, postShutdown, nil, nil)
}

func newWailsOptionsWithWindows(standaloneApp *app.App, openFile func(string) error, openURL func(string) error, printPage func() error, saveFile func(string) (string, error), emitEvent func(string, any), quitApp func(), armRestart func(string, bool), onBeforeShutdown func(), postShutdown func(), newWindow func(string) error, closeWindow func() error) application.Options {
	var tempMu sync.Mutex
	var tempDirs []string
	trackTempDir := func(dir string) {
		tempMu.Lock()
		tempDirs = append(tempDirs, dir)
		tempMu.Unlock()
	}
	oauthCoord := newDesktopOAuthCoordinator(standaloneApp, openURL)
	rtBridge := newDesktopRemoteRealtimeBridge(standaloneApp, emitEvent)
	return application.Options{
		Name:        "Metis",
		Description: "Local-first personal knowledge management and workspace app",
		Icon:        appIcon,
		Linux: application.LinuxOptions{
			ApplicationID: "us.packden.metis.desktop",
			ProgramName:   "metis-desktop",
		},
		Assets: application.AssetOptions{
			Handler: newDesktopHandlerWithBridgesAndWindows(standaloneApp, oauthCoord, rtBridge, openFile, openURL, printPage, saveFile, trackTempDir, quitApp, armRestart, newWindow, closeWindow),
		},
		OnShutdown: func() {
			if onBeforeShutdown != nil {
				onBeforeShutdown()
			}
			rtBridge.Close()
			oauthCoord.Close()
			tempMu.Lock()
			dirs := append([]string(nil), tempDirs...)
			tempDirs = nil
			tempMu.Unlock()
			for _, d := range dirs {
				_ = os.RemoveAll(d)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = standaloneApp.Close(ctx)
		},
		PostShutdown: postShutdown,
	}
}

func mainWindowOptions(initialURL string) application.WebviewWindowOptions {
	return mainWindowOptionsWithName("main", initialURL)
}

func mainWindowOptionsWithName(name, initialURL string) application.WebviewWindowOptions {
	if strings.TrimSpace(name) == "" {
		name = "main"
	}
	if initialURL == "" {
		initialURL = "/"
	}
	return application.WebviewWindowOptions{
		Name:      name,
		Title:     "Metis",
		Width:     1280,
		Height:    800,
		MinWidth:  360,
		MinHeight: 540,
		URL:       initialURL,
	}
}

func isTransientDesktopLockError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "database locked") ||
		strings.Contains(msg, "database is locked") ||
		strings.Contains(msg, "sqlite_busy")
}

func openDesktopStandaloneAppWithRetry(
	ctx context.Context,
	dataDir, buildVersion, buildCommit string,
	restarted bool,
	openFn func(context.Context, string, string, string) (*app.App, error),
	cleanupFn func(string),
	maxWait, pollInterval time.Duration,
) (*app.App, error) {
	if cleanupFn != nil {
		cleanupFn("")
	}
	if !restarted {
		return openFn(ctx, dataDir, buildVersion, buildCommit)
	}
	if maxWait <= 0 {
		maxWait = 5 * time.Second
	}
	if pollInterval <= 0 {
		pollInterval = 150 * time.Millisecond
	}
	deadline := time.Now().Add(maxWait)
	for {
		if cleanupFn != nil {
			cleanupFn("")
		}
		standaloneApp, err := openFn(ctx, dataDir, buildVersion, buildCommit)
		if err == nil {
			if cleanupFn != nil {
				cleanupFn("")
			}
			return standaloneApp, nil
		}
		if !isTransientDesktopLockError(err) || !time.Now().Before(deadline) {
			return nil, err
		}
		timer := time.NewTimer(pollInterval)
		select {
		case <-ctx.Done():
			timer.Stop()
			return nil, ctx.Err()
		case <-timer.C:
		}
	}
}

func main() {
	restarted := strings.TrimSpace(os.Getenv(restartFromPIDEnv)) != ""
	if restarted {
		_ = os.Unsetenv(restartFromPIDEnv)
	}
	dataDir, err := resolveDataDir(os.Getenv, os.UserConfigDir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop data dir error: %v\n", err)
		os.Exit(1)
	}

	ctx := context.Background()
	standaloneApp, err := openDesktopStandaloneAppWithRetry(
		ctx,
		dataDir,
		version,
		commit,
		restarted,
		newDesktopStandaloneApp,
		updater.CleanupStaleBackup,
		5*time.Second,
		150*time.Millisecond,
	)
	if err != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop startup error: %v\n", err)
		os.Exit(1)
	}
	defer func() {
		closeCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = standaloneApp.Close(closeCtx)
	}()

	var wailsApp *application.App
	var mainWin *application.WebviewWindow
	var windowSeq atomic.Uint64
	currentWindow := func() application.Window {
		if wailsApp != nil {
			if win := wailsApp.Window.Current(); win != nil {
				return win
			}
		}
		if mainWin != nil {
			return mainWin
		}
		return nil
	}
	openFile := func(path string) error {
		if wailsApp == nil {
			return fmt.Errorf("desktop app not initialized")
		}
		return wailsApp.Browser.OpenFile(path)
	}
	openURL := func(u string) error {
		if wailsApp == nil {
			return fmt.Errorf("desktop app not initialized")
		}
		return wailsApp.Browser.OpenURL(u)
	}
	printPage := func() error {
		target := currentWindow()
		if target == nil {
			return fmt.Errorf("desktop window not initialized")
		}
		go func() {
			_ = target.Print()
		}()
		return nil
	}
	saveFile := func(suggestedName string) (string, error) {
		if wailsApp == nil {
			return "", fmt.Errorf("desktop app not initialized")
		}
		dlg := wailsApp.Dialog.SaveFile().
			SetFilename(suggestedName).
			CanCreateDirectories(true)
		if home, herr := os.UserHomeDir(); herr == nil && home != "" {
			dlDir := filepath.Join(home, "Downloads")
			if st, serr := os.Stat(dlDir); serr == nil && st.IsDir() {
				dlg.SetDirectory(dlDir)
			}
		}
		if strings.HasSuffix(strings.ToLower(suggestedName), ".zip") {
			dlg.AddFilter("ZIP archives", "*.zip")
		} else if strings.HasSuffix(strings.ToLower(suggestedName), ".svg") {
			dlg.AddFilter("SVG images", "*.svg")
		}
		if target := currentWindow(); target != nil {
			dlg.AttachToWindow(target)
		}
		return dlg.PromptForSingleSelection()
	}
	newWindow := func(path string) error {
		if wailsApp == nil {
			return fmt.Errorf("desktop app not initialized")
		}
		if strings.TrimSpace(path) == "" {
			path = standaloneApp.DefaultHomePath()
		}
		seq := windowSeq.Add(1)
		win := wailsApp.Window.NewWithOptions(mainWindowOptionsWithName(fmt.Sprintf("metis-%d", seq), path))
		if win == nil {
			return fmt.Errorf("unable to create window")
		}
		return nil
	}
	closeWindow := func() error {
		target := currentWindow()
		if target == nil {
			return fmt.Errorf("desktop window not initialized")
		}
		target.Close()
		return nil
	}
	emitEvent := func(ev string, payload any) {
		if wailsApp != nil {
			wailsApp.Event.Emit(ev, payload)
		}
	}
	quitApp := func() {
		if wailsApp != nil {
			wailsApp.Quit()
		}
	}
	restartCoord := newDesktopRestartCoordinator(launchDetachedRestart)
	schedulerCtx, schedulerCancel := context.WithCancel(context.Background())
	defer schedulerCancel()

	wailsApp = application.New(newWailsOptionsWithWindows(
		standaloneApp,
		openFile,
		openURL,
		printPage,
		saveFile,
		emitEvent,
		quitApp,
		restartCoord.Arm,
		schedulerCancel,
		restartCoord.Execute,
		newWindow,
		closeWindow,
	))
	if menu := buildDesktopMenu(runtime.GOOS, emitEvent); menu != nil {
		wailsApp.Menu.Set(menu)
	}
	wailsApp.Event.OnApplicationEvent(events.Common.ApplicationStarted, func(*application.ApplicationEvent) {
		if len(appIcon) > 0 {
			wailsApp.SetIcon(appIcon)
		}
	})
	unsubRealtime := standaloneApp.RegisterLocalRealtimeSink(func(ev string, payload any) {
		wailsApp.Event.Emit(ev, payload)
	})
	defer unsubRealtime()

	go startDesktopUpdateScheduler(schedulerCtx, standaloneApp, emitEvent, 5*time.Second, 1*time.Hour)
	go startDesktopOutboxScheduler(schedulerCtx, standaloneApp, 30*time.Second)

	mainWin = wailsApp.Window.NewWithOptions(mainWindowOptions(standaloneApp.ResumeHomePath(ctx)))

	runErr := wailsApp.Run()
	schedulerCancel()
	restartCoord.Execute()
	if runErr != nil {
		fmt.Fprintf(os.Stderr, "metis-desktop runtime error: %v\n", runErr)
		os.Exit(1)
	}
}

func startDesktopOutboxScheduler(ctx context.Context, standaloneApp *app.App, tickInterval time.Duration) {
	if standaloneApp == nil || standaloneApp.Server() == nil {
		return
	}
	if ctx == nil {
		ctx = context.Background()
	}
	if tickInterval <= 0 {
		tickInterval = 30 * time.Second
	}
	ticker := time.NewTicker(tickInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			_ = standaloneApp.Server().FlushDueRemoteOutboxes(ctx)
		}
	}
}
