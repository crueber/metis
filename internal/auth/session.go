package auth

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"net/http"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

const (
	SessionAbsoluteTTL          = 30 * 24 * time.Hour // 30 days
	SessionIdleTTL              = 7 * 24 * time.Hour  // 7 days
	DefaultSessionTouchInterval = 5 * time.Minute     // throttle session.last_seen_at writes
	TokenTTL                    = 30 * time.Minute    // verification & password reset tokens
	RandomTokenBytes            = 32
)

var (
	ErrInvalidCredentials     = errors.New("invalid email or password")
	ErrAccountLocked          = errors.New("account temporarily locked due to repeated failures")
	ErrSessionInvalid         = errors.New("session is invalid or revoked")
	ErrSessionExpired         = errors.New("session has expired")
	ErrSessionVersionMismatch = errors.New("session version mismatch")
	ErrUserDeactivated        = errors.New("user account is deactivated")
	ErrTokenExpired           = errors.New("token has expired")
	ErrTokenUsed              = errors.New("token has already been used")
	ErrTokenNotFound          = errors.New("token not found")
)

// Service coordinates password auth, sessions, verification/reset tokens, and rate limits.
type Service struct {
	store         *store.Store
	limiter       *RateLimiter
	secretKey     []byte
	baseURL       string
	dev           bool
	nowFn         func() time.Time
	absoluteTTL   time.Duration
	idleTTL       time.Duration
	touchInterval time.Duration
	tokenTTL      time.Duration
}

// Config configures the auth Service.
type Config struct {
	SecretKey     []byte
	BaseURL       string
	Dev           bool
	Now           func() time.Time
	Limiter       *RateLimiter
	AbsoluteTTL   time.Duration
	IdleTTL       time.Duration
	TouchInterval time.Duration
	TokenTTL      time.Duration
}

// NewService creates an auth Service backed by st.
func NewService(st *store.Store, cfg Config) *Service {
	nowFn := cfg.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	limiter := cfg.Limiter
	if limiter == nil {
		limiter = NewRateLimiter(nowFn)
	}
	absTTL := cfg.AbsoluteTTL
	if absTTL <= 0 {
		absTTL = SessionAbsoluteTTL
	}
	idleTTL := cfg.IdleTTL
	if idleTTL <= 0 {
		idleTTL = SessionIdleTTL
	}
	touchInterval := cfg.TouchInterval
	if touchInterval <= 0 {
		touchInterval = DefaultSessionTouchInterval
	}
	tokTTL := cfg.TokenTTL
	if tokTTL <= 0 {
		tokTTL = TokenTTL
	}
	keyCopy := make([]byte, len(cfg.SecretKey))
	copy(keyCopy, cfg.SecretKey)

	return &Service{
		store:         st,
		limiter:       limiter,
		secretKey:     keyCopy,
		baseURL:       cfg.BaseURL,
		dev:           cfg.Dev,
		nowFn:         nowFn,
		absoluteTTL:   absTTL,
		idleTTL:       idleTTL,
		touchInterval: touchInterval,
		tokenTTL:      tokTTL,
	}
}

// Limiter returns the service's rate limiter.
func (s *Service) Limiter() *RateLimiter {
	return s.limiter
}

// GenerateOpaqueToken generates 32 cryptographically random bytes encoded as base64url
// along with its lowercase hex SHA-256 digest for storage.
func GenerateOpaqueToken() (raw string, hash string, err error) {
	b := make([]byte, RandomTokenBytes)
	if _, err := rand.Read(b); err != nil {
		return "", "", fmt.Errorf("generate random token: %w", err)
	}
	raw = base64.RawURLEncoding.EncodeToString(b)
	return raw, HashToken(raw), nil
}

// HashToken returns the SHA-256 hex digest of a raw token.
func HashToken(raw string) string {
	sum := sha256.Sum256([]byte(raw))
	return hex.EncodeToString(sum[:])
}

