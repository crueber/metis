package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/server"
	"git.packden.us/crueber/metis/internal/updater"
)

func extractDesktopCSRFForUpdaterTest(t *testing.T, handler http.Handler) string {
	t.Helper()
	rootReq := httptest.NewRequest(http.MethodGet, "wails://wails/", nil)
	rootRec := httptest.NewRecorder()
	handler.ServeHTTP(rootRec, rootReq)
	if rootRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d", rootRec.Code)
	}
	const marker = `<meta name="csrf-token" content="`
	body := rootRec.Body.String()
	idx := strings.Index(body, marker)
	if idx < 0 {
		t.Fatalf("csrf-token meta not found")
	}
	rest := body[idx+len(marker):]
	return rest[:strings.IndexByte(rest, '"')]
}

func TestDesktopUpdaterQuitBridgeAndConfig(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "v0.1.0", "abc123")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	var quitCalled atomic.Bool
	handler := newDesktopHandlerWithBridgesAndQuit(
		standaloneApp,
		nil,
		nil,
		func(string) error { return nil },
		func(string) error { return nil },
		func() error { return nil },
		nil,
		nil,
		func() { quitCalled.Store(true) },
	)

	csrf := extractDesktopCSRFForUpdaterTest(t, handler)

	// /api/v1/updates/status reflects CanRestart=true configured by configureDesktopUpdater
	statusReq := httptest.NewRequest(http.MethodGet, "wails://wails/api/v1/updates/status", nil)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/updates/status = %d (%s)", statusRec.Code, statusRec.Body.String())
	}
	var statusPayload server.UpdateStatus
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusPayload); err != nil {
		t.Fatalf("decode status: %v", err)
	}
	if !statusPayload.CanRestart {
		t.Fatalf("expected CanRestart=true in desktop mode")
	}

	// GET rejected 405
	getReq := httptest.NewRequest(http.MethodGet, "wails://wails/_desktop/updates/quit", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /_desktop/updates/quit = %d, want 405", getRec.Code)
	}

	// POST without CSRF rejected 403
	noCSRF := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/quit", strings.NewReader("{}"))
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /_desktop/updates/quit without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// POST with bad Sec-Fetch-Site rejected 403
	crossSite := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/quit", strings.NewReader("{}"))
	crossSite.Header.Set("X-CSRF-Token", csrf)
	crossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	crossRec := httptest.NewRecorder()
	handler.ServeHTTP(crossRec, crossSite)
	if crossRec.Code != http.StatusForbidden {
		t.Fatalf("POST /_desktop/updates/quit cross-site = %d, want 403", crossRec.Code)
	}

	// POST /_desktop/updates/restart returns 503 when restart hook is nil
	unavailRestart := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/restart", strings.NewReader("{}"))
	unavailRestart.Header.Set("X-CSRF-Token", csrf)
	unavailRestart.Header.Set("Sec-Fetch-Site", "same-origin")
	unavailRec := httptest.NewRecorder()
	handler.ServeHTTP(unavailRec, unavailRestart)
	if unavailRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("POST /_desktop/updates/restart without hook = %d, want 503", unavailRec.Code)
	}

	// Valid POST triggers quit hook
	validReq := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/quit", strings.NewReader("{}"))
	validReq.Header.Set("X-CSRF-Token", csrf)
	validReq.Header.Set("Sec-Fetch-Site", "same-origin")
	validRec := httptest.NewRecorder()
	handler.ServeHTTP(validRec, validReq)
	if validRec.Code != http.StatusOK || !strings.Contains(validRec.Body.String(), `"quitting":true`) {
		t.Fatalf("valid POST /_desktop/updates/quit = %d (%s)", validRec.Code, validRec.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if quitCalled.Load() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !quitCalled.Load() {
		t.Fatal("expected quit callback to be invoked")
	}
}

func TestDesktopUpdaterRestartBridgeAndCoordinator(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "v0.1.0", "abc123")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	var relaunchCalls atomic.Int32
	var relaunchedTarget string
	coord := newDesktopRestartCoordinator(func(targetPath string, isBundle bool) error {
		relaunchCalls.Add(1)
		relaunchedTarget = targetPath
		return nil
	})
	// Executing before arming is a no-op.
	coord.Execute()
	if relaunchCalls.Load() != 0 {
		t.Fatalf("expected no relaunch before arming")
	}

	var quitCalled atomic.Bool
	handler := newDesktopHandlerWithBridgesAndLifecycle(
		standaloneApp,
		nil,
		nil,
		func(string) error { return nil },
		func(string) error { return nil },
		func() error { return nil },
		nil,
		nil,
		func() { quitCalled.Store(true) },
		coord.Arm,
	)

	csrf := extractDesktopCSRFForUpdaterTest(t, handler)

	// GET rejected 405
	getReq := httptest.NewRequest(http.MethodGet, "wails://wails/_desktop/updates/restart", nil)
	getRec := httptest.NewRecorder()
	handler.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /_desktop/updates/restart = %d, want 405", getRec.Code)
	}

	// POST without CSRF rejected 403
	noCSRF := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/restart", strings.NewReader("{}"))
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRF)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("POST /_desktop/updates/restart without CSRF = %d, want 403", noCSRFRec.Code)
	}

	// Valid POST arms restart and calls quitApp
	validReq := httptest.NewRequest(http.MethodPost, "wails://wails/_desktop/updates/restart", strings.NewReader("{}"))
	validReq.Header.Set("X-CSRF-Token", csrf)
	validReq.Header.Set("Sec-Fetch-Site", "same-origin")
	validRec := httptest.NewRecorder()
	handler.ServeHTTP(validRec, validReq)
	if validRec.Code != http.StatusOK || !strings.Contains(validRec.Body.String(), `"restarting":true`) {
		t.Fatalf("valid POST /_desktop/updates/restart = %d (%s)", validRec.Code, validRec.Body.String())
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if quitCalled.Load() {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}
	if !quitCalled.Load() {
		t.Fatal("expected quit callback to be invoked on restart")
	}

	// Execute runs once even if invoked both in PostShutdown and fallback after Run().
	coord.Execute()
	coord.Execute()
	if relaunchCalls.Load() != 1 || relaunchedTarget == "" {
		t.Fatalf("expected 1 relaunch call with non-empty target, got calls=%d target=%q", relaunchCalls.Load(), relaunchedTarget)
	}
}

