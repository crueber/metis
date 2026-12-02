package server

import (
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	oauthCodeTTL         = 5 * time.Minute
	oauthAccessTokenTTL  = time.Hour
	oauthRefreshTokenTTL = 30 * 24 * time.Hour
)

var oauthSupportedScopes = []string{"metis:read", "metis:write", "mcp"}

func (s *Server) bearerAuthMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(rawAuth) < 7 || !strings.EqualFold(rawAuth[:7], "Bearer ") {
			next.ServeHTTP(w, r)
			return
		}
		token := strings.TrimSpace(rawAuth[7:])
		if token == "" {
			ctx := auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.PrincipalAnonymous})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		now := s.nowFn().UTC()
		tok, err := s.deps.Store.GetOAuthTokenByAccessHash(r.Context(), auth.HashToken(token), now)
		if err != nil {
			ctx := auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.PrincipalAnonymous})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		user, err := s.deps.Store.GetUserByID(r.Context(), tok.UserID)
		if err != nil || user.DeactivatedAt != nil {
			ctx := auth.WithPrincipal(r.Context(), auth.Principal{Kind: auth.PrincipalAnonymous})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}
		role := "user"
		if user.IsInstanceAdmin {
			role = "admin"
		}
		wsID := ""
		if wss, werr := s.deps.Store.ListUserWorkspaces(r.Context(), user.ID); werr == nil && len(wss) > 0 {
			wsID = wss[0].ID
		}
		p := auth.Principal{
			Kind:           auth.PrincipalUser,
			UserID:         user.ID,
			Email:          user.Email,
			DisplayName:    user.DisplayName,
			Role:           role,
			OIDCTier:       user.OIDCTier,
			SessionVersion: user.SessionVersion,
			WorkspaceID:    wsID,
			IsBearer:       true,
		}
		next.ServeHTTP(w, r.WithContext(auth.WithPrincipal(r.Context(), p)))
	})
}

func (s *Server) handleOAuthProtectedResource(w http.ResponseWriter, r *http.Request) {
	base := s.effectiveBaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"resource":                 base + "/mcp",
		"authorization_servers":    []string{base},
		"bearer_methods_supported": []string{"header"},
		"scopes_supported":         oauthSupportedScopes,
	})
}

func (s *Server) handleOAuthServerMetadata(w http.ResponseWriter, r *http.Request) {
	base := s.effectiveBaseURL(r)
	writeJSON(w, http.StatusOK, map[string]any{
		"issuer":                                base,
		"authorization_endpoint":                base + "/oauth/authorize",
		"token_endpoint":                        base + "/oauth/token",
		"registration_endpoint":                 base + "/oauth/register",
		"response_types_supported":              []string{"code"},
		"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
		"code_challenge_methods_supported":      []string{"S256"},
		"token_endpoint_auth_methods_supported": []string{"none"},
		"scopes_supported":                      oauthSupportedScopes,
	})
}

func (s *Server) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyLogin, "dcr:"+s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var req struct {
		ClientName              string   `json:"client_name"`
		RedirectURIs            []string `json:"redirect_uris"`
		GrantTypes              []string `json:"grant_types"`
		TokenEndpointAuthMethod string   `json:"token_endpoint_auth_method"`
	}
	if err := json.Unmarshal(raw, &req); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Invalid JSON payload.")
		return
	}
	if len(req.RedirectURIs) == 0 {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "At least one redirect_uri is required.")
		return
	}
	cleanRedirects := make([]string, 0, len(req.RedirectURIs))
	for _, ru := range req.RedirectURIs {
		trimmed := strings.TrimSpace(ru)
		if !isAllowedOAuthRedirectURI(trimmed, s.deps.Config.Dev) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Unsupported or insecure redirect_uri.")
			return
		}
		cleanRedirects = append(cleanRedirects, trimmed)
	}
	grants := req.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	authMethod := strings.TrimSpace(req.TokenEndpointAuthMethod)
	if authMethod == "" {
		authMethod = "none"
	}
	if authMethod != "none" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Only public PKCE clients (token_endpoint_auth_method=none) are supported.")
		return
	}

	redirectsJSON, _ := json.Marshal(cleanRedirects)
	grantsJSON, _ := json.Marshal(grants)
	clientName := strings.TrimSpace(req.ClientName)
	if clientName == "" {
		clientName = "MCP Client"
	}

	cl, err := s.deps.Store.CreateOAuthClient(r.Context(), store.OAuthClient{
		ClientName:              clientName,
		RedirectURIs:            string(redirectsJSON),
		GrantTypes:              string(grantsJSON),
		TokenEndpointAuthMethod: authMethod,
	})
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to register client.")
		return
	}

	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, http.StatusCreated, map[string]any{
		"client_id":                  cl.ClientID,
		"client_name":                cl.ClientName,
		"redirect_uris":              cleanRedirects,
		"grant_types":                grants,
		"token_endpoint_auth_method": cl.TokenEndpointAuthMethod,
	})
}

