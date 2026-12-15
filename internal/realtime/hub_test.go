package realtime

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"runtime"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestPresenceBoundingAndTotalUsers(t *testing.T) {
	hub, srv, advance := newTestHub(t, func(context.Context, string, string, string) bool { return true }, func(o *HubOptions) {
		o.PresenceBroadcastInterval = 25 * time.Millisecond
	})
	defer hub.Close()
	defer srv.Close()

	if hub.maxPresencePerTopic != DefaultMaxPresencePerTopic {
		t.Fatalf("default maxPresencePerTopic = %d, want %d", hub.maxPresencePerTopic, DefaultMaxPresencePerTopic)
	}
	if hub.maxWSPresenceClients != DefaultMaxWorkspacePresenceClients {
		t.Fatalf("default maxWSPresenceClients = %d, want %d", hub.maxWSPresenceClients, DefaultMaxWorkspacePresenceClients)
	}

	var mu sync.Mutex
	var frames []Frame
	unsub := hub.RegisterLocalSink("ws1", "viewer", func(event string, payload any) {
		if event != FramePresence {
			return
		}
		f, ok := payload.(Frame)
		if !ok {
			return
		}
		mu.Lock()
		frames = append(frames, f)
		mu.Unlock()
	})
	defer unsub()

	const total = 65
	for i := 1; i <= total; i++ {
		uid := fmt.Sprintf("user-%03d", i)
		hub.UpdatePresence("ws1", "page:big", UserRef{ID: uid, Name: uid}, fmt.Sprintf("blk-%03d", i))
	}

	deadline := time.Now().Add(2 * time.Second)
	var last Frame
	for time.Now().Before(deadline) {
		mu.Lock()
		if len(frames) > 0 {
			last = frames[len(frames)-1]
		}
		mu.Unlock()
		if last.TotalUsers == total {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	if last.TotalUsers != total {
		t.Fatalf("expected TotalUsers=%d, got %d (frames=%d)", total, last.TotalUsers, len(frames))
	}
	if len(last.Users) != DefaultMaxPresencePerTopic {
		t.Fatalf("expected capped Users len=%d, got %d", DefaultMaxPresencePerTopic, len(last.Users))
	}
	if last.Users[0].ID != "user-001" || last.Users[DefaultMaxPresencePerTopic-1].ID != fmt.Sprintf("user-%03d", DefaultMaxPresencePerTopic) {
		t.Fatalf("unexpected sorted capped users bounds: first=%q last=%q", last.Users[0].ID, last.Users[len(last.Users)-1].ID)
	}

	raw, err := json.Marshal(last)
	if err != nil {
		t.Fatalf("marshal presence frame: %v", err)
	}
	var decoded map[string]any
	if err := json.Unmarshal(raw, &decoded); err != nil {
		t.Fatalf("unmarshal presence frame: %v", err)
	}
	if int(decoded["total_users"].(float64)) != total {
		t.Fatalf("json total_users = %v, want %d", decoded["total_users"], total)
	}

	if live := hub.ListPresence("ws1", "page:big"); len(live) != total {
		t.Fatalf("ListPresence len = %d, want %d", len(live), total)
	}

	// Expire all entries and wait beyond interval so SweepExpiredPresence fires immediately.
	time.Sleep(40 * time.Millisecond)
	advance(PresenceTTL + time.Second)
	if removed := hub.SweepExpiredPresence(); removed != total {
		t.Fatalf("SweepExpiredPresence removed = %d, want %d", removed, total)
	}

	mu.Lock()
	emptyFrame := frames[len(frames)-1]
	mu.Unlock()
	if len(emptyFrame.Users) != 0 || emptyFrame.TotalUsers != 0 {
		t.Fatalf("expected 0 users & TotalUsers=0 after sweep, got len=%d total=%d", len(emptyFrame.Users), emptyFrame.TotalUsers)
	}
}

func TestPresenceBroadcastCoalescingAndShutdownLeakFree(t *testing.T) {
	// Verify default PresenceBroadcastInterval is wired when unset.
	defHub := NewHub(HubOptions{})
	if defHub.presenceInterval != DefaultPresenceBroadcastInterval {
		t.Fatalf("default presenceInterval = %v, want %v", defHub.presenceInterval, DefaultPresenceBroadcastInterval)
	}
	_ = defHub.Close()

	baseGoroutines := runtime.NumGoroutine()

	hub, srv, _ := newTestHub(t, func(context.Context, string, string, string) bool { return true }, func(o *HubOptions) {
		o.PresenceBroadcastInterval = 80 * time.Millisecond
		o.MaxPresencePerTopic = 10
	})
	defer srv.Close()

	var mu sync.Mutex
	var broadcasts []Frame
	unsub := hub.RegisterLocalSink("ws1", "observer", func(event string, payload any) {
		if event != FramePresence {
			return
		}
		if f, ok := payload.(Frame); ok {
			mu.Lock()
			broadcasts = append(broadcasts, f)
			mu.Unlock()
		}
	})
	defer unsub()

	// 1. Leading edge fires immediately (0ms delay) on the first update.
	t0 := time.Now()
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u-01", Name: "U1"}, "b-01")
	mu.Lock()
	firstCount := len(broadcasts)
	mu.Unlock()
	if firstCount != 1 {
		t.Fatalf("expected immediate leading-edge broadcast, got %d", firstCount)
	}
	if elapsed := time.Since(t0); elapsed > 50*time.Millisecond {
		t.Fatalf("leading-edge broadcast took %v, expected immediate", elapsed)
	}

	// 2. Rapid burst of 60 heartbeats across collaborators within the 80ms window.
	for i := 1; i <= 60; i++ {
		uid := fmt.Sprintf("u-%02d", (i%20)+1)
		hub.UpdatePresence("ws1", "page:p1", UserRef{ID: uid, Name: uid}, fmt.Sprintf("b-burst-%02d", i))
	}

	// Immediately after the synchronous burst, only the initial leading broadcast should have fired.
	mu.Lock()
	midCount := len(broadcasts)
	mu.Unlock()
	if midCount > 2 {
		t.Fatalf("expected burst coalescing during window, got %d immediate broadcasts", midCount)
	}

	// Wait for trailing flush.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		mu.Lock()
		n := len(broadcasts)
		var last Frame
		if n > 0 {
			last = broadcasts[n-1]
		}
		mu.Unlock()
		if n >= 2 && last.TotalUsers == 20 {
			break
		}
		time.Sleep(10 * time.Millisecond)
	}

	mu.Lock()
	finalCount := len(broadcasts)
	trailing := broadcasts[finalCount-1]
	mu.Unlock()

	if finalCount != 2 {
		t.Fatalf("expected exactly 2 broadcasts (1 leading + 1 coalesced trailing), got %d", finalCount)
	}
	if trailing.TotalUsers != 20 || len(trailing.Users) != 10 {
		t.Fatalf("expected trailing TotalUsers=20 and capped Users=10, got total=%d len=%d", trailing.TotalUsers, len(trailing.Users))
	}

	// Verify trailing snapshot reflects the very last block update for u-01 (i=60 -> 60%20+1 = u-01, b-burst-60).
	if trailing.Users[0].ID != "u-01" || trailing.Users[0].BlockID != "b-burst-60" {
		t.Fatalf("expected trailing u-01 block_id=b-burst-60, got %+v", trailing.Users[0])
	}

	// 3. After interval elapses, next update fires immediately on leading edge again.
	time.Sleep(95 * time.Millisecond)
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u-01", Name: "U1"}, "b-after")
	mu.Lock()
	afterCount := len(broadcasts)
	afterFrame := broadcasts[afterCount-1]
	mu.Unlock()
	if afterCount != 3 || afterFrame.Users[0].BlockID != "b-after" {
		t.Fatalf("expected immediate post-interval broadcast count=3 block=b-after, got count=%d frame=%+v", afterCount, afterFrame)
	}

	// 4. Arm a pending trailing timer and Close() immediately -> no goroutine leak, no panic.
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u-02", Name: "U2"}, "b-pending-close")
	if err := hub.Close(); err != nil {
		t.Fatalf("hub.Close: %v", err)
	}
	// Post-close UpdatePresence must be a clean no-op.
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u-03", Name: "U3"}, "b-post-close")

	// Wait past the pending interval to confirm no leaked timer/goroutine remains.
	time.Sleep(120 * time.Millisecond)
	if g := runtime.NumGoroutine(); g > baseGoroutines+2 {
		t.Fatalf("possible goroutine leak after hub.Close: before=%d after=%d", baseGoroutines, g)
	}
}

func TestWorkspacePresenceCapAndPageScoping(t *testing.T) {
	hub, srv, _ := newTestHub(t, func(ctx context.Context, userID, wsID, topic string) bool {
		if topic == "presence:"+wsID {
			return hubAllowCheck(ctx)
		}
		return true
	}, func(o *HubOptions) {
		o.MaxWorkspacePresenceClients = 2
		o.PresenceBroadcastInterval = 10 * time.Millisecond
		o.SubTimeout = 2 * time.Second
	})
	defer hub.Close()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	var mu sync.Mutex
	var wsFrames []Frame
	var pageFrames []Frame
	unsub := hub.RegisterLocalSink("ws1", "sink-u", func(event string, payload any) {
		if event != FramePresence {
			return
		}
		f, ok := payload.(Frame)
		if !ok {
			return
		}
		mu.Lock()
		if f.Topic == "presence:ws1" {
			wsFrames = append(wsFrames, f)
		} else if f.Topic == "page:p1" {
			pageFrames = append(pageFrames, f)
		}
		mu.Unlock()
	})
	defer unsub()

	dialAndSub := func(uid string) *websocket.Conn {
		c, _, err := dialTestWS(t, srv, hub, uid, "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial %s: %v", uid, err)
		}
		_ = readFrame(t, ctx, c) // hello
		subMsg, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
		if err := c.Write(ctx, websocket.MessageText, subMsg); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c) // subscribed
		return c
	}

	c1 := dialAndSub("u1")
	defer c1.CloseNow()
	c2 := dialAndSub("u2")
	defer c2.CloseNow()

	if got := hub.WorkspaceConnections("ws1"); got != 2 {
		t.Fatalf("WorkspaceConnections = %d, want 2", got)
	}
	if !hub.AllowWorkspacePresence("ws1") {
		t.Fatalf("expected AllowWorkspacePresence=true at cap (2 <= 2)")
	}
	hub.UpdatePresence("ws1", "presence:ws1", UserRef{ID: "u1", Name: "U1"}, "")

	// 3rd connection exceeds MaxWorkspacePresenceClients=2 -> workspace presence skipped, page presence still active.
	c3 := dialAndSub("u3")
	if got := hub.WorkspaceConnections("ws1"); got != 3 {
		t.Fatalf("WorkspaceConnections = %d, want 3", got)
	}
	if hub.AllowWorkspacePresence("ws1") {
		t.Fatalf("expected AllowWorkspacePresence=false above cap (3 > 2)")
	}

	time.Sleep(20 * time.Millisecond)
	hub.UpdatePresence("ws1", "presence:ws1", UserRef{ID: "u3", Name: "U3"}, "")
	hub.UpdatePresence("ws1", "page:p1", UserRef{ID: "u3", Name: "U3"}, "blk-1")

	mu.Lock()
	wsCount := len(wsFrames)
	pageCount := len(pageFrames)
	mu.Unlock()
	if wsCount != 1 {
		t.Fatalf("expected workspace presence skipped above cap (count=1), got %d", wsCount)
	}
	if pageCount != 1 {
		t.Fatalf("expected page-scoped presence still active above workspace cap, got %d", pageCount)
	}

	// Close c3 -> back within cap.
	_ = c3.Close(websocket.StatusNormalClosure, "bye")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.WorkspaceConnections("ws1") > 2 {
		time.Sleep(10 * time.Millisecond)
	}
	if !hub.AllowWorkspacePresence("ws1") {
		t.Fatalf("expected AllowWorkspacePresence=true after disconnect")
	}
}

