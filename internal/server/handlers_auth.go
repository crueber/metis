package server

import (
	"context"
	"encoding/json"
	"fmt"
	"math"
	"net"
	"net/http"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
)

func (s *Server) handleLoginGet(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	next := sanitizeNext(r.URL.Query().Get("next"))
	if ok && p.Kind == auth.PrincipalUser {
		dest := "/"
		if next != "" {
			dest = next
		}
		// #nosec G710 -- dest is sanitizeNext output: same-origin path only, no scheme or host
		http.Redirect(w, r, dest, http.StatusSeeOther)
		return
	}

	errMsg := ""
	switch strings.TrimSpace(r.URL.Query().Get("error")) {
	case "access_denied":
		errMsg = "Your account does not belong to an authorized Metis group."
	case "oidc_unconfigured":
		errMsg = "OIDC authentication is not configured on this server."
	case "oidc_error":
		errMsg = "Unable to complete OIDC sign-in. Please try again."
	case "deactivated":
		errMsg = "This account has been deactivated."
	case "email_unverified":
		errMsg = "Your OIDC account email must be verified before signing in."
	case "oidc_identity_conflict":
		errMsg = "An account with this email is linked to a different sign-in provider. Contact your workspace administrator to update your account mapping."
	}

	notice := ""
	if r.URL.Query().Get("logged_out") == "1" {
		notice = "You have been signed out."
	}

	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "login", map[string]any{
		"CSRFToken": csrfTok,
		"Next":      next,
		"Error":     errMsg,
		"Notice":    notice,
	})
}

func (s *Server) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	if p.IsBearer {
		rawAuth := strings.TrimSpace(r.Header.Get("Authorization"))
		if len(rawAuth) > 7 && strings.EqualFold(rawAuth[:7], "Bearer ") {
			rawTok := strings.TrimSpace(rawAuth[7:])
			if rec, err := s.deps.Store.GetOAuthTokenByAccessHash(r.Context(), auth.HashToken(rawTok), s.nowFn().UTC()); err == nil {
				_ = s.deps.Store.RevokeOAuthToken(r.Context(), rec.ID, s.nowFn().UTC())
			}
		}
		w.Header().Set("Cache-Control", "no-store")
		s.recordAudit(r.Context(), r, p.UserID, "user", "logout", "oauth_token", "", "allow", p.WorkspaceID, nil)
		w.WriteHeader(http.StatusNoContent)
		return
	}
	if tok := readCookieAny(r, auth.SessionCookieName, "metis_session"); tok != "" {
		_ = s.deps.Auth.Logout(r.Context(), tok)
	}
	if s.hub != nil && p.SessionID != "" {
		s.hub.RevokeSession(p.SessionID, "logged out")
	}

	s.deps.Auth.ClearSessionCookies(w, r)
	w.Header().Set("Clear-Site-Data", `"cache", "cookies", "storage"`)
	w.Header().Set("Cache-Control", "no-store")
	s.recordAudit(r.Context(), r, p.UserID, "user", "logout", "session", p.SessionID, "allow", p.WorkspaceID, nil)

	http.Redirect(w, r, "/login?logged_out=1", http.StatusSeeOther)
}

func (s *Server) enqueueOrSendEmail(ctx context.Context, payload jobs.EmailJobPayload) error {
	if s.deps.Jobs != nil && s.deps.Store != nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = s.deps.Store.EnqueueJob(ctx, nil, jobs.KindSendEmail, string(raw), s.nowFn().UTC(), 5)
		return err
	}
	if s.deps.Store != nil && s.deps.Mailer == nil {
		raw, err := json.Marshal(payload)
		if err != nil {
			return err
		}
		_, err = s.deps.Store.EnqueueJob(ctx, nil, jobs.KindSendEmail, string(raw), s.nowFn().UTC(), 5)
		return err
	}
	if s.deps.Mailer == nil {
		return nil
	}

	var msg mailer.Message
	switch payload.Template {
	case "verification":
		msg = mailer.BuildVerificationEmail(payload.To, payload.DisplayName, payload.URL)
	case "password_reset":
		msg = mailer.BuildPasswordResetEmail(payload.To, payload.DisplayName, payload.URL)
	case "invite":
		msg = mailer.BuildInviteEmail(payload.To, payload.InviterName, payload.WorkspaceName, payload.URL)
	default:
		msg = mailer.Message{
			To:       payload.To,
			Subject:  payload.Subject,
			TextBody: payload.TextBody,
			HTMLBody: payload.HTMLBody,
		}
	}
	return s.deps.Mailer.Send(ctx, msg)
}

