package notify

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func openTestStore(t *testing.T) *store.Store {
	t.Helper()
	dir := t.TempDir()
	st, err := store.Open(context.Background(), dir, filepath.Join(dir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("open store: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestInboxPaginationFiltersAndMarkRead(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, func() time.Time { return now })

	u, err := st.CreateUser(ctx, "maya@example.com", "hash", "Maya", true)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := st.CreateUser(ctx, "leo@example.com", "hash", "Leo", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "notify-ws", "Notify WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	// Insert 60 notifications across 60 seconds (20 mentions, 40 replies)
	for i := 0; i < 60; i++ {
		ts := now.Add(time.Duration(i) * time.Second)
		nType := "reply"
		isMention := 0
		if i%3 == 0 {
			nType = "mention"
			isMention = 1
		}
		_, err := st.Writer().ExecContext(ctx, `INSERT INTO notification (
			id, workspace_id, user_id, type, actor_id, is_mention, payload, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
			ids.New(), ws.ID, u.ID, nType, actor.ID, isMention,
			fmt.Sprintf(`{"seq":%d}`, i), ts.Format("2006-01-02T15:04:05.000Z"))
		if err != nil {
			t.Fatalf("seed notification %d: %v", i, err)
		}
	}
	now = now.Add(2 * time.Minute)

	// Page 1 (default 50)
	p1, err := svc.ListInbox(ctx, ws.ID, u.ID, "all", "", 0)
	if err != nil {
		t.Fatalf("ListInbox page 1: %v", err)
	}
	if len(p1.Items) != 50 || !p1.HasMore || p1.NextCursor == "" || p1.UnreadCount != 60 {
		t.Fatalf("unexpected page 1: len=%d hasMore=%v unread=%d cursor=%q", len(p1.Items), p1.HasMore, p1.UnreadCount, p1.NextCursor)
	}

	// Page 2 (remaining 10, no duplicates or skips)
	p2, err := svc.ListInbox(ctx, ws.ID, u.ID, "all", p1.NextCursor, 0)
	if err != nil {
		t.Fatalf("ListInbox page 2: %v", err)
	}
	if len(p2.Items) != 10 || p2.HasMore || p2.NextCursor != "" {
		t.Fatalf("unexpected page 2: len=%d hasMore=%v cursor=%q", len(p2.Items), p2.HasMore, p2.NextCursor)
	}

	seen := make(map[string]bool, 60)
	for _, it := range append(p1.Items, p2.Items...) {
		if seen[it.Notification.ID] {
			t.Fatalf("duplicate notification ID across cursor pages: %s", it.Notification.ID)
		}
		seen[it.Notification.ID] = true
	}
	if len(seen) != 60 {
		t.Fatalf("expected 60 unique notifications across pages, got %d", len(seen))
	}

	// Mentions filter returns 20 items
	mentions, err := svc.ListInbox(ctx, ws.ID, u.ID, "mentions", "", 50)
	if err != nil || len(mentions.Items) != 20 {
		t.Fatalf("mentions filter: len=%d err=%v", len(mentions.Items), err)
	}

	// Set single item read -> unread drops from 60 to 59, then back to unread -> 60
	firstID := p1.Items[0].Notification.ID
	if _, err := svc.SetRead(ctx, ws.ID, u.ID, firstID, true); err != nil {
		t.Fatalf("SetRead(true): %v", err)
	}
	cnt, err := svc.UnreadCount(ctx, ws.ID, u.ID)
	if err != nil || cnt != 59 {
		t.Fatalf("expected unread 59, got %d err=%v", cnt, err)
	}
	if _, err := svc.SetRead(ctx, ws.ID, u.ID, firstID, false); err != nil {
		t.Fatalf("SetRead(false): %v", err)
	}

	// MarkAllRead clears unread badge to 0
	updated, err := svc.MarkAllRead(ctx, ws.ID, u.ID)
	if err != nil || updated != 60 {
		t.Fatalf("MarkAllRead: updated=%d err=%v", updated, err)
	}
	if cnt, err := svc.UnreadCount(ctx, ws.ID, u.ID); err != nil || cnt != 0 {
		t.Fatalf("expected unread 0 after MarkAllRead, got %d err=%v", cnt, err)
	}

	// Invalid filter & cursor rejected
	if _, err := svc.ListInbox(ctx, ws.ID, u.ID, "bogus", "", 50); !errors.Is(err, ErrInvalidFilter) {
		t.Fatalf("expected ErrInvalidFilter, got %v", err)
	}
	if _, err := svc.ListInbox(ctx, ws.ID, u.ID, "all", "bad-cursor", 50); !errors.Is(err, ErrInvalidCursor) {
		t.Fatalf("expected ErrInvalidCursor, got %v", err)
	}
}

func TestAccessRequestsAndDeepLinkBlockExcerpt(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, func() time.Time { return now })

	owner, _ := st.CreateUser(ctx, "owner@example.com", "hash", "Owner", true)
	reqUser, _ := st.CreateUser(ctx, "sam@example.com", "hash", "Sam", false)
	ws, _ := st.CreateWorkspace(ctx, "ar-ws", "AR WS", owner.ID)

	page, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Q4 Architecture Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed a live block on page for deep-link excerpt test
	blockID := ids.New()
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID:          blockID,
			WorkspaceID: ws.ID,
			PageID:      page.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Referenced specification paragraph."}]}`,
			PlainText:   "Referenced specification paragraph.",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		return err
	})
	if err != nil {
		t.Fatal(err)
	}

	ex, err := svc.LoadBlockExcerpt(ctx, ws.ID, page.ID, blockID)
	if err != nil || ex.Orphaned || ex.PlainText != "Referenced specification paragraph." || ex.PageTitle != "Q4 Architecture Spec" {
		t.Fatalf("unexpected BlockExcerpt: %+v err=%v", ex, err)
	}
	orphanEx, err := svc.LoadBlockExcerpt(ctx, ws.ID, page.ID, ids.New())
	if err != nil || !orphanEx.Orphaned {
		t.Fatalf("expected Orphaned=true for missing block, got %+v err=%v", orphanEx, err)
	}

	// Invalid desired role rejected
	if _, err := svc.RequestAccess(ctx, ws.ID, page.ID, reqUser.ID, "full"); !errors.Is(err, ErrInvalidDesiredRole) {
		t.Fatalf("expected ErrInvalidDesiredRole for 'full', got %v", err)
	}

	// Create access request -> owner gets 1 unread access_request notification
	ar, err := svc.RequestAccess(ctx, ws.ID, page.ID, reqUser.ID, "edit")
	if err != nil {
		t.Fatalf("RequestAccess: %v", err)
	}
	ownerInbox, err := svc.ListInbox(ctx, ws.ID, owner.ID, "unread", "", 50)
	if err != nil || len(ownerInbox.Items) != 1 || ownerInbox.Items[0].Notification.Type != "access_request" {
		t.Fatalf("expected 1 access_request notification for owner, got %+v err=%v", ownerInbox, err)
	}

	// Approve once -> grants page_acl, notifies requester, marks owner notification read
	decided, err := svc.DecideAccessRequest(ctx, ws.ID, ar.ID, owner.ID, true, "edit")
	if err != nil || decided.Status != "approved" {
		t.Fatalf("DecideAccessRequest approve failed: %+v err=%v", decided, err)
	}

	aclEntry, err := st.GetUserPageACL(ctx, ws.ID, page.ID, reqUser.ID)
	if err != nil || aclEntry.Role != "edit" {
		t.Fatalf("expected page_acl 'edit' after approve, got %+v err=%v", aclEntry, err)
	}

	// Second decision fails atomically with ErrConflict
	if _, err := svc.DecideAccessRequest(ctx, ws.ID, ar.ID, owner.ID, false, ""); !errors.Is(err, store.ErrConflict) {
		t.Fatalf("expected ErrConflict on duplicate decision, got %v", err)
	}

	// Requester received decision notification
	reqInbox, err := svc.ListInbox(ctx, ws.ID, reqUser.ID, "unread", "", 50)
	if err != nil || len(reqInbox.Items) != 1 || reqInbox.Items[0].Payload["decision"] != "approved" {
		t.Fatalf("expected requester approval notification, got %+v err=%v", reqInbox, err)
	}
}

func TestInboxExcludesSoftDeletedAndMissingPageNotifications(t *testing.T) {
	ctx := context.Background()
	st := openTestStore(t)

	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	svc := NewService(st, func() time.Time { return now })

	owner, err := st.CreateUser(ctx, "owner2@example.com", "hash", "Owner2", true)
	if err != nil {
		t.Fatal(err)
	}
	actor, err := st.CreateUser(ctx, "actor2@example.com", "hash", "Actor2", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "inbox-del-ws", "Inbox Del WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	livePage, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Live Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	targetPage, err := st.CreatePage(ctx, store.CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Target Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	pageNotifID := ids.New()
	nullPageNotifID := ids.New()
	for _, tc := range []struct {
		id     string
		pageID any
		ts     time.Time
		nType  string
		ment   int
	}{
		{id: pageNotifID, pageID: targetPage.ID, ts: now, nType: "mention", ment: 1},
		{id: nullPageNotifID, pageID: nil, ts: now.Add(time.Second), nType: "reply", ment: 0},
	} {
		if _, err := st.Writer().ExecContext(ctx, `INSERT INTO notification (
			id, workspace_id, user_id, type, actor_id, page_id, is_mention, payload, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			tc.id, ws.ID, owner.ID, tc.nType, actor.ID, tc.pageID, tc.ment, `{}`, tc.ts.Format("2006-01-02T15:04:05.000Z")); err != nil {
			t.Fatalf("insert notification: %v", err)
		}
	}

	assertCounts := func(wantUnread int, wantIDs ...string) {
		t.Helper()
		inboxAll, err := svc.ListInbox(ctx, ws.ID, owner.ID, "all", "", 50)
		if err != nil {
			t.Fatalf("ListInbox(all): %v", err)
		}
		if inboxAll.UnreadCount != wantUnread || len(inboxAll.Items) != len(wantIDs) {
			t.Fatalf("ListInbox(all): got unread=%d len=%d items, want unread=%d len=%d", inboxAll.UnreadCount, len(inboxAll.Items), wantUnread, len(wantIDs))
		}
		gotSet := make(map[string]bool, len(inboxAll.Items))
		for _, it := range inboxAll.Items {
			gotSet[it.Notification.ID] = true
		}
		for _, id := range wantIDs {
			if !gotSet[id] {
				t.Fatalf("expected notification %s in inbox, got %+v", id, gotSet)
			}
		}

		inboxUnread, err := svc.ListInbox(ctx, ws.ID, owner.ID, "unread", "", 50)
		if err != nil {
			t.Fatalf("ListInbox(unread): %v", err)
		}
		if inboxUnread.UnreadCount != wantUnread || len(inboxUnread.Items) != len(wantIDs) {
			t.Fatalf("ListInbox(unread): got unread=%d len=%d, want unread=%d len=%d", inboxUnread.UnreadCount, len(inboxUnread.Items), wantUnread, len(wantIDs))
		}

		// Also exercise cursor-paginated branch
		p1, err := svc.ListInbox(ctx, ws.ID, owner.ID, "all", "", 1)
		if err != nil {
			t.Fatalf("ListInbox(cursor p1): %v", err)
		}
		var cursorTotal = len(p1.Items)
		if p1.HasMore {
			p2, err := svc.ListInbox(ctx, ws.ID, owner.ID, "all", p1.NextCursor, 1)
			if err != nil {
				t.Fatalf("ListInbox(cursor p2): %v", err)
			}
			cursorTotal += len(p2.Items)
		}
		if cursorTotal != len(wantIDs) {
			t.Fatalf("cursor pagination total=%d, want %d", cursorTotal, len(wantIDs))
		}

		if cnt, err := svc.UnreadCount(ctx, ws.ID, owner.ID); err != nil || cnt != wantUnread {
			t.Fatalf("UnreadCount: got %d err=%v, want %d", cnt, err, wantUnread)
		}
		if cnt := st.CountUnreadNotificationsForUser(ctx, owner.ID); cnt != int64(wantUnread) {
			t.Fatalf("CountUnreadNotificationsForUser: got %d, want %d", cnt, wantUnread)
		}
		bundle, err := st.LoadPageRenderBundle(ctx, ws.ID, owner.ID, livePage.ID, 50, false, now)
		if err != nil {
			t.Fatalf("LoadPageRenderBundle: %v", err)
		}
		if bundle.UnreadCount != wantUnread {
			t.Fatalf("LoadPageRenderBundle UnreadCount: got %d, want %d", bundle.UnreadCount, wantUnread)
		}
	}

	// Initially both live-page and NULL-page notifications appear and count.
	assertCounts(2, nullPageNotifID, pageNotifID)

	// Soft-delete targetPage -> pageNotifID disappears from ListInbox and all unread counts.
	if err := st.DeletePageSoft(ctx, ws.ID, targetPage.ID, owner.ID, now.Add(2*time.Second)); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}
	assertCounts(1, nullPageNotifID)

	mentions, err := svc.ListInbox(ctx, ws.ID, owner.ID, "mentions", "", 50)
	if err != nil || len(mentions.Items) != 0 || mentions.UnreadCount != 1 {
		t.Fatalf("ListInbox(mentions) after soft delete: len=%d unread=%d err=%v", len(mentions.Items), mentions.UnreadCount, err)
	}

	// Restore targetPage -> pageNotifID reappears in ListInbox and all unread counts.
	if _, err := st.RestorePage(ctx, ws.ID, targetPage.ID, owner.ID, now.Add(3*time.Second)); err != nil {
		t.Fatalf("RestorePage: %v", err)
	}
	assertCounts(2, nullPageNotifID, pageNotifID)

	mentions, err = svc.ListInbox(ctx, ws.ID, owner.ID, "mentions", "", 50)
	if err != nil || len(mentions.Items) != 1 || mentions.Items[0].Notification.ID != pageNotifID {
		t.Fatalf("ListInbox(mentions) after restore: items=%+v err=%v", mentions.Items, err)
	}

	// Notification referencing a missing (non-existent) page_id is also excluded if orphaned.
	// Disable FK temporarily or check if notification.page_id has FK; if FK prevents insert, skip missing-page insert.
	missingPageNotifID := ids.New()
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO notification (
		id, workspace_id, user_id, type, actor_id, page_id, is_mention, payload, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		missingPageNotifID, ws.ID, owner.ID, "reply", actor.ID, ids.New(), 0, `{}`, now.Add(4*time.Second).Format("2006-01-02T15:04:05.000Z")); err == nil {
		assertCounts(2, nullPageNotifID, pageNotifID)
	}
}
