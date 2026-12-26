package server

import (
	"context"
	"encoding/json"
	"errors"
	"html"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/realtime"
)

func TestRemoteTokenCipherAndSSRFValidation(t *testing.T) {
	t.Parallel()
	secret := []byte("0123456789abcdef0123456789abcdef")

	encEmpty, err := sealRemoteToken(secret, "")
	if err != nil || len(encEmpty) != 0 {
		t.Fatalf("empty seal mismatch: len=%d err=%v", len(encEmpty), err)
	}
	if plain, err := openRemoteToken(secret, nil); err != nil || plain != "" {
		t.Fatalf("empty open mismatch: %q err=%v", plain, err)
	}

	ct, err := sealRemoteToken(secret, "mts_at_super_secret")
	if err != nil {
		t.Fatalf("sealRemoteToken: %v", err)
	}
	if plain, err := openRemoteToken(secret, ct); err != nil || plain != "mts_at_super_secret" {
		t.Fatalf("openRemoteToken mismatch: %q err=%v", plain, err)
	}
	if _, err := openRemoteToken([]byte("different-key-different-key-1234"), ct); err == nil {
		t.Fatal("expected decryption failure with wrong key")
	}
	ctTampered := append([]byte(nil), ct...)
	ctTampered[len(ctTampered)-1] ^= 0xff
	if _, err := openRemoteToken(secret, ctTampered); err == nil {
		t.Fatal("expected authentication failure on tampered ciphertext")
	}
	if _, err := openRemoteToken(secret, []byte("short")); err == nil {
		t.Fatal("expected error for malformed short ciphertext")
	}

	badCases := []string{
		"",
		"ftp://example.com",
		"http://public.example.org",
		"https://localhost:8443",
		"http://127.0.0.1:8080",
		"https://10.20.30.40",
		"https://192.168.1.50",
		"https://metadata.google.internal",
	}
	for _, raw := range badCases {
		if _, err := validateRemoteServerURL(raw, false); err == nil {
			t.Errorf("validateRemoteServerURL(%q, false) expected error", raw)
		}
	}
	if _, err := validateRemoteServerURL("https://localhost:8443", false); !errors.Is(err, errRemoteSSRFBlocked) {
		t.Errorf("expected errRemoteSSRFBlocked for localhost, got %v", err)
	}
	gotLit, err := validateRemoteServerURL("https://93.184.216.34/sub/", false)
	if err != nil || gotLit != "https://93.184.216.34/sub" {
		t.Fatalf("public IP literal normalization failed: got=%q err=%v", gotLit, err)
	}
	gotPub, err := validateRemoteServerURLWithLookup("https://metis.example.org/sub/", false, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	})
	if err != nil || gotPub != "https://metis.example.org/sub" {
		t.Fatalf("public https normalization failed: got=%q err=%v", gotPub, err)
	}
	if _, err := validateRemoteServerURLWithLookup("https://rebind.example.org/", false, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	}); !errors.Is(err, errRemoteSSRFBlocked) {
		t.Fatalf("expected errRemoteSSRFBlocked for private DNS resolution, got %v", err)
	}

	gotPriv, err := validateRemoteServerURL("http://127.0.0.1:8080/", true)
	if err != nil || gotPriv != "http://127.0.0.1:8080" {
		t.Fatalf("allowPrivate normalization failed: got=%q err=%v", gotPriv, err)
	}
}

