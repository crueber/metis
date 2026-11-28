package page

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type testEnv struct {
	store   *store.Store
	wsID    string
	pageID  string
	userA   string
	userB   string
	clockMu sync.Mutex
	now     time.Time
	leases  *LeaseManager
	svc     *Service
}

func newTestEnv(t *testing.T) *testEnv {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })

	uA, err := st.CreateUser(ctx, "alice@acme.test", "hash", "Alice", false)
	if err != nil {
		t.Fatal(err)
	}
	uB, err := st.CreateUser(ctx, "bob@acme.test", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "acme", "Acme", uA.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "D2 Editor Spec",
		CreatedBy:   uA.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	env := &testEnv{
		store:  st,
		wsID:   ws.ID,
		pageID: pg.ID,
		userA:  uA.ID,
		userB:  uB.ID,
		now:    time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC),
	}
	clockFn := func() time.Time {
		env.clockMu.Lock()
		defer env.clockMu.Unlock()
		return env.now
	}
	env.leases = NewLeaseManager(st, clockFn)
	env.svc = NewService(st, env.leases)
	env.svc.Now = clockFn
	return env
}

func (e *testEnv) advance(d time.Duration) {
	e.clockMu.Lock()
	defer e.clockMu.Unlock()
	e.now = e.now.Add(d)
}

func TestSplitMergeExactRoundtrip(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1ID := ids.New()
	origProps := json.RawMessage(`{"text":[{"t":"text","v":"Hello "},{"t":"text","v":"bold","m":["b"]},{"t":"text","v":" world"}]}`)
	resp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		IdempotencyKey: ids.New(),
		BaseVersion:    1,
		Ops: []Op{{
			OpID:    ids.New(),
			Kind:    "insert_block",
			BlockID: b1ID,
			Type:    block.TypeParagraph,
			Props:   origProps,
		}},
	})
	if err != nil || resp.PageVersion != 2 {
		t.Fatalf("insert failed: resp=%+v err=%v", resp, err)
	}

	lease, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1ID, "text", env.userA, "Alice", "conn-a1")
	if err != nil {
		t.Fatalf("AcquireOrRenew failed: %v", err)
	}

	b2ID := ids.New()
	splitResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		IdempotencyKey: ids.New(),
		BaseVersion:    2,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "split",
			BlockID:      b1ID,
			BlockVersion: 1,
			IntoID:       b2ID,
			Offset:       8, // "Hello bo" | "ld world" (splits inside bold span)
			LeaseID:      lease.ID,
		}},
	})
	if err != nil || splitResp.PageVersion != 3 || splitResp.Applied[0].CreatedID != b2ID {
		t.Fatalf("split failed: resp=%+v err=%v", splitResp, err)
	}

	snapMid, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil || len(snapMid.Blocks) != 2 {
		t.Fatalf("expected 2 blocks after split, got %d err=%v", len(snapMid.Blocks), err)
	}

	mergeResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		IdempotencyKey: ids.New(),
		BaseVersion:    3,
		Ops: []Op{{
			OpID:    ids.New(),
			Kind:    "merge",
			BlockID: b2ID,
			IntoID:  b1ID,
			LeaseID: lease.ID,
		}},
	})
	if err != nil || mergeResp.PageVersion != 4 {
		t.Fatalf("merge failed: resp=%+v err=%v", mergeResp, err)
	}

	snapAfter, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil || len(snapAfter.Blocks) != 1 {
		t.Fatalf("expected 1 block after merge, got %d err=%v", len(snapAfter.Blocks), err)
	}

	wantNorm, _, _ := block.Validate(block.TypeParagraph, origProps)
	if snapAfter.Blocks[0].Props != string(wantNorm) {
		t.Errorf("split->merge did not exact-roundtrip:\n got: %s\nwant: %s", snapAfter.Blocks[0].Props, string(wantNorm))
	}
}

