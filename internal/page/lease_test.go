package page

import (
	"context"
	"database/sql"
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

	// Renewal at t0 + 5s skips SQL UpsertLease because SQL ExpiresAt still has 10s > LeaseGrace.
	advance(5 * time.Second)
	st.ResetQueryCount()
	l1, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil || l1.ID != l0.ID {
		t.Fatalf("renew at +5s failed: %+v err=%v", l1, err)
	}
	// Only 1 SQL query (GetLease lookupAuthoritative), 0 SQL UpsertLease writes.
	if q := st.QueryCount(); q != 1 {
		t.Fatalf("expected 1 SQL query (lookup only, 0 upsert writes) on +5s broker renewal, got %d", q)
	}

	// Verify SQL expires_at was NOT rewritten at +5s.
	row, err := st.GetLease(ctx, pg.ID, bID, "text")
	if err != nil {
		t.Fatal(err)
	}
	if !row.ExpiresAt.Equal(l0.ExpiresAt) {
		t.Fatalf("expected SQL expires_at to stay %v on skipped renewal, got %v", l0.ExpiresAt, row.ExpiresAt)
	}

	// Renewal at t0 + 13s (within LeaseGrace of SQL expiry) refreshes SQL so lease stays valid past 15s!
	advance(8 * time.Second)
	l2, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", user.ID, "Owner", "tab-1")
	if err != nil || l2.ID != l0.ID {
		t.Fatalf("renew at +13s failed: %+v err=%v", l2, err)
	}
	advance(3 * time.Second) // t0 + 16s (> initial 15s TTL)
	if err := lm.ValidateHeldForConn(ctx, pg.ID, bID, "text", user.ID, l0.ID, "tab-1"); err != nil {
		t.Fatalf("expected renewed lease to remain valid at +16s, got %v", err)
	}
}
