package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/coder/websocket"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/config"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

// clusterWSReadTimeout bounds waits for cross-node WebSocket delivery. The check
// job runs package tests in parallel on shared runners, so a goroutine can be
// descheduled for several seconds mid-read. A short per-read deadline makes
// coder/websocket close the socket and surface a misleading
// "failed to handle control frame opPing: use of closed network connection"
// error instead of a timeout, so keep this above any expected stall but below
// the hub's 90s idle timeout so a genuinely missing frame still fails.
const clusterWSReadTimeout = 30 * time.Second

// readClusterWSFrame waits for the next frame on conn and requires it to be want.
func readClusterWSFrame(t *testing.T, conn *websocket.Conn, want string) realtime.Frame {
	t.Helper()
	rctx, rcancel := context.WithTimeout(context.Background(), clusterWSReadTimeout)
	defer rcancel()
	_, data, rerr := conn.Read(rctx)
	if rerr != nil {
		if rctx.Err() != nil {
			t.Fatalf("timed out after %s waiting for %s frame: %v", clusterWSReadTimeout, want, rerr)
		}
		t.Fatalf("WS read failed while waiting for %s frame: %v", want, rerr)
	}
	var f realtime.Frame
	if uerr := json.Unmarshal(data, &f); uerr != nil {
		t.Fatalf("WS decode failed: %v", uerr)
	}
	if f.Type != want {
		t.Fatalf("expected %s, got %+v", want, f)
	}
	return f
}

// sharedClusterHub is an in-memory multi-node Broker backend with real cross-node
// pub/sub delivery and atomic leases for deterministic cluster testing without Valkey.
type sharedClusterHub struct {
	mu      sync.Mutex
	nextID  uint64
	subs    map[string]map[uint64]*sharedSub
	leases  map[string]sharedLease
	tickets map[string]time.Time
}

type sharedSub struct {
	nodeID  string
	handler func(realtime.Frame)
}

type sharedLease struct {
	owner     string
	expiresAt time.Time
}

func newSharedClusterHub() *sharedClusterHub {
	return &sharedClusterHub{
		subs:    make(map[string]map[uint64]*sharedSub),
		leases:  make(map[string]sharedLease),
		tickets: make(map[string]time.Time),
	}
}

func (c *sharedClusterHub) node() *sharedClusterNode {
	return &sharedClusterNode{hub: c, nodeID: ids.New()}
}

type sharedClusterNode struct {
	hub    *sharedClusterHub
	nodeID string
}

func (n *sharedClusterNode) Publish(_ context.Context, topic string, frame realtime.Frame) error {
	n.hub.mu.Lock()
	var targets []func(realtime.Frame)
	for _, s := range n.hub.subs[topic] {
		if s.nodeID != n.nodeID {
			targets = append(targets, s.handler)
		}
	}
	n.hub.mu.Unlock()
	for _, fn := range targets {
		fn(frame)
	}
	return nil
}

func (n *sharedClusterNode) Subscribe(_ context.Context, topic string, handler func(realtime.Frame)) (func(), error) {
	n.hub.mu.Lock()
	n.hub.nextID++
	id := n.hub.nextID
	if n.hub.subs[topic] == nil {
		n.hub.subs[topic] = make(map[uint64]*sharedSub)
	}
	n.hub.subs[topic][id] = &sharedSub{nodeID: n.nodeID, handler: handler}
	n.hub.mu.Unlock()
	return func() {
		n.hub.mu.Lock()
		if m := n.hub.subs[topic]; m != nil {
			delete(m, id)
			if len(m) == 0 {
				delete(n.hub.subs, topic)
			}
		}
		n.hub.mu.Unlock()
	}, nil
}

func (n *sharedClusterNode) AcquireLease(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	n.hub.mu.Lock()
	defer n.hub.mu.Unlock()
	if cur, ok := n.hub.leases[key]; ok && now.Before(cur.expiresAt) && cur.owner != owner {
		return false, nil
	}
	n.hub.leases[key] = sharedLease{owner: owner, expiresAt: now.Add(ttl)}
	return true, nil
}

