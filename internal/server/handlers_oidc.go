package server

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	oidcCookieName    = "__Host-metis_oidc"
	oidcDevCookieName = "metis_oidc"
	oidcStateTTL      = 10 * time.Minute
)

type oidcStatePayload struct {
	State    string `json:"s"`
	Nonce    string `json:"n"`
	Verifier string `json:"v"`
	Next     string `json:"nxt,omitempty"`
	ExpUnix  int64  `json:"exp"`
}

func (s *Server) getOIDCProvider(ctx context.Context) (*oidc.Provider, error) {
	s.oidcMu.Lock()
	defer s.oidcMu.Unlock()
	if s.oidcProv != nil {
		return s.oidcProv, nil
	}
	cfg := s.deps.Config
	if strings.TrimSpace(cfg.OIDCIssuer) == "" || strings.TrimSpace(cfg.OIDCClientID) == "" {
		return nil, oidc.ErrInvalidConfig
	}
	base := strings.TrimRight(cfg.BaseURL, "/")
	if base == "" {
		base = "http://" + cfg.Addr
	}
	prov, err := oidc.NewProvider(ctx, oidc.Config{
		Issuer:       cfg.OIDCIssuer,
		ClientID:     cfg.OIDCClientID,
		ClientSecret: cfg.OIDCClientSecret,
		RedirectURL:  base + "/auth/oidc/callback",
		Scopes:       strings.Fields(cfg.OIDCScopes),
		GroupsClaim:  cfg.OIDCGroupsClaim,
		AdminGroup:   cfg.OIDCGroupAdmin,
		UserGroup:    cfg.OIDCGroupUser,
		GuestGroup:   cfg.OIDCGroupGuest,
	})
	if err != nil {
		return nil, err
	}
	s.oidcProv = prov
	return prov, nil
}

func (s *Server) handleOIDCLogin(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyLogin, ip); !allowed {
		s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "rate_limited"})
		s.writeRateLimited(w, r, retryAfter, "login", map[string]any{
			"Error": "Too many sign-in attempts. Please wait and try again.",
		})
		return
	}

	prov, err := s.getOIDCProvider(r.Context())
	if err != nil {
		s.logger.Warn("oidc provider unavailable", "error", err)
		http.Redirect(w, r, "/login?error=oidc_unconfigured", http.StatusSeeOther)
		return
	}

	state, err := oidc.RandomToken()
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to start OIDC login.", true)
		return
	}
	nonce, err := oidc.RandomToken()
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to start OIDC login.", true)
		return
	}
	verifier, challenge, err := oidc.GeneratePKCE()
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to start OIDC login.", true)
		return
	}

	payload := oidcStatePayload{
		State:    state,
		Nonce:    nonce,
		Verifier: verifier,
		Next:     sanitizeNext(r.URL.Query().Get("next")),
		ExpUnix:  s.nowFn().UTC().Add(oidcStateTTL).Unix(),
	}
	cookieVal, err := s.sealOIDCState(payload)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to seal OIDC state.", true)
		return
	}

	s.setOIDCStateCookie(w, r, cookieVal)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, prov.AuthCodeURL(state, nonce, challenge), http.StatusFound)
}

