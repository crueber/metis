package server

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"mime"
	"net"
	"net/http"
	"net/url"
	"os"
	"path"
	"regexp"
	"strings"
	"time"
	"unicode"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	remoteOAuthCookieName    = "__Host-metis_remote_oauth"
	remoteOAuthDevCookieName = "metis_remote_oauth"
	remoteOAuthStateTTL      = 10 * time.Minute
)

type remoteOAuthState struct {
	State         string `json:"s"`
	Verifier      string `json:"v"`
	ServerURL     string `json:"u"`
	Name          string `json:"n"`
	ClientID      string `json:"c"`
	CallbackURL   string `json:"cb,omitempty"`
	TokenEndpoint string `json:"te,omitempty"`
	ExpUnix       int64  `json:"exp"`
}

// RemoteOAuthFlow holds validated state for an in-flight OAuth 2.1 PKCE connection
// initiated by either the web handler or the standalone desktop loopback bridge.
type RemoteOAuthFlow struct {
	State         string
	Verifier      string
	ServerURL     string
	Name          string
	ClientID      string
	CallbackURL   string
	AuthorizeURL  string
	TokenEndpoint string
	ExpiresAt     time.Time
}

// RemoteOAuthError describes a typed failure during remote OAuth discovery, registration, or token exchange.
type RemoteOAuthError struct {
	Status    int
	Code      string
	Title     string
	Detail    string
	Field     string
	Retryable bool
}

func (e *RemoteOAuthError) Error() string {
	if e.Detail != "" {
		return e.Detail
	}
	return e.Title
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
		ID       string `json:"id"`
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Kind     string `json:"kind"`
		CanWrite *bool  `json:"can_write,omitempty"`
	}
	type remoteItem struct {
		ID         string     `json:"id"`
		Name       string     `json:"name"`
		ServerURL  string     `json:"server_url"`
		ExpiresAt  *time.Time `json:"expires_at,omitempty"`
		Workspaces []remoteWS `json:"workspaces,omitempty"`
		ErrorCode  string     `json:"error_code,omitempty"`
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
				code, msg := sanitizeRemoteError(probeErr, 0)
				if s.logger != nil {
					s.logger.Warn("remote workspace probe failed", "conn_id", rc.ID, "error_code", code, "error", probeErr)
				}
				item.ErrorCode = code
				item.Error = msg
			} else {
				for _, ws := range wss {
					item.Workspaces = append(item.Workspaces, remoteWS{
						ID:       ws.ID,
						Slug:     ws.Slug,
						Name:     ws.Name,
						Kind:     ws.Kind,
						CanWrite: ws.CanWrite,
					})
				}
			}
		}
		out = append(out, item)
	}
	writeJSON(w, http.StatusOK, map[string]any{"remotes": out})
}

type remoteTransportError struct {
	Code    string
	Message string
	Cause   error
}

func (e *remoteTransportError) Error() string { return e.Message }
func (e *remoteTransportError) Unwrap() error { return e.Cause }

func sanitizeRemoteError(err error, statusCode int) (code, message string) {
	var rte *remoteTransportError
	if errors.As(err, &rte) && rte != nil {
		return rte.Code, rte.Message
	}
	if statusCode == http.StatusUnauthorized || statusCode == http.StatusForbidden {
		return "auth_expired", "Authentication expired or denied. Reconnect this server."
	}
	if statusCode >= 500 {
		return "unreachable", fmt.Sprintf("Remote server returned HTTP %d. Try again shortly.", statusCode)
	}
	if statusCode >= 400 {
		return "unreachable", fmt.Sprintf("Remote server rejected the request (HTTP %d).", statusCode)
	}
	if err == nil {
		return "unreachable", "Unable to reach remote server."
	}
	if errors.Is(err, errRemoteSSRFBlocked) || errors.Is(err, errRemoteBadURL) {
		return "invalid_url", "Invalid or disallowed remote server URL."
	}
	var ne net.Error
	if os.IsTimeout(err) || errors.Is(err, context.DeadlineExceeded) || (errors.As(err, &ne) && ne.Timeout()) {
		return "timeout", "Connection to remote server timed out."
	}
	var certErr *tls.CertificateVerificationError
	var recErr tls.RecordHeaderError
	low := strings.ToLower(err.Error())
	if errors.As(err, &certErr) || errors.As(err, &recErr) || strings.Contains(low, "tls:") || strings.Contains(low, "x509:") {
		return "tls_error", "TLS verification failed for remote server."
	}
	return "unreachable", "Unable to reach remote server."
}

