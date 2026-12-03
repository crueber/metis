package jobs

import (
	"context"
	"errors"
	"path/filepath"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/store"
)

func TestJobHeartbeatAndUniqueWorkerIDs(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "hb-jobs.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	poolA := NewPool(st, mailer.NewNoopMailer(), Options{
		Workers:      1,
		PollInterval: 10 * time.Millisecond,
		LockDuration: 60 * time.Millisecond,
	})
	poolB := NewPool(st, mailer.NewNoopMailer(), Options{
		Workers:      1,
		PollInterval: 10 * time.Millisecond,
		LockDuration: 60 * time.Millisecond,
	})
	if poolA.instanceID == "" || poolB.instanceID == "" || poolA.instanceID == poolB.instanceID {
		t.Fatalf("expected distinct non-empty instanceIDs, got A=%q B=%q", poolA.instanceID, poolB.instanceID)
	}

	now := time.Now().UTC()
	job, err := st.EnqueueJob(ctx, nil, "slow_job", "{}", now, 3)
	if err != nil {
		t.Fatal(err)
	}

	var ranCount atomic.Int32
	started := make(chan struct{})
	poolA.Register("slow_job", func(jctx context.Context, j store.Job) error {
		ranCount.Add(1)
		close(started)
		// Sleep ~2.5x LockDuration so heartbeats at LockDuration/3 (20ms) must extend locked_until.
		time.Sleep(150 * time.Millisecond)
		return nil
	})
	poolB.Register("slow_job", func(jctx context.Context, j store.Job) error {
		ranCount.Add(1)
		return nil
	})

	poolA.Start(ctx)
	defer poolA.Stop()

	<-started
	// Start poolB while poolA is executing past initial 60ms LockDuration; heartbeat keeps job from being stolen!
	poolB.Start(ctx)
	defer poolB.Stop()

	deadline := time.Now().Add(3 * time.Second)
	for time.Now().Before(deadline) {
		cur, gerr := st.GetJob(ctx, job.ID)
		if gerr == nil && cur.Status == "done" {
			break
		}
		time.Sleep(15 * time.Millisecond)
	}

	got, err := st.GetJob(ctx, job.ID)
	if err != nil || got.Status != "done" {
		t.Fatalf("expected slow_job status=done, got %+v err=%v", got, err)
	}
	if ranCount.Load() != 1 {
		t.Fatalf("expected slow_job to execute exactly once (protected by heartbeat), ran %d times", ranCount.Load())
	}
}

func TestLateExpiredWorkerCannotClobberReclaimedJob(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "fenced-jobs.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	base := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	j, err := st.EnqueueJob(ctx, nil, "fenced_work", "{}", base, 3)
	if err != nil {
		t.Fatal(err)
	}

	// Worker A claims job with 30s lock.
	claimA, err := st.ClaimJob(ctx, "replica-a-w1#tokA", "fenced_work", base, 30*time.Second)
	if err != nil || claimA.LockedBy == nil {
		t.Fatalf("ClaimJob A: %+v err=%v", claimA, err)
	}

	// Lock expires; Worker B reclaims job with new fencing token.
	reclaimAt := base.Add(35 * time.Second)
	claimB, err := st.ClaimJob(ctx, "replica-b-w1#tokB", "fenced_work", reclaimAt, 30*time.Second)
	if err != nil || claimB.LockedBy == nil || *claimB.LockedBy == *claimA.LockedBy {
		t.Fatalf("ClaimJob B: %+v err=%v", claimB, err)
	}

	// Late Worker A attempts HeartbeatJob, CompleteJobFenced, and FailJobFenced -> all MUST return ErrJobLeaseLost without clobbering!
	if err := st.HeartbeatJob(ctx, j.ID, *claimA.LockedBy, reclaimAt.Add(30*time.Second)); !errors.Is(err, store.ErrJobLeaseLost) {
		t.Fatalf("expected ErrJobLeaseLost on stale HeartbeatJob, got %v", err)
	}
	if err := st.CompleteJobFenced(ctx, j.ID, *claimA.LockedBy, reclaimAt.Add(time.Second)); !errors.Is(err, store.ErrJobLeaseLost) {
		t.Fatalf("expected ErrJobLeaseLost on stale CompleteJobFenced, got %v", err)
	}
	if _, err := st.FailJobFenced(ctx, j.ID, *claimA.LockedBy, "stale error", reclaimAt.Add(time.Minute), reclaimAt.Add(time.Second)); !errors.Is(err, store.ErrJobLeaseLost) {
		t.Fatalf("expected ErrJobLeaseLost on stale FailJobFenced, got %v", err)
	}

	// Verify job is still running and owned by Worker B.
	mid, err := st.GetJob(ctx, j.ID)
	if err != nil || mid.Status != "running" || mid.LockedBy == nil || *mid.LockedBy != *claimB.LockedBy {
		t.Fatalf("expected job still running under Worker B, got %+v err=%v", mid, err)
	}

	// Also verify PruneJobs / PruneOldJobs cannot delete running job even with an old cutoff.
	if pruned, perr := st.PruneOldJobs(ctx, reclaimAt.Add(365*24*time.Hour)); perr != nil || pruned != 0 {
		t.Fatalf("expected 0 running jobs pruned, got pruned=%d err=%v", pruned, perr)
	}

	// Worker B completes cleanly.
	if err := st.CompleteJobFenced(ctx, j.ID, *claimB.LockedBy, reclaimAt.Add(2*time.Second)); err != nil {
		t.Fatalf("Worker B CompleteJobFenced failed: %v", err)
	}
	doneJob, err := st.GetJob(ctx, j.ID)
	if err != nil || doneJob.Status != "done" || doneJob.LockedBy != nil {
		t.Fatalf("expected done job with nil locked_by, got %+v err=%v", doneJob, err)
	}
}

