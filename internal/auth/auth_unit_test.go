package auth

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"golang.org/x/crypto/argon2"
)

func TestNormalizeNFKC(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"ascii", "plain-ascii-123", "plain-ascii-123"},
		{"ligature_fi", "ﬁle_password", "file_password"},
		{"fullwidth", "ｐａｓｓｗｏｒｄ１２３４", "password1234"},
		{"superscript", "test²³", "test23"},
		{"nfd_to_nfc", "caf\u0065\u0301-pass12", "caf\u00e9-pass12"},
		{"combining_reorder", "a\u0323\u0302b", "\u1eadb"},
		{"combining_reorder_rev", "a\u0302\u0323b", "\u1eadb"},
		{"combining_blocked", "a\u0300\u0302b", "\u00e0\u0302b"},
		{"hangul_compose", "\u1100\u1161\u11A8", "\uAC01"},
		{"hangul_roundtrip", "\uD55C\uAE00", "\uD55C\uAE00"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := NormalizeNFKC(tc.in)
			if got != tc.want {
				t.Fatalf("NormalizeNFKC(%q) = %q (%x), want %q (%x)", tc.in, got, []rune(got), tc.want, []rune(tc.want))
			}
		})
	}
}

func TestPasswordPolicyAndArgon2id(t *testing.T) {
	ctx := context.Background()

	// Too short (< 12 runes)
	if _, err := HashPassword(ctx, "short123456"); err != ErrPasswordTooShort {
		t.Fatalf("expected ErrPasswordTooShort, got %v", err)
	}

	// NFKC normalization reduces ligature/composed length:
	// 4x "ﬁ" (4 runes -> 8 runes after NFKC) + "123" = 7 runes before, 11 after -> too short
	if _, err := HashPassword(ctx, "ﬁﬁﬁﬁ123"); err != ErrPasswordTooShort {
		t.Fatalf("expected ErrPasswordTooShort after NFKC, got %v", err)
	}

	// Too long (> 128 runes)
	longPass := strings.Repeat("x", 129)
	if _, err := HashPassword(ctx, longPass); err != ErrPasswordTooLong {
		t.Fatalf("expected ErrPasswordTooLong, got %v", err)
	}

	// Common password rejected (even with case or fullwidth NFKC variation)
	if _, err := HashPassword(ctx, "Password1234"); err != ErrPasswordCommon {
		t.Fatalf("expected ErrPasswordCommon for Password1234, got %v", err)
	}
	if _, err := HashPassword(ctx, "ｐａｓｓｗｏｒｄ１２３４"); err != ErrPasswordCommon {
		t.Fatalf("expected ErrPasswordCommon for fullwidth password1234, got %v", err)
	}

	// Verify bundled common list has 10k entries
	loadCommonPasswords()
	if len(commonPasswordsSet) < 10000 {
		t.Fatalf("expected >= 10000 common passwords, got %d", len(commonPasswordsSet))
	}

	// Valid 12-rune password
	pw := "correct-horse-99!"
	if utf8.RuneCountInString(pw) < 12 {
		t.Fatal("test password too short")
	}
	hash, err := HashPassword(ctx, pw)
	if err != nil {
		t.Fatalf("HashPassword failed: %v", err)
	}
	if !strings.HasPrefix(hash, "$argon2id$v=19$m=65536,t=3,p=2$") {
		t.Fatalf("unexpected argon2id PHC string: %s", hash)
	}

	ok, rehash, err := VerifyPassword(ctx, pw, hash)
	if err != nil || !ok || rehash {
		t.Fatalf("VerifyPassword failed: ok=%v rehash=%v err=%v", ok, rehash, err)
	}

	// Equivalent NFKC form must verify against the same hash
	ok, _, err = VerifyPassword(ctx, "ｃｏｒｒｅｃｔ-ｈｏｒｓｅ-９９!", hash)
	if err != nil || !ok {
		t.Fatalf("NFKC equivalent password did not verify: ok=%v err=%v", ok, err)
	}

	// Wrong password fails cleanly
	ok, rehash, err = VerifyPassword(ctx, "wrong-password-123", hash)
	if err != nil || ok || rehash {
		t.Fatalf("wrong password unexpectedly verified: ok=%v rehash=%v err=%v", ok, rehash, err)
	}

	// Dummy verify for unknown emails succeeds without error and returns false
	ok, rehash, err = VerifyPasswordOrDummy(ctx, pw, "")
	if err != nil || ok || rehash {
		t.Fatalf("VerifyPasswordOrDummy(empty) = ok:%v rehash:%v err:%v", ok, rehash, err)
	}

	// NeedsRehash detects weaker parameters
	weakSalt := []byte("0123456789abcdef")
	weakDK := argon2.IDKey([]byte(pw), weakSalt, 1, 16*1024, 1, 32)
	weakPHC := formatArgon2idPHC(1, 16*1024, 1, weakSalt, weakDK)
	if !NeedsRehash(weakPHC) {
		t.Fatalf("expected NeedsRehash=true for weak parameters")
	}
	ok, rehash, err = VerifyPassword(ctx, pw, weakPHC)
	if err != nil || !ok || !rehash {
		t.Fatalf("expected ok=true, rehash=true for weak hash; got ok=%v rehash=%v err=%v", ok, rehash, err)
	}
}