func (s *Server) fetchRemoteWorkspaces(ctx context.Context, rc store.RemoteConnection) ([]struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Kind     string `json:"kind"`
	CanWrite *bool  `json:"can_write,omitempty"`
}, error) {
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return nil, &remoteTransportError{Code: "invalid_url", Message: "Invalid or disallowed remote server URL.", Cause: err}
	}
	tok, err := s.ensureValidRemoteToken(ctx, rc)
	if err != nil || tok == "" {
		return nil, &remoteTransportError{Code: "auth_expired", Message: "Authentication expired or missing. Reconnect this server.", Cause: err}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, target.NormURL+"/api/v1/workspaces", nil)
	if err != nil {
		return nil, &remoteTransportError{Code: "invalid_url", Message: "Invalid remote server URL.", Cause: err}
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	client := federationHTTPClientForTarget(target)
	resp, err := client.Do(req)
	if err != nil {
		code, msg := sanitizeRemoteError(err, 0)
		return nil, &remoteTransportError{Code: code, Message: msg, Cause: err}
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 400 {
		code, msg := sanitizeRemoteError(nil, resp.StatusCode)
		return nil, &remoteTransportError{Code: code, Message: msg}
	}
	var payload struct {
		Workspaces []struct {
			ID       string `json:"id"`
			Slug     string `json:"slug"`
			Name     string `json:"name"`
			Kind     string `json:"kind"`
			CanWrite *bool  `json:"can_write,omitempty"`
		} `json:"workspaces"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 2<<20)).Decode(&payload); err != nil {
		return nil, &remoteTransportError{Code: "unreachable", Message: "Invalid response from remote server.", Cause: err}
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

func canonicalRemoteOrigin(u *url.URL) string {
	if u == nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	host := strings.ToLower(strings.Trim(u.Hostname(), "[]"))
	port := u.Port()
	if port == "" {
		if scheme == "https" {
			port = "443"
		} else if scheme == "http" {
			port = "80"
		}
	}
	return scheme + "://" + net.JoinHostPort(host, port)
}

func validateSameOriginRemoteEndpoint(rawEndpoint string, target validatedRemoteTarget, allowPrivate bool) (*url.URL, error) {
	trimmed := strings.TrimSpace(rawEndpoint)
	if trimmed == "" {
		return nil, errors.New("empty endpoint")
	}
	epU, err := url.Parse(trimmed)
	if err != nil || epU.Host == "" || epU.User != nil || epU.Fragment != "" {
		return nil, errors.New("malformed endpoint")
	}
	epScheme := strings.ToLower(epU.Scheme)
	if epScheme != "https" && epScheme != "http" {
		return nil, errors.New("unsupported endpoint scheme")
	}
	if epScheme == "http" {
		if !allowPrivate {
			return nil, errors.New("https required for remote endpoint")
		}
		epHost := strings.Trim(epU.Hostname(), "[]")
		if epHost != target.Host {
			return nil, errors.New("endpoint host mismatch")
		}
		for _, ip := range target.PinnedAddrs {
			if !isLoopbackOrPrivateAddr(ip) {
				return nil, errors.New("https required for non-private remote endpoint")
			}
		}
	}
	baseU, err := url.Parse(target.NormURL)
	if err != nil {
		return nil, err
	}
	if canonicalRemoteOrigin(epU) != canonicalRemoteOrigin(baseU) {
		return nil, errors.New("remote OAuth endpoint origin mismatch")
	}
	return epU, nil
}

// StartRemoteOAuthFlow discovers the remote server's OAuth 2.1 metadata, registers a public PKCE
// client targeting callbackURL, and constructs the authorization URL for user consent.
func (s *Server) StartRemoteOAuthFlow(ctx context.Context, name, serverURL, callbackURL string) (RemoteOAuthFlow, error) {
	target, err := resolveAndValidateRemoteURL(serverURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{
			Status: http.StatusUnprocessableEntity,
			Code:   "validation_failed",
			Title:  "Validation Failed",
			Detail: err.Error(),
			Field:  "server_url",
		}
	}
	normURL := target.NormURL
	allowPrivate := s.deps.Config.FederationAllowPrivateNetwork

	// Discover remote OAuth 2.1 metadata.
	discReq, err := http.NewRequestWithContext(ctx, http.MethodGet, normURL+"/.well-known/oauth-authorization-server", nil)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Unable to query remote OAuth metadata.", Retryable: true}
	}
	client := federationHTTPClientForTarget(target)
	discResp, err := client.Do(discReq)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote OAuth discovery unreachable.", Retryable: true}
	}
	defer discResp.Body.Close()
	if discResp.StatusCode != http.StatusOK {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote server did not expose OAuth discovery.", Retryable: true}
	}
	var meta struct {
		Issuer                string `json:"issuer"`
		AuthorizationEndpoint string `json:"authorization_endpoint"`
		TokenEndpoint         string `json:"token_endpoint"`
		RegistrationEndpoint  string `json:"registration_endpoint"`
	}
	if err := json.NewDecoder(io.LimitReader(discResp.Body, 1<<20)).Decode(&meta); err != nil || meta.AuthorizationEndpoint == "" {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Invalid remote OAuth metadata.", Retryable: true}
	}
	if strings.TrimSpace(meta.Issuer) != "" {
		if _, err := validateSameOriginRemoteEndpoint(meta.Issuer, target, allowPrivate); err != nil {
			return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Invalid remote OAuth issuer origin.", Retryable: false}
		}
	}
	authU, err := validateSameOriginRemoteEndpoint(meta.AuthorizationEndpoint, target, allowPrivate)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote authorization_endpoint failed origin validation.", Retryable: false}
	}

	regEndpoint := strings.TrimSpace(meta.RegistrationEndpoint)
	if regEndpoint == "" {
		regEndpoint = normURL + "/oauth/register"
	}
	regU, err := validateSameOriginRemoteEndpoint(regEndpoint, target, allowPrivate)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote registration_endpoint failed origin validation.", Retryable: false}
	}

	tokEndpoint := strings.TrimSpace(meta.TokenEndpoint)
	if tokEndpoint == "" {
		tokEndpoint = normURL + "/oauth/token"
	}
	tokU, err := validateSameOriginRemoteEndpoint(tokEndpoint, target, allowPrivate)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote token_endpoint failed origin validation.", Retryable: false}
	}

	clientOrigin := callbackURL
	if cbU, perr := url.Parse(callbackURL); perr == nil && cbU.Host != "" {
		clientOrigin = cbU.Scheme + "://" + cbU.Host
	}
	regBody, _ := json.Marshal(map[string]any{
		"client_name":                "Metis Client (" + clientOrigin + ")",
		"redirect_uris":              []string{callbackURL},
		"grant_types":                []string{"authorization_code", "refresh_token"},
		"token_endpoint_auth_method": "none",
	})
	regReq, err := http.NewRequestWithContext(ctx, http.MethodPost, regU.String(), bytes.NewReader(regBody))
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Unable to register OAuth client.", Retryable: true}
	}
	regReq.Header.Set("Content-Type", "application/json")
	regResp, err := client.Do(regReq)
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote OAuth registration unreachable.", Retryable: true}
	}
	defer regResp.Body.Close()
	if regResp.StatusCode != http.StatusCreated && regResp.StatusCode != http.StatusOK {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote OAuth registration failed.", Retryable: true}
	}
	var regOut struct {
		ClientID string `json:"client_id"`
	}
	if err := json.NewDecoder(io.LimitReader(regResp.Body, 1<<20)).Decode(&regOut); err != nil || regOut.ClientID == "" {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Invalid OAuth client registration response.", Retryable: true}
	}

	state, err := oidc.RandomToken()
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusInternalServerError, Code: "internal", Title: "Internal Server Error", Detail: "Unable to generate state.", Retryable: true}
	}
	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		return RemoteOAuthFlow{}, &RemoteOAuthError{Status: http.StatusInternalServerError, Code: "internal", Title: "Internal Server Error", Detail: "Unable to generate PKCE.", Retryable: true}
	}
	cleanName := strings.TrimSpace(name)
	if cleanName == "" {
		if u, perr := url.Parse(normURL); perr == nil {
			cleanName = u.Host
		}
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

	return RemoteOAuthFlow{
		State:         state,
		Verifier:      verifier,
		ServerURL:     normURL,
		Name:          cleanName,
		ClientID:      regOut.ClientID,
		CallbackURL:   callbackURL,
		AuthorizeURL:  authU.String(),
		TokenEndpoint: tokU.String(),
		ExpiresAt:     s.nowFn().UTC().Add(remoteOAuthStateTTL),
	}, nil
}

// CompleteRemoteOAuthFlow validates callback parameters against flow, exchanges the authorization code
// for OAuth tokens, and seals + stores the RemoteConnection for userID.
func (s *Server) CompleteRemoteOAuthFlow(ctx context.Context, userID, workspaceID string, flow RemoteOAuthFlow, code, gotState string) (store.RemoteConnection, error) {
	code = strings.TrimSpace(code)
	gotState = strings.TrimSpace(gotState)
	if code == "" || gotState == "" || flow.State == "" || flow.Verifier == "" || flow.ServerURL == "" ||
		!hmac.Equal([]byte(gotState), []byte(flow.State)) || s.nowFn().UTC().After(flow.ExpiresAt) {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusBadRequest, Code: "bad_request", Title: "Bad Request", Detail: "Invalid or expired remote OAuth state."}
	}
	target, err := resolveAndValidateRemoteURL(flow.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden", Detail: "Remote server URL failed SSRF validation."}
	}
	tokenURL := strings.TrimSpace(flow.TokenEndpoint)
	if tokenURL == "" {
		tokenURL = target.NormURL + "/oauth/token"
	}
	tokU, err := validateSameOriginRemoteEndpoint(tokenURL, target, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusForbidden, Code: "forbidden", Title: "Forbidden", Detail: "Remote token_endpoint failed origin validation."}
	}

	form := url.Values{
		"grant_type":    {"authorization_code"},
		"code":          {code},
		"client_id":     {flow.ClientID},
		"redirect_uri":  {flow.CallbackURL},
		"code_verifier": {flow.Verifier},
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, tokU.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Unable to exchange remote OAuth code.", Retryable: true}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	client := federationHTTPClientForTarget(target)
	resp, err := client.Do(req)
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote OAuth token exchange failed.", Retryable: true}
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Remote server rejected authorization code."}
	}
	var tokOut struct {
		AccessToken  string `json:"access_token"`
		RefreshToken string `json:"refresh_token"`
		ExpiresIn    int64  `json:"expires_in"`
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, 1<<20)).Decode(&tokOut); err != nil || tokOut.AccessToken == "" {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusBadGateway, Code: "bad_gateway", Title: "Bad Gateway", Detail: "Invalid remote token payload.", Retryable: true}
	}

	accEnc, err := sealRemoteToken(s.secretKey, tokOut.AccessToken)
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusInternalServerError, Code: "internal", Title: "Internal Server Error", Detail: "Unable to seal token.", Retryable: true}
	}
	refEnc, _ := sealRemoteToken(s.secretKey, tokOut.RefreshToken)
	var expPtr *time.Time
	if tokOut.ExpiresIn > 0 {
		exp := s.nowFn().UTC().Add(time.Duration(tokOut.ExpiresIn) * time.Second)
		expPtr = &exp
	}

	rc, err := s.deps.Store.CreateRemoteConnection(ctx, store.RemoteConnection{
		UserID:          userID,
		Name:            flow.Name,
		ServerURL:       flow.ServerURL,
		ClientID:        flow.ClientID,
		AccessTokenEnc:  accEnc,
		RefreshTokenEnc: refEnc,
		ExpiresAt:       expPtr,
	})
	if err != nil {
		return store.RemoteConnection{}, &RemoteOAuthError{Status: http.StatusInternalServerError, Code: "internal", Title: "Internal Server Error", Detail: "Unable to save remote connection.", Retryable: true}
	}
	metaJSON, _ := json.Marshal(map[string]any{"server_url": rc.ServerURL})
	_, _ = s.deps.Store.AppendAuditEvent(ctx, nil, store.AuditEventInput{
		WorkspaceID: workspaceID,
		ActorID:     userID,
		ActorKind:   "user",
		Action:      "remote_oauth_connect",
		TargetType:  "remote_connection",
		TargetID:    rc.ID,
		Outcome:     "allow",
		Metadata:    string(metaJSON),
	})
	return rc, nil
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

	callbackURL := s.effectiveBaseURL(r) + "/api/v1/remotes/oauth/callback"
	flow, err := s.StartRemoteOAuthFlow(r.Context(), body.Name, body.ServerURL, callbackURL)
	if err != nil {
		var roErr *RemoteOAuthError
		if errors.As(err, &roErr) {
			var fields []FieldError
			if roErr.Field != "" {
				fields = []FieldError{{Field: roErr.Field, Code: "invalid"}}
			}
			writeProblem(w, r, roErr.Status, roErr.Code, roErr.Title, roErr.Detail, roErr.Retryable, fields)
			return
		}
		writeProblem(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to start remote OAuth flow.", true, nil)
		return
	}

	cookieVal, err := s.sealRemoteOAuthState(remoteOAuthState{
		State:         flow.State,
		Verifier:      flow.Verifier,
		ServerURL:     flow.ServerURL,
		Name:          flow.Name,
		ClientID:      flow.ClientID,
		CallbackURL:   flow.CallbackURL,
		TokenEndpoint: flow.TokenEndpoint,
		ExpUnix:       flow.ExpiresAt.Unix(),
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to seal state.", true, nil)
		return
	}
	s.setRemoteOAuthCookie(w, r, cookieVal)

	writeJSON(w, http.StatusOK, map[string]any{"authorize_url": flow.AuthorizeURL})
}

func (s *Server) handleAPIRemoteOAuthCallback(w http.ResponseWriter, r *http.Request) {
	s.clearRemoteOAuthCookie(w, r)
	p, _ := auth.PrincipalFromContext(r.Context())

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	st, ok := s.openRemoteOAuthCookie(r)
	if !ok {
		s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid or expired remote OAuth state.", false)
		return
	}
	cbURL := st.CallbackURL
	if cbURL == "" {
		cbURL = s.effectiveBaseURL(r) + "/api/v1/remotes/oauth/callback"
	}
	_, err := s.CompleteRemoteOAuthFlow(r.Context(), p.UserID, p.WorkspaceID, RemoteOAuthFlow{
		State:         st.State,
		Verifier:      st.Verifier,
		ServerURL:     st.ServerURL,
		Name:          st.Name,
		ClientID:      st.ClientID,
		CallbackURL:   cbURL,
		TokenEndpoint: st.TokenEndpoint,
		ExpiresAt:     time.Unix(st.ExpUnix, 0).UTC(),
	}, code, gotState)
	if err != nil {
		var roErr *RemoteOAuthError
		if errors.As(err, &roErr) {
			s.writeErrorResponse(w, r, roErr.Status, roErr.Code, roErr.Title, roErr.Detail, roErr.Retryable)
			return
		}
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to complete remote OAuth flow.", true)
		return
	}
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
	p, _ := auth.PrincipalFromContext(r.Context())
	connID := strings.TrimSpace(r.PathValue("connID"))
	if connID == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote connection not found.", false)
		return
	}
	prefix := "/r/" + connID
	subPath := strings.TrimPrefix(r.URL.Path, prefix)
	if subPath == "" {
		subPath = "/"
	}
	opsPageID, isPageOpsPost := "", false
	if r.Method == http.MethodPost {
		opsPageID, isPageOpsPost = parseRemotePageOpsSubPath(subPath)
	}
	var bufferedBody []byte
	hasBufferedBody := false
	if r.Body != nil && r.Method != http.MethodGet && r.Method != http.MethodHead {
		maxRead := int64(25 << 20)
		if isPageOpsPost {
			maxRead = int64(maxJSONBodyBytes) + 1
		}
		var rerr error
		bufferedBody, rerr = io.ReadAll(io.LimitReader(r.Body, maxRead))
		_ = r.Body.Close()
		if rerr != nil {
			s.writeErrorResponse(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Unable to read request body.", false)
			return
		}
		hasBufferedBody = true
		r.Body = io.NopCloser(bytes.NewReader(bufferedBody))
	}
	if r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodPut || r.Method == http.MethodDelete {
		if !s.requireCSRF(w, r) {
			return
		}
	}
	if isPageOpsPost && len(bufferedBody) > maxJSONBodyBytes {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", "Request body exceeds 256 KB limit.", false, nil)
		return
	}
	if !isAllowedRemoteProxyPath(subPath, r.URL.EscapedPath()) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Remote proxy path not found.", false)
		return
	}
	if r.Method == http.MethodGet && subPath == "/api/v1/ws" && strings.EqualFold(r.Header.Get("Upgrade"), "websocket") {
		s.handleRemoteWSProxy(w, r, p, connID)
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
	target, err := resolveAndValidateRemoteURL(rc.ServerURL, s.deps.Config.FederationAllowPrivateNetwork)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Remote server URL rejected by SSRF policy.", false)
		return
	}
	normBase := target.NormURL
	tok, err := s.ensureValidRemoteToken(r.Context(), rc)
	if err != nil || tok == "" {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Missing or invalid remote credentials.", false)
		return
	}

	var opsBatchID string
	var opsBaseVersion int64
	var opsPageTitle string
	if isPageOpsPost {
		opsBatchID = strings.TrimSpace(r.Header.Get("Idempotency-Key"))
		if opsBatchID == "" {
			opsBatchID = ids.New()
		}
		var opsMeta struct {
			BaseVersion int64  `json:"base_version"`
			PageTitle   string `json:"page_title"`
		}
		_ = json.Unmarshal(bufferedBody, &opsMeta)
		opsBaseVersion = opsMeta.BaseVersion
		opsPageTitle = opsMeta.PageTitle
	}

	targetURL := normBase + subPath
	if r.URL.RawQuery != "" {
		targetURL += "?" + r.URL.RawQuery
	}

	var bodyReader io.Reader
	if hasBufferedBody {
		bodyReader = bytes.NewReader(bufferedBody)
	} else if r.Body != nil {
		bodyReader = io.LimitReader(r.Body, 25<<20)
	}
	// #nosec G704 -- targetURL uses SSRF-validated remote connection base URL (resolveAndValidateRemoteURL)
	upReq, err := http.NewRequestWithContext(r.Context(), r.Method, targetURL, bodyReader)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Unable to construct upstream request.", true)
		return
	}
	for _, h := range []string{"Accept", "Content-Type", "Idempotency-Key", "Range", "If-None-Match", "If-Modified-Since", "X-Metis-Partial"} {
		if v := r.Header.Get(h); v != "" {
			upReq.Header.Set(h, v)
		}
	}
	if isPageOpsPost && upReq.Header.Get("Idempotency-Key") == "" {
		upReq.Header.Set("Idempotency-Key", opsBatchID)
	}
	upReq.Header.Set("Authorization", "Bearer "+tok)

	// #nosec G704 -- upstream targetURL is IP-pinned via resolveAndValidateRemoteURL and redirects are disabled
	client := federationHTTPClientForTarget(target)
	upResp, err := client.Do(upReq) // #nosec G704 -- target validated by resolveAndValidateRemoteURL; transport IP-pinned, redirects disabled
	if err != nil {
		if s.logger != nil {
			s.logger.Warn("remote proxy request failed", "conn_id", connID, "subpath", subPath, "error", err)
		}
		if isPageOpsPost {
			s.enqueueRemoteOutboxAndRespond(w, r, p.UserID, connID, opsPageID, subPath, opsBatchID, opsBaseVersion, opsPageTitle, bufferedBody)
			return
		}
		s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Remote Metis server unreachable.", true)
		return
	}
	defer upResp.Body.Close()

	if isPageOpsPost && (upResp.StatusCode == http.StatusBadGateway || upResp.StatusCode == http.StatusServiceUnavailable || upResp.StatusCode == http.StatusGatewayTimeout) {
		s.enqueueRemoteOutboxAndRespond(w, r, p.UserID, connID, opsPageID, subPath, opsBatchID, opsBaseVersion, opsPageTitle, bufferedBody)
		return
	}

	for k, vals := range upResp.Header {
		low := strings.ToLower(k)
		switch low {
		case "set-cookie", "set-cookie2",
			"content-security-policy", "content-security-policy-report-only",
			"content-length", "transfer-encoding",
			"x-content-type-options", "x-frame-options",
			"cross-origin-opener-policy", "cross-origin-resource-policy", "cross-origin-embedder-policy",
			"strict-transport-security", "clear-site-data":
			continue
		}
		for _, v := range vals {
			if low == "location" {
				v = rewriteRemoteLocation(v, normBase, prefix)
				if v == "" {
					continue
				}
			}
			w.Header().Add(k, v)
		}
	}

	if upResp.StatusCode == http.StatusNotModified {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	mediaType := parseRemoteMediaType(upResp.Header.Get("Content-Type"))
	upCD := upResp.Header.Get("Content-Disposition")

	var rewrittenHTML []byte
	var firstByte [1]byte
	hasFirstByte := false

	switch {
	case isRemoteActiveNonHTMLResponse(mediaType, subPath, upCD):
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Disposition", safeRemoteAttachmentDisposition(upCD, subPath))
		w.Header().Set("Content-Security-Policy", "default-src 'none'; sandbox")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	case mediaType == "text/html":
		rawBody, rerr := io.ReadAll(io.LimitReader(upResp.Body, 25<<20))
		if rerr != nil {
			s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Failed reading remote response.", true)
			return
		}
		nonce, nerr := generateCSPNonce()
		if nerr != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate response security policy.", true)
			return
		}
		localCSRF := ""
		if p.IsStandalone {
			localCSRF, _ = auth.GenerateCSRFToken(s.secretKey, p.UserID)
		} else {
			localCSRF = s.ensureCSRFCookie(w, r, p.SessionID)
		}
		rewrittenHTML = rewriteRemoteHTMLWithNonce(rawBody, prefix, localCSRF, nonce, s.deps.Config.Mode == config.ModeStandalone)
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Header().Set("Content-Security-Policy", "default-src 'self'; script-src 'nonce-"+nonce+"'; style-src 'self' 'unsafe-inline'; img-src 'self' data: blob:; font-src 'self' data:; object-src 'none'; base-uri 'none'; frame-ancestors 'self'; connect-src 'self'")
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	default:
		if mediaType == "" && upResp.StatusCode != http.StatusNoContent && r.Method != http.MethodHead {
			n, rerr := upResp.Body.Read(firstByte[:])
			if n > 0 {
				hasFirstByte = true
				w.Header().Set("Content-Type", "application/octet-stream")
				w.Header().Set("Content-Disposition", safeRemoteAttachmentDisposition(upCD, subPath))
			} else if rerr != nil && !errors.Is(rerr, io.EOF) {
				s.writeErrorResponse(w, r, http.StatusBadGateway, "bad_gateway", "Bad Gateway", "Failed reading remote response.", true)
				return
			}
		}
		if mediaType == "application/pdf" && strings.HasPrefix(strings.ToLower(strings.TrimSpace(upCD)), "inline") {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
		} else {
			w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		}
		w.Header().Set("Cross-Origin-Opener-Policy", "same-origin")
		w.Header().Set("Cross-Origin-Resource-Policy", "same-origin")
		w.Header().Set("X-Content-Type-Options", "nosniff")
	}

	if r.Method == http.MethodGet &&
		upResp.StatusCode >= 200 && upResp.StatusCode < 300 &&
		strings.HasPrefix(subPath, "/w/") &&
		!strings.HasSuffix(subPath, "/fragment") &&
		r.Header.Get("X-Metis-Fragment") == "" {
		rest := strings.TrimPrefix(subPath, "/w/")
		remoteSlug, _, _ := strings.Cut(rest, "/")
		if store.IsValidWorkspaceSlugSegment(remoteSlug) {
			s.recordLastWorkspace(r.Context(), p.UserID, connID, remoteSlug)
		}
	}

	w.WriteHeader(upResp.StatusCode)
	if rewrittenHTML != nil {
		_, _ = w.Write(rewrittenHTML) // #nosec G705 -- reverse-proxy response sanitized and isolated with strict nonce CSP and active-content neutralization
		return
	}
	var bodySrc io.Reader = upResp.Body
	if hasFirstByte {
		bodySrc = io.MultiReader(bytes.NewReader(firstByte[:]), upResp.Body)
	}
	_, _ = io.Copy(w, io.LimitReader(bodySrc, 25<<20)) // #nosec G705 -- non-HTML upstream response streamed with strict CSP/CORP/COOP/nosniff isolation
}

func isAllowedRemoteProxyPath(subPath, escapedPath string) bool {
	if subPath == "" || subPath == "/" {
		return true
	}
	if !strings.HasPrefix(subPath, "/") || strings.HasPrefix(subPath, "//") || strings.ContainsRune(subPath, '\\') {
		return false
	}
	escLow := strings.ToLower(escapedPath)
	if strings.Contains(escLow, "%2e") || strings.Contains(escLow, "%5c") {
		return false
	}
	for _, seg := range strings.Split(subPath, "/") {
		if seg == ".." || seg == "." {
			return false
		}
	}
	if subPath == "/api/v1/remotes" || strings.HasPrefix(subPath, "/api/v1/remotes/") {
		return false
	}
	return strings.HasPrefix(subPath, "/w/") ||
		strings.HasPrefix(subPath, "/api/v1/") ||
		strings.HasPrefix(subPath, "/f/") ||
		strings.HasPrefix(subPath, "/pub/") ||
		strings.HasPrefix(subPath, "/s/")
}

func parseRemoteMediaType(rawCT string) string {
	trimmed := strings.TrimSpace(rawCT)
	if trimmed == "" {
		return ""
	}
	if mt, _, err := mime.ParseMediaType(trimmed); err == nil {
		return strings.ToLower(strings.TrimSpace(mt))
	}
	if semi := strings.IndexByte(trimmed, ';'); semi >= 0 {
		trimmed = trimmed[:semi]
	}
	return strings.ToLower(strings.TrimSpace(trimmed))
}

func isActiveRemoteExtension(nameOrPath string, allowHTML bool) bool {
	clean := nameOrPath
	if q := strings.IndexByte(clean, '?'); q >= 0 {
		clean = clean[:q]
	}
	ext := strings.ToLower(path.Ext(strings.TrimSpace(clean)))
	switch ext {
	case ".js", ".mjs", ".cjs", ".svg", ".svgz", ".xml", ".xhtml", ".xsl", ".xslt":
		return true
	case ".html", ".htm", ".shtml":
		return !allowHTML
	default:
		return false
	}
}

func isRemoteActiveNonHTMLResponse(mediaType, subPath, contentDisposition string) bool {
	switch mediaType {
	case "application/javascript", "text/javascript", "application/x-javascript",
		"application/ecmascript", "text/ecmascript", "application/mjs",
		"image/svg+xml", "image/svg",
		"text/xml", "application/xml", "application/xhtml+xml",
		"text/xsl", "application/xslt+xml", "application/rss+xml", "application/atom+xml",
		"text/vbscript", "application/x-shockwave-flash":
		return true
	}
	if strings.HasSuffix(mediaType, "+xml") ||
		strings.Contains(mediaType, "svg") ||
		strings.Contains(mediaType, "javascript") ||
		strings.Contains(mediaType, "ecmascript") {
		return true
	}
	allowHTML := mediaType == "text/html"
	if isActiveRemoteExtension(subPath, allowHTML) {
		return true
	}
	if contentDisposition != "" {
		if _, params, err := mime.ParseMediaType(contentDisposition); err == nil {
			if fn := strings.TrimSpace(params["filename"]); fn != "" && isActiveRemoteExtension(fn, allowHTML) {
				return true
			}
		}
	}
	return false
}

func safeRemoteAttachmentDisposition(contentDisposition, subPath string) string {
	var filename string
	if contentDisposition != "" {
		if _, params, err := mime.ParseMediaType(contentDisposition); err == nil {
			filename = strings.TrimSpace(params["filename"])
		}
	}
	if filename == "" {
		base := path.Base(subPath)
		if base != "" && base != "/" && base != "." && base != ".." {
			filename = base
		}
	}
	if filename == "" {
		return "attachment"
	}
	var b strings.Builder
	for _, r := range path.Base(filename) {
		if r < 32 || r == '/' || r == '\\' || r == '"' || r == ';' {
			continue
		}
		b.WriteRune(r)
	}
	safe := strings.TrimSpace(b.String())
	if safe == "" || safe == "." || safe == ".." {
		return "attachment"
	}
	return mime.FormatMediaType("attachment", map[string]string{"filename": safe})
}

func generateCSPNonce() (string, error) {
	var raw [16]byte
	if _, err := rand.Read(raw[:]); err != nil {
		return "", err
	}
	return base64.RawURLEncoding.EncodeToString(raw[:]), nil
}

func rewriteRemoteLocation(loc, remoteBase, prefix string) string {
	trimmed := strings.TrimSpace(loc)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(trimmed, "/") && !strings.HasPrefix(trimmed, "//") {
		return prefix + trimmed
	}
	if strings.HasPrefix(trimmed, remoteBase+"/") {
		return prefix + strings.TrimPrefix(trimmed, remoteBase)
	}
	if trimmed == remoteBase {
		return prefix + "/"
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "" && scheme != "http" && scheme != "https" {
		return ""
	}
	return trimmed
}

var (
	reRemoteAttrPath = regexp.MustCompile(`(href|action|src)="(/[^"]*)"`)
	reMetaCSRFTag    = regexp.MustCompile(`(?i)<meta\s+name="csrf-token"\s+content="[^"]*">`)
	reInputCSRFAttr  = regexp.MustCompile(`(?i)name="csrf_token"\s+value="[^"]*"`)
)

