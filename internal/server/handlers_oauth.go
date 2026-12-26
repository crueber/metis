package server

import (
	"context"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/base64"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

const (
	oauthCodeTTL         = 5 * time.Minute
	oauthAccessTokenTTL  = time.Hour
	oauthRefreshTokenTTL = 30 * 24 * time.Hour
)

var oauthSupportedScopes = []string{"metis:read", "metis:write", "mcp"}

type bearerTokenMeta struct {
	rawScope string
	scopes   []string
	scopeSet map[string]bool
	valid    bool
	resource string
}

type bearerTokenMetaCtxKey struct{}

func withBearerTokenMeta(ctx context.Context, rawScope, resource string) context.Context {
	scopes, ok := parseOAuthScopes(rawScope)
	scopeSet := make(map[string]bool, len(scopes))
	for _, sc := range scopes {
		scopeSet[sc] = true
	}
	return context.WithValue(ctx, bearerTokenMetaCtxKey{}, bearerTokenMeta{
		rawScope: rawScope,
		scopes:   scopes,
		scopeSet: scopeSet,
		valid:    ok && len(scopes) > 0,
		resource: strings.TrimSpace(resource),
	})
}

func bearerTokenMetaFromContext(ctx context.Context) (bearerTokenMeta, bool) {
	if ctx == nil {
		return bearerTokenMeta{}, false
	}
	m, ok := ctx.Value(bearerTokenMetaCtxKey{}).(bearerTokenMeta)
	return m, ok
}

func parseOAuthScopes(raw string) ([]string, bool) {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return nil, false
	}
	seen := make(map[string]bool, len(fields))
	out := make([]string, 0, len(fields))
	for _, f := range fields {
		if !slices.Contains(oauthSupportedScopes, f) {
			return nil, false
		}
		if !seen[f] {
			seen[f] = true
			out = append(out, f)
		}
	}
	return out, true
}

func isAllowedOAuthResource(rawResource, baseURL string) bool {
	res := strings.TrimRight(strings.TrimSpace(rawResource), "/")
	if res == "" {
		return true
	}
	base := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	if res == "/mcp" {
		return true
	}
	if base == "" {
		return false
	}
	return strings.EqualFold(res, base) || strings.EqualFold(res, base+"/mcp")
}

func sameOAuthResource(a, b, baseURL string) bool {
	na := normalizeOAuthResource(a, baseURL)
	nb := normalizeOAuthResource(b, baseURL)
	return na != "" && strings.EqualFold(na, nb)
}

func normalizeOAuthResource(raw, baseURL string) string {
	res := strings.TrimRight(strings.TrimSpace(raw), "/")
	if res == "" {
		return ""
	}
	if res == "/mcp" && strings.TrimRight(baseURL, "/") != "" {
		return strings.TrimRight(baseURL, "/") + "/mcp"
	}
	return res
}

func isBearerScopeExemptPath(path string) bool {
	if path == "/healthz" || path == "/readyz" || path == "/favicon.ico" || path == "/login" ||
		path == "/oauth/token" || path == "/oauth/authorize" {
		return true
	}
	return strings.HasPrefix(path, "/.well-known/") ||
		strings.HasPrefix(path, "/static/") ||
		strings.HasPrefix(path, "/auth/oidc/")
}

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
		ctx := auth.WithPrincipal(r.Context(), p)
		ctx = withBearerTokenMeta(ctx, tok.Scope, tok.Resource)
		next.ServeHTTP(w, r.WithContext(ctx))
	})
}

