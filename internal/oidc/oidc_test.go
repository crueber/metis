package oidc

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"
)

type mockIDP struct {
	server           *httptest.Server
	key              *rsa.PrivateKey
	kid              string
	idTokenGroups    any
	userInfoGroup    any
	nonceOverride    string
	omitIDToken      bool
	tokenStatus      int
	omitEmailVerif   bool
	emailVerifiedVal bool
	userInfoVerif    *bool
}

func newMockIDP(t *testing.T) *mockIDP {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("rsa key: %v", err)
	}
	m := &mockIDP{
		key:              key,
		kid:              "test-key-1",
		tokenStatus:      http.StatusOK,
		emailVerifiedVal: true,
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/.well-known/openid-configuration", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]any{
			"issuer":                                m.server.URL,
			"authorization_endpoint":                m.server.URL + "/oauth/authorize",
			"token_endpoint":                        m.server.URL + "/oauth/token",
			"userinfo_endpoint":                     m.server.URL + "/oauth/userinfo",
			"jwks_uri":                              m.server.URL + "/.well-known/jwks.json",
			"response_types_supported":              []string{"code"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{"RS256"},
		})
	})
	mux.HandleFunc("/.well-known/jwks.json", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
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
		if m.tokenStatus != http.StatusOK {
			http.Error(w, "token error", m.tokenStatus)
			return
		}
		if err := r.ParseForm(); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		if r.Form.Get("code_verifier") == "" {
			http.Error(w, "missing code_verifier", http.StatusBadRequest)
			return
		}
		nonce := "nonce-123"
		if m.nonceOverride != "" {
			nonce = m.nonceOverride
		}
		claims := map[string]any{
			"iss":   m.server.URL,
			"sub":   "sub-passage-1",
			"aud":   "metis-client",
			"exp":   time.Now().Add(5 * time.Minute).Unix(),
			"iat":   time.Now().Add(-10 * time.Second).Unix(),
			"nonce": nonce,
			"email": "ada@example.org",
			"name":  "Ada Lovelace",
		}
		if !m.omitEmailVerif {
			claims["email_verified"] = m.emailVerifiedVal
		}
		if m.idTokenGroups != nil {
			claims["groups"] = m.idTokenGroups
		}
		resp := map[string]any{
			"access_token": "acc-tok",
			"token_type":   "Bearer",
			"expires_in":   300,
		}
		if !m.omitIDToken {
			resp["id_token"] = m.signJWT(t, claims)
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})
	mux.HandleFunc("/oauth/userinfo", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		payload := map[string]any{
			"sub":   "sub-passage-1",
			"email": "ada@example.org",
		}
		if m.userInfoGroup != nil {
			payload["groups"] = m.userInfoGroup
		}
		if m.userInfoVerif != nil {
			payload["email_verified"] = *m.userInfoVerif
		}
		_ = json.NewEncoder(w).Encode(payload)
	})
	m.server = httptest.NewServer(mux)
	t.Cleanup(m.server.Close)
	return m
}

func (m *mockIDP) signJWT(t *testing.T, claims map[string]any) string {
	t.Helper()
	hdrJSON, err := json.Marshal(map[string]string{
		"alg": "RS256",
		"typ": "JWT",
		"kid": m.kid,
	})
	if err != nil {
		t.Fatal(err)
	}
	clmJSON, err := json.Marshal(claims)
	if err != nil {
		t.Fatal(err)
	}
	signingInput := base64.RawURLEncoding.EncodeToString(hdrJSON) + "." + base64.RawURLEncoding.EncodeToString(clmJSON)
	sum := sha256.Sum256([]byte(signingInput))
	sig, err := rsa.SignPKCS1v15(rand.Reader, m.key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signingInput + "." + base64.RawURLEncoding.EncodeToString(sig)
}

func TestConfigResolveTier(t *testing.T) {
	cfg := Config{}
	cases := []struct {
		name   string
		groups []string
		want   string
		ok     bool
	}{
		{name: "admin", groups: []string{"metis_admin"}, want: TierAdmin, ok: true},
		{name: "user", groups: []string{"metis_user"}, want: TierUser, ok: true},
		{name: "guest", groups: []string{"metis_guest"}, want: TierGuest, ok: true},
		{name: "highest wins", groups: []string{" metis_guest ", "metis_user", "metis_admin"}, want: TierAdmin, ok: true},
		{name: "user beats guest", groups: []string{"metis_guest", "metis_user"}, want: TierUser, ok: true},
		{name: "unrelated fails closed", groups: []string{"engineering"}, want: "", ok: false},
		{name: "empty fails closed", groups: nil, want: "", ok: false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, ok := cfg.ResolveTier(tc.groups)
			if got != tc.want || ok != tc.ok {
				t.Fatalf("ResolveTier(%v) = (%q, %v), want (%q, %v)", tc.groups, got, ok, tc.want, tc.ok)
			}
		})
	}
}

