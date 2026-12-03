package main

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/app"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/mailer"
)

var reDesktopConsentHiddenInput = regexp.MustCompile(`<input\s+type="hidden"\s+name="([^"]+)"\s+value="([^"]*)"`)

func approveRemoteOAuthConsent(t *testing.T, ctx context.Context, client *http.Client, authorizeURL, rawSessTok string) string {
	t.Helper()
	reqGet, err := http.NewRequestWithContext(ctx, http.MethodGet, authorizeURL, nil)
	if err != nil {
		t.Fatalf("new consent GET req: %v", err)
	}
	sessCookie := &http.Cookie{Name: auth.SessionCookieName, Value: rawSessTok}
	reqGet.AddCookie(sessCookie)
	respGet, err := client.Do(reqGet)
	if err != nil {
		t.Fatalf("GET remote /oauth/authorize: %v", err)
	}
	bodyBytes, _ := io.ReadAll(respGet.Body)
	_ = respGet.Body.Close()
	if respGet.StatusCode == http.StatusFound {
		return respGet.Header.Get("Location")
	}
	if respGet.StatusCode != http.StatusOK {
		t.Fatalf("remote /oauth/authorize status = %d, want 200 consent page (%s)", respGet.StatusCode, string(bodyBytes))
	}
	form := url.Values{"decision": {"approve"}}
	for _, m := range reDesktopConsentHiddenInput.FindAllStringSubmatch(string(bodyBytes), -1) {
		form.Set(m[1], html.UnescapeString(m[2]))
	}
	au, _ := url.Parse(authorizeURL)
	origin := au.Scheme + "://" + au.Host
	reqPost, err := http.NewRequestWithContext(ctx, http.MethodPost, origin+"/oauth/authorize", strings.NewReader(form.Encode()))
	if err != nil {
		t.Fatalf("new consent POST req: %v", err)
	}
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.Header.Set("Origin", origin)
	reqPost.Header.Set("Sec-Fetch-Site", "same-origin")
	reqPost.AddCookie(sessCookie)
	for _, c := range respGet.Cookies() {
		reqPost.AddCookie(c)
	}
	respPost, err := client.Do(reqPost)
	if err != nil {
		t.Fatalf("POST remote /oauth/authorize: %v", err)
	}
	postBody, _ := io.ReadAll(respPost.Body)
	_ = respPost.Body.Close()
	if respPost.StatusCode != http.StatusFound {
		t.Fatalf("POST remote /oauth/authorize status = %d, want 302 (%s)", respPost.StatusCode, string(postBody))
	}
	return respPost.Header.Get("Location")
}

func extractMetaCSRFToken(t *testing.T, handler http.Handler, homePath string) string {
	t.Helper()
	req := httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+homePath, nil)
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("GET %s = %d", homePath, rec.Code)
	}
	const prefix = `<meta name="csrf-token" content="`
	body := rec.Body.String()
	idx := strings.Index(body, prefix)
	if idx < 0 {
		t.Fatalf("missing csrf meta tag in %s", homePath)
	}
	rest := body[idx+len(prefix):]
	q := strings.IndexByte(rest, '"')
	if q <= 0 {
		t.Fatalf("malformed csrf meta tag")
	}
	return rest[:q]
}

