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
	"time"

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

	// Hosted snooze & preferences endpoints -> 403 Forbidden (disabled in ModeServer)
	csrfCookie := "test-csrf-token"
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/v1/updates/snooze", `{"version":"v0.4.0"}`},
		{"/api/v1/updates/preferences", `{"auto_check_disabled":true}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-CSRF-Token", csrfCookie)
		req.AddCookie(&http.Cookie{Name: "__Host-metis_session", Value: rawTok})
		req.AddCookie(&http.Cookie{Name: "__Host-metis_csrf", Value: csrfCookie})
		if rec := env.serve(req); rec.Code != http.StatusForbidden {
			t.Fatalf("hosted POST %s = %d, want 403 (body=%s)", tc.path, rec.Code, rec.Body.String())
		}
	}

	if _, _, derr := env.server.RunDailyUpdateCheck(ctx); derr == nil {
		t.Fatal("expected RunDailyUpdateCheck to fail closed in ModeServer")
	}

	// Hosted settings_account HTML must NOT render updater section or script
	pageReq := httptest.NewRequest(http.MethodGet, "/w/"+ws.Slug+"/settings/account", nil)
	pageReq.AddCookie(&http.Cookie{Name: "__Host-metis_session", Value: rawTok})
	pageRec := env.serve(pageReq)
	if pageRec.Code != http.StatusOK {
		t.Fatalf("GET /w/%s/settings/account = %d, want 200", ws.Slug, pageRec.Code)
	}
	body := pageRec.Body.String()
	if strings.Contains(body, `id="updater-panel"`) || strings.Contains(body, `blocks/updater/index.js`) || strings.Contains(body, `id="updater-install-btn"`) {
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
	if !strings.Contains(accHTML, `id="updater-panel"`) || !strings.Contains(accHTML, `blocks/updater/index.js`) || !strings.Contains(accHTML, `autocomplete="name"`) || !strings.Contains(accHTML, `id="updater-install-btn">Update now</button>`) {
		t.Fatalf("standalone settings_account missing updater panel/Update now button/script or autocomplete=\"name\"")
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

func TestUpdaterDailyCheckSnoozePreferencesAndVersionBump(t *testing.T) {
	pub, _, err := ed25519.GenerateKey(rand.Reader)
	if err != nil {
		t.Fatalf("GenerateKey: %v", err)
	}
	pubB64 := base64.StdEncoding.EncodeToString(pub)

	latestTag := "v0.4.0"
	var releaseRequests int
	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/crueber/metis/releases/latest" {
			http.NotFound(w, r)
			return
		}
		releaseRequests++
		assetName := fmt.Sprintf("metis-desktop-%s-darwin-arm64.tar.gz", latestTag)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name":     latestTag,
			"published_at": "2026-12-05T00:00:00Z",
			"html_url":     "https://github.com/crueber/metis/releases/tag/" + latestTag,
			"body":         "Desktop release",
			"assets": []map[string]any{
				{"name": assetName, "size": 1024, "browser_download_url": ghSrv.URL + "/dl/" + assetName},
				{"name": "SHA256SUMS", "size": 64, "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS"},
				{"name": "SHA256SUMS.sig", "size": 64, "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS.sig"},
			},
		})
	}))
	defer ghSrv.Close()

	appsDir := t.TempDir()
	exePath := filepath.Join(appsDir, "Metis.app", "Contents", "MacOS", "metis-desktop")
	if err := os.MkdirAll(filepath.Dir(exePath), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(exePath, []byte("desktop-bin"), 0o755); err != nil {
		t.Fatal(err)
	}

	statePath := filepath.Join(t.TempDir(), "updater_state.json")
	env := newTestEnv(t, true, true)
	env.server.RegisterUpdaterRoutes(nil)

	cfg := UpdaterConfig{
		Kind:             updater.KindDesktop,
		CurrentVersion:   "v0.3.0",
		ExePath:          exePath,
		APIBaseURL:       ghSrv.URL,
		PubKeyOverride:   pubB64,
		GOOS:             "darwin",
		GOARCH:           "arm64",
		AllowLoopbackFor: true,
		StatePath:        statePath,
		CanRestart:       true,
	}
	env.server.SetUpdaterConfig(cfg)

	accRec := env.serve(httptest.NewRequest(http.MethodGet, "/w/local/settings/account", nil))
	if accRec.Code != http.StatusOK {
		t.Fatalf("GET settings/account = %d", accRec.Code)
	}
	csrf := extractStandaloneCSRF(t, accRec.Body.String())

	// Snooze before any update is known -> 409 Conflict
	emptySnooze := httptest.NewRequest(http.MethodPost, "/api/v1/updates/snooze", strings.NewReader("{}"))
	emptySnooze.Header.Set("Content-Type", "application/json")
	emptySnooze.Header.Set("X-CSRF-Token", csrf)
	if rec := env.serve(emptySnooze); rec.Code != http.StatusConflict {
		t.Fatalf("snooze with no pending update = %d, want 409", rec.Code)
	}

	// First daily check queries GitHub once and surfaces ShouldNotify=true
	ctx := context.Background()
	st, notify, err := env.server.RunDailyUpdateCheck(ctx)
	if err != nil {
		t.Fatalf("RunDailyUpdateCheck 1: %v", err)
	}
	if !notify || !st.ShouldNotify || !st.CanRestart || st.NextCheckAt == nil {
		t.Fatalf("unexpected daily check result: notify=%v st=%+v", notify, st)
	}
	if releaseRequests != 1 {
		t.Fatalf("releaseRequests = %d, want 1", releaseRequests)
	}

	// Second daily check within 24h makes zero outbound requests
	env.advance(12 * time.Hour)
	_, notify2, err := env.server.RunDailyUpdateCheck(ctx)
	if err != nil {
		t.Fatalf("RunDailyUpdateCheck 2: %v", err)
	}
	if notify2 || releaseRequests != 1 {
		t.Fatalf("expected second check within 24h to be skipped (notify=%v requests=%d)", notify2, releaseRequests)
	}

	// POST /api/v1/updates/snooze suppresses notification until next check
	snoozeReq := httptest.NewRequest(http.MethodPost, "/api/v1/updates/snooze", strings.NewReader("{}"))
	snoozeReq.Header.Set("Content-Type", "application/json")
	snoozeReq.Header.Set("X-CSRF-Token", csrf)
	snoozeRec := env.serve(snoozeReq)
	if snoozeRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/updates/snooze = %d (%s)", snoozeRec.Code, snoozeRec.Body.String())
	}
	var snoozedStatus UpdateStatus
	if err := json.Unmarshal(snoozeRec.Body.Bytes(), &snoozedStatus); err != nil {
		t.Fatal(err)
	}
	if snoozedStatus.ShouldNotify || snoozedStatus.SnoozedVersion != "v0.4.0" || snoozedStatus.SnoozedUntil == nil {
		t.Fatalf("expected active snooze, got %+v", snoozedStatus)
	}

	// Reloading SetUpdaterConfig with same version preserves persisted snooze
	env.server.SetUpdaterConfig(cfg)
	statusRec := env.serve(httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil))
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/updates/status = %d", statusRec.Code)
	}
	var reloadedStatus UpdateStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &reloadedStatus); err != nil {
		t.Fatal(err)
	}
	if reloadedStatus.ShouldNotify || reloadedStatus.SnoozedVersion != "v0.4.0" {
		t.Fatalf("expected persisted snooze after reload, got %+v", reloadedStatus)
	}

	// Manual POST /api/v1/updates/check clears snooze and re-surfaces notification
	checkReq := httptest.NewRequest(http.MethodPost, "/api/v1/updates/check", strings.NewReader("{}"))
	checkReq.Header.Set("Content-Type", "application/json")
	checkReq.Header.Set("X-CSRF-Token", csrf)
	checkRec := env.serve(checkReq)
	if checkRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/updates/check = %d (%s)", checkRec.Code, checkRec.Body.String())
	}
	var manualStatus UpdateStatus
	if err := json.Unmarshal(checkRec.Body.Bytes(), &manualStatus); err != nil {
		t.Fatal(err)
	}
	if !manualStatus.ShouldNotify || manualStatus.SnoozedVersion != "" || manualStatus.SnoozedUntil != nil {
		t.Fatalf("expected manual check to clear snooze and notify, got %+v", manualStatus)
	}

	// Re-snooze v0.4.0, then simulate restart into v0.4.0 -> stale update & snooze cleared
	snoozeReq2 := httptest.NewRequest(http.MethodPost, "/api/v1/updates/snooze", strings.NewReader("{}"))
	snoozeReq2.Header.Set("Content-Type", "application/json")
	snoozeReq2.Header.Set("X-CSRF-Token", csrf)
	if rec := env.serve(snoozeReq2); rec.Code != http.StatusOK {
		t.Fatalf("re-snooze = %d", rec.Code)
	}

	bumpedCfg := cfg
	bumpedCfg.CurrentVersion = "v0.4.0"
	env.server.SetUpdaterConfig(bumpedCfg)
	bumpedRec := env.serve(httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil))
	var bumpedStatus UpdateStatus
	if err := json.Unmarshal(bumpedRec.Body.Bytes(), &bumpedStatus); err != nil {
		t.Fatal(err)
	}
	if bumpedStatus.ShouldNotify || (bumpedStatus.LastCheck != nil && bumpedStatus.LastCheck.UpdateAvailable) || bumpedStatus.SnoozedVersion != "" {
		t.Fatalf("expected version bump to clear stale update availability & snooze, got %+v", bumpedStatus)
	}

	// Disable automatic daily checks via POST /api/v1/updates/preferences
	prefReq := httptest.NewRequest(http.MethodPost, "/api/v1/updates/preferences", strings.NewReader(`{"auto_check_disabled":true}`))
	prefReq.Header.Set("Content-Type", "application/json")
	prefReq.Header.Set("X-CSRF-Token", csrf)
	prefRec := env.serve(prefReq)
	if prefRec.Code != http.StatusOK {
		t.Fatalf("POST /api/v1/updates/preferences = %d (%s)", prefRec.Code, prefRec.Body.String())
	}
	var prefStatus UpdateStatus
	if err := json.Unmarshal(prefRec.Body.Bytes(), &prefStatus); err != nil {
		t.Fatal(err)
	}
	if !prefStatus.AutoCheckDisabled || prefStatus.NextCheckAt != nil {
		t.Fatalf("expected auto_check_disabled=true and nil next_check_at, got %+v", prefStatus)
	}

	// Even after advancing 48h, RunDailyUpdateCheck skips outbound requests
	beforeCalls := releaseRequests
	env.advance(48 * time.Hour)
	_, notifyAfterDisable, err := env.server.RunDailyUpdateCheck(ctx)
	if err != nil {
		t.Fatalf("RunDailyUpdateCheck disabled: %v", err)
	}
	if notifyAfterDisable || releaseRequests != beforeCalls {
		t.Fatalf("expected daily check skipped when disabled (notify=%v calls=%d->%d)", notifyAfterDisable, beforeCalls, releaseRequests)
	}
}

func TestUpdaterDisabledWhenManagedExternally(t *testing.T) {
	var outboundRequests int
	ghSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		outboundRequests++
		http.NotFound(w, r)
	}))
	defer ghSrv.Close()

	env := newTestEnv(t, true, true)
	env.server.RegisterUpdaterRoutes(nil)
	env.server.SetUpdaterConfig(UpdaterConfig{
		Kind:             updater.KindDesktop,
		CurrentVersion:   "v0.3.0",
		APIBaseURL:       ghSrv.URL,
		GOOS:             "windows",
		GOARCH:           "amd64",
		AllowLoopbackFor: true,
		CanRestart:       false,
		ManagedBy:        updater.ManagedByMicrosoftStore,
	})

	// GET /api/v1/updates/status returns 200 with enabled=false, managed_by="Microsoft Store", auto_check_disabled=true.
	statusReq := httptest.NewRequest(http.MethodGet, "/api/v1/updates/status", nil)
	statusRec := env.serve(statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/updates/status = %d, want 200 (%s)", statusRec.Code, statusRec.Body.String())
	}
	var st UpdateStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &st); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if st.Enabled || st.ManagedBy != updater.ManagedByMicrosoftStore || !st.AutoCheckDisabled || st.CanRestart {
		t.Fatalf("unexpected managed status: %+v", st)
	}

	// Obtain standalone CSRF token.
	accRec := env.serve(httptest.NewRequest(http.MethodGet, "/w/local/settings/account", nil))
	if accRec.Code != http.StatusOK {
		t.Fatalf("GET /w/local/settings/account = %d (%s)", accRec.Code, accRec.Body.String())
	}
	csrf := extractStandaloneCSRF(t, accRec.Body.String())

	// All 4 mutating endpoints fail closed with 403 and updates_managed_externally.
	for _, tc := range []struct {
		path string
		body string
	}{
		{"/api/v1/updates/check", `{}`},
		{"/api/v1/updates/apply", `{}`},
		{"/api/v1/updates/snooze", `{"version":"v0.4.0"}`},
		{"/api/v1/updates/preferences", `{"auto_check_disabled":false}`},
	} {
		req := httptest.NewRequest(http.MethodPost, tc.path, strings.NewReader(tc.body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json")
		req.Header.Set("X-CSRF-Token", csrf)
		rec := env.serve(req)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("POST %s = %d, want 403 (body=%s)", tc.path, rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "updates_managed_externally") {
			t.Fatalf("POST %s expected updates_managed_externally error code, got %s", tc.path, rec.Body.String())
		}
	}

	// RunDailyUpdateCheck makes 0 outbound HTTP requests and does not notify.
	dailyStatus, shouldNotify, err := env.server.RunDailyUpdateCheck(context.Background())
	if err != nil {
		t.Fatalf("RunDailyUpdateCheck: %v", err)
	}
	if shouldNotify || dailyStatus.Enabled || dailyStatus.ManagedBy != updater.ManagedByMicrosoftStore || !dailyStatus.AutoCheckDisabled {
		t.Fatalf("unexpected RunDailyUpdateCheck result: notify=%v status=%+v", shouldNotify, dailyStatus)
	}
	if outboundRequests != 0 {
		t.Fatalf("expected 0 outbound HTTP requests, got %d", outboundRequests)
	}
}