func hubAllowCheck(context.Context) bool { return true }

func TestHubPresenceQueueCoalesceAndSessionControls(t *testing.T) {
	var validMu sync.Mutex
	validSess := map[string]bool{"s-live": true, "s-other": true}

	hub, srv, advance := newTestHub(t, func(_ context.Context, userID, wsID, topic string) bool {
		return topic != "page:denied"
	}, func(o *HubOptions) {
		o.ValidateSession = func(_ context.Context, sid, uid string) bool {
			validMu.Lock()
			defer validMu.Unlock()
			return validSess[sid]
		}
		o.SubTimeout = 2 * time.Second
		o.PresenceBroadcastInterval = 10 * time.Millisecond
	})
	defer hub.Close()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// Test clientConn.enqueue coalescing for FramePresence on same topic.
	fc := &clientConn{
		id:     "fc-1",
		hub:    hub,
		wakeCh: make(chan struct{}, 1),
	}
	fc.enqueue(Frame{Type: FramePresence, Topic: "page:p1", Users: []PresenceEntry{{ID: "u1"}}, TotalUsers: 1})
	fc.enqueue(Frame{Type: FramePresence, Topic: "page:p1", Users: []PresenceEntry{{ID: "u1"}, {ID: "u2"}}, TotalUsers: 2})
	fc.mu.Lock()
	if len(fc.queue) != 1 || fc.queue[0].TotalUsers != 2 {
		t.Fatalf("expected presence queue coalesce len=1 TotalUsers=2, got len=%d queue=%+v", len(fc.queue), fc.queue)
	}
	fc.mu.Unlock()

	// Test collectReplay edge cases (since > seq, cursor_too_old, epoch_changed, replay hit).
	if _, _, needResync, reason := hub.collectReplay("ws1", map[string]bool{"page:p1": true}, 5, ""); !needResync || reason != "cursor_too_old" {
		t.Fatalf("expected cursor_too_old on empty ws, got resync=%v reason=%q", needResync, reason)
	}
	s1 := hub.PublishInv("ws1", "page:p1", 1, []string{"blocks"}, "")
	s2 := hub.PublishInv("ws1", "page:p1", 2, []string{"blocks"}, "")
	if seq, frames, needResync, _ := hub.collectReplay("ws1", map[string]bool{"page:p1": true}, s1, hub.Epoch()); needResync || seq != s2 || len(frames) != 1 || frames[0].Seq != s2 {
		t.Fatalf("expected 1 replayed frame seq=%d, got seq=%d frames=%+v resync=%v", s2, seq, frames, needResync)
	}
	if _, _, needResync, reason := hub.collectReplay("ws1", map[string]bool{"page:p1": true}, s2+10, hub.Epoch()); !needResync || reason != "cursor_too_old" {
		t.Fatalf("expected cursor_too_old for future since, got resync=%v reason=%q", needResync, reason)
	}
	if _, _, needResync, reason := hub.collectReplay("ws1", map[string]bool{"page:p1": true}, s1, "wrong-epoch"); !needResync || reason != "epoch_changed" {
		t.Fatalf("expected epoch_changed, got resync=%v reason=%q", needResync, reason)
	}

	// Test inbound presence frame + disconnect cleanup + session/user revocation.
	tok1, _, err := hub.Tickets().MintTicket("s-live", "u-a", "ws1", "https://app.metis.test")
	if err != nil {
		t.Fatal(err)
	}
	c1, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):]+"?ticket="+tok1, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{"https://app.metis.test"}},
		Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c1.CloseNow()
	_ = readFrame(t, ctx, c1) // hello
	subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
	_ = c1.Write(ctx, websocket.MessageText, subRaw)
	_ = readFrame(t, ctx, c1) // subscribed

	presRaw, _ := json.Marshal(subPayload{Type: FramePresence, Topic: "page:p1", BlockID: "b-9"})
	if err := c1.Write(ctx, websocket.MessageText, presRaw); err != nil {
		t.Fatal(err)
	}
	pf := readFrame(t, ctx, c1)
	if pf.Type != FramePresence || pf.TotalUsers != 1 || pf.Users[0].BlockID != "b-9" {
		t.Fatalf("expected inbound presence broadcast, got %+v", pf)
	}

	// ValidateActiveSessions keeps active session, closes revoked session.
	if closed := hub.ValidateActiveSessions(ctx); closed != 0 {
		t.Fatalf("expected 0 closed sessions initially, got %d", closed)
	}
	validMu.Lock()
	validSess["s-live"] = false
	validMu.Unlock()
	c1ErrCh := make(chan error, 1)
	go func() {
		_, _, rerr := c1.Read(ctx)
		c1ErrCh <- rerr
	}()
	if closed := hub.ValidateActiveSessions(ctx); closed != 1 {
		t.Fatalf("expected 1 closed session after revocation, got %d", closed)
	}
	if err := <-c1ErrCh; err == nil {
		t.Fatalf("expected c1 read error after session revocation")
	}

	// RevalidateWorkspace & RevokeUser / RevokeSession smoke checks.
	tok2, _, err := hub.Tickets().MintTicket("s-other", "u-b", "ws1", "https://app.metis.test")
	if err != nil {
		t.Fatal(err)
	}
	c2, _, err := websocket.Dial(ctx, "ws"+srv.URL[len("http"):]+"?ticket="+tok2, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{"https://app.metis.test"}},
		Subprotocols: []string{Subprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.CloseNow()
	_ = readFrame(t, ctx, c2) // hello
	subTree, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"tree:ws1", "page:p1"}})
	_ = c2.Write(ctx, websocket.MessageText, subTree)
	_ = readFrame(t, ctx, c2) // subscribed

	hub.RevalidateWorkspace(ctx, "ws1", 3)
	// A trailing presence broadcast (e.g. from the revoked c1 disconnect) may be queued
	// ahead of the ACL notification, so wait for the actual acl.changed frame.
	aclF := readFrameType(t, ctx, c2, FrameACLChanged)
	if aclF.ACLEpoch != 3 {
		t.Fatalf("expected workspace acl.changed frame, got %+v", aclF)
	}
	c2ErrCh := make(chan error, 1)
	go func() {
		for {
			if _, _, rerr := c2.Read(ctx); rerr != nil {
				c2ErrCh <- rerr
				return
			}
		}
	}()
	if revoked := hub.RevokeUser("u-b", "test revoke"); revoked != 1 {
		t.Fatalf("RevokeUser = %d, want 1", revoked)
	}
	if err := <-c2ErrCh; err == nil {
		t.Fatalf("expected c2 read error after RevokeUser")
	}
	if revoked := hub.RevokeSession("missing", ""); revoked != 0 {
		t.Fatalf("RevokeSession(missing) = %d, want 0", revoked)
	}

	_ = advance
}

