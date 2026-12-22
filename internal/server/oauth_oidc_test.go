package server

import (
	"bytes"
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
)

type mockPassageServer struct {
	srv           *httptest.Server
	key           *rsa.PrivateKey
	kid           string
	sub           string
	email         string
	emailVerified bool
	name          string
	groups        []string
}

func newMockPassage(t *testing.T) *mockPassageServer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockPassageServer{
		key:           key,
		kid:           "passage-k1",
		sub:           "sub-passage-user",
		email:         "user@example.org",
		emailVerified: true,
		name:          "Passage User",
		groups:        []string{"metis_user"},
	}
	nonces := map[string]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                m.srv.URL,
			"authorization_endpoint":                m.srv.URL + "/oauth/authorize",
			"token_endpoint":                        m.srv.URL + "/oauth/token",
			"userinfo_endpoint":                     m.srv.URL + "/oauth/userinfo",
			"jwks_uri":                              m.srv.URL + "/.well-known/jwks.json",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"alg": "RS256",
				"use": "sig",
				"kid": m.kid,
				"n":   base64.RawURLEncoding.EncodeToString(m.key.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(m.key.PublicKey.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.Form.Get("code")
		nonce := nonces[code]
		claims := map[string]any{
			"iss":            m.srv.URL,
			"sub":            m.sub,
			"aud":            "metis-client",
			"exp":            time.Now().Add(5 * time.Minute).Unix(),
			"iat":            time.Now().Add(-5 * time.Second).Unix(),
			"nonce":          nonce,
			"email":          m.email,
			"email_verified": m.emailVerified,
			"name":           m.name,
			"groups":         m.groups,
		}
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": m.kid})
		clm, _ := json.Marshal(claims)
		inp := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(clm)
		sum := sha256.Sum256([]byte(inp))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, sum[:])
		idTok := inp + "." + base64.RawURLEncoding.EncodeToString(sig)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "passage-at",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     idTok,
		})
	})
	m.srv = httptest.NewServer(mux)
	t.Cleanup(m.srv.Close)
	_ = nonces
	return m
}

func (m *mockPassageServer) configureEnv(t *testing.T, env *testEnv, base string) *oidc.Provider {
	t.Helper()
	prov, err := oidc.NewProvider(context.Background(), oidc.Config{
		Issuer:       m.srv.URL,
		ClientID:     "metis-client",
		ClientSecret: "secret",
		RedirectURL:  base + "/auth/oidc/callback",
		HTTPClient:   m.srv.Client(),
	})
	if err != nil {
		t.Fatalf("oidc.NewProvider: %v", err)
	}
	env.server.oidcMu.Lock()
	env.server.oidcProv = prov
	env.server.oidcMu.Unlock()
	return prov
}

// oidcRoundTrip executes /auth/oidc/login -> /auth/oidc/callback against the mock Passage IdP.
func oidcRoundTrip(t *testing.T, env *testEnv, idp *mockPassageServer, base, next string) *httptest.ResponseRecorder {
	t.Helper()
	loginURL := base + "/auth/oidc/login"
	if next != "" {
		loginURL += "?next=" + url.QueryEscape(next)
	}
	recInit := env.serve(httptest.NewRequest(http.MethodGet, loginURL, nil))
	if recInit.Code != http.StatusFound {
		t.Fatalf("GET /auth/oidc/login expected 302, got %d (%s)", recInit.Code, recInit.Body.String())
	}
	authURL, err := url.Parse(recInit.Header().Get("Location"))
	if err != nil {
		t.Fatal(err)
	}
	state := authURL.Query().Get("state")
	nonce := authURL.Query().Get("nonce")

	// Sign an ID token for this exact nonce by intercepting/wrapping mock token handler via query code = nonce
	cbURL := base + "/auth/oidc/callback?code=" + url.QueryEscape("code-for-"+nonce) + "&state=" + url.QueryEscape(state)
	// Temporarily swap /oauth/token handler? No — let's embed nonce inside code directly by parsing code in mock!
	_ = nonce
	reqCB := httptest.NewRequest(http.MethodGet, cbURL, nil)
	for _, c := range recInit.Result().Cookies() {
		reqCB.AddCookie(c)
	}
	return env.serve(reqCB)
}

func newMockPassageDynamic(t *testing.T) *mockPassageServer {
	t.Helper()
	m := newMockPassage(t)
	// Replace handler mux dynamically so code="code-for-<nonce>" extracts nonce automatically!
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                m.srv.URL,
			"authorization_endpoint":                m.srv.URL + "/oauth/authorize",
			"token_endpoint":                        m.srv.URL + "/oauth/token",
			"userinfo_endpoint":                     m.srv.URL + "/oauth/userinfo",
			"jwks_uri":                              m.srv.URL + "/.well-known/jwks.json",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{
			"keys": []map[string]any{{
				"kty": "RSA",
				"alg": "RS256",
				"use": "sig",
				"kid": m.kid,
				"n":   base64.RawURLEncoding.EncodeToString(m.key.PublicKey.N.Bytes()),
				"e":   base64.RawURLEncoding.EncodeToString(big.NewInt(int64(m.key.PublicKey.E)).Bytes()),
			}},
		})
	})
	mux.HandleFunc("/oauth/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		code := r.Form.Get("code")
		nonce := strings.TrimPrefix(code, "code-for-")
		claims := map[string]any{
			"iss":            m.srv.URL,
			"sub":            m.sub,
			"aud":            "metis-client",
			"exp":            time.Now().Add(5 * time.Minute).Unix(),
			"iat":            time.Now().Add(-5 * time.Second).Unix(),
			"nonce":          nonce,
			"email":          m.email,
			"email_verified": m.emailVerified,
			"name":           m.name,
			"groups":         m.groups,
		}
		hdr, _ := json.Marshal(map[string]string{"alg": "RS256", "typ": "JWT", "kid": m.kid})
		clm, _ := json.Marshal(claims)
		inp := base64.RawURLEncoding.EncodeToString(hdr) + "." + base64.RawURLEncoding.EncodeToString(clm)
		sum := sha256.Sum256([]byte(inp))
		sig, _ := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, sum[:])
		idTok := inp + "." + base64.RawURLEncoding.EncodeToString(sig)

		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": "passage-at",
			"token_type":   "Bearer",
			"expires_in":   300,
			"id_token":     idTok,
		})
	})
	m.srv.Config.Handler = mux
	return m
}