func (n *sharedClusterNode) RenewLease(_ context.Context, key, owner string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	n.hub.mu.Lock()
	defer n.hub.mu.Unlock()
	cur, ok := n.hub.leases[key]
	if !ok || !now.Before(cur.expiresAt) || cur.owner != owner {
		return false, nil
	}
	n.hub.leases[key] = sharedLease{owner: owner, expiresAt: now.Add(ttl)}
	return true, nil
}

func (n *sharedClusterNode) ReleaseLease(_ context.Context, key, owner string) error {
	n.hub.mu.Lock()
	defer n.hub.mu.Unlock()
	if cur, ok := n.hub.leases[key]; ok && cur.owner == owner {
		delete(n.hub.leases, key)
	}
	return nil
}

func (n *sharedClusterNode) AllowWatchNotify(context.Context, string, string, time.Duration) (bool, error) {
	return true, nil
}

func (n *sharedClusterNode) ConsumeTicket(_ context.Context, ticketID string, ttl time.Duration) (bool, error) {
	now := time.Now().UTC()
	n.hub.mu.Lock()
	defer n.hub.mu.Unlock()
	if exp, ok := n.hub.tickets[ticketID]; ok && now.Before(exp) {
		return false, nil
	}
	n.hub.tickets[ticketID] = now.Add(ttl)
	return true, nil
}

func (n *sharedClusterNode) Close() error { return nil }

func openClusterTestReplica(t *testing.T, st *store.Store, broker realtime.Broker, nowFn func() time.Time) *testEnv {
	t.Helper()
	repDir := t.TempDir()
	cfg := config.DefaultConfig()
	cfg.Mode = config.ModeServer
	cfg.DataDir = repDir
	cfg.BaseURL = "https://metis.example.com"
	cfg.SecretKey = "0123456789abcdef0123456789abcdef"
	cfg.Mailer = "console"

	authSvc := auth.NewService(st, auth.Config{SecretKey: []byte(cfg.SecretKey), BaseURL: cfg.BaseURL, Now: nowFn})
	bs, err := blob.NewStore(repDir, cfg.MaxUploadBytes, cfg.WorkspaceQuotaBytes)
	if err != nil {
		t.Fatal(err)
	}
	rend, err := view.NewRenderer("unit7-cluster")
	if err != nil {
		t.Fatal(err)
	}
	hub := realtime.NewHub(realtime.HubOptions{
		Broker:         broker,
		AllowedOrigins: []string{cfg.BaseURL},
		Now:            nowFn,
	})
	t.Cleanup(func() { _ = hub.Close() })

	srv, err := New(Deps{
		Config:   cfg,
		Store:    st,
		Auth:     authSvc,
		Audit:    audit.NewService(st),
		View:     rend,
		Jobs:     jobs.NewPool(st, mailer.NewConsoleMailer(), jobs.Options{Clock: nowFn}),
		Mailer:   mailer.NewConsoleMailer(),
		Blob:     blob.NewService(st, bs, nowFn),
		ACLCache: acl.NewCache(acl.DefaultCacheCapacity, acl.DefaultCacheTTL, nowFn),
		Hub:      hub,
		Now:      nowFn,
	})
	if err != nil {
		t.Fatal(err)
	}
	return &testEnv{store: st, auth: authSvc, server: srv, now: nowFn()}
}

