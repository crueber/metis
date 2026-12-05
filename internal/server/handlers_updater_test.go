package server

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/updater"
)

func buildDesktopTarGzForServerTest(t *testing.T, archivePrefix string, exeBytes []byte) []byte {
	t.Helper()
	var buf bytes.Buffer
	gw := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gw)
	name := archivePrefix + "/Metis.app/Contents/MacOS/metis-desktop"
	if err := tw.WriteHeader(&tar.Header{
		Name:     name,
		Mode:     0o755,
		Size:     int64(len(exeBytes)),
		Typeflag: tar.TypeReg,
	}); err != nil {
		t.Fatalf("tar WriteHeader: %v", err)
	}
	if _, err := tw.Write(exeBytes); err != nil {
		t.Fatalf("tar Write: %v", err)
	}
	if err := tw.Close(); err != nil {
		t.Fatalf("tar Close: %v", err)
	}
	if err := gw.Close(); err != nil {
		t.Fatalf("gzip Close: %v", err)
	}
	return buf.Bytes()
}

func TestUpdaterRoutesDisabledInHostedServerMode(t *testing.T) {
	env := newTestEnv(t, false, false)
	env.server.RegisterUpdaterRoutes(nil)

	ctx := context.Background()
	u, err := env.store.CreateUser(ctx, "admin@example.com", "hash", "Admin", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := env.store.CreateWorkspace(ctx, "team", "Team", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	rawTok, _, err := env.auth.CreateSession(ctx, u, &ws.ID, "test-agent", "127.0.0.1")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// Unauthenticated -> 401
	unauthReq := httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil)
	unauthReq.Header.Set("Accept", "application/json")
	if rec := env.serve(unauthReq); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated GET /api/v1/updates/status = %d, want 401", rec.Code)
	}

	// Hosted authenticated user -> 403 Forbidden (disabled in ModeServer)
	getReq := httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil)
	getReq.Header.Set("Accept", "application/json")
	getReq.AddCookie(&http.Cookie{Name: "__Host-metis_session", Value: rawTok})
	if rec := env.serve(getReq); rec.Code != http.StatusForbidden {
		t.Fatalf("hosted GET /api/v1/updates/status = %d, want 403 (body=%s)", rec.Code, rec.Body.String())
	}

	// Hosted settings_account HTML must NOT render updater section or script
	pageReq := httptest.NewRequest(http.MethodGet, "/w/"+ws.Slug+"/settings/account", nil)
	pageReq.AddCookie(&http.Cookie{Name: "__Host-metis_session", Value: rawTok})
	pageRec := env.serve(pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /w/%s/settings/account = %d, want 200", ws.Slug, pageRec.Code)
	}
	body := pageRec.Body.String()
	if strings.Contains(body, `id="updater-panel"`) || strings.Contains(body, `blocks/updater/index.js`) {
		t.Fatalf("hosted settings_account unexpectedly rendered updater UI")
	}
	if !strings.Contains(body, `autocomplete="name"`) {
		t.Fatalf("settings_account display_name missing autocomplete=\"name\"")
	}
}

