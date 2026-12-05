package server

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/netip"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func gunzipBody(t *testing.T, compressed []byte) []byte {
	t.Helper()
	gr, err := gzip.NewReader(bytes.NewReader(compressed))
	if err != nil {
		t.Fatalf("gzip.NewReader: %v", err)
	}
	defer gr.Close()
	out, err := io.ReadAll(gr)
	if err != nil {
		t.Fatalf("gunzip read: %v", err)
	}
	return out
}

func TestMiddlewareGzipJSONSVGTextAndPoolReuse(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, true, true)

	largePayload := strings.Repeat("metis-wire-opt-", 160)
	compressibleTypes := []string{
		"application/json; charset=utf-8",
		"application/problem+json",
		"image/svg+xml",
		"text/plain; charset=utf-8",
		"text/markdown; charset=utf-8",
	}

	// Sequential requests across all new compressible types also verify sync.Pool writer Reset/Put reuse.
	for round := 0; round < 2; round++ {
		for _, ct := range compressibleTypes {
			body := []byte(largePayload + ":" + ct)
			h := env.server.withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", ct)
				w.WriteHeader(http.StatusOK)
				_, _ = w.Write(body)
			}))
			req := httptest.NewRequest(http.MethodGet, "http://localhost/test", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("round %d %s: status=%d", round, ct, rec.Code)
			}
			if got := rec.Header().Get("Content-Encoding"); got != "gzip" {
				t.Fatalf("round %d %s: Content-Encoding=%q, want gzip", round, ct, got)
			}
			if vary := strings.Join(rec.Header().Values("Vary"), ","); !strings.Contains(vary, "Accept-Encoding") {
				t.Fatalf("round %d %s: Vary=%q missing Accept-Encoding", round, ct, vary)
			}
			gotPlain := gunzipBody(t, rec.Body.Bytes())
			if !bytes.Equal(gotPlain, body) {
				t.Fatalf("round %d %s: gunzipped body mismatch", round, ct)
			}
		}
	}

	// Below gzipMinBytes (<= 1024), Range requests, 304, and non-compressible types must NOT be gzipped.
	for _, tc := range []struct {
		name   string
		ct     string
		status int
		body   []byte
		hdr    map[string]string
	}{
		{name: "small-json", ct: "application/json", status: http.StatusOK, body: []byte(`{"ok":true}`)},
		{name: "png-image", ct: "image/png", status: http.StatusOK, body: bytes.Repeat([]byte("P"), 4096)},
		{name: "sse-stream", ct: "text/event-stream", status: http.StatusOK, body: bytes.Repeat([]byte("data: hi\n\n"), 200)},
		{name: "range-req", ct: "application/json", status: http.StatusPartialContent, body: bytes.Repeat([]byte("a"), 4096), hdr: map[string]string{"Range": "bytes=0-100"}},
		{name: "not-modified", ct: "application/json", status: http.StatusNotModified, body: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := env.server.withMiddleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if tc.ct != "" {
					w.Header().Set("Content-Type", tc.ct)
				}
				w.WriteHeader(tc.status)
				if len(tc.body) > 0 {
					_, _ = w.Write(tc.body)
				}
			}))
			req := httptest.NewRequest(http.MethodGet, "http://localhost/test", nil)
			req.Header.Set("Accept-Encoding", "gzip")
			for k, v := range tc.hdr {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			h.ServeHTTP(rec, req)
			if ce := rec.Header().Get("Content-Encoding"); ce != "" {
				t.Fatalf("%s: expected no Content-Encoding, got %q", tc.name, ce)
			}
		})
	}
}