func (s *Server) handleOIDCCallback(w http.ResponseWriter, r *http.Request) {
	s.clearOIDCStateCookie(w, r)

	if errParam := strings.TrimSpace(r.URL.Query().Get("error")); errParam != "" {
		s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_denied", "user", "", "deny", "", map[string]any{"idp_error": errParam})
		http.Redirect(w, r, "/login?error=access_denied", http.StatusSeeOther)
		return
	}

	code := strings.TrimSpace(r.URL.Query().Get("code"))
	gotState := strings.TrimSpace(r.URL.Query().Get("state"))
	if code == "" || gotState == "" {
		http.Redirect(w, r, "/login?error=oidc_error", http.StatusSeeOther)
		return
	}

	stPayload, ok := s.openOIDCStateCookie(r)
	if !ok || !hmac.Equal([]byte(gotState), []byte(stPayload.State)) {
		s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_failure", "user", "", "deny", "", map[string]any{"reason": "invalid_state"})
		http.Redirect(w, r, "/login?error=oidc_error", http.StatusSeeOther)
		return
	}

	prov, err := s.getOIDCProvider(r.Context())
	if err != nil {
		http.Redirect(w, r, "/login?error=oidc_unconfigured", http.StatusSeeOther)
		return
	}

	ident, err := prov.ExchangeAndVerify(r.Context(), code, stPayload.Verifier, stPayload.Nonce)
	if err != nil {
		if errors.Is(err, oidc.ErrNoMetisGroup) {
			s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "denied"})
			s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_denied", "user", "", "deny", "", map[string]any{"reason": "no_metis_group"})
			http.Redirect(w, r, "/login?error=access_denied", http.StatusSeeOther)
			return
		}
		s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "failure"})
		s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_failure", "user", "", "deny", "", map[string]any{"error": err.Error()})
		http.Redirect(w, r, "/login?error=oidc_error", http.StatusSeeOther)
		return
	}

	if strings.TrimSpace(ident.Email) != "" && !ident.EmailVerified {
		s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "denied"})
		s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_denied", "user", "", "deny", "", map[string]any{"reason": "email_unverified"})
		http.Redirect(w, r, "/login?error=email_unverified", http.StatusSeeOther)
		return
	}

	user, err := s.deps.Store.UpsertOIDCUser(r.Context(), store.UpsertOIDCUserInput{
		Issuer:        ident.Issuer,
		Subject:       ident.Subject,
		Email:         ident.Email,
		EmailVerified: ident.EmailVerified,
		DisplayName:   ident.Name,
		Tier:          ident.Tier,
	})
	if err != nil {
		if errors.Is(err, store.ErrOIDCIdentityConflict) {
			s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "denied"})
			s.recordAudit(r.Context(), r, "", "anonymous", "oidc_login_denied", "user", "", "deny", "", map[string]any{"reason": "oidc_identity_conflict"})
			http.Redirect(w, r, "/login?error=oidc_identity_conflict", http.StatusSeeOther)
			return
		}
		s.logger.Error("oidc callback upsert user failed", "request_id", RequestIDFromContext(r.Context()), "error", err)
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to provision user account.", true)
		return
	}
	if user.DeactivatedAt != nil {
		s.recordAudit(r.Context(), r, user.ID, "user", "oidc_login_denied", "user", user.ID, "deny", "", map[string]any{"reason": "deactivated"})
		http.Redirect(w, r, "/login?error=deactivated", http.StatusSeeOther)
		return
	}

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), user.ID)
	if err != nil {
		s.logger.Error("oidc callback list workspaces failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "error", err)
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to inspect workspaces.", true)
		return
	}

	// Provision default private workspace for metis_admin and metis_user only;
	// metis_guest never receives a personal/private workspace.
	if ident.Tier == oidc.TierAdmin || ident.Tier == oidc.TierUser {
		hasPrivate := false
		for _, ws := range workspaces {
			if ws.Kind == "private" || ws.Kind == "local" {
				hasPrivate = true
				break
			}
		}
		if !hasPrivate {
			ws, err := s.createUniquePrivateWorkspace(r.Context(), user.ID)
			if err != nil {
				s.logger.Error("oidc callback provision private workspace failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "error", err)
				s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to provision private workspace.", true)
				return
			}
			workspaces = append(workspaces, ws)
		}
	}

	var activeWS *string
	var activeWSID string
	if len(workspaces) > 0 {
		id := workspaces[0].ID
		activeWS = &id
		activeWSID = id
	}

	if existingTok := readCookieAny(r, auth.SessionCookieName, "metis_session"); existingTok != "" {
		if oldSess, _, valErr := s.deps.Auth.ValidateSession(r.Context(), existingTok); valErr == nil {
			_ = s.deps.Store.RevokeSession(r.Context(), oldSess.ID, s.nowFn().UTC())
		}
	}
	rawToken, sess, err := s.deps.Auth.CreateSession(r.Context(), user, activeWS, r.UserAgent(), s.clientIP(r))
	if err != nil {
		s.logger.Error("oidc callback create session failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "error", err)
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to establish session.", true)
		return
	}
	if err := s.deps.Auth.SetSessionCookies(w, r, rawToken, sess.ID); err != nil {
		s.logger.Error("oidc callback set session cookies failed", "request_id", RequestIDFromContext(r.Context()), "user_id", user.ID, "error", err)
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to store session cookies.", true)
		return
	}

	s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "success"})
	s.recordAudit(r.Context(), r, user.ID, "user", "oidc_login_success", "session", sess.ID, "allow", activeWSID, map[string]any{"tier": ident.Tier})

	dest := "/"
	if stPayload.Next != "" {
		dest = stPayload.Next
	}
	w.Header().Set("Cache-Control", "no-store")
	// #nosec G710 -- dest is sanitizeNext output: same-origin path only
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) createUniquePrivateWorkspace(ctx context.Context, userID string) (store.Workspace, error) {
	short := strings.ReplaceAll(userID, "-", "")
	if len(short) > 8 {
		short = short[:8]
	}
	slug := "personal-" + strings.ToLower(short)
	ws, err := s.deps.Store.CreateWorkspaceWithKind(ctx, slug, "Personal", userID, "private")
	for attempt := 0; errors.Is(err, store.ErrConflict) && attempt < 8; attempt++ {
		uid := strings.ReplaceAll(strings.ToLower(ids.New()), "-", "")
		if len(uid) > 12 {
			uid = uid[len(uid)-12:]
		}
		ws, err = s.deps.Store.CreateWorkspaceWithKind(ctx, "personal-"+uid, "Personal", userID, "private")
	}
	return ws, err
}