func TestHubPublishLeaseForConnOnDisconnectAndWildcardSink(t *testing.T) {
	type disconnectEvent struct {
		userID   string
		clientID string
	}
	var dcMu sync.Mutex
	var disconnects []disconnectEvent
	dcCh := make(chan disconnectEvent, 4)

	hub, srv, _ := newTestHub(t, func(_ context.Context, userID, wsID, topic string) bool {
		return wsID != "ws-denied"
	}, func(o *HubOptions) {
		o.SubTimeout = 2 * time.Second
	})
	defer hub.Close()
	defer srv.Close()

	hub.SetOnDisconnect(func(userID, clientID string) {
		ev := disconnectEvent{userID: userID, clientID: clientID}
		dcMu.Lock()
		disconnects = append(disconnects, ev)
		dcMu.Unlock()
		dcCh <- ev
	})

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	// 1. Wildcard local sink ("") receives inv and lease frames across multiple authorized workspaces,
	//    and skips unauthorized workspaces.
	var sinkMu sync.Mutex
	var sinkFrames []Frame
	unsub := hub.RegisterLocalSink("", "u1", func(_ string, payload any) {
		if f, ok := payload.(Frame); ok {
			sinkMu.Lock()
			sinkFrames = append(sinkFrames, f)
			sinkMu.Unlock()
		}
	})
	defer unsub()

	hub.PublishInv("ws-alpha", "page:p1", 1, []string{"blocks"}, "tab-a")
	hub.PublishInv("ws-beta", "page:p2", 2, []string{"blocks"}, "tab-b")
	hub.PublishInv("ws-denied", "page:p3", 3, []string{"blocks"}, "tab-c")
	hub.PublishLeaseForConn("ws-beta", "page:p2", "blk-1", "text", UserRef{ID: "u1", Name: "Alice"}, "tab-origin", time.Now().Add(15*time.Second), "granted")

	sinkMu.Lock()
	gotFrames := append([]Frame(nil), sinkFrames...)
	sinkMu.Unlock()
	if len(gotFrames) != 3 {
		t.Fatalf("expected 3 wildcard sink frames (2 inv + 1 lease), got %d: %+v", len(gotFrames), gotFrames)
	}
	if gotFrames[0].Topic != "page:p1" || gotFrames[1].Topic != "page:p2" || gotFrames[2].Type != FrameLease || gotFrames[2].OriginConn != "tab-origin" {
		t.Fatalf("unexpected wildcard sink frames: %+v", gotFrames)
	}

	// 2. Dial two WS connections sharing (userID="u1", clientID="tab-1") and verify OnDisconnect
	//    only fires after the LAST connection for that client_id disconnects.
	dialWithClientID := func(clientID string) *websocket.Conn {
		c, _, err := dialTestWS(t, srv, hub, "u1", "ws-alpha", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial: %v", err)
		}
		_ = readFrame(t, ctx, c) // hello
		subRaw, _ := json.Marshal(subPayload{Type: FrameSub, ClientID: clientID, Topics: []string{"page:p1"}})
		if err := c.Write(ctx, websocket.MessageText, subRaw); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, c) // subscribed
		return c
	}

	c1 := dialWithClientID("tab-1")
	c2 := dialWithClientID("tab-1")

	// Close c1 while c2 still holds clientID="tab-1": OnDisconnect must NOT fire yet.
	_ = c1.Close(websocket.StatusNormalClosure, "bye1")
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) && hub.ActiveConnections() > 1 {
		time.Sleep(10 * time.Millisecond)
	}
	if hub.ActiveConnections() != 1 {
		t.Fatalf("expected 1 active conn after closing c1, got %d", hub.ActiveConnections())
	}
	dcMu.Lock()
	dcCount := len(disconnects)
	dcMu.Unlock()
	if dcCount != 0 {
		t.Fatalf("expected 0 disconnects while c2 still shares client_id, got %d", dcCount)
	}

	// Close c2: OnDisconnect MUST fire once for ("u1", "tab-1").
	_ = c2.Close(websocket.StatusNormalClosure, "bye2")
	select {
	case ev := <-dcCh:
		if ev.userID != "u1" || ev.clientID != "tab-1" {
			t.Fatalf("unexpected disconnect event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for OnDisconnect after closing final connection for client_id")
	}
}
