package server

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/ids"
)

func setBookmarkTestHooks(t *testing.T, lookup func(context.Context, string) ([]net.IP, error), dial func(context.Context, string, string) (net.Conn, error)) {
	t.Helper()
	prevLookup := bookmarkLookupIP
	prevDial := bookmarkBaseDialCtx
	bookmarkLookupIP = lookup
	bookmarkBaseDialCtx = dial
	t.Cleanup(func() {
		bookmarkLookupIP = prevLookup
		bookmarkBaseDialCtx = prevDial
	})
}

func decodeBookmarkResp(t *testing.T, rec *httptest.ResponseRecorder) bookmarkUnfurlResponse {
	t.Helper()
	var out bookmarkUnfurlResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &out); err != nil {
		t.Fatalf("decode bookmark response: %v body=%s", err, rec.Body.String())
	}
	return out
}

func TestBookmarkUnfurlAuthCSRFAndRateLimit(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	// 1. Unauthenticated -> 401.
	reqUnauth := httptest.NewRequest(http.MethodPost, base+"/api/v1/bookmarks/unfurl", strings.NewReader(`{"url":"https://example.com"}`))
	reqUnauth.Header.Set("Accept", "application/json")
	reqUnauth.Header.Set("Content-Type", "application/json")
	if rec := env.serve(reqUnauth); rec.Code != http.StatusUnauthorized {
		t.Fatalf("unauthenticated POST bookmark unfurl: got %d, want 401", rec.Code)
	}

	// 2. Valid member, bad/missing CSRF -> 403.
	owner, ownerCookies, ownerCSRF := loginTestUser(t, env, "bm-owner@acme.test", "Bookmark Owner", "StrongPass!12345")
	ws, err := env.store.CreateWorkspace(ctx, "bm-ws", "Bookmark WS", owner.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", ownerCookies, "", map[string]string{"url": "https://example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("missing CSRF: got %d, want 403", rec.Code)
	}
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", ownerCookies, "stale-csrf", map[string]string{"url": "https://example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("stale CSRF: got %d, want 403", rec.Code)
	}

	// 3. Non-member (user with zero workspace memberships) -> 403.
	_, nonMemCookies, nonMemCSRF := loginTestUser(t, env, "bm-nomem@acme.test", "No Membership", "StrongPass!12345")
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", nonMemCookies, nonMemCSRF, map[string]string{"url": "https://example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("non-member: got %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// 4. Workspace guest-only member -> 403.
	guestOnly, guestOnlyCookies, guestOnlyCSRF := loginTestUser(t, env, "bm-ws-guest@acme.test", "WS Guest", "StrongPass!12345")
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'guest', '2026-12-03T12:00:00.000Z', '2026-12-03T12:00:00.000Z');`,
		ids.New(), ws.ID, guestOnly.ID); err != nil {
		t.Fatalf("insert guest membership: %v", err)
	}
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", guestOnlyCookies, guestOnlyCSRF, map[string]string{"url": "https://example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("guest-only workspace member: got %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// 5. OIDC metis_guest -> 403.
	oidcGuestCookies, oidcGuestCSRF := createSessionAndCSRF(t, env, base, "bm-oidc-guest@acme.test", "OIDC Guest", []string{"metis_guest"})
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", oidcGuestCookies, oidcGuestCSRF, map[string]string{"url": "https://example.com"}); rec.Code != http.StatusForbidden {
		t.Fatalf("metis_guest: got %d, want 403 body=%s", rec.Code, rec.Body.String())
	}

	// 6. Rate limiting triggers 429 with Retry-After header.
	setBookmarkTestHooks(t, func(context.Context, string) ([]net.IP, error) {
		return nil, errors.New("dns disabled in rate-limit test")
	}, nil)
	got429 := false
	for i := 0; i < 30; i++ {
		rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", ownerCookies, ownerCSRF, map[string]string{"url": "https://example.com"})
		if rec.Code == http.StatusTooManyRequests {
			if rec.Header().Get("Retry-After") == "" {
				t.Fatalf("429 response missing Retry-After header")
			}
			got429 = true
			break
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("rate limit warmup request %d: got %d body=%s", i, rec.Code, rec.Body.String())
		}
	}
	if !got429 {
		t.Fatalf("expected burst of 30 bookmark unfurl requests to trigger 429")
	}
}

func TestBookmarkUnfurlRejectsInvalidURLs(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	owner, cookies, csrf := loginTestUser(t, env, "bm-invalid@acme.test", "Invalid URL User", "StrongPass!12345")
	if _, err := env.store.CreateWorkspace(context.Background(), "bm-invalid-ws", "Invalid WS", owner.ID); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	// Malformed JSON -> 400.
	reqBadJSON := httptest.NewRequest(http.MethodPost, base+"/api/v1/bookmarks/unfurl", strings.NewReader(`{not-json`))
	reqBadJSON.Header.Set("Origin", base)
	reqBadJSON.Header.Set("Accept", "application/json")
	reqBadJSON.Header.Set("Content-Type", "application/json")
	reqBadJSON.Header.Set("X-CSRF-Token", csrf)
	for _, c := range cookies {
		reqBadJSON.AddCookie(c)
	}
	if rec := env.serve(reqBadJSON); rec.Code != http.StatusBadRequest {
		t.Fatalf("malformed JSON: got %d, want 400", rec.Code)
	}

	// Empty body -> 422.
	if rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, nil); rec.Code != http.StatusUnprocessableEntity {
		t.Fatalf("empty body: got %d, want 422 body=%s", rec.Code, rec.Body.String())
	}

	cases := []struct {
		name string
		url  string
	}{
		{"empty", ""},
		{"whitespace", "   "},
		{"javascript scheme", "javascript:alert(1)"},
		{"file scheme", "file:///etc/passwd"},
		{"data scheme", "data:text/html,<h1>hi</h1>"},
		{"ftp scheme", "ftp://example.com/file"},
		{"userinfo pass", "https://user:pass@example.com/path"},
		{"userinfo user", "https://user@example.com/path"},
		{"no host", "https:///path"},
		{"inner space", "https://example.com/a b"},
		{"control char", "https://example.com/\npath"},
		{"ipv6 zone", "https://[fe80::1%25eth0]/"},
		{"invalid port", "https://example.com:99999/"},
		{"too long", "https://example.com/" + strings.Repeat("a", maxBookmarkURLLen)},
	}
	for _, tc := range cases {
		rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{"url": tc.url})
		if rec.Code != http.StatusUnprocessableEntity {
			t.Errorf("%s (%q): got %d, want 422 body=%s", tc.name, tc.url, rec.Code, rec.Body.String())
			continue
		}
		var prob Problem
		if err := json.Unmarshal(rec.Body.Bytes(), &prob); err != nil {
			t.Errorf("%s: decode problem: %v", tc.name, err)
			continue
		}
		if prob.Code != "validation_failed" || len(prob.Errors) == 0 || prob.Errors[0].Field != "url" {
			t.Errorf("%s: unexpected problem envelope: %+v", tc.name, prob)
		}
	}
}

func TestBookmarkUnfurlSSRFBlockedUnconditionally(t *testing.T) {
	env := newTestEnv(t, false, false)
	// Even with FederationAllowPrivateNetwork enabled, bookmark unfurling MUST block private/loopback/metadata IPs.
	env.server.deps.Config.FederationAllowPrivateNetwork = true
	base := "https://metis.example.com"

	owner, cookies, csrf := loginTestUser(t, env, "bm-ssrf@acme.test", "SSRF Tester", "StrongPass!12345")
	if _, err := env.store.CreateWorkspace(context.Background(), "bm-ssrf-ws", "SSRF WS", owner.ID); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	var internalHits atomic.Int32
	internalSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		internalHits.Add(1)
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><head><title>INTERNAL SECRET</title></head></html>`))
	}))
	defer internalSrv.Close()
	internalURL, _ := url.Parse(internalSrv.URL)

	var dialCalls atomic.Int32
	setBookmarkTestHooks(t, func(_ context.Context, host string) ([]net.IP, error) {
		switch host {
		case "rebind-loopback.example.org":
			return []net.IP{net.ParseIP("127.0.0.1")}, nil
		case "rebind-mixed.example.org":
			return []net.IP{net.ParseIP("93.184.216.34"), net.ParseIP("10.0.0.5")}, nil
		case "rebind-mapped.example.org":
			return []net.IP{net.ParseIP("::ffff:169.254.169.254")}, nil
		case "rebind-cgnat.example.org":
			return []net.IP{net.ParseIP("100.64.0.1")}, nil
		case "rebind-ula.example.org":
			return []net.IP{net.ParseIP("fd00::1")}, nil
		default:
			return nil, errors.New("unexpected DNS lookup for " + host)
		}
	}, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialCalls.Add(1)
		return nil, errors.New("dial must never be called for SSRF-blocked target: " + addr)
	})

	blockedTargets := []struct {
		raw      string
		wantHost string
	}{
		{"http://127.0.0.1:" + internalURL.Port() + "/secret", "127.0.0.1"},
		{"http://10.0.0.5/admin", "10.0.0.5"},
		{"http://172.16.0.1/internal", "172.16.0.1"},
		{"http://192.168.1.1/router", "192.168.1.1"},
		{"http://169.254.169.254/latest/meta-data/", "169.254.169.254"},
		{"http://[::1]:" + internalURL.Port() + "/", "::1"},
		{"http://[::ffff:127.0.0.1]:" + internalURL.Port() + "/", "::ffff:127.0.0.1"},
		{"http://0.0.0.0/", "0.0.0.0"},
		{"http://100.64.0.1/", "100.64.0.1"},
		{"http://203.0.113.1/", "203.0.113.1"},
		{"http://localhost:" + internalURL.Port() + "/", "localhost"},
		{"http://localhost.:8080/", "localhost."},
		{"http://sub.localhost/secret", "sub.localhost"},
		{"http://metadata.google.internal/computeMetadata/v1/", "metadata.google.internal"},
		{"http://secret.internal/", "secret.internal"},
		{"https://rebind-loopback.example.org/", "rebind-loopback.example.org"},
		{"https://rebind-mixed.example.org/", "rebind-mixed.example.org"},
		{"https://rebind-mapped.example.org/", "rebind-mapped.example.org"},
		{"https://rebind-cgnat.example.org/", "rebind-cgnat.example.org"},
		{"https://rebind-ula.example.org/", "rebind-ula.example.org"},
	}

	for _, tc := range blockedTargets {
		rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{"url": tc.raw})
		if rec.Code != http.StatusOK {
			t.Errorf("%s: got %d, want 200 graceful fallback (body=%s)", tc.raw, rec.Code, rec.Body.String())
			continue
		}
		out := decodeBookmarkResp(t, rec)
		if out.Unfurled {
			t.Errorf("%s: expected unfurled=false, got %+v", tc.raw, out)
		}
		if out.Title != tc.wantHost || out.SiteName != tc.wantHost || out.Description != "" {
			t.Errorf("%s: unexpected fallback %+v (want host %q)", tc.raw, out, tc.wantHost)
		}
	}

	if internalHits.Load() != 0 {
		t.Fatalf("internal test server was hit %d times; SSRF block failed", internalHits.Load())
	}
	if dialCalls.Load() != 0 {
		t.Fatalf("dialer was invoked %d times; SSRF block must reject before dialing", dialCalls.Load())
	}
}