func TestServerClusterACLInvalidationAndWSRevocation(t *testing.T) {
	runSuite := func(t *testing.T, st *store.Store, brokerA, brokerB realtime.Broker) {
		t.Helper()
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		base := "https://metis.example.com"
		nowFn := func() time.Time { return time.Now().UTC() }

		repA := openClusterTestReplica(t, st, brokerA, nowFn)
		repB := openClusterTestReplica(t, st, brokerB, nowFn)

		owner, ownerCookies, ownerCSRF := loginTestUser(t, repA, "u7-owner@example.com", "Owner", "strong-u7-owner-pass-123")
		member, memberCookies, memberCSRF := loginTestUser(t, repA, "u7-member@example.com", "Member", "strong-u7-member-pass-123")

		ws, err := st.CreateWorkspace(ctx, "u7-ws-"+ids.New()[:6], "Unit 7 WS", owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		mem, err := st.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, nowFn())
		if err != nil {
			t.Fatal(err)
		}
		ownerMem, err := st.GetWorkspaceMembership(ctx, ws.ID, owner.ID)
		if err != nil {
			t.Fatal(err)
		}
		pg, err := st.CreatePage(ctx, store.CreatePageInput{
			WorkspaceID:   ws.ID,
			OwnerMemberID: &ownerMem.ID,
			Title:         "Cluster ACL Page",
			CreatedBy:     owner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
		grant, err := st.UpsertPageACL(ctx, ws.ID, pg.ID, member.ID, "edit", owner.ID, nowFn())
		if err != nil {
			t.Fatal(err)
		}

		// 1. Warm Replica B's ACL cache via HTTP snapshot read by member.
		recWarm := doAuthedForm(repB, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot", memberCookies, nil)
		if recWarm.Code != http.StatusOK {
			t.Fatalf("expected member snapshot 200 on Replica B, got %d: %s", recWarm.Code, recWarm.Body.String())
		}
		if repB.server.aclCache.Len() == 0 {
			t.Fatalf("expected Replica B aclCache to be populated after snapshot")
		}
		pgBefore, perr := st.GetPageByID(ctx, ws.ID, pg.ID)
		if perr != nil {
			t.Fatal(perr)
		}
		wsBefore, werr := st.GetWorkspaceByID(ctx, ws.ID)
		if werr != nil {
			t.Fatal(werr)
		}
		oldCacheKey := acl.EpochKey(member.ID, pg.ID, wsBefore.ACLEpoch, pgBefore.ACLEpoch)
		if _, ok := repB.server.aclCache.Get(oldCacheKey); !ok {
			t.Fatalf("expected oldCacheKey %+v in Replica B aclCache", oldCacheKey)
		}

		// 2. Connect member's WebSocket to Replica B and subscribe to page:<id> and tree:<ws>.
		tsB := httptest.NewServer(repB.server.Handler())
		defer tsB.Close()
		wsURLB := "ws" + strings.TrimPrefix(tsB.URL, "http") + "/api/v1/ws"

		ticketReq, _ := json.Marshal(map[string]any{"workspace_id": ws.ID})
		recT := doAuthedJSONWithHeaders(repB, http.MethodPost, base+"/api/v1/ws-ticket", memberCookies, memberCSRF, nil, ticketReq)
		if recT.Code != http.StatusOK {
			t.Fatalf("ws-ticket on Replica B status=%d body=%s", recT.Code, recT.Body.String())
		}
		var tResp struct {
			Ticket string `json:"ticket"`
		}
		_ = json.Unmarshal(recT.Body.Bytes(), &tResp)

		connB, _, err := websocket.Dial(ctx, wsURLB+"?ticket="+tResp.Ticket, &websocket.DialOptions{
			HTTPHeader:   http.Header{"Origin": []string{base}},
			Subprotocols: []string{realtime.Subprotocol},
		})
		if err != nil {
			t.Fatalf("dial Replica B WS: %v", err)
		}
		defer connB.CloseNow()

		readClusterWSFrame(t, connB, realtime.FrameHello)
		subPayload, _ := json.Marshal(map[string]any{
			"type":   realtime.FrameSub,
			"topics": []string{"page:" + pg.ID, "tree:" + ws.ID},
		})
		if err := connB.Write(ctx, websocket.MessageText, subPayload); err != nil {
			t.Fatal(err)
		}
		readClusterWSFrame(t, connB, realtime.FrameSubscribed)

		// Allow Valkey subscription loop to attach if live Valkey.
		time.Sleep(100 * time.Millisecond)

		// 3. Owner revokes member's page grant on Replica A!
		recRevoke := doAuthedJSONWithHeaders(repA, http.MethodPatch, base+"/api/v1/pages/"+pg.ID+"/share/grants/"+grant.ID, ownerCookies, ownerCSRF, nil, []byte(`{"role":null}`))
		if recRevoke.Code != http.StatusOK {
			t.Fatalf("revoke grant on Replica A got %d: %s", recRevoke.Code, recRevoke.Body.String())
		}

		// Replica B WS MUST receive acl.changed with Revoked=true!
		aclF := readClusterWSFrame(t, connB, realtime.FrameACLChanged)
		if aclF.PageID != pg.ID || !aclF.Revoked {
			t.Fatalf("expected revoked acl.changed for page %s on Replica B, got %+v", pg.ID, aclF)
		}
		// Replica B's old ACL cache entry MUST be invalidated and subsequent HTTP snapshot MUST be 403!
		if _, ok := repB.server.aclCache.Get(oldCacheKey); ok {
			t.Fatalf("expected oldCacheKey %+v evicted from Replica B aclCache after Replica A revocation", oldCacheKey)
		}
		recAfter := doAuthedForm(repB, http.MethodGet, base+"/api/v1/pages/"+pg.ID+"/snapshot", memberCookies, nil)
		if recAfter.Code != http.StatusForbidden {
			t.Fatalf("expected 403 on Replica B after page ACL revocation, got %d", recAfter.Code)
		}

		// 4. Remove member from workspace and publish workspace ACL change on Replica A -> Replica B disconnects member WS!
		if err := st.RemoveMembership(ctx, ws.ID, mem.ID, nowFn()); err != nil {
			t.Fatal(err)
		}
		errCh := make(chan error, 1)
		go func() {
			rctx, rcancel := context.WithTimeout(context.Background(), clusterWSReadTimeout)
			defer rcancel()
			_, _, rerr := connB.Read(rctx)
			if rerr != nil && rctx.Err() != nil {
				rerr = fmt.Errorf("%w: read deadline expired: %v", context.DeadlineExceeded, rerr)
			}
			errCh <- rerr
		}()
		repA.server.publishPageACLChanged(ctx, ws.ID, "")

		select {
		case rerr := <-errCh:
			if rerr == nil {
				t.Fatal("expected Replica B WS closed on workspace membership revocation")
			}
			if errors.Is(rerr, context.DeadlineExceeded) {
				t.Fatalf("timed out after %s waiting for Replica B WS disconnect on workspace revocation: %v", clusterWSReadTimeout, rerr)
			}
		case <-time.After(clusterWSReadTimeout + 5*time.Second):
			t.Fatal("timed out waiting for Replica B WS disconnect on workspace revocation")
		}
	}

	t.Run("shared_pubsub_broker_sqlite", func(t *testing.T) {
		tmpDir := t.TempDir()
		st, err := store.Open(context.Background(), tmpDir, filepath.Join(tmpDir, "cluster-acl.db"), store.Options{NoLock: true})
		if err != nil {
			t.Fatal(err)
		}
		defer st.Close()
		hub := newSharedClusterHub()
		runSuite(t, st, hub.node(), hub.node())
	})

	t.Run("live_valkey_and_pg", func(t *testing.T) {
		vkAddr := strings.TrimSpace(os.Getenv("METIS_TEST_VALKEY_ADDR"))
		if vkAddr == "" {
			t.Skip("METIS_TEST_VALKEY_ADDR is not set")
		}
		vkPass := os.Getenv("METIS_TEST_VALKEY_PASSWORD")
		bA, err := realtime.NewValkeyBroker(realtime.ValkeyConfig{Addr: vkAddr, Password: vkPass, ChannelPrefix: "metis:srv-u7:"})
		if err != nil {
			t.Fatalf("NewValkeyBroker A: %v", err)
		}
		defer bA.Close()
		bB, err := realtime.NewValkeyBroker(realtime.ValkeyConfig{Addr: vkAddr, Password: vkPass, ChannelPrefix: "metis:srv-u7:"})
		if err != nil {
			t.Fatalf("NewValkeyBroker B: %v", err)
		}
		defer bB.Close()

		var st *store.Store
		if baseDSN := strings.TrimSpace(os.Getenv("METIS_TEST_PG_DSN")); baseDSN != "" {
			ctx := context.Background()
			schema := "u7_srv_" + strings.ToLower(ids.New()[:8])
			admin, aerr := store.Open(ctx, "", baseDSN, store.Options{NoMigrate: true})
			if aerr != nil {
				t.Fatalf("open pg admin: %v", aerr)
			}
			if _, aerr := admin.Writer().ExecContext(ctx, "CREATE SCHEMA "+schema+";"); aerr != nil {
				t.Fatalf("create schema: %v", aerr)
			}
			t.Cleanup(func() {
				_, _ = admin.Writer().ExecContext(context.Background(), "DROP SCHEMA IF EXISTS "+schema+" CASCADE;")
				_ = admin.Close()
			})
			u, _ := url.Parse(baseDSN)
			q := u.Query()
			q.Set("search_path", schema)
			u.RawQuery = q.Encode()
			st, err = store.Open(ctx, t.TempDir(), u.String(), store.Options{NoLock: true})
			if err != nil {
				t.Fatal(err)
			}
		} else {
			tmpDir := t.TempDir()
			st, err = store.Open(context.Background(), tmpDir, filepath.Join(tmpDir, "vk-srv.db"), store.Options{NoLock: true})
			if err != nil {
				t.Fatal(err)
			}
		}
		defer st.Close()
		runSuite(t, st, bA, bB)
	})
}

func TestServerSweepRealtimeDisconnectsRevokedMembershipAndDistributedLeases(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	base := "https://metis.example.com"
	nowFn := func() time.Time { return time.Now().UTC() }

	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "sweep-lease.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cluster := newSharedClusterHub()
	repA := openClusterTestReplica(t, st, cluster.node(), nowFn)
	repB := openClusterTestReplica(t, st, cluster.node(), nowFn)

	owner, ownerCookies, ownerCSRF := loginTestUser(t, repA, "u7-l-owner@example.com", "Owner", "strong-u7-l-owner-123")
	member, memberCookies, memberCSRF := loginTestUser(t, repA, "u7-l-member@example.com", "Member", "strong-u7-l-member-123")

	ws, err := st.CreateWorkspaceWithKind(ctx, "u7-lease-ws", "Unit 7 Lease WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	mem, err := st.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, nowFn())
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Cluster Lease Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: blkID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: owner.ID, UpdatedBy: owner.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	// 1. Cross-replica HTTP lease contention: Owner acquires on Replica A -> Member gets 409 on Replica B!
	acqOwner, _ := json.Marshal(map[string]any{"block_id": blkID, "field": "text", "conn_id": "owner-tab-1"})
	recA := doAuthedJSONWithHeaders(repA, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, acqOwner)
	if recA.Code != http.StatusOK {
		t.Fatalf("Replica A lease acquire status=%d body=%s", recA.Code, recA.Body.String())
	}

	acqMem, _ := json.Marshal(map[string]any{"block_id": blkID, "field": "text", "conn_id": "member-tab-1"})
	recB := doAuthedJSONWithHeaders(repB, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", memberCookies, memberCSRF, nil, acqMem)
	if recB.Code != http.StatusConflict {
		t.Fatalf("expected 409 Conflict on Replica B while Replica A holds lease, got %d body=%s", recB.Code, recB.Body.String())
	}

	// Owner renews on Replica B -> 200 OK, then releases on Replica B -> Member can acquire on Replica A!
	recRenewB := doAuthedJSONWithHeaders(repB, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", ownerCookies, ownerCSRF, nil, acqOwner)
	if recRenewB.Code != http.StatusOK {
		t.Fatalf("expected Owner renew on Replica B 200, got %d body=%s", recRenewB.Code, recRenewB.Body.String())
	}
	recRelB := doAuthedJSONWithHeaders(repB, http.MethodDelete, base+"/api/v1/pages/"+pg.ID+"/leases/"+blkID+"?field=text&conn_id=owner-tab-1", ownerCookies, ownerCSRF, nil, nil)
	if recRelB.Code != http.StatusNoContent {
		t.Fatalf("expected Owner release on Replica B 204, got %d body=%s", recRelB.Code, recRelB.Body.String())
	}
	recAcqMemA := doAuthedJSONWithHeaders(repA, http.MethodPost, base+"/api/v1/pages/"+pg.ID+"/leases", memberCookies, memberCSRF, nil, acqMem)
	if recAcqMemA.Code != http.StatusOK {
		t.Fatalf("expected Member acquire on Replica A after release 200, got %d body=%s", recAcqMemA.Code, recAcqMemA.Body.String())
	}

	// 2. SweepRealtime fails closed on revoked workspace membership even without PublishACLChanged.
	tsB := httptest.NewServer(repB.server.Handler())
	defer tsB.Close()
	wsURLB := "ws" + strings.TrimPrefix(tsB.URL, "http") + "/api/v1/ws"

	tReq, _ := json.Marshal(map[string]any{"workspace_id": ws.ID})
	recT := doAuthedJSONWithHeaders(repB, http.MethodPost, base+"/api/v1/ws-ticket", memberCookies, memberCSRF, nil, tReq)
	if recT.Code != http.StatusOK {
		t.Fatalf("ws-ticket status=%d body=%s", recT.Code, recT.Body.String())
	}
	var tr struct {
		Ticket string `json:"ticket"`
	}
	_ = json.Unmarshal(recT.Body.Bytes(), &tr)
	conn, _, err := websocket.Dial(ctx, wsURLB+"?ticket="+tr.Ticket, &websocket.DialOptions{
		HTTPHeader:   http.Header{"Origin": []string{base}},
		Subprotocols: []string{realtime.Subprotocol},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer conn.CloseNow()
	_, _, _ = conn.Read(ctx) // hello
	subMsg, _ := json.Marshal(map[string]any{"type": realtime.FrameSub, "topics": []string{"inbox:" + member.ID}})
	if err := conn.Write(ctx, websocket.MessageText, subMsg); err != nil {
		t.Fatal(err)
	}
	_, _, _ = conn.Read(ctx) // subscribed

	// Remove membership directly in DB without calling PublishACLChanged, then run SweepRealtime.
	if err := st.RemoveMembership(ctx, ws.ID, mem.ID, nowFn()); err != nil && !errors.Is(err, store.ErrNotFound) {
		t.Fatal(err)
	}
	errCh := make(chan error, 1)
	go func() {
		rctx, rcancel := context.WithTimeout(context.Background(), clusterWSReadTimeout)
		defer rcancel()
		_, _, rerr := conn.Read(rctx)
		if rerr != nil && rctx.Err() != nil {
			rerr = fmt.Errorf("%w: read deadline expired: %v", context.DeadlineExceeded, rerr)
		}
		errCh <- rerr
	}()
	repB.server.SweepRealtime(ctx)

	select {
	case rerr := <-errCh:
		if rerr == nil {
			t.Fatal("expected SweepRealtime to close WS when workspace membership was revoked")
		}
		if errors.Is(rerr, context.DeadlineExceeded) {
			t.Fatalf("timed out after %s waiting for SweepRealtime to close revoked-membership WS: %v", clusterWSReadTimeout, rerr)
		}
	case <-time.After(clusterWSReadTimeout + 5*time.Second):
		t.Fatal("timed out waiting for SweepRealtime to close revoked-membership WS")
	}
}