func (s *Server) handleOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	respType := strings.TrimSpace(q.Get("response_type"))
	clientID := strings.TrimSpace(q.Get("client_id"))
	redirectURI := strings.TrimSpace(q.Get("redirect_uri"))
	scope := strings.TrimSpace(q.Get("scope"))
	resource := strings.TrimSpace(q.Get("resource"))
	state := q.Get("state")
	codeChallenge := strings.TrimSpace(q.Get("code_challenge"))
	challengeMethod := strings.TrimSpace(q.Get("code_challenge_method"))

	if clientID == "" || redirectURI == "" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "client_id and redirect_uri are required.")
		return
	}
	cl, err := s.deps.Store.GetOAuthClient(r.Context(), clientID)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_client", "Unknown OAuth client_id.")
		return
	}
	var allowedURIs []string
	_ = json.Unmarshal([]byte(cl.RedirectURIs), &allowedURIs)
	if !slices.Contains(allowedURIs, redirectURI) {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "redirect_uri is not registered for client.")
		return
	}
	if respType != "code" || codeChallenge == "" || challengeMethod != "S256" {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "response_type=code and PKCE S256 code_challenge are required.")
		return
	}

	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		http.Redirect(w, r, oidcRedirectWithNext(r.URL.RequestURI()), http.StatusFound) // #nosec G710 -- oidcRedirectWithNext always returns a local /auth/oidc/login relative URL
		return
	}

	rawCode, codeHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to issue authorization code.")
		return
	}
	if scope == "" {
		scope = "mcp metis:read metis:write"
	}
	now := s.nowFn().UTC()
	if err := s.deps.Store.CreateOAuthAuthCode(r.Context(), store.OAuthAuthCode{
		CodeHash:            codeHash,
		ClientID:            cl.ClientID,
		UserID:              p.UserID,
		RedirectURI:         redirectURI,
		Scope:               scope,
		Resource:            resource,
		CodeChallenge:       codeChallenge,
		CodeChallengeMethod: "S256",
		ExpiresAt:           now.Add(oauthCodeTTL),
		CreatedAt:           now,
	}); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to persist authorization code.")
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "oauth_code_issued", "oauth_client", cl.ClientID, "allow", p.WorkspaceID, nil)

	dest, err := url.Parse(redirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Malformed redirect_uri.")
		return
	}
	rq := dest.Query()
	rq.Set("code", rawCode)
	if state != "" {
		rq.Set("state", state)
	}
	dest.RawQuery = rq.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest.String(), http.StatusFound) // #nosec G710 -- redirectURI strictly matched against registered OAuth client redirect_uris allowlist
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyLogin, "oauth_tok:"+s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	if err := r.ParseForm(); err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid form payload.")
		return
	}
	grantType := strings.TrimSpace(r.FormValue("grant_type"))
	clientID := strings.TrimSpace(r.FormValue("client_id"))
	now := s.nowFn().UTC()

	switch grantType {
	case "authorization_code":
		code := strings.TrimSpace(r.FormValue("code"))
		redirectURI := strings.TrimSpace(r.FormValue("redirect_uri"))
		codeVerifier := strings.TrimSpace(r.FormValue("code_verifier"))
		if code == "" || clientID == "" || redirectURI == "" || codeVerifier == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Missing required parameters.")
			return
		}
		rec, err := s.deps.Store.ConsumeOAuthAuthCode(r.Context(), auth.HashToken(code), now)
		if err != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Authorization code is invalid, expired, or already used.")
			return
		}
		if rec.ClientID != clientID || rec.RedirectURI != redirectURI || !verifyPKCES256(codeVerifier, rec.CodeChallenge) {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Client, redirect_uri, or PKCE verification failed.")
			return
		}
		user, err := s.deps.Store.GetUserByID(r.Context(), rec.UserID)
		if err != nil || user.DeactivatedAt != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "User account is inactive.")
			return
		}
		s.issueOAuthTokenResponse(w, r, rec.ClientID, rec.UserID, rec.Scope, rec.Resource, "", now)

	case "refresh_token":
		rawRefresh := strings.TrimSpace(r.FormValue("refresh_token"))
		if rawRefresh == "" || clientID == "" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_request", "refresh_token and client_id are required.")
			return
		}
		trimmed := strings.TrimPrefix(rawRefresh, "mts_rt_")
		existing, err := s.deps.Store.GetOAuthTokenByRefreshHash(r.Context(), auth.HashToken(rawRefresh), now)
		if errors.Is(err, store.ErrNotFound) && trimmed != rawRefresh {
			existing, err = s.deps.Store.GetOAuthTokenByRefreshHash(r.Context(), auth.HashToken(trimmed), now)
		}
		if err != nil || existing.ClientID != clientID {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "Refresh token is invalid or expired.")
			return
		}
		user, err := s.deps.Store.GetUserByID(r.Context(), existing.UserID)
		if err != nil || user.DeactivatedAt != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "User account is inactive.")
			return
		}
		s.issueOAuthTokenResponse(w, r, existing.ClientID, existing.UserID, existing.Scope, existing.Resource, existing.ID, now)

	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Supported grant types: authorization_code, refresh_token.")
	}
}

