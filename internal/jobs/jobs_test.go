package jobs

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/mailer"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
)

func TestBackoffDuration(t *testing.T) {
	cases := []struct {
		attempt int
		want    time.Duration
	}{
		{1, 1 * time.Second},
		{2, 2 * time.Second},
		{3, 4 * time.Second},
		{4, 8 * time.Second},
		{5, 16 * time.Second},
		{9, 256 * time.Second},
		{10, 5 * time.Minute},
		{20, 5 * time.Minute},
	}
	for _, tc := range cases {
		if got := BackoffDuration(tc.attempt); got != tc.want {
			t.Errorf("BackoffDuration(%d) = %v, want %v", tc.attempt, got, tc.want)
		}
	}
}

func TestSendEmailAndBackupHandlers(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	cm := mailer.NewConsoleMailer()
	now := time.Unix(1700000000, 0).UTC()
	backupDest := filepath.Join(tmpDir, "backups-out")
	pool := NewPool(st, cm, Options{
		BackupDir: backupDest,
		Clock:     func() time.Time { return now },
	})

	emailPayload, _ := json.Marshal(EmailJobPayload{
		Template:    "verification",
		To:          "alice@example.com",
		DisplayName: "Alice",
		URL:         "https://metis.local/verify?t=abc",
	})
	emailJob, err := st.EnqueueJob(ctx, nil, KindSendEmail, string(emailPayload), now, 5)
	if err != nil {
		t.Fatal(err)
	}

	backupJob, err := st.EnqueueJob(ctx, nil, KindBackup, "{}", now, 5)
	if err != nil {
		t.Fatal(err)
	}

	ok, err := pool.RunOnce(ctx, "test-worker")
	if err != nil || !ok {
		t.Fatalf("expected first RunOnce to claim email job: ok=%t err=%v", ok, err)
	}
	ok, err = pool.RunOnce(ctx, "test-worker")
	if err != nil || !ok {
		t.Fatalf("expected second RunOnce to claim backup job: ok=%t err=%v", ok, err)
	}

	gotEmail, err := st.GetJob(ctx, emailJob.ID)
	if err != nil || gotEmail.Status != "done" {
		t.Errorf("expected email job status=done, got %+v (err=%v)", gotEmail, err)
	}
	captured := cm.GetCaptured()
	if len(captured) != 1 || captured[0].To != "alice@example.com" {
		t.Errorf("expected 1 email sent to alice, got %+v", captured)
	}

	gotBackup, err := st.GetJob(ctx, backupJob.ID)
	if err != nil || gotBackup.Status != "done" {
		t.Errorf("expected backup job status=done, got %+v (err=%v)", gotBackup, err)
	}
}

func TestJobRetriesAndDeadLetterAfterMaxAttempts(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000000, 0).UTC()
	var mu sync.Mutex
	currentTime := now

	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		Clock: func() time.Time {
			mu.Lock()
			defer mu.Unlock()
			return currentTime
		},
	})
	pool.Register("always_fail", func(ctx context.Context, job store.Job) error {
		return errors.New("boom")
	})

	job, err := st.EnqueueJob(ctx, nil, "always_fail", "{}", now, 5)
	if err != nil {
		t.Fatal(err)
	}

	for attempt := 1; attempt <= 5; attempt++ {
		claimed, err := pool.RunOnce(ctx, "worker-1")
		if err != nil || !claimed {
			t.Fatalf("attempt %d: expected job to be claimed, got claimed=%t err=%v", attempt, claimed, err)
		}

		updated, err := st.GetJob(ctx, job.ID)
		if err != nil {
			t.Fatal(err)
		}
		if attempt < 5 {
			if updated.Status != "pending" {
				t.Fatalf("attempt %d: expected status=pending for retry, got %s", attempt, updated.Status)
			}
			// Advance clock past backoff window
			mu.Lock()
			currentTime = updated.RunAfter.Add(time.Second)
			mu.Unlock()
		} else {
			if updated.Status != "dead" {
				t.Fatalf("attempt %d: expected status=dead, got %s", attempt, updated.Status)
			}
			if updated.FinishedAt == nil {
				t.Error("expected finished_at to be set on dead job")
			}
		}
	}

	var buf bytes.Buffer
	_ = metrics.WritePrometheus(&buf)
	if !strings.Contains(buf.String(), `metis_job_failures_total{kind="always_fail"} 1`) {
		t.Errorf("expected metis_job_failures_total{kind=\"always_fail\"} 1 in metrics:\n%s", buf.String())
	}
}

func TestWorkerPoolConcurrentExecution(t *testing.T) {
	tmpDir := t.TempDir()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	pool := NewPool(st, mailer.NewNoopMailer(), Options{
		Workers:      4,
		PollInterval: 10 * time.Millisecond,
	})

	var count atomic.Int64
	doneCh := make(chan struct{})
	pool.Register("count_job", func(ctx context.Context, job store.Job) error {
		if count.Add(1) == 8 {
			close(doneCh)
		}
		return nil
	})

	now := time.Now().UTC()
	for i := 0; i < 8; i++ {
		if _, err := st.EnqueueJob(ctx, nil, "count_job", "{}", now, 5); err != nil {
			t.Fatal(err)
		}
	}

	pool.Start(ctx)
	select {
	case <-doneCh:
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for worker pool; processed %d/8", count.Load())
	}
	pool.Stop()
}
