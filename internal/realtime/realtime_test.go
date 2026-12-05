package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestTicketMintConsumeExpiryOriginAndSingleUse(t *testing.T) {
	now := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	tm := NewTicketManager([]byte("test-secret-32-bytes-minimum-key"), func() time.Time { return now })

	tok, exp, err := tm.MintTicket("sess-1", "user-1", "ws-1", "https://metis.local:8080")
	if err != nil {
		t.Fatalf("MintTicket failed: %v", err)
	}
	if !exp.Equal(now.Add(DefaultTicketTTL)) {
		t.Fatalf("unexpected expiry %v", exp)
	}

	// Wrong origin rejected.
	if _, err := tm.ConsumeTicket(tok, "https://evil.test"); !errors.Is(err, ErrTicketOriginMismatch) {
		t.Fatalf("expected ErrTicketOriginMismatch, got %v", err)
	}

	// Valid consume succeeds once.
	claims, err := tm.ConsumeTicket(tok, "https://metis.local:8080")
	if err != nil || claims.UserID != "user-1" || claims.WorkspaceID != "ws-1" {
		t.Fatalf("ConsumeTicket failed: %+v err=%v", claims, err)
	}

	// Replay of same ticket rejected atomically.
	if _, err := tm.ConsumeTicket(tok, "https://metis.local:8080"); !errors.Is(err, ErrTicketReused) {
		t.Fatalf("expected ErrTicketReused, got %v", err)
	}

	// Expired ticket rejected.
	tok2, _, err := tm.MintTicket("sess-1", "user-1", "ws-1", "https://metis.local:8080")
	if err != nil {
		t.Fatal(err)
	}
	now = now.Add(DefaultTicketTTL)
	if _, err := tm.ConsumeTicket(tok2, "https://metis.local:8080"); !errors.Is(err, ErrTicketExpired) {
		t.Fatalf("expected ErrTicketExpired, got %v", err)
	}
}

func newTestHub(t *testing.T, authFn func(ctx context.Context, userID, wsID, topic string) bool, optsMod func(*HubOptions)) (*Hub, *httptest.Server, func(time.Duration)) {
	t.Helper()
	var mu sync.Mutex
	now := time.Date(2026, 11, 27, 15, 0, 0, 0, time.UTC)
	nowFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	tm := NewTicketManager([]byte("hub-secret-key-for-tests-123456"), nowFn)
	opts := HubOptions{
		Tickets:           tm,
		AllowedOrigins:    []string{"https://app.metis.test"},
		AuthorizeTopic:    authFn,
		HeartbeatInterval: 200 * time.Millisecond,
		IdleTimeout:       5 * time.Second,
		SubTimeout:        250 * time.Millisecond,
		WriteTimeout:      500 * time.Millisecond,
		SubCooldown:       50 * time.Millisecond,
		OutboundBufSize:   8,
		SlowCutoff:        12,
		MaxConnsPerUser:   5,
		Now:               nowFn,
	}
	if optsMod != nil {
		optsMod(&opts)
	}

	hub := NewHub(opts)
	srv := httptest.NewServer(http.HandlerFunc(hub.HandleWS))
	t.Cleanup(srv.Close)
	return hub, srv, advance
}

func dialTestWS(t *testing.T, srv *httptest.Server, hub *Hub, userID, wsID, origin string, subproto []string) (*websocket.Conn, *http.Response, error) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()

	tok, _, err := hub.Tickets().MintTicket(ids.New(), userID, wsID, origin)
	if err != nil {
		t.Fatal(err)
	}
	wsURL := "ws" + strings.TrimPrefix(srv.URL, "http") + "?ticket=" + tok
	hdr := http.Header{}
	if origin != "" {
		hdr.Set("Origin", origin)
	}
	return websocket.Dial(ctx, wsURL, &websocket.DialOptions{
		HTTPHeader:   hdr,
		Subprotocols: subproto,
	})
}

