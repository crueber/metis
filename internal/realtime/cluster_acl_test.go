package realtime

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
)

func TestMultiHubACLRevocationViaValkeyBroker(t *testing.T) {
	runClusterACLTest := func(t *testing.T, brokerA, brokerB Broker) {
		t.Helper()
		secret := []byte("cluster-acl-revocation-secret-32b!")

		var authMu sync.RWMutex
		wsAllowed := map[string]bool{"u-alice": true, "u-bob": true}
		pageAllowed := map[string]bool{"u-alice": true, "u-bob": true}

		var hubACacheCleared atomic.Int32
		var hubBCacheCleared atomic.Int32

		authFn := func(_ context.Context, userID, wsID, topic string) bool {
			authMu.RLock()
			defer authMu.RUnlock()
			if !wsAllowed[userID] {
				return false
			}
			if topic == "page:p1" {
				return pageAllowed[userID]
			}
			return true
		}

		hubA := NewHub(HubOptions{
			Broker:            brokerA,
			Tickets:           NewTicketManager(secret, nil),
			AllowedOrigins:    []string{"https://app.metis.test"},
			AuthorizeTopic:    authFn,
			HeartbeatInterval: 500 * time.Millisecond,
			SubTimeout:        3 * time.Second,
			OnACLChanged: func(wsID, pageID string, aclEpoch int64) {
				hubACacheCleared.Add(1)
			},
		})
		defer hubA.Close()
		tsA := httptest.NewServer(http.HandlerFunc(hubA.HandleWS))
		defer tsA.Close()

		hubB := NewHub(HubOptions{
			Broker:            brokerB,
			Tickets:           NewTicketManager(secret, nil),
			AllowedOrigins:    []string{"https://app.metis.test"},
			AuthorizeTopic:    authFn,
			HeartbeatInterval: 500 * time.Millisecond,
			SubTimeout:        3 * time.Second,
			OnACLChanged: func(wsID, pageID string, aclEpoch int64) {
				hubBCacheCleared.Add(1)
			},
		})
		defer hubB.Close()
		tsB := httptest.NewServer(http.HandlerFunc(hubB.HandleWS))
		defer tsB.Close()

		ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
		defer cancel()

		// Connect Bob to Hub B on page:p1 + tree:ws1.
		cBob, _, err := dialTestWS(t, tsB, hubB, "u-bob", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial Bob on Hub B: %v", err)
		}
		defer cBob.CloseNow()
		_ = readFrame(t, ctx, cBob) // hello
		subBob, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"page:p1", "tree:ws1"}})
		if err := cBob.Write(ctx, websocket.MessageText, subBob); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, cBob) // subscribed

		// Connect Alice to Hub B subscribed ONLY to inbox:u-alice (not tree:ws1 or page:p1).
		cAlice, _, err := dialTestWS(t, tsB, hubB, "u-alice", "ws1", "https://app.metis.test", []string{Subprotocol})
		if err != nil {
			t.Fatalf("dial Alice on Hub B: %v", err)
		}
		defer cAlice.CloseNow()
		_ = readFrame(t, ctx, cAlice) // hello
		subAlice, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"inbox:u-alice"}})
		if err := cAlice.Write(ctx, websocket.MessageText, subAlice); err != nil {
			t.Fatal(err)
		}
		_ = readFrame(t, ctx, cAlice) // subscribed

		// Give broker subscription loops a brief moment to register with Valkey.
		time.Sleep(100 * time.Millisecond)

		// 1. Page ACL revocation for Bob on Hub A -> Hub B clears cache & sends revoked acl.changed to Bob.
		authMu.Lock()
		pageAllowed["u-bob"] = false
		authMu.Unlock()
		hubA.PublishACLChanged(ctx, "ws1", "p1", 2)

		af := readFrame(t, ctx, cBob)
		if af.Type != FrameACLChanged || !af.Revoked || af.PageID != "p1" || af.ACLEpoch != 2 {
			t.Fatalf("expected revoked page acl.changed on Hub B, got %+v", af)
		}
		if hubACacheCleared.Load() < 1 || hubBCacheCleared.Load() < 1 {
			t.Fatalf("expected both Hub A and Hub B OnACLChanged hooks invoked, got A=%d B=%d", hubACacheCleared.Load(), hubBCacheCleared.Load())
		}

		// 2. Workspace membership revocation for Alice on Hub A -> Hub B disconnects Alice's inbox-only WS!
		authMu.Lock()
		wsAllowed["u-alice"] = false
		authMu.Unlock()
		aliceErrCh := make(chan error, 1)
		go func() {
			_, _, rerr := cAlice.Read(ctx)
			aliceErrCh <- rerr
		}()

		hubA.PublishACLChanged(ctx, "ws1", "", 3)

		select {
		case rerr := <-aliceErrCh:
			if rerr == nil {
				t.Fatal("expected Alice WS on Hub B to be closed on workspace revocation")
			}
		case <-time.After(3 * time.Second):
			t.Fatal("timed out waiting for Hub B to disconnect revoked Alice WS")
		}
	}

	t.Run("fake_valkey", func(t *testing.T) {
		srv := newFakeValkeyServer(nil)
		b1 := newValkeyBrokerWithClient(srv.newClient(), "acltest:")
		defer b1.Close()
		b2 := newValkeyBrokerWithClient(srv.newClient(), "acltest:")
		defer b2.Close()
		runClusterACLTest(t, b1, b2)
	})

	t.Run("live_valkey", func(t *testing.T) {
		addr := os.Getenv("METIS_TEST_VALKEY_ADDR")
		if addr == "" {
			t.Skip("METIS_TEST_VALKEY_ADDR is not set")
		}
		pw := os.Getenv("METIS_TEST_VALKEY_PASSWORD")
		b1, err := NewValkeyBroker(ValkeyConfig{Addr: addr, Password: pw, ChannelPrefix: "metis:acl-test:"})
		if err != nil {
			t.Fatalf("NewValkeyBroker b1: %v", err)
		}
		defer b1.Close()
		b2, err := NewValkeyBroker(ValkeyConfig{Addr: addr, Password: pw, ChannelPrefix: "metis:acl-test:"})
		if err != nil {
			t.Fatalf("NewValkeyBroker b2: %v", err)
		}
		defer b2.Close()
		runClusterACLTest(t, b1, b2)
	})
}