func TestFederationBearerProbeProxyIsolationAndRefresh(t *testing.T) {
	t.Parallel()

	// Remote hosted Metis server (Server B)
	remoteEnv := newTestEnv(t, true, false)
	remoteEnv.server.deps.Config.BaseURL = "http://127.0.0.1"
	remoteSrv := httptest.NewServer(remoteEnv.server.Handler())
	t.Cleanup(remoteSrv.Close)
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL

	idpRemote := newMockPassageDynamic(t)
	idpRemote.sub, idpRemote.email, idpRemote.name, idpRemote.groups = "sub-rem-alice", "alice@remote.org", "Remote Alice", []string{"metis_user"}
	idpRemote.configureEnv(t, remoteEnv, remoteSrv.URL)

	// Mint an OAuth 2.1 Bearer token pair on Remote Server B for Alice
	aliceRemRec := oidcRoundTrip(t, remoteEnv, idpRemote, remoteSrv.URL, "/")
	aliceRemCookies, remCSRF := sessionCookiesWithCSRF(t, remoteEnv, aliceRemRec)

	// Create a shared workspace on Remote Server B
	reqCreateWS := httptest.NewRequest(http.MethodPost, remoteSrv.URL+"/api/v1/workspaces", strings.NewReader(`{"name":"Remote Team Space"}`))
	addCookies(reqCreateWS, aliceRemCookies)
	reqCreateWS.Header.Set("Content-Type", "application/json")
	reqCreateWS.Header.Set("X-CSRF-Token", remCSRF)
	recCreateWS := remoteEnv.serve(reqCreateWS)
	if recCreateWS.Code != http.StatusCreated {
		t.Fatalf("create remote ws: %d (%s)", recCreateWS.Code, recCreateWS.Body.String())
	}

	// Issue OAuth access+refresh tokens on Server B for Alice
	tokPair := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, aliceRemCookies[0], "http://127.0.0.1/cb")
	clientID := tokPair.ClientID

	// Local / Home Metis server (Server A)
	localEnv := newTestEnv(t, true, false)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localBase := "http://local.example.test"
	localEnv.server.deps.Config.BaseURL = localBase
	ownerCookies, ownerCSRF := createSessionAndCSRF(t, localEnv, localBase, "owner-a@example.org", "Owner A", []string{"metis_user"})
	otherCookies, otherCSRF := createSessionAndCSRF(t, localEnv, localBase, "other-a@example.org", "Other A", []string{"metis_user"})

	// Non-allowed SSRF check when FederationAllowPrivateNetwork=false
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = false
	badCreate := httptest.NewRequest(http.MethodPost, localBase+"/api/v1/remotes", strings.NewReader(`{"name":"Denied","server_url":"`+remoteSrv.URL+`","access_token":"`+tokPair.AccessToken+`"}`))
	addCookies(badCreate, ownerCookies)
	badCreate.Header.Set("Content-Type", "application/json")
	badCreate.Header.Set("X-CSRF-Token", ownerCSRF)
	if rec := localEnv.serve(badCreate); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("expected 422 SSRF rejection when allowPrivate=false, got %d (%s)", rec.Code, rec.Body.String())
	}
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true

	// Connect Server B from Server A
	payload, _ := json.Marshal(map[string]any{
		"name":          "Team Hub",
		"server_url":    remoteSrv.URL,
		"access_token":  tokPair.AccessToken,
		"refresh_token": tokPair.RefreshToken,
		"client_id":     clientID,
		"expires_in":    3600,
	})
	reqConn := httptest.NewRequest(http.MethodPost, localBase+"/api/v1/remotes", strings.NewReader(string(payload)))
	addCookies(reqConn, ownerCookies)
	reqConn.Header.Set("Content-Type", "application/json")
	reqConn.Header.Set("X-CSRF-Token", ownerCSRF)
	recConn := localEnv.serve(reqConn)
	if recConn.Code != http.StatusCreated {
		t.Fatalf("POST /api/v1/remotes failed: %d (%s)", recConn.Code, recConn.Body.String())
	}
	var connResp struct {
		Remote struct {
			ID string `json:"id"`
		} `json:"remote"`
	}
	_ = json.Unmarshal(recConn.Body.Bytes(), &connResp)
	connID := connResp.Remote.ID
	if connID == "" {
		t.Fatal("missing remote connection id")
	}

	// Probe remote workspaces
	reqProbe := httptest.NewRequest(http.MethodGet, localBase+"/api/v1/remotes?probe=1", nil)
	addCookies(reqProbe, ownerCookies)
	recProbe := localEnv.serve(reqProbe)
	if recProbe.Code != http.StatusOK {
		t.Fatalf("GET /api/v1/remotes?probe=1 failed: %d (%s)", recProbe.Code, recProbe.Body.String())
	}
	if !strings.Contains(recProbe.Body.String(), "Remote Team Space") {
		t.Fatalf("expected Remote Team Space in probe response, got %s", recProbe.Body.String())
	}

	// Cross-user isolation: another user on Server A gets 404 on /r/{connID} and DELETE
	reqOtherProxy := httptest.NewRequest(http.MethodGet, localBase+"/r/"+connID+"/api/v1/workspaces", nil)
	addCookies(reqOtherProxy, otherCookies)
	if rec := localEnv.serve(reqOtherProxy); rec.Code != http.StatusNotFound {
		t.Fatalf("other user proxy expected 404, got %d", rec.Code)
	}
	reqOtherDel := httptest.NewRequest(http.MethodDelete, localBase+"/api/v1/remotes/"+connID, nil)
	addCookies(reqOtherDel, otherCookies)
	reqOtherDel.Header.Set("X-CSRF-Token", otherCSRF)
	if rec := localEnv.serve(reqOtherDel); rec.Code != http.StatusNotFound {
		t.Fatalf("other user delete expected 404, got %d", rec.Code)
	}

	// Reverse proxy GET JSON & HTML rewrite + POST CSRF requirement
	reqProxyAPI := httptest.NewRequest(http.MethodGet, localBase+"/r/"+connID+"/api/v1/workspaces", nil)
	addCookies(reqProxyAPI, ownerCookies)
	recProxyAPI := localEnv.serve(reqProxyAPI)
	if recProxyAPI.Code != http.StatusOK || !strings.Contains(recProxyAPI.Body.String(), "Remote Team Space") {
		t.Fatalf("proxy /api/v1/workspaces failed: %d (%s)", recProxyAPI.Code, recProxyAPI.Body.String())
	}

	reqProxyHTML := httptest.NewRequest(http.MethodGet, localBase+"/r/"+connID+"/", nil)
	addCookies(reqProxyHTML, ownerCookies)
	recProxyHTML := localEnv.serve(reqProxyHTML)
	if recProxyHTML.Code != http.StatusOK && recProxyHTML.Code != http.StatusSeeOther {
		t.Fatalf("proxy / unexpected status: %d", recProxyHTML.Code)
	}
	if recProxyHTML.Code == http.StatusSeeOther {
		loc := recProxyHTML.Header().Get("Location")
		if !strings.HasPrefix(loc, "/r/"+connID+"/") {
			t.Fatalf("expected rewritten Location prefix /r/%s/, got %q", connID, loc)
		}
	} else if !strings.Contains(recProxyHTML.Body.String(), `href="/r/`+connID+`/`) {
		t.Fatalf("expected rewritten HTML href prefix /r/%s/", connID)
	}

	reqProxyPostNoCSRF := httptest.NewRequest(http.MethodPost, localBase+"/r/"+connID+"/api/v1/workspaces", strings.NewReader(`{"name":"NoCSRF"}`))
	addCookies(reqProxyPostNoCSRF, ownerCookies)
	if rec := localEnv.serve(reqProxyPostNoCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("proxy POST without CSRF expected 403, got %d", rec.Code)
	}

	reqProxyPost := httptest.NewRequest(http.MethodPost, localBase+"/r/"+connID+"/api/v1/workspaces", strings.NewReader(`{"name":"Created Via Proxy"}`))
	addCookies(reqProxyPost, ownerCookies)
	reqProxyPost.Header.Set("Content-Type", "application/json")
	reqProxyPost.Header.Set("X-CSRF-Token", ownerCSRF)
	if rec := localEnv.serve(reqProxyPost); rec.Code != http.StatusCreated {
		t.Fatalf("proxy POST create ws failed: %d (%s)", rec.Code, rec.Body.String())
	}

	// Token refresh when access token is expired
	ownerA, err := localEnv.store.GetUserByEmail(context.Background(), "owner-a@example.org")
	if err != nil {
		t.Fatal(err)
	}
	rc, err := localEnv.store.GetRemoteConnection(context.Background(), ownerA.ID, connID)
	if err != nil {
		t.Fatal(err)
	}
	expired := localEnv.now.Add(-5 * time.Minute)
	rc.ExpiresAt = &expired
	newTok, err := localEnv.server.ensureValidRemoteToken(context.Background(), rc)
	if err != nil || newTok == "" || newTok == tokPair.AccessToken {
		t.Fatalf("expected refreshed access token distinct from original, got=%q err=%v", newTok, err)
	}

	// Delete remote connection
	reqDel := httptest.NewRequest(http.MethodDelete, localBase+"/api/v1/remotes/"+connID, nil)
	addCookies(reqDel, ownerCookies)
	reqDel.Header.Set("X-CSRF-Token", ownerCSRF)
	if rec := localEnv.serve(reqDel); rec.Code != http.StatusNoContent {
		t.Fatalf("DELETE /api/v1/remotes failed: %d (%s)", rec.Code, rec.Body.String())
	}
}

