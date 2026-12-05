package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestDesktopUpdaterQuitBridgeAndConfig(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()
	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "v0.1.0", "abc123")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	// Obtain valid standalone CSRF token from rendered root page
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
	csrf := rest[:strings.IndexByte(rest, '"')]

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
