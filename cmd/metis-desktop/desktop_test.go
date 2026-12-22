package main

import (
	"archive/zip"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"git.packden.us/crueber/metis/internal/realtime"
)

func TestResolveDataDir(t *testing.T) {
	t.Run("override via METIS_DATA_DIR", func(t *testing.T) {
		got, err := resolveDataDir(
			func(k string) string {
				if k == "METIS_DATA_DIR" {
					return "/custom/metis-data"
				}
				return ""
			},
			func() (string, error) {
				t.Fatal("userConfigDir should not be called when METIS_DATA_DIR is set")
				return "", nil
			},
		)
		if err != nil {
			t.Fatalf("resolveDataDir: %v", err)
		}
		if got != "/custom/metis-data" {
			t.Fatalf("got %q, want /custom/metis-data", got)
		}
	})

	t.Run("defaults to UserConfigDir/Metis", func(t *testing.T) {
		got, err := resolveDataDir(
			func(string) string { return "" },
			func() (string, error) { return "/Users/test/Library/Application Support", nil },
		)
		if err != nil {
			t.Fatalf("resolveDataDir: %v", err)
		}
		want := filepath.Join("/Users/test/Library/Application Support", "Metis")
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	})

	t.Run("propagates UserConfigDir error", func(t *testing.T) {
		_, err := resolveDataDir(
			func(string) string { return "" },
			func() (string, error) { return "", errors.New("no config dir") },
		)
		if err == nil {
			t.Fatal("expected error, got nil")
		}
	})
}

func TestDesktopZeroPortInProcessAssetHandler(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() {
		if err := standaloneApp.Close(ctx); err != nil {
			t.Fatalf("standaloneApp.Close: %v", err)
		}
	}()

	if standaloneApp.OwnerPrincipal() == nil {
		t.Fatal("expected bootstrapped standalone OwnerPrincipal")
	}
	if standaloneApp.OwnerWorkspace() == nil {
		t.Fatal("expected bootstrapped standalone OwnerWorkspace")
	}
	if err := standaloneApp.Run(ctx); err == nil {
		t.Fatal("expected standalone App.Run to refuse binding TCP listeners")
	}

	opts := newWailsOptions(standaloneApp, func(string) error { return nil }, func(string) error { return nil }, func() error { return nil }, nil)
	if opts.Assets.Handler == nil {
		t.Fatal("expected Wails AssetOptions.Handler to be wired")
	}
	if len(opts.Icon) < 8 || !bytes.Equal(opts.Icon[:8], []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n'}) {
		t.Fatalf("expected valid embedded PNG desktop icon, got %d bytes", len(opts.Icon))
	}
	if opts.Linux.ApplicationID != "us.packden.metis.desktop" || opts.Linux.ProgramName != "metis-desktop" {
		t.Fatalf("unexpected Linux desktop options: %+v", opts.Linux)
	}

	homePath := standaloneApp.DefaultHomePath()
	if homePath != "/w/"+standaloneApp.OwnerWorkspace().Slug+"/home" {
		t.Fatalf("DefaultHomePath() = %q, want /w/%s/home", homePath, standaloneApp.OwnerWorkspace().Slug)
	}
	winOpts := mainWindowOptions(homePath)
	if winOpts.Title != "Metis" || winOpts.Width != 1280 || winOpts.Height != 800 || winOpts.MinWidth != 360 || winOpts.MinHeight != 540 || winOpts.URL != homePath {
		t.Fatalf("unexpected window options: %+v", winOpts)
	}

	// Verify /healthz in-process over wails:// without opening any TCP port
	healthReq := httptest.NewRequest(http.MethodGet, "wails://wails/healthz", nil)
	healthRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(healthRec, healthReq)
	if healthRec.Code != http.StatusOK {
		t.Fatalf("GET /healthz status = %d, want 200", healthRec.Code)
	}
	if strings.TrimSpace(healthRec.Body.String()) != "ok" {
		t.Fatalf("GET /healthz body = %q, want ok", healthRec.Body.String())
	}

	// Verify GET / resolves through wailsRedirectHandler directly to 200 OK HTML (never 303 "See Other.")
	rootReq := httptest.NewRequest(http.MethodGet, "wails://wails/", nil)
	rootRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(rootRec, rootReq)
	if rootRec.Code != http.StatusOK {
		t.Fatalf("GET / status = %d, want 200 (body=%q)", rootRec.Code, rootRec.Body.String())
	}
	if strings.Contains(rootRec.Body.String(), "See Other") {
		t.Fatalf("GET / returned redirect fallback HTML instead of resolved page")
	}

	// Verify in-process op mutation emits "metis:realtime" to the local Wails sink with zero TCP ports
	type emittedEvent struct {
		name    string
		payload realtime.Frame
	}
	var mu sync.Mutex
	var events []emittedEvent
	unsub := standaloneApp.RegisterLocalRealtimeSink(func(ev string, payload any) {
		frame, ok := payload.(realtime.Frame)
		if !ok {
			return
		}
		mu.Lock()
		events = append(events, emittedEvent{name: ev, payload: frame})
		mu.Unlock()
	})
	defer unsub()

	ws := standaloneApp.OwnerWorkspace()
	owner := standaloneApp.OwnerPrincipal()
	pages, err := standaloneApp.Store().ListSidebarPages(ctx, ws.ID, owner.UserID)
	if err != nil || len(pages) == 0 {
		t.Fatalf("expected bootstrapped page, got %d err=%v", len(pages), err)
	}
	pageID := pages[0].ID

	opsBody, _ := json.Marshal(map[string]any{
		"base_version": pages[0].Version,
		"atomic":       true,
		"ops": []map[string]any{
			{
				"op_id":    "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c01",
				"kind":     "insert_block",
				"block_id": "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c02",
				"type":     "paragraph",
				"props": map[string]any{
					"text": []map[string]any{{"t": "text", "v": "Desktop in-process realtime check"}},
				},
			},
		},
	})
	opsReq := httptest.NewRequest(http.MethodPost, "wails://wails/api/v1/pages/"+pageID+"/ops", bytes.NewReader(opsBody))
	opsReq.Header.Set("Content-Type", "application/json")
	opsReq.Header.Set("Idempotency-Key", "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c99")
	opsRec := httptest.NewRecorder()
	opts.Assets.Handler.ServeHTTP(opsRec, opsReq)
	if opsRec.Code != http.StatusOK {
		t.Fatalf("POST /ops status = %d, want 200 (body=%s)", opsRec.Code, opsRec.Body.String())
	}

	mu.Lock()
	defer mu.Unlock()
	foundRealtime := false
	for _, ev := range events {
		if ev.name == "metis:realtime" && ev.payload.Type == realtime.FrameInv && ev.payload.Topic == "page:"+pageID {
			foundRealtime = true
			break
		}
	}
	if !foundRealtime {
		t.Fatalf("expected metis:realtime inv frame for page:%s, got events: %+v", pageID, events)
	}
}

