package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	remoteOAuthCookieName    = "__Host-metis_remote_oauth"
	remoteOAuthDevCookieName = "metis_remote_oauth"
	remoteOAuthStateTTL      = 10 * time.Minute
)

type remoteOAuthState struct {
	State     string `json:"s"`
	Verifier  string `json:"v"`
	ServerURL string `json:"u"`
	Name      string `json:"n"`
	ClientID  string `json:"c"`
	ExpUnix   int64  `json:"exp"`
}

func (s *Server) handleAPIRemotesList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	conns, err := s.deps.Store.ListRemoteConnections(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list remote servers.", true, nil)
		return
	}
	probe := r.URL.Query().Get("probe") == "1"

	type remoteWS struct {
		ID   string `json:"id"`
		Slug string `json:"slug"`
		Name string `json:"name"`
		Kind string `json:"kind"`
	}
	type remoteItem struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		ServerURL  string     `json:"server_url"`
		ExpiresAt  *time.Time `json:"expires_at,omitempty"`
		Workspaces []remoteWS `json:"workspaces,omitempty"`
		Error      string     `json:"error,omitempty"`
	}

	out := make([]remoteItem, 0, len(conns))
	for _, rc := range conns {
		item := remoteItem{
			ID:        rc.ID,
			Name:      rc.Name,
			ServerURL: rc.ServerURL,
			ExpiresAt: rc.ExpiresAt,
		}
		if probe {
			wss, probeErr := s.fetchRemoteWorkspaces(r.Context(), rc)
			if probeErr != nil {
				item.Error = probeErr.Error()
			} else {
				for _, ws := range wss {
					item.Workspaces = append(item.Workspaces, remoteWS{
						ID:   ws.ID,
						Slug: ws.Slug,
						Name: ws.Name,
						Kind: ws.Kind,
					})
				}
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"remotes": out})
}

func (s *Server) fetchRemoteWorkspaces(ctx context.Context, rc store.RemoteConnection) ([]struct {
	ID   string `json:"id"`
	Slug string `json:"slug"`
	Name string `json:"name"`
	Kind string `json:"kind"`
}, error) {
	if _, err := validateRemoteServerURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork); err != nil {
		return nil, err
	}
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		return nil, errors.New("missing remote access token")
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimRight(rc.ServerURL, "/")+"/api/v1/workspaces", nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	resp, err := federationHTTPClient().Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		return nil, errors.New("remote authentication failed")
	}
	var payload struct {
		Workspaces []struct {
			ID   string `json:"id"`
			Slug string `json:"slug"`
			Name string `json:"name"`
			Kind string `json:"kind"`
		} `json:"workspaces"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, err
	}
	return payload.Workspaces, nil
}

func (s *Server) handleAPIRemoteCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name         string `json:"name"`
		ServerURL    string `json:"server_url"`
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ClientID     string `json:"client_id"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	normURL, err := validateRemoteServerURL(body.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "server_url", Code: "invalid"}})
		return
	}
	accessTok := strings.TrimSpace(body.AccessToken)
	if accessTok == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "access_token is required.", false, []FieldError{{Field: "access_token", Code: "required"}})
		return
	}
	accEnc, err := sealRemoteToken(s.secretKey, accessTok)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encrypt token.", true, nil)
		return
	}
	refEnc, err := sealRemoteToken(s.secretKey, strings.TrimSpace(body.RefreshToken))
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encrypt refresh token.", true, nil)
		return
	}
	var expPtr *time.Time
	if body.ExpiresIn > 0 {
		exp := s.nowFn().UTC().Add(time.Duration(body.ExpiresIn) * time.Second)
		expPtr = &exp
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		if u, perr := url.Parse(normURL); perr == nil {
			name = u.Host
		}
	}

	rc, err := s.deps.Store.CreateRemoteConnection(r.Context(), store.RemoteConnection{
		UserID:          p.UserID,
		Name:            name,
		ServerURL:       normURL,
		ClientID:        strings.TrimSpace(body.ClientID),
		AccessTokenEnc:  accEnc,
		RefreshTokenEnc: refEnc,
		ExpiresAt:       expPtr,
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to save remote connection.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "remote_connect", "remote_connection", rc.ID, "allow", p.WorkspaceID, map[string]any{"server_url": rc.ServerURL})
	writeJSON(w, http.StatusCreated, map[string]any{
		"remote": map[string]any{
			"id":         rc.ID,
			"name":       rc.Name,
			"server_url": rc.ServerURL,
		},
	})
}