func shouldKeepLocalRemotePath(p string) bool {
	return p == "" ||
		strings.HasPrefix(p, "//") ||
		strings.HasPrefix(p, "/static/") ||
		strings.HasPrefix(p, "/wails/") ||
		strings.HasPrefix(p, "/r/") ||
		strings.HasPrefix(p, "/_desktop/") ||
		p == "/favicon.ico" ||
		strings.HasPrefix(p, "/favicon.ico?")
}

func rewriteRemoteHTMLPrefix(body []byte, prefix string) []byte {
	out := reRemoteAttrPath.ReplaceAllStringFunc(string(body), func(match string) string {
		sub := reRemoteAttrPath.FindStringSubmatch(match)
		if len(sub) != 3 || shouldKeepLocalRemotePath(sub[2]) {
			return match
		}
		return sub[1] + `="` + prefix + sub[2] + `"`
	})
	return []byte(out)
}

func rewriteRemoteHTML(body []byte, prefix, localCSRF string, injectWailsRuntime bool) []byte {
	nonce, err := generateCSPNonce()
	if err != nil {
		nonce = "metis"
	}
	return rewriteRemoteHTMLWithNonce(body, prefix, localCSRF, nonce, injectWailsRuntime)
}

func rewriteRemoteHTMLWithNonce(body []byte, prefix, localCSRF, nonce string, injectWailsRuntime bool) []byte {
	out := sanitizeAndRewriteRemoteHTML(string(body), prefix, nonce)
	if localCSRF != "" {
		escCSRF := html.EscapeString(localCSRF)
		metaTag := `<meta name="csrf-token" content="` + escCSRF + `">`
		if reMetaCSRFTag.MatchString(out) {
			out = reMetaCSRFTag.ReplaceAllString(out, metaTag)
		} else if idx := indexFold(out, "</head>"); idx >= 0 {
			out = out[:idx] + "  " + metaTag + "\n" + out[idx:]
		}
		out = reInputCSRFAttr.ReplaceAllString(out, `name="csrf_token" value="`+escCSRF+`"`)
	}
	if injectWailsRuntime && !strings.Contains(out, `src="/wails/runtime.js"`) {
		runtimeTag := `<script type="module" src="/wails/runtime.js" nonce="` + html.EscapeString(nonce) + `"></script>`
		if idx := strings.Index(out, "<script "); idx >= 0 {
			if headEnd := indexFold(out, "</head>"); headEnd < 0 || idx < headEnd {
				out = out[:idx] + runtimeTag + "\n  " + out[idx:]
				return []byte(out)
			}
		}
		if headEnd := indexFold(out, "</head>"); headEnd >= 0 {
			out = out[:headEnd] + "  " + runtimeTag + "\n" + out[headEnd:]
		}
	}
	return []byte(out)
}