func TestDeleteRestoreSameIndex(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1, b2, b3 := ids.New(), ids.New(), ids.New()
	resp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", BlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"First"}]}`)},
			{OpID: ids.New(), Kind: "insert", BlockID: b2, AfterID: &b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Second"}]}`)},
			{OpID: ids.New(), Kind: "insert", BlockID: b3, AfterID: &b2, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Third"}]}`)},
		},
	})
	if err != nil {
		t.Fatalf("insert 3 blocks failed: %v", err)
	}

	delResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: resp.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "delete_block", BlockID: b2, Mode: "subtree"}},
	})
	if err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	snapDel, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil || len(snapDel.Blocks) != 2 {
		t.Fatalf("expected 2 live blocks, got %d err=%v", len(snapDel.Blocks), err)
	}

	restResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: delResp.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "restore_block", BlockID: b2}},
	})
	if err != nil {
		t.Fatalf("restore failed: %v", err)
	}

	snapRest, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil || len(snapRest.Blocks) != 3 {
		t.Fatalf("expected 3 blocks after restore, got %d err=%v", len(snapRest.Blocks), err)
	}
	if snapRest.Blocks[0].ID != b1 || snapRest.Blocks[1].ID != b2 || snapRest.Blocks[2].ID != b3 {
		t.Errorf("restored block not at same index: got [%s, %s, %s], want [%s, %s, %s]",
			snapRest.Blocks[0].ID, snapRest.Blocks[1].ID, snapRest.Blocks[2].ID, b1, b2, b3)
	}
	_ = restResp
}

func TestSixthIndentRejected422AndOutdentMoveCycle(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Create 6 sibling blocks at depth 0; indenting into chain 0->1->2->3->4 works (depth 0..4),
	// and 6th level (depth 5) must fail with ErrInvalidMove (422).
	idsList := make([]string, 6)
	ops := make([]Op, 6)
	for i := 0; i < 6; i++ {
		idsList[i] = ids.New()
		var after *string
		if i > 0 {
			prev := idsList[i-1]
			after = &prev
		}
		ops[i] = Op{
			OpID:    ids.New(),
			Kind:    "insert",
			BlockID: idsList[i],
			AfterID: after,
			Type:    block.TypeParagraph,
			Props:   json.RawMessage(fmt.Sprintf(`{"text":[{"t":"text","v":"L%d"}]}`, i)),
		}
	}

	resp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops:         ops,
	})
	if err != nil {
		t.Fatalf("insert 6 blocks failed: %v", err)
	}

	pv := resp.PageVersion
	// Build depth 1..4 by indenting idsList[1..4] repeatedly under their previous sibling.
	for targetIdx := 1; targetIdx <= 4; targetIdx++ {
		for step := 0; step < targetIdx; step++ {
			r, err := env.svc.ApplyBatch(ctx, BatchRequest{
				WorkspaceID: env.wsID,
				PageID:      env.pageID,
				ActorID:     env.userA,
				BaseVersion: pv,
				Ops:         []Op{{OpID: ids.New(), Kind: "indent", BlockID: idsList[targetIdx]}},
			})
			if err != nil {
				t.Fatalf("indent targetIdx=%d step=%d failed: %v", targetIdx, step, err)
			}
			pv = r.PageVersion
		}
	}

	// Now indent idsList[5] 4 times to reach depth 4 (under idsList[3]), then 5th indent under idsList[4] (depth 5) MUST fail!
	for step := 0; step < 4; step++ {
		r, err := env.svc.ApplyBatch(ctx, BatchRequest{
			WorkspaceID: env.wsID,
			PageID:      env.pageID,
			ActorID:     env.userA,
			BaseVersion: pv,
			Ops:         []Op{{OpID: ids.New(), Kind: "indent", BlockID: idsList[5]}},
		})
		if err != nil {
			t.Fatalf("indent[5] step=%d failed: %v", step, err)
		}
		pv = r.PageVersion
	}

	// Attempting to indent idsList[5] to depth 5 (6th level) must fail with ErrInvalidMove.
	_, err = env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: pv,
		Ops:         []Op{{OpID: ids.New(), Kind: "indent", BlockID: idsList[5]}},
	})
	if !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("expected ErrInvalidMove on 6th level (depth 5) indent, got %v", err)
	}

	// Cycle check: moving idsList[0] under idsList[4] must fail with ErrInvalidMove.
	parentCycle := idsList[4]
	_, err = env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: pv,
		Ops:         []Op{{OpID: ids.New(), Kind: "move_block", BlockID: idsList[0], ParentID: &parentCycle}},
	})
	if !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("expected ErrInvalidMove on cycle move, got %v", err)
	}

	// Outdent idsList[5] once (depth 4 -> 3) succeeds.
	outResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: pv,
		Ops:         []Op{{OpID: ids.New(), Kind: "outdent", BlockID: idsList[5]}},
	})
	if err != nil {
		t.Fatalf("outdent failed: %v", err)
	}
	_ = outResp
}