func (s *Server) bearerScopeMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p, ok := auth.PrincipalFromContext(r.Context())
		if !ok || !p.IsBearer {
			next.ServeHTTP(w, r)
			return
		}
		if isBearerScopeExemptPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		meta, hasMeta := bearerTokenMetaFromContext(r.Context())
		if !hasMeta || !meta.valid {
			writeBearerForbidden(w, r, "insufficient_scope", "Bearer token has invalid or empty scope.")
			return
		}

		isMCP := r.URL.Path == "/mcp" || strings.HasPrefix(r.URL.Path, "/mcp/")
		if meta.resource != "" {
			res := strings.TrimRight(meta.resource, "/")
			base := strings.TrimRight(s.effectiveBaseURL(r), "/")
			var resPath string
			if strings.Contains(res, "://") {
				ru, err := url.Parse(res)
				if err != nil || ru.Host == "" {
					writeBearerForbidden(w, r, "invalid_token", "Bearer token resource is malformed.")
					return
				}
				if base != "" {
					if bu, berr := url.Parse(base); berr == nil && bu.Host != "" {
						if !strings.EqualFold(ru.Scheme, bu.Scheme) || !strings.EqualFold(ru.Host, bu.Host) {
							writeBearerForbidden(w, r, "invalid_token", "Bearer token audience does not match this server.")
							return
						}
					}
				}
				resPath = strings.TrimRight(ru.Path, "/")
			} else {
				resPath = res
			}

			isMCPResource := resPath == "/mcp" || strings.HasSuffix(resPath, "/mcp")
			if isMCPResource {
				if !isMCP {
					writeBearerForbidden(w, r, "insufficient_scope", "Bearer token is restricted to the /mcp resource.")
					return
				}
			} else {
				if isMCP {
					writeBearerForbidden(w, r, "insufficient_scope", "Bearer token resource does not permit /mcp access.")
					return
				}
				if resPath != "" && resPath != "/" && !strings.HasPrefix(r.URL.Path, resPath) {
					writeBearerForbidden(w, r, "insufficient_scope", "Bearer token resource does not cover this endpoint.")
					return
				}
			}
		}

		if isMCP {
			if !meta.scopeSet["mcp"] {
				writeBearerForbidden(w, r, "insufficient_scope", "Bearer token lacks required mcp scope.")
				return
			}
		} else {
			if !meta.scopeSet["metis:read"] && !meta.scopeSet["metis:write"] {
				writeBearerForbidden(w, r, "insufficient_scope", "Bearer token lacks required metis:read or metis:write scope.")
				return
			}
			isSafeMethod := r.Method == http.MethodGet || r.Method == http.MethodHead || r.Method == http.MethodOptions
			if !isSafeMethod && !meta.scopeSet["metis:write"] {
				writeBearerForbidden(w, r, "insufficient_scope", "Read-only bearer token cannot perform mutating requests.")
				return
			}
		}

		next.ServeHTTP(w, r)
	})
}

