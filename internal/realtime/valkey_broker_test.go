package realtime

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/valkey-io/valkey-go"
)

type fakeValkeyEntry struct {
	val       string
	expiresAt time.Time
}

type fakeValkeyServer struct {
	mu   sync.Mutex
	kv   map[string]fakeValkeyEntry
	subs map[string]map[*fakeValkeyClient]chan valkey.PubSubMessage
	now  func() time.Time

	subCalls   int
	unsubCalls int
}

func newFakeValkeyServer(nowFn func() time.Time) *fakeValkeyServer {
	if nowFn == nil {
		nowFn = func() time.Time { return time.Now().UTC() }
	}
	return &fakeValkeyServer{
		kv:   make(map[string]fakeValkeyEntry),
		subs: make(map[string]map[*fakeValkeyClient]chan valkey.PubSubMessage),
		now:  nowFn,
	}
}

type fakeValkeyClient struct {
	srv    *fakeValkeyServer
	mu     sync.Mutex
	chans  map[string]chan valkey.PubSubMessage
	closed bool
}

func (s *fakeValkeyServer) newClient() *fakeValkeyClient {
	return &fakeValkeyClient{
		srv:   s,
		chans: make(map[string]chan valkey.PubSubMessage),
	}
}

func (c *fakeValkeyClient) Publish(_ context.Context, channel, payload string) error {
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	for _, ch := range c.srv.subs[channel] {
		select {
		case ch <- valkey.PubSubMessage{Channel: channel, Message: payload}:
		default:
		}
	}
	return nil
}

func (c *fakeValkeyClient) Receive(ctx context.Context, channel string, onMessage func(valkey.PubSubMessage)) error {
	msgCh := make(chan valkey.PubSubMessage, 32)

	c.srv.mu.Lock()
	c.srv.subCalls++
	if c.srv.subs[channel] == nil {
		c.srv.subs[channel] = make(map[*fakeValkeyClient]chan valkey.PubSubMessage)
	}
	c.srv.subs[channel][c] = msgCh
	c.srv.mu.Unlock()

	c.mu.Lock()
	c.chans[channel] = msgCh
	c.mu.Unlock()

	defer func() {
		c.srv.mu.Lock()
		if m := c.srv.subs[channel]; m != nil {
			delete(m, c)
			if len(m) == 0 {
				delete(c.srv.subs, channel)
			}
		}
		c.srv.mu.Unlock()
		c.mu.Lock()
		delete(c.chans, channel)
		c.mu.Unlock()
	}()

	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case msg, ok := <-msgCh:
			if !ok {
				return nil
			}
			onMessage(msg)
		}
	}
}

func (c *fakeValkeyClient) Unsubscribe(_ context.Context, channel string) error {
	c.srv.mu.Lock()
	c.srv.unsubCalls++
	var msgCh chan valkey.PubSubMessage
	if m := c.srv.subs[channel]; m != nil {
		msgCh = m[c]
		delete(m, c)
		if len(m) == 0 {
			delete(c.srv.subs, channel)
		}
	}
	c.srv.mu.Unlock()

	c.mu.Lock()
	if ch, ok := c.chans[channel]; ok {
		delete(c.chans, channel)
		if msgCh == nil {
			msgCh = ch
		}
	}
	c.mu.Unlock()

	if msgCh != nil {
		close(msgCh)
	}
	return nil
}

func (c *fakeValkeyClient) SetNX(_ context.Context, key, value string, ttl time.Duration) (bool, error) {
	now := c.srv.now()
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	if cur, ok := c.srv.kv[key]; ok && now.Before(cur.expiresAt) {
		return false, nil
	}
	c.srv.kv[key] = fakeValkeyEntry{val: value, expiresAt: now.Add(ttl)}
	return true, nil
}