func TestWailsRedirectHandlerFollowsRedirectsAndPreservesCookies(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() {
		if err := standaloneApp.Close(ctx); err != nil {
			t.Fatalf("standaloneApp.Close: %v", err)
		}
	}()

	h := newDesktopHandler(standaloneApp, func(string) error { return nil }, func(string) error { return nil }, func() error { return nil }, nil, nil)
	ws := standaloneApp.OwnerWorkspace()
	owner := standaloneApp.OwnerPrincipal()
	pages, err := standaloneApp.Store().ListSidebarPages(ctx, ws.ID, owner.UserID)
	if err != nil || len(pages) == 0 {
		t.Fatalf("expected bootstrapped page, got %d err=%v", len(pages), err)
	}
	pg := pages[0]

	// 1. GET / -> 303 -> /w/{ws}/home -> 200 OK HTML
	recRoot := httptest.NewRecorder()
	reqRoot := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/", nil)
	reqRoot.Header.Set("Accept", "text/html,application/xhtml+xml")
	h.ServeHTTP(recRoot, reqRoot)
	if recRoot.Code != http.StatusOK || !strings.Contains(recRoot.Body.String(), "<html") {
		t.Fatalf("GET / expected 200 HTML, got %d (%q)", recRoot.Code, recRoot.Body.String())
	}

	// 2. GET /w/{ws}/settings -> 302 -> /w/{ws}/settings/account -> 200 OK HTML
	recSettings := httptest.NewRecorder()
	reqSettings := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/w/"+ws.Slug+"/settings", nil)
	reqSettings.Header.Set("Accept", "text/html")
	h.ServeHTTP(recSettings, reqSettings)
	if recSettings.Code != http.StatusOK || !strings.Contains(recSettings.Body.String(), "Account") {
		t.Fatalf("GET /w/%s/settings expected 200 Account HTML, got %d", ws.Slug, recSettings.Code)
	}

	// 3. GET /p/{slug} -> 303 -> /w/{ws}/p/{id} -> 200 OK HTML
	recLegacyPage := httptest.NewRecorder()
	reqLegacyPage := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/p/"+pg.Slug, nil)
	h.ServeHTTP(recLegacyPage, reqLegacyPage)
	if recLegacyPage.Code != http.StatusOK || !strings.Contains(recLegacyPage.Body.String(), "<html") {
		t.Fatalf("GET /p/%s expected 200 HTML, got %d", pg.Slug, recLegacyPage.Code)
	}

	// 4. Form POST /w/{ws}/settings/account -> 303 -> GET /w/{ws}/settings/account?notice=profile_saved -> 200 OK HTML
	form := url.Values{"action": {"profile"}, "display_name": {"Desktop Owner"}, "timezone": {"UTC"}}
	reqPost := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/w/"+ws.Slug+"/settings/account", strings.NewReader(form.Encode()))
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.Header.Set("Origin", "wails://wails.localhost")
	recPost := httptest.NewRecorder()
	h.ServeHTTP(recPost, reqPost)
	if recPost.Code != http.StatusOK || !strings.Contains(recPost.Body.String(), "Desktop Owner") {
		t.Fatalf("POST /settings/account expected 200 HTML with updated display name, got %d (%q)", recPost.Code, recPost.Body.String())
	}

	// 5. Unit checks on hop semantics: Set-Cookie preservation, 307 method/body preservation, max 5 hops, JSON & external bypass
	t.Run("cookie_307_cap_and_bypasses", func(t *testing.T) {
		mux := http.NewServeMux()
		mux.HandleFunc("/hop1", func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "step", Value: "one", Path: "/"})
			http.Redirect(w, r, "/hop2?ok=1", http.StatusSeeOther)
		})
		mux.HandleFunc("/hop2", func(w http.ResponseWriter, r *http.Request) {
			http.SetCookie(w, &http.Cookie{Name: "step2", Value: "two", Path: "/"})
			c, _ := r.Cookie("step")
			val := ""
			if c != nil {
				val = c.Value
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("method=" + r.Method + " query=" + r.URL.RawQuery + " cookie=" + val))
		})
		mux.HandleFunc("/preserve307", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/echo307", http.StatusTemporaryRedirect)
		})
		mux.HandleFunc("/echo307", func(w http.ResponseWriter, r *http.Request) {
			b, _ := io.ReadAll(r.Body)
			_, _ = w.Write([]byte(r.Method + ":" + string(b)))
		})
		mux.HandleFunc("/loop", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/loop", http.StatusFound)
		})
		mux.HandleFunc("/external", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://example.com/out", http.StatusFound)
		})
		mux.HandleFunc("/api/v1/redirect", func(w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "/hop2", http.StatusSeeOther)
		})

		wrapped := wailsRedirectHandler(mux)

		// POST -> 303 -> 200 preserves cookies across hops and converts POST to GET
		r1 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/hop1", strings.NewReader("ignored=body"))
		w1 := httptest.NewRecorder()
		wrapped.ServeHTTP(w1, r1)
		if w1.Code != http.StatusOK || w1.Body.String() != "method=GET query=ok=1 cookie=one" {
			t.Fatalf("hop1 result = %d %q", w1.Code, w1.Body.String())
		}
		if len(w1.Result().Cookies()) != 2 {
			t.Fatalf("expected 2 Set-Cookie headers preserved, got %d", len(w1.Result().Cookies()))
		}

		// 307 preserves method & body
		r307 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/preserve307", strings.NewReader("payload=keep"))
		w307 := httptest.NewRecorder()
		wrapped.ServeHTTP(w307, r307)
		if w307.Code != http.StatusOK || w307.Body.String() != "POST:payload=keep" {
			t.Fatalf("307 result = %d %q", w307.Code, w307.Body.String())
		}

		// Max 5 hops stops loop cleanly
		rLoop := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/loop", nil)
		wLoop := httptest.NewRecorder()
		wrapped.ServeHTTP(wLoop, rLoop)
		if wLoop.Code != http.StatusFound {
			t.Fatalf("loop result = %d, want 302 after max hops", wLoop.Code)
		}

		// External Location is never followed in-process
		rExt := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/external", nil)
		wExt := httptest.NewRecorder()
		wrapped.ServeHTTP(wExt, rExt)
		if wExt.Code != http.StatusFound || wExt.Header().Get("Location") != "https://example.com/out" {
			t.Fatalf("external result = %d loc=%q", wExt.Code, wExt.Header().Get("Location"))
		}

		// /api/ requests bypass redirect interception
		rAPI := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/redirect", nil)
		wAPI := httptest.NewRecorder()
		wrapped.ServeHTTP(wAPI, rAPI)
		if wAPI.Code != http.StatusSeeOther {
			t.Fatalf("/api bypass result = %d, want 303", wAPI.Code)
		}
	})
}