func writeBearerForbidden(w http.ResponseWriter, r *http.Request, oauthErr, detail string) {
	w.Header().Set("WWW-Authenticate", `Bearer error="`+oauthErr+`", error_description="`+detail+`"`)
	writeProblem(w, r, http.StatusForbidden, oauthErr, "Forbidden", detail, false, nil)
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

func writeOAuthRateLimited(w http.ResponseWriter, retryAfter time.Duration) {
	secs := int(math.Ceil(retryAfter.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	writeOAuthError(w, http.StatusTooManyRequests, "rate_limited", "Rate limit exceeded.")
}

func (s *Server) handleOAuthRegister(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyOAuthClient, "dcr:"+s.clientIP(r)); !allowed {
		writeOAuthRateLimited(w, retryAfter)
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

	p, hasPrincipal := auth.PrincipalFromContext(r.Context())
	isAuthenticated := hasPrincipal && p.Kind == auth.PrincipalUser && p.UserID != ""

	cleanRedirects := make([]string, 0, len(req.RedirectURIs))
	requiresAuth := false
	for _, ru := range req.RedirectURIs {
		trimmed := strings.TrimSpace(ru)
		uriOK, needsAuth := classifyOAuthRedirectURI(trimmed, s.deps.Config.Dev && isAuthenticated)
		if !uriOK {
			writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Unsupported or insecure redirect_uri.")
			return
		}
		if needsAuth {
			requiresAuth = true
		}
		cleanRedirects = append(cleanRedirects, trimmed)
	}
	if requiresAuth {
		if !isAuthenticated {
			w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.effectiveBaseURL(r)+`/.well-known/oauth-protected-resource"`)
			writeOAuthError(w, http.StatusUnauthorized, "unauthorized", "Authentication is required to register non-loopback redirect URIs.")
			return
		}
		if !p.IsBearer && !p.IsStandalone {
			if !s.requireCSRF(w, r) {
				return
			}
		}
		if p.OIDCTier == oidc.TierGuest && p.Role != "admin" {
			writeOAuthError(w, http.StatusForbidden, "forbidden", "Guest accounts cannot register non-loopback OAuth clients.")
			return
		}
	}

	grants := req.GrantTypes
	if len(grants) == 0 {
		grants = []string{"authorization_code", "refresh_token"}
	}
	for _, g := range grants {
		if g != "authorization_code" && g != "refresh_token" {
			writeOAuthError(w, http.StatusBadRequest, "invalid_client_metadata", "Unsupported grant_type.")
			return
		}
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

type oauthAuthorizeParams struct {
	Client        store.OAuthClient
	RedirectURI   string
	RedirectHost  string
	Scope         string
	Scopes        []string
	Resource      string
	State         string
	CodeChallenge string
}

func (s *Server) parseOAuthAuthorizeParams(r *http.Request, fromForm bool) (oauthAuthorizeParams, string, string) {
	getParam := func(k string) string {
		if fromForm {
			return r.FormValue(k)
		}
		return r.URL.Query().Get(k)
	}

	respType := strings.TrimSpace(getParam("response_type"))
	clientID := strings.TrimSpace(getParam("client_id"))
	redirectURI := strings.TrimSpace(getParam("redirect_uri"))
	rawScope := strings.TrimSpace(getParam("scope"))
	resource := strings.TrimSpace(getParam("resource"))
	state := getParam("state")
	codeChallenge := strings.TrimSpace(getParam("code_challenge"))
	challengeMethod := strings.TrimSpace(getParam("code_challenge_method"))

	if clientID == "" || redirectURI == "" {
		return oauthAuthorizeParams{}, "invalid_request", "client_id and redirect_uri are required."
	}
	cl, err := s.deps.Store.GetOAuthClient(r.Context(), clientID)
	if err != nil {
		return oauthAuthorizeParams{}, "invalid_client", "Unknown OAuth client_id."
	}
	var allowedURIs []string
	_ = json.Unmarshal([]byte(cl.RedirectURIs), &allowedURIs)
	if !slices.Contains(allowedURIs, redirectURI) {
		return oauthAuthorizeParams{}, "invalid_redirect_uri", "redirect_uri is not registered for client."
	}
	dest, err := url.Parse(redirectURI)
	if err != nil {
		return oauthAuthorizeParams{}, "invalid_redirect_uri", "Malformed redirect_uri."
	}
	if respType != "code" || codeChallenge == "" || challengeMethod != "S256" {
		return oauthAuthorizeParams{}, "invalid_request", "response_type=code and PKCE S256 code_challenge are required."
	}

	if rawScope == "" {
		rawScope = "mcp metis:read metis:write"
	}
	scopes, ok := parseOAuthScopes(rawScope)
	if !ok {
		return oauthAuthorizeParams{}, "invalid_scope", "Requested scope is unsupported."
	}
	if !isAllowedOAuthResource(resource, s.effectiveBaseURL(r)) {
		return oauthAuthorizeParams{}, "invalid_target", "Requested resource is invalid for this server."
	}

	redirectHost := dest.Host
	if strings.EqualFold(dest.Scheme, "metis") {
		if redirectHost != "" {
			redirectHost = "metis://" + redirectHost
		} else {
			redirectHost = redirectURI
		}
	}

	return oauthAuthorizeParams{
		Client:        cl,
		RedirectURI:   redirectURI,
		RedirectHost:  redirectHost,
		Scope:         strings.Join(scopes, " "),
		Scopes:        scopes,
		Resource:      resource,
		State:         state,
		CodeChallenge: codeChallenge,
	}, "", ""
}

func oauthConsentFormActionSource(rawRedirectURI string) string {
	u, err := url.Parse(strings.TrimSpace(rawRedirectURI))
	if err != nil {
		return ""
	}
	switch scheme := strings.ToLower(u.Scheme); scheme {
	case "http", "https":
		if u.Host == "" || strings.ContainsAny(u.Host, " \t\r\n;,") {
			return ""
		}
		return scheme + "://" + u.Host
	case "metis":
		return "metis:"
	default:
		return ""
	}
}

func (s *Server) handleOAuthAuthorize(w http.ResponseWriter, r *http.Request) {
	params, errCode, errDesc := s.parseOAuthAuthorizeParams(r, false)
	if errCode != "" {
		writeOAuthError(w, http.StatusBadRequest, errCode, errDesc)
		return
	}

	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" || p.IsBearer {
		http.Redirect(w, r, oidcRedirectWithNext(r.URL.RequestURI()), http.StatusFound) // #nosec G710 -- oidcRedirectWithNext always returns a local /auth/oidc/login relative URL
		return
	}

	if src := oauthConsentFormActionSource(params.RedirectURI); src != "" {
		w.Header().Set("Content-Security-Policy",
			"default-src 'none'; base-uri 'self'; form-action 'self' "+src+"; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'")
	}

	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "oauth_consent", view.OAuthConsentData{
		CSRFToken:           csrfTok,
		ClientID:            params.Client.ClientID,
		ClientName:          params.Client.ClientName,
		RedirectURI:         params.RedirectURI,
		RedirectHost:        params.RedirectHost,
		Scope:               params.Scope,
		Scopes:              params.Scopes,
		Resource:            params.Resource,
		State:               params.State,
		CodeChallenge:       params.CodeChallenge,
		CodeChallengeMethod: "S256",
		ResponseType:        "code",
		UserEmail:           p.Email,
		UserName:            p.DisplayName,
	})
}

func (s *Server) handleOAuthAuthorizePost(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" || p.IsBearer {
		s.writeErrorResponse(w, r, http.StatusUnauthorized, "unauthorized", "Unauthorized", "Interactive session authentication required.", false)
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if sfs := strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")); sfs != "" && !strings.EqualFold(sfs, "same-origin") {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cross-site consent submission rejected.", false)
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	params, errCode, errDesc := s.parseOAuthAuthorizeParams(r, true)
	if errCode != "" {
		writeOAuthError(w, http.StatusBadRequest, errCode, errDesc)
		return
	}

	dest, err := url.Parse(params.RedirectURI)
	if err != nil {
		writeOAuthError(w, http.StatusBadRequest, "invalid_redirect_uri", "Malformed redirect_uri.")
		return
	}

	decision := strings.TrimSpace(r.FormValue("decision"))
	if strings.EqualFold(decision, "deny") {
		s.recordAudit(r.Context(), r, p.UserID, "user", "oauth_code_denied", "oauth_client", params.Client.ClientID, "deny", p.WorkspaceID, nil)
		rq := dest.Query()
		rq.Set("error", "access_denied")
		if params.State != "" {
			rq.Set("state", params.State)
		}
		dest.RawQuery = rq.Encode()
		w.Header().Set("Cache-Control", "no-store")
		http.Redirect(w, r, dest.String(), http.StatusFound) // #nosec G710 -- redirectURI strictly matched against registered OAuth client redirect_uris allowlist
		return
	}
	if decision != "" && !strings.EqualFold(decision, "approve") {
		writeOAuthError(w, http.StatusBadRequest, "invalid_request", "Invalid consent decision.")
		return
	}

	rawCode, codeHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to issue authorization code.")
		return
	}
	now := s.nowFn().UTC()
	if err := s.deps.Store.CreateOAuthAuthCode(r.Context(), store.OAuthAuthCode{
		CodeHash:            codeHash,
		ClientID:            params.Client.ClientID,
		UserID:              p.UserID,
		RedirectURI:         params.RedirectURI,
		Scope:               params.Scope,
		Resource:            params.Resource,
		CodeChallenge:       params.CodeChallenge,
		CodeChallengeMethod: "S256",
		ExpiresAt:           now.Add(oauthCodeTTL),
		CreatedAt:           now,
	}); err != nil {
		writeOAuthError(w, http.StatusInternalServerError, "server_error", "Unable to persist authorization code.")
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "oauth_code_issued", "oauth_client", params.Client.ClientID, "allow", p.WorkspaceID, nil)

	rq := dest.Query()
	rq.Set("code", rawCode)
	if params.State != "" {
		rq.Set("state", params.State)
	}
	dest.RawQuery = rq.Encode()
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, dest.String(), http.StatusFound) // #nosec G710 -- redirectURI strictly matched against registered OAuth client redirect_uris allowlist
}