func TestUpdaterRoutesStandaloneCheckAndApply(t *testing.T) {
	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	newBin := []byte("updated-desktop-binary-v0.4.0")
	tarGz := buildDesktopTarGzForServerTest(t, "metis-desktop-v0.4.0-darwin-arm64", newBin)
	assetName := "metis-desktop-v0.4.0-darwin-arm64.tar.gz"
	sum := sha256.Sum256(tarGz)
	sums := []byte(fmt.Sprintf("%s  %s\n", hex.EncodeToString(sum[:]), assetName))
	msg, err := updater.BuildSigningMessage(sums, "v0.4.0")
	if err != nil {
		t.Fatalf("BuildSigningMessage: %v", err)
	}
	sig := []byte(base64.StdEncoding.EncodeToString(ed25519.Sign(priv, msg)) + "\n")

	var releaseRequests int
	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/repos/crueber/metis/releases/latest":
			releaseRequests++
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(map[string]any{
				"tag_name":     "v0.4.0",
				"published_at": "2026-12-05T00:00:00Z",
				"html_url":     "https://github.com/crueber/metis/releases/tag/v0.4.0",
				"body":         "Desktop fixes",
				"assets": []map[string]any{
					{"name": assetName, "size": len(tarGz), "browser_download_url": ghSrv.URL + "/dl/" + assetName},
					{"name": "SHA256SUMS", "size": len(sums), "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS"},
					{"name": "SHA256SUMS.sig", "size": len(sig), "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS.sig"},
				},
			})
		case "/dl/" + assetName:
			_, _ = w.Write(tarGz)
		case "/dl/SHA256SUMS":
			_, _ = w.Write(sums)
		case "/dl/SHA256SUMS.sig":
			_, _ = w.Write(sig)
		default:
			http.NotFound(w, r)
		}
	}))
	defer ghSrv.Close()

	appsDir := t.TempDir()
	exePath := filepath.Join(appsDir, "Metis.app", "Contents", "MacOS", "metis-desktop")
	if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, []byte("old-desktop"), 0o755); err != nil {
		t.Fatal(err)
	}

	env := newTestEnv(t, true, true)
	env.server.RegisterUpdaterRoutes(nil)
	env.server.SetUpdaterConfig(UpdaterConfig{
		Kind:             updater.KindDesktop,
		CurrentVersion:   "v0.3.0",
		ExePath:          exePath,
		APIBaseURL:       ghSrv.URL,
		PubKeyOverride:   pubB64,
		GOOS:             "darwin",
		GOARCH:           "arm64",
		AllowLoopbackFor: true,
	})

	// GET /api/v1/updates/status must NEVER trigger outbound HTTP requests
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil)
	statusRec := env.serve(statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/updates/status = %d, want 200 (%s)", statusRec.Code, statusRec.Body.String())
	}
	if releaseRequests != 0 {
		t.Fatalf("GET /api/v1/updates/status triggered %d outbound requests, want 0", releaseRequests)
	}
	var st updateStatusPayload
	if err := json.Unmarshal(statusRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !st.Enabled || !st.Writable || !st.SigningKeyConfigured || !st.IsAppBundle {
		t.Fatalf("unexpected standalone update status: %+v", st)
	}

	// Cross-site Sec-Fetch-Site header must be rejected 403
	crossSite := httptest.NewRequest(http.MethodPost, "/api/v1/updates/check", strings.NewReader("{}"))
	crossSite.Header.Set("Content-Type", "application/json")
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	if rec := env.serve(crossSite); rec.Code != http.StatusForbidden {
		t.Fatalf("POST /api/v1/updates/check cross-site = %d, want 403", rec.Code)
	}

	// Obtain standalone CSRF token from settings_account HTML
	accReq := httptest.NewRequest(http.MethodGet, "/w/local/settings/account", nil)
	accRec := env.serve(accReq)
	if accRec.Code != http.StatusOK {
		t.Fatalf("GET /w/local/settings/account = %d (%s)", accRec.Code, accRec.Body.String())
	}
	accHTML := accRec.Body.String()
	if !strings.Contains(accHTML, `id="updater-panel"`) || !strings.Contains(accHTML, `blocks/updater/index.js`) || !strings.Contains(accHTML, `autocomplete="name"`) {
		t.Fatalf("standalone settings_account missing updater panel/script or autocomplete=\"name\"")
	}
	csrf := extractStandaloneCSRF(t, accHTML)

	// POST /api/v1/updates/check with CSRF succeeds
	checkReq := httptest.NewRequest(http.MethodPost, "/api/v1/updates/check", strings.NewReader("{}"))
	checkReq.Header.Set("Content-Type", "application/json")
	checkReq.Header.Set("X-CSRF-Token", csrf)
	checkRec := env.serve(checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/updates/check = %d (%s)", checkRec.Code, checkRec.Body.String())
	}
	if err := json.Unmarshal(checkRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode check response: %v", err)
	}
	if st.LastCheck == nil || !st.LastCheck.UpdateAvailable || st.LastCheck.TagName != "v0.4.0" {
		t.Fatalf("expected available v0.4.0 release, got %+v", st.LastCheck)
	}

	// POST /api/v1/updates/apply verifies signature + SHA256 and replaces Metis.app
	applyReq := httptest.NewRequest(http.MethodPost, "/api/v1/updates/apply", strings.NewReader("{}"))
	applyReq.Header.Set("Content-Type", "application/json")
	applyReq.Header.Set("X-CSRF-Token", csrf)
	applyRec := env.serve(applyReq)
	if applyRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/updates/apply = %d (%s)", applyRec.Code, applyRec.Body.String())
	}
	gotExe, err := os.ReadFile(exePath)
	if err != nil || !bytes.Equal(gotExe, newBin) {
		t.Fatalf("Metis.app binary not updated: err=%v got=%q", err, gotExe)
	}
}

func TestRegisterUpdaterRoutesOnExternalMux(t *testing.T) {
	env := newTestEnv(t, false, false)
	customMux := http.NewServeMux()
	env.server.RegisterUpdaterRoutes(customMux)

	req := httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil)
	req.Header.Set("Accept", "application/json")
	rec := httptest.NewRecorder()
	customMux.ServeHTTP(rec, req)
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("customMux unauthenticated GET /api/v1/updates/status = %d, want 401", rec.Code)
	}
}

func extractStandaloneCSRF(t *testing.T, html string) string {
	t.Helper()
	const marker = `<meta name="csrf-token" content="`
	idx := strings.Index(html, marker)
	if idx < 0 {
		t.Fatalf("csrf-token meta tag not found in HTML")
	}
	rest := html[idx+len(marker):]
	end := strings.IndexByte(rest, '"')
	if end < 0 {
		t.Fatalf("malformed csrf-token meta tag")
	}
	return rest[:end]
}
