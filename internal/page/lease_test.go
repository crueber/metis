package page

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

func TestLeaseManagerSkipSQLPersist(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-skip.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	user, ws, err := st.EnsureStandaloneOwner(ctx, "standalone@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Standalone Lease", CreatedBy: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	b1 := ids.New()
	b2 := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for idx, bid := range []string{b1, b2} {
			okey := "V"
			if idx == 1 {
				okey = "l"
			}
			if _, err := st.InsertBlockTx(ctx, tx, store.Block{
				ID: bid, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: okey,
				Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: user.ID, UpdatedBy: user.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	lm := NewLeaseManager(st, clockFn)
	lm.SetSkipSQLPersist(true)

	st.ResetQueryCount()
	l1, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1, "text", user.ID, "Owner", "tab-1")
	if err != nil {
		t.Fatalf("AcquireOrRenew b1: %v", err)
	}
	if _, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b2, "text", user.ID, "Owner", "tab-1"); err != nil {
		t.Fatalf("AcquireOrRenew b2: %v", err)
	}
	if err := lm.ValidateHeldForConn(ctx, pg.ID, b1, "text", user.ID, l1.ID, "tab-1"); err != nil {
		t.Fatalf("ValidateHeldForConn b1: %v", err)
	}
	if active := lm.ListActive(ctx, pg.ID); len(active) != 2 {
		t.Fatalf("expected 2 active in-memory leases, got %d", len(active))
	}
	if err := lm.Release(ctx, pg.ID, b1, "text", user.ID, "tab-1"); err != nil {
		t.Fatalf("Release b1: %v", err)
	}
	advance(LeaseTTL + time.Second)
	if expired := lm.SweepExpired(ctx); len(expired) != 1 || expired[0].BlockID != b2 {
		t.Fatalf("expected b2 to expire via SweepExpired, got %+v", expired)
	}
	if q := st.QueryCount(); q != 0 {
		t.Fatalf("expected 0 SQL queries when skipSQLPersist=true, got %d", q)
	}

	var rowCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM lease;`).Scan(&rowCount); err != nil {
		t.Fatal(err)
	}
	if rowCount != 0 {
		t.Fatalf("expected 0 SQL lease rows when skipSQLPersist=true, got %d", rowCount)
	}
}

func TestLeaseManagerBrokerSkipsRedundantRenewalSQL(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-broker-renew.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	user, ws, err := st.EnsureStandaloneOwner(ctx, "broker@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Broker Lease", CreatedBy: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	bID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: bID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: user.ID, UpdatedBy: user.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()
	lm := NewLeaseManagerWithBroker(st, broker, clockFn)

	// Initial acquire persists to SQL (ExpiresAt = t0 + 15s).
	l0, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil {
		t.Fatal(err)
	}

	// Burst renewal at t0 + 2s (< LeaseHeartbeat=5s) skips SQL UpsertLease because SQL ExpiresAt still has 13s > 10s.
	advance(2 * time.Second)
	st.ResetQueryCount()
	l1, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil || l1.ID != l0.ID {
		t.Fatalf("renew at +2s failed: %+v err=%v", l1, err)
	}
	// Only 1 SQL query (GetLease lookupAuthoritative), 0 SQL UpsertLease writes.
	if q := st.QueryCount(); q != 1 {
		t.Fatalf("expected 1 SQL query (lookup only, 0 upsert writes) on +2s burst renewal, got %d", q)
	}

	// Verify SQL expires_at was NOT rewritten at +2s.
	row, err := st.GetLease(ctx, pg.ID, bID, "text")
	if err != nil {
		t.Fatal(err)
	}
	if !row.ExpiresAt.Equal(l0.ExpiresAt) {
		t.Fatalf("expected SQL expires_at to stay %v on skipped burst renewal, got %v", l0.ExpiresAt, row.ExpiresAt)
	}

	// Renewal at t0 + 5s (remaining SQL TTL = 10s == LeaseTTL-LeaseHeartbeat) refreshes SQL!
	advance(3 * time.Second)
	l2, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil || l2.ID != l0.ID {
		t.Fatalf("renew at +5s failed: %+v err=%v", l2, err)
	}
	rowAfter, err := st.GetLease(ctx, pg.ID, bID, "text")
	if err != nil {
		t.Fatal(err)
	}
	if !rowAfter.ExpiresAt.Equal(l2.ExpiresAt) {
		t.Fatalf("expected SQL expires_at to refresh to %v at +5s, got %v", l2.ExpiresAt, rowAfter.ExpiresAt)
	}
	advance(11 * time.Second) // t0 + 16s (> initial 15s TTL, < refreshed 20s TTL)
	if err := lm.ValidateHeldForConn(ctx, pg.ID, bID, "text", user.ID, l0.ID, "tab-1"); err != nil {
		t.Fatalf("expected renewed lease to remain valid at +16s, got %v", err)
	}
}

func TestLeaseManagerDisabledMode(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-disabled.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	user, ws, err := st.EnsureStandaloneOwner(ctx, "disabled@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Disabled Lease", CreatedBy: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	bID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: bID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: user.ID, UpdatedBy: user.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()

	lm := NewLeaseManager(st, nil)
	lm.SetDisabled(true)
	if !lm.Disabled() {
		t.Fatal("expected Disabled() == true")
	}
	lm.SetBrokerIfUnset(broker)
	if lm.Broker() != nil {
		t.Fatal("expected SetBrokerIfUnset to be ignored while disabled")
	}

	st.ResetQueryCount()
	if err := lm.ValidateHeldForConn(ctx, pg.ID, bID, "text", user.ID, "", "tab-1"); err != nil {
		t.Fatalf("ValidateHeldForConn while disabled: %v", err)
	}
	if _, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, "", "text", user.ID, "Owner", "tab-1"); !errors.Is(err, ErrValidation) {
		t.Fatalf("expected ErrValidation for missing blockID while disabled, got %v", err)
	}
	syn, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "", user.ID, "Owner", "tab-1")
	if err != nil || syn.ID == "" || syn.Field != "text" {
		t.Fatalf("unexpected synthetic lease: %+v err=%v", syn, err)
	}
	if active := lm.ListActive(ctx, pg.ID); len(active) != 0 {
		t.Fatalf("expected no tracked leases in ListActive while disabled, got %+v", active)
	}
	if released, err := lm.ReleaseLease(ctx, pg.ID, bID, "text", user.ID, "tab-1", syn.ID); err != nil || released {
		t.Fatalf("ReleaseLease while disabled: released=%v err=%v", released, err)
	}
	if err := lm.Release(ctx, pg.ID, bID, "text", user.ID, "tab-1"); err != nil {
		t.Fatalf("Release while disabled: %v", err)
	}
	if byConn := lm.ReleaseByConn(ctx, user.ID, "tab-1"); len(byConn) != 0 {
		t.Fatalf("ReleaseByConn while disabled: %+v", byConn)
	}
	lm.ReleaseByBlock(ctx, pg.ID, bID)
	if expired := lm.SweepExpired(ctx); len(expired) != 0 {
		t.Fatalf("SweepExpired while disabled: %+v", expired)
	}
	if q := st.QueryCount(); q != 0 {
		t.Fatalf("expected 0 SQL queries while disabled, got %d", q)
	}
}

func TestLeaseManagerContinuous5sHeartbeatsPast15s(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-5s.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	user, ws, err := st.EnsureStandaloneOwner(ctx, "hb@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "5s Heartbeats", CreatedBy: user.ID})
	if err != nil {
		t.Fatal(err)
	}
	bID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: bID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: user.ID, UpdatedBy: user.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()
	lm := NewLeaseManagerWithBroker(st, broker, clockFn)

	l0, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil {
		t.Fatal(err)
	}

	for step := 1; step <= 5; step++ {
		advance(5 * time.Second) // +5s, +10s, +15s, +20s, +25s
		if expired := lm.SweepExpired(ctx); len(expired) != 0 {
			t.Fatalf("step %d (+%ds): unexpected expired leases before renewal: %+v", step, step*5, expired)
		}
		// ValidateHeldForConn right before renewal (at +15s, if SQL wasn't refreshed at +5s/+10s, this would fail!).
		if err := lm.ValidateHeldForConn(ctx, pg.ID, bID, "text", user.ID, l0.ID, "tab-1"); err != nil {
			t.Fatalf("step %d (+%ds): ValidateHeldForConn before renew failed: %v", step, step*5, err)
		}
		l, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
		if err != nil || l.ID != l0.ID {
			t.Fatalf("step %d (+%ds): AcquireOrRenew failed: %+v err=%v", step, step*5, l, err)
		}
		if err := lm.ValidateHeldForConn(ctx, pg.ID, bID, "text", user.ID, l0.ID, "tab-1"); err != nil {
			t.Fatalf("step %d (+%ds): ValidateHeldForConn after renew failed: %v", step, step*5, err)
		}
		if expired := lm.SweepExpired(ctx); len(expired) != 0 {
			t.Fatalf("step %d (+%ds): unexpected expired leases after renewal: %+v", step, step*5, expired)
		}
	}
}

func TestLeaseManagerSweepExpiredGraceWindow(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-grace.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	userA, ws, err := st.EnsureStandaloneOwner(ctx, "grace-a@local.metis", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	userB, err := st.CreateUser(ctx, "grace-b@local.metis", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Grace Sweep", CreatedBy: userA.ID})
	if err != nil {
		t.Fatal(err)
	}
	bID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: bID, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: userA.ID, UpdatedBy: userA.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()
	lm := NewLeaseManagerWithBroker(st, broker, clockFn)

	var expiredCalls []Lease
	lm.SetOnExpire(func(l Lease) {
		expiredCalls = append(expiredCalls, l)
	})

	if _, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", userA.ID, "Alice", "tab-a"); err != nil {
		t.Fatal(err)
	}

	// At +15s: SweepExpired fires onExpire once, but keeps memory/SQL/broker during 15s..18s grace.
	advance(LeaseTTL)
	exp1 := lm.SweepExpired(ctx)
	if len(exp1) != 1 || len(expiredCalls) != 1 {
		t.Fatalf("expected 1 onExpire call at 15s, got exp1=%d calls=%d", len(exp1), len(expiredCalls))
	}

	// At +16s: SweepExpired does not duplicate onExpire; userB gets real LeaseConflictError for userA (not "remote").
	advance(1 * time.Second)
	if exp2 := lm.SweepExpired(ctx); len(exp2) != 0 || len(expiredCalls) != 1 {
		t.Fatalf("expected no duplicate onExpire at 16s, got exp2=%d calls=%d", len(exp2), len(expiredCalls))
	}
	_, err = lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", userB.ID, "Bob", "tab-b")
	var conflict *LeaseConflictError
	if !errors.As(err, &conflict) || conflict.HolderID != userA.ID || conflict.HolderID == "remote" {
		t.Fatalf("expected real LeaseConflictError for userA during grace window, got %v (conflict=%+v)", err, conflict)
	}

	// At +18s: SweepExpired purges memory, SQL, and broker; userB acquires cleanly.
	advance(2 * time.Second)
	if exp3 := lm.SweepExpired(ctx); len(exp3) != 0 || len(expiredCalls) != 1 {
		t.Fatalf("expected purge without duplicate notification at 18s, got exp3=%d calls=%d", len(exp3), len(expiredCalls))
	}
	if _, err := st.GetLease(ctx, pg.ID, bID, "text"); !errors.Is(err, store.ErrNotFound) {
		t.Fatalf("expected SQL lease purged after 18s grace, got %v", err)
	}
	lB, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", userB.ID, "Bob", "tab-b")
	if err != nil || lB.HolderID != userB.ID {
		t.Fatalf("expected clean takeover by Bob after 18s sweep, got %+v err=%v", lB, err)
	}
}

func TestLeaseManagerReleaseExactAndByConn(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-exact.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 4, 12, 0, 0, 0, time.UTC)
	var mu sync.Mutex
	clockFn := func() time.Time {
		mu.Lock()
		defer mu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		mu.Lock()
		now = now.Add(d)
		mu.Unlock()
	}

	userA, ws, err := st.EnsureStandaloneOwner(ctx, "exact-a@local.metis", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Exact Release", CreatedBy: userA.ID})
	if err != nil {
		t.Fatal(err)
	}
	b1, b2, b3 := ids.New(), ids.New(), ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for idx, bid := range []string{b1, b2, b3} {
			okey := string(rune('a' + idx))
			if _, err := st.InsertBlockTx(ctx, tx, store.Block{
				ID: bid, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: okey,
				Type: block.TypeParagraph, Props: `{"text":[]}`, CreatedBy: userA.ID, UpdatedBy: userA.ID,
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()
	lm := NewLeaseManagerWithBroker(st, broker, clockFn)

	lOld, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1, "text", userA.ID, "Alice", "tab-1")
	if err != nil {
		t.Fatal(err)
	}
	// Empty connID cannot steal/release a conn-bound lease without matching leaseID.
	if released, err := lm.ReleaseLease(ctx, pg.ID, b1, "text", userA.ID, "", ""); !errors.Is(err, ErrLeaseHeld) || released {
		t.Fatalf("expected ErrLeaseHeld when releasing conn-bound lease with empty connID, got released=%v err=%v", released, err)
	}

	// Release lOld, then acquire newer lNew on tab-2; stale ReleaseLease(lOld.ID) must NOT delete lNew.
	if released, err := lm.ReleaseLease(ctx, pg.ID, b1, "text", userA.ID, "tab-1", lOld.ID); err != nil || !released {
		t.Fatalf("ReleaseLease lOld: released=%v err=%v", released, err)
	}
	lNew, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1, "text", userA.ID, "Alice", "tab-2")
	if err != nil {
		t.Fatal(err)
	}
	if released, err := lm.ReleaseLease(ctx, pg.ID, b1, "text", userA.ID, "tab-1", lOld.ID); err != nil || released {
		t.Fatalf("expected stale ReleaseLease to no-op, got released=%v err=%v", released, err)
	}
	if err := lm.ValidateHeldForConn(ctx, pg.ID, b1, "text", userA.ID, lNew.ID, "tab-2"); err != nil {
		t.Fatalf("expected newer lease lNew to remain valid, got %v", err)
	}

	// Acquire b2 on tab-2 and b3 on tab-3; ReleaseByConn(tab-2) releases b1+b2 and leaves b3.
	if _, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b2, "text", userA.ID, "Alice", "tab-2"); err != nil {
		t.Fatal(err)
	}
	lB3, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b3, "text", userA.ID, "Alice", "tab-3")
	if err != nil {
		t.Fatal(err)
	}
	rel := lm.ReleaseByConn(ctx, userA.ID, "tab-2")
	if len(rel) != 2 {
		t.Fatalf("expected ReleaseByConn(tab-2) to release 2 leases, got %d (%+v)", len(rel), rel)
	}
	if active := lm.ListActive(ctx, pg.ID); len(active) != 1 || active[0].ID != lB3.ID {
		t.Fatalf("expected only tab-3 lease %s to remain active, got %+v", lB3.ID, active)
	}
	_ = advance
}