func TestOpenDesktopStandaloneAppWithRetryAndEnvHelpers(t *testing.T) {
	ctx := context.Background()
	var openCalls int
	var cleanupCalls int

	gotApp, err := openDesktopStandaloneAppWithRetry(
		ctx,
		"/tmp/data",
		"v0.2.0",
		"abc",
		true,
		func(context.Context, string, string, string) (*app.App, error) {
			openCalls++
			if openCalls < 3 {
				return nil, errors.New("store open: database locked by another Metis instance")
			}
			return &app.App{}, nil
		},
		func(string) { cleanupCalls++ },
		time.Second,
		10*time.Millisecond,
	)
	if err != nil || gotApp == nil {
		t.Fatalf("expected retry to succeed, got app=%v err=%v", gotApp, err)
	}
	if openCalls != 3 || cleanupCalls < 3 {
		t.Fatalf("expected 3 open calls and >=3 cleanups, got open=%d cleanup=%d", openCalls, cleanupCalls)
	}

	// Non-lock error fails immediately without retries.
	var nonLockCalls int
	_, err = openDesktopStandaloneAppWithRetry(
		ctx,
		"/tmp/data",
		"v0.2.0",
		"abc",
		true,
		func(context.Context, string, string, string) (*app.App, error) {
			nonLockCalls++
			return nil, errors.New("permission denied")
		},
		nil,
		time.Second,
		10*time.Millisecond,
	)
	if err == nil || nonLockCalls != 1 {
		t.Fatalf("expected immediate failure on non-lock error, calls=%d err=%v", nonLockCalls, err)
	}

	t.Setenv(restartFromPIDEnv, "99999")
	env := childRestartEnv(4242)
	var found int
	for _, entry := range env {
		if strings.HasPrefix(entry, restartFromPIDEnv+"=") {
			found++
			if entry != restartFromPIDEnv+"=4242" {
				t.Fatalf("unexpected restart env entry %q", entry)
			}
		}
	}
	if found != 1 {
		t.Fatalf("expected exactly 1 %s entry, got %d", restartFromPIDEnv, found)
	}

	args := filterRestartArgs([]string{"-psn_0_12345", "", "--foo", "bar"})
	if len(args) != 2 || args[0] != "--foo" || args[1] != "bar" {
		t.Fatalf("unexpected filtered args: %v", args)
	}
}

func TestDesktopUpdateSchedulerEmitsEvent(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "v0.3.0", "abc123")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	var ghSrv *httptest.Server
	ghSrv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/repos/crueber/metis/releases/latest" {
			http.NotFound(w, r)
			return
		}
		assetName := fmt.Sprintf("metis-desktop-v0.4.0-%s-%s.tar.gz", "darwin", "arm64")
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"tag_name": "v0.4.0",
			"assets": []map[string]any{
				{"name": assetName, "size": 1024, "browser_download_url": ghSrv.URL + "/dl/" + assetName},
				{"name": "SHA256SUMS", "size": 64, "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS"},
				{"name": "SHA256SUMS.sig", "size": 64, "browser_download_url": ghSrv.URL + "/dl/SHA256SUMS.sig"},
			},
		})
	}))
	defer ghSrv.Close()

	statePath := filepath.Join(dataDir, "updater_state.json")
	standaloneApp.Server().SetUpdaterConfig(server.UpdaterConfig{
		Kind:             updater.KindDesktop,
		CurrentVersion:   "v0.3.0",
		APIBaseURL:       ghSrv.URL,
		GOOS:             "darwin",
		GOARCH:           "arm64",
		AllowLoopbackFor: true,
		StatePath:        statePath,
		CanRestart:       true,
	})

	schedCtx, cancel := context.WithCancel(ctx)
	defer cancel()

	emittedCh := make(chan string, 1)
	go startDesktopUpdateScheduler(schedCtx, standaloneApp, func(ev string, payload any) {
		select {
		case emittedCh <- ev:
		default:
		}
		cancel()
	}, 5*time.Millisecond, time.Hour)

	select {
	case ev := <-emittedCh:
		if ev != "metis:update-available" {
			t.Fatalf("emitted event = %q, want metis:update-available", ev)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("timed out waiting for metis:update-available event")
	}

	if _, err := os.Stat(statePath); err != nil {
		t.Fatalf("expected persisted state at %s: %v", statePath, err)
	}
}