func TestDesktopOpenFileHandler(t *testing.T) {
	ctx := context.Background()
	dataDir := t.TempDir()

	standaloneApp, err := newDesktopStandaloneApp(ctx, dataDir, "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	ws := standaloneApp.OwnerWorkspace()
	owner := standaloneApp.OwnerPrincipal()
	pages, err := standaloneApp.Store().ListSidebarPages(ctx, ws.ID, owner.UserID)
	if err != nil || len(pages) == 0 {
		t.Fatalf("expected bootstrapped page, got %d err=%v", len(pages), err)
	}

	var openedPath string
	var tempDirs []string
	defer func() {
		for _, d := range tempDirs {
			_ = os.RemoveAll(d)
		}
	}()
	h := newDesktopHandler(standaloneApp, func(p string) error {
		openedPath = p
		return nil
	}, func(string) error { return nil }, func() error { return nil }, nil, func(d string) {
		tempDirs = append(tempDirs, d)
	})

	// Upload a plain-text file via POST /api/v1/files
	var mp bytes.Buffer
	mw := multipart.NewWriter(&mp)
	_ = mw.WriteField("page_id", pages[0].ID)
	fw, err := mw.CreateFormFile("file", "quarterly-notes.txt")
	if err != nil {
		t.Fatalf("CreateFormFile: %v", err)
	}
	_, _ = fw.Write([]byte("Metis desktop open-file payload\n"))
	_ = mw.Close()

	upReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/files", &mp)
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	upRec := httptest.NewRecorder()
	h.ServeHTTP(upRec, upReq)
	if upRec.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/files status = %d, body=%s", upRec.Code, upRec.Body.String())
	}
	var upResp struct {
		File struct {
			ID   string `json:"id"`
			Name string `json:"name"`
			URL  string `json:"url"`
		} `json:"file"`
	}
	if err := json.Unmarshal(upRec.Body.Bytes(), &upResp); err != nil {
		t.Fatalf("unmarshal upload response: %v", err)
	}

	// Open the uploaded file via POST /_desktop/open-file (requires same-origin + CSRF token, F12)
	const deskCSRF = "desktop-csrf-test-token"
	attachDesktopCSRF := func(req *http.Request) {
		req.Header.Set("Origin", "wails://wails.localhost")
		req.Header.Set("X-CSRF-Token", deskCSRF)
		req.AddCookie(&http.Cookie{Name: "metis_csrf", Value: deskCSRF})
	}
	openBody, _ := json.Marshal(map[string]string{"path": upResp.File.URL, "filename": upResp.File.Name})
	openReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(openBody))
	openReq.Header.Set("Content-Type", "application/json")
	attachDesktopCSRF(openReq)
	openRec := httptest.NewRecorder()
	h.ServeHTTP(openRec, openReq)
	if openRec.Code != http.StatusOK {
		t.Fatalf("POST /_desktop/open-file status = %d, body=%s", openRec.Code, openRec.Body.String())
	}
	if openedPath == "" || filepath.Base(openedPath) != "quarterly-notes.txt" {
		t.Fatalf("openedPath = %q, want basename quarterly-notes.txt", openedPath)
	}
	gotBytes, err := os.ReadFile(openedPath)
	if err != nil || string(gotBytes) != "Metis desktop open-file payload\n" {
		t.Fatalf("temp file content = %q err=%v", string(gotBytes), err)
	}

	// Also verify cookie-less wails:// WKWebView bridge flow using the page's HMAC-bound <meta name="csrf-token">.
	homeReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+standaloneApp.DefaultHomePath(), nil)
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, homeReq)
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET home status = %d", homeRec.Code)
	}
	const metaPrefix = `<meta name="csrf-token" content="`
	htmlBody := homeRec.Body.String()
	mi := strings.Index(htmlBody, metaPrefix)
	if mi < 0 {
		t.Fatalf("standalone HTML missing csrf-token meta tag")
	}
	rest := htmlBody[mi+len(metaPrefix):]
	endQ := strings.IndexByte(rest, '"')
	metaTok := ""
	if endQ > 0 {
		metaTok = rest[:endQ]
	}
	if metaTok == "" {
		t.Fatalf("standalone HTML rendered empty csrf-token meta tag")
	}

	// Forged token without cookie must still be rejected with 403.
	forgedReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(openBody))
	forgedReq.Header.Set("Content-Type", "application/json")
	forgedReq.Header.Set("Origin", "wails://wails.localhost")
	forgedReq.Header.Set("X-CSRF-Token", "forged-token-value")
	forgedRec := httptest.NewRecorder()
	h.ServeHTTP(forgedRec, forgedReq)
	if forgedRec.Code != http.StatusForbidden {
		t.Fatalf("forged cookie-less POST /_desktop/open-file status = %d, want 403", forgedRec.Code)
	}

	// Valid HMAC-bound meta token without cookie succeeds (matching WKWebView custom-scheme behavior).
	openedPath = ""
	wailsReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(openBody))
	wailsReq.Header.Set("Content-Type", "application/json")
	wailsReq.Header.Set("Origin", "wails://wails.localhost")
	wailsReq.Header.Set("X-CSRF-Token", metaTok)
	wailsRec := httptest.NewRecorder()
	h.ServeHTTP(wailsRec, wailsReq)
	if wailsRec.Code != http.StatusOK {
		t.Fatalf("cookie-less wails:// POST /_desktop/open-file status = %d, body=%s", wailsRec.Code, wailsRec.Body.String())
	}
	if openedPath == "" || filepath.Base(openedPath) != "quarterly-notes.txt" {
		t.Fatalf("cookie-less openedPath = %q, want quarterly-notes.txt", openedPath)
	}

	// Verify POST /_desktop/open-png validates CSRF, origin, and PNG magic bytes, writes sanitized .png temp file, and opens it.
	pngBytes := []byte{0x89, 'P', 'N', 'G', '\r', '\n', 0x1a, '\n', 0, 0, 0, 0}
	badPNGReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-png?filename=page", strings.NewReader("not-a-png"))
	badPNGReq.Header.Set("Origin", "wails://wails.localhost")
	badPNGReq.Header.Set("X-CSRF-Token", metaTok)
	badPNGRec := httptest.NewRecorder()
	h.ServeHTTP(badPNGRec, badPNGReq)
	if badPNGRec.Code != http.StatusUnsupportedMediaType {
		t.Fatalf("non-PNG POST /_desktop/open-png status = %d, want 415", badPNGRec.Code)
	}

	noCSRFPNGReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-png?filename=page", bytes.NewReader(pngBytes))
	noCSRFPNGReq.Header.Set("Origin", "wails://wails.localhost")
	noCSRFPNGRec := httptest.NewRecorder()
	h.ServeHTTP(noCSRFPNGRec, noCSRFPNGReq)
	if noCSRFPNGRec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF POST /_desktop/open-png status = %d, want 403", noCSRFPNGRec.Code)
	}

	openedPath = ""
	okPNGReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-png?filename=Architecture+Notes", bytes.NewReader(pngBytes))
	okPNGReq.Header.Set("Origin", "wails://wails.localhost")
	okPNGReq.Header.Set("X-CSRF-Token", metaTok)
	okPNGRec := httptest.NewRecorder()
	h.ServeHTTP(okPNGRec, okPNGReq)
	if okPNGRec.Code != http.StatusOK {
		t.Fatalf("valid POST /_desktop/open-png status = %d, body=%s", okPNGRec.Code, okPNGRec.Body.String())
	}
	if openedPath == "" || filepath.Base(openedPath) != "Architecture Notes.png" {
		t.Fatalf("openedPath = %q, want Architecture Notes.png", openedPath)
	}
	if gotPNG, err := os.ReadFile(openedPath); err != nil || !bytes.Equal(gotPNG, pngBytes) {
		t.Fatalf("written PNG mismatch err=%v", err)
	}

	// Reject disallowed paths (external URLs, traversal, non-file paths)
	for _, bad := range []string{"https://evil.example/a", "/f/../etc/passwd", "/w/" + ws.Slug + "/home"} {
		b, _ := json.Marshal(map[string]string{"path": bad})
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		attachDesktopCSRF(req)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad path %q got %d, want 400", bad, rec.Code)
		}
	}
}