func readCookieAny(r *http.Request, names ...string) string {
	for _, name := range names {
		if c, err := r.Cookie(name); err == nil && c.Value != "" {
			return c.Value
		}
	}
	return ""
}

func (s *Server) ensureCSRFCookie(w http.ResponseWriter, r *http.Request, sessionID string) string {
	if existing := readCookieAny(r, auth.CSRFCookieName, "metis_csrf"); existing != "" {
		if auth.VerifyCSRFTokenBinding(s.secretKey, sessionID, existing) {
			return existing
		}
	}
	tok, err := auth.GenerateCSRFToken(s.secretKey, sessionID)
	if err != nil {
		return ""
	}
	maxAge := int(s.deps.Config.SessionAbsolute.Seconds())
	if maxAge <= 0 {
		maxAge = int(auth.SessionAbsoluteTTL.Seconds())
	}
	http.SetCookie(w, auth.BuildCSRFCookie(r, tok, maxAge, s.deps.Config.BaseURL, s.deps.Config.Dev))
	return tok
}

// VerifyStandaloneCSRFToken verifies an HMAC-bound desktop bridge CSRF token generated
// for the standalone local owner (zero cookie dependency over wails://).
func (s *Server) VerifyStandaloneCSRFToken(userID, token string) bool {
	if s == nil || userID == "" || strings.TrimSpace(token) == "" {
		return false
	}
	return auth.VerifyCSRFTokenBinding(s.secretKey, userID, strings.TrimSpace(token))
}

func (s *Server) requireCSRF(w http.ResponseWriter, r *http.Request) bool {
	p, ok := auth.PrincipalFromContext(r.Context())
	if ok && (p.IsStandalone || p.IsBearer) {
		return true
	}
	if err := auth.ValidateCSRF(r, s.secretKey, p.SessionID, s.effectiveBaseURL(r)); err != nil {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": "csrf"})
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "CSRF validation failed.", false)
		return false
	}
	return true
}

func (s *Server) isTrustedProxyPeer(r *http.Request) bool {
	if !s.deps.Config.TrustProxy {
		return false
	}
	peerHost := r.RemoteAddr
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		peerHost = host
	}
	peerIP, err := netip.ParseAddr(strings.TrimSpace(peerHost))
	if err != nil {
		return false
	}
	peerIP = peerIP.Unmap()

	rawCIDRs := strings.TrimSpace(s.deps.Config.TrustedProxyCIDRs)
	if rawCIDRs == "" {
		rawCIDRs = "127.0.0.1/32,::1/128,10.0.0.0/8,172.16.0.0/12,192.168.0.0/16"
	}
	for _, part := range strings.Split(rawCIDRs, ",") {
		part = strings.TrimSpace(part)
		if part == "" {
			continue
		}
		if pfx, perr := netip.ParsePrefix(part); perr == nil && pfx.Contains(peerIP) {
			return true
		}
		if addr, aerr := netip.ParseAddr(part); aerr == nil && addr.Unmap() == peerIP {
			return true
		}
	}
	return false
}

func (s *Server) effectiveBaseURL(r *http.Request) string {
	if s.deps.Config.BaseURL != "" {
		return strings.TrimRight(s.deps.Config.BaseURL, "/")
	}
	scheme := "http"
	if r.TLS != nil || (s.isTrustedProxyPeer(r) && strings.EqualFold(r.Header.Get("X-Forwarded-Proto"), "https")) {
		scheme = "https"
	}
	host := r.Host
	if host == "" {
		host = "localhost"
	}
	return scheme + "://" + host
}