func TestConfigValidationAndHelpers(t *testing.T) {
	if err := (Config{}).Validate(); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig, got %v", err)
	}
	if _, err := NewProvider(context.Background(), Config{}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("expected ErrInvalidConfig from NewProvider, got %v", err)
	}

	v, c, err := GeneratePKCE()
	if err != nil || v == "" || c == "" || v == c {
		t.Fatalf("unexpected PKCE result: v=%q c=%q err=%v", v, c, err)
	}
	tok, err := RandomToken()
	if err != nil || len(tok) < 32 {
		t.Fatalf("unexpected RandomToken result: %q err=%v", tok, err)
	}
	if got := firstNonEmpty("", "  ", "fallback"); got != "fallback" {
		t.Fatalf("firstNonEmpty = %q", got)
	}
	if got := firstNonEmpty("", " "); got != "" {
		t.Fatalf("firstNonEmpty empty = %q", got)
	}
}

func TestProviderExchangeAndUserInfoFallback(t *testing.T) {
	idp := newMockIDP(t)
	cfg := Config{
		Issuer:       idp.server.URL,
		ClientID:     "metis-client",
		ClientSecret: "secret",
		RedirectURL:  "https://metis.example/auth/oidc/callback",
		HTTPClient:   idp.server.Client(),
	}
	prov, err := NewProvider(context.Background(), cfg)
	if err != nil {
		t.Fatalf("NewProvider: %v", err)
	}

	v, ch, err := GeneratePKCE()
	if err != nil {
		t.Fatal(err)
	}
	authURL := prov.AuthCodeURL("state-1", "nonce-123", ch)
	parsed, err := url.Parse(authURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	if q.Get("code_challenge") != ch || q.Get("code_challenge_method") != "S256" || q.Get("nonce") != "nonce-123" {
		t.Fatalf("unexpected AuthCodeURL query: %v", q)
	}

	// 1. Groups embedded directly in ID token.
	idp.idTokenGroups = []string{"metis_user"}
	ident, err := prov.ExchangeAndVerify(context.Background(), "code-1", v, "nonce-123")
	if err != nil {
		t.Fatalf("ExchangeAndVerify (id_token groups): %v", err)
	}
	if ident.Subject != "sub-passage-1" || ident.Tier != TierUser || ident.Email != "ada@example.org" || !ident.EmailVerified || ident.Name != "Ada Lovelace" {
		t.Fatalf("unexpected identity: %+v", ident)
	}

	// 2. Groups omitted from ID token -> fallback to /oauth/userinfo.
	idp.idTokenGroups = nil
	idp.userInfoGroup = []string{"metis_admin"}
	ident, err = prov.ExchangeAndVerify(context.Background(), "code-2", v, "nonce-123")
	if err != nil {
		t.Fatalf("ExchangeAndVerify (userinfo fallback): %v", err)
	}
	if ident.Tier != TierAdmin {
		t.Fatalf("expected TierAdmin from userinfo, got %q", ident.Tier)
	}

	// 3. No matching metis group -> fail closed.
	idp.userInfoGroup = []string{"other_group"}
	if _, err := prov.ExchangeAndVerify(context.Background(), "code-3", v, "nonce-123"); !errors.Is(err, ErrNoMetisGroup) {
		t.Fatalf("expected ErrNoMetisGroup, got %v", err)
	}

	// 4. Nonce mismatch -> reject.
	idp.idTokenGroups = []string{"metis_user"}
	idp.nonceOverride = "wrong-nonce"
	if _, err := prov.ExchangeAndVerify(context.Background(), "code-4", v, "nonce-123"); !errors.Is(err, ErrInvalidNonce) {
		t.Fatalf("expected ErrInvalidNonce, got %v", err)
	}

	// 5. Missing id_token -> reject.
	idp.nonceOverride = ""
	idp.omitIDToken = true
	if _, err := prov.ExchangeAndVerify(context.Background(), "code-5", v, "nonce-123"); err == nil || !strings.Contains(err.Error(), "missing id_token") {
		t.Fatalf("expected missing id_token error, got %v", err)
	}

	// 6. Token endpoint failure -> reject.
	idp.omitIDToken = false
	idp.tokenStatus = http.StatusBadRequest
	if _, err := prov.ExchangeAndVerify(context.Background(), "code-6", v, "nonce-123"); err == nil {
		t.Fatal("expected token exchange error")
	}

	// 7. Unverified email claim propagates EmailVerified=false; userinfo fallback populates email_verified when omitted from id_token.
	idp.tokenStatus = http.StatusOK
	idp.idTokenGroups = []string{"metis_user"}
	idp.emailVerifiedVal = false
	ident, err = prov.ExchangeAndVerify(context.Background(), "code-7", v, "nonce-123")
	if err != nil || ident.EmailVerified {
		t.Fatalf("expected EmailVerified=false, got ident=%+v err=%v", ident, err)
	}
	evTrue := true
	idp.omitEmailVerif = true
	idp.userInfoVerif = &evTrue
	ident, err = prov.ExchangeAndVerify(context.Background(), "code-8", v, "nonce-123")
	if err != nil || !ident.EmailVerified {
		t.Fatalf("expected EmailVerified=true from userinfo fallback, got ident=%+v err=%v", ident, err)
	}
}
