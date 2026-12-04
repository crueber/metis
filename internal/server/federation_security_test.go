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

	"git.packden.us/crueber/metis/internal/store"
)

func TestRemoteSSRFValidationHardening(t *testing.T) {
	t.Parallel()

	blockedWhenDisallowed := []string{
		"https://[::ffff:127.0.0.1]/",
		"https://[::ffff:10.0.0.1]/",
		"https://[::ffff:169.254.169.254]/",
		"https://[::ffff:100.64.0.1]/",
		"https://[::1]/",
		"https://[::]/",
		"https://[fc00::1]/",
		"https://[fd12:3456::1]/",
		"https://[fe80::1]/",
		"https://[fe80::1%25eth0]/",
		"https://[ff02::1]/",
		"https://[64:ff9b::127.0.0.1]/",
		"https://[2002:7f00:1::]/",
		"https://[2001::1]/",
		"https://[2001:db8::1]/",
		"https://100.64.0.1/",
		"https://100.127.255.254/",
		"https://192.0.0.1/",
		"https://192.0.2.1/",
		"https://198.18.0.1/",
		"https://198.19.255.255/",
		"https://198.51.100.1/",
		"https://203.0.113.1/",
		"https://169.254.169.254/",
		"https://0.0.0.0/",
		"https://224.0.0.1/",
		"https://240.0.0.1/",
		"https://255.255.255.255/",
		"https://metadata.google.internal/",
		"https://secret.internal/",
		"https://user:pass@93.184.216.34/",
		"https://93.184.216.34/?q=1",
		"https://93.184.216.34/#frag",
	}
	for _, raw := range blockedWhenDisallowed {
		if _, err := validateRemoteServerURL(raw, false); err == nil {
			t.Errorf("validateRemoteServerURL(%q, false) expected error, got nil", raw)
		}
	}

	// DNS lookup errors and empty results MUST NOT be ignored.
	if _, err := validateRemoteServerURLWithLookup("https://dns-fail.example.org", false, func(string) ([]net.IP, error) {
		return nil, errors.New("lookup failed")
	}); err == nil {
		t.Fatal("expected DNS lookup error to be rejected")
	}
	if _, err := validateRemoteServerURLWithLookup("https://dns-empty.example.org", false, func(string) ([]net.IP, error) {
		return nil, nil
	}); err == nil {
		t.Fatal("expected empty DNS result to be rejected")
	}

	// DNS returning IPv4-mapped IPv6 loopback must be caught after Unmap().
	if _, err := validateRemoteServerURLWithLookup("https://mapped.example.org", false, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("::ffff:127.0.0.1")}, nil
	}); !errors.Is(err, errRemoteSSRFBlocked) {
		t.Fatalf("expected errRemoteSSRFBlocked for mapped IPv6 loopback, got %v", err)
	}

	// Even with allowPrivate=true, non-private/public hosts MUST use https://.
	if _, err := validateRemoteServerURL("http://93.184.216.34", true); err == nil {
		t.Fatal("expected http:// public IP to be rejected even with allowPrivate=true")
	}
	if _, err := validateRemoteServerURL("http://169.254.169.254", true); err == nil {
		t.Fatal("expected http:// link-local IP to be rejected even with allowPrivate=true")
	}
	if _, err := validateRemoteServerURLWithLookup("http://public.example.org", true, func(string) ([]net.IP, error) {
		return []net.IP{net.ParseIP("93.184.216.34")}, nil
	}); err == nil {
		t.Fatal("expected http:// resolving to public IP to be rejected even with allowPrivate=true")
	}

	// Public HTTPS and private/loopback HTTP with allowPrivate=true should succeed.
	for _, okURL := range []string{
		"https://93.184.216.34/",
		"http://127.0.0.1:8080/",
		"http://[::1]:8080/",
		"http://10.20.30.40:8080/",
		"http://[fd00::1]:8080/",
	} {
		if _, err := validateRemoteServerURL(okURL, true); err != nil {
			t.Errorf("validateRemoteServerURL(%q, true) unexpected error: %v", okURL, err)
		}
	}
}