// CreateSession issues a new 32-byte random session token, stores its SHA-256 hash,
// and enforces the 10-session cap in store.
func (s *Service) CreateSession(ctx context.Context, user store.User, activeWorkspaceID *string, userAgent, ip string) (rawToken string, sess store.Session, err error) {
	if user.DeactivatedAt != nil {
		return "", store.Session{}, ErrUserDeactivated
	}
	raw, tokenHash, err := GenerateOpaqueToken()
	if err != nil {
		return "", store.Session{}, err
	}
	now := s.nowFn().UTC()
	expiresAt := now.Add(s.absoluteTTL)

	var uaPtr, ipPtr *string
	if userAgent != "" {
		uaPtr = &userAgent
	}
	if ip != "" {
		ipPtr = &ip
	}

	sess, err = s.store.CreateSession(ctx, user.ID, tokenHash, activeWorkspaceID, user.SessionVersion, uaPtr, ipPtr, now, expiresAt)
	if err != nil {
		return "", store.Session{}, err
	}
	return raw, sess, nil
}

// RotateSession revokes oldSessionID and issues a fresh session token (used on login/privilege change).
func (s *Service) RotateSession(ctx context.Context, oldSessionID string) (rawToken string, sess store.Session, err error) {
	raw, tokenHash, err := GenerateOpaqueToken()
	if err != nil {
		return "", store.Session{}, err
	}
	now := s.nowFn().UTC()
	expiresAt := now.Add(s.absoluteTTL)
	sess, err = s.store.RotateSession(ctx, oldSessionID, tokenHash, now, expiresAt)
	if err != nil {
		return "", store.Session{}, err
	}
	return raw, sess, nil
}

// ValidateSession validates rawToken against absolute (30d) & idle (7d) expiry,
// revocation, user deactivation, and app_user.session_version, sliding LastSeenAt when valid.
func (s *Service) ValidateSession(ctx context.Context, rawToken string) (store.Session, store.User, error) {
	if rawToken == "" {
		return store.Session{}, store.User{}, ErrSessionInvalid
	}
	tokenHash := HashToken(rawToken)
	sess, user, err := s.store.GetSessionAndUserByTokenHash(ctx, tokenHash)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
			return store.Session{}, store.User{}, ErrSessionInvalid
		}
		return store.Session{}, store.User{}, err
	}

	now := s.nowFn().UTC()
	if sess.RevokedAt != nil {
		return store.Session{}, store.User{}, ErrSessionInvalid
	}
	if user.DeactivatedAt != nil {
		return store.Session{}, store.User{}, ErrUserDeactivated
	}
	if sess.SessionVersion != user.SessionVersion {
		return store.Session{}, store.User{}, ErrSessionVersionMismatch
	}
	if !now.Before(sess.ExpiresAt) {
		_ = s.store.RevokeSession(ctx, sess.ID, now)
		return store.Session{}, store.User{}, ErrSessionExpired
	}
	if !now.Before(sess.LastSeenAt.Add(s.idleTTL)) {
		_ = s.store.RevokeSession(ctx, sess.ID, now)
		return store.Session{}, store.User{}, ErrSessionExpired
	}

	if now.Sub(sess.LastSeenAt) >= s.touchInterval {
		if err := s.store.TouchSession(ctx, sess.ID, now); err != nil {
			return store.Session{}, store.User{}, err
		}
		sess.LastSeenAt = now
	}
	return sess, user, nil
}

