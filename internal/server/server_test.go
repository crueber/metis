package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

type testEnv struct {
	store   *store.Store
	auth    *auth.Service
	audit   *audit.Service
	view    *view.Renderer
	mailer  *mailer.ConsoleMailer
	jobs    *jobs.Pool
	metrics *metrics.Registry
	logBuf  *syncBuffer
	logger  *slog.Logger
	server  *Server
	now     time.Time
	nowMu   sync.Mutex
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func newTestEnv(t *testing.T, dev bool, standalone bool) *testEnv {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()

	st, err := store.Open(ctx, dir, filepath.Join(dir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	env := &testEnv{
		store:   st,
		audit:   audit.NewService(st),
		mailer:  mailer.NewConsoleMailer(),
		metrics: metrics.NewRegistry(),
		logBuf:  &syncBuffer{},
		now:     time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC),
	}
	nowFn := func() time.Time {
		env.nowMu.Lock()
		defer env.nowMu.Unlock()
		return env.now
	}

	env.logger = slog.New(slog.NewJSONHandler(env.logBuf, &slog.HandlerOptions{Level: slog.LevelDebug}))

	cfg := config.DefaultConfig()
	cfg.DataDir = dir
	cfg.DBURL = filepath.Join(dir, "metis.db")
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Dev = dev

	var standaloneOwner *auth.Principal
	if standalone {
		cfg.Mode = config.ModeStandalone
		cfg.Mailer = "noop"
		u, ws, err := st.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local Owner")
		if err != nil {
			t.Fatalf("EnsureStandaloneOwner: %v", err)
		}
		p := auth.StandalonePrincipal(u.ID, u.Email, u.DisplayName, ws.ID)
		standaloneOwner = &p
	} else {
		cfg.Mode = config.ModeServer
		cfg.BaseURL = "https://metis.example.com"
		cfg.Mailer = "console"
	}

	env.auth = auth.NewService(st, auth.Config{
		SecretKey: []byte(cfg.SecretKey),
		BaseURL:   cfg.BaseURL,
		Dev:       cfg.Dev,
		Now:       nowFn,
	})

	renderer, err := view.NewRenderer("test-build-1")
	if err != nil {
		t.Fatalf("view.NewRenderer: %v", err)
	}
	env.view = renderer
	env.jobs = jobs.NewPool(st, env.mailer, jobs.Options{
		Clock: nowFn,
	})

	srv, err := New(Deps{
		Config:          cfg,
		Store:           st,
		Auth:            env.auth,
		Audit:           env.audit,
		View:            renderer,
		Jobs:            env.jobs,
		Mailer:          env.mailer,
		Metrics:         env.metrics,
		Logger:          env.logger,
		Build:           "test-build-1",
		Now:             nowFn,
		StandaloneOwner: standaloneOwner,
	})
	if err != nil {
		t.Fatalf("server.New: %v", err)
	}
	env.server = srv
	return env
}

func (e *testEnv) advance(d time.Duration) {
	e.nowMu.Lock()
	defer e.nowMu.Unlock()
	e.now = e.now.Add(d)
}

func (e *testEnv) serve(req *http.Request) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	e.server.Handler().ServeHTTP(rec, req)
	return rec
}

var csrfInputRe = regexp.MustCompile(`name="csrf_token"\s+value="([^"]+)"`)
var linkURLRe = regexp.MustCompile(`https?://[^\s<"]+`)

func extractCSRFInput(t *testing.T, body string) string {
	t.Helper()
	m := csrfInputRe.FindStringSubmatch(body)
	if len(m) < 2 {
		t.Fatalf("missing hidden csrf_token in HTML:\n%s", body)
	}
	return m[1]
}

func cookieByName(cookies []*http.Cookie, name string) *http.Cookie {
	for _, c := range cookies {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func TestDenyByDefaultCapabilityGuard(t *testing.T) {
	env := newTestEnv(t, false, false)

	okHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
	})

	if err := env.server.handle("GET /bad-empty", "", okHandler); err == nil {
		t.Fatal("expected error registering route with empty capability")
	}
	if err := env.server.handle("GET /bad-unknown", routeCapability("unknown_cap"), okHandler); err == nil {
		t.Fatal("expected error registering route with unknown capability")
	}
	if err := env.server.handle("", CapPublic, okHandler); err == nil {
		t.Fatal("expected error registering route with empty pattern")
	}
	if err := env.server.handle("GET /bad-nil", CapPublic, nil); err == nil {
		t.Fatal("expected error registering route with nil handler")
	}
	if err := env.server.verifyRegisteredRoutes(); err != nil {
		t.Fatalf("verifyRegisteredRoutes failed for valid routes: %v", err)
	}

	// Injecting an invalid route into s.routes fails verifyRegisteredRoutes.
	env.server.routes = append(env.server.routes, registeredRoute{pattern: "GET /evil", cap: ""})
	if err := env.server.verifyRegisteredRoutes(); err == nil {
		t.Fatal("expected verifyRegisteredRoutes to fail when an invalid capability is present")
	}
	env.server.routes = env.server.routes[:len(env.server.routes)-1]

	// Unauthenticated request to CapSession HTML route redirects 303 /login.
	recHTML := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/", nil))
	if recHTML.Code != http.StatusSeeOther || recHTML.Header().Get("Location") != "/login" {
		t.Fatalf("unauthenticated GET /: got %d loc=%q, want 303 /login", recHTML.Code, recHTML.Header().Get("Location"))
	}

	// Unauthenticated request accepting JSON gets 401 Problem JSON.
	reqJSON := httptest.NewRequest(http.MethodGet, "https://metis.example.com/", nil)
	reqJSON.Header.Set("Accept", "application/json")
	recJSON := env.serve(reqJSON)
	if recJSON.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated JSON GET /: got %d, want 401", recJSON.Code)
	}
	var prob Problem
	if err := json.Unmarshal(recJSON.Body.Bytes(), &prob); err != nil {
		t.Fatalf("invalid Problem JSON: %v", err)
	}
	if prob.Status != 401 || prob.Code != "unauthorized" || prob.RequestID == "" || prob.Type == "" {
		t.Fatalf("unexpected Problem envelope: %+v", prob)
	}

	// Non-member on /w/{ws}/home returns 404 (avoid workspace existence leak).
	nonMemberUser, err := env.store.CreateUser(context.Background(), "outsider@example.com", "hash", "Outsider", false)
	if err != nil {
		t.Fatalf("CreateUser outsider: %v", err)
	}
	ownerUser, err := env.store.CreateUser(context.Background(), "owner@example.com", "hash", "Owner", false)
	if err != nil {
		t.Fatalf("CreateUser owner: %v", err)
	}
	ws, err := env.store.CreateWorkspace(context.Background(), "acme", "Acme", ownerUser.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	reqNonMember := httptest.NewRequest(http.MethodGet, "https://metis.example.com/w/"+ws.Slug+"/home", nil)
	reqNonMember = reqNonMember.WithContext(auth.WithPrincipal(reqNonMember.Context(), auth.Principal{
		Kind:   auth.PrincipalUser,
		UserID: nonMemberUser.ID,
	}))
	recNonMember := httptest.NewRecorder()
	env.server.mux.ServeHTTP(recNonMember, reqNonMember)
	if recNonMember.Code != http.StatusNotFound {
		t.Fatalf("non-member on /w/{ws}/home: got %d, want 404", recNonMember.Code)
	}

	// CapShareLink rejects anonymous caller.
	if err := env.server.handleFunc("GET /test-share", CapShareLink, okHandler); err != nil {
		t.Fatalf("register CapShareLink test route: %v", err)
	}
	recAnonShare := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/test-share", nil))
	if recAnonShare.Code != http.StatusSeeOther {
		t.Fatalf("anonymous on CapShareLink: got %d, want 303", recAnonShare.Code)
	}
}

func TestServerAuthLifecycleAndRateLimits(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	email := "alice@example.com"
	pw1 := "correct-horse-battery-99"
	pw2 := "newer-strong-passphrase-42"

	// 1. GET /signup -> obtain pre-auth CSRF cookie + hidden token
	recSignupGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/signup", nil))
	if recSignupGet.Code != http.StatusOK {
		t.Fatalf("GET /signup: got %d", recSignupGet.Code)
	}
	if rp := recSignupGet.Header().Get("Referrer-Policy"); rp != "strict-origin-when-cross-origin" {
		t.Fatalf("GET /signup Referrer-Policy = %q, want strict-origin-when-cross-origin", rp)
	}
	preCSRFCookie := cookieByName(recSignupGet.Result().Cookies(), auth.CSRFCookieName)
	if preCSRFCookie == nil || preCSRFCookie.Value == "" {
		t.Fatal("expected __Host-metis_csrf cookie on GET /signup")
	}
	signupCSRF := extractCSRFInput(t, recSignupGet.Body.String())

	// 2. POST /signup -> 303 /login?verify=sent
	signupForm := url.Values{
		"csrf_token": {signupCSRF},
		"name":       {"Alice Writer"},
		"email":      {email},
		"password":   {pw1},
	}
	reqSignupPost := httptest.NewRequest(http.MethodPost, base+"/signup", strings.NewReader(signupForm.Encode()))
	reqSignupPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqSignupPost.Header.Set("Origin", base)
	reqSignupPost.AddCookie(preCSRFCookie)
	recSignupPost := env.serve(reqSignupPost)
	if recSignupPost.Code != http.StatusSeeOther || recSignupPost.Header().Get("Location") != "/login?verify=sent" {
		t.Fatalf("POST /signup: got %d loc=%q, want 303 /login?verify=sent", recSignupPost.Code, recSignupPost.Header().Get("Location"))
	}

	// Run queued send_email job and verify email delivered via ConsoleMailer
	claimed, err := env.jobs.RunOnce(context.Background(), "test-worker")
	if err != nil || !claimed {
		t.Fatalf("expected verification send_email job: claimed=%v err=%v", claimed, err)
	}
	captured := env.mailer.GetCaptured()
	if len(captured) != 1 || captured[0].To != email {
		t.Fatalf("expected 1 verification email to %s, got %+v", email, captured)
	}
	verifyURL := linkURLRe.FindString(captured[0].TextBody)
	if !strings.Contains(verifyURL, "/verify-email?token=") {
		t.Fatalf("unexpected verification link in email: %q", captured[0].TextBody)
	}

	// 3. GET /verify-email?token=... -> 200 OK, marks email verified
	recVerify := env.serve(httptest.NewRequest(http.MethodGet, verifyURL, nil))
	if recVerify.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d", verifyURL, recVerify.Code)
	}
	u, err := env.store.GetUserByEmail(context.Background(), email)
	if err != nil || u.EmailVerifiedAt == nil {
		t.Fatalf("expected user email verified in store: user=%+v err=%v", u, err)
	}

	// Reusing verification token returns 410 Gone
	recVerifyReuse := env.serve(httptest.NewRequest(http.MethodGet, verifyURL, nil))
	if recVerifyReuse.Code != http.StatusGone {
		t.Fatalf("reused verification token: got %d, want 410", recVerifyReuse.Code)
	}

	// 4. GET /login -> POST /login (also test open-redirect next sanitization)
	recLoginGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/login?verify=sent&next=//evil.example/steal", nil))
	if recLoginGet.Code != http.StatusOK {
		t.Fatalf("GET /login: got %d", recLoginGet.Code)
	}
	if !strings.Contains(recLoginGet.Body.String(), "Verification email sent") {
		t.Fatalf("expected verify_sent notice on login page")
	}
	loginCSRFCookie := cookieByName(recLoginGet.Result().Cookies(), auth.CSRFCookieName)
	loginCSRF := extractCSRFInput(t, recLoginGet.Body.String())

	loginForm := url.Values{
		"csrf_token": {loginCSRF},
		"email":      {email},
		"password":   {pw1},
		"next":       {"https://evil.example/phish"},
	}
	reqLoginPost := httptest.NewRequest(http.MethodPost, base+"/login", strings.NewReader(loginForm.Encode()))
	reqLoginPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqLoginPost.Header.Set("Origin", base)
	reqLoginPost.RemoteAddr = "198.51.100.10:12345"
	reqLoginPost.AddCookie(loginCSRFCookie)
	recLoginPost := env.serve(reqLoginPost)
	if recLoginPost.Code != http.StatusSeeOther || recLoginPost.Header().Get("Location") != "/" {
		t.Fatalf("POST /login: got %d loc=%q, want 303 /", recLoginPost.Code, recLoginPost.Header().Get("Location"))
	}

	// Verify __Host-metis_session and __Host-metis_csrf attributes
	sessCookie := cookieByName(recLoginPost.Result().Cookies(), auth.SessionCookieName)
	csrfCookie := cookieByName(recLoginPost.Result().Cookies(), auth.CSRFCookieName)
	if sessCookie == nil || sessCookie.Value == "" {
		t.Fatal("missing __Host-metis_session cookie on login")
	}
	if !sessCookie.Secure || !sessCookie.HttpOnly || sessCookie.SameSite != http.SameSiteLaxMode || sessCookie.Path != "/" || sessCookie.Domain != "" {
		t.Fatalf("unexpected __Host-metis_session attributes: %+v", sessCookie)
	}
	if csrfCookie == nil || csrfCookie.HttpOnly || !csrfCookie.Secure || csrfCookie.SameSite != http.SameSiteLaxMode || csrfCookie.Path != "/" {
		t.Fatalf("unexpected __Host-metis_csrf attributes: %+v", csrfCookie)
	}

	// 5. Authenticated GET / redirects 303 to default workspace /w/{ws}/home -> 200 OK
	reqHome := httptest.NewRequest(http.MethodGet, base+"/", nil)
	reqHome.AddCookie(sessCookie)
	recHomeRedirect := env.serve(reqHome)
	if recHomeRedirect.Code != http.StatusSeeOther || !strings.HasSuffix(recHomeRedirect.Header().Get("Location"), "/home") {
		t.Fatalf("authenticated GET /: got %d loc=%q, want 303 /w/.../home", recHomeRedirect.Code, recHomeRedirect.Header().Get("Location"))
	}
	reqHomePage := httptest.NewRequest(http.MethodGet, base+recHomeRedirect.Header().Get("Location"), nil)
	reqHomePage.AddCookie(sessCookie)
	recHome := env.serve(reqHomePage)
	if recHome.Code != http.StatusOK {
		t.Fatalf("authenticated GET %s: got %d", reqHomePage.URL.Path, recHome.Code)
	}
	if !strings.Contains(recHome.Body.String(), "Alice") {
		t.Fatalf("expected user greeting on authenticated workspace home")
	}
	if cc := recHome.Header().Get("Cache-Control"); cc != "no-store" {
		t.Fatalf("expected Cache-Control: no-store on workspace home, got %q", cc)
	}

	// 6. POST /logout without CSRF fails 403; with CSRF revokes session + Clear-Site-Data
	reqLogoutBad := httptest.NewRequest(http.MethodPost, base+"/logout", nil)
	reqLogoutBad.AddCookie(sessCookie)
	recLogoutBad := env.serve(reqLogoutBad)
	if recLogoutBad.Code != http.StatusForbidden {
		t.Fatalf("POST /logout without CSRF: got %d, want 403", recLogoutBad.Code)
	}

	logoutForm := url.Values{"csrf_token": {csrfCookie.Value}}
	reqLogout := httptest.NewRequest(http.MethodPost, base+"/logout", strings.NewReader(logoutForm.Encode()))
	reqLogout.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqLogout.Header.Set("Origin", base)
	reqLogout.AddCookie(sessCookie)
	reqLogout.AddCookie(csrfCookie)
	recLogout := env.serve(reqLogout)
	if recLogout.Code != http.StatusSeeOther || recLogout.Header().Get("Location") != "/login" {
		t.Fatalf("POST /logout: got %d loc=%q, want 303 /login", recLogout.Code, recLogout.Header().Get("Location"))
	}
	if csd := recLogout.Header().Get("Clear-Site-Data"); csd != `"cache", "cookies", "storage"` {
		t.Fatalf("unexpected Clear-Site-Data: %q", csd)
	}

	// Old session cookie is now revoked
	reqHomeAfterLogout := httptest.NewRequest(http.MethodGet, base+"/", nil)
	reqHomeAfterLogout.AddCookie(sessCookie)
	recHomeAfterLogout := env.serve(reqHomeAfterLogout)
	if recHomeAfterLogout.Code != http.StatusSeeOther || recHomeAfterLogout.Header().Get("Location") != "/login" {
		t.Fatalf("GET / after logout: got %d loc=%q, want 303 /login", recHomeAfterLogout.Code, recHomeAfterLogout.Header().Get("Location"))
	}

	// 7. Password reset flow -> expired & reuse token -> 410
	recResetGet := env.serve(httptest.NewRequest(http.MethodGet, base+"/password-reset", nil))
	resetCSRFCookie := cookieByName(recResetGet.Result().Cookies(), auth.CSRFCookieName)
	resetCSRF := extractCSRFInput(t, recResetGet.Body.String())

	// Create one reset request that we'll let expire
	resetForm := url.Values{"csrf_token": {resetCSRF}, "email": {email}}
	reqReset1 := httptest.NewRequest(http.MethodPost, base+"/password-reset", strings.NewReader(resetForm.Encode()))
	reqReset1.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqReset1.Header.Set("Origin", base)
	reqReset1.RemoteAddr = "198.51.100.20:1111"
	reqReset1.AddCookie(resetCSRFCookie)
	recReset1 := env.serve(reqReset1)
	if recReset1.Code != http.StatusSeeOther || recReset1.Header().Get("Location") != "/login?reset=sent" {
		t.Fatalf("POST /password-reset: got %d loc=%q", recReset1.Code, recReset1.Header().Get("Location"))
	}
	if claimed, err := env.jobs.RunOnce(context.Background(), "test-worker"); err != nil || !claimed {
		t.Fatalf("expected expired reset send_email job: claimed=%v err=%v", claimed, err)
	}
	captured = env.mailer.GetCaptured()
	expiredResetURL := linkURLRe.FindString(captured[len(captured)-1].TextBody)

	// Advance 31m -> expired token returns 410
	env.advance(31 * time.Minute)
	parsedExpired, _ := url.Parse(expiredResetURL)
	expiredTok := parsedExpired.Query().Get("token")
	confirmExpForm := url.Values{"csrf_token": {resetCSRF}, "token": {expiredTok}, "password": {pw2}}
	reqConfirmExp := httptest.NewRequest(http.MethodPost, base+"/password-reset/confirm", strings.NewReader(confirmExpForm.Encode()))
	reqConfirmExp.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqConfirmExp.Header.Set("Origin", base)
	reqConfirmExp.AddCookie(resetCSRFCookie)
	recConfirmExp := env.serve(reqConfirmExp)
	if recConfirmExp.Code != http.StatusGone {
		t.Fatalf("expired reset token: got %d, want 410", recConfirmExp.Code)
	}

	// Request a fresh reset token and use it validly
	reqReset2 := httptest.NewRequest(http.MethodPost, base+"/password-reset", strings.NewReader(resetForm.Encode()))
	reqReset2.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqReset2.Header.Set("Origin", base)
	reqReset2.RemoteAddr = "198.51.100.20:1111"
	reqReset2.AddCookie(resetCSRFCookie)
	env.serve(reqReset2)
	if claimed, err := env.jobs.RunOnce(context.Background(), "test-worker"); err != nil || !claimed {
		t.Fatalf("expected valid reset send_email job: claimed=%v err=%v", claimed, err)
	}
	captured = env.mailer.GetCaptured()
	validResetURL := linkURLRe.FindString(captured[len(captured)-1].TextBody)

	recConfirmGet := env.serve(httptest.NewRequest(http.MethodGet, validResetURL, nil))
	if recConfirmGet.Code != http.StatusOK {
		t.Fatalf("GET %s: got %d", validResetURL, recConfirmGet.Code)
	}
	confirmCSRFCookie := cookieByName(recConfirmGet.Result().Cookies(), auth.CSRFCookieName)
	confirmCSRF := extractCSRFInput(t, recConfirmGet.Body.String())
	parsedValid, _ := url.Parse(validResetURL)
	validTok := parsedValid.Query().Get("token")

	confirmForm := url.Values{"csrf_token": {confirmCSRF}, "token": {validTok}, "password": {pw2}}
	reqConfirmPost := httptest.NewRequest(http.MethodPost, base+"/password-reset/confirm", strings.NewReader(confirmForm.Encode()))
	reqConfirmPost.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqConfirmPost.Header.Set("Origin", base)
	reqConfirmPost.AddCookie(confirmCSRFCookie)
	recConfirmPost := env.serve(reqConfirmPost)
	if recConfirmPost.Code != http.StatusSeeOther || recConfirmPost.Header().Get("Location") != "/login?reset=done" {
		t.Fatalf("POST /password-reset/confirm: got %d loc=%q", recConfirmPost.Code, recConfirmPost.Header().Get("Location"))
	}

	// Reusing the reset token returns 410 Gone
	reqConfirmReuse := httptest.NewRequest(http.MethodPost, base+"/password-reset/confirm", strings.NewReader(confirmForm.Encode()))
	reqConfirmReuse.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	reqConfirmReuse.Header.Set("Origin", base)
	reqConfirmReuse.AddCookie(confirmCSRFCookie)
	recConfirmReuse := env.serve(reqConfirmReuse)
	if recConfirmReuse.Code != http.StatusGone {
		t.Fatalf("reused reset token: got %d, want 410", recConfirmReuse.Code)
	}

	// Password reset rate limit (3/h, burst 3): at t=31m, reqReset2 consumed 1 token,
	// so 2 more succeed and the 3rd immediate request returns 429 + Retry-After.
	for i := 0; i < 3; i++ {
		reqR := httptest.NewRequest(http.MethodPost, base+"/password-reset", strings.NewReader(resetForm.Encode()))
		reqR.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reqR.Header.Set("Origin", base)
		reqR.RemoteAddr = "198.51.100.20:1111"
		reqR.AddCookie(resetCSRFCookie)
		recR := env.serve(reqR)
		if i < 2 && recR.Code != http.StatusSeeOther {
			t.Fatalf("password reset %d within burst should succeed, got %d", i+2, recR.Code)
		}
		if i == 2 {
			if recR.Code != http.StatusTooManyRequests || recR.Header().Get("Retry-After") == "" {
				t.Fatalf("4th password reset within burst: got %d Retry-After=%q, want 429", recR.Code, recR.Header().Get("Retry-After"))
			}
		}
	}

	// 8. 11th failed login from IP returns 429 + Retry-After (5 burst + 5 spaced by 6s = 10/min)
	attackerIP := "203.0.113.55:4444"
	for attempt := 1; attempt <= 10; attempt++ {
		if attempt > 5 {
			env.advance(6 * time.Second)
		}
		badLoginForm := url.Values{
			"csrf_token": {loginCSRF},
			"email":      {email},
			"password":   {"wrong-password-attempt-99"},
		}
		reqFail := httptest.NewRequest(http.MethodPost, base+"/login", strings.NewReader(badLoginForm.Encode()))
		reqFail.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		reqFail.Header.Set("Origin", base)
		reqFail.RemoteAddr = attackerIP
		reqFail.AddCookie(loginCSRFCookie)
		recFail := env.serve(reqFail)
		if attempt < 10 && recFail.Code != http.StatusUnauthorized {
			t.Fatalf("failed login attempt %d: got %d, want 401", attempt, recFail.Code)
		}
		if attempt == 10 && recFail.Code != http.StatusLocked {
			t.Fatalf("10th failed login attempt (account lockout): got %d, want 423", recFail.Code)
		}
	}
	badLoginForm := url.Values{
		"csrf_token": {loginCSRF},
		"email":      {email},
		"password":   {"wrong-password-attempt-99"},
	}
	req11 := httptest.NewRequest(http.MethodPost, base+"/login", strings.NewReader(badLoginForm.Encode()))
	req11.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req11.Header.Set("Origin", base)
	req11.RemoteAddr = attackerIP
	req11.AddCookie(loginCSRFCookie)
	rec11 := env.serve(req11)
	if rec11.Code != http.StatusTooManyRequests {
		t.Fatalf("11th login attempt: got %d, want 429", rec11.Code)
	}
	if rec11.Header().Get("Retry-After") == "" {
		t.Fatal("11th login 429 response missing Retry-After header")
	}

	// Verify logs never leaked passwords, cookies, or query tokens
	logs := env.logBuf.String()
	for _, secret := range []string{pw1, pw2, sessCookie.Value, validTok, expiredTok, "csrf_token="} {
		if strings.Contains(logs, secret) {
			t.Fatalf("structured log leaked sensitive value %q", secret)
		}
	}
}

