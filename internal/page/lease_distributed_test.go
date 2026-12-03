package page

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
)

func TestDistributedLeaseManagersSharedBroker(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "lease-dist.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	var clockMu sync.Mutex
	clockFn := func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clockMu.Lock()
		now = now.Add(d)
		clockMu.Unlock()
	}

	userA, ws, err := st.EnsureStandaloneOwner(ctx, "alice@dist.local", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	userB, err := st.CreateUser(ctx, "bob@dist.local", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Distributed Lease Page", CreatedBy: userA.ID})
	if err != nil {
		t.Fatal(err)
	}
	blockID := ids.New()
	svc := NewService(st, nil)
	if _, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     userA.ID,
		BaseVersion: int64(pg.Version),
		Ops:         []Op{{OpID: ids.New(), Kind: "insert", BlockID: blockID, Type: block.TypeParagraph, Props: []byte(`{"text":[{"t":"text","v":"hello"}]}`)}},
	}); err != nil {
		t.Fatal(err)
	}

	broker := realtime.NewInProcessBroker()
	defer broker.Close()

	lmA := NewLeaseManagerWithBroker(st, broker, clockFn)
	lmB := NewLeaseManagerWithBroker(st, broker, clockFn)

	// 1. Replica A acquires lease for Alice tab-1.
	l1, err := lmA.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", userA.ID, "Alice", "tab-1")
	if err != nil {
		t.Fatalf("lmA AcquireOrRenew: %v", err)
	}

	// 2. Replica B cannot acquire for Bob or for Alice tab-2.
	if _, err := lmB.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", userB.ID, "Bob", "tab-b"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on lmB for Bob, got %v", err)
	}
	if _, err := lmB.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", userA.ID, "Alice", "tab-2"); !errors.Is(err, ErrLeaseHeld) {
		t.Fatalf("expected ErrLeaseHeld on lmB for Alice tab-2, got %v", err)
	}

	// 3. Alice tab-1 CAN renew on Replica B (load-balanced request).
	advance(5 * time.Second)
	l2, err := lmB.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", userA.ID, "Alice", "tab-1")
	if err != nil || l2.ID != l1.ID {
		t.Fatalf("expected Alice tab-1 renew on lmB to preserve lease ID %q, got %+v err=%v", l1.ID, l2, err)
	}

	// 4. Replica B validates held, then releases -> Replica A must NOT see stale cached lease!
	if err := lmB.ValidateHeldForConn(ctx, pg.ID, blockID, "text", userA.ID, l2.ID, "tab-1"); err != nil {
		t.Fatalf("lmB ValidateHeldForConn failed: %v", err)
	}
	if err := lmB.Release(ctx, pg.ID, blockID, "text", userA.ID, "tab-1"); err != nil {
		t.Fatalf("lmB Release failed: %v", err)
	}
	if err := lmA.ValidateHeldForConn(ctx, pg.ID, blockID, "text", userA.ID, l1.ID, "tab-1"); !errors.Is(err, ErrLeaseRequired) {
		t.Fatalf("expected ErrLeaseRequired on lmA after release on lmB, got %v", err)
	}

	// 5. Bob can now acquire on Replica A.
	lBob, err := lmA.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", userB.ID, "Bob", "tab-b")
	if err != nil || lBob.HolderID != userB.ID {
		t.Fatalf("expected Bob acquire on lmA after release, got %+v err=%v", lBob, err)
	}
}

func TestDistributedLeaseMutualExclusionNoStoreAndContention(t *testing.T) {
	ctx := context.Background()
	broker := realtime.NewInProcessBroker()
	defer broker.Close()

	lmA := NewLeaseManagerWithBroker(nil, broker, nil)
	lmB := NewLeaseManagerWithBroker(nil, broker, nil)

	const rounds = 50
	for r := 0; r < rounds; r++ {
		blockID := fmt.Sprintf("blk-%d", r)
		start := make(chan struct{})
		var wg sync.WaitGroup
		wg.Add(2)
		var wins atomic.Int32
		var conflicts atomic.Int32

		tryAcquire := func(lm *LeaseManager, uid, conn string) {
			defer wg.Done()
			<-start
			_, err := lm.AcquireOrRenew(ctx, "ws1", "p1", blockID, "text", uid, uid, conn)
			if err == nil {
				wins.Add(1)
			} else if errors.Is(err, ErrLeaseHeld) {
				conflicts.Add(1)
			} else {
				t.Errorf("round %d unexpected error: %v", r, err)
			}
		}

		go tryAcquire(lmA, "user-a", "conn-a")
		go tryAcquire(lmB, "user-b", "conn-b")
		close(start)
		wg.Wait()

		if wins.Load() != 1 || conflicts.Load() != 1 {
			t.Fatalf("round %d: expected 1 winner and 1 conflict across replicas, got wins=%d conflicts=%d", r, wins.Load(), conflicts.Load())
		}
	}
}