func TestHashSemaphoreBoundsConcurrency(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	// Saturate semaphore directly to verify cancellation and cap=5
	var held int32
	for i := 0; i < MaxConcurrentHashes; i++ {
		if err := acquireHashSlot(ctx); err != nil {
			t.Fatalf("acquireHashSlot(%d): %v", i, err)
		}
		atomic.AddInt32(&held, 1)
	}
	if held != 5 {
		t.Fatalf("expected 5 slots held, got %d", held)
	}

	shortCtx, shortCancel := context.WithTimeout(ctx, 20*time.Millisecond)
	defer shortCancel()
	if err := acquireHashSlot(shortCtx); err != context.DeadlineExceeded {
		t.Fatalf("expected DeadlineExceeded when 5 slots held, got %v", err)
	}

	for i := 0; i < MaxConcurrentHashes; i++ {
		releaseHashSlot()
	}

	// Parallel hashes succeed within cap
	var wg sync.WaitGroup
	errs := make(chan error, 6)
	for i := 0; i < 6; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, err := HashPassword(ctx, "unique-parallel-pass-123")
			if err != nil {
				errs <- err
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("parallel HashPassword failed: %v", err)
	}
}

func TestCookies(t *testing.T) {
	reqLoopback := httptest.NewRequest(http.MethodGet, "http://localhost:8321/", nil)
	reqProd := httptest.NewRequest(http.MethodGet, "https://notes.example.com/", nil)

	// Production always Secure
	c := BuildSessionCookie(reqLoopback, "tok", 3600, "http://localhost:8321", false)
	if c.Name != "__Host-metis_session" || !c.Secure || !c.HttpOnly || c.SameSite != http.SameSiteLaxMode || c.Path != "/" || c.Domain != "" {
		t.Fatalf("unexpected prod session cookie: %+v", c)
	}

	// Dev on non-loopback stays Secure
	cDevRemote := BuildSessionCookie(reqProd, "tok", 3600, "https://notes.example.com", true)
	if !cDevRemote.Secure {
		t.Fatalf("expected Secure=true on non-loopback even in dev mode")
	}

	// Dev on loopback relaxes Secure AND uses non-__Host- cookie names (metis_session / metis_csrf)
	cDevLocal := BuildSessionCookie(reqLoopback, "tok", 3600, "http://localhost:8321", true)
	if cDevLocal.Name != DevSessionCookieName || cDevLocal.Secure {
		t.Fatalf("expected metis_session with Secure=false when dev=true on loopback, got %+v", cDevLocal)
	}
	if !cDevLocal.HttpOnly || cDevLocal.SameSite != http.SameSiteLaxMode || cDevLocal.Path != "/" {
		t.Fatalf("expected HttpOnly, SameSite=Lax, Path=/ on dev loopback cookie: %+v", cDevLocal)
	}
	csrfDevLocal := BuildCSRFCookie(reqLoopback, "csrf-val", 3600, "http://localhost:8321", true)
	if csrfDevLocal.Name != DevCSRFCookieName || csrfDevLocal.Secure || csrfDevLocal.HttpOnly {
		t.Fatalf("expected readable non-Secure metis_csrf on dev loopback, got %+v", csrfDevLocal)
	}
	if SessionCookieNameFor(reqProd, "https://notes.example.com", false) != SessionCookieName ||
		SessionCookieNameFor(reqLoopback, "http://localhost:8321", true) != DevSessionCookieName ||
		CSRFCookieNameFor(reqProd, "https://notes.example.com", false) != CSRFCookieName ||
		CSRFCookieNameFor(reqLoopback, "http://localhost:8321", true) != DevCSRFCookieName {
		t.Fatalf("CookieNameFor helpers returned unexpected names")
	}
	clearDev := ClearSessionCookie(reqLoopback, "http://localhost:8321", true)
	clearDevCSRF := ClearCSRFCookie(reqLoopback, "http://localhost:8321", true)
	if clearDev.Name != DevSessionCookieName || clearDev.MaxAge != -1 || clearDevCSRF.Name != DevCSRFCookieName || clearDevCSRF.MaxAge != -1 {
		t.Fatalf("Clear*Cookie dev loopback mismatch: %+v %+v", clearDev, clearDevCSRF)
	}

	// CSRF cookie is readable (HttpOnly=false)
	csrfCookie := BuildCSRFCookie(reqProd, "csrf-val", 3600, "https://notes.example.com", false)
	if csrfCookie.Name != "__Host-metis_csrf" || csrfCookie.HttpOnly || !csrfCookie.Secure || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Path != "/" {
		t.Fatalf("unexpected CSRF cookie: %+v", csrfCookie)
	}
}

