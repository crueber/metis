package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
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
	"git.packden.us/crueber/metis/internal/store"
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

	notice := ""
	switch {
	case r.URL.Query().Get("verify") == "sent":
		notice = "verify_sent"
	case r.URL.Query().Get("verify") == "resent":
		notice = "verify_resent"
	case r.URL.Query().Get("reset") == "sent":
		notice = "reset_sent"
	case r.URL.Query().Get("reset") == "done" || r.URL.Query().Get("reset") == "success":
		notice = "reset_success"
	}

	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "login", map[string]any{
		"CSRFToken": csrfTok,
		"Next":      next,
		"Notice":    notice,
	})
}

func (s *Server) handleLoginPost(w http.ResponseWriter, r *http.Request) {
	ip := s.clientIP(r)
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyLogin, ip); !allowed {
		s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "rate_limited"})
		s.writeRateLimited(w, r, retryAfter, "login", map[string]any{
			"CSRFToken": s.ensureCSRFCookie(w, r, ""),
			"Error":     "Too many login attempts. Please wait and try again.",
		})
		return
	}

	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	email := strings.TrimSpace(r.FormValue("email"))
	password := r.FormValue("password")
	next := sanitizeNext(r.FormValue("next"))

	existingTok := readCookieAny(r, auth.SessionCookieName, "metis_session")

	rawToken, sess, user, err := s.deps.Auth.Authenticate(r.Context(), email, password, existingTok, r.UserAgent(), ip)
	if err != nil {
		csrfTok := s.ensureCSRFCookie(w, r, "")
		switch {
		case errors.Is(err, auth.ErrAccountLocked):
			s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "locked"})
			s.recordAudit(r.Context(), r, "", "anonymous", "login_failure", "user", "", "deny", "", map[string]any{"reason": "account_locked"})
			if _, retry := s.deps.Auth.Limiter().IsAccountLocked(email); retry > 0 {
				w.Header().Set("Retry-After", strconv.Itoa(int(math.Ceil(retry.Seconds()))))
			}
			s.renderHTML(w, http.StatusLocked, "login", map[string]any{
				"CSRFToken": csrfTok,
				"Email":     email,
				"Next":      next,
				"Error":     "Account temporarily locked due to repeated failed attempts. Please try again later.",
			})
		case errors.Is(err, auth.ErrInvalidCredentials), errors.Is(err, auth.ErrUserDeactivated):
			s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "failure"})
			s.recordAudit(r.Context(), r, "", "anonymous", "login_failure", "user", "", "deny", "", map[string]any{"reason": "invalid_credentials"})
			s.renderHTML(w, http.StatusUnauthorized, "login", map[string]any{
				"CSRFToken": csrfTok,
				"Email":     email,
				"Next":      next,
				"Error":     "Invalid email or password.",
			})
		default:
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to sign in right now.", true)
		}
		return
	}

	if err := s.deps.Auth.SetSessionCookies(w, r, rawToken, sess.ID); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Failed to establish session.", true)
		return
	}

	var wsID string
	if sess.ActiveWorkspaceID != nil {
		wsID = *sess.ActiveWorkspaceID
	}
	s.metrics.IncCounterWithLabels("metis_auth_login_total", metrics.Labels{"outcome": "success"})
	s.recordAudit(r.Context(), r, user.ID, "user", "login_success", "session", sess.ID, "allow", wsID, nil)

	dest := "/"
	if next != "" {
		dest = next
	}
	w.Header().Set("Cache-Control", "no-store")
	// #nosec G710 -- dest is sanitizeNext output: same-origin path only, no scheme or host
	http.Redirect(w, r, dest, http.StatusSeeOther)
}

func (s *Server) handleLogoutPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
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

	http.Redirect(w, r, "/login", http.StatusSeeOther)
}

func (s *Server) handleSignupGet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "signup", map[string]any{
		"CSRFToken": csrfTok,
		"Next":      sanitizeNext(r.URL.Query().Get("next")),
	})
}