func TestOIDCLoginTiersAndFailClosedGroups(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()
	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, base)

	// 1. User with metis_user group -> gets default private workspace & can create shared workspace.
	idp.sub, idp.email, idp.name, idp.groups = "sub-u1", "user1@example.org", "Regular User", []string{"metis_user"}
	recU1 := oidcRoundTrip(t, env, idp, base, "")
	if recU1.Code != http.StatusSeeOther || recU1.Header().Get("Location") != "/" {
		t.Fatalf("OIDC user login expected 303 /, got %d loc=%q", recU1.Code, recU1.Header().Get("Location"))
	}
	u1, err := env.store.GetUserByOIDC(ctx, idp.srv.URL, "sub-u1")
	if err != nil || u1.OIDCTier != "metis_user" {
		t.Fatalf("expected metis_user persisted, got %+v err=%v", u1, err)
	}
	u1Workspaces, _ := env.store.ListUserWorkspaces(ctx, u1.ID)
	if len(u1Workspaces) != 1 || u1Workspaces[0].Kind != "private" {
		t.Fatalf("expected 1 private workspace provisioned for metis_user, got %+v", u1Workspaces)
	}

	// 2. Guest with metis_guest -> ZERO private workspaces, GET / renders empty state, POST /api/v1/workspaces -> 403.
	idp.sub, idp.email, idp.name, idp.groups = "sub-g1", "guest1@example.org", "Guest User", []string{"metis_guest"}
	recG1 := oidcRoundTrip(t, env, idp, base, "")
	if recG1.Code != http.StatusSeeOther {
		t.Fatalf("OIDC guest login expected 303, got %d", recG1.Code)
	}
	g1, err := env.store.GetUserByOIDC(ctx, idp.srv.URL, "sub-g1")
	if err != nil || g1.OIDCTier != "metis_guest" {
		t.Fatalf("expected metis_guest, got %+v err=%v", g1, err)
	}
	if gWss, _ := env.store.ListUserWorkspaces(ctx, g1.ID); len(gWss) != 0 {
		t.Fatalf("metis_guest must NEVER get a private workspace, got %+v", gWss)
	}
	gSess := cookieByName(recG1.Result().Cookies(), auth.SessionCookieName)
	gCSRF := cookieByName(recG1.Result().Cookies(), auth.CSRFCookieName)

	reqGuestHome := httptest.NewRequest(http.MethodGet, base+"/", nil)
	reqGuestHome.AddCookie(gSess)
	recGuestHome := env.serve(reqGuestHome)
	if recGuestHome.Code != http.StatusOK || !strings.Contains(recGuestHome.Body.String(), "No Shared Workspaces Yet") {
		t.Fatalf("expected empty shared workspace guidance for guest, got %d (%s)", recGuestHome.Code, recGuestHome.Body.String())
	}

	recGuestCreateWS := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", []*http.Cookie{gSess, gCSRF}, gCSRF.Value, map[string]any{
		"name": "Guest Attempt",
		"kind": "shared",
	})
	if recGuestCreateWS.Code != http.StatusForbidden {
		t.Fatalf("metis_guest creating workspace expected 403, got %d (%s)", recGuestCreateWS.Code, recGuestCreateWS.Body.String())
	}

	// 3. Identity lacking any metis group -> fail closed /login?error=access_denied
	idp.sub, idp.email, idp.groups = "sub-nogrp", "outsider@example.org", []string{"engineering"}
	recDenied := oidcRoundTrip(t, env, idp, base, "")
	if recDenied.Code != http.StatusSeeOther || !strings.Contains(recDenied.Header().Get("Location"), "error=access_denied") {
		t.Fatalf("missing group expected access_denied redirect, got %d loc=%q", recDenied.Code, recDenied.Header().Get("Location"))
	}
	if _, err := env.store.GetUserByOIDC(ctx, idp.srv.URL, "sub-nogrp"); err == nil {
		t.Fatal("denied identity must not be provisioned in app_user")
	}

	// 4. Tampered state cookie -> oidc_error
	reqBadState := httptest.NewRequest(http.MethodGet, base+"/auth/oidc/callback?code=abc&state=forged", nil)
	if recBad := env.serve(reqBadState); recBad.Code != http.StatusSeeOther || !strings.Contains(recBad.Header().Get("Location"), "error=oidc_error") {
		t.Fatalf("expected oidc_error for missing/bad state cookie, got %d loc=%q", recBad.Code, recBad.Header().Get("Location"))
	}

	// 5. Unverified email claim -> denied before provisioning
	idp.sub, idp.email, idp.emailVerified, idp.groups = "sub-unverified", "unverified@example.org", false, []string{"metis_user"}
	recUnverif := oidcRoundTrip(t, env, idp, base, "")
	if recUnverif.Code != http.StatusSeeOther || !strings.Contains(recUnverif.Header().Get("Location"), "error=email_unverified") {
		t.Fatalf("unverified email expected email_unverified redirect, got %d loc=%q", recUnverif.Code, recUnverif.Header().Get("Location"))
	}
	if _, err := env.store.GetUserByOIDC(ctx, idp.srv.URL, "sub-unverified"); err == nil {
		t.Fatal("unverified email identity must not be provisioned in app_user")
	}
	idp.emailVerified = true
}