func TestPrecompressedStaticAssetsAndImmutableCaching(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, true, false)

	cssAsset, ok := env.server.static["/static/app.css"]
	if !ok {
		t.Fatal("missing /static/app.css in static map")
	}
	if len(cssAsset.gzipData) == 0 || len(cssAsset.gzipData) >= len(cssAsset.data) {
		t.Fatalf("expected pre-compressed app.css smaller than raw (%d >= %d)", len(cssAsset.gzipData), len(cssAsset.data))
	}
	if len(cssAsset.hash) != 12 {
		t.Fatalf("expected 12-char asset hash, got %q", cssAsset.hash)
	}

	// Template asset() helper emits content-hashed ?v=<hash>.
	recAuth := httptest.NewRecorder()
	if err := env.view.Render(recAuth, http.StatusOK, "login", map[string]any{"CSRFToken": "tok"}); err != nil {
		t.Fatalf("render login: %v", err)
	}
	wantRef := "/static/app.css?v=" + cssAsset.hash
	if !strings.Contains(recAuth.Body.String(), wantRef) {
		t.Fatalf("rendered template missing content-hashed ref %q", wantRef)
	}

	// Unversioned /static/app.css stays no-cache with pre-compressed gzip and W/ ETag.
	reqUnver := httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/app.css", nil)
	reqUnver.Header.Set("Accept-Encoding", "gzip")
	recUnver := env.serve(reqUnver)
	if recUnver.Code != http.StatusOK {
		t.Fatalf("GET unversioned app.css: %d", recUnver.Code)
	}
	if cc := recUnver.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("unversioned Cache-Control=%q, want no-cache", cc)
	}
	if ce := recUnver.Header().Get("Content-Encoding"); ce != "gzip" {
		t.Fatalf("unversioned Content-Encoding=%q, want gzip", ce)
	}
	if !strings.HasPrefix(recUnver.Header().Get("ETag"), "W/") {
		t.Fatalf("expected weak ETag for gzipped static asset, got %q", recUnver.Header().Get("ETag"))
	}
	if !bytes.Equal(recUnver.Body.Bytes(), cssAsset.gzipData) {
		t.Fatal("expected pre-compressed gzip bytes directly from staticAsset.gzipData")
	}

	// Versioned ?v=<hash> is immutable for 1 year and supports 304.
	reqVer := httptest.NewRequest(http.MethodGet, "https://metis.example.com"+wantRef, nil)
	reqVer.Header.Set("Accept-Encoding", "gzip")
	recVer := env.serve(reqVer)
	if recVer.Code != http.StatusOK {
		t.Fatalf("GET versioned app.css: %d", recVer.Code)
	}
	if cc := recVer.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("versioned Cache-Control=%q, want immutable", cc)
	}

	req304 := httptest.NewRequest(http.MethodGet, "https://metis.example.com"+wantRef, nil)
	req304.Header.Set("Accept-Encoding", "gzip")
	req304.Header.Set("If-None-Match", recVer.Header().Get("ETag"))
	rec304 := env.serve(req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("versioned If-None-Match status=%d, want 304", rec304.Code)
	}

	// Build-ID versioned ?v=test-build-1 (non-dev) is also immutable, while mismatched ?v=bogus stays no-cache.
	recBuild := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/app.css?v=test-build-1", nil))
	if cc := recBuild.Header().Get("Cache-Control"); cc != "public, max-age=31536000, immutable" {
		t.Fatalf("build-id Cache-Control=%q, want immutable", cc)
	}
	recBogus := env.serve(httptest.NewRequest(http.MethodGet, "https://metis.example.com/static/app.css?v=bogus", nil))
	if cc := recBogus.Header().Get("Cache-Control"); cc != "no-cache" {
		t.Fatalf("bogus ?v Cache-Control=%q, want no-cache", cc)
	}
	if ce := recBogus.Header().Get("Content-Encoding"); ce != "" {
		t.Fatalf("expected uncompressed response without Accept-Encoding, got %q", ce)
	}
	if vary := recBogus.Header().Get("Vary"); vary != "Accept-Encoding" {
		t.Fatalf("expected Vary: Accept-Encoding on uncompressed compressible asset, got %q", vary)
	}
}

