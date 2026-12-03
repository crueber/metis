package store

import (
	"context"
	"path/filepath"
	"testing"
	"time"
)

func TestRecordPageVisitsBatch(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, err := st.CreateUser(ctx, "batch-owner@acme.test", "hash", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreateUser(ctx, "batch-member@acme.test", "hash", "Member", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "batch-ws", "Batch WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	now := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	if _, err := st.UpsertWorkspaceMembership(ctx, ws.ID, member.ID, "member", owner.ID, now); err != nil {
		t.Fatal(err)
	}

	p1, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Alpha", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	p2, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Beta", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	p3, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Gamma", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Empty batch must be a zero-query no-op.
	st.ResetQueryCount()
	if err := st.RecordPageVisitsBatch(ctx, nil); err != nil {
		t.Fatalf("empty nil batch: %v", err)
	}
	if err := st.RecordPageVisitsBatch(ctx, []PageVisit{}); err != nil {
		t.Fatalf("empty slice batch: %v", err)
	}
	if got := st.QueryCount(); got != 0 {
		t.Fatalf("expected 0 SQL queries for empty batch, got %d", got)
	}

	// Favorite p1 first so we verify ON CONFLICT preserves favorited_at.
	favAt, err := st.SetPageFavorite(ctx, owner.ID, ws.ID, p1.ID, true, now)
	if err != nil || favAt == nil {
		t.Fatalf("SetPageFavorite: %v", err)
	}

	visits := []PageVisit{
		{UserID: owner.ID, WorkspaceID: ws.ID, PageID: p1.ID, VisitedAt: now.Add(1 * time.Minute)},
		{UserID: owner.ID, WorkspaceID: ws.ID, PageID: p2.ID, VisitedAt: now.Add(2 * time.Minute)},
		{UserID: member.ID, WorkspaceID: ws.ID, PageID: p3.ID, VisitedAt: now.Add(3 * time.Minute)},
	}
	if err := st.RecordPageVisitsBatch(ctx, visits); err != nil {
		t.Fatalf("RecordPageVisitsBatch insert: %v", err)
	}

	ownerRecents, err := st.ListRecentPages(ctx, owner.ID, ws.ID, 10)
	if err != nil {
		t.Fatalf("ListRecentPages owner: %v", err)
	}
	if len(ownerRecents) != 2 || ownerRecents[0].ID != p2.ID || ownerRecents[1].ID != p1.ID {
		t.Fatalf("unexpected owner recents order: %+v", ownerRecents)
	}
	if ownerRecents[1].FavoritedAt == nil {
		t.Fatalf("expected p1 FavoritedAt preserved after batch upsert")
	}

	memberRecents, err := st.ListRecentPages(ctx, member.ID, ws.ID, 10)
	if err != nil {
		t.Fatalf("ListRecentPages member: %v", err)
	}
	if len(memberRecents) != 1 || memberRecents[0].ID != p3.ID {
		t.Fatalf("unexpected member recents: %+v", memberRecents)
	}

	// Update p1 to be more recent than p2 and verify upsert updates last_opened_at while keeping favorited_at.
	later := now.Add(10 * time.Minute)
	if err := st.RecordPageVisitsBatch(ctx, []PageVisit{
		{UserID: owner.ID, WorkspaceID: ws.ID, PageID: p1.ID, VisitedAt: later},
	}); err != nil {
		t.Fatalf("RecordPageVisitsBatch update: %v", err)
	}
	ownerRecents, err = st.ListRecentPages(ctx, owner.ID, ws.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(ownerRecents) != 2 || ownerRecents[0].ID != p1.ID || ownerRecents[0].LastOpenedAt == nil || !ownerRecents[0].LastOpenedAt.Equal(later) {
		t.Fatalf("expected p1 first with updated LastOpenedAt %v, got %+v", later, ownerRecents)
	}
	fav, err := st.IsPageFavorited(ctx, owner.ID, p1.ID)
	if err != nil || !fav {
		t.Fatalf("expected p1 to remain favorited, fav=%v err=%v", fav, err)
	}
}