func (s *Server) handleAPIRemoteOAuthStart(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name      string `json:"name"`
		ServerURL string `json:"server_url"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	normURL, err := validateRemoteServerURL(body.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "server_url", Code: "invalid"}})
		return
	}

	// Discover remote OAuth 2.1 metadata.
	discReq, err := http.NewRequestWithContext(r.Context(), http.MethodGet, normURL+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to query remote OAuth metadata.", true, nil)
		return
	}
	client := federationHTTPClient()
	discResp, err := client.Do(discReq)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote OAuth discovery unreachable.", true, nil)
		return
	}
	defer discResp.Body.Close()
	if discResp.StatusCode != http.StatusOK {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote server did not expose OAuth discovery.", true, nil)
		return
	}
	var meta struct {
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		RegistrationEndpoint  string `json:"registration_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(discResp.Body, 1<<20)).Decode(&meta); err != nil || meta.AuthorizationEndpoint == "" {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Invalid remote OAuth metadata.", true, nil)
		return
	}

	callbackURL := s.effectiveBaseURL(r) + "/api/v1/remotes/oauth/callback"
	regEndpoint := meta.RegistrationEndpoint
	if regEndpoint == "" {
		regEndpoint = normURL + "/oauth/register"
	}
	regBody, _ := json.Marshal(map[string]any{
		"client_name":                "Metis Client (" + s.effectiveBaseURL(r) + ")",
		"redirect_uris":              []string{callbackURL},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_method": "none",
	})
	regReq, err := http.NewRequestWithContext(r.Context(), http.MethodPost, regEndpoint, bytes.NewReader(regBody))
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to register OAuth client.", true, nil)
		return
	}
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := client.Do(regReq)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote OAuth registration unreachable.", true, nil)
		return
	}
	defer regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated && regResp.StatusCode != http.StatusOK {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote OAuth registration failed.", true, nil)
		return
	}
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(io.LimitReader(regResp.Body, 1<<20)).Decode(&regOut); err != nil || regOut.ClientID == "" {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Invalid OAuth client registration response.", true, nil)
		return
	}

	state, err := oidc.RandomToken()
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate state.", true, nil)
		return
	}
	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate PKCE.", true, nil)
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		if u, perr := url.Parse(normURL); perr == nil {
			name = u.Host
		}
	}

	cookieVal, err := s.sealRemoteOAuthState(remoteOAuthState{
		State:     state,
		Verifier:  verifier,
		ServerURL: normURL,
		Name:      name,
		ClientID:  regOut.ClientID,
		ExpUnix:   s.nowFn().UTC().Add(remoteOAuthStateTTL).Unix(),
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to seal state.", true, nil)
		return
	}
	s.setRemoteOAuthCookie(w, r, cookieVal)

	authU, err := url.Parse(meta.AuthorizationEndpoint)
	if err != nil {
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Malformed remote authorization_endpoint.", true, nil)
		return
	}
	q := authU.Query()
	q.Set("response_type", "code")
	q.Set("client_id", regOut.ClientID)
	q.Set("redirect_uri", callbackURL)
	q.Set("code_challenge", challenge)
	q.Set("code_challenge_method", "S256")
	q.Set("state", state)
	q.Set("scope", "mcp metis:read metis:write")
	authU.RawQuery = q.Encode()

	writeJSON(w, http.StatusOK, map[string]any{"authorize_url": authU.String()})
}