func TestCSRFAndOriginCheck(t *testing.T) {
	secret := []byte("0123456789abcdef0123456789abcdef")
	baseURL := "https://metis.example.com"
	sessionID := "sess-123"

	tok, err := GenerateCSRFToken(secret, sessionID)
	if err != nil {
		t.Fatalf("GenerateCSRFToken: %v", err)
	}

	// Valid POST with matching Origin, cookie, and X-CSRF-Token
	req := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	req.Header.Set("Origin", baseURL)
	req.Header.Set("X-CSRF-Token", tok)
	req.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	if err := ValidateCSRF(req, secret, sessionID, baseURL); err != nil {
		t.Fatalf("expected valid CSRF, got %v", err)
	}

	// CSRF mismatch -> 403 via middleware
	handler := WithPrincipalMiddleware(Principal{Kind: PrincipalUser, SessionID: sessionID},
		CSRFMiddleware(secret, baseURL)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})),
	)

	badReq := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	badReq.Header.Set("Origin", baseURL)
	badReq.Header.Set("X-CSRF-Token", "wrong-token")
	badReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	rec := httptest.NewRecorder()
	handler.ServeHTTP(rec, badReq)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("CSRF mismatch: got status %d, want 403", rec.Code)
	}

	// Token bound to another session -> 403
	otherReq := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	otherReq.Header.Set("Origin", baseURL)
	otherReq.Header.Set("X-CSRF-Token", tok)
	otherReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	handlerOther := WithPrincipalMiddleware(Principal{Kind: PrincipalUser, SessionID: "sess-999"},
		CSRFMiddleware(secret, baseURL)(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		})),
	)
	recOther := httptest.NewRecorder()
	handlerOther.ServeHTTP(recOther, otherReq)
	if recOther.Code != http.StatusForbidden {
		t.Fatalf("CSRF wrong session binding: got status %d, want 403", recOther.Code)
	}

	// Origin mismatch -> 403
	evilOrigin := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	evilOrigin.Header.Set("Origin", "https://evil.example.com")
	evilOrigin.Header.Set("X-CSRF-Token", tok)
	evilOrigin.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	recOrigin := httptest.NewRecorder()
	handler.ServeHTTP(recOrigin, evilOrigin)
	if recOrigin.Code != http.StatusForbidden {
		t.Fatalf("Origin mismatch: got status %d, want 403", recOrigin.Code)
	}

	// Referer fallback matches configured baseURL
	refReq := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	refReq.Header.Set("Referer", baseURL+"/w/acme/home")
	refReq.Header.Set("X-CSRF-Token", tok)
	refReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	if err := ValidateCSRF(refReq, secret, sessionID, baseURL); err != nil {
		t.Fatalf("expected Referer matching baseURL to succeed, got %v", err)
	}

	// Missing both Origin and Referer fails
	noOriginReq := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	noOriginReq.Header.Set("X-CSRF-Token", tok)
	noOriginReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	if err := ValidateCSRF(noOriginReq, secret, sessionID, baseURL); err != ErrOriginInvalid {
		t.Fatalf("expected ErrOriginInvalid when both Origin and Referer missing, got %v", err)
	}

	// HTML form POST fallback using csrf_token form field
	formReq := httptest.NewRequest(http.MethodPost, baseURL+"/login", strings.NewReader("csrf_token="+tok))
	formReq.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	formReq.Header.Set("Origin", baseURL)
	formReq.AddCookie(&http.Cookie{Name: CSRFCookieName, Value: tok})
	if err := ValidateCSRF(formReq, secret, sessionID, baseURL); err != nil {
		t.Fatalf("expected form csrf_token to succeed, got %v", err)
	}

	// Safe method GET skips CSRF check
	getReq := httptest.NewRequest(http.MethodGet, baseURL+"/login", nil)
	if err := ValidateCSRF(getReq, secret, sessionID, baseURL); err != nil {
		t.Fatalf("expected GET to pass ValidateCSRF, got %v", err)
	}

	// Dev HTTP loopback accepts metis_csrf cookie, while production HTTPS rejects metis_csrf
	devBase := "http://127.0.0.1:8321"
	devReq := httptest.NewRequest(http.MethodPost, devBase+"/signup", nil)
	devReq.Header.Set("Origin", devBase)
	devReq.Header.Set("X-CSRF-Token", tok)
	devReq.AddCookie(&http.Cookie{Name: DevCSRFCookieName, Value: tok})
	if err := ValidateCSRF(devReq, secret, sessionID, devBase); err != nil {
		t.Fatalf("expected dev loopback metis_csrf to succeed, got %v", err)
	}
	prodWithDevCookie := httptest.NewRequest(http.MethodPost, baseURL+"/api/v1/pages", nil)
	prodWithDevCookie.Header.Set("Origin", baseURL)
	prodWithDevCookie.Header.Set("X-CSRF-Token", tok)
	prodWithDevCookie.AddCookie(&http.Cookie{Name: DevCSRFCookieName, Value: tok})
	if err := ValidateCSRF(prodWithDevCookie, secret, sessionID, baseURL); err != ErrCSRFMissing {
		t.Fatalf("production HTTPS must reject non-__Host- metis_csrf cookie, got %v", err)
	}

	// Progressive FailureDelay check (1s -> 30s)
	if FailureDelay(0) != 0 || FailureDelay(1) != time.Second || FailureDelay(5) != 16*time.Second || FailureDelay(6) != 30*time.Second {
		t.Fatalf("unexpected FailureDelay progression")
	}
}