// Authenticate verifies email + password using dummy hash timing equalization for unknown emails,
// checks account lockout, rehashes in-place if argon2id params are below policy,
// rotates an existing session if existingSessionToken is supplied (or creates a new one),
// and returns the new raw session token, session, and user.
func (s *Service) Authenticate(ctx context.Context, email, password, existingSessionToken, userAgent, ip string) (rawToken string, sess store.Session, user store.User, err error) {
	if locked, _ := s.limiter.IsAccountLocked(email); locked {
		_ = DummyVerify(ctx, password)
		return "", store.Session{}, store.User{}, ErrAccountLocked
	}

	u, err := s.store.GetUserByEmail(ctx, email)
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
			_ = DummyVerify(ctx, password)
			return "", store.Session{}, store.User{}, ErrInvalidCredentials
		}
		return "", store.Session{}, store.User{}, err
	}

	if u.DeactivatedAt != nil {
		_ = DummyVerify(ctx, password)
		return "", store.Session{}, store.User{}, ErrUserDeactivated
	}

	matched, needsRehash, err := VerifyPasswordOrDummy(ctx, password, u.PasswordHash)
	if err != nil {
		return "", store.Session{}, store.User{}, err
	}
	if !matched {
		if locked, _ := s.limiter.RecordLoginFailure(email); locked {
			return "", store.Session{}, store.User{}, ErrAccountLocked
		}
		return "", store.Session{}, store.User{}, ErrInvalidCredentials
	}

	s.limiter.ResetAccountFailures(email)

	if needsRehash {
		if newHash, hashErr := hashNormalized(ctx, NormalizeNFKC(password)); hashErr == nil {
			if updateErr := s.store.UpdatePasswordHashInPlace(ctx, u.ID, newHash); updateErr == nil {
				u.PasswordHash = newHash
			}
		}
	}

	if existingSessionToken != "" {
		if oldSess, _, valErr := s.ValidateSession(ctx, existingSessionToken); valErr == nil {
			_ = s.store.RevokeSession(ctx, oldSess.ID, s.nowFn().UTC())
		}
	}

	var activeWS *string
	if workspaces, wsErr := s.store.ListUserWorkspaces(ctx, u.ID); wsErr == nil && len(workspaces) > 0 {
		wsID := workspaces[0].ID
		activeWS = &wsID
	}

	rawToken, sess, err = s.CreateSession(ctx, u, activeWS, userAgent, ip)
	if err != nil {
		return "", store.Session{}, store.User{}, err
	}
	return rawToken, sess, u, nil
}

// Logout revokes the session associated with rawToken.
func (s *Service) Logout(ctx context.Context, rawToken string) error {
	if rawToken == "" {
		return nil
	}
	sess, err := s.store.GetSessionByTokenHash(ctx, HashToken(rawToken))
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) || errors.Is(err, store.ErrNotFound) {
			return nil
		}
		return err
	}
	return s.store.RevokeSession(ctx, sess.ID, s.nowFn().UTC())
}

// CreateEmailVerificationToken mints a 30-min single-use verification token for userID.
func (s *Service) CreateEmailVerificationToken(ctx context.Context, userID string) (string, error) {
	raw, hash, err := GenerateOpaqueToken()
	if err != nil {
		return "", err
	}
	now := s.nowFn().UTC()
	if err := s.store.CreateVerificationToken(ctx, userID, hash, now, now.Add(s.tokenTTL)); err != nil {
		return "", err
	}
	return raw, nil
}

// VerifyEmail consumes a verification token and marks the user's email verified.
func (s *Service) VerifyEmail(ctx context.Context, rawToken string) (string, error) {
	if rawToken == "" {
		return "", ErrTokenNotFound
	}
	now := s.nowFn().UTC()
	userID, err := s.store.ConsumeVerificationToken(ctx, HashToken(rawToken), now)
	if err != nil {
		return "", mapStoreTokenError(err)
	}
	if err := s.store.VerifyUserEmail(ctx, userID, now); err != nil {
		return "", err
	}
	return userID, nil
}

// CreatePasswordResetToken mints a 30-min single-use password reset token for userID.
func (s *Service) CreatePasswordResetToken(ctx context.Context, userID string) (string, error) {
	raw, hash, err := GenerateOpaqueToken()
	if err != nil {
		return "", err
	}
	now := s.nowFn().UTC()
	if err := s.store.CreateResetToken(ctx, userID, hash, now, now.Add(s.tokenTTL)); err != nil {
		return "", err
	}
	return raw, nil
}

// CompletePasswordReset validates newPassword, consumes the single-use reset token,
// updates the password hash (bumping session_version), and revokes all active sessions.
func (s *Service) CompletePasswordReset(ctx context.Context, rawToken, newPassword string) (string, error) {
	if rawToken == "" {
		return "", ErrTokenNotFound
	}
	newHash, err := HashPassword(ctx, newPassword)
	if err != nil {
		return "", err
	}

	now := s.nowFn().UTC()
	userID, err := s.store.ConsumeResetToken(ctx, HashToken(rawToken), now)
	if err != nil {
		return "", mapStoreTokenError(err)
	}

	if err := s.store.UpdatePasswordHash(ctx, userID, newHash); err != nil {
		return "", err
	}
	if err := s.store.RevokeAllUserSessions(ctx, userID, now); err != nil {
		return "", err
	}
	if u, getErr := s.store.GetUserByID(ctx, userID); getErr == nil {
		s.limiter.ResetAccountFailures(u.Email)
	}
	return userID, nil
}

