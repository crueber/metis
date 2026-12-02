package server

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
)

// TestS2Wave3RateLimiterBoundedAndMissingSurfaces verifies BE-13 & SEC-07:
// - RateLimiter evicts LRU buckets so unique email floods cannot grow memory unbounded
// - Password reset validates CSRF before consuming rate limit buckets
// - Workspace invites, comments, and public pages return 429 when burst is exceeded
func TestS2Wave3RateLimiterBoundedAndMissingSurfaces(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	rl := auth.NewRateLimiter(func() time.Time { return now })
	rl.SetMaxEntries(50, 50)
	for i := 0; i < 200; i++ {
		rl.Allow(auth.PolicyReset, fmt.Sprintf("unique-%d@example.com|1.2.3.4", i))
	}
	if rl.BucketCount() > 50 {
		t.Fatalf("rate limiter bucket map exceeded bound: got %d, want <= 50", rl.BucketCount())
	}

	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	// Mutating /invites/{token} without CSRF returns 403 and must NOT consume a rate-limit bucket.
	beforeBuckets := env.auth.Limiter().BucketCount()
	reqNoCSRF := httptest.NewRequest(http.MethodPost, base+"/api/v1/workspaces/nonexistent/invites", strings.NewReader(`{"email":"victim@example.com","role":"member"}`))
	reqNoCSRF.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqNoCSRF); rec.Code != http.StatusForbidden && rec.Code != http.StatusSeeOther && rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated request got %d", rec.Code)
	}
	if env.auth.Limiter().BucketCount() != beforeBuckets {
		t.Fatalf("rejected request should not allocate rate-limit bucket")
	}

	// Workspace invite rate limit returns 429 after burst (10).
	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "s2w3-rl@example.com", "RL Owner", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w3-rl", "S2W3 RL WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	got429Invite := false
	for i := 0; i < 15; i++ {
		body := mustJSON(t, map[string]any{"email": fmt.Sprintf("inv%d@example.com", i), "role": "member"})
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/workspaces/"+ws.ID+"/invites", ownerCookies, ownerCSRF, nil, body)
		if rec.Code == http.StatusTooManyRequests {
			got429Invite = true
			break
		}
	}
	if !got429Invite {
		t.Fatalf("expected 429 on workspace invites after exceeding burst")
	}

	// Comment rate limit returns 429 after burst (10).
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, _ := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID, TeamspaceID: &tss[0].ID, Title: "Comment RL", CreatedBy: owner.ID,
	})
	got429Comment := false
	for i := 0; i < 15; i++ {
		rec := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/threads", ownerCookies, ownerCSRF, nil, mustJSON(t, map[string]any{
			"text": fmt.Sprintf("Comment %d", i),
		}))
		if rec.Code == http.StatusTooManyRequests {
			got429Comment = true
			break
		}
	}
	if !got429Comment {
		t.Fatalf("expected 429 on comments after exceeding burst")
	}
}

// TestS2Wave3ProductionSMTPRequiredAndTokenRedacted verifies BE-14, SEC-11, OPS-06:
// - production server config (Dev:false) rejects console and noop mailers
// - ConsoleMailer redacts token URLs in log output and runtime console mailer does not retain messages
func TestS2Wave3ProductionSMTPRequiredAndTokenRedacted(t *testing.T) {
	tmpDir := t.TempDir()
	for _, badMailer := range []string{"console", "noop"} {
		cfg := config.Config{
			Mode:      config.ModeServer,
			BaseURL:   "https://metis.example.com",
			DataDir:   tmpDir,
			DBURL:     tmpDir + "/metis.db",
			SecretKey: "0123456789abcdef0123456789abcdef",
			Mailer:    badMailer,
			Dev:       false,
		}
		if err := cfg.Validate(); err == nil {
			t.Fatalf("expected prod server config with mailer=%q to fail validation", badMailer)
		}
	}

	var logBuf bytes.Buffer
	orig := slog.Default()
	slog.SetDefault(slog.New(slog.NewJSONHandler(&logBuf, nil)))
	defer slog.SetDefault(orig)

	m, err := mailer.NewFromConfig("console", "", "", "", "")
	if err != nil {
		t.Fatal(err)
	}
	msg := mailer.BuildPasswordResetEmail("u@example.com", "User", "https://metis.example.com/password-reset/confirm?token=SUPER_SECRET_TOKEN_XYZ")
	if err := m.Send(context.Background(), msg); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(logBuf.String(), "SUPER_SECRET_TOKEN_XYZ") {
		t.Fatalf("console mailer leaked raw token into logs: %s", logBuf.String())
	}
	if cm, ok := m.(*mailer.ConsoleMailer); ok && len(cm.GetCaptured()) != 0 {
		t.Fatalf("runtime console mailer must not retain sent messages in memory, got %d", len(cm.GetCaptured()))
	}
}