func readFrame(t *testing.T, ctx context.Context, conn *websocket.Conn) Frame {
	t.Helper()
	_, data, err := conn.Read(ctx)
	if err != nil {
		t.Fatalf("ws Read failed: %v", err)
	}
	var f Frame
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("unmarshal frame %s: %v", data, err)
	}
	return f
}

// readFrameType reads frames until one of the wanted type arrives, skipping ephemeral
// frames (heartbeat, presence, lease) that may legitimately interleave on a topic.
func readFrameType(t *testing.T, ctx context.Context, conn *websocket.Conn, want string) Frame {
	t.Helper()
	for {
		f := readFrame(t, ctx, conn)
		if f.Type == want {
			return f
		}
	}
}

func TestUpgradeSecurityAndConnectionLimits(t *testing.T) {
	hub, srv, _ := newTestHub(t, func(context.Context, string, string, string) bool { return true }, nil)
	ctx := context.Background()

	// 1. Cookie-only upgrade without ticket rejected 401.
	req, _ := http.NewRequest(http.MethodGet, srv.URL, nil)
	req.Header.Set("Cookie", "metis_session=fake")
	req.Header.Set("Origin", "https://app.metis.test")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 on cookie-only upgrade without ticket, got %d", resp.StatusCode)
	}

	// 2. Origin rejection -> 403.
	if c, r, err := dialTestWS(t, srv, hub, "u1", "ws1", "https://evil.example", []string{Subprotocol}); err == nil {
		c.CloseNow()
		t.Fatal("expected origin rejection")
	} else if r == nil || r.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for bad origin, got resp=%v err=%v", r, err)
	}

	// 3. Missing subprotocol rejected.
	if c, r, err := dialTestWS(t, srv, hub, "u1", "ws1", "https://app.metis.test", nil); err == nil {
		c.CloseNow()
		t.Fatal("expected subprotocol rejection")
	} else if r == nil || r.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for missing subprotocol, got resp=%v err=%v", r, err)
	}

	// 4. Max 5 concurrent connections per user; 6th rejected with 429.
	conns := make([]*websocket.Conn, 0, 5)
	for i := 0; i < 5; i++ {
		c, _, err := dialTestWS(t, srv, hub, "u1", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial %d failed: %v", i, err)
		}
		conns = append(conns, c)
		hello := readFrame(t, ctx, c)
		if hello.Type != FrameHello {
			t.Fatalf("expected hello, got %+v", hello)
		}
		subMsg, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
		if err := c.Write(ctx, websocket.MessageText, subMsg); err != nil {
			t.Fatal(err)
		}
		if f := readFrame(t, ctx, c); f.Type != FrameSubscribed {
			t.Fatalf("expected subscribed, got %+v", f)
		}
	}
	defer func() {
		for _, c := range conns {
			_ = c.CloseNow()
		}
	}()

	if c6, r6, err := dialTestWS(t, srv, hub, "u1", "ws1", "https://app.metis.test", []string{Subprotocol}); err == nil {
		c6.CloseNow()
		t.Fatal("expected 6th connection to be rejected")
	} else if r6 == nil || r6.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("expected 429 for 6th connection, got resp=%v err=%v", r6, err)
	}
}

