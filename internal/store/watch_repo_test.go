package store

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"
)

func TestWatchRepoCRUDAndCascadeDelete(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()

	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{})
	if err != nil {
		t.Fatalf("Open failed: %v", err)
	}
	defer st.Close()

	if err := st.VerifyMigrationChecksums(ctx); err != nil {
		t.Fatalf("VerifyMigrationChecksums failed: %v", err)
	}

	u1, ws, err := st.EnsureStandaloneOwner(ctx, "watch-owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	u2, err := st.CreateUser(ctx, "watch-user2@local.metis", "", "Watcher Two", false)
	if err != nil {
		t.Fatalf("CreateUser u2: %v", err)
	}
	u3, err := st.CreateUser(ctx, "watch-user3@local.metis", "", "Watcher Three", false)
	if err != nil {
		t.Fatalf("CreateUser u3: %v", err)
	}

	pg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Watched Page",
		CreatedBy:   u1.ID,
	})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	now := time.Date(2026, 12, 3, 10, 0, 0, 0, time.UTC)

	// Initially not watching.
	if watching, err := st.IsWatchingPage(ctx, ws.ID, pg.ID, u1.ID); err != nil || watching {
		t.Fatalf("expected initially watching=false, got %v err=%v", watching, err)
	}
	if watchers, err := st.ListPageWatchers(ctx, ws.ID, pg.ID); err != nil || len(watchers) != 0 {
		t.Fatalf("expected empty watchers initially, got %v err=%v", watchers, err)
	}

	// WatchPage + idempotent repeat.
	if err := st.WatchPage(ctx, ws.ID, pg.ID, u2.ID, now); err != nil {
		t.Fatalf("WatchPage u2: %v", err)
	}
	if err := st.WatchPage(ctx, ws.ID, pg.ID, u2.ID, now.Add(time.Second)); err != nil {
		t.Fatalf("WatchPage u2 idempotent: %v", err)
	}
	if err := st.WatchPage(ctx, ws.ID, pg.ID, u1.ID, now); err != nil {
		t.Fatalf("WatchPage u1: %v", err)
	}
	if err := st.WatchPage(ctx, ws.ID, pg.ID, u3.ID, now); err != nil {
		t.Fatalf("WatchPage u3: %v", err)
	}

	if watching, err := st.IsWatchingPage(ctx, ws.ID, pg.ID, u2.ID); err != nil || !watching {
		t.Fatalf("expected u2 watching=true, got %v err=%v", watching, err)
	}

	// ListPageWatchers returns deterministically sorted user IDs.
	watchers, err := st.ListPageWatchers(ctx, ws.ID, pg.ID)
	if err != nil {
		t.Fatalf("ListPageWatchers: %v", err)
	}
	want := []string{u1.ID, u2.ID, u3.ID}
	slices.Sort(want)
	if !slices.Equal(watchers, want) {
		t.Fatalf("ListPageWatchers = %v, want %v", watchers, want)
	}

	// UnwatchPage removes only target user; unwatching again is idempotent.
	if err := st.UnwatchPage(ctx, ws.ID, pg.ID, u2.ID); err != nil {
		t.Fatalf("UnwatchPage u2: %v", err)
	}
	if err := st.UnwatchPage(ctx, ws.ID, pg.ID, u2.ID); err != nil {
		t.Fatalf("UnwatchPage u2 repeat: %v", err)
	}
	if watching, err := st.IsWatchingPage(ctx, ws.ID, pg.ID, u2.ID); err != nil || watching {
		t.Fatalf("expected u2 watching=false after unwatch, got %v err=%v", watching, err)
	}

	// Cascade delete on page removal removes remaining page_watch rows.
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM page WHERE id = ?;`, pg.ID); err != nil {
		t.Fatalf("delete page: %v", err)
	}
	watchers, err = st.ListPageWatchers(ctx, ws.ID, pg.ID)
	if err != nil {
		t.Fatalf("ListPageWatchers after page delete: %v", err)
	}
	if len(watchers) != 0 {
		t.Fatalf("expected 0 watchers after page cascade delete, got %v", watchers)
	}
}
