package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/store"
)

func TestVisitTrackerCoalescing(t *testing.T) {
	var mu sync.Mutex
	var flushed []store.PageVisit
	var flushCalls atomic.Int32

	vt := newVisitTracker(func(_ context.Context, batch []store.PageVisit) error {
		flushCalls.Add(1)
		mu.Lock()
		flushed = append(flushed, batch...)
		mu.Unlock()
		return nil
	}, nil)

	// Empty flush does zero DB writes.
	if err := vt.Flush(context.Background()); err != nil {
		t.Fatalf("empty Flush: %v", err)
	}
	if flushCalls.Load() != 0 {
		t.Fatalf("expected 0 flush calls for empty tracker, got %d", flushCalls.Load())
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	t1 := t0.Add(10 * time.Second)
	t2 := t0.Add(20 * time.Second)

	// Invalid entries ignored.
	vt.Record(store.PageVisit{UserID: "", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "", VisitedAt: t0})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "", PageID: "p1", VisitedAt: t0})

	// Multiple visits for same (user, page) coalesce to newest timestamp even if out-of-order.
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t1})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t2})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p2", VisitedAt: t1})
	vt.Record(store.PageVisit{UserID: "u2", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})

	if err := vt.Flush(context.Background()); err != nil {
		t.Fatalf("Flush: %v", err)
	}
	if flushCalls.Load() != 1 {
		t.Fatalf("expected 1 batch flush call, got %d", flushCalls.Load())
	}
	if len(flushed) != 3 {
		t.Fatalf("expected 3 coalesced entries, got %d: %+v", len(flushed), flushed)
	}

	gotByKey := make(map[visitKey]store.PageVisit, len(flushed))
	for _, v := range flushed {
		gotByKey[visitKey{userID: v.UserID, pageID: v.PageID}] = v
	}
	if got := gotByKey[visitKey{userID: "u1", pageID: "p1"}].VisitedAt; !got.Equal(t2) {
		t.Fatalf("expected newest timestamp %v for (u1,p1), got %v", t2, got)
	}
	if got := gotByKey[visitKey{userID: "u1", pageID: "p2"}].VisitedAt; !got.Equal(t1) {
		t.Fatalf("expected timestamp %v for (u1,p2), got %v", t1, got)
	}
	if got := gotByKey[visitKey{userID: "u2", pageID: "p1"}].VisitedAt; !got.Equal(t0) {
		t.Fatalf("expected timestamp %v for (u2,p1), got %v", t0, got)
	}
}

func TestVisitTrackerRequeueOnErrorPreservesNewer(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	tNewer := t0.Add(30 * time.Second)
	errTransient := errors.New("sqlite busy")

	inFlush := make(chan struct{})
	releaseFlush := make(chan struct{})
	var attempt atomic.Int32
	var mu sync.Mutex
	var succeeded []store.PageVisit

	vt := newVisitTracker(func(_ context.Context, batch []store.PageVisit) error {
		if attempt.Add(1) == 1 {
			close(inFlush)
			<-releaseFlush
			return errTransient
		}
		mu.Lock()
		succeeded = append(succeeded, batch...)
		mu.Unlock()
		return nil
	}, nil)

	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p2", VisitedAt: t0})

	errCh := make(chan error, 1)
	go func() {
		errCh <- vt.Flush(context.Background())
	}()

	<-inFlush
	// Record a newer visit for p1 while the first flush is in flight and about to fail.
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: tNewer})
	close(releaseFlush)

	if err := <-errCh; !errors.Is(err, errTransient) {
		t.Fatalf("expected transient error, got %v", err)
	}

	if err := vt.Flush(context.Background()); err != nil {
		t.Fatalf("retry Flush: %v", err)
	}
	if len(succeeded) != 2 {
		t.Fatalf("expected both p1 and p2 flushed after retry, got %+v", succeeded)
	}
	for _, v := range succeeded {
		if v.PageID == "p1" && !v.VisitedAt.Equal(tNewer) {
			t.Fatalf("requeue overwrote newer timestamp: got %v, want %v", v.VisitedAt, tNewer)
		}
		if v.PageID == "p2" && !v.VisitedAt.Equal(t0) {
			t.Fatalf("requeue lost p2 timestamp: got %v, want %v", v.VisitedAt, t0)
		}
	}
}