func (s *Server) sealOIDCState(p oidcStatePayload) (string, error) {
	raw, err := json.Marshal(p)
	if err != nil {
		return "", err
	}
	enc := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secretKey)
	mac.Write([]byte("oidc:" + enc))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return enc + "." + sig, nil
}

func (s *Server) openOIDCStateCookie(r *http.Request) (oidcStatePayload, bool) {
	raw := readCookieAny(r, oidcCookieName, oidcDevCookieName)
	parts := strings.SplitN(raw, ".", 2)
	if len(parts) != 2 {
		return oidcStatePayload{}, false
	}
	sig, err := base64.RawURLEncoding.DecodeString(parts[1])
	if err != nil {
		return oidcStatePayload{}, false
	}
	mac := hmac.New(sha256.New, s.secretKey)
	mac.Write([]byte("oidc:" + parts[0]))
	if !hmac.Equal(sig, mac.Sum(nil)) {
		return oidcStatePayload{}, false
	}
	jsonBytes, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return oidcStatePayload{}, false
	}
	var p oidcStatePayload
	if err := json.Unmarshal(jsonBytes, &p); err != nil {
		return oidcStatePayload{}, false
	}
	if p.State == "" || p.Nonce == "" || p.Verifier == "" || s.nowFn().UTC().Unix() > p.ExpUnix {
		return oidcStatePayload{}, false
	}
	return p, true
}

func (s *Server) oidcCookieNameForRequest(r *http.Request) (string, bool) {
	secure := auth.ShouldUseSecureCookie(r, s.deps.Config.BaseURL, s.deps.Config.Dev)
	if secure {
		return oidcCookieName, true
	}
	return oidcDevCookieName, false
}

func (s *Server) setOIDCStateCookie(w http.ResponseWriter, r *http.Request, val string) {
	name, secure := s.oidcCookieNameForRequest(r)
	// #nosec G124 -- Secure computed per request; HttpOnly and SameSite=Lax set explicitly
	http.SetCookie(w, &http.Cookie{
		Name:     name,
		Value:    val,
		Path:     "/",
		MaxAge:   int(oidcStateTTL.Seconds()),
		Secure:   secure,
		HttpOnly: true,
		SameSite: http.SameSiteLaxMode,
	})
}

func (s *Server) clearOIDCStateCookie(w http.ResponseWriter, r *http.Request) {
	name, secure := s.oidcCookieNameForRequest(r)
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

func oidcRedirectWithNext(next string) string {
	if next == "" {
		return "/auth/oidc/login"
	}
	return "/auth/oidc/login?next=" + url.QueryEscape(next)
}