func TestFederationOAuthFlowAcrossTwoServers(t *testing.T) {
	t.Parallel()

	// Remote server B
	remoteEnv := newTestEnv(t, true, false)
	remoteSrv := httptest.NewServer(remoteEnv.server.Handler())
	t.Cleanup(remoteSrv.Close)
	remoteEnv.server.deps.Config.BaseURL = remoteSrv.URL

	idpRemote := newMockPassageDynamic(t)
	idpRemote.sub, idpRemote.email, idpRemote.name, idpRemote.groups = "sub-rem-bob", "bob@remote.org", "Remote Bob", []string{"metis_admin"}
	idpRemote.configureEnv(t, remoteEnv, remoteSrv.URL)

	bobRemRec := oidcRoundTrip(t, remoteEnv, idpRemote, remoteSrv.URL, "/")
	bobRemCookies, _ := sessionCookiesWithCSRF(t, remoteEnv, bobRemRec)
	bobRemCookie := bobRemCookies[0]

	// Local server A
	localEnv := newTestEnv(t, true, false)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localBase := "http://127.0.0.1:19090"
	localEnv.server.deps.Config.BaseURL = localBase
	localCookies, localCSRF := createSessionAndCSRF(t, localEnv, localBase, "local@example.org", "Local User", []string{"metis_user"})

	// 1. POST /api/v1/remotes/oauth/start on Server A
	startReq := httptest.NewRequest(http.MethodPost, localBase+"/api/v1/remotes/oauth/start", strings.NewReader(`{"name":"Bob Remote","server_url":"`+remoteSrv.URL+`"}`))
	addCookies(startReq, localCookies)
	startReq.Header.Set("Content-Type", "application/json")
	startReq.Header.Set("X-CSRF-Token", localCSRF)
	startRec := localEnv.serve(startReq)
	if startRec.Code != http.StatusOK {
		t.Fatalf("oauth/start failed: %d (%s)", startRec.Code, startRec.Body.String())
	}
	var startResp struct {
		AuthorizeURL string `json:"authorize_url"`
	}
	_ = json.Unmarshal(startRec.Body.Bytes(), &startResp)
	if !strings.HasPrefix(startResp.AuthorizeURL, remoteSrv.URL+"/oauth/authorize?") {
		t.Fatalf("unexpected authorize_url: %q", startResp.AuthorizeURL)
	}
	oauthStateCookies := startRec.Result().Cookies()

	// 2. Simulate user completing /oauth/authorize consent on Server B
	authURLParsed, _ := url.Parse(startResp.AuthorizeURL)
	cbURL := approveConsentOnEnv(t, remoteEnv, remoteSrv.URL, authURLParsed.RequestURI(), bobRemCookie)
	if !strings.HasPrefix(cbURL, localBase+"/api/v1/remotes/oauth/callback?") {
		t.Fatalf("unexpected remote callback redirect: %q", cbURL)
	}

	// 3. Complete /api/v1/remotes/oauth/callback on Server A
	reqCB := httptest.NewRequest(http.MethodGet, cbURL, nil)
	addCookies(reqCB, localCookies)
	for _, c := range oauthStateCookies {
		reqCB.AddCookie(c)
	}
	recCB := localEnv.serve(reqCB)
	if recCB.Code != http.StatusSeeOther || recCB.Header().Get("Location") != "/" {
		t.Fatalf("remote oauth callback failed: %d loc=%q (%s)", recCB.Code, recCB.Header().Get("Location"), recCB.Body.String())
	}

	// 4. Verify connection appears in GET /api/v1/remotes?probe=1
	reqList := httptest.NewRequest(http.MethodGet, localBase+"/api/v1/remotes?probe=1", nil)
	addCookies(reqList, localCookies)
	recList := localEnv.serve(reqList)
	if recList.Code != http.StatusOK || !strings.Contains(recList.Body.String(), "Bob Remote") {
		t.Fatalf("expected Bob Remote in list after OAuth callback, got %d (%s)", recList.Code, recList.Body.String())
	}

	// Verify HTML rewrite helper directly
	rewritten := string(rewriteRemoteHTMLPrefix([]byte(`<a href="/w/abc"><form action="/logout"><img src="/f/f1"><img src="/api/v1/files/f2"><link href="/static/app.css"><a href="//evil.test">`), "/r/conn1"))
	if !strings.Contains(rewritten, `href="/r/conn1/w/abc"`) ||
		!strings.Contains(rewritten, `action="/r/conn1/logout"`) ||
		!strings.Contains(rewritten, `src="/r/conn1/f/f1"`) ||
		!strings.Contains(rewritten, `src="/r/conn1/api/v1/files/f2"`) {
		t.Fatalf("rewriteRemoteHTMLPrefix mismatch: %s", rewritten)
	}
	if !strings.Contains(rewritten, `href="/static/app.css"`) || !strings.Contains(rewritten, `href="//evil.test"`) {
		t.Fatalf("rewriteRemoteHTMLPrefix modified local/protocol-relative path: %s", rewritten)
	}
	deskHTML := string(rewriteRemoteHTML([]byte(`<html><head><meta name="csrf-token" content="remote-bad"><script type="module" defer src="/static/islands/chrome.js"></script></head><body><input name="csrf_token" value="remote-bad"></body></html>`), "/r/conn1", "local-csrf-ok", true))
	if !strings.Contains(deskHTML, `<meta name="csrf-token" content="local-csrf-ok">`) ||
		!strings.Contains(deskHTML, `name="csrf_token" value="local-csrf-ok"`) ||
		strings.Contains(deskHTML, "remote-bad") {
		t.Fatalf("rewriteRemoteHTML did not replace CSRF tokens: %s", deskHTML)
	}
	wailsIdx := strings.Index(deskHTML, `<script type="module" src="/wails/runtime.js" nonce="`)
	chromeIdx := strings.Index(deskHTML, `src="/static/islands/chrome.js"`)
	if wailsIdx < 0 || chromeIdx < 0 || wailsIdx > chromeIdx {
		t.Fatalf("expected /wails/runtime.js before islands/chrome.js in %s", deskHTML)
	}
	if got := rewriteRemoteLocation("https://rem.test/p/1", "https://rem.test", "/r/c1"); got != "/r/c1/p/1" {
		t.Fatalf("rewriteRemoteLocation absolute mismatch: %q", got)
	}
	if got := rewriteRemoteLocation("https://rem.test", "https://rem.test", "/r/c1"); got != "/r/c1/" {
		t.Fatalf("rewriteRemoteLocation root mismatch: %q", got)
	}
}