func TestVisitTrackerFlushUser(t *testing.T) {
	var calls atomic.Int32
	var mu sync.Mutex
	var batches [][]store.PageVisit

	vt := newVisitTracker(func(_ context.Context, batch []store.PageVisit) error {
		calls.Add(1)
		mu.Lock()
		cp := append([]store.PageVisit(nil), batch...)
		batches = append(batches, cp)
		mu.Unlock()
		return nil
	}, nil)

	// FlushUser with empty pending must make 0 DB calls.
	if err := vt.FlushUser(context.Background(), "u1"); err != nil {
		t.Fatalf("empty FlushUser: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 calls when empty, got %d", calls.Load())
	}

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})
	vt.Record(store.PageVisit{UserID: "u2", WorkspaceID: "ws1", PageID: "p2", VisitedAt: t0})

	// FlushUser for a user with no pending entries must still make 0 DB calls.
	if err := vt.FlushUser(context.Background(), "u3"); err != nil {
		t.Fatalf("missing user FlushUser: %v", err)
	}
	if calls.Load() != 0 {
		t.Fatalf("expected 0 calls for user with no entries, got %d", calls.Load())
	}

	// FlushUser for u1 drains only u1, leaving u2 buffered.
	if err := vt.FlushUser(context.Background(), "u1"); err != nil {
		t.Fatalf("FlushUser u1: %v", err)
	}
	if calls.Load() != 1 || len(batches[0]) != 1 || batches[0][0].UserID != "u1" {
		t.Fatalf("expected only u1 flushed, calls=%d batches=%+v", calls.Load(), batches)
	}

	if err := vt.Flush(context.Background()); err != nil {
		t.Fatalf("Flush remaining: %v", err)
	}
	if calls.Load() != 2 || len(batches[1]) != 1 || batches[1][0].UserID != "u2" {
		t.Fatalf("expected remaining u2 flushed, calls=%d batches=%+v", calls.Load(), batches)
	}
}

func TestVisitTrackerBatchThresholdAsyncFlush(t *testing.T) {
	var flushedCount atomic.Int32
	flushedCh := make(chan struct{}, 4)

	vt := newVisitTracker(func(_ context.Context, batch []store.PageVisit) error {
		flushedCount.Add(int32(len(batch)))
		flushedCh <- struct{}{}
		return nil
	}, nil)

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	for i := 0; i < defaultVisitBatchSize; i++ {
		vt.Record(store.PageVisit{
			UserID:      "u1",
			WorkspaceID: "ws1",
			PageID:      fmt.Sprintf("p-%03d", i),
			VisitedAt:   t0.Add(time.Duration(i) * time.Millisecond),
		})
	}

	select {
	case <-flushedCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for async threshold flush at 128 entries")
	}

	if err := vt.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := flushedCount.Load(); got != defaultVisitBatchSize {
		t.Fatalf("expected %d total flushed entries, got %d", defaultVisitBatchSize, got)
	}
}

func TestVisitTrackerPeriodicStartAndClose(t *testing.T) {
	var flushedCount atomic.Int32
	periodicCh := make(chan struct{}, 4)

	vt := newVisitTracker(func(_ context.Context, batch []store.PageVisit) error {
		flushedCount.Add(int32(len(batch)))
		select {
		case periodicCh <- struct{}{}:
		default:
		}
		return nil
	}, nil)
	vt.interval = 20 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vt.Start(ctx)

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p1", VisitedAt: t0})

	select {
	case <-periodicCh:
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for periodic ticker flush")
	}

	// Record another visit and ensure Close drains it synchronously.
	vt.Record(store.PageVisit{UserID: "u1", WorkspaceID: "ws1", PageID: "p2", VisitedAt: t0.Add(time.Second)})
	if err := vt.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
	if got := flushedCount.Load(); got != 2 {
		t.Fatalf("expected 2 flushed visits after Start+Close, got %d", got)
	}
}