func TestIdempotentReplayCommitsOnceAndRejectsReuse(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	idemKey := ids.New()
	opID := ids.New()
	bID := ids.New()

	req := BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		IdempotencyKey: idemKey,
		BaseVersion:    1,
		Ops: []Op{{
			OpID:    opID,
			Kind:    "insert",
			BlockID: bID,
			Type:    block.TypeParagraph,
			Props:   json.RawMessage(`{"text":[{"t":"text","v":"Once"}]}`),
		}},
	}

	r1, err := env.svc.ApplyBatch(ctx, req)
	if err != nil || r1.Replayed || r1.PageVersion != 2 {
		t.Fatalf("first apply failed: %+v err=%v", r1, err)
	}

	// Replay with identical payload -> Replayed=true, same PageVersion=2, no second commit.
	r2, err := env.svc.ApplyBatch(ctx, req)
	if err != nil || !r2.Replayed || r2.PageVersion != 2 {
		t.Fatalf("replay failed: %+v err=%v", r2, err)
	}

	// Reuse same key with different payload -> ErrIdempotencyReused (409).
	reqDiff := req
	reqDiff.Ops = []Op{{
		OpID:    ids.New(),
		Kind:    "insert",
		BlockID: ids.New(),
		Type:    block.TypeParagraph,
		Props:   json.RawMessage(`{"text":[{"t":"text","v":"Different"}]}`),
	}}
	if _, err := env.svc.ApplyBatch(ctx, reqDiff); !errors.Is(err, ErrIdempotencyReused) {
		t.Fatalf("expected ErrIdempotencyReused, got %v", err)
	}

	// Confirm only 1 block exists in DB.
	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil || len(snap.Blocks) != 1 || snap.PageVersion != 2 {
		t.Fatalf("expected 1 block at page_version 2, got blocks=%d pv=%d err=%v", len(snap.Blocks), snap.PageVersion, err)
	}
}

func TestAtomicRollbackConvertUpdatePropsNotificationsAndSnapshotSince(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1 := ids.New()
	b2 := ids.New()
	r1, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", BlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Hi "},{"t":"mention","id":"` + env.userB + `","v":"@Bob"}]}`)},
			{OpID: ids.New(), Kind: "insert", BlockID: b2, AfterID: &b1, Type: block.TypeTodo, Props: json.RawMessage(`{"checked":false,"text":[{"t":"text","v":"Task"}]}`)},
		},
	})
	if err != nil {
		t.Fatalf("initial insert failed: %v", err)
	}

	// Verify mention notification was enqueued for userB.
	var notifCount int
	if err := env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE user_id = ? AND type = 'mention';`, env.userB).Scan(&notifCount); err != nil || notifCount != 1 {
		t.Fatalf("expected 1 mention notification, got %d err=%v", notifCount, err)
	}

	// Atomic batch where op1 is valid insert and op2 fails (missing lease on b1) -> op1 MUST roll back!
	ghostID := ids.New()
	_, err = env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", BlockID: ghostID, Type: block.TypeDivider, Props: json.RawMessage(`{}`)},
			{OpID: ids.New(), Kind: "update_text", BlockID: b1, BlockVersion: 1, Spans: []block.Span{{T: block.SpanText, V: "No lease"}}},
		},
	})
	if !errors.Is(err, ErrLeaseRequired) {
		t.Fatalf("expected ErrLeaseRequired, got %v", err)
	}
	snapCheck, _ := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if len(snapCheck.Blocks) != 2 || snapCheck.PageVersion != r1.PageVersion {
		t.Fatalf("atomic rollback failed: blocks=%d pv=%d", len(snapCheck.Blocks), snapCheck.PageVersion)
	}

	// Convert b2 (todo -> callout) and update_props on b2.
	convResp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{
			{OpID: ids.New(), Kind: "convert", BlockID: b2, BlockVersion: 1, Type: block.TypeCallout},
			{OpID: ids.New(), Kind: "update_props", BlockID: b2, BlockVersion: 2, Patch: json.RawMessage(`{"tone":"warning"}`)},
		},
	})
	if err != nil {
		t.Fatalf("convert+update_props failed: %v", err)
	}

	// Snapshot delta ?since=r1.PageVersion returns only b2.
	delta, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, r1.PageVersion, nil)
	if err != nil || len(delta.Blocks) != 1 || delta.Blocks[0].ID != b2 || delta.Blocks[0].Type != block.TypeCallout {
		t.Fatalf("snapshot since delta mismatch: %+v err=%v", delta.Blocks, err)
	}
	_ = convResp
}