func (s *Server) handleAPIRemoteOAuthCallback(w http.ResponseWriter, r *http.Request) {
	s.clearRemoteOAuthCookie(w, r)
	p, _ := auth.PrincipalFromContext(r.Context())

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	st, ok := s.openRemoteOAuthCookie(r)
	if !ok || code == "" || gotState == "" || !hmac.Equal([]byte(gotState), []byte(st.State)) {
		s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid or expired remote OAuth state.", false)
		return
	}
	if _, err := validateRemoteServerURL(st.ServerURL, s.deps.Config.FederationAllowPrivateNetwork); err != nil {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Remote server URL failed SSRF validation.", false)
		return
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {st.ClientID},
		"redirect_uri":  {s.effectiveBaseURL(r) + "/api/v1/remotes/oauth/callback"},
		"code_verifier": {st.Verifier},
	}
	req, err := http.NewRequestWithContext(r.Context(), http.MethodPost, st.ServerURL+"/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to exchange remote OAuth code.", true)
		return
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	resp, err := federationHTTPClient().Do(req)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote OAuth token exchange failed.", true)
		return
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote server rejected authorization code.", false)
		return
	}
	var tokOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokOut); err != nil || tokOut.AccessToken == "" {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Invalid remote token payload.", true)
		return
	}

	accEnc, err := sealRemoteToken(s.secretKey, tokOut.AccessToken)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to seal token.", true)
		return
	}
	refEnc, _ := sealRemoteToken(s.secretKey, tokOut.RefreshToken)
	var expPtr *time.Time
	if tokOut.ExpiresIn > 0 {
		exp := s.nowFn().UTC().Add(time.Duration(tokOut.ExpiresIn) * time.Second)
		expPtr = &exp
	}

	rc, err := s.deps.Store.CreateRemoteConnection(r.Context(), store.RemoteConnection{
		UserID:          p.UserID,
		Name:            st.Name,
		ServerURL:       st.ServerURL,
		ClientID:        st.ClientID,
		AccessTokenEnc:  accEnc,
		RefreshTokenEnc: refEnc,
		ExpiresAt:       expPtr,
	})
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to save remote connection.", true)
		return
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "remote_oauth_connect", "remote_connection", rc.ID, "allow", p.WorkspaceID, map[string]any{"server_url": rc.ServerURL})
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) handleAPIRemoteDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	if err := s.deps.Store.DeleteRemoteConnection(r.Context(), p.UserID, connID); errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false, nil)
		return
	} else if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to delete remote connection.", true, nil)
		return
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "remote_disconnect", "remote_connection", connID, "allow", p.WorkspaceID, nil)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleRemoteProxy(w http.ResponseWriter, r *http.Request) {
	if r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		if !s.requireCSRF(w, r) {
			return
		}
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	if connID == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false)
		return
	}
	rc, err := s.deps.Store.GetRemoteConnection(r.Context(), p.UserID, connID)
	if errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve remote connection.", true)
		return
	}
	normBase, err := validateRemoteServerURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Remote server URL rejected by SSRF policy.", false)
		return
	}
	tok, err := s.ensureValidRemoteToken(r.Context(), rc)
	if err != nil || tok == "" {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Missing or invalid remote credentials.", false)
		return
	}

	prefix := "/r/" + connID
	subPath := strings.TrimPrefix(r.URL.Path, prefix)
	if subPath == "" {
		subPath = "/"
	}
	if !strings.HasPrefix(subPath, "/") || strings.HasPrefix(subPath, "//") {
		s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid remote proxy path.", false)
		return
	}
	targetURL := normBase + subPath
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}

	var bodyReader io.Reader
	if r.Body != nil {
		bodyReader = io.LimitReader(r.Body, 25<<20)
	}
	// #nosec G704 -- targetURL uses SSRF-validated remote connection base URL (validateRemoteServerURL)
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bodyReader)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to construct upstream request.", true)
		return
	}
	for _, h := range []string{"Accept", "Content-Type", "Idempotency-Key", "Range"} {
		if v := r.Header.Get(h); v != "" {
			upReq.Header.Set(h, v)
		}
	}
	upReq.Header.Set("Authorization", "Bearer "+tok)

	// #nosec G704 -- upstream targetURL is validated by validateRemoteServerURL and redirects are disabled
	upResp, err := federationHTTPClient().Do(upReq)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote Metis server unreachable.", true)
		return
	}
	defer upResp.Body.Close()

	for k, vals := range upResp.Header {
		low := strings.ToLower(k)
		if low == "set-cookie" || low == "content-security-policy" || low == "content-length" || low == "transfer-encoding" {
			continue
		}
		for _, v := range vals {
			if low == "location" {
				v = rewriteRemoteLocation(v, normBase, prefix)
			}
			w.Header().Add(k, v)
		}
	}
	rawBody, err := io.ReadAll(io.LimitReader(upResp.Body, 25<<20))
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Failed reading remote response.", true)
		return
	}
	ct := strings.ToLower(upResp.Header.Get("Content-Type"))
	if strings.Contains(ct, "text/html") {
		rawBody = rewriteRemoteHTMLPrefix(rawBody, prefix)
	}
	w.WriteHeader(upResp.StatusCode)
	_, _ = w.Write(rawBody) // #nosec G705 -- reverse-proxy passthrough of authenticated remote Metis response with CSP/Set-Cookie stripped
}