func (c *fakeValkeyClient) EvalInt(_ context.Context, script *valkey.Lua, keys, args []string) (int64, error) {
	now := c.srv.now()
	c.srv.mu.Lock()
	defer c.srv.mu.Unlock()
	key := keys[0]
	cur, ok := c.srv.kv[key]
	if ok && !now.Before(cur.expiresAt) {
		delete(c.srv.kv, key)
		ok = false
	}

	switch script {
	case luaAcquireLease:
		owner := args[0]
		ms, _ := strconv.ParseInt(args[1], 10, 64)
		ttl := time.Duration(ms) * time.Millisecond
		if !ok || cur.val == owner {
			c.srv.kv[key] = fakeValkeyEntry{val: owner, expiresAt: now.Add(ttl)}
			return 1, nil
		}
		return 0, nil
	case luaRenewLease:
		owner := args[0]
		ms, _ := strconv.ParseInt(args[1], 10, 64)
		ttl := time.Duration(ms) * time.Millisecond
		if ok && cur.val == owner {
			c.srv.kv[key] = fakeValkeyEntry{val: owner, expiresAt: now.Add(ttl)}
			return 1, nil
		}
		return 0, nil
	case luaReleaseLease:
		owner := args[0]
		if ok && cur.val == owner {
			delete(c.srv.kv, key)
			return 1, nil
		}
		return 0, nil
	default:
		return 0, errors.New("unexpected lua script")
	}
}

func (c *fakeValkeyClient) Close() {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return
	}
	c.closed = true
	c.mu.Unlock()
}