func TestSubTimeoutReplayResyncACLRevocationAndLocalSink(t *testing.T) {
	var authMu sync.Mutex
	allowedPage := true
	authFn := func(_ context.Context, userID, wsID, topic string) bool {
		authMu.Lock()
		defer authMu.Unlock()
		if topic == "page:secret" {
			return false
		}
		if topic == "page:p1" {
			return allowedPage
		}
		return true
	}

	hub, srv, advance := newTestHub(t, authFn, func(o *HubOptions) {
		o.TopicVersion = func(context.Context, string) int64 { return 7 }
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Missing first sub closes with 4408.
	cNoSub, _, err := dialTestWS(t, srv, hub, "u-timeout", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	_ = readFrame(t, ctx, cNoSub) // hello
	if _, _, rerr := cNoSub.Read(ctx); websocket.CloseStatus(rerr) != CloseSubTimeout {
		t.Fatalf("expected close 4408 on sub timeout, got %v", rerr)
	}

	// 2. Register zero-port Wails local sink.
	var sinkMu sync.Mutex
	var sinkEvents []string
	unsubSink := hub.RegisterLocalSink("ws1", "u1", func(event string, payload any) {
		sinkMu.Lock()
		sinkEvents = append(sinkEvents, event)
		sinkMu.Unlock()
	})
	defer unsubSink()

	// 3. Subscribe with allowed + denied topics, publish inv + presence + lease, and test live ACL revocation.
	c1, _, err := dialTestWS(t, srv, hub, "u1", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c1.CloseNow()
	hello := readFrame(t, ctx, c1)
	if hello.Epoch != hub.Epoch() {
		t.Fatalf("epoch mismatch: %q vs %q", hello.Epoch, hub.Epoch())
	}

	subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1", "page:secret"}})
	if err := c1.Write(ctx, websocket.MessageText, subRaw); err != nil {
		t.Fatal(err)
	}
	subAck := readFrame(t, ctx, c1)
	if subAck.Type != FrameSubscribed || len(subAck.Topics) != 1 || subAck.Topics[0] != "page:p1" || len(subAck.Denied) != 1 || subAck.Denied[0] != "page:secret" || subAck.Versions["page:p1"] != 7 {
		t.Fatalf("unexpected subscribed frame: %+v", subAck)
	}

	// Publish inv on p1 and secret; c1 must receive p1 only.
	seq1 := hub.PublishInv("ws1", "page:p1", 8, []string{"blocks"}, "conn-other")
	hub.PublishInv("ws1", "page:secret", 2, []string{"blocks"}, "conn-other")
	inv := readFrame(t, ctx, c1)
	if inv.Type != FrameInv || inv.Seq != seq1 || inv.Version != 8 || inv.Topic != "page:p1" {
		t.Fatalf("unexpected inv frame: %+v", inv)
	}

	// Presence & lease frames.
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u2", Name: "Bob"}, "b1")
	pf := readFrame(t, ctx, c1)
	if pf.Type != FramePresence || len(pf.Users) != 1 || pf.Users[0].ID != "u2" {
		t.Fatalf("unexpected presence frame: %+v", pf)
	}
	hub.PublishLease("ws1", "page:p1", "b1", "text", UserRef{ID: "u2", Name: "Bob"}, time.Now().Add(15*time.Second), "granted")
	lf := readFrame(t, ctx, c1)
	if lf.Type != FrameLease || lf.State != "granted" || lf.BlockID != "b1" {
		t.Fatalf("unexpected lease frame: %+v", lf)
	}

	// Replay test on reconnect with since=0 -> no resync, reconnect with wrong epoch -> resync.
	c2, _, err := dialTestWS(t, srv, hub, "u2", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.CloseNow()
	_ = readFrame(t, ctx, c2) // hello
	resyncSub, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}, Since: 1, Epoch: "old-epoch"})
	if err := c2.Write(ctx, websocket.MessageText, resyncSub); err != nil {
		t.Fatal(err)
	}
	_ = readFrame(t, ctx, c2) // subscribed
	rf := readFrame(t, ctx, c2)
	if rf.Type != FrameResync || rf.Reason != "epoch_changed" || !strings.Contains(rf.SnapshotURL, "/api/v1/pages/p1/snapshot") {
		t.Fatalf("expected resync on old epoch, got %+v", rf)
	}

	// Live ACL revocation: revoke p1 -> PublishACLChanged sends acl.changed(revoked=true) and unsubscribes c1.
	authMu.Lock()
	allowedPage = false
	authMu.Unlock()
	hub.PublishACLChanged(ctx, "ws1", "p1", 2)
	var af Frame
	for i := 0; i < 4; i++ {
		af = readFrame(t, ctx, c1)
		if af.Type != FramePresence {
			break
		}
	}
	if af.Type != FrameACLChanged || !af.Revoked || af.ACLEpoch != 2 {
		t.Fatalf("expected revoked acl.changed frame, got %+v", af)
	}
	// Subsequent inv on page:p1 must NOT reach c1 (advance clock past subCooldown and send sub on tree:ws1 to prove ordering).
	hub.PublishInv("ws1", "page:p1", 9, []string{"blocks"}, "")
	advance(100 * time.Millisecond)
	subOther, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"tree:ws1"}})
	_ = c1.Write(ctx, websocket.MessageText, subOther)
	var nextAck Frame
	for i := 0; i < 4; i++ {
		nextAck = readFrame(t, ctx, c1)
		if nextAck.Type != FramePresence {
			break
		}
	}
	if nextAck.Type != FrameSubscribed {
		t.Fatalf("expected subscribed without leaked page:p1 inv, got %+v", nextAck)
	}

	sinkMu.Lock()
	hasInvSink := slices.Contains(sinkEvents, FrameInv)
	hasLeaseSink := slices.Contains(sinkEvents, FrameLease)
	hasACLSink := slices.Contains(sinkEvents, FrameACLChanged)
	sinkMu.Unlock()
	if !hasInvSink || !hasLeaseSink || !hasACLSink {
		t.Fatalf("local sink missing expected frames: %v", sinkEvents)
	}
}