func TestLeaseTTLGraceAndSameUserOtherTab(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1 := ids.New()
	_, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops:         []Op{{OpID: ids.New(), Kind: "insert", BlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Base"}]}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}

	l1, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userA, "Alice", "tab-1")
	if err != nil {
		t.Fatalf("AcquireOrRenew failed: %v", err)
	}

	// Same user, different conn_id -> denied (ErrLeaseHeld).
	if _, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userA, "Alice", "tab-2"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld for same user different tab, got %v", err)
	}

	// Different user while live -> denied (NO steal while live).
	if _, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userB, "Bob", "tab-b"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld while live, got %v", err)
	}

	// Advance +15s (expired, inside 3s grace window) -> still denied for Bob!
	env.advance(15 * time.Second)
	if _, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userB, "Bob", "tab-b"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld inside 3s grace window, got %v", err)
	}
	// ValidateHeld for expired lease returns ErrLeaseRequired.
	if err := env.leases.ValidateHeld(ctx, env.pageID, b1, "text", env.userA, l1.ID); !errors.Is(err, ErrLeaseRequired) {
		t.Fatalf("expected ErrLeaseRequired after expiry, got %v", err)
	}

	// Advance +3s (total 18s = TTL + grace) -> Bob can now take over!
	env.advance(3 * time.Second)
	l2, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userB, "Bob", "tab-b")
	if err != nil || l2.HolderID != env.userB {
		t.Fatalf("expected Bob takeover after 18s, got %+v err=%v", l2, err)
	}
	active := env.leases.ListActive(ctx, env.pageID)
	if len(active) != 1 || active[0].HolderID != env.userB {
		t.Fatalf("ListActive mismatch: %+v", active)
	}

	if err := env.leases.Release(ctx, env.pageID, b1, "text", env.userB, "tab-b"); err != nil {
		t.Fatalf("Release failed: %v", err)
	}
	if len(env.leases.ListActive(ctx, env.pageID)) != 0 {
		t.Fatalf("expected 0 active leases after release")
	}
}