func TestDesktopPrintHandler(t *testing.T) {
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})

	called := 0
	h := desktopFileOpenHandler(base, nil, nil, func() error {
		called++
		return nil
	}, nil, nil)

	const deskCSRF = "desktop-print-csrf"
	newPrintReq := func(withCSRF bool, origin string) *http.Request {
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/print", strings.NewReader("{}"))
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if withCSRF {
			req.Header.Set("X-CSRF-Token", deskCSRF)
			req.AddCookie(&http.Cookie{Name: "metis_csrf", Value: deskCSRF})
		}
		return req
	}

	getReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/_desktop/print", nil)
	getRec := httptest.NewRecorder()
	h.ServeHTTP(getRec, getReq)
	if getRec.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /_desktop/print status = %d, want 405", getRec.Code)
	}

	// F12: missing CSRF or cross-origin Origin MUST be rejected with 403
	noCSRFRec := httptest.NewRecorder()
	h.ServeHTTP(noCSRFRec, newPrintReq(false, "wails://wails.localhost"))
	if noCSRFRec.Code != http.StatusForbidden || called != 0 {
		t.Fatalf("missing CSRF POST /_desktop/print status=%d called=%d, want 403", noCSRFRec.Code, called)
	}
	badOriginRec := httptest.NewRecorder()
	h.ServeHTTP(badOriginRec, newPrintReq(true, "https://evil.example"))
	if badOriginRec.Code != http.StatusForbidden || called != 0 {
		t.Fatalf("cross-origin POST /_desktop/print status=%d called=%d, want 403", badOriginRec.Code, called)
	}

	postRec := httptest.NewRecorder()
	h.ServeHTTP(postRec, newPrintReq(true, "wails://wails.localhost"))
	if postRec.Code != http.StatusOK || called != 1 {
		t.Fatalf("POST /_desktop/print status=%d called=%d body=%s", postRec.Code, called, postRec.Body.String())
	}

	hNil := desktopFileOpenHandler(base, nil, nil, nil, nil, nil)
	nilRec := httptest.NewRecorder()
	hNil.ServeHTTP(nilRec, newPrintReq(true, "wails://wails.localhost"))
	if nilRec.Code != http.StatusServiceUnavailable {
		t.Fatalf("nil print handler status = %d, want 503", nilRec.Code)
	}

	hErr := desktopFileOpenHandler(base, nil, nil, func() error { return errors.New("boom") }, nil, nil)
	errRec := httptest.NewRecorder()
	hErr.ServeHTTP(errRec, newPrintReq(true, "wails://wails.localhost"))
	if errRec.Code != http.StatusInternalServerError {
		t.Fatalf("error print handler status = %d, want 500", errRec.Code)
	}
}