func TestValidateActiveSessionsReChecksWorkspaceMembership(t *testing.T) {
	var mu sync.RWMutex
	memberAllowed := true

	hub, srv, _ := newTestHub(t, func(_ context.Context, userID, wsID, topic string) bool {
		mu.RLock()
		defer mu.RUnlock()
		return memberAllowed
	}, func(o *HubOptions) {
		// Even when session is still active, losing workspace membership must disconnect on sweep.
		o.ValidateSession = func(context.Context, string, string) bool { return true }
		o.SubTimeout = 2 * time.Second
	})
	defer hub.Close()
	defer srv.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	c, _, err := dialTestWS(t, srv, hub, "u-sweep", "ws1", "https://app.metis.test", []string{Subprotocol})
	if err != nil {
		t.Fatal(err)
	}
	defer c.CloseNow()
	_ = readFrame(t, ctx, c) // hello
	subRaw, _ := json.Marshal(subPayload{Type: FrameSub, Topics: []string{"inbox:u-sweep"}})
	_ = c.Write(ctx, websocket.MessageText, subRaw)
	_ = readFrame(t, ctx, c) // subscribed

	if closed := hub.ValidateActiveSessions(ctx); closed != 0 {
		t.Fatalf("expected 0 closed while member, got %d", closed)
	}

	mu.Lock()
	memberAllowed = false
	mu.Unlock()

	errCh := make(chan error, 1)
	go func() {
		_, _, rerr := c.Read(ctx)
		errCh <- rerr
	}()

	if closed := hub.ValidateActiveSessions(ctx); closed != 1 {
		t.Fatalf("expected 1 closed when membership revoked, got %d", closed)
	}
	select {
	case rerr := <-errCh:
		if rerr == nil {
			t.Fatal("expected websocket read error after membership revocation")
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for closed websocket")
	}
}