func TestStandaloneWorkspaceKindRestriction(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, false, true)

	reqShared := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"Local Shared Denied","kind":"shared"}`))
	reqShared.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqShared); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("standalone shared workspace expected 422, got %d (%s)", rec.Code, rec.Body.String())
	}

	reqPriv := httptest.NewRequest(http.MethodPost, "/api/v1/workspaces", strings.NewReader(`{"name":"Local Private OK","kind":"private"}`))
	reqPriv.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqPriv); rec.Code != http.StatusCreated {
		t.Fatalf("standalone private workspace expected 201, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Standalone settings/servers loads cleanly and settings_nav hides Members
	recSrv := env.serve(httptest.NewRequest(http.MethodGet, "/w/local/settings/servers", nil))
	if recSrv.Code != http.StatusOK || !strings.Contains(recSrv.Body.String(), "Hosted Servers") {
		t.Fatalf("standalone GET /w/local/settings/servers: got %d", recSrv.Code)
	}
	if strings.Contains(recSrv.Body.String(), `/settings/members`) || strings.Contains(recSrv.Body.String(), `/settings/team`+`spaces`) {
		t.Fatalf("standalone settings nav must hide Members and removed settings routes")
	}
	if !strings.Contains(recSrv.Body.String(), `<span>Pages</span>`) {
		t.Fatalf("sidebar must show unified Pages tree")
	}
}

type issuedOAuthTokens struct {
	ClientID     string
	AccessToken  string
	RefreshToken string
}

func addCookies(req *http.Request, cookies []*http.Cookie) {
	if req.URL != nil && req.URL.Scheme != "" && req.URL.Host != "" && req.Header.Get("Origin") == "" {
		req.Header.Set("Origin", req.URL.Scheme+"://"+req.URL.Host)
	}
	for _, c := range cookies {
		req.AddCookie(c)
	}
}

func sessionCookiesWithCSRF(t *testing.T, env *testEnv, rec *httptest.ResponseRecorder) ([]*http.Cookie, string) {
	t.Helper()
	cookies := rec.Result().Cookies()
	sessCookie := cookieByName(cookies, auth.SessionCookieName)
	if sessCookie == nil {
		sessCookie = cookieByName(cookies, auth.DevSessionCookieName)
	}
	if sessCookie == nil {
		t.Fatalf("missing session cookie in %v", cookies)
	}
	sess, _, err := env.auth.ValidateSession(context.Background(), sessCookie.Value)
	if err != nil {
		t.Fatalf("ValidateSession: %v", err)
	}
	csrfTok, err := auth.GenerateCSRFToken(env.server.secretKey, sess.ID)
	if err != nil {
		t.Fatalf("GenerateCSRFToken: %v", err)
	}
	return []*http.Cookie{
		sessCookie,
		{Name: auth.CSRFCookieName, Value: csrfTok},
		{Name: auth.DevCSRFCookieName, Value: csrfTok},
	}, csrfTok
}

func createSessionAndCSRF(t *testing.T, env *testEnv, base, email, name string, groups []string) ([]*http.Cookie, string) {
	t.Helper()
	idp := newMockPassageDynamic(t)
	idp.sub = "sub-" + email
	idp.email = email
	idp.name = name
	idp.groups = groups
	idp.configureEnv(t, env, base)
	rec := oidcRoundTrip(t, env, idp, base, "/")
	return sessionCookiesWithCSRF(t, env, rec)
}

var reConsentHiddenInput = regexp.MustCompile(`<input\s+type="hidden"\s+name="([^"]+)"\s+value="([^"]*)"`)

func approveConsentOnEnv(t *testing.T, env *testEnv, base, authzRequestURI string, sess *http.Cookie) string {
	t.Helper()
	reqGet := httptest.NewRequest(http.MethodGet, base+authzRequestURI, nil)
	reqGet.AddCookie(sess)
	recGet := env.serve(reqGet)
	if recGet.Code == http.StatusFound {
		return recGet.Header().Get("Location")
	}
	if recGet.Code != http.StatusOK {
		t.Fatalf("GET %s failed: %d (%s)", authzRequestURI, recGet.Code, recGet.Body.String())
	}
	form := url.Values{"decision": {"approve"}}
	for _, m := range reConsentHiddenInput.FindAllStringSubmatch(recGet.Body.String(), -1) {
		form.Set(m[1], html.UnescapeString(m[2]))
	}
	reqPost := httptest.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(form.Encode()))
	reqPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqPost.Header.Set("Origin", base)
	reqPost.Header.Set("Sec-Fetch-Site", "same-origin")
	reqPost.AddCookie(sess)
	for _, c := range recGet.Result().Cookies() {
		reqPost.AddCookie(c)
	}
	recPost := env.serve(reqPost)
	if recPost.Code != http.StatusFound {
		t.Fatalf("POST /oauth/authorize failed: %d (%s)", recPost.Code, recPost.Body.String())
	}
	return recPost.Header().Get("Location")
}

func issueOAuthTokensForUser(t *testing.T, env *testEnv, base string, sess *http.Cookie, redirectURI string) issuedOAuthTokens {
	t.Helper()
	regReq := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"FedTest","redirect_uris":["`+redirectURI+`"],"grant_types":["authorization_code","refresh_token"],"token_endpoint_auth_method":"none"}`))
	regReq.Header.Set("Content-Type", "application/json")
	regRec := env.serve(regReq)
	if regRec.Code != http.StatusCreated {
		t.Fatalf("DCR failed: %d (%s)", regRec.Code, regRec.Body.String())
	}
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(regRec.Body.Bytes(), &regOut)
	if regOut.ClientID == "" {
		t.Fatal("missing client_id in DCR response")
	}

	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	authzURI := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(regOut.ClientID) +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&state=st-fed-1&scope=" + url.QueryEscape("mcp metis:read metis:write")
	locRaw := approveConsentOnEnv(t, env, base, authzURI, sess)
	loc, err := url.Parse(locRaw)
	if err != nil {
		t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("missing code in redirect %q", locRaw)
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {regOut.ClientID},
		"redirect_uri":  {redirectURI},
		"code_verifier": {verifier},
	}
	reqTok := httptest.NewRequest(http.MethodPost, base+"/oauth/token", strings.NewReader(form.Encode()))
	reqTok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTok := env.serve(reqTok)
	if recTok.Code != http.StatusOK {
		t.Fatalf("/oauth/token failed: %d (%s)", recTok.Code, recTok.Body.String())
	}
	var out struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
	}
	_ = json.Unmarshal(recTok.Body.Bytes(), &out)
	return issuedOAuthTokens{
		ClientID:     regOut.ClientID,
		AccessToken:  out.AccessToken,
		RefreshToken: out.RefreshToken,
	}
}