func TestDesktopWorkspaceExportSaveDialog(t *testing.T) {
	ctx := context.Background()
	standaloneApp, err := newDesktopStandaloneApp(ctx, t.TempDir(), "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	saveDir := t.TempDir()
	var nextSavePath string
	var suggested []string
	h := newDesktopHandler(
		standaloneApp,
		func(string) error { return nil },
		func(string) error { return nil },
		func() error { return nil },
		func(name string) (string, error) {
			suggested = append(suggested, name)
			return nextSavePath, nil
		},
		nil,
	)

	ws := standaloneApp.OwnerWorkspace()
	homeReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+standaloneApp.DefaultHomePath(), nil)
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, homeReq)
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET home status = %d", homeRec.Code)
	}
	const metaPrefix = `<meta name="csrf-token" content="`
	htmlBody := homeRec.Body.String()
	mi := strings.Index(htmlBody, metaPrefix)
	if mi < 0 {
		t.Fatalf("missing csrf-token meta tag")
	}
	rest := htmlBody[mi+len(metaPrefix):]
	metaTok := rest[:strings.IndexByte(rest, '"')]

	createExport := func() string {
		t.Helper()
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/workspaces/"+ws.ID+"/export", strings.NewReader("{}"))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "wails://wails.localhost")
		req.Header.Set("X-CSRF-Token", metaTok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusCreated {
			t.Fatalf("export create status = %d: %s", rec.Code, rec.Body.String())
		}
		var out struct {
			DownloadURL string `json:"download_url"`
		}
		if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil || out.DownloadURL == "" {
			t.Fatalf("decode export create: err=%v body=%s", err, rec.Body.String())
		}
		return out.DownloadURL
	}

	// 1. Save accepted -> writes valid ZIP to chosen path
	dl1 := createExport()
	targetZip := filepath.Join(saveDir, "my-export.zip")
	nextSavePath = targetZip
	body1, _ := json.Marshal(map[string]any{"path": dl1, "filename": "fallback.zip", "save": true})
	req1 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(body1))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Origin", "wails://wails.localhost")
	req1.Header.Set("X-CSRF-Token", metaTok)
	rec1 := httptest.NewRecorder()
	h.ServeHTTP(rec1, req1)
	if rec1.Code != http.StatusOK {
		t.Fatalf("save export status = %d: %s", rec1.Code, rec1.Body.String())
	}
	rawZip, err := os.ReadFile(targetZip)
	if err != nil {
		t.Fatalf("read saved export zip: %v", err)
	}
	zr, err := zip.NewReader(bytes.NewReader(rawZip), int64(len(rawZip)))
	if err != nil || len(zr.File) == 0 {
		t.Fatalf("saved file is not a valid ZIP: err=%v entries=%d", err, len(zr.File))
	}

	// 2. Cancelled save dialog -> returns 200 {"saved":false,"cancelled":true}
	dl2 := createExport()
	nextSavePath = ""
	body2, _ := json.Marshal(map[string]any{"path": dl2, "filename": "fallback.zip", "save": true})
	req2 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/open-file", bytes.NewReader(body2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Origin", "wails://wails.localhost")
	req2.Header.Set("X-CSRF-Token", metaTok)
	rec2 := httptest.NewRecorder()
	h.ServeHTTP(rec2, req2)
	if rec2.Code != http.StatusOK || !strings.Contains(rec2.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancelled save export status=%d body=%s", rec2.Code, rec2.Body.String())
	}
}