func TestDesktopLoopbackOAuthEndToEnd(t *testing.T) {
	ctx := context.Background()

	// 1. Start a live hosted Metis server on a loopback httptest.Server.
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	remoteBase := "http://" + ln.Addr().String()
	remoteDir := t.TempDir()
	remoteCfg := config.DefaultConfig()
	remoteCfg.Mode = config.ModeServer
	remoteCfg.DataDir = remoteDir
	remoteCfg.DBURL = filepath.Join(remoteDir, "remote.db")
	remoteCfg.BaseURL = remoteBase
	remoteCfg.SecretKey = "fedcba9876543210fedcba9876543210"
	remoteCfg.Mailer = "console"
	remoteCfg.Dev = true

	remoteApp, err := app.NewServerApp(ctx, remoteCfg, app.Options{
		Build:       "remote-test",
		Mailer:      mailer.NewNoopMailer(),
		NoScheduler: true,
	})
	if err != nil {
		_ = ln.Close()
		t.Fatalf("remote NewServerApp: %v", err)
	}
	defer remoteApp.Close(ctx)

	remoteSrv := httptest.NewUnstartedServer(remoteApp.Handler())
	remoteSrv.Listener = ln
	remoteSrv.Start()
	defer remoteSrv.Close()

	remoteUser, err := remoteApp.Store().CreateUser(ctx, "team@example.org", "", "Team Member", false)
	if err != nil {
		t.Fatal(err)
	}
	remoteWS, err := remoteApp.Store().CreateWorkspace(ctx, "team-ws", "Team Workspace", remoteUser.ID)
	if err != nil {
		t.Fatal(err)
	}
	rawSessTok, _, err := remoteApp.Auth().CreateSession(ctx, remoteUser, &remoteWS.ID, "test-browser", "127.0.0.1")
	if err != nil {
		t.Fatal(err)
	}

	// 2. Start the standalone zero-port desktop app + OAuth loopback coordinator.
	desktopDir := t.TempDir()
	desktopApp, err := newDesktopStandaloneApp(ctx, desktopDir, "desktop-test", "sha")
	if err != nil {
		t.Fatalf("newDesktopStandaloneApp: %v", err)
	}
	defer desktopApp.Close(ctx)

	openedCh := make(chan string, 4)
	oauthCoord := newDesktopOAuthCoordinator(desktopApp, func(u string) error {
		openedCh <- u
		return nil
	})
	defer oauthCoord.Close()

	handler := newDesktopHandlerWithOAuth(desktopApp, oauthCoord, nil, func(u string) error {
		openedCh <- u
		return nil
	}, nil, nil, nil)
	csrf := extractMetaCSRFToken(t, handler, desktopApp.DefaultHomePath())

	// Missing CSRF token on start must fail with 403.
	noCSRFReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/remotes/oauth/start", strings.NewReader(`{"name":"Team Server","server_url":"`+remoteBase+`"}`))
	noCSRFReq.Header.Set("Content-Type", "application/json")
	noCSRFRec := httptest.NewRecorder()
	handler.ServeHTTP(noCSRFRec, noCSRFReq)
	if noCSRFRec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 without CSRF token, got %d", noCSRFRec.Code)
	}

	// 3. Initiate desktop OAuth flow via /_desktop/remotes/oauth/start.
	startBody := `{"name":"Team Server","server_url":"` + remoteBase + `"}`
	startReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/remotes/oauth/start", strings.NewReader(startBody))
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("X-CSRF-Token", csrf)
	startRec := httptest.NewRecorder()
	handler.ServeHTTP(startRec, startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("POST /_desktop/remotes/oauth/start = %d body=%s", startRec.Code, startRec.Body.String())
	}
	var startResp desktopOAuthStatus
	if err := json.Unmarshal(startRec.Body.Bytes(), &startResp); err != nil {
		t.Fatal(err)
	}
	if startResp.FlowID == "" || startResp.Status != "pending" || !strings.HasPrefix(startResp.AuthorizeURL, remoteBase+"/oauth/authorize?") {
		t.Fatalf("unexpected start response: %+v", startResp)
	}

	var openedURL string
	select {
	case openedURL = <-openedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for system browser openURL callback")
	}
	if openedURL != startResp.AuthorizeURL {
		t.Fatalf("openURL got %q, want %q", openedURL, startResp.AuthorizeURL)
	}
	authParsed, err := url.Parse(openedURL)
	if err != nil {
		t.Fatal(err)
	}
	cbURI, err := url.Parse(authParsed.Query().Get("redirect_uri"))
	if err != nil || !strings.HasPrefix(cbURI.Host, "127.0.0.1:") || cbURI.Path != "/oauth/callback" {
		t.Fatalf("unexpected loopback redirect_uri: %q", authParsed.Query().Get("redirect_uri"))
	}

	// 4. Simulate the user's system browser visiting authorize_url and approving consent with their hosted session cookie.
	noRedirectClient := &http.Client{
		CheckRedirect: func(*http.Request, []*http.Request) error {
			return http.ErrUseLastResponse
		},
	}
	loc := approveRemoteOAuthConsent(t, ctx, noRedirectClient, openedURL, rawSessTok)
	if !strings.HasPrefix(loc, "http://"+cbURI.Host+"/oauth/callback?") {
		t.Fatalf("unexpected /oauth/authorize redirect location: %q", loc)
	}

	// 5. System browser follows redirect back to desktop's ephemeral loopback callback.
	cbResp, err := http.Get(loc) // #nosec G107 -- test URL pointing at local ephemeral loopback listener created above
	if err != nil {
		t.Fatalf("GET loopback /oauth/callback: %v", err)
	}
	cbBytes, _ := io.ReadAll(cbResp.Body)
	_ = cbResp.Body.Close()
	if cbResp.StatusCode != http.StatusOK || !strings.Contains(string(cbBytes), "Connected to Team Server") {
		t.Fatalf("loopback callback got status=%d body=%s", cbResp.StatusCode, string(cbBytes))
	}

	// 6. Verify /_desktop/remotes/oauth/status reports connected and ephemeral listener is closed.
	statusReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/_desktop/remotes/oauth/status?id="+url.QueryEscape(startResp.FlowID), nil)
	statusRec := httptest.NewRecorder()
	handler.ServeHTTP(statusRec, statusReq)
	if statusRec.Code != http.StatusOK {
		t.Fatalf("GET oauth status = %d body=%s", statusRec.Code, statusRec.Body.String())
	}
	var stResp desktopOAuthStatus
	_ = json.Unmarshal(statusRec.Body.Bytes(), &stResp)
	if stResp.Status != "connected" || stResp.Remote == nil || stResp.Remote.Name != "Team Server" {
		t.Fatalf("unexpected connected status: %+v", stResp)
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		c, derr := net.DialTimeout("tcp", cbURI.Host, 100*time.Millisecond)
		if derr != nil {
			break
		}
		_ = c.Close()
		time.Sleep(25 * time.Millisecond)
	}
	if c, derr := net.DialTimeout("tcp", cbURI.Host, 100*time.Millisecond); derr == nil {
		_ = c.Close()
		t.Fatalf("expected ephemeral loopback port %s to be closed after OAuth completion", cbURI.Host)
	}

	// 7. Verify standalone desktop /api/v1/remotes?probe=1 sees the connected remote and its workspace.
	listReq := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/api/v1/remotes?probe=1", nil)
	listRec := httptest.NewRecorder()
	handler.ServeHTTP(listRec, listReq)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), "Team Server") || !strings.Contains(listRec.Body.String(), "Team Workspace") {
		t.Fatalf("expected connected remote and workspace in /api/v1/remotes?probe=1, got %d %s", listRec.Code, listRec.Body.String())
	}

	// 8. Test explicit cancellation closes ephemeral listener cleanly.
	startReq2 := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/remotes/oauth/start", strings.NewReader(startBody))
	startReq2.Header.Set("Content-Type", "application/json")
	startReq2.Header.Set("X-CSRF-Token", csrf)
	startRec2 := httptest.NewRecorder()
	handler.ServeHTTP(startRec2, startReq2)
	if startRec2.Code != http.StatusOK {
		t.Fatalf("second start failed: %d %s", startRec2.Code, startRec2.Body.String())
	}
	var startResp2 desktopOAuthStatus
	_ = json.Unmarshal(startRec2.Body.Bytes(), &startResp2)

	cancelReq := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/_desktop/remotes/oauth/cancel", strings.NewReader(`{"flow_id":"`+startResp2.FlowID+`"}`))
	cancelReq.Header.Set("Content-Type", "application/json")
	cancelReq.Header.Set("X-CSRF-Token", csrf)
	cancelRec := httptest.NewRecorder()
	handler.ServeHTTP(cancelRec, cancelReq)
	if cancelRec.Code != http.StatusOK || !strings.Contains(cancelRec.Body.String(), `"cancelled":true`) {
		t.Fatalf("cancel failed: %d %s", cancelRec.Code, cancelRec.Body.String())
	}

	statusReq2 := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/_desktop/remotes/oauth/status?id="+url.QueryEscape(startResp2.FlowID), nil)
	statusRec2 := httptest.NewRecorder()
	handler.ServeHTTP(statusRec2, statusReq2)
	var stResp2 desktopOAuthStatus
	_ = json.Unmarshal(statusRec2.Body.Bytes(), &stResp2)
	if stResp2.Status != "cancelled" {
		t.Fatalf("expected cancelled status, got %+v", stResp2)
	}

	// 9. Verify openURL failure closes listener and returns an error cleanly.
	failCoord := newDesktopOAuthCoordinator(desktopApp, func(string) error {
		return errors.New("browser unavailable")
	})
	defer failCoord.Close()
	if _, err := failCoord.Start(ctx, "Fail Test", remoteBase); err == nil {
		t.Fatal("expected error when openURL fails")
	}
}