func TestInProcessBrokerLeasesAndWatchCooldown(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	b := newInProcessBrokerWithNow(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	ctx := context.Background()
	unsub, err := b.Subscribe(ctx, "page:p1", func(Frame) {})
	if err != nil {
		t.Fatalf("Subscribe failed: %v", err)
	}
	unsub()
	if err := b.Publish(ctx, "page:p1", Frame{Type: FrameInv}); err != nil {
		t.Fatalf("Publish failed: %v", err)
	}

	// Lease acquire/conflict/renew/expire/release.
	ok, err := b.AcquireLease(ctx, "p1:b1", "owner-1", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLease owner-1 = (%v, %v), want (true, nil)", ok, err)
	}
	// Same owner re-acquire succeeds.
	ok, err = b.AcquireLease(ctx, "p1:b1", "owner-1", 10*time.Second)
	if err != nil || !ok {
		t.Fatalf("AcquireLease owner-1 reacquire = (%v, %v), want (true, nil)", ok, err)
	}
	// Different owner blocked.
	ok, err = b.AcquireLease(ctx, "p1:b1", "owner-2", 10*time.Second)
	if err != nil || ok {
		t.Fatalf("AcquireLease owner-2 = (%v, %v), want (false, nil)", ok, err)
	}
	// Renew by wrong owner fails; by holder succeeds.
	if ok, err := b.RenewLease(ctx, "p1:b1", "owner-2", 10*time.Second); err != nil || ok {
		t.Fatalf("RenewLease wrong owner = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := b.RenewLease(ctx, "p1:b1", "owner-1", 15*time.Second); err != nil || !ok {
		t.Fatalf("RenewLease owner-1 = (%v, %v), want (true, nil)", ok, err)
	}
	// Release by wrong owner is a no-op; by holder releases.
	if err := b.ReleaseLease(ctx, "p1:b1", "owner-2"); err != nil {
		t.Fatalf("ReleaseLease wrong owner: %v", err)
	}
	if ok, err := b.AcquireLease(ctx, "p1:b1", "owner-2", 10*time.Second); err != nil || ok {
		t.Fatalf("expected lease still held by owner-1")
	}
	if err := b.ReleaseLease(ctx, "p1:b1", "owner-1"); err != nil {
		t.Fatalf("ReleaseLease owner-1: %v", err)
	}
	if ok, err := b.AcquireLease(ctx, "p1:b1", "owner-2", 5*time.Second); err != nil || !ok {
		t.Fatalf("AcquireLease owner-2 after release = (%v, %v), want (true, nil)", ok, err)
	}
	// Expiry lets owner-1 take over.
	advance(6 * time.Second)
	if ok, err := b.RenewLease(ctx, "p1:b1", "owner-2", 5*time.Second); err != nil || ok {
		t.Fatalf("RenewLease expired = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := b.AcquireLease(ctx, "p1:b1", "owner-1", 5*time.Second); err != nil || !ok {
		t.Fatalf("AcquireLease owner-1 after expiry = (%v, %v), want (true, nil)", ok, err)
	}

	// Watch notify cooldown debounce.
	allowed, err := b.AllowWatchNotify(ctx, "p1", "u1", 30*time.Second)
	if err != nil || !allowed {
		t.Fatalf("AllowWatchNotify first = (%v, %v), want (true, nil)", allowed, err)
	}
	allowed, err = b.AllowWatchNotify(ctx, "p1", "u1", 30*time.Second)
	if err != nil || allowed {
		t.Fatalf("AllowWatchNotify within cooldown = (%v, %v), want (false, nil)", allowed, err)
	}
	allowed, err = b.AllowWatchNotify(ctx, "p1", "u2", 30*time.Second)
	if err != nil || !allowed {
		t.Fatalf("AllowWatchNotify other user = (%v, %v), want (true, nil)", allowed, err)
	}
	advance(31 * time.Second)
	allowed, err = b.AllowWatchNotify(ctx, "p1", "u1", 30*time.Second)
	if err != nil || !allowed {
		t.Fatalf("AllowWatchNotify after cooldown = (%v, %v), want (true, nil)", allowed, err)
	}

	if err := b.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if err := b.Publish(ctx, "page:p1", Frame{}); !errors.Is(err, ErrBrokerClosed) {
		t.Fatalf("expected ErrBrokerClosed after Close, got %v", err)
	}
}

func TestValkeyConfigValidation(t *testing.T) {
	if err := (ValkeyConfig{}).Validate(); err == nil {
		t.Fatal("expected error for empty Addr")
	}
	if err := (ValkeyConfig{Addr: "127.0.0.1:6379", DB: -1}).Validate(); err == nil {
		t.Fatal("expected error for negative DB")
	}
	if err := (ValkeyConfig{Addr: "127.0.0.1:6379", DB: 0, TLS: true}).Validate(); err != nil {
		t.Fatalf("expected valid config, got %v", err)
	}
	if _, err := NewValkeyBroker(ValkeyConfig{}); err == nil {
		t.Fatal("expected NewValkeyBroker to reject invalid config")
	}
}

func TestValkeyBrokerWithFakeClientAndRefcount(t *testing.T) {
	var mu sync.Mutex
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	srv := newFakeValkeyServer(func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	})
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	b1 := newValkeyBrokerWithClient(srv.newClient(), "test:rt:")
	defer b1.Close()
	b2 := newValkeyBrokerWithClient(srv.newClient(), "test:rt:")
	defer b2.Close()

	ctx := context.Background()

	var b1Got, b2Got []Frame
	var gotMu sync.Mutex
	b2Ch := make(chan Frame, 4)

	unsub1a, err := b1.Subscribe(ctx, "page:p1", func(f Frame) {
		gotMu.Lock()
		b1Got = append(b1Got, f)
		gotMu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	unsub1b, err := b1.Subscribe(ctx, "page:p1", func(f Frame) {
		gotMu.Lock()
		b1Got = append(b1Got, f)
		gotMu.Unlock()
	})
	if err != nil {
		t.Fatal(err)
	}
	unsub2, err := b2.Subscribe(ctx, "page:p1", func(f Frame) {
		gotMu.Lock()
		b2Got = append(b2Got, f)
		gotMu.Unlock()
		b2Ch <- f
	})
	if err != nil {
		t.Fatal(err)
	}

	// Wait for both Receive goroutines to register channels in fakeValkeyServer.
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.subs["test:rt:page:p1"])
		subCalls := srv.subCalls
		srv.mu.Unlock()
		if n == 2 && subCalls == 2 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}

	srv.mu.Lock()
	if srv.subCalls != 2 {
		t.Fatalf("expected 2 SUBSCRIBE calls (1 per broker despite 2 local handlers on b1), got %d", srv.subCalls)
	}
	srv.mu.Unlock()

	// Publish from b1 -> b2 receives, b1 suppresses own origin echo.
	wantFrame := Frame{
		Type:        FramePageEdited,
		Kind:        FramePageEdited,
		Topic:       "page:p1",
		PageID:      "p1",
		WorkspaceID: "ws1",
		Rev:         4,
		Changed:     []string{"watch", "Spec"},
		UpdatedBy:   "Alice",
	}
	if err := b1.Publish(ctx, "page:p1", wantFrame); err != nil {
		t.Fatalf("b1.Publish: %v", err)
	}

	select {
	case rf := <-b2Ch:
		if rf.Kind != FramePageEdited || rf.UpdatedBy != "Alice" || rf.Rev != 4 {
			t.Fatalf("unexpected frame on b2: %+v", rf)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for peer frame on b2")
	}

	gotMu.Lock()
	if len(b1Got) != 0 || len(b2Got) != 1 {
		t.Fatalf("echo suppression failed: b1Got=%d b2Got=%d", len(b1Got), len(b2Got))
	}
	gotMu.Unlock()

	// Unsubscribing 1 of 2 handlers on b1 must NOT call UNSUBSCRIBE; 2nd (1->0) MUST call UNSUBSCRIBE.
	unsub1a()
	srv.mu.Lock()
	if srv.unsubCalls != 0 {
		t.Fatalf("expected 0 UNSUBSCRIBE calls on 2->1, got %d", srv.unsubCalls)
	}
	srv.mu.Unlock()

	unsub1b()
	srv.mu.Lock()
	if srv.unsubCalls != 1 {
		t.Fatalf("expected 1 UNSUBSCRIBE call on 1->0, got %d", srv.unsubCalls)
	}
	srv.mu.Unlock()
	unsub2()

	// Distributed leases + watch cooldown across b1 & b2.
	if ok, err := b1.AcquireLease(ctx, "p1:blk1", "node1-u1", 10*time.Second); err != nil || !ok {
		t.Fatalf("b1.AcquireLease = (%v, %v)", ok, err)
	}
	if ok, err := b2.AcquireLease(ctx, "p1:blk1", "node2-u2", 10*time.Second); err != nil || ok {
		t.Fatalf("b2.AcquireLease while held = (%v, %v), want (false, nil)", ok, err)
	}
	if ok, err := b1.RenewLease(ctx, "p1:blk1", "node1-u1", 10*time.Second); err != nil || !ok {
		t.Fatalf("b1.RenewLease = (%v, %v)", ok, err)
	}
	if err := b1.ReleaseLease(ctx, "p1:blk1", "node1-u1"); err != nil {
		t.Fatalf("b1.ReleaseLease: %v", err)
	}
	if ok, err := b2.AcquireLease(ctx, "p1:blk1", "node2-u2", 10*time.Second); err != nil || !ok {
		t.Fatalf("b2.AcquireLease after release = (%v, %v)", ok, err)
	}

	if ok, err := b1.AllowWatchNotify(ctx, "p1", "watcher1", 30*time.Second); err != nil || !ok {
		t.Fatalf("b1.AllowWatchNotify = (%v, %v)", ok, err)
	}
	if ok, err := b2.AllowWatchNotify(ctx, "p1", "watcher1", 30*time.Second); err != nil || ok {
		t.Fatalf("b2.AllowWatchNotify within cooldown = (%v, %v), want (false, nil)", ok, err)
	}
	advance(31 * time.Second)
	if ok, err := b2.AllowWatchNotify(ctx, "p1", "watcher1", 30*time.Second); err != nil || !ok {
		t.Fatalf("b2.AllowWatchNotify after cooldown = (%v, %v)", ok, err)
	}
}

func TestTwoHubsSyncedThroughSharedMultiNodeBroker(t *testing.T) {
	srv := newFakeValkeyServer(nil)
	broker1 := newValkeyBrokerWithClient(srv.newClient(), "hubtest:")
	defer broker1.Close()
	broker2 := newValkeyBrokerWithClient(srv.newClient(), "hubtest:")
	defer broker2.Close()

	makeHub := func(b Broker) (*Hub, *httptest.Server) {
		tm := NewTicketManager([]byte("multi-node-hub-secret-key-32-bytes!"), nil)
		h := NewHubWithOptions(HubOptions{
			Broker:            b,
			AllowedOrigins:    []string{"https://app.metis.test"},
			HeartbeatInterval: 200 * time.Millisecond,
			SubTimeout:        2 * time.Second,
		})
		// Verify AttachServerDefaults populates unset callbacks without overriding Broker.
		h.AttachServerDefaults(HubOptions{
			Tickets:        tm,
			AllowedOrigins: []string{"https://app.metis.test"},
			AuthorizeTopic: func(context.Context, string, string, string) bool { return true },
		})
		ts := httptest.NewServer(http.HandlerFunc(h.HandleWS))
		return h, ts
	}

	hub1, ts1 := makeHub(broker1)
	defer hub1.Close()
	defer ts1.Close()

	hub2, ts2 := makeHub(broker2)
	defer hub2.Close()
	defer ts2.Close()

	if hub1.Broker() != broker1 {
		t.Fatalf("hub1.Broker() mismatch")
	}

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c1, _, err := dialTestWS(t, ts1, hub1, "u1", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c1.CloseNow()
	_ = readFrame(t, ctx, c1) // hello

	c2, _, err := dialTestWS(t, ts2, hub2, "u2", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c2.CloseNow()
	_ = readFrame(t, ctx, c2) // hello

	subMsg, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1", "inbox:u1"}})
	if err := c1.Write(ctx, websocket.MessageText, subMsg); err != nil {
		t.Fatal(err)
	}
	_ = readFrame(t, ctx, c1) // subscribed

	subMsg2, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1"}})
	if err := c2.Write(ctx, websocket.MessageText, subMsg2); err != nil {
		t.Fatal(err)
	}
	_ = readFrame(t, ctx, c2) // subscribed

	// Wait until both nodes have registered all expected SUBSCRIBEs on fakeValkeyServer.
	deadline := time.Now().Add(2 * time.Second)
	subsReady := false
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		pageSubs := len(srv.subs["hubtest:page:p1"])
		inboxSubs := len(srv.subs["hubtest:inbox:u1"])
		srv.mu.Unlock()
		if pageSubs == 2 && inboxSubs == 1 {
			subsReady = true
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	if !subsReady {
		srv.mu.Lock()
		pageSubs := len(srv.subs["hubtest:page:p1"])
		inboxSubs := len(srv.subs["hubtest:inbox:u1"])
		srv.mu.Unlock()
		t.Fatalf("timed out waiting for fakeValkeyServer subscriptions: page:p1=%d (want 2), inbox:u1=%d (want 1)", pageSubs, inboxSubs)
	}

	// PublishInv on hub1 -> delivered once to c1 and once to c2 across broker without echo loop!
	hub1.PublishInv("ws1", "page:p1", 11, []string{"blocks"}, "conn-a")
	f1 := readFrame(t, ctx, c1)
	f2 := readFrame(t, ctx, c2)
	if f1.Type != FrameInv || f1.Version != 11 || f2.Type != FrameInv || f2.Version != 11 {
		t.Fatalf("unexpected cross-node inv frames: f1=%+v f2=%+v", f1, f2)
	}

	// PublishFrame on hub2 -> c1 receives page_edited on inbox:u1 with Kind preserved.
	hub2.PublishFrame("ws1", "inbox:u1", Frame{
		Type:      FramePageEdited,
		Kind:      FramePageEdited,
		PageID:    "p1",
		Rev:       11,
		Changed:   []string{"watch", "Architecture"},
		UpdatedBy: "Bob",
	})
	wf := readFrame(t, ctx, c1)
	if wf.Kind != FramePageEdited || wf.UpdatedBy != "Bob" || wf.PageID != "p1" {
		t.Fatalf("unexpected cross-node page_edited frame: %+v", wf)
	}

	// Close c2 -> hub2 unsubscribes page:p1 (1->0).
	_ = c2.Close(websocket.StatusNormalClosure, "bye")
	deadline = time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		srv.mu.Lock()
		n := len(srv.subs["hubtest:page:p1"])
		srv.mu.Unlock()
		if n == 1 {
			break
		}
		time.Sleep(5 * time.Millisecond)
	}
	srv.mu.Lock()
	remaining := len(srv.subs["hubtest:page:p1"])
	srv.mu.Unlock()
	if remaining != 1 {
		t.Fatalf("expected 1 remote subscription remaining after c2 disconnect, got %d", remaining)
	}
}

func TestValkeyTicketSingleUseAndServerDefaults(t *testing.T) {
	srv := newFakeValkeyServer(nil)
	broker1 := newValkeyBrokerWithClient(srv.newClient(), "vk-ticket:")
	broker2 := newValkeyBrokerWithClient(srv.newClient(), "vk-ticket:")
	defer broker1.Close()
	defer broker2.Close()

	secret := []byte("0123456789abcdef0123456789abcdef")
	tm1 := NewTicketManager(secret, nil)
	tm2 := NewTicketManager(secret, nil)

	hub1 := NewHub(HubOptions{Broker: broker1})
	hub2 := NewHub(HubOptions{Broker: broker2})
	defer hub1.Close()
	defer hub2.Close()

	// AttachServerDefaults must bind hub's shared broker onto the newly attached TicketManager.
	hub1.AttachServerDefaults(HubOptions{
		Tickets:        tm1,
		AllowedOrigins: []string{"https://app.metis.test"},
	})
	hub2.AttachServerDefaults(HubOptions{
		Tickets:        tm2,
		AllowedOrigins: []string{"https://app.metis.test"},
	})

	tok, _, err := tm1.MintTicket("sess-1", "u1", "ws-1", "https://app.metis.test")
	if err != nil {
		t.Fatalf("MintTicket: %v", err)
	}

	// Consume on replica 2 succeeds because secret matches and Valkey records consumption.
	claims, err := tm2.ConsumeTicketContext(context.Background(), tok, "https://app.metis.test")
	if err != nil {
		t.Fatalf("replica 2 ConsumeTicketContext failed: %v", err)
	}
	if claims.UserID != "u1" || claims.WorkspaceID != "ws-1" {
		t.Fatalf("unexpected claims: %+v", claims)
	}

	// Replaying the same ticket on replica 1 MUST fail with ErrTicketReused via Valkey SET NX.
	if _, err := tm1.ConsumeTicketContext(context.Background(), tok, "https://app.metis.test"); !errors.Is(err, ErrTicketReused) {
		t.Fatalf("expected ErrTicketReused on replica 1 replay, got %v", err)
	}
}

func TestValkeyBrokerLiveIntegration(t *testing.T) {
	addr := os.Getenv("METIS_TEST_VALKEY_ADDR")
	if addr == "" {
		t.Skip("METIS_TEST_VALKEY_ADDR is not set")
	}
	password := os.Getenv("METIS_TEST_VALKEY_PASSWORD")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	b1, err := NewValkeyBroker(ValkeyConfig{Addr: addr, Password: password, ChannelPrefix: "metis:test:"})
	if err != nil {
		t.Fatalf("NewValkeyBroker b1: %v", err)
	}
	defer b1.Close()

	b2, err := NewValkeyBroker(ValkeyConfig{Addr: addr, Password: password, ChannelPrefix: "metis:test:"})
	if err != nil {
		t.Fatalf("NewValkeyBroker b2: %v", err)
	}
	defer b2.Close()

	got := make(chan Frame, 1)
	unsub, err := b2.Subscribe(ctx, "page:live-test", func(f Frame) {
		got <- f
	})
	if err != nil {
		t.Fatalf("b2.Subscribe: %v", err)
	}
	defer unsub()

	time.Sleep(100 * time.Millisecond)
	if err := b1.Publish(ctx, "page:live-test", Frame{Type: FrameInv, Topic: "page:live-test", Version: 99}); err != nil {
		t.Fatalf("b1.Publish: %v", err)
	}
	select {
	case f := <-got:
		if f.Version != 99 {
			t.Fatalf("unexpected frame: %+v", f)
		}
	case <-ctx.Done():
		t.Fatal("timed out waiting for live Valkey pub/sub message")
	}

	// Cross-instance single-use WebSocket ticket consumption over live Valkey 8.
	secret := []byte("0123456789abcdef0123456789abcdef")
	tmA := NewTicketManager(secret, nil)
	tmA.SetBroker(b1)
	tmB := NewTicketManager(secret, nil)
	tmB.SetBroker(b2)

	tok, _, err := tmA.MintTicket("live-sess", "live-user", "live-ws", "https://metis.example.com")
	if err != nil {
		t.Fatalf("MintTicket: %v", err)
	}
	claims, err := tmB.ConsumeTicketContext(ctx, tok, "https://metis.example.com")
	if err != nil || claims.UserID != "live-user" {
		t.Fatalf("tmB ConsumeTicketContext = (%+v, %v)", claims, err)
	}
	if _, err := tmA.ConsumeTicketContext(ctx, tok, "https://metis.example.com"); !errors.Is(err, ErrTicketReused) {
		t.Fatalf("expected ErrTicketReused on live Valkey ticket replay, got %v", err)
	}

	// Live Valkey distributed lease mutual exclusion.
	leaseKey := "live-page:live-block:" + strconv.FormatInt(time.Now().UnixNano(), 10)
	if ok, err := b1.AcquireLease(ctx, leaseKey, "node-a", 5*time.Second); err != nil || !ok {
		t.Fatalf("b1.AcquireLease = (%v, %v), want (true, nil)", ok, err)
	}
	if ok, err := b2.AcquireLease(ctx, leaseKey, "node-b", 5*time.Second); err != nil || ok {
		t.Fatalf("b2.AcquireLease contention = (%v, %v), want (false, nil)", ok, err)
	}
	_ = b1.ReleaseLease(ctx, leaseKey, "node-a")
}