func TestFederationDialerPinsValidatedIPAndBlocksRedirects(t *testing.T) {
	t.Parallel()

	var hitCount atomic.Int32
	var gotHost string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCount.Add(1)
		gotHost = r.Host
		if r.URL.Path == "/redirect" {
			http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("pinned-ok"))
	}))
	defer srv.Close()

	u, _ := url.Parse(srv.URL)
	// Resolve hostname "rebinding.example.test" to 127.0.0.1 at validation time;
	// the system DNS resolver cannot resolve "rebinding.example.test", proving DialContext uses ONLY PinnedAddrs.
	target, err := resolveAndValidateRemoteURLWithLookup("http://rebinding.example.test:"+u.Port(), true, func(host string) ([]net.IP, error) {
		if host != "rebinding.example.test" {
			t.Fatalf("unexpected lookup host %q", host)
		}
		return []net.IP{net.ParseIP("127.0.0.1")}, nil
	})
	if err != nil {
		t.Fatalf("resolveAndValidateRemoteURLWithLookup failed: %v", err)
	}

	client := federationHTTPClientForTarget(target)
	defer client.CloseIdleConnections()

	resp, err := client.Get(target.NormURL + "/ok")
	if err != nil {
		t.Fatalf("pinned client GET failed: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK || hitCount.Load() != 1 || gotHost != "rebinding.example.test:"+u.Port() {
		t.Fatalf("unexpected pinned response: status=%d hits=%d host=%q", resp.StatusCode, hitCount.Load(), gotHost)
	}

	// Redirects must NOT be followed.
	redirResp, err := client.Get(target.NormURL + "/redirect")
	if err != nil {
		t.Fatalf("redirect request failed: %v", err)
	}
	_ = redirResp.Body.Close()
	if redirResp.StatusCode != http.StatusFound {
		t.Fatalf("expected unfollowed 302 redirect, got %d", redirResp.StatusCode)
	}

	// Dialing an unpinned host/port through the pinned transport must be blocked.
	if _, err := client.Get("http://127.0.0.1:" + u.Port() + "/ok"); err == nil {
		t.Fatal("expected pinned transport to reject unpinned target host")
	}
}

