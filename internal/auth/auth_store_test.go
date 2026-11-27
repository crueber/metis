package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"testing"
	"time"

	"golang.org/x/crypto/argon2"

	"git.packden.us/crueber/metis/internal/store"
)

func formatWeakHashForTest(pw string) string {
	salt := []byte("0123456789abcdef")
	dk := argon2.IDKey([]byte(NormalizeNFKC(pw)), salt, 1, 16*1024, 1, 32)
	return formatArgon2idPHC(1, 16*1024, 1, salt, dk)
}

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir, filepath.Join(dir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestSessionAbsolute30dAndIdle7dExpiry(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "https://metis.example.com",
		Now:       func() time.Time { return now },
	})

	pw := "correct-horse-test-99"
	hash, err := HashPassword(ctx, pw)
	if err != nil {
		t.Fatalf("HashPassword: %v", err)
	}
	u, err := st.CreateUser(ctx, "alice@example.com", hash, "Alice", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Login at t=0
	rawTok, sess, _, err := svc.Authenticate(ctx, "alice@example.com", pw, "", "Mozilla/5.0", "192.0.2.10")
	if err != nil {
		t.Fatalf("Authenticate: %v", err)
	}
	if sess.TokenHash == rawTok {
		t.Fatalf("stored token_hash must not equal raw token")
	}
	if sess.TokenHash != HashToken(rawTok) {
		t.Fatalf("stored token_hash mismatch")
	}

	// Activity every 5 days keeps idle window alive up to 30d absolute limit
	for day := 5; day <= 25; day += 5 {
		now = now.Add(5 * 24 * time.Hour)
		if _, _, err := svc.ValidateSession(ctx, rawTok); err != nil {
			t.Fatalf("day %d: expected active session, got %v", day, err)
		}
	}

	// At day 30 (exact 30d absolute expiry), session must expire
	now = now.Add(5 * 24 * time.Hour)
	if _, _, err := svc.ValidateSession(ctx, rawTok); err != ErrSessionExpired {
		t.Fatalf("day 30: expected ErrSessionExpired (30d absolute), got %v", err)
	}

	// New session: test 7d idle expiry
	now = time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC)
	rawTok2, _, err := svc.CreateSession(ctx, u, nil, "UA", "192.0.2.11")
	if err != nil {
		t.Fatalf("CreateSession: %v", err)
	}

	// 6d23h59m -> still valid
	now = now.Add(7*24*time.Hour - time.Minute)
	if _, _, err := svc.ValidateSession(ctx, rawTok2); err != nil {
		t.Fatalf("expected valid before 7d idle, got %v", err)
	}

	// Advance full 7d without activity -> idle expired
	now = now.Add(7 * 24 * time.Hour)
	if _, _, err := svc.ValidateSession(ctx, rawTok2); err != ErrSessionExpired {
		t.Fatalf("expected ErrSessionExpired after 7d idle, got %v", err)
	}
}

func TestSessionRotationMax10AndSessionVersionCheck(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "https://metis.example.com",
		Now:       func() time.Time { return now },
	})

	pw := "unique-session-test-99"
	hash, _ := HashPassword(ctx, pw)
	u, err := st.CreateUser(ctx, "bob@example.com", hash, "Bob", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Create 11 sessions; 1st must be evicted (max 10 concurrent sessions)
	var tokens []string
	for i := 0; i < 11; i++ {
		now = now.Add(time.Second)
		tok, _, err := svc.CreateSession(ctx, u, nil, "UA", "192.0.2.20")
		if err != nil {
			t.Fatalf("CreateSession %d: %v", i, err)
		}
		tokens = append(tokens, tok)
	}
	if _, _, err := svc.ValidateSession(ctx, tokens[0]); err != ErrSessionInvalid {
		t.Fatalf("oldest session beyond cap 10 should be invalid, got %v", err)
	}
	if _, _, err := svc.ValidateSession(ctx, tokens[10]); err != nil {
		t.Fatalf("newest session should be valid, got %v", err)
	}

	// Login rotation: passing existing session token revokes it and issues a new token
	now = now.Add(time.Second)
	rotatedTok, _, _, err := svc.Authenticate(ctx, "bob@example.com", pw, tokens[10], "UA", "192.0.2.20")
	if err != nil {
		t.Fatalf("Authenticate rotation: %v", err)
	}
	if rotatedTok == tokens[10] {
		t.Fatalf("session token did not rotate on login")
	}
	if _, _, err := svc.ValidateSession(ctx, tokens[10]); err != ErrSessionInvalid {
		t.Fatalf("old session token should be revoked after rotation, got %v", err)
	}
	if _, _, err := svc.ValidateSession(ctx, rotatedTok); err != nil {
		t.Fatalf("rotated session token should be valid, got %v", err)
	}

	// Bumping app_user.session_version invalidates existing sessions
	if err := st.BumpSessionVersion(ctx, u.ID); err != nil {
		t.Fatalf("BumpSessionVersion: %v", err)
	}
	if _, _, err := svc.ValidateSession(ctx, rotatedTok); err != ErrSessionVersionMismatch {
		t.Fatalf("expected ErrSessionVersionMismatch after BumpSessionVersion, got %v", err)
	}
}