func TestDesktopStandaloneAllowsPrivateFederationByDefault(t *testing.T) {
	ctx := context.Background()

	remoteSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/api/v1/workspaces" {
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspaces":[{"id":"ws-rem","slug":"team","name":"Team","kind":"shared"}]}`))
			return
		}
		http.NotFound(w, r)
	}))
	defer remoteSrv.Close()

	postRemote := func(h http.Handler, serverURL string) *httptest.ResponseRecorder {
		body, _ := json.Marshal(map[string]any{
			"name":         "Loopback Host",
			"server_url":   serverURL,
			"access_token": "mts_at_desktop_test_token",
			"expires_in":   3600,
		})
		req := httptest.NewRequest(http.MethodPost, "/api/v1/remotes", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		return rec
	}

	t.Run("default allows loopback remote", func(t *testing.T) {
		t.Setenv("METIS_FEDERATION_ALLOW_PRIVATE_NETWORK", "")

		standaloneApp, err := newDesktopStandaloneApp(ctx, t.TempDir(), "test-ver", "test-sha")
		if err != nil {
			t.Fatalf("newDesktopStandaloneApp: %v", err)
		}
		defer func() { _ = standaloneApp.Close(ctx) }()

		rec := postRemote(standaloneApp.Handler(), remoteSrv.URL)
		if rec.Code != http.StatusCreated {
			t.Fatalf("POST /api/v1/remotes status = %d, want 201 (body=%s)", rec.Code, rec.Body.String())
		}
		if strings.Contains(rec.Body.String(), "disallowed private or loopback network") {
			t.Fatalf("unexpected private-network rejection: %s", rec.Body.String())
		}

		probeReq := httptest.NewRequest(http.MethodGet, "/api/v1/remotes?probe=1", nil)
		probeRec := httptest.NewRecorder()
		standaloneApp.Handler().ServeHTTP(probeRec, probeReq)
		if probeRec.Code != http.StatusOK {
			t.Fatalf("GET /api/v1/remotes?probe=1 status = %d (body=%s)", probeRec.Code, probeRec.Body.String())
		}
		if !strings.Contains(probeRec.Body.String(), `"ws-rem"`) {
			t.Fatalf("expected probed loopback remote workspace in response, got %s", probeRec.Body.String())
		}
	})

	t.Run("explicit env opt-out blocks loopback remote", func(t *testing.T) {
		t.Setenv("METIS_FEDERATION_ALLOW_PRIVATE_NETWORK", "0")

		standaloneApp, err := newDesktopStandaloneApp(ctx, t.TempDir(), "test-ver", "test-sha")
		if err != nil {
			t.Fatalf("newDesktopStandaloneApp: %v", err)
		}
		defer func() { _ = standaloneApp.Close(ctx) }()

		rec := postRemote(standaloneApp.Handler(), remoteSrv.URL)
		if rec.Code != http.StatusUnprocessableEntity {
			t.Fatalf("POST /api/v1/remotes status = %d, want 422 (body=%s)", rec.Code, rec.Body.String())
		}
		if !strings.Contains(rec.Body.String(), "disallowed private or loopback network") {
			t.Fatalf("expected disallowed private or loopback network error, got %s", rec.Body.String())
		}
	})
}