func TestRemoteOAuthMetadataValidation(t *testing.T) {
	t.Parallel()

	localEnv := newTestEnv(t, true, false)
	localEnv.server.deps.Config.FederationAllowPrivateNetwork = true

	var metaPayload map[string]any
	metaSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/.well-known/oauth-authorization-server":
			w.Header().Set("Content-Type", "application/json")
			_ = json.NewEncoder(w).Encode(metaPayload)
		case "/oauth/register":
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{"client_id": "cli_test_1"})
		default:
			http.NotFound(w, r)
		}
	}))
	defer metaSrv.Close()

	badPayloads := []struct {
		name string
		meta map[string]any
	}{
		{
			name: "cross-origin authorization_endpoint",
			meta: map[string]any{
				"issuer":                 metaSrv.URL,
				"authorization_endpoint": "https://evil.example/oauth/authorize",
				"registration_endpoint":  metaSrv.URL + "/oauth/register",
				"token_endpoint":         metaSrv.URL + "/oauth/token",
			},
		},
		{
			name: "javascript authorization_endpoint",
			meta: map[string]any{
				"issuer":                 metaSrv.URL,
				"authorization_endpoint": "javascript:alert(1)",
				"registration_endpoint":  metaSrv.URL + "/oauth/register",
				"token_endpoint":         metaSrv.URL + "/oauth/token",
			},
		},
		{
			name: "cross-origin registration_endpoint",
			meta: map[string]any{
				"issuer":                 metaSrv.URL,
				"authorization_endpoint": metaSrv.URL + "/oauth/authorize",
				"registration_endpoint":  "https://evil.example/oauth/register",
				"token_endpoint":         metaSrv.URL + "/oauth/token",
			},
		},
		{
			name: "cross-origin token_endpoint",
			meta: map[string]any{
				"issuer":                 metaSrv.URL,
				"authorization_endpoint": metaSrv.URL + "/oauth/authorize",
				"registration_endpoint":  metaSrv.URL + "/oauth/register",
				"token_endpoint":         "https://evil.example/oauth/token",
			},
		},
		{
			name: "cross-origin issuer",
			meta: map[string]any{
				"issuer":                 "https://evil.example",
				"authorization_endpoint": metaSrv.URL + "/oauth/authorize",
				"registration_endpoint":  metaSrv.URL + "/oauth/register",
				"token_endpoint":         metaSrv.URL + "/oauth/token",
			},
		},
	}

	for _, tc := range badPayloads {
		metaPayload = tc.meta
		if _, err := localEnv.server.StartRemoteOAuthFlow(context.Background(), "Bad Meta", metaSrv.URL, "http://127.0.0.1:9999/cb"); err == nil {
			t.Errorf("%s: expected StartRemoteOAuthFlow to reject metadata", tc.name)
		}
	}

	// Valid same-origin metadata must succeed.
	metaPayload = map[string]any{
		"issuer":                 metaSrv.URL,
		"authorization_endpoint": metaSrv.URL + "/oauth/authorize",
		"registration_endpoint":  metaSrv.URL + "/oauth/register",
		"token_endpoint":         metaSrv.URL + "/oauth/token",
	}
	flow, err := localEnv.server.StartRemoteOAuthFlow(context.Background(), "Good Meta", metaSrv.URL, "http://127.0.0.1:9999/cb")
	if err != nil {
		t.Fatalf("expected valid same-origin metadata to succeed, got %v", err)
	}
	if !strings.HasPrefix(flow.AuthorizeURL, metaSrv.URL+"/oauth/authorize?") {
		t.Fatalf("unexpected AuthorizeURL %q", flow.AuthorizeURL)
	}

	// CompleteRemoteOAuthFlow must reject tampered cross-origin TokenEndpoint.
	tampered := flow
	tampered.TokenEndpoint = "https://evil.example/oauth/token"
	if _, err := localEnv.server.CompleteRemoteOAuthFlow(context.Background(), "user-1", "ws-1", tampered, "code-1", flow.State); err == nil {
		t.Fatal("expected CompleteRemoteOAuthFlow to reject cross-origin TokenEndpoint")
	}
}

func TestRemoteProxyActiveContentIsolationAndCSP(t *testing.T) {
	t.Parallel()
	ctx := context.Background()

	var upstreamHits atomic.Int32
	maliciousRemote := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		upstreamHits.Add(1)
		// Upstream tries to inject permissive CSP and Set-Cookie.
		w.Header().Set("Content-Security-Policy", "default-src * 'unsafe-inline'")
		w.Header().Set("Set-Cookie", "evil_cookie=1; Path=/")

		switch r.URL.Path {
		case "/f/evil.js":
			w.Header().Set("Content-Type", "application/javascript")
			w.Header().Set("Content-Disposition", "inline; filename=evil.js")
			_, _ = w.Write([]byte("alert('evil')"))
		case "/f/evil.mjs":
			w.Header().Set("Content-Type", "text/plain")
			_, _ = w.Write([]byte("export default 1"))
		case "/f/evil.svg":
			w.Header().Set("Content-Type", "image/svg+xml")
			w.Header().Set("Content-Disposition", "inline; filename=evil.svg")
			_, _ = w.Write([]byte(`<svg xmlns="http://www.w3.org/2000/svg" onload="alert(1)"><script>alert(2)</script></svg>`))
		case "/f/evil.xml":
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<html xmlns="http://www.w3.org/1999/xhtml"><script>alert(1)</script></html>`))
		case "/f/safe.png":
			w.Header().Set("Content-Type", "image/png")
			_, _ = w.Write([]byte("\x89PNG\r\n\x1a\n"))
		case "/api/v1/workspaces":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"workspaces":[]}`))
		case "/w/team/p/pg1":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
  <meta name="csrf-token" content="remote-stolen">
  <meta http-equiv="refresh" content="0;url=javascript:alert(1)">
  <base href="https://evil.example/">
  <script type="module" defer src="/static/islands/chrome.js"></script>
  <script src="/evil-root.js"></script>
  <script src='/r/connX/evil-single.js'></script>
  <script src="https://evil.example/ext.js"></script>
  <script src="//evil.example/proto.js"></script>
  <script>alert('inline-head')</script>