func (s *Server) handleOAuthToken(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyOAuthClient, "oauth_tok:"+s.clientIP(r)); !allowed {
		writeOAuthRateLimited(w, retryAfter)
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
		grantedScopes, ok := parseOAuthScopes(rec.Scope)
		if !ok {
			writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Authorization code contains invalid scope.")
			return
		}
		outScope := strings.Join(grantedScopes, " ")
		if reqScope := strings.TrimSpace(r.FormValue("scope")); reqScope != "" {
			reqParsed, reqOK := parseOAuthScopes(reqScope)
			if !reqOK || !isScopeSubset(reqParsed, grantedScopes) {
				writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Requested scope exceeds granted authorization.")
				return
			}
			outScope = strings.Join(reqParsed, " ")
		}
		outResource := rec.Resource
		if reqResource := strings.TrimSpace(r.FormValue("resource")); reqResource != "" {
			if !isAllowedOAuthResource(reqResource, s.effectiveBaseURL(r)) ||
				(rec.Resource != "" && !sameOAuthResource(reqResource, rec.Resource, s.effectiveBaseURL(r))) {
				writeOAuthError(w, http.StatusBadRequest, "invalid_target", "Requested resource does not match authorization.")
				return
			}
			outResource = reqResource
		}
		user, err := s.deps.Store.GetUserByID(r.Context(), rec.UserID)
		if err != nil || user.DeactivatedAt != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "User account is inactive.")
			return
		}
		s.issueOAuthTokenResponse(w, r, rec.ClientID, rec.UserID, outScope, outResource, "", now)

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
		grantedScopes, ok := parseOAuthScopes(existing.Scope)
		if !ok {
			writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Refresh token contains invalid scope.")
			return
		}
		outScope := strings.Join(grantedScopes, " ")
		if reqScope := strings.TrimSpace(r.FormValue("scope")); reqScope != "" {
			reqParsed, reqOK := parseOAuthScopes(reqScope)
			if !reqOK || !isScopeSubset(reqParsed, grantedScopes) {
				writeOAuthError(w, http.StatusBadRequest, "invalid_scope", "Requested scope exceeds original authorization.")
				return
			}
			outScope = strings.Join(reqParsed, " ")
		}
		user, err := s.deps.Store.GetUserByID(r.Context(), existing.UserID)
		if err != nil || user.DeactivatedAt != nil {
			writeOAuthError(w, http.StatusBadRequest, "invalid_grant", "User account is inactive.")
			return
		}
		s.issueOAuthTokenResponse(w, r, existing.ClientID, existing.UserID, outScope, existing.Resource, existing.ID, now)

	default:
		writeOAuthError(w, http.StatusBadRequest, "unsupported_grant_type", "Supported grant types: authorization_code, refresh_token.")
	}
}

func isScopeSubset(sub, super []string) bool {
	for _, s := range sub {
		if !slices.Contains(super, s) {
			return false
		}
	}
	return true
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

func classifyOAuthRedirectURI(raw string, allowDevHTTP bool) (ok bool, requiresAuth bool) {
	if raw == "" || strings.ContainsAny(raw, "\r\n\x00 ") {
		return false, false
	}
	u, err := url.Parse(raw)
	if err != nil || u.Fragment != "" {
		return false, false
	}
	switch strings.ToLower(u.Scheme) {
	case "https":
		if u.Host == "" {
			return false, false
		}
		if auth.IsLoopbackHost(u.Host) {
			return true, false
		}
		return true, true
	case "http":
		if u.Host == "" {
			return false, false
		}
		if auth.IsLoopbackHost(u.Host) {
			return true, false
		}
		if allowDevHTTP {
			return true, true
		}
		return false, false
	case "metis":
		return u.Host != "" || u.Path != "", false
	default:
		return false, false
	}
}

func writeOAuthError(w http.ResponseWriter, status int, code, desc string) {
	w.Header().Set("Cache-Control", "no-store")
	writeJSON(w, status, map[string]any{
		"error":             code,
		"error_description": desc,
	})
}
