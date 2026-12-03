package comment

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type commentTestEnv struct {
	store    *store.Store
	svc      *Service
	wsID     string
	pageID   string
	privID   string
	blockID  string
	ownerID  string
	memberID string
}

func newCommentTestEnv(t *testing.T) *commentTestEnv {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	owner, err := st.CreateUser(ctx, "owner@acme.test", "hash", "Owner", false)
	if err != nil {
		t.Fatal(err)
	}
	member, err := st.CreateUser(ctx, "maya@acme.test", "hash", "Maya", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "acme", "Acme", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Spec", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	priv, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Secret Source", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	bid := ids.New()
	now := time.Date(2026, 11, 27, 14, 0, 0, 0, time.UTC)
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: bid, WorkspaceID: ws.ID, PageID: pg.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{"text":[{"t":"text","v":"Anchored paragraph"}]}`,
			PlainText: "Anchored paragraph", Version: 1, CreatedBy: owner.ID, UpdatedBy: owner.ID, CreatedAt: now, UpdatedAt: now,
		}); err != nil {
			return err
		}
		if err := st.ReplaceBlockPageLinksTx(ctx, tx, ws.ID, priv.ID, ids.New(), []string{pg.ID}); err != nil {
			return err
		}
		return st.ReplaceBlockPageLinksTx(ctx, tx, ws.ID, pg.ID, bid, []string{pg.ID})
	}); err != nil {
		t.Fatal(err)
	}

	svc := NewService(st)
	svc.Now = func() time.Time { return now }
	return &commentTestEnv{
		store:    st,
		svc:      svc,
		wsID:     ws.ID,
		pageID:   pg.ID,
		privID:   priv.ID,
		blockID:  bid,
		ownerID:  owner.ID,
		memberID: member.ID,
	}
}

func TestThreadLifecycleValidationOrphanAndTombstone(t *testing.T) {
	env := newCommentTestEnv(t)
	ctx := context.Background()

	// Whitespace-only thread or reply must fail with ErrEmptyComment (422).
	if _, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID, PageID: env.pageID, BlockID: &env.blockID,
		RawText: "   \n\t  ", AuthorID: env.memberID,
	}); !errors.Is(err, ErrEmptyComment) {
		t.Fatalf("expected ErrEmptyComment, got %v", err)
	}

	// Create block-anchored thread mentioning owner.
	th, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		BlockID:     &env.blockID,
		Spans: []block.Span{
			{T: block.SpanText, V: "Check this "},
			{T: block.SpanMention, ID: env.ownerID, V: "@Owner"},
		},
		AuthorID: env.memberID,
	})
	if err != nil || th.Orphaned || th.Status != StatusOpen {
		t.Fatalf("CreateThread failed: %+v err=%v", th, err)
	}

	// Mention notification should be created for owner.
	var notifCnt int
	if err := env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE user_id = ? AND type = 'mention';`, env.ownerID).Scan(&notifCnt); err != nil || notifCnt != 1 {
		t.Fatalf("expected 1 mention notification, got %d err=%v", notifCnt, err)
	}

	// Whitespace-only reply rejected.
	if _, _, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID, ThreadID: th.ID, PageID: env.pageID, AuthorID: env.ownerID, RawText: "   ",
	}); !errors.Is(err, ErrEmptyComment) {
		t.Fatalf("expected ErrEmptyComment on whitespace reply, got %v", err)
	}

	// Idempotent reply via client_op_id.
	opID := ids.New()
	c1, rep1, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID, ThreadID: th.ID, PageID: env.pageID, AuthorID: env.ownerID, RawText: "Looks good", ClientOpID: &opID,
	})
	if err != nil || rep1 {
		t.Fatalf("first Reply failed: rep=%v err=%v", rep1, err)
	}
	c2, rep2, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID, ThreadID: th.ID, PageID: env.pageID, AuthorID: env.ownerID, RawText: "Looks good", ClientOpID: &opID,
	})
	if err != nil || !rep2 || c2.ID != c1.ID {
		t.Fatalf("idempotent Reply mismatch: rep=%v c2=%s c1=%s err=%v", rep2, c2.ID, c1.ID, err)
	}

	// Non-author non-admin cannot edit/delete owner's comment.
	if _, err := env.svc.EditComment(ctx, EditCommentInput{
		WorkspaceID: env.wsID, CommentID: c1.ID, ActorID: env.memberID, IsAdmin: false, RawText: "Hacked",
	}); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-author edit, got %v", err)
	}
	if err := env.svc.DeleteComment(ctx, env.wsID, c1.ID, env.memberID, false); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden for non-author delete, got %v", err)
	}

	// Author edits comment, then deletes leaving "deleted" tombstone.
	edited, err := env.svc.EditComment(ctx, EditCommentInput{
		WorkspaceID: env.wsID, CommentID: c1.ID, ActorID: env.ownerID, RawText: "Edited reply",
	})
	if err != nil || edited.BodyText != "Edited reply" || edited.EditedAt == nil {
		t.Fatalf("EditComment failed: %+v err=%v", edited, err)
	}
	if err := env.svc.DeleteComment(ctx, env.wsID, c1.ID, env.ownerID, false); err != nil {
		t.Fatalf("DeleteComment failed: %v", err)
	}

	// Resolve & reopen thread.
	resolved, err := env.svc.SetThreadStatus(ctx, env.wsID, th.ID, StatusResolved, env.ownerID)
	if err != nil || resolved.Status != StatusResolved {
		t.Fatalf("resolve failed: %+v err=%v", resolved, err)
	}
	if cnt, err := env.svc.CountOpenThreads(ctx, env.wsID, env.pageID); err != nil || cnt != 0 {
		t.Fatalf("expected 0 open threads, got %d err=%v", cnt, err)
	}
	if _, err := env.svc.SetThreadStatus(ctx, env.wsID, th.ID, StatusOpen, env.ownerID); err != nil {
		t.Fatal(err)
	}

	// Soft-delete anchored block -> thread becomes Orphaned with "anchor removed", and deleted comment shows "deleted".
	if err := env.store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := env.store.SoftDeleteBlockSubtreeTx(ctx, tx, env.wsID, env.pageID, env.blockID, env.ownerID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}

	listed, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil || len(listed.Threads) != 1 || listed.OpenCount != 1 {
		t.Fatalf("ListThreads failed: %+v err=%v", listed, err)
	}
	gotTh := listed.Threads[0]
	if !gotTh.Orphaned || gotTh.AnchorLabel != "anchor removed" {
		t.Errorf("expected orphaned thread with 'anchor removed', got orphaned=%v label=%q", gotTh.Orphaned, gotTh.AnchorLabel)
	}
	if len(gotTh.Comments) != 2 || !gotTh.Comments[1].IsDeleted || gotTh.Comments[1].BodyText != "deleted" {
		t.Errorf("expected tombstone 'deleted' on second comment, got %+v", gotTh.Comments)
	}
}