func rewriteRemoteLocation(loc, remoteBase, prefix string) string {
	if strings.HasPrefix(loc, "/") && !strings.HasPrefix(loc, "//") {
		return prefix + loc
	}
	if strings.HasPrefix(loc, remoteBase+"/") {
		return prefix + strings.TrimPrefix(loc, remoteBase)
	}
	if loc == remoteBase {
		return prefix + "/"
	}
	return loc
}

func rewriteRemoteHTMLPrefix(body []byte, prefix string) []byte {
	s := string(body)
	for _, attr := range []string{`href="/`, `action="/`} {
		s = strings.ReplaceAll(s, attr, attr[:len(attr)-1]+prefix+"/")
	}
	return []byte(s)
}

func (s *Server) sealRemoteOAuthState(st remoteOAuthState) (string, error) {
	raw, err := json.Marshal(st)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secretKey)
	mac.Write([]byte("remote_oauth:" + enc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return enc + "." + sig, nil
}

func (s *Server) openRemoteOAuthCookie(r *http.Request) (remoteOAuthState, bool) {
	raw := readCookieAny(r, remoteOAuthCookieName, remoteOAuthDevCookieName)
	parts := strings.SplitN(raw, ".", 2)
	if len(parts) != 2 {
		return remoteOAuthState{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return remoteOAuthState{}, false
	}
	mac := hmac.New(sha256.New, s.secretKey)
	mac.Write([]byte("remote_oauth:" + parts[0]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return remoteOAuthState{}, false
	}
	rawJSON, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return remoteOAuthState{}, false
	}
	var st remoteOAuthState
	if err := json.Unmarshal(rawJSON, &st); err != nil {
		return remoteOAuthState{}, false
	}
	if st.State == "" || st.Verifier == "" || st.ServerURL == "" || s.nowFn().UTC().Unix() > st.ExpUnix {
		return remoteOAuthState{}, false
	}
	return st, true
}

func (s *Server) setRemoteOAuthCookie(w http.ResponseWriter, r *http.Request, val string) {
	secure := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
	name := remoteOAuthDevCookieName
	if secure {
		name = remoteOAuthCookieName
	}
	// #nosec G124 -- Secure computed per request; HttpOnly and SameSite=Lax set explicitly
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    val,
		Path:     "/",
		MaxAge:   int(remoteOAuthStateTTL.Seconds()),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearRemoteOAuthCookie(w http.ResponseWriter, r *http.Request) {
	secure := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
	name := remoteOAuthDevCookieName
	if secure {
		name = remoteOAuthCookieName
	}
	// #nosec G124 -- Secure computed per request; HttpOnly and SameSite=Lax set explicitly
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    "",
		Path:     "/",
		MaxAge:   -1,
		Expires:  time.Unix(0, 0).UTC(),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}