func TestBackpressureCoalesceAndSlowConsumer1013(t *testing.T) {
	hub, srv, _ := newTestHub(t, func(context.Context, string, string, string) bool { return true }, func(o *HubOptions) {
		o.OutboundBufSize = 4
		o.SlowCutoff = 6
		o.SubTimeout = 5 * time.Second
	})
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Test queue coalescing + slow consumer close 1013 by creating an unreading connection.
	c, _, err := dialTestWS(t, srv, hub, "u-slow", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_ = readFrame(t, ctx, c) // hello
	subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
	_ = c.Write(ctx, websocket.MessageText, subRaw)
	_ = readFrame(t, ctx, c) // subscribed

	// Test direct conn coalescing & slow cutoff on internal clientConn queue.
	fakeConn := &clientConn{
		id:          "fake",
		hub:         hub,
		ws:          c,
		topics:      map[string]bool{"page:p1": true},
		wakeCh:      make(chan struct{}, 1),
		userID:      "u-slow",
		workspaceID: "ws1",
	}
	// Enqueue 10 invs on same (topic, parts) -> coalesced to 1 frame!
	for v := int64(1); v <= 10; v++ {
		fakeConn.enqueue(Frame{Type: FrameInv, Topic: "page:p1", Version: v, Parts: []string{"blocks"}})
	}
	fakeConn.mu.Lock()
	if len(fakeConn.queue) != 1 || fakeConn.queue[0].Version != 10 {
		t.Fatalf("expected coalesced queue len=1 version=10, got len=%d queue=%+v", len(fakeConn.queue), fakeConn.queue)
	}
	fakeConn.mu.Unlock()

	// Fill with distinct topics beyond SlowCutoff (6) -> triggers 1013 close!
	for i := 0; i < 8; i++ {
		fakeConn.enqueue(Frame{Type: FrameInv, Topic: fmt.Sprintf("page:p%d", i), Version: 1, Parts: []string{"blocks"}})
	}
	fakeConn.mu.Lock()
	closed := fakeConn.closed
	code := fakeConn.closeCode
	fakeConn.mu.Unlock()
	if !closed || code != websocket.StatusTryAgainLater {
		t.Fatalf("expected slow consumer 1013 close, got closed=%v code=%v", closed, code)
	}
}

func Test100SocketFanoutLatencyP95(t *testing.T) {
	if raceDetectorEnabled {
		t.Skip("100-socket wall-clock fanout budget is not meaningful under -race instrumentation; the non-race check job enforces it")
	}
	hub, srv, _ := newTestHub(t, func(context.Context, string, string, string) bool { return true }, func(o *HubOptions) {
		o.MaxConnsPerUser = 120
		o.OutboundBufSize = 64
		o.SlowCutoff = 256
		o.SubTimeout = 5 * time.Second
	})
	ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
	defer cancel()

	const numSockets = 100
	conns := make([]*websocket.Conn, numSockets)
	for i := 0; i < numSockets; i++ {
		c, _, err := dialTestWS(t, srv, hub, "fanout-user", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial socket %d: %v", i, err)
		}
		conns[i] = c
		defer c.CloseNow()
		_ = readFrame(t, ctx, c) // hello
		subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
		if err := c.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c) // subscribed
	}

	const rounds = 5
	latencies := make([]time.Duration, 0, rounds*numSockets)
	for r := 1; r <= rounds; r++ {
		var wg sync.WaitGroup
		wg.Add(numSockets)
		roundLats := make([]time.Duration, numSockets)
		start := time.Now()
		for i := 0; i < numSockets; i++ {
			go func(idx int) {
				defer wg.Done()
				f := readFrame(t, ctx, conns[idx])
				if f.Type != FrameInv || f.Version != int64(r) {
					t.Errorf("socket %d expected inv v%d, got %+v", idx, r, f)
				}
				roundLats[idx] = time.Since(start)
			}(i)
		}
		hub.PublishInv("ws1", "page:p1", int64(r), []string{"blocks"}, "")
		wg.Wait()
		latencies = append(latencies, roundLats...)
	}

	sort.Slice(latencies, func(i, j int) bool { return latencies[i] < latencies[j] })
	p95 := latencies[(len(latencies)-1)*95/100]
	t.Logf("100-socket fanout (%d deliveries) p95=%v", len(latencies), p95)
	if p95 > 150*time.Millisecond {
		t.Fatalf("100-socket fanout p95=%v > 150ms budget", p95)
	}

	if err := hub.Close(); err != nil {
		t.Fatalf("hub.Close failed: %v", err)
	}
}