func TestVerificationAnd30MinResetTokens(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "https://metis.example.com",
		Now:       func() time.Time { return now },
	})

	pw := "initial-strong-pass-123"
	hash, _ := HashPassword(ctx, pw)
	u, err := st.CreateUser(ctx, "carol@example.com", hash, "Carol", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	// Email verification token: valid within 30m, single-use
	vTok, err := svc.CreateEmailVerificationToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("CreateEmailVerificationToken: %v", err)
	}
	now = now.Add(10 * time.Minute)
	verifiedUID, err := svc.VerifyEmail(ctx, vTok)
	if err != nil || verifiedUID != u.ID {
		t.Fatalf("VerifyEmail: uid=%s err=%v", verifiedUID, err)
	}
	updatedU, _ := st.GetUserByID(ctx, u.ID)
	if updatedU.EmailVerifiedAt == nil {
		t.Fatalf("expected email_verified_at to be set")
	}
	// Replay verification token -> ErrTokenUsed -> 410 Gone
	if _, err := svc.VerifyEmail(ctx, vTok); err != ErrTokenUsed || TokenErrorHTTPStatus(err) != http.StatusGone {
		t.Fatalf("reused verification token: err=%v status=%d, want ErrTokenUsed (410)", err, TokenErrorHTTPStatus(err))
	}

	// Reset token expires after 30m -> ErrTokenExpired -> 410 Gone
	rTokExpired, err := svc.CreatePasswordResetToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("CreatePasswordResetToken: %v", err)
	}
	now = now.Add(30*time.Minute + time.Second)
	if _, err := svc.CompletePasswordReset(ctx, rTokExpired, "brand-new-strong-pass-456"); err != ErrTokenExpired || TokenErrorHTTPStatus(err) != http.StatusGone {
		t.Fatalf("expired reset token: err=%v status=%d, want ErrTokenExpired (410)", err, TokenErrorHTTPStatus(err))
	}

	// Active session before valid reset
	sessTok, _, _, err := svc.Authenticate(ctx, "carol@example.com", pw, "", "UA", "192.0.2.30")
	if err != nil {
		t.Fatalf("Authenticate before reset: %v", err)
	}

	// Valid reset within 30m revokes all sessions and updates password
	rTokValid, err := svc.CreatePasswordResetToken(ctx, u.ID)
	if err != nil {
		t.Fatalf("CreatePasswordResetToken valid: %v", err)
	}
	now = now.Add(5 * time.Minute)
	newPW := "brand-new-strong-pass-456"
	if _, err := svc.CompletePasswordReset(ctx, rTokValid, newPW); err != nil {
		t.Fatalf("CompletePasswordReset: %v", err)
	}

	// Prior session must be revoked
	if _, _, err := svc.ValidateSession(ctx, sessTok); err != ErrSessionInvalid {
		t.Fatalf("expected prior session revoked after password reset, got %v", err)
	}

	// Reset token cannot be reused (410 Gone)
	if _, err := svc.CompletePasswordReset(ctx, rTokValid, "another-strong-pass-789"); err != ErrTokenUsed || TokenErrorHTTPStatus(err) != http.StatusGone {
		t.Fatalf("reused reset token: err=%v status=%d, want ErrTokenUsed (410)", err, TokenErrorHTTPStatus(err))
	}

	// Old password fails; new password succeeds
	if _, _, _, err := svc.Authenticate(ctx, "carol@example.com", pw, "", "UA", "192.0.2.30"); err != ErrInvalidCredentials {
		t.Fatalf("old password should fail after reset, got %v", err)
	}
	if _, _, _, err := svc.Authenticate(ctx, "carol@example.com", newPW, "", "UA", "192.0.2.30"); err != nil {
		t.Fatalf("new password should succeed after reset, got %v", err)
	}
}