func TestListBacklinksACLFiltering(t *testing.T) {
	env := newCommentTestEnv(t)
	ctx := context.Background()

	// Only pageID is viewable, privID is denied -> privID must never appear in backlinks.
	bls, err := env.svc.ListBacklinks(ctx, env.wsID, env.pageID, func(pid string) bool {
		return pid == env.pageID
	})
	if err != nil {
		t.Fatalf("ListBacklinks failed: %v", err)
	}
	if len(bls) != 1 || bls[0].SourcePageID != env.pageID {
		t.Fatalf("expected only viewable backlink %s, got %+v", env.pageID, bls)
	}

	// Nil canView fails closed.
	none, err := env.svc.ListBacklinks(ctx, env.wsID, env.pageID, nil)
	if err != nil || len(none) != 0 {
		t.Fatalf("expected nil canView to return 0 backlinks, got %+v err=%v", none, err)
	}
}

func TestCommentCountsAndCreatorWatcherNotifications(t *testing.T) {
	env := newCommentTestEnv(t)
	ctx := context.Background()

	watcher, err := env.store.CreateUser(ctx, "watcher@acme.test", "hash", "Watcher", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.WatchPage(ctx, env.wsID, env.pageID, watcher.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	// Member starts a thread without @mentions -> creator (owner) & watcher both notified, actor is not.
	th, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		RawText:     "First comment on page",
		AuthorID:    env.memberID,
	})
	if err != nil {
		t.Fatal(err)
	}

	var ownerCnt, watcherCnt, memberCnt int
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, env.ownerID).Scan(&ownerCnt)
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, watcher.ID).Scan(&watcherCnt)
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, env.memberID).Scan(&memberCnt)
	if ownerCnt != 1 || watcherCnt != 1 || memberCnt != 0 {
		t.Fatalf("notification counts after thread create: owner=%d watcher=%d member=%d", ownerCnt, watcherCnt, memberCnt)
	}

	// Two replies -> 3 live comments in 1 open thread -> OpenCommentCount == 3.
	c2, _, err := env.svc.Reply(ctx, ReplyInput{WorkspaceID: env.wsID, ThreadID: th.ID, PageID: env.pageID, AuthorID: env.ownerID, RawText: "Reply two"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := env.svc.Reply(ctx, ReplyInput{WorkspaceID: env.wsID, ThreadID: th.ID, PageID: env.pageID, AuthorID: env.memberID, RawText: "Reply three"}); err != nil {
		t.Fatal(err)
	}

	res, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil || res.OpenCount != 1 || res.OpenCommentCount != 3 {
		t.Fatalf("expected OpenCount=1 OpenCommentCount=3, got %+v err=%v", res, err)
	}

	// Delete one comment -> OpenCommentCount drops to 2.
	if err := env.svc.DeleteComment(ctx, env.wsID, c2.ID, env.ownerID, true); err != nil {
		t.Fatal(err)
	}
	resAfterDel, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil || resAfterDel.OpenCommentCount != 2 {
		t.Fatalf("expected OpenCommentCount=2 after delete, got %+v err=%v", resAfterDel, err)
	}

	// Resolve thread -> both OpenCount and OpenCommentCount drop to 0.
	if _, err := env.svc.SetThreadStatus(ctx, env.wsID, th.ID, StatusResolved, env.ownerID); err != nil {
		t.Fatal(err)
	}
	resResolved, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil || resResolved.OpenCount != 0 || resResolved.OpenCommentCount != 0 {
		t.Fatalf("expected 0 open counts when resolved, got %+v err=%v", resResolved, err)
	}

	// Mentioning creator explicitly must not emit both mention and reply notifications for the same comment.
	var beforeNotifs int
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, env.ownerID).Scan(&beforeNotifs)
	if _, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		Spans: []block.Span{
			{T: block.SpanText, V: "Ping "},
			{T: block.SpanMention, ID: env.ownerID, V: "@Owner"},
		},
		AuthorID: env.memberID,
	}); err != nil {
		t.Fatal(err)
	}
	var afterNotifs int
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, env.ownerID).Scan(&afterNotifs)
	if afterNotifs != beforeNotifs+1 {
		t.Fatalf("expected exactly 1 notification (no duplicate mention+reply), delta=%d", afterNotifs-beforeNotifs)
	}
}