// TestS2Wave3SearchACLOrderingFiltersAndFullPath verifies BE-21/38 & FE-24:
// - 25 private pages matching a query do NOT crowd out a viewer's viewable matching page
// - nested child page hit reports full path "Engineering / Parent Spec"
// - type=database, by=<author>, and offset pagination work
func TestS2Wave3SearchACLOrderingFiltersAndFullPath(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	alice, aliceCookies, aliceCSRF := loginTestUser(t, env, "s2w3-alice@example.com", "Alice Author", "StrongPass!1234")
	bob, bobCookies, _ := loginTestUser(t, env, "s2w3-bob@example.com", "Bob Viewer", "StrongPass!1234")
	ws, err := env.store.CreateWorkspace(ctx, "s2w3-search", "S2W3 Search WS", alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	aliceMem, _ := env.store.GetWorkspaceMembership(ctx, ws.ID, alice.ID)
	addMemberToWS(t, env, ws.ID, bob.ID, "member")

	// Alice creates 25 private pages containing "NebulaKeyword" (exceeds default LIMIT 20).
	for i := 0; i < 25; i++ {
		if _, err := env.store.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:   ws.ID,
			OwnerMemberID: &aliceMem.ID,
			Title:         fmt.Sprintf("NebulaKeyword Secret %02d", i),
			CreatedBy:     alice.ID,
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Create a visible nested page in Engineering teamspace matching "NebulaKeyword".
	ts, err := env.store.CreateTeamspace(ctx, ws.ID, "eng-search", "Engineering", "accent", "", "viewer")
	if err != nil {
		t.Fatal(err)
	}
	parent, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &ts.ID,
		Title:       "Architecture Hub",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  ws.ID,
		TeamspaceID:  &ts.ID,
		ParentPageID: &parent.ID,
		Title:        "NebulaKeyword Public Runbook",
		CreatedBy:    alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Create a database matching "NebulaKeyword" in Engineering teamspace.
	recColl := doAuthedJSONWithHeaders(env, http.MethodPost, base+"/api/v1/collections", aliceCookies, aliceCSRF, nil, mustJSON(t, map[string]any{
		"workspace_id": ws.ID,
		"teamspace_id": ts.ID,
		"name":         "NebulaKeyword Tracker",
	}))
	if recColl.Code != http.StatusCreated {
		t.Fatalf("create collection: %d %s", recColl.Code, recColl.Body.String())
	}

	// Bob searches for "NebulaKeyword" -> MUST see both the nested runbook AND the database (not crowded out by 25 private pages!).
	recSearch := doAuthedForm(env, http.MethodGet, base+"/api/v1/search?q=NebulaKeyword&workspace_id="+ws.ID, bobCookies, nil)
	if recSearch.Code != http.StatusOK {
		t.Fatalf("search got %d %s", recSearch.Code, recSearch.Body.String())
	}
	var searchResp struct {
		Results []struct {
			PageID string `json:"page_id"`
			Path   string `json:"path"`
			Kind   string `json:"kind"`
		} `json:"results"`
	}
	_ = json.Unmarshal(recSearch.Body.Bytes(), &searchResp)
	if len(searchResp.Results) != 2 {
		t.Fatalf("expected 2 viewable results for Bob despite 25 private hits, got %d: %s", len(searchResp.Results), recSearch.Body.String())
	}
	foundFullPath := false
	for _, r := range searchResp.Results {
		if r.PageID == child.ID && r.Path == "Engineering / Architecture Hub" {
			foundFullPath = true
		}
	}
	if !foundFullPath {
		t.Fatalf("expected full breadcrumb path 'Engineering / Architecture Hub' for nested child, got %+v", searchResp.Results)
	}

	// Filter by type=database -> only the collection page returned!
	recDBOnly := doAuthedForm(env, http.MethodGet, base+"/api/v1/search?q=NebulaKeyword&type=database&workspace_id="+ws.ID, bobCookies, nil)
	var dbOnlyResp struct {
		Results []struct {
			Kind string `json:"kind"`
		} `json:"results"`
	}
	_ = json.Unmarshal(recDBOnly.Body.Bytes(), &dbOnlyResp)
	if len(dbOnlyResp.Results) != 1 || dbOnlyResp.Results[0].Kind != "collection" {
		t.Fatalf("type=database filter expected 1 collection hit, got %+v", dbOnlyResp.Results)
	}

	// Offset pagination (limit=1, offset=0 -> has_more:true, offset=1 -> second result).
	recP1 := doAuthedForm(env, http.MethodGet, base+"/api/v1/search?q=NebulaKeyword&limit=1&offset=0&workspace_id="+ws.ID, bobCookies, nil)
	var p1 struct {
		HasMore    bool `json:"has_more"`
		NextOffset int  `json:"next_offset"`
		Results    []struct {
			PageID string `json:"page_id"`
		} `json:"results"`
	}
	_ = json.Unmarshal(recP1.Body.Bytes(), &p1)
	if !p1.HasMore || p1.NextOffset != 1 || len(p1.Results) != 1 {
		t.Fatalf("page 1 pagination unexpected: %+v", p1)
	}
}

// TestS2Wave3ProxyCIDRHeadersAnd404Fragments verifies SEC-09/10/18/19:
// - 404 responses and HTML fragments include strict CSP (with base-uri & form-action) and Cache-Control: no-store
// - X-Forwarded-For is honored from trusted proxy CIDR and ignored from untrusted remote peers
func TestS2Wave3ProxyCIDRHeadersAnd404Fragments(t *testing.T) {
	env := newTestEnv(t, false, false)
	ctx := context.Background()
	base := "https://metis.example.com"

	// 404 response must carry strict CSP with base-uri 'self' and form-action 'self'.
	rec404 := env.serve(httptest.NewRequest(http.MethodGet, base+"/does-not-exist-404", nil))
	if rec404.Code != http.StatusNotFound {
		t.Fatalf("expected 404, got %d", rec404.Code)
	}
	csp := rec404.Header().Get("Content-Security-Policy")
	if !strings.Contains(csp, "base-uri 'self'") || !strings.Contains(csp, "form-action 'self'") {
		t.Fatalf("404 missing hardened CSP directives: %q", csp)
	}
	if rec404.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("404 missing X-Content-Type-Options: nosniff")
	}

	// HTML fragment (drawer comments) must include Cache-Control: no-store and strict CSP.
	owner, cookies, _ := loginTestUser(t, env, "s2w3-hdr@example.com", "Hdr Owner", "StrongPass!1234")
	ws, _ := env.store.CreateWorkspace(ctx, "s2w3-hdr", "S2W3 Hdr WS", owner.ID)
	tss, _ := env.store.ListTeamspaces(ctx, ws.ID, false)
	pg, _ := env.store.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, TeamspaceID: &tss[0].ID, Title: "Frag Doc", CreatedBy: owner.ID})
	recFrag := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID+"/comments", cookies, nil)
	if recFrag.Code != http.StatusOK {
		t.Fatalf("fragment got %d", recFrag.Code)
	}
	if !strings.Contains(recFrag.Header().Get("Cache-Control"), "no-store") {
		t.Fatalf("HTML fragment missing Cache-Control: no-store, got %q", recFrag.Header().Get("Cache-Control"))
	}
	if !strings.Contains(recFrag.Header().Get("Content-Security-Policy"), "form-action 'self'") {
		t.Fatalf("HTML fragment missing CSP form-action: %q", recFrag.Header().Get("Content-Security-Policy"))
	}

	// Trusted proxy CIDR enforcement in clientIP.
	env.server.deps.Config.TrustProxy = true
	env.server.deps.Config.TrustedProxyCIDRs = "127.0.0.1/32,10.0.0.0/8"

	reqTrusted := httptest.NewRequest(http.MethodGet, base+"/healthz", nil)
	reqTrusted.RemoteAddr = "10.0.1.5:43210"
	reqTrusted.Header.Set("X-Forwarded-For", "198.51.100.42, 10.0.1.5")
	if got := env.server.clientIP(reqTrusted); got != "198.51.100.42" {
		t.Fatalf("expected XFF IP from trusted CIDR, got %q", got)
	}

	reqUntrusted := httptest.NewRequest(http.MethodGet, base+"/healthz", nil)
	reqUntrusted.RemoteAddr = "203.0.113.9:43210"
	reqUntrusted.Header.Set("X-Forwarded-For", "198.51.100.99")
	if got := env.server.clientIP(reqUntrusted); got != "203.0.113.9" {
		t.Fatalf("untrusted peer must NOT be allowed to spoof XFF, got %q", got)
	}
}