func TestDesktopMultiWindowHandlers(t *testing.T) {
	ctx := context.Background()
	standaloneApp, err := newDesktopStandaloneApp(ctx, t.TempDir(), "test-ver", "test-sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer func() { _ = standaloneApp.Close(ctx) }()

	var openedPaths []string
	closeCount := 0
	var newErr, closeErr error
	h := newDesktopHandlerWithBridgesAndWindows(
		standaloneApp,
		newDesktopOAuthCoordinator(standaloneApp, nil),
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		nil,
		func(p string) error {
			if newErr != nil {
				return newErr
			}
			openedPaths = append(openedPaths, p)
			return nil
		},
		func() error {
			if closeErr != nil {
				return closeErr
			}
			closeCount++
			return nil
		},
	)

	// Extract valid standalone CSRF token
	homeReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+standaloneApp.DefaultHomePath(), nil)
	homeRec := httptest.NewRecorder()
	h.ServeHTTP(homeRec, homeReq)
	if homeRec.Code != http.StatusOK {
		t.Fatalf("GET home = %d", homeRec.Code)
	}
	const metaPrefix = `<meta name="csrf-token" content="`
	htmlBody := homeRec.Body.String()
	mi := strings.Index(htmlBody, metaPrefix)
	if mi < 0 {
		t.Fatal("missing csrf-token meta tag")
	}
	rest := htmlBody[mi+len(metaPrefix):]
	csrfTok := rest[:strings.IndexByte(rest, '"')]

	// 1. Method checks
	for _, path := range []string{"/_desktop/window/new", "/_desktop/window/close"} {
		req := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+path, nil)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusMethodNotAllowed {
			t.Fatalf("GET %s status = %d, want 405", path, rec.Code)
		}
	}

	// 2. Missing CSRF and cross-origin checks
	for _, path := range []string{"/_desktop/window/new", "/_desktop/window/close"} {
		noCSRF := httptest.NewRequest(http.MethodPost, "wails://wails.localhost"+path, strings.NewReader("{}"))
		noCSRF.Header.Set("Origin", "wails://wails.localhost")
		rec1 := httptest.NewRecorder()
		h.ServeHTTP(rec1, noCSRF)
		if rec1.Code != http.StatusForbidden {
			t.Fatalf("missing CSRF POST %s = %d, want 403", path, rec1.Code)
		}

		badOrigin := httptest.NewRequest(http.MethodPost, "wails://wails.localhost"+path, strings.NewReader("{}"))
		badOrigin.Header.Set("Origin", "https://evil.example")
		badOrigin.Header.Set("X-CSRF-Token", csrfTok)
		rec2 := httptest.NewRecorder()
		h.ServeHTTP(rec2, badOrigin)
		if rec2.Code != http.StatusForbidden {
			t.Fatalf("cross-origin POST %s = %d, want 403", path, rec2.Code)
		}
	}

	// 3. Path validation on /_desktop/window/new
	for _, bad := range []string{`{"path":"https://evil.example/a"}`, `{"path":"//evil.example/a"}`, `{"path":"javascript:alert(1)"}`} {
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/new", strings.NewReader(bad))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Origin", "wails://wails.localhost")
		req.Header.Set("X-CSRF-Token", csrfTok)
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, req)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("bad window path %s = %d, want 400", bad, rec.Code)
		}
	}

	// 4. Valid /_desktop/window/new (explicit path + empty default)
	reqNew := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/new", strings.NewReader(`{"path":"/w/my-ws/home?tab=1"}`))
	reqNew.Header.Set("Content-Type", "application/json")
	reqNew.Header.Set("Origin", "wails://wails.localhost")
	reqNew.Header.Set("X-CSRF-Token", csrfTok)
	recNew := httptest.NewRecorder()
	h.ServeHTTP(recNew, reqNew)
	if recNew.Code != http.StatusOK || !strings.Contains(recNew.Body.String(), `"ok":true`) {
		t.Fatalf("POST /_desktop/window/new = %d body=%s", recNew.Code, recNew.Body.String())
	}

	reqDefault := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/new", strings.NewReader(`{}`))
	reqDefault.Header.Set("Content-Type", "application/json")
	reqDefault.Header.Set("Origin", "wails://wails.localhost")
	reqDefault.Header.Set("X-CSRF-Token", csrfTok)
	recDefault := httptest.NewRecorder()
	h.ServeHTTP(recDefault, reqDefault)
	if recDefault.Code != http.StatusOK {
		t.Fatalf("POST /_desktop/window/new default = %d body=%s", recDefault.Code, recDefault.Body.String())
	}
	if len(openedPaths) != 2 || openedPaths[0] != "/w/my-ws/home?tab=1" || openedPaths[1] != "/" {
		t.Fatalf("openedPaths = %#v", openedPaths)
	}

	// 5. Valid /_desktop/window/close
	reqClose := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/close", strings.NewReader(`{}`))
	reqClose.Header.Set("Origin", "wails://wails.localhost")
	reqClose.Header.Set("X-CSRF-Token", csrfTok)
	recClose := httptest.NewRecorder()
	h.ServeHTTP(recClose, reqClose)
	if recClose.Code != http.StatusOK || closeCount != 1 || !strings.Contains(recClose.Body.String(), `"ok":true`) {
		t.Fatalf("POST /_desktop/window/close = %d closeCount=%d body=%s", recClose.Code, closeCount, recClose.Body.String())
	}

	// 6. Error propagation & nil callbacks (500 / 503)
	newErr = errors.New("boom")
	reqNewErr := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/new", strings.NewReader(`{}`))
	reqNewErr.Header.Set("Origin", "wails://wails.localhost")
	reqNewErr.Header.Set("X-CSRF-Token", csrfTok)
	recNewErr := httptest.NewRecorder()
	h.ServeHTTP(recNewErr, reqNewErr)
	if recNewErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on newWindow error, got %d", recNewErr.Code)
	}
	newErr = nil

	closeErr = errors.New("boom")
	reqCloseErr := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/window/close", strings.NewReader(`{}`))
	reqCloseErr.Header.Set("Origin", "wails://wails.localhost")
	reqCloseErr.Header.Set("X-CSRF-Token", csrfTok)
	recCloseErr := httptest.NewRecorder()
	h.ServeHTTP(recCloseErr, reqCloseErr)
	if recCloseErr.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on closeWindow error, got %d", recCloseErr.Code)
	}

	hNil := newDesktopHandler(standaloneApp, nil, nil, nil, nil, nil)
	for _, path := range []string{"/_desktop/window/new", "/_desktop/window/close"} {
		req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost"+path, strings.NewReader(`{}`))
		req.Header.Set("Origin", "wails://wails.localhost")
		req.Header.Set("X-CSRF-Token", csrfTok)
		rec := httptest.NewRecorder()
		hNil.ServeHTTP(rec, req)
		if rec.Code != http.StatusServiceUnavailable {
			t.Fatalf("nil callback %s = %d, want 503", path, rec.Code)
		}
	}
}