func TestStandaloneInProcessZeroPort(t *testing.T) {
	env := newTestEnv(t, false, true)

	// Zero TCP port opened: dispatch directly via Handler().ServeHTTP without cookies.
	req := httptest.NewRequest(http.MethodGet, "wails://wails.localhost/", nil)
	rec := env.serve(req)
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != "/w/local/home" {
		t.Fatalf("standalone GET /: got %d loc=%q, want 303 /w/local/home", rec.Code, rec.Header().Get("Location"))
	}
	recHome := env.serve(httptest.NewRequest(http.MethodGet, "wails://wails.localhost"+rec.Header().Get("Location"), nil))
	if recHome.Code != http.StatusOK {
		t.Fatalf("standalone GET /w/local/home: got %d, want 200; body=%s", recHome.Code, recHome.Body.String())
	}
	body := recHome.Body.String()
	if !strings.Contains(body, "Local") || !strings.Contains(body, "Personal") {
		t.Fatalf("expected standalone Local greeting and Personal workspace on /w/local/home, got:\n%s", body)
	}
	if strings.Contains(body, `action="/logout"`) {
		t.Fatal("standalone mode should not render logout form")
	}
}

func TestMiddlewareStaticHealthReadyzMetrics(t *testing.T) {
	env := newTestEnv(t, false, false)

	// 1. /healthz + X-Request-Id UUIDv7 + Security Headers (prod)
	recHealth := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/healthz", nil))
	if recHealth.Code != http.StatusOK || recHealth.Body.String() != "ok" {
		t.Fatalf("GET /healthz: got %d body=%q", recHealth.Code, recHealth.Body.String())
	}
	reqID := recHealth.Header().Get("X-Request-Id")
	if !ids.IsValid(reqID) {
		t.Fatalf("expected valid UUIDv7 X-Request-Id, got %q", reqID)
	}
	if csp := recHealth.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "default-src 'none'") || !strings.Contains(csp, "frame-ancestors 'none'") {
		t.Fatalf("unexpected CSP header: %q", csp)
	}
	if hsts := recHealth.Header().Get("Strict-Transport-Security"); hsts == "" {
		t.Fatal("expected HSTS header in non-dev mode")
	}
	if rp := recHealth.Header().Get("Referrer-Policy"); rp != "no-referrer" {
		t.Fatalf("expected no-referrer on public route, got %q", rp)
	}
	for _, formPath := range []string{"/login", "/signup", "/password-reset", "/password-reset/confirm", "/invites/tok123"} {
		recForm := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com"+formPath, nil))
		if rp := recForm.Header().Get("Referrer-Policy"); rp != "strict-origin-when-cross-origin" {
			t.Fatalf("GET %s Referrer-Policy = %q, want strict-origin-when-cross-origin", formPath, rp)
		}
	}

	// 2. /readyz -> 200 JSON
	recReady := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/readyz", nil))
	if recReady.Code != http.StatusOK {
		t.Fatalf("GET /readyz: got %d body=%s", recReady.Code, recReady.Body.String())
	}
	var rz readyzResponse
	if err := json.Unmarshal(recReady.Body.Bytes(), &rz); err != nil {
		t.Fatalf("unmarshal /readyz: %v", err)
	}
	if rz.Status != "ready" || rz.Checks["db"] != "ok" || rz.Checks["fts5"] != "ok" || rz.Checks["migrations"] != "ok" {
		t.Fatalf("unexpected /readyz response: %+v", rz)
	}

	// 3. Static asset serving with ETag, Cache-Control, 304 Not Modified, and gzip > 1 KB
	reqCSS := httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/app.css", nil)
	reqCSS.Header.Set("Accept-Encoding", "gzip")
	recCSS := env.serve(reqCSS)
	if recCSS.Code != http.StatusOK {
		t.Fatalf("GET /static/app.css: got %d", recCSS.Code)
	}
	if recCSS.Header().Get("Cache-Control") != "no-cache" {
		t.Fatalf("expected Cache-Control: no-cache on app.css, got %q", recCSS.Header().Get("Cache-Control"))
	}
	if recCSS.Header().Get("Content-Encoding") != "gzip" {
		t.Fatalf("expected gzip Content-Encoding for app.css (>1 KB), got %q", recCSS.Header().Get("Content-Encoding"))
	}
	gr, err := gzip.NewReader(bytes.NewReader(recCSS.Body.Bytes()))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	cssBytes, err := io.ReadAll(gr)
	_ = gr.Close()
	if err != nil || !strings.Contains(string(cssBytes), "--bg-canvas") {
		t.Fatalf("unexpected gunzipped app.css content: err=%v len=%d", err, len(cssBytes))
	}
	etag := recCSS.Header().Get("ETag")
	if etag == "" {
		t.Fatal("missing ETag on /static/app.css")
	}

	reqCSS304 := httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/app.css", nil)
	reqCSS304.Header.Set("If-None-Match", etag)
	recCSS304 := env.serve(reqCSS304)
	if recCSS304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match on /static/app.css: got %d, want 304", recCSS304.Code)
	}

	// Font static asset cache policy (immutable 1y)
	env.server.static["/static/fonts/inter.woff2"] = staticAsset{
		data:        []byte("woff2-bytes"),
		contentType: "font/woff2",
		etag:        `"font1"`,
		immutable:   true,
	}
	recFont := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/fonts/inter.woff2", nil))
	if recFont.Code != http.StatusOK || recFont.Header().Get("Cache-Control") != "public, max-age=31536000, immutable" {
		t.Fatalf("unexpected font response: code=%d cc=%q", recFont.Code, recFont.Header().Get("Cache-Control"))
	}

	// 4. Panic recovery (HTML & JSON, cause-free 500)
	if err := env.server.handleFunc("GET /test-panic", CapPublic, func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-internal-secret-dsn")
	}); err != nil {
		t.Fatal(err)
	}
	if err := env.server.handleFunc("GET /api/v1/test-panic", CapPublic, func(w http.ResponseWriter, r *http.Request) {
		panic("sensitive-internal-secret-dsn")
	}); err != nil {
		t.Fatal(err)
	}

	recPanicHTML := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/test-panic", nil))
	if recPanicHTML.Code != http.StatusInternalServerError || strings.Contains(recPanicHTML.Body.String(), "sensitive-internal-secret-dsn") {
		t.Fatalf("panic HTML leak or bad status: code=%d body=%s", recPanicHTML.Code, recPanicHTML.Body.String())
	}

	recPanicJSON := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/api/v1/test-panic", nil))
	if recPanicJSON.Code != http.StatusInternalServerError || strings.Contains(recPanicJSON.Body.String(), "sensitive-internal-secret-dsn") {
		t.Fatalf("panic JSON leak or bad status: code=%d body=%s", recPanicJSON.Code, recPanicJSON.Body.String())
	}
	var panicProb Problem
	if err := json.Unmarshal(recPanicJSON.Body.Bytes(), &panicProb); err != nil || panicProb.Code != "internal" || !panicProb.Retryable {
		t.Fatalf("unexpected panic Problem JSON: %+v (err=%v)", panicProb, err)
	}

	// 5. 256 KB JSON body cap -> 413 Problem JSON
	if err := env.server.handleFunc("POST /api/v1/test-cap", CapPublic, func(w http.ResponseWriter, r *http.Request) {
		if _, ok := env.server.readLimitedJSON(w, r); !ok {
			return
		}
		w.WriteHeader(http.StatusOK)
	}); err != nil {
		t.Fatal(err)
	}
	oversized := bytes.Repeat([]byte("a"), maxJSONBodyBytes+10)
	reqBig := httptest.NewRequest(http.MethodPost, "https://metis.example.com/api/v1/test-cap", bytes.NewReader(oversized))
	reqBig.Header.Set("Content-Type", "application/json")
	recBig := env.serve(reqBig)
	if recBig.Code != http.StatusRequestEntityTooLarge {
		t.Fatalf("oversized JSON body: got %d, want 413", recBig.Code)
	}

	// 6. AdminHandler exposes /metrics and /debug/pprof while Handler() does not
	recMetricsApp := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/metrics", nil))
	if recMetricsApp.Code == http.StatusOK && strings.Contains(recMetricsApp.Body.String(), "metis_http_requests_total") {
		t.Fatal("/metrics must not be exposed on main Handler()")
	}

	recMetricsAdmin := httptest.NewRecorder()
	env.server.AdminHandler().ServeHTTP(recMetricsAdmin, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if recMetricsAdmin.Code != http.StatusOK {
		t.Fatalf("AdminHandler /metrics: got %d", recMetricsAdmin.Code)
	}
	metricsBody := recMetricsAdmin.Body.String()
	for _, metricName := range []string{"metis_http_requests_total", "metis_http_request_duration_seconds", "metis_build_info"} {
		if !strings.Contains(metricsBody, metricName) {
			t.Fatalf("expected metric %s in /metrics output:\n%s", metricName, metricsBody)
		}
	}

	recPprof := httptest.NewRecorder()
	env.server.AdminHandler().ServeHTTP(recPprof, httptest.NewRequest(http.MethodGet, "/debug/pprof/", nil))
	if recPprof.Code != http.StatusOK {
		t.Fatalf("AdminHandler /debug/pprof/: got %d", recPprof.Code)
	}
}