func TestDistributedLeaseManagersLiveValkey(t *testing.T) {
	addr := os.Getenv("METIS_TEST_VALKEY_ADDR")
	if addr == "" {
		t.Skip("METIS_TEST_VALKEY_ADDR is not set")
	}
	password := os.Getenv("METIS_TEST_VALKEY_PASSWORD")
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()

	b1, err := realtime.NewValkeyBroker(realtime.ValkeyConfig{Addr: addr, Password: password, ChannelPrefix: "metis:lease-test:"})
	if err != nil {
		t.Fatalf("NewValkeyBroker b1: %v", err)
	}
	defer b1.Close()

	b2, err := realtime.NewValkeyBroker(realtime.ValkeyConfig{Addr: addr, Password: password, ChannelPrefix: "metis:lease-test:"})
	if err != nil {
		t.Fatalf("NewValkeyBroker b2: %v", err)
	}
	defer b2.Close()

	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "valkey-lease.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	userA, ws, err := st.EnsureStandaloneOwner(ctx, "vk-alice@dist.local", "hash", "Alice")
	if err != nil {
		t.Fatal(err)
	}
	userB, err := st.CreateUser(ctx, "vk-bob@dist.local", "hash", "Bob", false)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Valkey Lease Page", CreatedBy: userA.ID})
	if err != nil {
		t.Fatal(err)
	}
	blockID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID:          blockID,
			WorkspaceID: ws.ID,
			PageID:      pg.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        block.TypeParagraph,
			Props:       `{"text":[]}`,
			CreatedBy:   userA.ID,
			UpdatedBy:   userA.ID,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	lmA := NewLeaseManagerWithBroker(st, b1, nil)
	lmB := NewLeaseManagerWithBroker(st, b2, nil)

	// Concurrent acquire across two ValkeyBroker instances: exactly one wins!
	start := make(chan struct{})
	var wg sync.WaitGroup
	wg.Add(2)
	var wins atomic.Int32
	var loserUser, winnerUser string
	var winnerLM *LeaseManager
	var mu sync.Mutex

	run := func(lm *LeaseManager, uid, name, conn string) {
		defer wg.Done()
		<-start
		_, aerr := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", uid, name, conn)
		mu.Lock()
		defer mu.Unlock()
		if aerr == nil {
			wins.Add(1)
			winnerUser = uid
			winnerLM = lm
		} else if errors.Is(aerr, ErrLeaseHeld) {
			loserUser = uid
		} else {
			t.Errorf("unexpected error for %s: %v", uid, aerr)
		}
	}
	go run(lmA, userA.ID, "Alice", "vk-c1")
	go run(lmB, userB.ID, "Bob", "vk-c2")
	close(start)
	wg.Wait()

	if wins.Load() != 1 || winnerUser == "" || loserUser == "" {
		t.Fatalf("expected exactly 1 winner across live Valkey brokers, got wins=%d winner=%q loser=%q", wins.Load(), winnerUser, loserUser)
	}

	// Release from the other replica's LeaseManager and verify takeover succeeds.
	otherLM := lmA
	if winnerLM == lmA {
		otherLM = lmB
	}
	winnerConn := "vk-c1"
	loserConn := "vk-c2"
	if winnerUser == userB.ID {
		winnerConn, loserConn = "vk-c2", "vk-c1"
	}
	if err := otherLM.Release(ctx, pg.ID, blockID, "text", winnerUser, winnerConn); err != nil {
		t.Fatalf("cross-replica Release failed: %v", err)
	}
	if _, err := otherLM.AcquireOrRenew(ctx, ws.ID, pg.ID, blockID, "text", loserUser, "Loser", loserConn); err != nil {
		t.Fatalf("AcquireOrRenew after cross-replica release failed: %v", err)
	}
}