func TestPluginAssetETagAnd304(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, true, true)

	pluginDir := filepath.Join(t.TempDir(), "wire-test-plugin")
	if err := os.MkdirAll(pluginDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved, err := filepath.EvalSymlinks(pluginDir); err == nil {
		pluginDir = resolved
	}
	jsBytes := []byte("export function mount(el) { el.textContent = 'ok'; }\n")
	if err := os.WriteFile(filepath.Join(pluginDir, "index.js"), jsBytes, 0o644); err != nil {
		t.Fatal(err)
	}
	env.server.pluginDirs["wire-test-plugin"] = pluginDir

	rec := env.serve(httptest.NewRequest(http.MethodGet, "http://localhost/plugins/wire-test-plugin/index.js", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("GET plugin asset: %d", rec.Code)
	}
	etag := rec.Header().Get("ETag")
	if etag == "" {
		t.Fatal("expected non-empty ETag on /plugins/ asset")
	}
	if !bytes.Equal(rec.Body.Bytes(), jsBytes) {
		t.Fatalf("plugin body mismatch: %q", rec.Body.String())
	}

	req304 := httptest.NewRequest(http.MethodGet, "http://localhost/plugins/wire-test-plugin/index.js", nil)
	req304.Header.Set("If-None-Match", etag)
	rec304 := env.serve(req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("If-None-Match on /plugins/ asset: got %d, want 304", rec304.Code)
	}
	if rec304.Body.Len() != 0 {
		t.Fatalf("expected empty 304 body, got %d bytes", rec304.Body.Len())
	}
}

func TestFederationProxyPoolingIfNoneMatchAndStreaming(t *testing.T) {
	t.Parallel()

	var newConns atomic.Int32
	var gotINM atomic.Value
	var gotIMS atomic.Value
	binaryBlob := bytes.Repeat([]byte{0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a}, 12000)

	upSrv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/ping":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"ok":true}`))
		case "/api/v1/cached":
			gotINM.Store(r.Header.Get("If-None-Match"))
			gotIMS.Store(r.Header.Get("If-Modified-Since"))
			w.Header().Set("ETag", `"up-v1"`)
			if r.Header.Get("If-None-Match") == `"up-v1"` {
				w.WriteHeader(http.StatusNotModified)
				return
			}
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"fresh":true}`))
		case "/f/blob1":
			w.Header().Set("Content-Type", "application/octet-stream")
			w.WriteHeader(http.StatusOK)
			_, _ = w.Write(binaryBlob)
		case "/w/acme/p/p1":
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			_, _ = w.Write([]byte(`<!DOCTYPE html><html><head></head><body><img class="doc-image" src="/f/img1?size=preview" srcset="/f/img1?size=thumb 400w, /f/img1?size=preview 1280w"></body></html>`))
		default:
			http.NotFound(w, r)
		}
	}))
	upSrv.Config.ConnState = func(_ net.Conn, st http.ConnState) {
		if st == http.StateNew {
			newConns.Add(1)
		}
	}
	upSrv.Start()
	defer upSrv.Close()

	env := newTestEnv(t, true, true)
	env.server.deps.Config.FederationAllowPrivateNetwork = true
	p := env.server.deps.StandaloneOwner

	encTok, err := sealRemoteToken(env.server.secretKey, "remote-access-tok")
	if err != nil {
		t.Fatal(err)
	}
	expFuture := env.now.Add(1 * time.Hour)
	rc, err := env.store.CreateRemoteConnection(context.Background(), store.RemoteConnection{
		UserID:         p.UserID,
		Name:           "Upstream",
		ServerURL:      upSrv.URL,
		AccessTokenEnc: encTok,
		ExpiresAt:      &expFuture,
	})
	if err != nil {
		t.Fatal(err)
	}

	// 1. Multiple proxy requests reuse the pooled IP-pinned transport and TCP connection.
	for i := 0; i < 3; i++ {
		rec := env.serve(httptest.NewRequest(http.MethodGet, "http://localhost/r/"+rc.ID+"/api/v1/ping", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("proxy ping #%d failed: %d %s", i, rec.Code, rec.Body.String())
		}
	}
	if n := newConns.Load(); n != 1 {
		t.Fatalf("expected pooled keep-alive connection reuse (newConns=1), got %d", n)
	}

	// 2. If-None-Match and If-Modified-Since are forwarded and 304 is returned directly.
	req304 := httptest.NewRequest(http.MethodGet, "http://localhost/r/"+rc.ID+"/api/v1/cached", nil)
	req304.Header.Set("If-None-Match", `"up-v1"`)
	req304.Header.Set("If-Modified-Since", "Wed, 21 Oct 2015 07:28:00 GMT")
	rec304 := env.serve(req304)
	if rec304.Code != http.StatusNotModified {
		t.Fatalf("proxy 304 got %d, want 304", rec304.Code)
	}
	if rec304.Header().Get("ETag") != `"up-v1"` {
		t.Fatalf("proxy 304 ETag=%q, want \"up-v1\"", rec304.Header().Get("ETag"))
	}
	if gotINM.Load() != `"up-v1"` || gotIMS.Load() != "Wed, 21 Oct 2015 07:28:00 GMT" {
		t.Fatalf("upstream did not receive conditional headers: inm=%v ims=%v", gotINM.Load(), gotIMS.Load())
	}

	// 3. Binary responses stream intact with strict CSP/nosniff isolation.
	recBin := env.serve(httptest.NewRequest(http.MethodGet, "http://localhost/r/"+rc.ID+"/f/blob1", nil))
	if recBin.Code != http.StatusOK || !bytes.Equal(recBin.Body.Bytes(), binaryBlob) {
		t.Fatalf("streamed binary mismatch: code=%d len=%d want=%d", recBin.Code, recBin.Body.Len(), len(binaryBlob))
	}
	if recBin.Header().Get("X-Content-Type-Options") != "nosniff" {
		t.Fatalf("missing nosniff on streamed binary")
	}

	// 4. HTML responses rewrite both src and srcset through /r/{connID}.
	recHTML := env.serve(httptest.NewRequest(http.MethodGet, "http://localhost/r/"+rc.ID+"/w/acme/p/p1", nil))
	if recHTML.Code != http.StatusOK {
		t.Fatalf("proxy HTML failed: %d", recHTML.Code)
	}
	html := recHTML.Body.String()
	prefix := "/r/" + rc.ID
	if !strings.Contains(html, `src="`+prefix+`/f/img1?size=preview"`) {
		t.Fatalf("proxied HTML missing rewritten src: %s", html)
	}
	if !strings.Contains(html, `srcset="`+prefix+`/f/img1?size=thumb 400w, `+prefix+`/f/img1?size=preview 1280w"`) {
		t.Fatalf("proxied HTML missing rewritten srcset: %s", html)
	}

	// 5. Transport pool keys by host:port|pinnedIPs|ws so IP order normalizes but pinned IP change misses.
	u, _ := url.Parse(upSrv.URL)
	t1 := validatedRemoteTarget{
		Host:        u.Hostname(),
		Port:        u.Port(),
		PinnedAddrs: []netip.Addr{netip.MustParseAddr("127.0.0.1"), netip.MustParseAddr("::1")},
	}
	t2 := validatedRemoteTarget{
		Host:        u.Hostname(),
		Port:        u.Port(),
		PinnedAddrs: []netip.Addr{netip.MustParseAddr("::1"), netip.MustParseAddr("127.0.0.1")},
	}
	t3 := validatedRemoteTarget{
		Host:        u.Hostname(),
		Port:        u.Port(),
		PinnedAddrs: []netip.Addr{netip.MustParseAddr("127.0.0.2")},
	}
	if sharedFederationTransports.get(t1, false) != sharedFederationTransports.get(t2, false) {
		t.Fatal("expected pooled transport reuse regardless of pinned IP slice ordering")
	}
	if sharedFederationTransports.get(t1, false) == sharedFederationTransports.get(t3, false) {
		t.Fatal("expected distinct pooled transport when pinned IP set changes")
	}
	if sharedFederationTransports.get(t1, false) == sharedFederationTransports.get(t1, true) {
		t.Fatal("expected distinct pooled transport between HTTP and WebSocket modes")
	}
}

func TestPageETagStableAcrossRelativeTimeChanges(t *testing.T) {
	t.Parallel()
	env := newTestEnv(t, true, false)
	ctx := context.Background()
	base := "https://metis.example.com"
	owner, cookies, _ := loginTestUser(t, env, "etag-stable-owner@example.com", "Stable Owner", "StrongPass!1234")

	ws, err := env.store.CreateWorkspace(ctx, "etag-stable-ws", "ETag Stable WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pageA, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "doc",
		Title:       "Page Alpha",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pageB, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Kind:        "doc",
		Title:       "Page Beta",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	doAuthedGet := func(rawURL, ifNoneMatch string) *httptest.ResponseRecorder {
		req := httptest.NewRequest(http.MethodGet, rawURL, nil)
		for _, c := range cookies {
			req.AddCookie(c)
		}
		if ifNoneMatch != "" {
			req.Header.Set("If-None-Match", ifNoneMatch)
		}
		return env.serve(req)
	}

	// Visit pageB so recentItems is non-empty and carries a relative MetaLabel.
	recB := doAuthedGet(base+"/w/"+ws.Slug+"/p/"+pageB.ID, "")
	if recB.Code != http.StatusOK {
		t.Fatalf("GET pageB: %d", recB.Code)
	}
	if err := env.server.FlushPageVisits(ctx); err != nil {
		t.Fatal(err)
	}

	pageAURL := base + "/w/" + ws.Slug + "/p/" + pageA.ID
	rec1 := doAuthedGet(pageAURL, "")
	if rec1.Code != http.StatusOK {
		t.Fatalf("GET pageA: %d", rec1.Code)
	}
	// Ensure cookies include any CSRF cookie minted during pageA GET.
	cookies = append(cookies, rec1.Result().Cookies()...)
	etag1 := rec1.Header().Get("ETag")
	if etag1 == "" {
		t.Fatal("missing ETag on pageA")
	}

	// Advance clock by 5 minutes ("Opened Just now" -> "Opened 5m ago") and re-request with If-None-Match.
	env.advance(5 * time.Minute)
	rec2 := doAuthedGet(pageAURL, etag1)
	if rec2.Code != http.StatusNotModified {
		t.Fatalf("expected 304 Not Modified after relative time change, got %d (etag1=%s etag2=%s)", rec2.Code, etag1, rec2.Header().Get("ETag"))
	}
	if rec2.Header().Get("ETag") != etag1 {
		t.Fatalf("ETag drifted across relative time change: %q != %q", rec2.Header().Get("ETag"), etag1)
	}
}

func TestImageAndPluginBlockTemplatesRenditions(t *testing.T) {
	t.Parallel()
	r, err := view.NewRenderer("dev")
	if err != nil {
		t.Fatal(err)
	}

	imgID := ids.New()
	plugPrevID := ids.New()
	nodes := []view.BlockView{
		{
			ID:           ids.New(),
			Type:         "image",
			TemplateName: "blocks/image.html",
			FileID:       imgID,
			MediaQuery:   "?st=sharetok",
			CanEdit:      false,
		},
		{
			ID:            ids.New(),
			Type:          "diagram",
			TemplateName:  "blocks/plugin.html",
			IsPlugin:      true,
			PreviewFileID: plugPrevID,
			MediaQuery:    "?st=sharetok",
			AriaLabel:     "Diagram",
		},
	}

	rec := httptest.NewRecorder()
	if err := r.Render(rec, http.StatusOK, "public_page", view.PublicPageData{
		Title:     "Media Renditions",
		Kind:      "publish",
		BlockTree: nodes,
	}); err != nil {
		t.Fatalf("render public_page: %v", err)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`src="/f/` + imgID + `?st=sharetok&size=preview"`,
		`srcset="/f/` + imgID + `?st=sharetok&size=thumb 400w, /f/` + imgID + `?st=sharetok&size=preview 1280w"`,
		`sizes="(max-width: 760px) 100vw, 720px"`,
		`src="/f/` + plugPrevID + `?st=sharetok&size=preview"`,
		`srcset="/f/` + plugPrevID + `?st=sharetok&size=thumb 400w, /f/` + plugPrevID + `?st=sharetok&size=preview 1280w"`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered HTML missing %q\n%s", want, html)
		}
	}
}

func TestRealtimeCompressionAndPresenceTTL(t *testing.T) {
	t.Parallel()
	if realtime.PresenceTTL != 45*time.Second {
		t.Fatalf("PresenceTTL=%v, want 45s", realtime.PresenceTTL)
	}

	tickets := realtime.NewTicketManager(nil, nil)
	hub := realtime.NewHub(realtime.HubOptions{
		Tickets:        tickets,
		AuthorizeTopic: func(context.Context, string, string, string) bool { return true },
	})
	defer hub.Close()

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hub.HandleWS(w, r)
	}))
	defer srv.Close()

	ticket, _, err := tickets.MintTicket("sess1", "u1", "ws1", srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "/?ticket=" + url.QueryEscape(ticket)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	conn, _, err := websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		Subprotocols:    []string{realtime.Subprotocol},
		HTTPHeader:      http.Header{"Origin": []string{srv.URL}},
		CompressionMode: websocket.CompressionContextTakeover,
	})
	if err != nil {
		t.Fatalf("websocket.Dial with compression: %v", err)
	}
	defer conn.Close(websocket.StatusNormalClosure, "done")

	_, helloRaw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read hello: %v", err)
	}
	var hello realtime.Frame
	if err := json.Unmarshal(helloRaw, &hello); err != nil || hello.Type != realtime.FrameHello {
		t.Fatalf("unexpected hello frame: %s err=%v", helloRaw, err)
	}
	subRaw, _ := json.Marshal(map[string]any{"type": "sub", "topics": []string{"page:p1"}})
	if err := conn.Write(ctx, websocket.MessageText, subRaw); err != nil {
		t.Fatalf("write sub: %v", err)
	}
	_, subAckRaw, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("read subscribed: %v", err)
	}
	var subAck realtime.Frame
	if err := json.Unmarshal(subAckRaw, &subAck); err != nil || subAck.Type != realtime.FrameSubscribed {
		t.Fatalf("unexpected subscribed frame: %s err=%v", subAckRaw, err)
	}
}