func TestSessionMiddlewareAndRehashOnLogin(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 10, 0, 0, 0, time.UTC)
	svc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "https://metis.example.com",
		Now:       func() time.Time { return now },
	})

	// Seed user with weak hash (t=1, m=16384, p=1)
	pw := "rehash-strong-pass-123"
	weakSalt := []byte("0123456789abcdef")
	// Use NeedsRehash helper check via weak PHC
	weakHash := "$argon2id$v=19$m=16384,t=1,p=1$MDEyMzQ1Njc4OWFiY2RlZg$dummy"
	if !NeedsRehash(weakHash) {
		t.Fatal("expected weakHash to need rehash")
	}
	_ = weakSalt

	// Build real weak hash for pw
	u, err := st.CreateUser(ctx, "dave@example.com", formatWeakHashForTest(pw), "Dave", true)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	rawTok, sess, _, err := svc.Authenticate(ctx, "dave@example.com", pw, "", "UA", "192.0.2.40")
	if err != nil {
		t.Fatalf("Authenticate with weak hash: %v", err)
	}

	updated, err := st.GetUserByID(ctx, u.ID)
	if err != nil {
		t.Fatalf("GetUserByID: %v", err)
	}
	if NeedsRehash(updated.PasswordHash) {
		t.Fatalf("expected password hash to be upgraded in-place on login, got %s", updated.PasswordHash)
	}

	// SessionMiddleware populates Principal from cookie
	var got Principal
	mw := svc.SessionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))

	req := httptest.NewRequest(http.MethodGet, "/", nil)
	req.AddCookie(&http.Cookie{Name: SessionCookieName, Value: rawTok})
	rec := httptest.NewRecorder()
	mw.ServeHTTP(rec, req)
	if got.Kind != PrincipalUser || got.UserID != u.ID || got.SessionID != sess.ID || got.Role != "admin" {
		t.Fatalf("unexpected principal from middleware: %+v", got)
	}

	// Missing cookie -> PrincipalAnonymous
	reqAnon := httptest.NewRequest(http.MethodGet, "/", nil)
	recAnon := httptest.NewRecorder()
	mw.ServeHTTP(recAnon, reqAnon)
	if got.Kind != PrincipalAnonymous {
		t.Fatalf("expected PrincipalAnonymous without cookie, got %+v", got)
	}

	// SetSessionCookies, ClearSessionCookies, RotateSession, Logout, unknown email
	recCookie := httptest.NewRecorder()
	reqHTTPS := httptest.NewRequest(http.MethodPost, "https://metis.example.com/login", nil)
	if err := svc.SetSessionCookies(recCookie, reqHTTPS, rawTok, sess.ID); err != nil {
		t.Fatalf("SetSessionCookies: %v", err)
	}
	if len(recCookie.Result().Cookies()) != 2 {
		t.Fatalf("expected 2 cookies (session + csrf), got %d", len(recCookie.Result().Cookies()))
	}

	recClear := httptest.NewRecorder()
	svc.ClearSessionCookies(recClear, reqHTTPS)
	for _, c := range recClear.Result().Cookies() {
		if c.MaxAge != -1 {
			t.Fatalf("expected MaxAge=-1 on cleared cookie %s", c.Name)
		}
	}

	rotTok, _, err := svc.RotateSession(ctx, sess.ID)
	if err != nil {
		t.Fatalf("RotateSession: %v", err)
	}
	if err := svc.Logout(ctx, rotTok); err != nil {
		t.Fatalf("Logout: %v", err)
	}
	if _, _, err := svc.ValidateSession(ctx, rotTok); err != ErrSessionInvalid {
		t.Fatalf("expected ErrSessionInvalid after Logout, got %v", err)
	}

	// Unknown email runs dummy hash and returns ErrInvalidCredentials
	if _, _, _, err := svc.Authenticate(ctx, "nonexistent@example.com", pw, "", "UA", "192.0.2.40"); err != ErrInvalidCredentials {
		t.Fatalf("expected ErrInvalidCredentials for unknown email, got %v", err)
	}

	// Dev HTTP loopback service authenticates via metis_session cookie, while prod rejects metis_session
	devSvc := NewService(st, Config{
		SecretKey: []byte("0123456789abcdef0123456789abcdef"),
		BaseURL:   "http://127.0.0.1:8321",
		Dev:       true,
		Now:       func() time.Time { return now },
	})
	devTok, _, err := devSvc.CreateSession(ctx, u, nil, "UA", "127.0.0.1")
	if err != nil {
		t.Fatalf("devSvc.CreateSession: %v", err)
	}
	var devGot Principal
	devMW := devSvc.SessionMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		devGot, _ = PrincipalFromContext(r.Context())
		w.WriteHeader(http.StatusOK)
	}))
	devReq := httptest.NewRequest(http.MethodGet, "http://127.0.0.1:8321/", nil)
	devReq.AddCookie(&http.Cookie{Name: DevSessionCookieName, Value: devTok})
	devMW.ServeHTTP(httptest.NewRecorder(), devReq)
	if devGot.Kind != PrincipalUser || devGot.UserID != u.ID {
		t.Fatalf("expected dev loopback metis_session to authenticate user, got %+v", devGot)
	}
	prodRejectDevCookie := httptest.NewRequest(http.MethodGet, "https://metis.example.com/", nil)
	prodRejectDevCookie.AddCookie(&http.Cookie{Name: DevSessionCookieName, Value: devTok})
	mw.ServeHTTP(httptest.NewRecorder(), prodRejectDevCookie)
	if got.Kind != PrincipalAnonymous {
		t.Fatalf("production SessionMiddleware must ignore non-__Host- metis_session, got %+v", got)
	}
}
