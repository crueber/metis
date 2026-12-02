package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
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
	tokPair := issueOAuthTokensForUser(t, remoteEnv, remoteSrv.URL, aliceRemCookies[0], "https://local.test/cb")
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

	// 2. Simulate user completing /oauth/authorize on Server B
	authURLParsed, _ := url.Parse(startResp.AuthorizeURL)
	reqRemoteAuthz := httptest.NewRequest(http.MethodGet, remoteSrv.URL+authURLParsed.RequestURI(), nil)
	reqRemoteAuthz.AddCookie(bobRemCookie)
	recRemoteAuthz := remoteEnv.serve(reqRemoteAuthz)
	if recRemoteAuthz.Code != http.StatusFound {
		t.Fatalf("remote /oauth/authorize failed: %d (%s)", recRemoteAuthz.Code, recRemoteAuthz.Body.String())
	}
	cbURL := recRemoteAuthz.Header().Get("Location")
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
	rewritten := string(rewriteRemoteHTMLPrefix([]byte(`<a href="/w/abc"><form action="/logout">`), "/r/conn1"))
	if !strings.Contains(rewritten, `href="/r/conn1/w/abc"`) || !strings.Contains(rewritten, `action="/r/conn1/logout"`) {
		t.Fatalf("rewriteRemoteHTMLPrefix mismatch: %s", rewritten)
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

	// Standalone settings/servers loads cleanly and settings_nav hides Members & Teamspaces
	recSrv := env.serve(httptest.NewRequest(http.MethodGet, "/w/local/settings/servers", nil))
	if recSrv.Code != http.StatusOK || !strings.Contains(recSrv.Body.String(), "Hosted Servers") {
		t.Fatalf("standalone GET /w/local/settings/servers: got %d", recSrv.Code)
	}
	if strings.Contains(recSrv.Body.String(), `/settings/members`) || strings.Contains(recSrv.Body.String(), `/settings/teamspaces`) {
		t.Fatalf("standalone settings nav must hide Members and Teamspaces tabs")
	}
	if !strings.Contains(recSrv.Body.String(), `<span>Pages</span>`) || strings.Contains(recSrv.Body.String(), `<span>Teamspaces</span>`) {
		t.Fatalf("sidebar must show unified Pages tree without Teamspaces section")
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
	authzURL := base + "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(regOut.ClientID) +
		"&redirect_uri=" + url.QueryEscape(redirectURI) +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&state=st-fed-1&scope=" + url.QueryEscape("mcp metis:read metis:write")
	reqAuthz := httptest.NewRequest(http.MethodGet, authzURL, nil)
	reqAuthz.AddCookie(sess)
	recAuthz := env.serve(reqAuthz)
	if recAuthz.Code != http.StatusFound {
		t.Fatalf("/oauth/authorize failed: %d (%s)", recAuthz.Code, recAuthz.Body.String())
	}
	loc, err := url.Parse(recAuthz.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	code := loc.Query().Get("code")
	if code == "" {
		t.Fatalf("missing code in redirect %q", recAuthz.Header().Get("Location"))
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