func TestLeaseOverlap200(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1 := ids.New()
	resp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops:         []Op{{OpID: ids.New(), Kind: "insert", BlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"init"}]}`)}},
	})
	if err != nil {
		t.Fatal(err)
	}

	blockVer := int64(1)
	pageVer := resp.PageVersion

	for round := 0; round < 200; round++ {
		// Force concurrent lease race between Alice (connA) and Bob (connB).
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)

		type raceOutcome struct {
			user  string
			conn  string
			lease Lease
			err   error
		}
		outcomes := make([]raceOutcome, 2)

		raceAcquire := func(idx int, uid, name, conn string) {
			defer wg.Done()
			<-start
			l, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", uid, name, conn)
			outcomes[idx] = raceOutcome{user: uid, conn: conn, lease: l, err: err}
		}

		go raceAcquire(0, env.userA, "Alice", fmt.Sprintf("cA-%d", round))
		go raceAcquire(1, env.userB, "Bob", fmt.Sprintf("cB-%d", round))
		close(start)
		wg.Wait()

		var winners, losers []raceOutcome
		for _, o := range outcomes {
			if o.err == nil {
				winners = append(winners, o)
			} else {
				if !errors.Is(o.err, ErrLeaseHeld) {
					t.Fatalf("round %d: loser got unexpected error %v (want ErrLeaseHeld)", round, o.err)
				}
				losers = append(losers, o)
			}
		}
		if len(winners) != 1 || len(losers) != 1 {
			t.Fatalf("round %d: expected exactly 1 winner and 1 loser, got %d winners / %d losers", round, len(winners), len(losers))
		}

		winner := winners[0]
		loser := losers[0]
		expectedText := fmt.Sprintf("round-%d-by-%s", round, winner.user)

		// Now concurrently attempt update_text from both winner and loser against blockVer.
		var writeWG sync.WaitGroup
		writeWG.Add(2)
		writeStart := make(chan struct{})
		var winSuccess atomic.Int32
		var loserRejected atomic.Int32

		go func() {
			defer writeWG.Done()
			<-writeStart
			wr, werr := env.svc.ApplyBatch(ctx, BatchRequest{
				WorkspaceID:    env.wsID,
				PageID:         env.pageID,
				ActorID:        winner.user,
				IdempotencyKey: ids.New(),
				BaseVersion:    pageVer,
				Ops: []Op{{
					OpID:         ids.New(),
					Kind:         "update_text",
					BlockID:      b1,
					BlockVersion: blockVer,
					Spans:        []block.Span{{T: block.SpanText, V: expectedText}},
					LeaseID:      winner.lease.ID,
				}},
			})
			if werr != nil || len(wr.Applied) != 1 {
				t.Errorf("round %d: winner write failed: resp=%+v err=%v", round, wr, werr)
				return
			}
			winSuccess.Add(1)
		}()

		go func() {
			defer writeWG.Done()
			<-writeStart
			_, lerr := env.svc.ApplyBatch(ctx, BatchRequest{
				WorkspaceID:    env.wsID,
				PageID:         env.pageID,
				ActorID:        loser.user,
				IdempotencyKey: ids.New(),
				BaseVersion:    pageVer,
				Ops: []Op{{
					OpID:         ids.New(),
					Kind:         "update_text",
					BlockID:      b1,
					BlockVersion: blockVer,
					Spans:        []block.Span{{T: block.SpanText, V: "SILENT-OVERWRITE"}},
				}},
			})
			if !errors.Is(lerr, ErrLeaseHeld) && !errors.Is(lerr, ErrTextConflict) {
				t.Errorf("round %d: loser write expected ErrLeaseHeld/ErrTextConflict, got %v", round, lerr)
				return
			}
			loserRejected.Add(1)
		}()

		close(writeStart)
		writeWG.Wait()

		if winSuccess.Load() != 1 || loserRejected.Load() != 1 {
			t.Fatalf("round %d: winSuccess=%d loserRejected=%d", round, winSuccess.Load(), loserRejected.Load())
		}

		blockVer++
		pageVer++

		// Advance clock past TTL (15s) + Grace (3s) so next round forces a fresh race.
		env.advance(LeaseTTL + LeaseGrace + time.Millisecond)
	}

	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, []string{b1})
	if err != nil || len(snap.Blocks) != 1 {
		t.Fatalf("final snapshot failed: %v", err)
	}
	if snap.Blocks[0].Version != 201 {
		t.Fatalf("expected final block version 201 (0 silent overwrites), got %d", snap.Blocks[0].Version)
	}
	if snap.Blocks[0].PlainText == "SILENT-OVERWRITE" {
		t.Fatalf("detected silent overwrite!")
	}
}

func TestTableRowVersionDeleteModeBlockMoveRebalanceAndSetRowValue(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Insert table, parent+child, and verify 48B rebalance via repeated prepends.
	tblID := ids.New()
	pID := ids.New()
	cID := ids.New()
	r1, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops: []Op{
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: tblID,
				Type:    block.TypeTable,
				Props:   json.RawMessage(`{"header":true,"rows":[[{"t":"text","v":"H1"}],[[{"t":"text","v":"V1"}]]]}`),
			},
			{OpID: ids.New(), Kind: "insert", BlockID: pID, AfterID: &tblID, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Parent"}]}`)},
			{OpID: ids.New(), Kind: "insert", BlockID: cID, ParentID: &pID, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"Child"}]}`)},
		},
	})
	if err != nil {
		t.Fatalf("setup failed: %v", err)
	}

	// update_props on table with row_id + row_version (bumps row_version 1 -> 2, and rejects stale row_version 1).
	rowID := "1"
	rv1 := int64(1)
	r2, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      tblID,
			BlockVersion: 1,
			RowID:        &rowID,
			RowVersion:   &rv1,
			Patch:        json.RawMessage(`{"rows":[[{"t":"text","v":"H1"}],[[{"t":"text","v":"V2"}]]]}`),
		}},
	})
	if err != nil {
		t.Fatalf("table update_props failed: %v", err)
	}
	if _, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r2.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      tblID,
			BlockVersion: 2,
			RowID:        &rowID,
			RowVersion:   &rv1,
			Patch:        json.RawMessage(`{"header":false}`),
		}},
	}); !errors.Is(err, ErrPropsConflict) {
		t.Fatalf("expected ErrPropsConflict on stale row_version, got %v", err)
	}

	// delete mode "block" promotes cID to root!
	r3, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r2.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "delete", BlockID: pID, Mode: "block"}},
	})
	if err != nil {
		t.Fatalf("delete mode=block failed: %v", err)
	}
	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, []string{cID})
	if err != nil || len(snap.Blocks) != 1 || snap.Blocks[0].ParentBlockID != nil || snap.Blocks[0].Depth != 0 {
		t.Fatalf("expected child promoted to root: %+v err=%v", snap.Blocks, err)
	}

	// Move cID before tblID.
	r4, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r3.PageVersion,
		Ops:         []Op{{OpID: ids.New(), Kind: "move", BlockID: cID, AfterID: nil}},
	})
	if err != nil {
		t.Fatalf("move failed: %v", err)
	}

	// Force >48B key via repeated prepends and confirm NeedsRebalance triggers automatic rebalance to 4B keys.
	pv := r4.PageVersion
	for i := 0; i < 55; i++ {
		res, err := env.svc.ApplyBatch(ctx, BatchRequest{
			WorkspaceID: env.wsID,
			PageID:      env.pageID,
			ActorID:     env.userA,
			BaseVersion: pv,
			Ops: []Op{{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: ids.New(),
				Type:    block.TypeDivider,
				Props:   json.RawMessage(`{}`),
			}},
		})
		if err != nil {
			t.Fatalf("prepend %d failed: %v", i, err)
		}
		pv = res.PageVersion
	}
	allSnap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range allSnap.Blocks {
		if len(b.OrderKey) > block.MaxOrderKeyBytes {
			t.Fatalf("expected rebalanced order_key <= 48B, got len=%d (%q)", len(b.OrderKey), b.OrderKey)
		}
	}

	// set_row_value op on a collection row.
	var colID, propID, rowPageID string
	colID = ids.New()
	propID = ids.New()
	rowPage, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: env.wsID,
		Title:       "DB Host",
		CreatedBy:   env.userA,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO collection (id, workspace_id, page_id, name) VALUES (?, ?, ?, 'Tasks');`,
		colID, env.wsID, rowPage.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.store.Writer().ExecContext(ctx,
		`INSERT INTO property (id, workspace_id, collection_id, name, type, position) VALUES (?, ?, ?, 'Status', 'text', 'V');`,
		propID, env.wsID, colID); err != nil {
		t.Fatal(err)
	}
	rp, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID:  env.wsID,
		CollectionID: &colID,
		Kind:         "row",
		Title:        "Row 1",
		CreatedBy:    env.userA,
	})
	if err != nil {
		t.Fatal(err)
	}
	rowPageID = rp.ID

	if _, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: pv,
		Ops: []Op{{
			OpID:       ids.New(),
			Kind:       "set_row_value",
			RowPageID:  rowPageID,
			PropertyID: propID,
			Value:      json.RawMessage(`"In Progress"`),
		}},
	}); err != nil {
		t.Fatalf("set_row_value failed: %v", err)
	}
}