func TestIdleTimeoutKeepaliveAndUnresponsiveClose(t *testing.T) {
	authAll := func(context.Context, string, string, string) bool { return true }

	t.Run("pong_keeps_passive_connection_alive", func(t *testing.T) {
		hub, srv, _ := newTestHub(t, authAll, func(o *HubOptions) {
			o.IdleTimeout = 120 * time.Millisecond
			o.HeartbeatInterval = 35 * time.Millisecond
			o.WriteTimeout = 60 * time.Millisecond
			o.SubTimeout = 200 * time.Millisecond
		})
		defer hub.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		c, _, err := dialTestWS(t, srv, hub, "passive-user", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial failed: %v", err)
		}
		defer c.CloseNow()

		if f := readFrame(t, ctx, c); f.Type != FrameHello {
			t.Fatalf("expected hello, got %+v", f)
		}
		subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"tree:ws1"}})
		if err := c.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		if f := readFrame(t, ctx, c); f.Type != FrameSubscribed {
			t.Fatalf("expected subscribed, got %+v", f)
		}

		// Keep reading passively for > 2.5x IdleTimeout without sending any client messages.
		// Server's Ping -> client Pong keeps idleTimer reset.
		readErrCh := make(chan error, 1)
		gotInvCh := make(chan Frame, 1)
		readCtx, readCancel := context.WithCancel(ctx)
		defer readCancel()
		go func() {
			for {
				_, data, rerr := c.Read(readCtx)
				if rerr != nil {
					readErrCh <- rerr
					return
				}
				var f Frame
				if jerr := json.Unmarshal(data, &f); jerr == nil && f.Type == FrameInv {
					gotInvCh <- f
					return
				}
			}
		}()

		select {
		case rerr := <-readErrCh:
			t.Fatalf("passive connection closed prematurely before 350ms: %v", rerr)
		case <-time.After(350 * time.Millisecond):
		}

		hub.PublishInv("ws1", "tree:ws1", 42, []string{"pages"}, "")
		select {
		case inv := <-gotInvCh:
			if inv.Topic != "tree:ws1" || inv.Version != 42 {
				t.Fatalf("unexpected inv frame: %+v", inv)
			}
		case rerr := <-readErrCh:
			t.Fatalf("connection closed before delivering inv: %v", rerr)
		case <-time.After(1 * time.Second):
			t.Fatal("timed out waiting for inv on kept-alive passive connection")
		}
	})

	t.Run("app_ping_keepalive_silent_no_broadcast", func(t *testing.T) {
		hub, srv, _ := newTestHub(t, authAll, func(o *HubOptions) {
			o.IdleTimeout = 120 * time.Millisecond
			o.HeartbeatInterval = 500 * time.Millisecond
			o.WriteTimeout = 100 * time.Millisecond
			o.SubTimeout = 200 * time.Millisecond
		})
		defer hub.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		c1, _, err := dialTestWS(t, srv, hub, "ping-user-1", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatal(err)
		}
		defer c1.CloseNow()
		_ = readFrame(t, ctx, c1) // hello
		subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"tree:ws1"}})
		if err := c1.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c1) // subscribed

		c2, _, err := dialTestWS(t, srv, hub, "ping-user-2", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatal(err)
		}
		defer c2.CloseNow()
		_ = readFrame(t, ctx, c2) // hello
		if err := c2.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c2) // subscribed

		c1Frames := make(chan Frame, 8)
		c1Errs := make(chan error, 1)
		go func() {
			for {
				_, data, rerr := c1.Read(ctx)
				if rerr != nil {
					c1Errs <- rerr
					return
				}
				var f Frame
				if json.Unmarshal(data, &f) == nil {
					c1Frames <- f
				}
			}
		}()

		c2Frames := make(chan Frame, 8)
		go func() {
			for {
				_, data, rerr := c2.Read(ctx)
				if rerr != nil {
					return
				}
				var f Frame
				if json.Unmarshal(data, &f) == nil {
					c2Frames <- f
				}
			}
		}()

		pingPayload, _ := json.Marshal(subPayload{Type: FramePing})
		for i := 0; i < 8; i++ {
			time.Sleep(40 * time.Millisecond)
			if werr := c1.Write(ctx, websocket.MessageText, pingPayload); werr != nil {
				t.Fatalf("write FramePing #%d failed: %v", i, werr)
			}
		}

		// Neither client should have received any error or broadcast from FramePing.
		select {
		case f := <-c1Frames:
			t.Fatalf("unexpected frame on c1 after FramePing: %+v", f)
		case f := <-c2Frames:
			t.Fatalf("unexpected broadcast on c2 from c1 FramePing: %+v", f)
		case rerr := <-c1Errs:
			t.Fatalf("c1 disconnected despite FramePing keepalives: %v", rerr)
		default:
		}

		hub.PublishInv("ws1", "tree:ws1", 9, []string{"pages"}, "")
		select {
		case f := <-c1Frames:
			if f.Type != FrameInv || f.Version != 9 {
				t.Fatalf("expected inv v9 on c1, got %+v", f)
			}
		case rerr := <-c1Errs:
			t.Fatalf("c1 closed before inv: %v", rerr)
		case <-time.After(1 * time.Second):
			t.Fatal("timed out waiting for inv on c1")
		}
	})

	t.Run("unresponsive_connection_closes_on_idle", func(t *testing.T) {
		hub, srv, _ := newTestHub(t, authAll, func(o *HubOptions) {
			o.IdleTimeout = 120 * time.Millisecond
			o.HeartbeatInterval = 35 * time.Millisecond
			o.WriteTimeout = 200 * time.Millisecond
			o.SubTimeout = 200 * time.Millisecond
		})
		defer hub.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		defer cancel()

		c, _, err := dialTestWS(t, srv, hub, "dead-user", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatal(err)
		}
		defer c.CloseNow()
		_ = readFrame(t, ctx, c) // hello
		subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"tree:ws1"}})
		if err := c.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c) // subscribed

		// Stop reading and writing completely so neither WS Pong nor FramePing occurs.
		deadline := time.Now().Add(1500 * time.Millisecond)
		for time.Now().Before(deadline) {
			if hub.ActiveConnections() == 0 {
				return
			}
			time.Sleep(25 * time.Millisecond)
		}
		t.Fatalf("expected unresponsive connection to close on idle timeout; active=%d", hub.ActiveConnections())
	})
}