func TestCommentCanViewRevocationAndWatchPrune(t *testing.T) {
	ctx := context.Background()
	env := newCommentTestEnv(t)

	revokedWatcher, err := env.store.CreateUser(ctx, "revoked-watcher@example.com", "hash", "Revoked Watcher", false)
	if err != nil {
		t.Fatal(err)
	}
	revokedMention, err := env.store.CreateUser(ctx, "revoked-mention@example.com", "hash", "Revoked Mention", false)
	if err != nil {
		t.Fatal(err)
	}
	if err := env.store.WatchPage(ctx, env.wsID, env.pageID, revokedWatcher.ID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}

	env.svc.CanView = func(_ context.Context, _, _, userID string) bool {
		return userID != revokedWatcher.ID && userID != revokedMention.ID
	}

	th, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		Spans: []block.Span{
			{T: block.SpanText, V: "Hello "},
			{T: block.SpanMention, ID: revokedMention.ID, V: "@Revoked"},
		},
		AuthorID: env.memberID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID,
		ThreadID:    th.ID,
		PageID:      env.pageID,
		AuthorID:    env.ownerID,
		RawText:     "Secret follow-up",
	}); err != nil {
		t.Fatal(err)
	}

	var watcherNotifs, mentionNotifs int
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, revokedWatcher.ID).Scan(&watcherNotifs)
	_ = env.store.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ?;`, env.wsID, revokedMention.ID).Scan(&mentionNotifs)
	if watcherNotifs != 0 || mentionNotifs != 0 {
		t.Fatalf("expected 0 notifications for revoked users, got watcher=%d mention=%d", watcherNotifs, mentionNotifs)
	}

	watchers, err := env.store.ListPageWatchers(ctx, env.wsID, env.pageID)
	if err != nil {
		t.Fatal(err)
	}
	for _, wid := range watchers {
		if wid == revokedWatcher.ID {
			t.Fatalf("expected stale watcher %s to be pruned from page_watch", revokedWatcher.ID)
		}
	}
}