func WithPrincipalMiddleware(p Principal, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		next.ServeHTTP(w, r.WithContext(WithPrincipal(r.Context(), p)))
	})
}

func TestRateLimiterInjectableClockAnd11thLogin429(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiter(func() time.Time { return now })

	// 1. Burst 5 at exact t=0: first 5 succeed, 6th returns 429 + Retry-After
	for i := 0; i < 5; i++ {
		ok, _ := rl.Allow(PolicyLogin, "192.0.2.1")
		if !ok {
			t.Fatalf("burst request %d should be allowed", i+1)
		}
	}
	ok, retry := rl.Allow(PolicyLogin, "192.0.2.1")
	if ok || retry <= 0 {
		t.Fatalf("6th immediate request beyond burst=5 should be rejected with Retry-After > 0")
	}

	// 2. 10/min rate -> 11th attempt within 1 minute returns 429 + Retry-After via Middleware
	ip := "192.0.2.2"
	mw := rl.Middleware(PolicyLogin, func(r *http.Request) string { return ip })(
		http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.WriteHeader(http.StatusOK)
		}),
	)

	// 5 burst at t=0, then 5 more spaced by 6s (= 30s elapsed, 10 total attempts in 30s)
	for i := 1; i <= 10; i++ {
		if i > 5 {
			now = now.Add(6 * time.Second)
		}
		rec := httptest.NewRecorder()
		req := httptest.NewRequest(http.MethodPost, "/login", nil)
		mw.ServeHTTP(rec, req)
		if rec.Code != http.StatusOK {
			t.Fatalf("login attempt %d should be allowed, got %d", i, rec.Code)
		}
	}

	// 11th login attempt immediately after 10th -> 429 + Retry-After
	rec11 := httptest.NewRecorder()
	req11 := httptest.NewRequest(http.MethodPost, "/login", nil)
	mw.ServeHTTP(rec11, req11)
	if rec11.Code != http.StatusTooManyRequests {
		t.Fatalf("11th login attempt: got %d, want 429", rec11.Code)
	}
	if rec11.Header().Get("Retry-After") == "" {
		t.Fatalf("11th login 429 response missing Retry-After header")
	}

	// Advance 6s -> refills 1 token -> allowed again
	now = now.Add(6 * time.Second)
	rec12 := httptest.NewRecorder()
	mw.ServeHTTP(rec12, httptest.NewRequest(http.MethodPost, "/login", nil))
	if rec12.Code != http.StatusOK {
		t.Fatalf("after 6s refill expected 200, got %d", rec12.Code)
	}
}