func (s *Server) clientIP(r *http.Request) string {
	if s.isTrustedProxyPeer(r) {
		if xff := r.Header.Get("X-Forwarded-For"); xff != "" {
			first := strings.TrimSpace(strings.SplitN(xff, ",", 2)[0])
			if addr, err := netip.ParseAddr(first); err == nil {
				return addr.Unmap().String()
			}
		}
		if xri := strings.TrimSpace(r.Header.Get("X-Real-Ip")); xri != "" {
			if addr, err := netip.ParseAddr(xri); err == nil {
				return addr.Unmap().String()
			}
		}
	}
	if host, _, err := net.SplitHostPort(r.RemoteAddr); err == nil && host != "" {
		return host
	}
	if r.RemoteAddr != "" {
		return r.RemoteAddr
	}
	return "127.0.0.1"
}

func (s *Server) writeRateLimited(w http.ResponseWriter, r *http.Request, retryAfter time.Duration, screen string, data map[string]any) {
	secs := int(math.Ceil(retryAfter.Seconds()))
	if secs < 1 {
		secs = 1
	}
	w.Header().Set("Retry-After", strconv.Itoa(secs))
	if wantsJSON(r) {
		writeProblem(w, r, http.StatusTooManyRequests, "rate_limited", "Too Many Requests", "Rate limit exceeded.", true, nil)
		return
	}
	s.renderHTML(w, http.StatusTooManyRequests, screen, data)
}

func isPartialRequest(r *http.Request) bool {
	return r != nil && r.Header.Get("X-Metis-Partial") == "1"
}

func (s *Server) renderHTML(w http.ResponseWriter, status int, screen string, data any) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.deps.View.Render(w, status, screen, data); err != nil {
		s.logger.Error("template render error", "screen", screen, "error", err)
	}
}

func (s *Server) renderScreenHTML(w http.ResponseWriter, r *http.Request, status int, screen string, data any) {
	w.Header().Add("Vary", "X-Metis-Partial")
	w.Header().Set("Cache-Control", "no-store")
	var err error
	if isPartialRequest(r) {
		err = s.deps.View.RenderPartial(w, status, screen, data)
	} else {
		err = s.deps.View.Render(w, status, screen, data)
	}
	if err != nil {
		s.logger.Error("template render error", "screen", screen, "partial", isPartialRequest(r), "error", err)
	}
}

func (s *Server) renderErrorPage(w http.ResponseWriter, status int, title, msg string) {
	w.Header().Set("Cache-Control", "no-store")
	_ = s.deps.View.Render(w, status, "error", map[string]any{
		"Status":  fmt.Sprintf("%d", status),
		"Title":   title,
		"Message": msg,
	})
}

func (s *Server) writeErrorResponse(w http.ResponseWriter, r *http.Request, status int, code, title, detail string, retryable bool) {
	if wantsJSON(r) {
		writeProblem(w, r, status, code, title, detail, retryable, nil)
		return
	}
	s.renderErrorPage(w, status, title, detail)
}

func (s *Server) recordAudit(ctx context.Context, r *http.Request, actorID, actorKind, action, targetType, targetID, outcome, wsID string, meta map[string]any) {
	if s.deps.Audit == nil {
		return
	}
	if _, err := s.deps.Audit.Record(ctx, nil, audit.EventInput{
		WorkspaceID: wsID,
		ActorID:     actorID,
		ActorKind:   actorKind,
		Action:      action,
		TargetType:  targetType,
		TargetID:    targetID,
		Outcome:     outcome,
		RequestID:   RequestIDFromContext(ctx),
		Metadata:    meta,
		IP:          s.clientIP(r),
		UserAgent:   r.UserAgent(),
	}); err != nil {
		s.logger.Warn("audit record write failed", "action", action, "error", err)
	}
}

func sanitizeNext(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if strings.ContainsAny(raw, "\r\n\x00") {
		return ""
	}
	if !strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "//") || strings.HasPrefix(raw, "/\\") {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme != "" || u.Host != "" {
		return ""
	}
	return u.RequestURI()
}

func isValidEmailBasic(email string) bool {
	if len(email) < 3 || len(email) > 320 || strings.ContainsAny(email, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(email, '@')
	if at <= 0 || at >= len(email)-1 {
		return false
	}
	domain := email[at+1:]
	return strings.Contains(domain, ".") && !strings.HasPrefix(domain, ".") && !strings.HasSuffix(domain, ".")
}