func (s *Server) issueOAuthTokenResponse(w http.ResponseWriter, r *http.Request, clientID, userID, scope, resource, rotateFromID string, now time.Time) {
	rawAccessSeed, _, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to generate access token.")
		return
	}
	rawRefreshSeed, _, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to generate refresh token.")
		return
	}
	accessToken := "mts_at_" + rawAccessSeed
	refreshToken := "mts_rt_" + rawRefreshSeed
	refreshHash := auth.HashToken(refreshToken)
	refreshExp := now.Add(oauthRefreshTokenTTL)

	tok := store.OAuthToken{
		ClientID:         clientID,
		UserID:           userID,
		AccessTokenHash:  auth.HashToken(accessToken),
		RefreshTokenHash: &refreshHash,
		Scope:            scope,
		Resource:         resource,
		AccessExpiresAt:  now.Add(oauthAccessTokenTTL),
		RefreshExpiresAt: &refreshExp,
		CreatedAt:        now,
	}
	if rotateFromID != "" {
		err = s.deps.Store.RotateOAuthToken(r.Context(), rotateFromID, tok, now)
	} else {
		err = s.deps.Store.CreateOAuthToken(r.Context(), tok)
	}
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to persist token.")
		return
	}

	s.recordAudit(r.Context(), r, userID, "user", "oauth_token_issued", "oauth_client", clientID, "allow", "", nil)

	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Pragma", "no-cache")
	writeJSON(w, http.StatusOK, map[string]any{
		"access_token":  accessToken,
		"token_type":    "Bearer",
		"expires_in":    int(oauthAccessTokenTTL.Seconds()),
		"refresh_token": refreshToken,
		"scope":         scope,
	})
}

func verifyPKCES256(verifier, expectedChallenge string) bool {
	if len(verifier) < 43 || len(verifier) > 128 || expectedChallenge == "" {
		return false
	}
	sum := sha256.Sum256([]byte(verifier))
	computed := base64.RawURLEncoding.EncodeToString(sum[:])
	return subtle.ConstantTimeCompare([]byte(computed), []byte(expectedChallenge)) == 1
}

func isAllowedOAuthRedirectURI(raw string, dev bool) bool {
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00 ") {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" {
		return false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		return u.Host != ""
	case "http":
		if u.Host == "" {
			return false
		}
		return dev || auth.IsLoopbackHost(u.Host)
	case "metis":
		return u.Host != "" || u.Path != ""
	default:
		return false
	}
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{
		"error":             code,
		"error_description": desc,
	})
}