func TestAccountLockoutAndOtherPolicies(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	rl := NewRateLimiter(func() time.Time { return now })

	email := "Alice@Example.com"
	for i := 1; i <= 9; i++ {
		locked, _ := rl.RecordLoginFailure(email)
		if locked {
			t.Fatalf("account locked early on failure %d", i)
		}
	}
	locked, retry := rl.RecordLoginFailure(email)
	if !locked || retry != AccountLockoutDuration {
		t.Fatalf("expected 15m lockout on 10th failure, got locked=%v retry=%v", locked, retry)
	}

	if isLocked, _ := rl.IsAccountLocked("alice@example.com"); !isLocked {
		t.Fatalf("expected case-insensitive lockout check to return true")
	}

	// Advance 14m59s -> still locked
	now = now.Add(14*time.Minute + 59*time.Second)
	if isLocked, _ := rl.IsAccountLocked(email); !isLocked {
		t.Fatalf("expected account still locked before 15m")
	}

	// Advance 1s -> unlocked
	now = now.Add(1 * time.Second)
	if isLocked, _ := rl.IsAccountLocked(email); isLocked {
		t.Fatalf("expected account unlocked after 15m")
	}

	// Verify reset (3/h), invite (50/day), uploads (20/min), reads (300/min), mutations (120/min), search (60/min)
	policies := []RateLimitPolicy{PolicyReset, PolicyInvite, PolicyUploads, PolicyReads, PolicyMutations, PolicySearch}
	for _, p := range policies {
		for i := 0; i < p.Burst; i++ {
			ok, _ := rl.Allow(p, "k1")
			if !ok {
				t.Fatalf("policy %s burst %d denied", p.Name, i+1)
			}
		}
		ok, retry := rl.Allow(p, "k1")
		if ok || retry <= 0 {
			t.Fatalf("policy %s exceeded burst %d without 429", p.Name, p.Burst)
		}
	}
}

func TestStandalonePrincipalMiddleware(t *testing.T) {
	local := StandalonePrincipal("u-owner", "owner@local", "Local Owner", "ws-1")
	if !local.IsStandalone || local.WorkspaceRole != "owner" || !local.IsWorkspaceMember || local.Role != "admin" {
		t.Fatalf("unexpected standalone principal: %+v", local)
	}

	var gotPrincipal Principal
	var gotOK bool
	h := StandaloneMiddleware(local)(
		CSRFMiddleware([]byte("secret-key-32-bytes-minimum-len!!"), "https://example.com")(
			http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				gotPrincipal, gotOK = PrincipalFromContext(r.Context())
				w.WriteHeader(http.StatusOK)
			}),
		),
	)

	// In-process Wails POST without cookies or Origin succeeds cleanly
	req := httptest.NewRequest(http.MethodPost, "wails://wails.localhost/api/v1/pages", nil)
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("standalone request failed with status %d", rec.Code)
	}
	if !gotOK || gotPrincipal.UserID != "u-owner" || !gotPrincipal.IsStandalone || gotPrincipal.WorkspaceRole != "owner" {
		t.Fatalf("expected standalone Owner principal in context, got ok=%v %+v", gotOK, gotPrincipal)
	}
}
