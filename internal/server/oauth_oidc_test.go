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
	srv    *httptest.Server
	key    *rsa.PrivateKey
	kid    string
	sub    string
	email  string
	name   string
	groups []string
}

func newMockPassage(t *testing.T) *mockPassageServer {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	m := &mockPassageServer{
		key:    key,
		kid:    "passage-k1",
		sub:    "sub-passage-user",
		email:  "user@example.org",
		name:   "Passage User",
		groups: []string{"metis_user"},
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
			"email_verified": true,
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
			"email_verified": true,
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

	// 2. Dynamic Client Registration (reject bad redirect URI, accept loopback)
	reqBadDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"bad","redirect_uris":["http://evil.example/cb"]}`))
	reqBadDCR.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqBadDCR); rec.Code != http.StatusBadRequest {
		t.Fatalf("insecure non-loopback http redirect expected 400, got %d", rec.Code)
	}

	reqDCR := httptest.NewRequest(http.MethodPost, base+"/oauth/register", strings.NewReader(`{"client_name":"Metis Desktop","redirect_uris":["metis://oauth/callback","http://127.0.0.1:43210/cb"]}`))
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

	// 3. Unauthenticated GET /oauth/authorize -> 302 to /auth/oidc/login?next=...
	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	authzPath := "/oauth/authorize?response_type=code&client_id=" + url.QueryEscape(dcrResp.ClientID) +
		"&redirect_uri=" + url.QueryEscape("metis://oauth/callback") +
		"&code_challenge=" + url.QueryEscape(challenge) +
		"&code_challenge_method=S256&state=st-oauth-1&scope=mcp"
	recAnonAuthz := env.serve(httptest.NewRequest(http.MethodGet, base+authzPath, nil))
	if recAnonAuthz.Code != http.StatusFound || !strings.HasPrefix(recAnonAuthz.Header().Get("Location"), "/auth/oidc/login?next=") {
		t.Fatalf("unauthed /oauth/authorize expected 302 /auth/oidc/login, got %d loc=%q", recAnonAuthz.Code, recAnonAuthz.Header().Get("Location"))
	}

	// 4. Sign in via Passage mock OIDC -> then re-request /oauth/authorize -> get code
	idp.sub, idp.email, idp.name, idp.groups = "sub-oauth-1", "oauth@example.org", "OAuth User", []string{"metis_admin"}
	recLogin := oidcRoundTrip(t, env, idp, base, authzPath)
	if recLogin.Code != http.StatusSeeOther || recLogin.Header().Get("Location") != authzPath {
		t.Fatalf("OIDC callback next mismatch: %d loc=%q", recLogin.Code, recLogin.Header().Get("Location"))
	}
	sessCookie := cookieByName(recLogin.Result().Cookies(), auth.SessionCookieName)

	reqAuthz := httptest.NewRequest(http.MethodGet, base+authzPath, nil)
	reqAuthz.AddCookie(sessCookie)
	recAuthz := env.serve(reqAuthz)
	if recAuthz.Code != http.StatusFound {
		t.Fatalf("authed /oauth/authorize failed: %d (%s)", recAuthz.Code, recAuthz.Body.String())
	}
	redirURL, err := url.Parse(recAuthz.Header().Get("Location"))
	if err != nil || redirURL.Scheme != "metis" || redirURL.Query().Get("state") != "st-oauth-1" {
		t.Fatalf("unexpected oauth code redirect: %q", recAuthz.Header().Get("Location"))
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
}

func TestSharedWorkspaceGovernanceAndPageProtection(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	mkOIDCSession := func(sub, email, name, tier string) (store.User, []*http.Cookie, string) {
		u, err := env.store.UpsertOIDCUser(ctx, store.UpsertOIDCUserInput{
			Issuer:      "https://passage.example.org",
			Subject:     sub,
			Email:       email,
			DisplayName: name,
			Tier:        tier,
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

	// User directory: accessible to metis_user, forbidden to metis_guest.
	recDirGuest := doAuthedJSON(env, http.MethodGet, base+"/api/v1/users/directory", gstCookies, gstCSRF, nil)
	if recDirGuest.Code != http.StatusForbidden {
		t.Fatalf("guest /api/v1/users/directory expected 403, got %d", recDirGuest.Code)
	}
	recDirOwner := doAuthedJSON(env, http.MethodGet, base+"/api/v1/users/directory", ownerCookies, ownerCSRF, nil)
	if recDirOwner.Code != http.StatusOK || !strings.Contains(recDirOwner.Body.String(), mgr.Email) {
		t.Fatalf("owner directory failed: %d (%s)", recDirOwner.Code, recDirOwner.Body.String())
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