// TokenErrorHTTPStatus maps token errors to HTTP status codes (410 Gone for expired/used tokens).
func TokenErrorHTTPStatus(err error) int {
	switch {
	case errors.Is(err, ErrTokenExpired), errors.Is(err, ErrTokenUsed):
		return http.StatusGone
	case errors.Is(err, ErrTokenNotFound):
		return http.StatusNotFound
	case errors.Is(err, ErrPasswordTooShort), errors.Is(err, ErrPasswordTooLong), errors.Is(err, ErrPasswordCommon):
		return http.StatusUnprocessableEntity
	default:
		return http.StatusBadRequest
	}
}

func mapStoreTokenError(err error) error {
	switch {
	case errors.Is(err, store.ErrTokenExpired):
		return ErrTokenExpired
	case errors.Is(err, store.ErrTokenUsed):
		return ErrTokenUsed
	case errors.Is(err, store.ErrNotFound), errors.Is(err, sql.ErrNoRows):
		return ErrTokenNotFound
	default:
		return err
	}
}

// SessionMiddleware attaches Principal from __Host-metis_session if present and valid.
// Requests without a valid session receive Principal{Kind: PrincipalAnonymous}.
func (s *Service) SessionMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if existing, ok := PrincipalFromContext(r.Context()); ok && existing.IsStandalone {
			next.ServeHTTP(w, r)
			return
		}

		c, err := r.Cookie(SessionCookieName)
		if (err != nil || c.Value == "") && !ShouldUseSecureCookie(r, s.baseURL, s.dev) {
			c, err = r.Cookie(DevSessionCookieName)
		}
		if err != nil || c.Value == "" {
			ctx := WithPrincipal(r.Context(), Principal{Kind: PrincipalAnonymous})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		sess, user, err := s.ValidateSession(r.Context(), c.Value)
		if err != nil {
			ctx := WithPrincipal(r.Context(), Principal{Kind: PrincipalAnonymous})
			next.ServeHTTP(w, r.WithContext(ctx))
			return
		}

		role := "user"
		if user.IsInstanceAdmin {
			role = "admin"
		}
		var wsID string
		if sess.ActiveWorkspaceID != nil {
			wsID = *sess.ActiveWorkspaceID
		}

		p := Principal{
			Kind:           PrincipalUser,
			UserID:         user.ID,
			Email:          user.Email,
			DisplayName:    user.DisplayName,
			Role:           role,
			OIDCTier:       user.OIDCTier,
			SessionID:      sess.ID,
			SessionVersion: user.SessionVersion,
			WorkspaceID:    wsID,
		}
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

// SetSessionCookies writes __Host-metis_session and __Host-metis_csrf cookies for a new session.
func (s *Service) SetSessionCookies(w http.ResponseWriter, r *http.Request, rawSessionToken, sessionID string) error {
	maxAge := int(s.absoluteTTL.Seconds())
	http.SetCookie(w, BuildSessionCookie(r, rawSessionToken, maxAge, s.baseURL, s.dev))

	if len(s.secretKey) > 0 {
		csrfTok, err := GenerateCSRFToken(s.secretKey, sessionID)
		if err != nil {
			return err
		}
		http.SetCookie(w, BuildCSRFCookie(r, csrfTok, maxAge, s.baseURL, s.dev))
	}
	return nil
}

// ClearSessionCookies clears both session and CSRF cookies.
func (s *Service) ClearSessionCookies(w http.ResponseWriter, r *http.Request) {
	http.SetCookie(w, ClearSessionCookie(r, s.baseURL, s.dev))
	http.SetCookie(w, ClearCSRFCookie(r, s.baseURL, s.dev))
}