func TestBookmarkUnfurlMetadataRedirectBodyCapAndContentType(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	owner, cookies, csrf := loginTestUser(t, env, "bm-meta@acme.test", "Meta User", "StrongPass!12345")
	if _, err := env.store.CreateWorkspace(context.Background(), "bm-meta-ws", "Meta WS", owner.ID); err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}

	var dialedAddr string
	var redirectTargetHits atomic.Int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/og":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!doctype html><html><head>
				<!-- <title>Commented Out Title</title> -->
				<script>var s = "<title>Script Title</title><meta property='og:title' content='Bad'>";</script>
				<style>/* <meta name="description" content="BadStyle"> */</style>
				<meta content='Example &amp; Docs   Guide' property='og:title'>
				<meta property="og:description" content="Line one
					line two &mdash; concise summary.">
				<meta content="Example Site" property="og:site_name">
				<title>Fallback Title</title>
			</head><body><h1>Body</h1></body></html>`))
		case "/title-only":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>  Only Title  </title><meta name="description" content="Meta desc fallback"></head></html>`))
		case "/redirect":
			http.Redirect(w, r, "http://public-bookmark.example.org/final", http.StatusFound)
		case "/final":
			redirectTargetHits.Add(1)
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head><title>Should Not Follow</title></head></html>`))
		case "/json":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"title":"not html"}`))
		case "/huge-after-cap":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><head>" + strings.Repeat("<!-- pad -->", (maxBookmarkBodyBytes/12)+5000) + "<title>Past Two MiB</title></head></html>"))
		case "/huge-before-cap":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte("<html><head><title>Before Two MiB</title></head><body>" + strings.Repeat("x", maxBookmarkBodyBytes+128*1024) + "</body></html>"))
		case "/long-meta":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html><head>` +
				`<meta property="og:title" content="` + strings.Repeat("T", 260) + `">` +
				`<meta property="og:description" content="` + strings.Repeat("D", 500) + `">` +
				`<meta property="og:site_name" content="` + strings.Repeat("S", 120) + `">` +
				`</head></html>`))
		case "/status-500":
			w.Header().Set("Content-Type", "text/html")
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`<html><head><title>Error Page</title></head></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer upstream.Close()
	upURL, _ := url.Parse(upstream.URL)

	// Simulate a public DNS answer (93.184.216.34) so SSRF validation runs completely unmodified,
	// and redirect the dialer at the pinned IP directly to the local httptest listener.
	setBookmarkTestHooks(t, func(_ context.Context, host string) ([]net.IP, error) {
		if host != "public-bookmark.example.org" {
			return nil, errors.New("unexpected host: " + host)
		}
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}, func(ctx context.Context, network, addr string) (net.Conn, error) {
		dialedAddr = addr
		if addr != "93.184.216.34:"+upURL.Port() {
			return nil, errors.New("dialer did not pin validated IP, got " + addr)
		}
		return (&net.Dialer{}).DialContext(ctx, network, upURL.Host)
	})

	// 1. OG tags with reversed attribute order, single quotes, entities, and whitespace collapse.
	rec := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/og",
	})
	if rec.Code != http.StatusOK {
		t.Fatalf("GET /og: got %d body=%s", rec.Code, rec.Body.String())
	}
	og := decodeBookmarkResp(t, rec)
	if !og.Unfurled || og.Title != "Example & Docs Guide" || og.Description != "Line one line two — concise summary." || og.SiteName != "Example Site" {
		t.Fatalf("unexpected OG metadata: %+v", og)
	}
	if dialedAddr != "93.184.216.34:"+upURL.Port() {
		t.Fatalf("expected pinned dial addr, got %q", dialedAddr)
	}

	// 2. <title> + <meta name="description"> fallback when OG tags absent.
	recTitle := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/title-only",
	})
	outTitle := decodeBookmarkResp(t, recTitle)
	if !outTitle.Unfurled || outTitle.Title != "Only Title" || outTitle.Description != "Meta desc fallback" || outTitle.SiteName != "public-bookmark.example.org" {
		t.Fatalf("unexpected title-only metadata: %+v", outTitle)
	}

	// 3. Redirect (302) must NOT be followed.
	recRedir := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/redirect",
	})
	outRedir := decodeBookmarkResp(t, recRedir)
	if outRedir.Unfurled || redirectTargetHits.Load() != 0 {
		t.Fatalf("redirect must not be followed: resp=%+v hits=%d", outRedir, redirectTargetHits.Load())
	}

	// 4. Non-HTML content type -> graceful fallback (unfurled=false).
	recJSON := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/json",
	})
	if outJSON := decodeBookmarkResp(t, recJSON); outJSON.Unfurled {
		t.Fatalf("non-HTML response must return unfurled=false, got %+v", outJSON)
	}

	// 5. >2 MiB body cap: title past cap is ignored; title before cap succeeds cleanly.
	recPast := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/huge-after-cap",
	})
	outPast := decodeBookmarkResp(t, recPast)
	if !outPast.Unfurled || outPast.Title != "public-bookmark.example.org" {
		t.Fatalf("expected title past 2 MiB cap to be ignored, got %+v", outPast)
	}

	recBefore := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/huge-before-cap",
	})
	outBefore := decodeBookmarkResp(t, recBefore)
	if !outBefore.Unfurled || outBefore.Title != "Before Two MiB" {
		t.Fatalf("expected title before 2 MiB cap to succeed, got %+v", outBefore)
	}

	// 6. Rune trimming bounds (title<=200, description<=400, site_name<=80).
	recLong := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/long-meta",
	})
	outLong := decodeBookmarkResp(t, recLong)
	if utf8.RuneCountInString(outLong.Title) != maxBookmarkTitleRunes ||
		utf8.RuneCountInString(outLong.Description) != maxBookmarkDescRunes ||
		utf8.RuneCountInString(outLong.SiteName) != maxBookmarkSiteNameRunes {
		t.Fatalf("unexpected rune lengths: title=%d desc=%d site=%d",
			utf8.RuneCountInString(outLong.Title),
			utf8.RuneCountInString(outLong.Description),
			utf8.RuneCountInString(outLong.SiteName))
	}

	// 7. Non-2xx upstream status -> graceful fallback (unfurled=false).
	rec500 := doAuthedJSON(env, http.MethodPost, base+"/api/v1/bookmarks/unfurl", cookies, csrf, map[string]string{
		"url": "http://public-bookmark.example.org:" + upURL.Port() + "/status-500",
	})
	if out500 := decodeBookmarkResp(t, rec500); out500.Unfurled || out500.Title != "public-bookmark.example.org" {
		t.Fatalf("500 upstream must return unfurled=false fallback, got %+v", out500)
	}
}