func (s *Server) handleSignupPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicySignup, "signup:"+s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "signup", map[string]any{
			"CSRFToken": s.ensureCSRFCookie(w, r, ""),
			"Error":     "Too many signup attempts. Please try again later.",
		})
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)

	name := strings.TrimSpace(r.FormValue("name"))
	email := strings.TrimSpace(strings.ToLower(r.FormValue("email")))
	password := r.FormValue("password")
	next := sanitizeNext(r.FormValue("next"))

	if name == "" || !isValidEmailBasic(email) {
		s.renderHTML(w, http.StatusUnprocessableEntity, "signup", map[string]any{
			"CSRFToken": csrfTok,
			"Name":      name,
			"Email":     email,
			"Next":      next,
			"Error":     "Please provide a valid display name and email address.",
		})
		return
	}

	passHash, err := auth.HashPassword(r.Context(), password)
	if err != nil {
		status := auth.TokenErrorHTTPStatus(err)
		if status == http.StatusBadRequest {
			status = http.StatusUnprocessableEntity
		}
		s.renderHTML(w, status, "signup", map[string]any{
			"CSRFToken": csrfTok,
			"Name":      name,
			"Email":     email,
			"Next":      next,
			"Error":     err.Error(),
		})
		return
	}

	user, err := s.deps.Store.CreateUser(r.Context(), email, passHash, name, false)
	if err != nil {
		if isUniqueConstraintError(err) {
			s.renderHTML(w, http.StatusConflict, "signup", map[string]any{
				"CSRFToken": csrfTok,
				"Name":      name,
				"Email":     email,
				"Next":      next,
				"Error":     "An account with that email address already exists.",
			})
			return
		}
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create account.", true)
		return
	}

	verifyTok, err := s.deps.Auth.CreateEmailVerificationToken(r.Context(), user.ID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create verification token.", true)
		return
	}

	verifyURL := s.effectiveBaseURL(r) + "/verify-email?token=" + url.QueryEscape(verifyTok)
	if next != "" {
		verifyURL += "&next=" + url.QueryEscape(next)
	}
	if err := s.enqueueOrSendEmail(r.Context(), jobs.EmailJobPayload{
		Template:    "verification",
		To:          user.Email,
		DisplayName: user.DisplayName,
		URL:         verifyURL,
	}); err != nil {
		s.logger.Error("failed to enqueue/send verification email", "request_id", RequestIDFromContext(r.Context()), "error", err)
	}

	s.recordAudit(r.Context(), r, user.ID, "user", "signup", "user", user.ID, "allow", "", nil)
	w.Header().Set("Cache-Control", "no-store")
	redir := "/login?verify=sent"
	if next != "" {
		redir += "&next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, redir, http.StatusSeeOther)
}

func (s *Server) handleVerifyEmailGet(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	next := sanitizeNext(r.URL.Query().Get("next"))
	csrfTok := s.ensureCSRFCookie(w, r, "")
	userID, err := s.deps.Auth.VerifyEmail(r.Context(), token)
	if err != nil {
		status := auth.TokenErrorHTTPStatus(err)
		templateStatus := "invalid"
		if status == http.StatusGone {
			templateStatus = "expired"
		}
		s.renderHTML(w, status, "verify_email", map[string]any{
			"Status":    templateStatus,
			"Next":      next,
			"CSRFToken": csrfTok,
		})
		return
	}

	s.recordAudit(r.Context(), r, userID, "user", "email_verified", "user", userID, "allow", "", nil)
	s.renderHTML(w, http.StatusOK, "verify_email", map[string]any{
		"Status":    "success",
		"Next":      next,
		"CSRFToken": csrfTok,
	})
}

func (s *Server) handleVerifyEmailResendPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	email := strings.TrimSpace(strings.ToLower(r.FormValue("email")))
	next := sanitizeNext(r.FormValue("next"))
	ip := s.clientIP(r)
	rateKey := auth.HashToken("verify_resend|" + email + "|" + ip)
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyReset, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "login", map[string]any{
			"CSRFToken": s.ensureCSRFCookie(w, r, ""),
			"Email":     email,
			"Next":      next,
			"Error":     "Too many verification requests. Please try again later.",
		})
		return
	}

	if email != "" && isValidEmailBasic(email) {
		user, err := s.deps.Store.GetUserByEmail(r.Context(), email)
		if err == nil && user.DeactivatedAt == nil && user.EmailVerifiedAt == nil {
			if verifyTok, tokErr := s.deps.Auth.CreateEmailVerificationToken(r.Context(), user.ID); tokErr == nil {
				verifyURL := s.effectiveBaseURL(r) + "/verify-email?token=" + url.QueryEscape(verifyTok)
				if next != "" {
					verifyURL += "&next=" + url.QueryEscape(next)
				}
				if mailErr := s.enqueueOrSendEmail(r.Context(), jobs.EmailJobPayload{
					Template:    "verification",
					To:          user.Email,
					DisplayName: user.DisplayName,
					URL:         verifyURL,
				}); mailErr != nil {
					s.logger.Error("failed to enqueue/send verification resend email", "request_id", RequestIDFromContext(r.Context()), "error", mailErr)
				}
				s.recordAudit(r.Context(), r, user.ID, "user", "email_verification_resend", "user", user.ID, "allow", "", nil)
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	redir := "/login?verify=resent"
	if next != "" {
		redir += "&next=" + url.QueryEscape(next)
	}
	http.Redirect(w, r, redir, http.StatusSeeOther)
}

func (s *Server) handlePasswordResetGet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "password_reset", map[string]any{
		"CSRFToken": csrfTok,
	})
}