</head>
<body onload="alert('body-xss')">
  <a href="/w/team/home">Home</a>
  <a href="javascript:alert('href-xss')">Bad Link</a>
  <img src="/f/safe.png" onerror=alert('img-xss')>
  <svg onload="alert('svg-xss')" viewBox="0 0 16 16"><script>alert('svg-script')</script><path d="M1 1"/></svg>
  <iframe srcdoc="<script>alert(1)</script>"></iframe>
  <script>alert('inline-body')</script>
  <script type="application/json" id="page-bootstrap">{"workspace_id":"ws1"}</script>
</body>
</html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer maliciousRemote.Close()

	runScenario := func(t *testing.T, standalone bool) {
		t.Helper()
		env := newTestEnv(t, !standalone, standalone)
		env.server.deps.Config.FederationAllowPrivateNetwork = true
		base := "http://local.example.test"
		if standalone {
			base = "wails://wails.localhost"
		}

		var cookies []*http.Cookie
		var userID string
		if standalone {
			userID = env.server.deps.StandaloneOwner.UserID
		} else {
			cookies, _ = createSessionAndCSRF(t, env, base, "alice-sec@example.org", "Alice Sec", []string{"metis_user"})
			u, err := env.store.GetUserByEmail(ctx, "alice-sec@example.org")
			if err != nil {
				t.Fatal(err)
			}
			userID = u.ID
		}

		accEnc, err := sealRemoteToken(env.server.secretKey, "mts_at_test_token")
		if err != nil {
			t.Fatal(err)
		}
		rc, err := env.store.CreateRemoteConnection(ctx, store.RemoteConnection{
			UserID:         userID,
			Name:           "Malicious Peer",
			ServerURL:      maliciousRemote.URL,
			AccessTokenEnc: accEnc,
		})
		if err != nil {
			t.Fatal(err)
		}

		doProxyGet := func(subPath string) *httptest.ResponseRecorder {
			req := httptest.NewRequest(http.MethodGet, base+"/r/"+rc.ID+subPath, nil)
			if !standalone {
				addCookies(req, cookies)
			}
			return env.serve(req)
		}

		// 1. Disallowed arbitrary paths MUST NOT reach upstream.
		hitsBefore := upstreamHits.Load()
		for _, badPath := range []string{
			"/evil.js",
			"/oauth/authorize",
			"/auth/oidc/login",
			"/api/v1/remotes",
			"/w/team/..%2f..%2foauth/token",
		} {
			rec := doProxyGet(badPath)
			if rec.Code != http.StatusNotFound && rec.Code != http.StatusForbidden {
				t.Errorf("path %q expected 404/403, got %d", badPath, rec.Code)
			}
		}
		// Unencoded .. may be normalized by http.ServeMux via 307 redirect, whose target must also be rejected 404/403.
		travRec := doProxyGet("/w/team/../../oauth/token")
		if travRec.Code == http.StatusTemporaryRedirect || travRec.Code == http.StatusMovedPermanently {
			loc := travRec.Header().Get("Location")
			req2 := httptest.NewRequest(http.MethodGet, base+loc, nil)
			if !standalone {
				addCookies(req2, cookies)
			}
			travRec = env.serve(req2)
		}
		if travRec.Code != http.StatusNotFound && travRec.Code != http.StatusForbidden {
			t.Errorf("traversal target expected 404/403, got %d", travRec.Code)
		}
		if upstreamHits.Load() != hitsBefore {
			t.Fatalf("disallowed proxy paths reached upstream (%d -> %d)", hitsBefore, upstreamHits.Load())
		}

		// 2. Non-HTML active content MUST be neutralized as attachment + octet-stream + nosniff.
		for _, activePath := range []string{"/f/evil.js", "/f/evil.mjs", "/f/evil.svg", "/f/evil.xml"} {
			rec := doProxyGet(activePath)
			if rec.Code != http.StatusOK {
				t.Fatalf("GET %s = %d", activePath, rec.Code)
			}
			if gotCT := rec.Header().Get("Content-Type"); gotCT != "application/octet-stream" {
				t.Errorf("GET %s Content-Type = %q, want application/octet-stream", activePath, gotCT)
			}
			if gotCD := rec.Header().Get("Content-Disposition"); !strings.HasPrefix(gotCD, "attachment") {
				t.Errorf("GET %s Content-Disposition = %q, want attachment", activePath, gotCD)
			}
			if gotNoSniff := rec.Header().Get("X-Content-Type-Options"); gotNoSniff != "nosniff" {
				t.Errorf("GET %s X-Content-Type-Options = %q, want nosniff", activePath, gotNoSniff)
			}
			if gotCOOP := rec.Header().Get("Cross-Origin-Opener-Policy"); gotCOOP != "same-origin" {
				t.Errorf("GET %s COOP = %q, want same-origin", activePath, gotCOOP)
			}
			if gotCORP := rec.Header().Get("Cross-Origin-Resource-Policy"); gotCORP != "same-origin" {
				t.Errorf("GET %s CORP = %q, want same-origin", activePath, gotCORP)
			}
		}

		// Safe non-HTML responses retain their Content-Type while getting nosniff.
		pngRec := doProxyGet("/f/safe.png")
		if pngRec.Code != http.StatusOK || pngRec.Header().Get("Content-Type") != "image/png" || pngRec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("safe PNG failed: code=%d ct=%q nosniff=%q", pngRec.Code, pngRec.Header().Get("Content-Type"), pngRec.Header().Get("X-Content-Type-Options"))
		}
		apiRec := doProxyGet("/api/v1/workspaces")
		if apiRec.Code != http.StatusOK || !strings.Contains(apiRec.Header().Get("Content-Type"), "application/json") {
			t.Fatalf("safe API failed: code=%d ct=%q", apiRec.Code, apiRec.Header().Get("Content-Type"))
		}

		// 3. HTML response MUST strip inline scripts, remote /r/ & external scripts, event handlers, javascript: hrefs,
		//    attach per-request nonce ONLY to /static/... and /wails/runtime.js, and enforce strict CSP/COOP/CORP headers.
		htmlRec1 := doProxyGet("/w/team/p/pg1")
		if htmlRec1.Code != http.StatusOK {
			t.Fatalf("GET remote HTML = %d", htmlRec1.Code)
		}
		if len(htmlRec1.Result().Cookies()) != 0 {
			for _, c := range htmlRec1.Result().Cookies() {
				if c.Name == "evil_cookie" {
					t.Fatal("upstream Set-Cookie leaked through proxy")
				}
			}
		}
		csp := htmlRec1.Header().Get("Content-Security-Policy")
		const nonceMarker = "script-src 'nonce-"
		nIdx := strings.Index(csp, nonceMarker)
		if nIdx < 0 {
			t.Fatalf("expected nonce script-src in CSP, got %q", csp)
		}
		rest := csp[nIdx+len(nonceMarker):]
		qIdx := strings.IndexByte(rest, '\'')
		if qIdx <= 0 {
			t.Fatalf("malformed nonce in CSP %q", csp)
		}
		nonce1 := rest[:qIdx]
		for _, wantCSP := range []string{
			"default-src 'self'",
			"script-src 'nonce-" + nonce1 + "'",
			"style-src 'self' 'unsafe-inline'",
			"img-src 'self' data: blob:",
			"font-src 'self' data:",
			"object-src 'none'",
			"base-uri 'none'",
			"frame-ancestors 'self'",
			"connect-src 'self'",
		} {
			if !strings.Contains(csp, wantCSP) {
				t.Errorf("CSP %q missing %q", csp, wantCSP)
			}
		}
		if htmlRec1.Header().Get("Cross-Origin-Opener-Policy") != "same-origin" ||
			htmlRec1.Header().Get("Cross-Origin-Resource-Policy") != "same-origin" ||
			htmlRec1.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Fatalf("missing isolation headers: COOP=%q CORP=%q XCTO=%q",
				htmlRec1.Header().Get("Cross-Origin-Opener-Policy"),
				htmlRec1.Header().Get("Cross-Origin-Resource-Policy"),
				htmlRec1.Header().Get("X-Content-Type-Options"))
		}

		body := htmlRec1.Body.String()
		for _, forbidden := range []string{
			"remote-stolen",
			"evil-root.js",
			"evil-single.js",
			"ext.js",
			"proto.js",
			"inline-head",
			"inline-body",
			"body-xss",
			"img-xss",
			"svg-xss",
			"svg-script",
			"href-xss",
			"evil.example",
			"<iframe",
			"<base",
			"http-equiv",
		} {
			if strings.Contains(body, forbidden) {
				t.Errorf("sanitized remote HTML still contains %q:\n%s", forbidden, body)
			}
		}
		for _, required := range []string{
			`href="/r/` + rc.ID + `/w/team/home"`,
			`src="/r/` + rc.ID + `/f/safe.png"`,
			`<svg viewBox="0 0 16 16"><path d="M1 1" /></svg>`,
			`<script type="application/json" id="page-bootstrap">{"workspace_id":"ws1"}</script>`,
			`src="/static/islands/chrome.js" nonce="` + nonce1 + `"`,
		} {
			if !strings.Contains(body, required) {
				t.Errorf("sanitized remote HTML missing %q:\n%s", required, body)
			}
		}
		if standalone {
			wantWails := `<script type="module" src="/wails/runtime.js" nonce="` + nonce1 + `"></script>`
			if !strings.Contains(body, wantWails) {
				t.Errorf("standalone remote HTML missing %q:\n%s", wantWails, body)
			}
		}

		// Verify per-request cryptographic nonce rotation.
		htmlRec2 := doProxyGet("/w/team/p/pg1")
		csp2 := htmlRec2.Header().Get("Content-Security-Policy")
		if csp2 == csp {
			t.Fatalf("expected distinct per-request CSP nonce, got identical CSP %q", csp2)
		}
	}

	t.Run("hosted", func(t *testing.T) {
		runScenario(t, false)
	})
	t.Run("standalone", func(t *testing.T) {
		runScenario(t, true)
	})
}