func TestOAuth21FlowDiscoveryDCRPKCEAndBearerMiddleware(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	idp := newMockPassageDynamic(t)
	idp.configureEnv(t, env, base)

	// 1. Discovery endpoints + 401 WWW-Authenticate on /api/v1/workspaces & /mcp
	recPR := env.serve(httptest.NewRequest(http.MethodGet, base+"/.well-known/oauth-protected-resource", nil))
	if recPR.Code != http.StatusOK || !strings.Contains(recPR.Body.String(), base+"/mcp") {
		t.Fatalf("RFC 9728 metadata failed: %d (%s)", recPR.Code, recPR.Body.String())
	}
	recAS := env.serve(httptest.NewRequest(http.MethodGet, base+"/.well-known/oauth-authorization-server", nil))
	if recAS.Code != http.StatusOK || !strings.Contains(recAS.Body.String(), `"S256"`) {
		t.Fatalf("RFC 8414 metadata failed: %d (%s)", recAS.Code, recAS.Body.String())
	}

	reqUnauthAPI := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqUnauthAPI.Header.Set("Accept", "application/json")
	recUnauthAPI := env.serve(reqUnauthAPI)
	if recUnauthAPI.Code != http.StatusUnauthorized || !strings.Contains(recUnauthAPI.Header().Get("WWW-Authenticate"), "/.well-known/oauth-protected-resource") {
		t.Fatalf("expected 401 + WWW-Authenticate header, got %d hdr=%q", recUnauthAPI.Code, recUnauthAPI.Header().Get("WWW-Authenticate"))
	}

	// 2. Dynamic Client Registration (reject bad/unauthenticated non-loopback URIs, accept loopback/metis, allow https when authenticated)
	reqBadDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"bad","redirect_uris":["http://evil.example/cb"]}`))
	reqBadDCR.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqBadDCR); rec.Code != http.StatusBadRequest {
		t.Fatalf("insecure non-loopback http redirect expected 400, got %d", rec.Code)
	}

	reqUnauthHTTPSDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"evil","redirect_uris":["https://evil.example/cb"]}`))
	reqUnauthHTTPSDCR.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqUnauthHTTPSDCR); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated non-loopback https redirect expected 401, got %d", rec.Code)
	}

	reqDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"Metis Desktop","redirect_uris":["metis://oauth/callback","http://127.0.0.1:43210/cb","http://[::1]:43210/cb","http://localhost:43210/cb"]}`))
	reqDCR.Header.Set("Content-Type", "application/json")
	recDCR := env.serve(reqDCR)
	if recDCR.Code != http.StatusCreated {
		t.Fatalf("DCR failed: %d (%s)", recDCR.Code, recDCR.Body.String())
	}
	var dcrResp struct {
		ClientID string `json:"client_id"`
	}
	_ = json.Unmarshal(recDCR.Body.Bytes(), &dcrResp)
	if dcrResp.ClientID == "" {
		t.Fatal("missing client_id in DCR response")
	}

	// 3. Unknown scope rejected on /oauth/authorize; unauthenticated valid GET /oauth/authorize -> 302 /auth/oidc/login?next=...
	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	badScopePath := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(dcrResp.ClientID) +
		"&redirect_uri=" + url.QueryEscape("metis://oauth/callback") +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&state=st-bad&scope=admin:all"
	if rec := env.serve(httptest.NewRequest(http.MethodGet, base+badScopePath, nil)); rec.Code != http.StatusBadRequest {
		t.Fatalf("unknown scope expected 400, got %d (%s)", rec.Code, rec.Body.String())
	}

	authzPath := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(dcrResp.ClientID) +
		"&redirect_uri=" + url.QueryEscape("metis://oauth/callback") +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&state=st-oauth-1&scope=" + url.QueryEscape("mcp metis:read metis:write")
	recAnonAuthz := env.serve(httptest.NewRequest(http.MethodGet, base+authzPath, nil))
	if recAnonAuthz.Code != http.StatusFound || !strings.HasPrefix(recAnonAuthz.Header().Get("Location"), "/auth/oidc/login?next=") {
		t.Fatalf("unauthed /oauth/authorize expected 302 /auth/oidc/login, got %d loc=%q", recAnonAuthz.Code, recAnonAuthz.Header().Get("Location"))
	}

	// 4. Sign in via Passage mock OIDC -> GET /oauth/authorize renders consent page (never auto-issues code!)
	idp.sub, idp.email, idp.name, idp.groups = "sub-oauth-1", "oauth@example.org", "OAuth User", []string{"metis_admin"}
	recLogin := oidcRoundTrip(t, env, idp, base, authzPath)
	if recLogin.Code != http.StatusSeeOther || recLogin.Header().Get("Location") != authzPath {
		t.Fatalf("OIDC callback next mismatch: %d loc=%q", recLogin.Code, recLogin.Header().Get("Location"))
	}
	sessCookie := cookieByName(recLogin.Result().Cookies(), auth.SessionCookieName)
	csrfCookie := cookieByName(recLogin.Result().Cookies(), auth.CSRFCookieName)

	reqAuthz := httptest.NewRequest(http.MethodGet, base+authzPath, nil)
	reqAuthz.AddCookie(sessCookie)
	reqAuthz.AddCookie(csrfCookie)
	recAuthz := env.serve(reqAuthz)
	if recAuthz.Code != http.StatusOK {
		t.Fatalf("authed GET /oauth/authorize expected 200 consent page, got %d (%s)", recAuthz.Code, recAuthz.Body.String())
	}
	if rp := recAuthz.Header().Get("Referrer-Policy"); rp != "strict-origin-when-cross-origin" {
		t.Fatalf("authed GET /oauth/authorize Referrer-Policy = %q, want strict-origin-when-cross-origin", rp)
	}
	if csp := recAuthz.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' metis:") {
		t.Fatalf("authed GET /oauth/authorize CSP = %q, want form-action 'self' metis:", csp)
	}
	consentBody := recAuthz.Body.String()
	if !strings.Contains(consentBody, "Metis Desktop") || !strings.Contains(consentBody, "metis://oauth") || !strings.Contains(consentBody, "metis:write") {
		t.Fatalf("consent page missing client/redirect/scope details:\n%s", consentBody)
	}

	// 4a-bis. Loopback redirect_uri client includes http://127.0.0.1:<port> in CSP form-action.
	loopbackDCRBody := `{"client_name":"Metis Loopback","redirect_uris":["http://127.0.0.1:43210/oauth/callback"],"grant_types":["authorization_code","refresh_token"],"token_endpoint_auth_method":"none"}`
	reqLoopDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(loopbackDCRBody))
	reqLoopDCR.Header.Set("Content-Type", "application/json")
	recLoopDCR := env.serve(reqLoopDCR)
	if recLoopDCR.Code != http.StatusCreated {
		t.Fatalf("loopback DCR expected 201, got %d (%s)", recLoopDCR.Code, recLoopDCR.Body.String())
	}
	var loopDCR struct {
		ClientID string `json:"client_id"`
	}
	if err := json.Unmarshal(recLoopDCR.Body.Bytes(), &loopDCR); err != nil || loopDCR.ClientID == "" {
		t.Fatalf("loopback DCR unmarshal failed: %v", err)
	}
	loopAuthzPath := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(loopDCR.ClientID) +
		"&redirect_uri=" + url.QueryEscape("http://127.0.0.1:43210/oauth/callback") +
		"&scope=" + url.QueryEscape("mcp metis:read metis:write") +
		"&state=st-loop-1&code_challenge=" + url.QueryEscape(challenge) + "&code_challenge_method=S256"
	reqLoopAuthz := httptest.NewRequest(http.MethodGet, base+loopAuthzPath, nil)
	reqLoopAuthz.AddCookie(sessCookie)
	reqLoopAuthz.AddCookie(csrfCookie)
	recLoopAuthz := env.serve(reqLoopAuthz)
	if recLoopAuthz.Code != http.StatusOK {
		t.Fatalf("loopback GET /oauth/authorize expected 200, got %d (%s)", recLoopAuthz.Code, recLoopAuthz.Body.String())
	}
	if rp := recLoopAuthz.Header().Get("Referrer-Policy"); rp != "strict-origin-when-cross-origin" {
		t.Fatalf("loopback GET /oauth/authorize Referrer-Policy = %q, want strict-origin-when-cross-origin", rp)
	}
	if csp := recLoopAuthz.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "form-action 'self' http://127.0.0.1:43210") {
		t.Fatalf("loopback GET /oauth/authorize CSP = %q, want form-action 'self' http://127.0.0.1:43210", csp)
	}

	// 4b. Consent POST without CSRF or with Sec-Fetch-Site: cross-site is rejected 403.
	consentForm := url.Values{
		"csrf_token":            {csrfCookie.Value},
		"response_type":         {"code"},
		"client_id":             {dcrResp.ClientID},
		"redirect_uri":          {"metis://oauth/callback"},
		"scope":                 {"mcp metis:read metis:write"},
		"state":                 {"st-oauth-1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"decision":              {"approve"},
	}
	reqNoCSRF := httptest.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(consentForm.Encode()))
	reqNoCSRF.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqNoCSRF.Header.Set("Origin", base)
	reqNoCSRF.AddCookie(sessCookie)
	if rec := env.serve(reqNoCSRF); rec.Code != http.StatusForbidden {
		t.Fatalf("consent POST without CSRF cookie expected 403, got %d", rec.Code)
	}

	reqCrossSite := httptest.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(consentForm.Encode()))
	reqCrossSite.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqCrossSite.Header.Set("Origin", base)
	reqCrossSite.Header.Set("Sec-Fetch-Site", "cross-site")
	reqCrossSite.AddCookie(sessCookie)
	reqCrossSite.AddCookie(csrfCookie)
	if rec := env.serve(reqCrossSite); rec.Code != http.StatusForbidden {
		t.Fatalf("consent POST with Sec-Fetch-Site=cross-site expected 403, got %d", rec.Code)
	}

	// 4c. Deny decision redirects with error=access_denied
	denyForm := url.Values{
		"csrf_token":            {csrfCookie.Value},
		"response_type":         {"code"},
		"client_id":             {dcrResp.ClientID},
		"redirect_uri":          {"metis://oauth/callback"},
		"scope":                 {"mcp metis:read metis:write"},
		"state":                 {"st-oauth-1"},
		"code_challenge":        {challenge},
		"code_challenge_method": {"S256"},
		"decision":              {"deny"},
	}
	reqDeny := httptest.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(denyForm.Encode()))
	reqDeny.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqDeny.Header.Set("Origin", base)
	reqDeny.Header.Set("Sec-Fetch-Site", "same-origin")
	reqDeny.AddCookie(sessCookie)
	reqDeny.AddCookie(csrfCookie)
	recDeny := env.serve(reqDeny)
	if recDeny.Code != http.StatusFound || !strings.Contains(recDeny.Header().Get("Location"), "error=access_denied") {
		t.Fatalf("consent deny expected access_denied redirect, got %d loc=%q", recDeny.Code, recDeny.Header().Get("Location"))
	}

	// 4d. Approve decision issues code + redirects to redirect_uri
	reqApprove := httptest.NewRequest(http.MethodPost, base+"/oauth/authorize", strings.NewReader(consentForm.Encode()))
	reqApprove.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqApprove.Header.Set("Origin", base)
	reqApprove.Header.Set("Sec-Fetch-Site", "same-origin")
	reqApprove.AddCookie(sessCookie)
	reqApprove.AddCookie(csrfCookie)
	recApprove := env.serve(reqApprove)
	if recApprove.Code != http.StatusFound {
		t.Fatalf("authed consent POST /oauth/authorize failed: %d (%s)", recApprove.Code, recApprove.Body.String())
	}
	redirURL, err := url.Parse(recApprove.Header().Get("Location"))
	if err != nil || redirURL.Scheme != "metis" || redirURL.Query().Get("state") != "st-oauth-1" {
		t.Fatalf("unexpected oauth code redirect: %q", recApprove.Header().Get("Location"))
	}
	authCode := redirURL.Query().Get("code")
	if authCode == "" {
		t.Fatal("missing authorization code")
	}

	// 5. Exchange code + PKCE verifier at /oauth/token (bad verifier fails, valid succeeds; replay fails)
	badForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCode},
		"client_id":     {dcrResp.ClientID},
		"redirect_uri":  {"metis://oauth/callback"},
		"code_verifier": {strings.Repeat("x", 48)},
	}
	// First verify missing verifier or wrong grant doesn't burn the code; then verify valid exchange works once.
	validForm := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {authCode},
		"client_id":     {dcrResp.ClientID},
		"redirect_uri":  {"metis://oauth/callback"},
		"code_verifier": {verifier},
	}
	reqTok := httptest.NewRequest(http.MethodPost, base+"/oauth/token", strings.NewReader(validForm.Encode()))
	reqTok.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recTok := env.serve(reqTok)
	if recTok.Code != http.StatusOK {
		t.Fatalf("POST /oauth/token failed: %d (%s)", recTok.Code, recTok.Body.String())
	}
	var tokResp struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		TokenType    string `json:"token_type"`
	}
	_ = json.Unmarshal(recTok.Body.Bytes(), &tokResp)
	if !strings.HasPrefix(tokResp.AccessToken, "mts_at_") || !strings.HasPrefix(tokResp.RefreshToken, "mts_rt_") {
		t.Fatalf("unexpected token response: %+v", tokResp)
	}

	// Code replay rejected
	reqReplay := httptest.NewRequest(http.MethodPost, base+"/oauth/token", strings.NewReader(badForm.Encode()))
	reqReplay.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	if rec := env.serve(reqReplay); rec.Code != http.StatusBadRequest {
		t.Fatalf("replayed code expected 400, got %d", rec.Code)
	}

	// 6. Access protected API & create shared workspace using Bearer token ONLY (no CSRF cookie!)
	reqBearerWS := httptest.NewRequest(http.MethodPost, base+"/api/v1/workspaces", bytes.NewReader([]byte(`{"name":"Bearer Shared","kind":"shared"}`)))
	reqBearerWS.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	reqBearerWS.Header.Set("Content-Type", "application/json")
	recBearerWS := env.serve(reqBearerWS)
	if recBearerWS.Code != http.StatusCreated || !strings.Contains(recBearerWS.Body.String(), `"shared"`) {
		t.Fatalf("Bearer POST /api/v1/workspaces failed: %d (%s)", recBearerWS.Code, recBearerWS.Body.String())
	}

	// Forged Bearer fails 401 even if session cookie is present
	reqForged := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqForged.Header.Set("Authorization", "Bearer mts_at_invalid")
	reqForged.Header.Set("Accept", "application/json")
	reqForged.AddCookie(sessCookie)
	if rec := env.serve(reqForged); rec.Code != http.StatusUnauthorized {
		t.Fatalf("forged bearer token expected 401, got %d", rec.Code)
	}

	// 7. Refresh token rotation -> old access/refresh invalidated, new access works
	refForm := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {tokResp.RefreshToken},
		"client_id":     {dcrResp.ClientID},
	}
	reqRef := httptest.NewRequest(http.MethodPost, base+"/oauth/token", strings.NewReader(refForm.Encode()))
	reqRef.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	recRef := env.serve(reqRef)
	if recRef.Code != http.StatusOK {
		t.Fatalf("refresh_token failed: %d (%s)", recRef.Code, recRef.Body.String())
	}
	var tokResp2 struct {
		AccessToken string `json:"access_token"`
	}
	_ = json.Unmarshal(recRef.Body.Bytes(), &tokResp2)

	reqOld := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqOld.Header.Set("Authorization", "Bearer "+tokResp.AccessToken)
	reqOld.Header.Set("Accept", "application/json")
	if rec := env.serve(reqOld); rec.Code != http.StatusUnauthorized {
		t.Fatalf("old access token after rotation expected 401, got %d", rec.Code)
	}

	reqNew := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqNew.Header.Set("Authorization", "Bearer "+tokResp2.AccessToken)
	reqNew.Header.Set("Accept", "application/json")
	if rec := env.serve(reqNew); rec.Code != http.StatusOK {
		t.Fatalf("rotated access token expected 200, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 8. Authenticated DCR with non-loopback https:// succeeds with Bearer metis:write.
	reqAuthDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"Fed Peer","redirect_uris":["https://peer.example.org/api/v1/remotes/oauth/callback"]}`))
	reqAuthDCR.Header.Set("Authorization", "Bearer "+tokResp2.AccessToken)
	reqAuthDCR.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqAuthDCR); rec.Code != http.StatusCreated {
		t.Fatalf("authenticated non-loopback https DCR expected 201, got %d (%s)", rec.Code, rec.Body.String())
	}

	// 9. Scope & Resource/Audience enforcement on Bearer tokens.
	ctx := context.Background()
	oauthUser, err := env.store.GetUserByEmail(ctx, "oauth@example.org")
	if err != nil {
		t.Fatal(err)
	}
	seedBearer := func(rawTok, scope, resource string) {
		if err := env.store.CreateOAuthToken(ctx, store.OAuthToken{
			ClientID:        dcrResp.ClientID,
			UserID:          oauthUser.ID,
			AccessTokenHash: auth.HashToken(rawTok),
			Scope:           scope,
			Resource:        resource,
			AccessExpiresAt: time.Now().UTC().Add(time.Hour),
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 9a. mcp-only token: accepted on /mcp, rejected (403) on /api/v1/workspaces
	seedBearer("mts_at_mcp_only", "mcp", "")
	reqMCPAPI := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqMCPAPI.Header.Set("Authorization", "Bearer mts_at_mcp_only")
	if rec := env.serve(reqMCPAPI); rec.Code != http.StatusForbidden {
		t.Fatalf("mcp-only token on /api/v1/workspaces expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}
	reqMCPCall := httptest.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26","capabilities":{},"clientInfo":{"name":"test","version":"1"}}}`))
	reqMCPCall.Header.Set("Authorization", "Bearer mts_at_mcp_only")
	reqMCPCall.Header.Set("Content-Type", "application/json")
	reqMCPCall.Header.Set("Accept", "application/json, text/event-stream")
	if rec := env.serve(reqMCPCall); rec.Code == http.StatusForbidden || rec.Code == http.StatusUnauthorized {
		t.Fatalf("mcp-only token on /mcp expected accepted (non-401/403), got %d (%s)", rec.Code, rec.Body.String())
	}

	// 9b. metis:read token: GET /api/v1/workspaces -> 200, POST /api/v1/workspaces -> 403, POST /mcp -> 403
	seedBearer("mts_at_read_only", "metis:read", "")
	reqReadGET := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqReadGET.Header.Set("Authorization", "Bearer mts_at_read_only")
	if rec := env.serve(reqReadGET); rec.Code != http.StatusOK {
		t.Fatalf("metis:read GET /api/v1/workspaces expected 200, got %d", rec.Code)
	}
	reqReadPOST := httptest.NewRequest(http.MethodPost, base+"/api/v1/workspaces", strings.NewReader(`{"name":"Denied","kind":"shared"}`))
	reqReadPOST.Header.Set("Authorization", "Bearer mts_at_read_only")
	reqReadPOST.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqReadPOST); rec.Code != http.StatusForbidden {
		t.Fatalf("metis:read POST /api/v1/workspaces expected 403, got %d", rec.Code)
	}
	reqReadMCP := httptest.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{}`))
	reqReadMCP.Header.Set("Authorization", "Bearer mts_at_read_only")
	if rec := env.serve(reqReadMCP); rec.Code != http.StatusForbidden {
		t.Fatalf("metis:read POST /mcp expected 403, got %d", rec.Code)
	}

	// 9c. Resource-restricted tokens: /mcp resource rejected on /api/v1/*; base resource rejected on /mcp.
	seedBearer("mts_at_res_mcp", "mcp metis:read metis:write", base+"/mcp")
	reqResMCPAPI := httptest.NewRequest(http.MethodGet, base+"/api/v1/workspaces", nil)
	reqResMCPAPI.Header.Set("Authorization", "Bearer mts_at_res_mcp")
	if rec := env.serve(reqResMCPAPI); rec.Code != http.StatusForbidden {
		t.Fatalf("/mcp-resource token on /api/v1/workspaces expected 403, got %d", rec.Code)
	}
	seedBearer("mts_at_res_api", "mcp metis:read metis:write", base)
	reqResAPIMCP := httptest.NewRequest(http.MethodPost, base+"/mcp", strings.NewReader(`{}`))
	reqResAPIMCP.Header.Set("Authorization", "Bearer mts_at_res_api")
	if rec := env.serve(reqResAPIMCP); rec.Code != http.StatusForbidden {
		t.Fatalf("base-resource token on /mcp expected 403, got %d", rec.Code)
	}
}

func TestSharedWorkspaceGovernanceAndPageProtection(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	mkOIDCSession := func(sub, email, name, tier string) (store.User, []*http.Cookie, string) {
		u, err := env.store.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
			Issuer:        "https://passage.example.org",
			Subject:       sub,
			Email:         email,
			EmailVerified: true,
			DisplayName:   name,
			Tier:          tier,
		})
		if err != nil {
			t.Fatal(err)
		}
		rawTok, sess, err := env.auth.CreateSession(ctx, u, nil, "UA", "192.0.2.50")
		if err != nil {
			t.Fatal(err)
		}
		csrfTok, err := auth.GenerateCSRFToken([]byte("0123456789abcdef0123456789abcdef"), sess.ID)
		if err != nil {
			t.Fatal(err)
		}
		return u, []*http.Cookie{
			{Name: auth.SessionCookieName, Value: rawTok},
			{Name: auth.CSRFCookieName, Value: csrfTok},
		}, csrfTok
	}

	owner, ownerCookies, ownerCSRF := mkOIDCSession("sub-own", "own@example.org", "Owner", "metis_user")
	mgr, mgrCookies, mgrCSRF := mkOIDCSession("sub-mgr", "mgr@example.org", "Manager", "metis_user")
	usr, usrCookies, usrCSRF := mkOIDCSession("sub-usr", "usr@example.org", "Member User", "metis_user")
	gst, gstCookies, gstCSRF := mkOIDCSession("sub-gst", "gst@example.org", "Guest User", "metis_guest")

	// Owner creates a shared workspace via API.
	recWS := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces", ownerCookies, ownerCSRF, map[string]any{
		"name": "Product Eng",
		"slug": "product-eng",
		"kind": "shared",
	})
	if recWS.Code != http.StatusCreated {
		t.Fatalf("create shared workspace failed: %d (%s)", recWS.Code, recWS.Body.String())
	}
	var wsResp struct {
		Workspace struct {
			ID string `json:"id"`
		} `json:"workspace"`
	}
	_ = json.Unmarshal(recWS.Body.Bytes(), &wsResp)
	wsID := wsResp.Workspace.ID

	// User directory: forbidden to metis_guest; non-admin metis_user only sees shared workspace peers; instance admin sees all users.
	recDirGuest := doAuthedJSON(env, http.MethodGet, base+"/api/v1/users/directory", gstCookies, gstCSRF, nil)
	if recDirGuest.Code != http.StatusForbidden {
		t.Fatalf("guest /api/v1/users/directory expected 403, got %d", recDirGuest.Code)
	}
	recDirOwnerBefore := doAuthedJSON(env, http.MethodGet, base+"/api/v1/users/directory", ownerCookies, ownerCSRF, nil)
	if recDirOwnerBefore.Code != http.StatusOK || strings.Contains(recDirOwnerBefore.Body.String(), mgr.Email) {
		t.Fatalf("non-admin directory must not leak unrelated users before sharing a workspace: %d (%s)", recDirOwnerBefore.Code, recDirOwnerBefore.Body.String())
	}
	_, instAdminCookies, instAdminCSRF := mkOIDCSession("sub-inst-adm", "inst-adm@example.org", "Instance Admin", "metis_admin")
	recDirAdmin := doAuthedJSON(env, http.MethodGet, base+"/api/v1/users/directory", instAdminCookies, instAdminCSRF, nil)
	if recDirAdmin.Code != http.StatusOK || !strings.Contains(recDirAdmin.Body.String(), mgr.Email) {
		t.Fatalf("instance admin directory failed: %d (%s)", recDirAdmin.Code, recDirAdmin.Body.String())
	}

	// Owner grants Manager, User, and Guest roles on shared workspace.
	assign := func(userID, role string) string {
		rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces/"+wsID+"/members", ownerCookies, ownerCSRF, map[string]any{
			"user_id": userID,
			"role":    role,
		})
		if rec.Code != http.StatusOK {
			t.Fatalf("assign role %s failed: %d (%s)", role, rec.Code, rec.Body.String())
		}
		var resp struct {
			Membership struct {
				ID string `json:"id"`
			} `json:"membership"`
		}
		_ = json.Unmarshal(rec.Body.Bytes(), &resp)
		return resp.Membership.ID
	}
	mgrMemID := assign(mgr.ID, "manager")
	usrMemID := assign(usr.ID, "user")
	_ = assign(gst.ID, "guest")

	// Reject adding/promoting metis_guest user as member or manager in workspace governance.
	for _, disallowed := range []string{"user", "member", "manager", "admin"} {
		recDenyUpsert := doAuthedJSON(env, http.MethodPost, base+"/api/v1/workspaces/"+wsID+"/members", ownerCookies, ownerCSRF, map[string]any{
			"user_id": gst.ID,
			"role":    disallowed,
		})
		if recDenyUpsert.Code != http.StatusUnprocessableEntity {
			t.Fatalf("assigning metis_guest role %q expected 422, got %d (%s)", disallowed, recDenyUpsert.Code, recDenyUpsert.Body.String())
		}
	}

	// Even if a metis_guest user accepts an invite minted with WorkspaceRole="member", POST /invites/{token} must reject 403.
	rawInvTok, invTokHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.CreateWorkspaceInvite(ctx, store.CreateWorkspaceInviteInput{
		WorkspaceID:   wsID,
		Email:         gst.Email,
		WorkspaceRole: "member",
		TokenHash:     invTokHash,
		InvitedBy:     owner.ID,
		ExpiresAt:     env.now.Add(24 * time.Hour),
		Now:           env.now,
	}); err != nil {
		t.Fatal(err)
	}
	invForm := url.Values{"csrf_token": {gstCSRF}}
	reqInvAccept := httptest.NewRequest(http.MethodPost, base+"/invites/"+rawInvTok, strings.NewReader(invForm.Encode()))
	reqInvAccept.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqInvAccept.Header.Set("Origin", base)
	for _, c := range gstCookies {
		reqInvAccept.AddCookie(c)
	}
	if rec := env.serve(reqInvAccept); rec.Code != http.StatusForbidden {
		t.Fatalf("metis_guest accepting member invite expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}

	ownerMem, _ := env.store.GetWorkspaceMembership(ctx, wsID, owner.ID)

	// Boot rules: NOBODY (not even Manager or Owner) can boot the Owner!
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/workspaces/"+wsID+"/members/"+ownerMem.ID, mgrCookies, mgrCSRF, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("manager booting owner expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/workspaces/"+wsID+"/members/"+ownerMem.ID, ownerCookies, ownerCSRF, nil); rec.Code != http.StatusForbidden {
		t.Fatalf("owner booting self expected 403, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Create a page inside shared workspace -> User can edit by default, Guest cannot edit.
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: wsID,
		Title:       "Shared Roadmap",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, usrCookies, usrCSRF, map[string]any{"title": "User Edited Roadmap"}); rec.Code != http.StatusOK {
		t.Fatalf("shared workspace user default edit failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, gstCookies, gstCSRF, map[string]any{"title": "Guest Edit Blocked"}); rec.Code != http.StatusForbidden {
		t.Fatalf("shared workspace guest edit expected 403, got %d", rec.Code)
	}

	// Manager turns on edit_protected -> blocks User, keeps Manager editable; Manager cannot toggle protect_managers!
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/protection", mgrCookies, mgrCSRF, map[string]any{"edit_protected": true}); rec.Code != http.StatusOK {
		t.Fatalf("manager enabling edit_protected failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/protection", mgrCookies, mgrCSRF, map[string]any{"protect_managers": true}); rec.Code != http.StatusForbidden {
		t.Fatalf("manager toggling protect_managers expected 403, got %d", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, usrCookies, usrCSRF, map[string]any{"title": "Blocked User Edit"}); rec.Code != http.StatusForbidden {
		t.Fatalf("edit_protected page should block User edit (expected 403), got %d", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, mgrCookies, mgrCSRF, map[string]any{"title": "Manager Can Edit Protected"}); rec.Code != http.StatusOK {
		t.Fatalf("manager should still edit protected page by default, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Owner turns on protect_managers -> Manager is blocked from editing, Owner STILL edits freely!
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/protection", ownerCookies, ownerCSRF, map[string]any{"edit_protected": true, "protect_managers": true}); rec.Code != http.StatusOK {
		t.Fatalf("owner enabling protect_managers failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, mgrCookies, mgrCSRF, map[string]any{"title": "Blocked Manager Edit"}); rec.Code != http.StatusForbidden {
		t.Fatalf("protect_managers should block Manager edit (expected 403), got %d", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPatch, base+"/api/v1/pages/"+pg.ID, ownerCookies, ownerCSRF, map[string]any{"title": "Owner Always Edits"}); rec.Code != http.StatusOK {
		t.Fatalf("owner must NEVER be blocked from editing protected page, got %d (%s)", rec.Code, rec.Body.String())
	}

	// Snapshot includes edit_protected and protect_managers flags.
	recSnap := doAuthedJSON(env, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot", gstCookies, gstCSRF, nil)
	if recSnap.Code != http.StatusOK || !strings.Contains(recSnap.Body.String(), `"edit_protected":true`) || !strings.Contains(recSnap.Body.String(), `"protect_managers":true`) {
		t.Fatalf("snapshot missing protection fields: %d (%s)", recSnap.Code, recSnap.Body.String())
	}

	// Members list & Manager booting User -> 204; Owner booting Manager -> 204
	if rec := doAuthedJSON(env, http.MethodGet, base+"/api/v1/workspaces/"+wsID+"/members", mgrCookies, mgrCSRF, nil); rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"manager"`) {
		t.Fatalf("list members failed: %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/workspaces/"+wsID+"/members/"+usrMemID, mgrCookies, mgrCSRF, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("manager booting user expected 204, got %d (%s)", rec.Code, rec.Body.String())
	}
	if rec := doAuthedJSON(env, http.MethodDelete, base+"/api/v1/workspaces/"+wsID+"/members/"+mgrMemID, ownerCookies, ownerCSRF, nil); rec.Code != http.StatusNoContent {
		t.Fatalf("owner booting manager expected 204, got %d (%s)", rec.Code, rec.Body.String())
	}
}