func TestCoalescedMultiOpBatchSinglePageVersion(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Seed an initial todo block b4 at page version 1 -> 2.
	b4ID := ids.New()
	r1, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops: []Op{{
			OpID:    ids.New(),
			Kind:    "insert",
			BlockID: b4ID,
			Type:    block.TypeTodo,
			Props:   json.RawMessage(`{"checked":false,"text":[{"t":"text","v":"Task 1"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("seed b4 failed: %v", err)
	}

	// Ensure existing block without a lease still rejects update_text.
	_, err = env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      b4ID,
			BlockVersion: 1,
			Spans:        []block.Span{{T: "text", V: "Should fail"}},
		}},
	})
	if !errors.Is(err, ErrLeaseRequired) {
		t.Fatalf("expected ErrLeaseRequired on pre-existing block without lease, got %v", err)
	}

	// Coalesced batch: insert b2 (with empty string ParentID), update_text b2,
	// split b2 -> b3, update_text b3, update_props b4 — all without pre-acquired leases on b2/b3.
	b2ID := ids.New()
	b3ID := ids.New()
	emptyParent := ""
	res, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{
			{
				OpID:          ids.New(),
				Kind:          "insert_block",
				ClientBlockID: b2ID,
				ParentID:      &emptyParent,
				AfterID:       &b4ID,
				Type:          block.TypeParagraph,
				Props:         json.RawMessage(`{"text":[{"t":"text","v":"Initial"}]}`),
			},
			{
				OpID:         ids.New(),
				Kind:         "update_text",
				BlockID:      b2ID,
				BlockVersion: 1,
				Spans:        []block.Span{{T: "text", V: "HelloWorld"}},
			},
			{
				OpID:         ids.New(),
				Kind:         "split",
				BlockID:      b2ID,
				IntoID:       b3ID,
				BlockVersion: 1,
				Offset:       5,
			},
			{
				OpID:         ids.New(),
				Kind:         "update_text",
				BlockID:      b3ID,
				BlockVersion: 1,
				Spans:        []block.Span{{T: "text", V: "EditedRight"}},
			},
			{
				OpID:         ids.New(),
				Kind:         "update_props",
				BlockID:      b4ID,
				BlockVersion: 1,
				Patch:        json.RawMessage(`{"checked":true}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("coalesced multi-op batch failed: %v", err)
	}
	if res.PageVersion != r1.PageVersion+1 {
		t.Fatalf("expected single page version increment to %d, got %d", r1.PageVersion+1, res.PageVersion)
	}

	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.Blocks) != 3 {
		t.Fatalf("expected 3 blocks, got %d", len(snap.Blocks))
	}
	if snap.Blocks[0].ID != b4ID || snap.Blocks[1].ID != b2ID || snap.Blocks[2].ID != b3ID {
		t.Fatalf("unexpected block order: [%s, %s, %s]", snap.Blocks[0].ID, snap.Blocks[1].ID, snap.Blocks[2].ID)
	}
	if snap.Blocks[1].ParentBlockID != nil || snap.Blocks[1].Depth != 0 {
		t.Fatalf("expected normalized root parent/depth, got parent=%v depth=%d", snap.Blocks[1].ParentBlockID, snap.Blocks[1].Depth)
	}
	if snap.Blocks[1].PlainText != "Hello" || snap.Blocks[2].PlainText != "EditedRight" {
		t.Fatalf("unexpected texts: b2=%q b3=%q", snap.Blocks[1].PlainText, snap.Blocks[2].PlainText)
	}
	var todoProps block.TodoProps
	if err := json.Unmarshal([]byte(snap.Blocks[0].Props), &todoProps); err != nil || !todoProps.Checked {
		t.Fatalf("expected b4 checked=true, got %s (err=%v)", snap.Blocks[0].Props, err)
	}
}

func TestAfterIDStrictOrderingPrependFalseAndAllBlockTypes(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()
	appendFlag := false

	p1ID := ids.New()
	p2ID := ids.New()
	tblID := ids.New()
	dbID := ids.New()
	imgID := ids.New()
	fileID := ids.New()
	divID := ids.New()
	assetFileID := ids.New()
	assetDocID := ids.New()
	colID := ids.New()
	viewID := ids.New()

	// Insert p1, then p2 after p1.
	r1, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Ops: []Op{
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: p1ID,
				Type:    block.TypeParagraph,
				Props:   json.RawMessage(`{"text":[{"t":"text","v":"First"}]}`),
			},
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: p2ID,
				AfterID: &p1ID,
				Type:    block.TypeParagraph,
				Props:   json.RawMessage(`{"text":[{"t":"text","v":"Second"}]}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("insert p1/p2 failed: %v", err)
	}

	// Insert table strictly after p1 (between p1 and p2), then append database, image, file, divider with Prepend: false.
	r2, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r1.PageVersion,
		Ops: []Op{
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: tblID,
				AfterID: &p1ID,
				Type:    block.TypeTable,
				Props:   json.RawMessage(`{"header":true,"rows":[[{"t":"text","v":"A"}],[{"t":"text","v":"B"}]],"row_versions":[1,1]}`),
			},
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: dbID,
				Prepend: &appendFlag,
				Type:    block.TypeDatabase,
				Props:   json.RawMessage(fmt.Sprintf(`{"collection_id":%q,"view_id":%q}`, colID, viewID)),
			},
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: imgID,
				Prepend: &appendFlag,
				Type:    block.TypeImage,
				Props:   json.RawMessage(fmt.Sprintf(`{"file_id":%q,"alt":"Architecture diagram","caption":"System overview","width":640,"height":480}`, assetFileID)),
			},
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: fileID,
				Prepend: &appendFlag,
				Type:    block.TypeFile,
				Props:   json.RawMessage(fmt.Sprintf(`{"file_id":%q,"name":"spec.pdf","mime":"application/pdf","size_bytes":2048}`, assetDocID)),
			},
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: divID,
				Prepend: &appendFlag,
				Type:    block.TypeDivider,
				Props:   json.RawMessage(`{}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("insert remaining blocks failed: %v", err)
	}

	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil {
		t.Fatal(err)
	}
	wantOrder := []string{p1ID, tblID, p2ID, dbID, imgID, fileID, divID}
	if len(snap.Blocks) != len(wantOrder) {
		t.Fatalf("expected %d blocks, got %d", len(wantOrder), len(snap.Blocks))
	}
	for i, wantID := range wantOrder {
		if snap.Blocks[i].ID != wantID {
			t.Fatalf("index %d: expected %s, got %s", i, wantID, snap.Blocks[i].ID)
		}
	}

	// Verify image alt, caption, width, height roundtrip.
	var gotImg block.ImageProps
	if err := json.Unmarshal([]byte(snap.Blocks[4].Props), &gotImg); err != nil {
		t.Fatal(err)
	}
	if gotImg.Alt != "Architecture diagram" || gotImg.Caption != "System overview" || gotImg.Width != 640 || gotImg.Height != 480 {
		t.Fatalf("unexpected image props: %+v", gotImg)
	}

	// Expand table rows + columns via update_props WITHOUT supplying row_versions.
	r3, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r2.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      tblID,
			BlockVersion: 1,
			Patch:        json.RawMessage(`{"rows":[[{"t":"text","v":"Col1"}],[{"t":"text","v":"Col2"}],[{"t":"text","v":"Row3"}]]}`),
		}},
	})
	if err != nil {
		t.Fatalf("table row expansion failed: %v", err)
	}

	// Shrink table back to 1 row without supplying row_versions.
	if _, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: r3.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      tblID,
			BlockVersion: 2,
			Patch:        json.RawMessage(`{"rows":[[{"t":"text","v":"HeaderA"},{"t":"text","v":"HeaderB"}]]}`),
		}},
	}); err != nil {
		t.Fatalf("table row shrink failed: %v", err)
	}

	snap2, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, []string{tblID})
	if err != nil {
		t.Fatal(err)
	}
	var gotTbl block.TableProps
	if err := json.Unmarshal([]byte(snap2.Blocks[0].Props), &gotTbl); err != nil {
		t.Fatal(err)
	}
	if len(gotTbl.Rows) != 1 || len(gotTbl.Rows[0]) != 2 || len(gotTbl.RowVersions) != 1 {
		t.Fatalf("unexpected table after shrink: %+v", gotTbl)
	}
}