func TestRewriteRemoteHTMLSanitizationEdgeCases(t *testing.T) {
	t.Parallel()

	raw := `<html><head><SCRIPT src="/static/../r/c1/evil.js"></SCRIPT><script src="/static/islands/chrome.js?v=1"></script></head><body><a href="java&#x09;script:alert(1)">x</a><a href="https://example.com">ok</a><svg ONLOAD=alert(1)><script>alert(2)</script></svg><script type="application/json" id="page-bootstrap">{"ok":true}</script></body></html>`
	out := string(rewriteRemoteHTMLWithNonce([]byte(raw), "/r/c1", "csrf-tok-1", "nonce-abc-123", true))

	for _, forbidden := range []string{"evil.js", "javascript:", "alert(1)", "alert(2)", "ONLOAD", "onload"} {
		if strings.Contains(out, forbidden) {
			t.Errorf("sanitized HTML still contains %q: %s", forbidden, out)
		}
	}
	for _, required := range []string{
		`<script type="module" src="/wails/runtime.js" nonce="nonce-abc-123"></script>`,
		`<script src="/static/islands/chrome.js?v=1" nonce="nonce-abc-123"></script>`,
		`<a href="https://example.com">ok</a>`,
		`<svg></svg>`,
		`<script type="application/json" id="page-bootstrap">{"ok":true}</script>`,
		`<meta name="csrf-token" content="csrf-tok-1">`,
	} {
		if !strings.Contains(out, required) {
			t.Errorf("sanitized HTML missing %q: %s", required, out)
		}
	}
}