func (s *Server) handlePasswordResetPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}

	if !s.requireCSRF(w, r) {
		return
	}

	email := strings.TrimSpace(strings.ToLower(r.FormValue("email")))
	ip := s.clientIP(r)
	rateKey := auth.HashToken(email + "|" + ip)
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyReset, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "password_reset", map[string]any{
			"CSRFToken": s.ensureCSRFCookie(w, r, ""),
			"Email":     email,
			"Error":     "Too many password reset requests. Please try again later.",
		})
		return
	}

	if email != "" {
		user, err := s.deps.Store.GetUserByEmail(r.Context(), email)
		if err == nil && user.DeactivatedAt == nil {
			tok, tokErr := s.deps.Auth.CreatePasswordResetToken(r.Context(), user.ID)
			if tokErr == nil {
				resetURL := s.effectiveBaseURL(r) + "/password-reset/confirm?token=" + url.QueryEscape(tok)
				if mailErr := s.enqueueOrSendEmail(r.Context(), jobs.EmailJobPayload{
					Template:    "password_reset",
					To:          user.Email,
					DisplayName: user.DisplayName,
					URL:         resetURL,
				}); mailErr != nil {
					s.logger.Error("failed to enqueue/send password reset email", "request_id", RequestIDFromContext(r.Context()), "error", mailErr)
				}
				s.recordAudit(r.Context(), r, user.ID, "user", "password_reset_requested", "user", user.ID, "allow", "", nil)
			}
		} else if err != nil && !errors.Is(err, sql.ErrNoRows) && !errors.Is(err, store.ErrNotFound) {
			s.logger.Error("password reset user lookup failed", "request_id", RequestIDFromContext(r.Context()), "error", err)
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/login?reset=sent", http.StatusSeeOther)
}

func (s *Server) handlePasswordResetConfirmGet(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.URL.Query().Get("token"))
	if token == "" {
		s.renderErrorPage(w, http.StatusBadRequest, "Invalid Link", "Missing password reset token.")
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	s.renderHTML(w, http.StatusOK, "password_reset_confirm", map[string]any{
		"CSRFToken": csrfTok,
		"Token":     token,
	})
}

func (s *Server) handlePasswordResetConfirmPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	token := strings.TrimSpace(r.FormValue("token"))
	newPassword := r.FormValue("password")

	userID, err := s.deps.Auth.CompletePasswordReset(r.Context(), token, newPassword)
	if err != nil {
		status := auth.TokenErrorHTTPStatus(err)
		msg := err.Error()
		switch {
		case errors.Is(err, auth.ErrTokenExpired):
			msg = "This password reset link has expired. Please request a new one."
		case errors.Is(err, auth.ErrTokenUsed):
			msg = "This password reset link has already been used. Please request a new one."
		case errors.Is(err, auth.ErrTokenNotFound):
			msg = "Invalid password reset link."
		}
		s.renderHTML(w, status, "password_reset_confirm", map[string]any{
			"CSRFToken": csrfTok,
			"Token":     token,
			"Error":     msg,
		})
		return
	}

	if s.hub != nil && userID != "" {
		s.hub.RevokeUser(userID, "password reset")
	}
	s.recordAudit(r.Context(), r, userID, "user", "password_reset_completed", "user", userID, "allow", "", nil)
	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, "/login?reset=done", http.StatusSeeOther)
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
	if ok && p.IsStandalone {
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

func (s *Server) renderHTML(w http.ResponseWriter, status int, screen string, data any) {
	w.Header().Set("Cache-Control", "no-store")
	if err := s.deps.View.Render(w, status, screen, data); err != nil {
		s.logger.Error("template render error", "screen", screen, "error", err)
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

func isUniqueConstraintError(err error) bool {
	if err == nil {
		return false
	}
	msg := strings.ToLower(err.Error())
	return strings.Contains(msg, "unique constraint") || strings.Contains(msg, "constraint failed")
}