func TestDesktopSaveSVGHandler(t *testing.T) {
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	saveDir := t.TempDir()
	var nextSavePath string
	var suggested []string
	h := desktopFileOpenHandler(base, nil, nil, nil, func(name string) (string, error) {
		suggested = append(suggested, name)
		return nextSavePath, nil
	}, nil)

	const deskCSRF = "desktop-svg-csrf"
	makeReq := func(method string, payload any, withCSRF bool, origin string) *http.Request {
		var body io.Reader
		if payload != nil {
			b, _ := json.Marshal(payload)
			body = bytes.NewReader(b)
		}
		req := httptest.NewRequest(method, "wails://wails.localhost/_desktop/save-svg", body)
		req.Header.Set("Content-Type", "application/json")
		if origin != "" {
			req.Header.Set("Origin", origin)
		}
		if withCSRF {
			req.Header.Set("X-CSRF-Token", deskCSRF)
			req.AddCookie(&http.Cookie{Name: "metis_csrf", Value: deskCSRF})
		}
		return req
	}

	// 1. Method / CSRF / Origin guards
	recGet := httptest.NewRecorder()
	h.ServeHTTP(recGet, makeReq(http.MethodGet, nil, true, "wails://wails.localhost"))
	if recGet.Code != http.StatusMethodNotAllowed {
		t.Fatalf("GET /_desktop/save-svg = %d, want 405", recGet.Code)
	}

	recNoCSRF := httptest.NewRecorder()
	h.ServeHTTP(recNoCSRF, makeReq(http.MethodPost, map[string]string{"filename": "a", "svg": "<svg></svg>"}, false, "wails://wails.localhost"))
	if recNoCSRF.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF /_desktop/save-svg = %d, want 403", recNoCSRF.Code)
	}

	recBadOrigin := httptest.NewRecorder()
	h.ServeHTTP(recBadOrigin, makeReq(http.MethodPost, map[string]string{"filename": "a", "svg": "<svg></svg>"}, true, "https://evil.example"))
	if recBadOrigin.Code != http.StatusForbidden {
		t.Fatalf("bad origin /_desktop/save-svg = %d, want 403", recBadOrigin.Code)
	}

	// 2. Invalid non-SVG payloads -> 415
	for _, garbage := range []string{"not svg at all", "<html><body>hi</body></html>", "<svg>unclosed"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, makeReq(http.MethodPost, map[string]string{"filename": "bad", "svg": garbage}, true, "wails://wails.localhost"))
		if rec.Code != http.StatusUnsupportedMediaType {
			t.Fatalf("non-SVG %q = %d, want 415", garbage, rec.Code)
		}
	}

	// 3. Disallowed <script> inside SVG -> 422
	recScript := httptest.NewRecorder()
	h.ServeHTTP(recScript, makeReq(http.MethodPost, map[string]string{"filename": "xss", "svg": `<svg xmlns="http://www.w3.org/2000/svg"><SCRIPT>alert(1)</SCRIPT></svg>`}, true, "wails://wails.localhost"))
	if recScript.Code != http.StatusUnprocessableEntity {
		t.Fatalf("script SVG = %d, want 422", recScript.Code)
	}

	// 4. Oversized payload (> 5 MiB) -> 413
	hugeSVG := `<svg xmlns="http://www.w3.org/2000/svg">` + strings.Repeat("a", (5<<20)+100) + `</svg>`
	recHuge := httptest.NewRecorder()
	h.ServeHTTP(recHuge, makeReq(http.MethodPost, map[string]string{"filename": "big", "svg": hugeSVG}, true, "wails://wails.localhost"))
	if recHuge.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized SVG = %d, want 413", recHuge.Code)
	}

	// 5. Valid SVG saved atomically
	targetSVG := filepath.Join(saveDir, "architecture.svg")
	nextSavePath = targetSVG
	validSVG := `<?xml version="1.0" encoding="UTF-8"?><svg xmlns="http://www.w3.org/2000/svg" width="10" height="10"><rect width="10" height="10"/></svg>`
	recOK := httptest.NewRecorder()
	h.ServeHTTP(recOK, makeReq(http.MethodPost, map[string]string{"filename": "../Architecture Diagram", "svg": validSVG}, true, "wails://wails.localhost"))
	if recOK.Code != http.StatusOK || !strings.Contains(recOK.Body.String(), `"saved":true`) {
		t.Fatalf("valid POST /_desktop/save-svg = %d body=%s", recOK.Code, recOK.Body.String())
	}
	if len(suggested) == 0 || suggested[len(suggested)-1] != "Architecture Diagram.svg" {
		t.Fatalf("suggested filename = %v, want Architecture Diagram.svg", suggested)
	}
	written, err := os.ReadFile(targetSVG)
	if err != nil {
		t.Fatalf("read saved svg: %v", err)
	}
	if !strings.HasPrefix(string(written), "<svg ") {
		t.Fatalf("saved svg = %q", string(written))
	}

	// 6. Cancelled save dialog
	nextSavePath = ""
	recCancel := httptest.NewRecorder()
	h.ServeHTTP(recCancel, makeReq(http.MethodPost, map[string]string{"filename": "cancel", "svg": `<svg><rect/></svg>`}, true, "wails://wails.localhost"))
	if recCancel.Code != http.StatusOK || !strings.Contains(recCancel.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancelled POST /_desktop/save-svg = %d body=%s", recCancel.Code, recCancel.Body.String())
	}
}