type htmlTagAttr struct {
	name   string
	val    string
	hasVal bool
}

func isASCIIAlpha(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z')
}

func isHTMLSpace(b byte) bool {
	return b == ' ' || b == '\t' || b == '\n' || b == '\r' || b == '\f'
}

func indexFold(s, sub string) int {
	if sub == "" {
		return 0
	}
	if len(s) < len(sub) {
		return -1
	}
	lowS := strings.ToLower(s)
	lowSub := strings.ToLower(sub)
	return strings.Index(lowS, lowSub)
}

func findHTMLTagEnd(s string, start int) int {
	inQuote := byte(0)
	for i := start; i < len(s); i++ {
		c := s[i]
		if inQuote != 0 {
			if c == inQuote {
				inQuote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			inQuote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func findClosingTag(s string, start int, tag string) (tagStart, tagEnd int, found bool) {
	needle := "</" + tag
	pos := start
	for pos < len(s) {
		rel := indexFold(s[pos:], needle)
		if rel < 0 {
			return 0, 0, false
		}
		cand := pos + rel
		after := cand + len(needle)
		if after < len(s) && (s[after] == '>' || isHTMLSpace(s[after]) || s[after] == '/') {
			gt := strings.IndexByte(s[after:], '>')
			if gt < 0 {
				return 0, 0, false
			}
			return cand, after + gt + 1, true
		}
		pos = after
	}
	return 0, 0, false
}

func parseHTMLTagAttrs(raw string) (attrs []htmlTagAttr, selfClosing bool) {
	s := strings.TrimSpace(raw)
	if strings.HasSuffix(s, "/") {
		selfClosing = true
		s = strings.TrimSpace(s[:len(s)-1])
	}
	i := 0
	for i < len(s) {
		for i < len(s) && isHTMLSpace(s[i]) {
			i++
		}
		if i >= len(s) {
			break
		}
		nameStart := i
		for i < len(s) && !isHTMLSpace(s[i]) && s[i] != '=' && s[i] != '>' && s[i] != '/' {
			i++
		}
		name := s[nameStart:i]
		if name == "" {
			i++
			continue
		}
		for i < len(s) && isHTMLSpace(s[i]) {
			i++
		}
		if i >= len(s) || s[i] != '=' {
			attrs = append(attrs, htmlTagAttr{name: name})
			continue
		}
		i++ // skip '='
		for i < len(s) && isHTMLSpace(s[i]) {
			i++
		}
		var val string
		if i < len(s) && (s[i] == '"' || s[i] == '\'') {
			q := s[i]
			i++
			valStart := i
			for i < len(s) && s[i] != q {
				i++
			}
			val = s[valStart:i]
			if i < len(s) && s[i] == q {
				i++
			}
		} else {
			valStart := i
			for i < len(s) && !isHTMLSpace(s[i]) {
				i++
			}
			val = s[valStart:i]
		}
		attrs = append(attrs, htmlTagAttr{name: name, val: html.UnescapeString(val), hasVal: true})
	}
	return attrs, selfClosing
}

func isTrustedLocalScriptSrc(src string) bool {
	trimmed := strings.TrimSpace(src)
	if trimmed == "" || strings.Contains(trimmed, "..") || strings.Contains(trimmed, "//") || strings.ContainsRune(trimmed, '\\') {
		return false
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) || unicode.IsSpace(r) {
			return false
		}
	}
	pathPart := trimmed
	if idx := strings.IndexAny(pathPart, "?#"); idx >= 0 {
		pathPart = pathPart[:idx]
	}
	clean := path.Clean(pathPart)
	return strings.HasPrefix(clean, "/static/") || clean == "/wails/runtime.js"
}

func isSafeRemoteHTMLAttrURL(attrName, val string) bool {
	trimmed := strings.TrimSpace(val)
	if trimmed == "" || strings.HasPrefix(trimmed, "#") {
		return true
	}
	var stripped strings.Builder
	for _, r := range trimmed {
		if r <= ' ' || unicode.IsControl(r) {
			continue
		}
		stripped.WriteRune(r)
	}
	norm := stripped.String()
	if norm == "" || strings.HasPrefix(norm, "#") {
		return true
	}
	if strings.HasPrefix(norm, "/") {
		return true
	}
	colon := strings.IndexByte(norm, ':')
	if colon < 0 {
		return true
	}
	if sep := strings.IndexAny(norm, "/?#"); sep >= 0 && sep < colon {
		return true
	}
	scheme := strings.ToLower(norm[:colon])
	switch scheme {
	case "http", "https":
		return true
	case "mailto":
		return attrName == "href"
	case "blob":
		return attrName == "src" || attrName == "href"
	case "data":
		if attrName != "src" {
			return false
		}
		low := strings.ToLower(norm)
		return strings.HasPrefix(low, "data:image/png;") ||
			strings.HasPrefix(low, "data:image/jpeg;") ||
			strings.HasPrefix(low, "data:image/gif;") ||
			strings.HasPrefix(low, "data:image/webp;")
	default:
		return false
	}
}

func isRemoteURLAttr(lowName string) bool {
	switch lowName {
	case "href", "action", "src", "formaction", "xlink:href", "poster", "data":
		return true
	default:
		return false
	}
}

func isEventHandlerAttr(lowName string) bool {
	return len(lowName) >= 3 && strings.HasPrefix(lowName, "on")
}

func rewriteRemoteSrcset(val, prefix string) string {
	parts := strings.Split(val, ",")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		trimmed := strings.TrimSpace(part)
		if trimmed == "" {
			continue
		}
		fields := strings.Fields(trimmed)
		candURL := fields[0]
		if !isSafeRemoteHTMLAttrURL("src", candURL) {
			continue
		}
		if strings.HasPrefix(candURL, "/") && !shouldKeepLocalRemotePath(candURL) {
			fields[0] = prefix + candURL
		}
		kept = append(kept, strings.Join(fields, " "))
	}
	return strings.Join(kept, ", ")
}

func writeSanitizedTag(b *strings.Builder, tagName string, attrs []htmlTagAttr, selfClosing bool, prefix string, extraAttrs ...htmlTagAttr) {
	b.WriteByte('<')
	b.WriteString(tagName)
	for _, a := range attrs {
		low := strings.ToLower(a.name)
		if isEventHandlerAttr(low) || low == "srcdoc" {
			continue
		}
		val := a.val
		if a.hasVal && low == "srcset" {
			val = rewriteRemoteSrcset(val, prefix)
			if val == "" {
				continue
			}
		} else if a.hasVal && isRemoteURLAttr(low) {
			if !isSafeRemoteHTMLAttrURL(low, val) {
				continue
			}
			if (low == "href" || low == "action" || low == "src") && strings.HasPrefix(val, "/") && !shouldKeepLocalRemotePath(val) {
				val = prefix + val
			}
		}
		b.WriteByte(' ')
		b.WriteString(a.name)
		if a.hasVal {
			b.WriteString(`="`)
			b.WriteString(html.EscapeString(val))
			b.WriteByte('"')
		}
	}
	for _, a := range extraAttrs {
		b.WriteByte(' ')
		b.WriteString(a.name)
		if a.hasVal {
			b.WriteString(`="`)
			b.WriteString(html.EscapeString(a.val))
			b.WriteByte('"')
		}
	}
	if selfClosing {
		b.WriteString(" /")
	}
	b.WriteByte('>')
}

func sanitizeAndRewriteRemoteHTML(src, prefix, nonce string) string {
	var out strings.Builder
	out.Grow(len(src) + 256)

	i := 0
	for i < len(src) {
		lt := strings.IndexByte(src[i:], '<')
		if lt < 0 {
			out.WriteString(src[i:])
			break
		}
		out.WriteString(src[i : i+lt])
		i += lt

		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+4+end+3])
			i += 4 + end + 3
			continue
		}
		if strings.HasPrefix(src[i:], "<!") || strings.HasPrefix(src[i:], "<?") {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				out.WriteString(src[i:])
				break
			}
			out.WriteString(src[i : i+gt+1])
			i += gt + 1
			continue
		}
		if strings.HasPrefix(src[i:], "</") {
			gt := strings.IndexByte(src[i:], '>')
			if gt < 0 {
				out.WriteString(src[i:])
				break
			}
			closeTag := strings.ToLower(strings.TrimSpace(src[i+2 : i+gt]))
			switch closeTag {
			case "base", "object", "embed", "applet", "iframe":
			default:
				out.WriteString(src[i : i+gt+1])
			}
			i += gt + 1
			continue
		}
		if i+1 >= len(src) || !isASCIIAlpha(src[i+1]) {
			out.WriteByte('<')
			i++
			continue
		}

		nameStart := i + 1
		nameEnd := nameStart
		for nameEnd < len(src) && !isHTMLSpace(src[nameEnd]) && src[nameEnd] != '>' && src[nameEnd] != '/' {
			nameEnd++
		}
		tagRaw := src[nameStart:nameEnd]
		tagLow := strings.ToLower(tagRaw)
		gt := findHTMLTagEnd(src, nameEnd)
		if gt < 0 {
			out.WriteString(src[i:])
			break
		}
		attrs, selfClosing := parseHTMLTagAttrs(src[nameEnd:gt])
		afterTag := gt + 1

		switch tagLow {
		case "script":
			closeStart, closeEnd, found := findClosingTag(src, afterTag, "script")
			if !found {
				return out.String()
			}
			var typeVal, srcVal string
			for _, a := range attrs {
				switch strings.ToLower(a.name) {
				case "type":
					typeVal = strings.TrimSpace(a.val)
				case "src":
					srcVal = strings.TrimSpace(a.val)
				}
			}
			if strings.EqualFold(typeVal, "application/json") && srcVal == "" {
				writeSanitizedTag(&out, tagRaw, attrs, false, prefix)
				out.WriteString(src[afterTag:closeStart])
				out.WriteString("</script>")
			} else if isTrustedLocalScriptSrc(srcVal) {
				safeScriptAttrs := make([]htmlTagAttr, 0, len(attrs))
				for _, a := range attrs {
					switch strings.ToLower(a.name) {
					case "type", "src", "defer", "async", "nomodule", "crossorigin", "integrity", "referrerpolicy", "id", "class":
						safeScriptAttrs = append(safeScriptAttrs, a)
					}
				}
				writeSanitizedTag(&out, "script", safeScriptAttrs, false, prefix, htmlTagAttr{name: "nonce", val: nonce, hasVal: true})
				out.WriteString("</script>")
			}
			i = closeEnd

		case "style", "textarea", "title":
			writeSanitizedTag(&out, tagRaw, attrs, selfClosing, prefix)
			if !selfClosing {
				if closeStart, closeEnd, found := findClosingTag(src, afterTag, tagLow); found {
					out.WriteString(src[afterTag:closeStart])
					out.WriteString("</" + tagRaw + ">")
					i = closeEnd
					continue
				}
			}
			i = afterTag

		case "base", "object", "embed", "applet", "iframe":
			if !selfClosing && (tagLow == "object" || tagLow == "iframe") {
				if _, closeEnd, found := findClosingTag(src, afterTag, tagLow); found {
					i = closeEnd
					continue
				}
			}
			i = afterTag

		case "meta":
			hasHTTPEquiv := false
			for _, a := range attrs {
				if strings.EqualFold(a.name, "http-equiv") {
					hasHTTPEquiv = true
					break
				}
			}
			if !hasHTTPEquiv {
				writeSanitizedTag(&out, tagRaw, attrs, selfClosing, prefix)
			}
			i = afterTag

		default:
			writeSanitizedTag(&out, tagRaw, attrs, selfClosing, prefix)
			i = afterTag
		}
	}
	return out.String()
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