func TestPoolExecuteJobHeartbeatDetectsLeaseLossAndCancelsContext(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "pool-fenced.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var clkMu sync.Mutex
	now := time.Now().UTC()
	clock := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return now
	}

	poolA := NewPool(st, mailer.NewNoopMailer(), Options{
		LockDuration: 30 * time.Millisecond,
		Clock:        clock,
	})
	started := make(chan store.Job, 1)
	ctxCanceled := make(chan struct{})
	releaseHandler := make(chan struct{})
	poolA.Register("stealable", func(jctx context.Context, j store.Job) error {
		started <- j
		select {
		case <-jctx.Done():
			close(ctxCanceled)
		case <-time.After(2 * time.Second):
		}
		<-releaseHandler
		return nil // even returning nil late must NOT overwrite Worker B's state!
	})

	j, err := st.EnqueueJob(ctx, nil, "stealable", "{}", now, 3)
	if err != nil {
		t.Fatal(err)
	}

	runDone := make(chan error, 1)
	go func() {
		_, rerr := poolA.RunOnce(ctx, "poolA")
		runDone <- rerr
	}()

	claimedA := <-started
	// Force-steal the job via Worker B (simulating expiry + reclaim on another replica).
	clkMu.Lock()
	now = now.Add(time.Minute)
	reclaimAt := now
	clkMu.Unlock()
	claimB, err := st.ClaimJob(ctx, "poolB#tokB", "stealable", reclaimAt, time.Minute)
	if err != nil || claimB.ID != claimedA.ID {
		t.Fatalf("Worker B reclaim failed: %+v err=%v", claimB, err)
	}

	// PoolA's heartbeat must detect ErrJobLeaseLost and cancel jctx.
	select {
	case <-ctxCanceled:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for PoolA heartbeat to cancel context on lease loss")
	}

	// Release PoolA handler (which returns nil); it must NOT mark Worker B's running job 'done'.
	close(releaseHandler)
	if rerr := <-runDone; rerr != nil {
		t.Fatalf("PoolA RunOnce returned error: %v", rerr)
	}
	mid, err := st.GetJob(ctx, j.ID)
	if err != nil || mid.Status != "running" || mid.LockedBy == nil || *mid.LockedBy != *claimB.LockedBy {
		t.Fatalf("stale PoolA completion clobbered Worker B job: %+v err=%v", mid, err)
	}
}

func TestMaintenanceScheduleDurableAcrossRollingRestart(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "maint-durable.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	var clkMu sync.Mutex
	now := time.Date(2026, 12, 3, 12, 0, 0, 0, time.UTC)
	clock := func() time.Time {
		clkMu.Lock()
		defer clkMu.Unlock()
		return now
	}
	advance := func(d time.Duration) {
		clkMu.Lock()
		now = now.Add(d)
		clkMu.Unlock()
	}

	pool1 := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir: filepath.Join(tmpDir, "backups"),
		ExportDir: filepath.Join(tmpDir, "exports"),
		Clock:     clock,
	})
	// Override heavy handlers with quick no-ops for scheduling test.
	for _, item := range defaultMaintenanceSchedule {
		pool1.Register(item.kind, func(context.Context, store.Job) error { return nil })
	}

	// 1. First boot: all maintenance jobs enqueued and executed.
	kinds1, err := pool1.EnqueueDueMaintenance(ctx, clock())
	if err != nil || len(kinds1) != len(defaultMaintenanceSchedule) {
		t.Fatalf("initial EnqueueDueMaintenance = (%v, %v), want %d kinds", kinds1, err, len(defaultMaintenanceSchedule))
	}
	for {
		ok, rerr := pool1.RunOnce(ctx, "pool1")
		if rerr != nil {
			t.Fatal(rerr)
		}
		if !ok {
			break
		}
	}

	// 2. Rolling restart after 5 minutes: fresh Pool with empty lastRun must NOT re-enqueue!
	advance(5 * time.Minute)
	pool2 := NewPool(st, mailer.NewNoopMailer(), Options{
		BackupDir: filepath.Join(tmpDir, "backups"),
		ExportDir: filepath.Join(tmpDir, "exports"),
		Clock:     clock,
	})
	for _, item := range defaultMaintenanceSchedule {
		pool2.Register(item.kind, func(context.Context, store.Job) error { return nil })
	}
	kindsRestart, err := pool2.EnqueueDueMaintenance(ctx, clock())
	if err != nil || len(kindsRestart) != 0 {
		t.Fatalf("expected 0 maintenance jobs on rolling restart after 5m, got %v err=%v", kindsRestart, err)
	}

	// 3. Advance +11m (total 16m): only KindBackup (15m cadence) becomes due!
	advance(11 * time.Minute)
	kinds16m, err := pool2.EnqueueDueMaintenance(ctx, clock())
	if err != nil || len(kinds16m) != 1 || kinds16m[0] != KindBackup {
		t.Fatalf("expected [%s] at 16m, got %v err=%v", KindBackup, kinds16m, err)
	}

	// 4. Advance +24h: remaining 1h/24h jobs become due again.
	advance(24 * time.Hour)
	kinds24h, err := pool2.EnqueueDueMaintenance(ctx, clock())
	if err != nil || len(kinds24h) < len(defaultMaintenanceSchedule)-1 {
		t.Fatalf("expected due maintenance jobs after 24h, got %v err=%v", kinds24h, err)
	}
}