func TestFederationRemoteWSProxyLiveUpdates(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// Remote Server B bound to a real loopback port with matching Config.BaseURL / Hub AllowedOrigins
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	remoteBase := "http://" + ln.Addr().String()
	remoteEnv := newTestEnv(t, true, false)
	remCfg := remoteEnv.server.deps.Config
	remCfg.Mode = config.ModeServer
	remCfg.BaseURL = remoteBase
	remoteEnv.auth = auth.NewService(remoteEnv.store, auth.Config{
		SecretKey: []byte(remCfg.SecretKey),
		BaseURL:   remoteBase,
		Dev:       true,
		Now:       remoteEnv.server.nowFn,
	})
	remSrvCore, err := New(Deps{
		Config:  remCfg,
		Store:   remoteEnv.store,
		Auth:    remoteEnv.auth,
		Audit:   remoteEnv.audit,
		View:    remoteEnv.view,
		Jobs:    remoteEnv.jobs,
		Mailer:  remoteEnv.mailer,
		Metrics: remoteEnv.metrics,
		Logger:  remoteEnv.logger,
		Build:   "test-rem-ws",
		Now:     remoteEnv.server.nowFn,
	})
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	_ = remoteEnv.server.Close(ctx)
	remoteEnv.server = remSrvCore
	t.Cleanup(func() { _ = remSrvCore.Close(ctx) })

	remoteSrv := httptest.NewUnstartedServer(remoteEnv.server.Handler())
	remoteSrv.Listener = ln
	remoteSrv.Start()
	t.Cleanup(remoteSrv.Close)

	idpRemote := newMockPassageDynamic(t)
	idpRemote.sub, idpRemote.email, idpRemote.name, idpRemote.groups = "sub-ws-rem", "alice-rem@example.org", "Alice Remote", []string{"metis_user"}
	idpRemote.configureEnv(t, remoteEnv, remoteSrv.URL)

	remRec := oidcRoundTrip(t, remoteEnv, idpRemote, remoteSrv.URL, "/")
	remCookies, remCSRF := sessionCookiesWithCSRF(t, remoteEnv, remRec)
	remSessCookie := remCookies[0]
	remTokens := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, remSessCookie, "http://127.0.0.1:0/cb")

	// Create shared workspace + page + heading block on Server B
	wsReq := httptest.NewRequest(http.MethodPost, remoteSrv.URL+"/api/v1/workspaces", strings.NewReader(`{"name":"Shared WS","kind":"shared"}`))
	addCookies(wsReq, remCookies)
	wsReq.Header.Set("Content-Type", "application/json")
	wsReq.Header.Set("X-CSRF-Token", remCSRF)
	wsRec := remoteEnv.serve(wsReq)
	if wsRec.Code != http.StatusCreated {
		t.Fatalf("create remote shared ws failed: %d (%s)", wsRec.Code, wsRec.Body.String())
	}
	var wsOut struct {
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(wsRec.Body.Bytes(), &wsOut)
	remWSID := wsOut.Workspace.ID

	pgReq := httptest.NewRequest(http.MethodPost, remoteSrv.URL+"/api/v1/pages", strings.NewReader(`{"workspace_id":"`+remWSID+`","title":"Lipsum"}`))
	addCookies(pgReq, remCookies)
	pgReq.Header.Set("Content-Type", "application/json")
	pgReq.Header.Set("X-CSRF-Token", remCSRF)
	pgRec := remoteEnv.serve(pgReq)
	if pgRec.Code != http.StatusCreated {
		t.Fatalf("create remote page failed: %d (%s)", pgRec.Code, pgRec.Body.String())
	}
	var pgOut struct {
		Page struct {
			ID      string `json:"id"`
			Version int64  `json:"version"`
		} `json:"page"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &pgOut)
	remPageID := pgOut.Page.ID

	blockID := ids.New()
	insBody, _ := json.Marshal(map[string]any{
		"base_version": pgOut.Page.Version,
		"atomic":       true,
		"client_id":    "rem-init",
		"ops": []map[string]any{{
			"op_id":           ids.New(),
			"op":              "insert",
			"client_block_id": blockID,
			"type":            "heading",
			"props":           map[string]any{"level": 1, "text": []map[string]any{{"t": "text", "v": "Original Header"}}},
		}},
	})
	insRec := doAuthedJSONWithHeaders(remoteEnv, http.MethodPost, remoteSrv.URL+"/api/v1/pages/"+remPageID+"/ops", remCookies, remCSRF, map[string]string{"Origin": remoteSrv.URL, "Idempotency-Key": ids.New()}, insBody)
	if insRec.Code != http.StatusOK {
		t.Fatalf("insert heading failed: %d (%s)", insRec.Code, insRec.Body.String())
	}

	// Local Server A
	localEnv := newTestEnv(t, true, false)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true
	localSrv := httptest.NewServer(localEnv.server.Handler())
	t.Cleanup(localSrv.Close)
	localEnv.server.deps.Config.BaseURL = localSrv.URL

	localCookies, localCSRF := createSessionAndCSRF(t, localEnv, localSrv.URL, "alice-local@example.org", "Alice Local", []string{"metis_user"})
	otherCookies, _ := createSessionAndCSRF(t, localEnv, localSrv.URL, "bob-local@example.org", "Bob Local", []string{"metis_user"})

	connPayload, _ := json.Marshal(map[string]any{
		"name":         "Hosted Shared",
		"server_url":   remoteSrv.URL,
		"client_id":    remTokens.ClientID,
		"access_token": remTokens.AccessToken,
	})
	recConn := doAuthedJSONWithHeaders(localEnv, http.MethodPost, localSrv.URL+"/api/v1/remotes", localCookies, localCSRF, map[string]string{"Origin": localSrv.URL}, connPayload)
	if recConn.Code != http.StatusCreated {
		t.Fatalf("connect remote failed: %d (%s)", recConn.Code, recConn.Body.String())
	}
	var connOut struct {
		Remote struct {
			ID string `json:"id"`
		} `json:"remote"`
	}
	_ = json.Unmarshal(recConn.Body.Bytes(), &connOut)
	connID := connOut.Remote.ID

	cookieHeader := localCookies[0].Name + "=" + localCookies[0].Value
	wsURL := "ws" + strings.TrimPrefix(localSrv.URL, "http") + "/r/" + connID + "/api/v1/ws?workspace_id=" + url.QueryEscape(remWSID) + "&since=0"

	// Cross-origin WS upgrade must fail 403
	_, badOrigResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{realtime.Subprotocol},
		HTTPHeader:   http.Header{"Origin": []string{"https://evil.example"}, "Cookie": []string{cookieHeader}},
	})
	if err == nil || badOrigResp == nil || badOrigResp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for cross-origin proxied WS, got resp=%v err=%v", badOrigResp, err)
	}

	// Another local user cannot open Alice's /r/{connID}/api/v1/ws (404)
	otherHeader := otherCookies[0].Name + "=" + otherCookies[0].Value
	_, otherResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{realtime.Subprotocol},
		HTTPHeader:   http.Header{"Origin": []string{localSrv.URL}, "Cookie": []string{otherHeader}},
	})
	if err == nil || otherResp == nil || otherResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 for other user's proxied WS, got resp=%v err=%v", otherResp, err)
	}

	// Open proxied WebSocket on Server A -> Server B
	wsConn, wsResp, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols: []string{realtime.Subprotocol},
		HTTPHeader:   http.Header{"Origin": []string{localSrv.URL}, "Cookie": []string{cookieHeader}},
	})
	if err != nil {
		t.Fatalf("proxied WS dial failed: %v (resp=%v)", err, wsResp)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "")

	readWS := func() realtime.Frame {
		t.Helper()
		rctx, rcancel := context.WithTimeout(ctx, 5*time.Second)
		defer rcancel()
		_, data, rerr := wsConn.Read(rctx)
		if rerr != nil {
			t.Fatalf("read proxied WS frame failed: %v", rerr)
		}
		var f realtime.Frame
		if jerr := json.Unmarshal(data, &f); jerr != nil {
			t.Fatalf("decode WS frame %s: %v", string(data), jerr)
		}
		return f
	}

	hello := readWS()
	if hello.Type != realtime.FrameHello {
		t.Fatalf("expected hello frame, got %+v", hello)
	}
	subRaw, _ := json.Marshal(map[string]any{"type": realtime.FrameSub, "topics": []string{"page:" + remPageID}, "since": 0})
	if werr := wsConn.Write(ctx, websocket.MessageText, subRaw); werr != nil {
		t.Fatalf("write sub failed: %v", werr)
	}
	subAck := readWS()
	if subAck.Type != realtime.FrameSubscribed || len(subAck.Denied) != 0 {
		t.Fatalf("expected subscribed without denied topics, got %+v", subAck)
	}

	// Edit heading block directly on Remote Server B
	leaseBody, _ := json.Marshal(map[string]any{"block_id": blockID, "field": "text", "conn_id": "browser-conn"})
	leaseRec := doAuthedJSONWithHeaders(remoteEnv, http.MethodPost, remoteSrv.URL+"/api/v1/pages/"+remPageID+"/leases", remCookies, remCSRF, map[string]string{"Origin": remoteSrv.URL}, leaseBody)
	if leaseRec.Code != http.StatusOK {
		t.Fatalf("remote lease failed: %d (%s)", leaseRec.Code, leaseRec.Body.String())
	}
	var leaseOut struct {
		Lease struct {
			ID string `json:"id"`
		} `json:"lease"`
	}
	_ = json.Unmarshal(leaseRec.Body.Bytes(), &leaseOut)

	updBody, _ := json.Marshal(map[string]any{
		"base_version": pgOut.Page.Version + 1,
		"atomic":       true,
		"client_id":    "browser-conn",
		"ops": []map[string]any{{
			"op_id":         ids.New(),
			"op":            "update_text",
			"block_id":      blockID,
			"block_version": 1,
			"lease_id":      leaseOut.Lease.ID,
			"text":          []map[string]any{{"t": "text", "v": "Updated Header Live"}},
		}},
	})
	updRec := doAuthedJSONWithHeaders(remoteEnv, http.MethodPost, remoteSrv.URL+"/api/v1/pages/"+remPageID+"/ops", remCookies, remCSRF, map[string]string{"Origin": remoteSrv.URL, "Idempotency-Key": ids.New()}, updBody)
	if updRec.Code != http.StatusOK {
		t.Fatalf("remote update_text failed: %d (%s)", updRec.Code, updRec.Body.String())
	}

	var inv realtime.Frame
	for i := 0; i < 6; i++ {
		f := readWS()
		if f.Type == realtime.FrameInv && f.Topic == "page:"+remPageID {
			inv = f
			break
		}
	}
	if inv.Type != realtime.FrameInv || inv.Version < pgOut.Page.Version+2 {
		t.Fatalf("expected page inv frame via /r/%s/api/v1/ws, got %+v", connID, inv)
	}

	// Verify proxied snapshot endpoint serves the updated header to Local A
	snapReq := httptest.NewRequest(http.MethodGet, localSrv.URL+"/r/"+connID+"/api/v1/pages/"+remPageID+"/snapshot?since=2", nil)
	addCookies(snapReq, localCookies)
	snapRec := localEnv.serve(snapReq)
	if snapRec.Code != http.StatusOK || !strings.Contains(snapRec.Body.String(), "Updated Header Live") {
		t.Fatalf("proxied snapshot missing updated header: %d (%s)", snapRec.Code, snapRec.Body.String())
	}
}

func TestHostedCommentCountsAndLiveNotifications(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + ln.Addr().String()
	env := newTestEnv(t, true, false)
	cfg := env.server.deps.Config
	cfg.Mode = config.ModeServer
	cfg.BaseURL = baseURL
	env.auth = auth.NewService(env.store, auth.Config{
		SecretKey: []byte(cfg.SecretKey),
		BaseURL:   baseURL,
		Dev:       true,
		Now:       env.server.nowFn,
	})
	srvCore, err := New(Deps{
		Config:  cfg,
		Store:   env.store,
		Auth:    env.auth,
		Audit:   env.audit,
		View:    env.view,
		Jobs:    env.jobs,
		Mailer:  env.mailer,
		Metrics: env.metrics,
		Logger:  env.logger,
		Build:   "test-comments-notif",
		Now:     env.server.nowFn,
	})
	if err != nil {
		_ = ln.Close()
		t.Fatal(err)
	}
	_ = env.server.Close(ctx)
	env.server = srvCore
	t.Cleanup(func() { _ = srvCore.Close(ctx) })

	srv := httptest.NewUnstartedServer(env.server.Handler())
	srv.Listener = ln
	srv.Start()
	t.Cleanup(srv.Close)

	idpAlice := newMockPassageDynamic(t)
	idpAlice.sub, idpAlice.email, idpAlice.name, idpAlice.groups = "sub-c-alice", "alice-c@example.org", "Alice C", []string{"metis_user"}
	idpAlice.configureEnv(t, env, baseURL)
	aliceRec := oidcRoundTrip(t, env, idpAlice, baseURL, "/")
	aliceCookies, aliceCSRF := sessionCookiesWithCSRF(t, env, aliceRec)

	wsReq := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/workspaces", strings.NewReader(`{"name":"Shared Comments","kind":"shared"}`))
	addCookies(wsReq, aliceCookies)
	wsReq.Header.Set("Content-Type", "application/json")
	wsReq.Header.Set("X-CSRF-Token", aliceCSRF)
	wsRec := env.serve(wsReq)
	if wsRec.Code != http.StatusCreated {
		t.Fatalf("create shared ws failed: %d (%s)", wsRec.Code, wsRec.Body.String())
	}
	var wsOut struct {
		Workspace struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(wsRec.Body.Bytes(), &wsOut)

	aliceUser, err := env.store.GetUserByEmail(ctx, "alice-c@example.org")
	if err != nil {
		t.Fatal(err)
	}
	bobCookies, bobCSRF := createSessionAndCSRF(t, env, baseURL, "bob-c@example.org", "Bob C", []string{"metis_user"})
	bobUser, err := env.store.GetUserByEmail(ctx, "bob-c@example.org")
	if err != nil {
		t.Fatal(err)
	}
	addMemBody, _ := json.Marshal(map[string]any{"user_id": bobUser.ID, "role": "member"})
	addMemRec := doAuthedJSONWithHeaders(env, http.MethodPost, baseURL+"/api/v1/workspaces/"+wsOut.Workspace.ID+"/members", aliceCookies, aliceCSRF, map[string]string{"Origin": baseURL}, addMemBody)
	if addMemRec.Code != http.StatusCreated && addMemRec.Code != http.StatusOK {
		t.Fatalf("add Bob member failed: %d (%s)", addMemRec.Code, addMemRec.Body.String())
	}

	pgBody, _ := json.Marshal(map[string]any{"workspace_id": wsOut.Workspace.ID, "title": "Shared Article"})
	pgRec := doAuthedJSONWithHeaders(env, http.MethodPost, baseURL+"/api/v1/pages", aliceCookies, aliceCSRF, map[string]string{"Origin": baseURL}, pgBody)
	if pgRec.Code != http.StatusCreated {
		t.Fatalf("create page failed: %d (%s)", pgRec.Code, pgRec.Body.String())
	}
	var pgOut struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &pgOut)

	// Alice connects WS subscribed to page:<id> and inbox:<alice.ID>.
	tktRec := doAuthedJSONWithHeaders(env, http.MethodPost, baseURL+"/api/v1/ws-ticket", aliceCookies, aliceCSRF, map[string]string{"Origin": baseURL}, []byte(`{"workspace_id":"`+wsOut.Workspace.ID+`"}`))
	if tktRec.Code != http.StatusOK {
		t.Fatalf("ws-ticket failed: %d (%s)", tktRec.Code, tktRec.Body.String())
	}
	var tktOut struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(tktRec.Body.Bytes(), &tktOut)

	wsConn, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(baseURL, "http")+"/api/v1/ws?ticket="+url.QueryEscape(tktOut.Ticket), &websocket.DialOptions{
		Subprotocols: []string{realtime.Subprotocol},
		HTTPHeader:   http.Header{"Origin": []string{baseURL}},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer wsConn.Close(websocket.StatusNormalClosure, "")

	readWS := func() realtime.Frame {
		rctx, cancel := context.WithTimeout(ctx, 4*time.Second)
		defer cancel()
		_, raw, rerr := wsConn.Read(rctx)
		if rerr != nil {
			t.Fatalf("ws read failed: %v", rerr)
		}
		var f realtime.Frame
		_ = json.Unmarshal(raw, &f)
		return f
	}
	_ = readWS() // hello
	subRaw, _ := json.Marshal(map[string]any{"type": realtime.FrameSub, "topics": []string{"page:" + pgOut.Page.ID, "inbox:" + aliceUser.ID}, "since": 0})
	if werr := wsConn.Write(ctx, websocket.MessageText, subRaw); werr != nil {
		t.Fatal(werr)
	}
	_ = readWS() // subscribed

	// Bob starts a thread (no @mention) and posts 2 replies -> 3 live comments in 1 thread.
	thRec := doAuthedJSONWithHeaders(env, http.MethodPost, baseURL+"/api/v1/pages/"+pgOut.Page.ID+"/threads", bobCookies, bobCSRF, map[string]string{"Origin": baseURL}, []byte(`{"text":"First comment"}`))
	if thRec.Code != http.StatusCreated {
		t.Fatalf("Bob create thread failed: %d (%s)", thRec.Code, thRec.Body.String())
	}
	var thOut struct {
		Thread struct {
			ID string `json:"id"`
		} `json:"thread"`
	}
	_ = json.Unmarshal(thRec.Body.Bytes(), &thOut)

	var gotPageInv, gotInboxInv bool
	for i := 0; i < 6 && (!gotPageInv || !gotInboxInv); i++ {
		f := readWS()
		if f.Type == realtime.FrameInv && f.Topic == "page:"+pgOut.Page.ID {
			gotPageInv = true
		}
		if f.Type == realtime.FrameInv && f.Topic == "inbox:"+aliceUser.ID {
			gotInboxInv = true
		}
	}
	if !gotPageInv || !gotInboxInv {
		t.Fatalf("expected both page comments inv (%t) and inbox creator inv (%t)", gotPageInv, gotInboxInv)
	}

	var reply2ID string
	for idx, txt := range []string{"Reply two", "Reply three"} {
		repRec := doAuthedJSONWithHeaders(env, http.MethodPost, baseURL+"/api/v1/threads/"+thOut.Thread.ID+"/comments", bobCookies, bobCSRF, map[string]string{"Origin": baseURL}, []byte(`{"text":"`+txt+`"}`))
		if repRec.Code != http.StatusCreated {
			t.Fatalf("Bob reply failed: %d (%s)", repRec.Code, repRec.Body.String())
		}
		if idx == 0 {
			var ro struct {
				Comment struct {
					ID string `json:"id"`
				} `json:"comment"`
			}
			_ = json.Unmarshal(repRec.Body.Bytes(), &ro)
			reply2ID = ro.Comment.ID
		}
	}

	// SSR page HTML reflects 3 open comments in topbar, drawer tab, and thread banner.
	ssrReq := httptest.NewRequest(http.MethodGet, baseURL+"/w/"+wsOut.Workspace.Slug+"/p/"+pgOut.Page.ID, nil)
	addCookies(ssrReq, aliceCookies)
	ssrRec := env.serve(ssrReq)
	if ssrRec.Code != http.StatusOK {
		t.Fatalf("SSR page GET = %d", ssrRec.Code)
	}
	ssrBody := ssrRec.Body.String()
	for _, want := range []string{`Comments (<span id="topbar-comment-count">3</span>)`, `Comments&nbsp;(<span id="drawer-open-count">3</span>)`, `3 comments`} {
		if !strings.Contains(ssrBody, want) {
			t.Fatalf("SSR HTML missing %q", want)
		}
	}

	// Alice inbox notifications include Bob's comment on her page.
	notifRec := doAuthedJSONWithHeaders(env, http.MethodGet, baseURL+"/api/v1/notifications?workspace_id="+wsOut.Workspace.ID, aliceCookies, "", map[string]string{"Origin": baseURL}, nil)
	if notifRec.Code != http.StatusOK || !strings.Contains(notifRec.Body.String(), "commented on Shared Article") {
		t.Fatalf("expected comment notification in Alice inbox, got %d (%s)", notifRec.Code, notifRec.Body.String())
	}

	// Delete one reply -> open_comment_count drops from 3 to 2.
	delRec := doAuthedJSONWithHeaders(env, http.MethodPatch, baseURL+"/api/v1/comments/"+reply2ID, bobCookies, bobCSRF, map[string]string{"Origin": baseURL}, []byte(`{"delete":true}`))
	if delRec.Code != http.StatusOK {
		t.Fatalf("delete reply failed: %d (%s)", delRec.Code, delRec.Body.String())
	}
	listRec := doAuthedJSONWithHeaders(env, http.MethodGet, baseURL+"/api/v1/pages/"+pgOut.Page.ID+"/threads", aliceCookies, "", map[string]string{"Origin": baseURL}, nil)
	if listRec.Code != http.StatusOK || !strings.Contains(listRec.Body.String(), `"open_comment_count":2`) {
		t.Fatalf("expected open_comment_count=2 after delete, got %d (%s)", listRec.Code, listRec.Body.String())
	}
}

func TestFederationSanitizedErrorsWatchBootstrapAndOIDCConflict(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	// 1. B29: Sanitized remote probe errors and outbox last_error never expose raw dial tcp / host:port.
	deadLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	deadAddr := deadLn.Addr().String()
	_ = deadLn.Close()

	env := newTestEnv(t, true, false)
	env.server.deps.Config.FederationAllowPrivateNetwork = true
	srv := httptest.NewServer(env.server.Handler())
	t.Cleanup(srv.Close)
	env.server.deps.Config.BaseURL = srv.URL

	cookies, csrf := createSessionAndCSRF(t, env, srv.URL, "b29-user@example.org", "B29 User", []string{"metis_user"})
	connBody, _ := json.Marshal(map[string]any{
		"name":         "Dead Peer",
		"server_url":   "http://" + deadAddr,
		"access_token": "mts_at_dummy",
	})
	connRec := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/api/v1/remotes", cookies, csrf, map[string]string{"Origin": srv.URL}, connBody)
	if connRec.Code != http.StatusCreated {
		t.Fatalf("create dead remote failed: %d (%s)", connRec.Code, connRec.Body.String())
	}
	var connOut struct {
		Remote struct {
			ID string `json:"id"`
		} `json:"remote"`
	}
	_ = json.Unmarshal(connRec.Body.Bytes(), &connOut)
	if connOut.Remote.ID == "" {
		t.Fatalf("missing remote id in %s", connRec.Body.String())
	}

	probeRec := doAuthedJSONWithHeaders(env, http.MethodGet, srv.URL+"/api/v1/remotes?probe=1", cookies, "", map[string]string{"Origin": srv.URL}, nil)
	if probeRec.Code != http.StatusOK {
		t.Fatalf("probe failed: %d (%s)", probeRec.Code, probeRec.Body.String())
	}
	var probeOut struct {
		Remotes []struct {
			ID        string `json:"id"`
			ErrorCode string `json:"error_code"`
			Error     string `json:"error"`
		} `json:"remotes"`
	}
	if err := json.Unmarshal(probeRec.Body.Bytes(), &probeOut); err != nil || len(probeOut.Remotes) != 1 {
		t.Fatalf("decode probe response: %v (%s)", err, probeRec.Body.String())
	}
	if probeOut.Remotes[0].ErrorCode != "unreachable" || probeOut.Remotes[0].Error == "" || strings.Contains(probeOut.Remotes[0].Error, "dial tcp") || strings.Contains(probeOut.Remotes[0].Error, deadAddr) {
		t.Fatalf("expected sanitized probe error without raw dial/host details, got %+v", probeOut.Remotes[0])
	}

	// Enqueue an edit while peer is unreachable -> outbox item stores/returns sanitized last_error.
	opsBody, _ := json.Marshal(map[string]any{
		"base_version": 1,
		"client_id":    "b29-client",
		"ops":          []map[string]any{{"op_id": ids.New(), "op": "insert", "client_block_id": ids.New(), "type": "paragraph", "props": map[string]any{"text": []map[string]any{{"t": "text", "v": "queued"}}}}},
	})
	qRec := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/r/"+connOut.Remote.ID+"/api/v1/pages/"+ids.New()+"/ops", cookies, csrf, map[string]string{"Origin": srv.URL}, opsBody)
	if qRec.Code != http.StatusAccepted {
		t.Fatalf("expected 202 queued outbox item on unreachable peer, got %d (%s)", qRec.Code, qRec.Body.String())
	}
	obRec := doAuthedJSONWithHeaders(env, http.MethodGet, srv.URL+"/api/v1/remotes/"+connOut.Remote.ID+"/outbox", cookies, "", map[string]string{"Origin": srv.URL}, nil)
	if obRec.Code != http.StatusOK {
		t.Fatalf("outbox list failed: %d (%s)", obRec.Code, obRec.Body.String())
	}
	var obOut struct {
		Items []struct {
			LastError string `json:"last_error"`
		} `json:"items"`
	}
	if err := json.Unmarshal(obRec.Body.Bytes(), &obOut); err != nil {
		t.Fatalf("decode outbox response: %v (%s)", err, obRec.Body.String())
	}
	for _, it := range obOut.Items {
		if strings.Contains(it.LastError, "dial tcp") || strings.Contains(it.LastError, deadAddr) {
			t.Fatalf("outbox item leaked raw transport error: %q", it.LastError)
		}
	}

	// 2. B35: BootstrapData.WatchedPageIDs populated when user watches a page.
	u, err := env.store.GetUserByEmail(ctx, "b29-user@example.org")
	if err != nil {
		t.Fatal(err)
	}
	wsList, err := env.store.ListUserWorkspaces(ctx, u.ID)
	if err != nil || len(wsList) == 0 {
		t.Fatalf("ListUserWorkspaces: %+v err=%v", wsList, err)
	}
	pgRec := doAuthedJSONWithHeaders(env, http.MethodPost, srv.URL+"/api/v1/pages", cookies, csrf, map[string]string{"Origin": srv.URL}, []byte(`{"workspace_id":"`+wsList[0].ID+`","title":"Watchable Page"}`))
	if pgRec.Code != http.StatusCreated {
		t.Fatalf("create page failed: %d (%s)", pgRec.Code, pgRec.Body.String())
	}
	var pgOut struct {
		Page struct {
			ID string `json:"id"`
		} `json:"page"`
	}
	_ = json.Unmarshal(pgRec.Body.Bytes(), &pgOut)

	watchRec := doAuthedJSONWithHeaders(env, http.MethodPut, srv.URL+"/api/v1/pages/"+pgOut.Page.ID+"/watch", cookies, csrf, map[string]string{"Origin": srv.URL}, []byte(`{}`))
	if watchRec.Code != http.StatusOK {
		t.Fatalf("watch page failed: %d (%s)", watchRec.Code, watchRec.Body.String())
	}
	ssrReq := httptest.NewRequest(http.MethodGet, srv.URL+"/w/"+wsList[0].Slug+"/p/"+pgOut.Page.ID, nil)
	addCookies(ssrReq, cookies)
	ssrRec := env.serve(ssrReq)
	if ssrRec.Code != http.StatusOK {
		t.Fatalf("SSR page GET failed: %d", ssrRec.Code)
	}
	reBoot := regexp.MustCompile(`<script type="application/json" id="page-bootstrap">(.*?)</script>`)
	m := reBoot.FindStringSubmatch(ssrRec.Body.String())
	if len(m) != 2 {
		t.Fatalf("missing page-bootstrap script tag")
	}
	var boot struct {
		WatchedPageIDs []string `json:"watched_page_ids"`
	}
	if err := json.Unmarshal([]byte(html.UnescapeString(m[1])), &boot); err != nil {
		t.Fatalf("parse metis-bootstrap JSON: %v", err)
	}
	foundWatch := false
	for _, wid := range boot.WatchedPageIDs {
		if wid == pgOut.Page.ID {
			foundWatch = true
			break
		}
	}
	if !foundWatch {
		t.Fatalf("expected watched_page_ids to include %s, got %v", pgOut.Page.ID, boot.WatchedPageIDs)
	}

	// 3. B28: OIDC login refuses silent email rebind when (issuer, sub) differs -> /login?error=oidc_identity_conflict.
	oidcEnv := newTestEnv(t, false, false)
	oidcBase := "https://metis.example.com"
	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, oidcEnv, oidcBase)

	idp.sub, idp.email, idp.name, idp.groups = "sub-orig", "collision@example.org", "Original User", []string{"metis_user"}
	if rec1 := oidcRoundTrip(t, oidcEnv, idp, oidcBase, ""); rec1.Code != http.StatusSeeOther || rec1.Header().Get("Location") != "/" {
		t.Fatalf("first OIDC login expected 303 /, got %d loc=%q", rec1.Code, rec1.Header().Get("Location"))
	}

	idp.sub, idp.email, idp.name, idp.groups = "sub-other", "collision@example.org", "Other Sub", []string{"metis_user"}
	recConflict := oidcRoundTrip(t, oidcEnv, idp, oidcBase, "")
	if recConflict.Code != http.StatusSeeOther || !strings.Contains(recConflict.Header().Get("Location"), "error=oidc_identity_conflict") {
		t.Fatalf("expected oidc_identity_conflict redirect, got %d loc=%q", recConflict.Code, recConflict.Header().Get("Location"))
	}
	loginRec := env.serve(httptest.NewRequest(http.MethodGet, oidcBase+"/login?error=oidc_identity_conflict", nil))
	if loginRec.Code != http.StatusOK || !strings.Contains(loginRec.Body.String(), "workspace administrator") {
		t.Fatalf("expected administrator rebind message on /login?error=oidc_identity_conflict, got %d (%s)", loginRec.Code, loginRec.Body.String())
	}
}