func TestVisitTrackerConcurrentRace(t *testing.T) {
	vt := newVisitTracker(func(_ context.Context, _ []store.PageVisit) error {
		return nil
	}, nil)
	vt.maxBatch = 16
	vt.interval = 10 * time.Millisecond

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	vt.Start(ctx)

	t0 := time.Date(2026, 12, 1, 12, 0, 0, 0, time.UTC)
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(worker int) {
			defer wg.Done()
			userID := fmt.Sprintf("u-%d", worker%3)
			for i := 0; i < 64; i++ {
				vt.Record(store.PageVisit{
					UserID:      userID,
					WorkspaceID: "ws1",
					PageID:      fmt.Sprintf("p-%d", i%20),
					VisitedAt:   t0.Add(time.Duration(i) * time.Millisecond),
				})
				if i%15 == 0 {
					_ = vt.FlushUser(ctx, userID)
				}
				if i%25 == 0 {
					_ = vt.Flush(ctx)
				}
			}
		}(g)
	}
	wg.Wait()
	if err := vt.Close(context.Background()); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

func TestVisitTrackerServerIntegrationHomeFlushesRecents(t *testing.T) {
	env := newTestEnv(t, false, false)
	base := "https://metis.example.com"
	ctx := context.Background()

	owner, ownerCookies, _ := loginTestUser(t, env, "visit-owner@example.com", "Visit Owner", "strong-visit-pass-123")
	ws, err := env.store.CreateWorkspace(ctx, "visit-ws", "Visit Workspace", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Debounced Visit Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Visiting the page must NOT synchronously write to SQLite on the GET path.
	recPage := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg.ID, ownerCookies, nil)
	if recPage.Code != http.StatusOK {
		t.Fatalf("GET page got %d", recPage.Code)
	}
	recentsBeforeHome, err := env.store.ListRecentPages(ctx, owner.ID, ws.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(recentsBeforeHome) != 0 {
		t.Fatalf("expected 0 persisted recents immediately after page GET (debounced), got %+v", recentsBeforeHome)
	}

	// Visiting workspace Home flushes the user's buffered visits before rendering Recent Pages.
	recHome := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/home", ownerCookies, nil)
	if recHome.Code != http.StatusOK {
		t.Fatalf("GET home got %d", recHome.Code)
	}
	if !strings.Contains(recHome.Body.String(), "Debounced Visit Page") {
		t.Fatalf("expected Home HTML to include recently visited page %q", "Debounced Visit Page")
	}
	recentsAfterHome, err := env.store.ListRecentPages(ctx, owner.ID, ws.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(recentsAfterHome) != 1 || recentsAfterHome[0].ID != pg.ID {
		t.Fatalf("expected persisted recent page %s after Home flush, got %+v", pg.ID, recentsAfterHome)
	}

	// Visiting a second page and closing the server drains it cleanly.
	pg2, err := env.store.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Drained On Close",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	env.nowMu.Lock()
	env.now = env.now.Add(time.Minute)
	env.nowMu.Unlock()
	recPage2 := doAuthedForm(env, http.MethodGet, base+"/w/"+ws.Slug+"/p/"+pg2.ID, ownerCookies, nil)
	if recPage2.Code != http.StatusOK {
		t.Fatalf("GET page2 got %d", recPage2.Code)
	}
	if err := env.server.Close(ctx); err != nil {
		t.Fatalf("server.Close: %v", err)
	}
	recentsAfterClose, err := env.store.ListRecentPages(ctx, owner.ID, ws.ID, 4)
	if err != nil {
		t.Fatal(err)
	}
	if len(recentsAfterClose) != 2 || recentsAfterClose[0].ID != pg2.ID {
		t.Fatalf("expected %s flushed on server.Close, got %+v", pg2.ID, recentsAfterClose)
	}
}
