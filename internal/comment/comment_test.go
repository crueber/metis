package comment

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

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

func TestThreadAnchorNormalizationValidationAndLabel(t *testing.T) {
	env := newCommentTestEnv(t)
	ctx := context.Background()

	// Invalid anchor inputs must fail with ErrInvalidAnchor (and wrap ErrInvalidComment).
	invalidAnchors := []string{
		`{not json`,
		`[1,2,3]`,
		`null`,
		`"quote"`,
		"{\"quote\":\"\xff\"}",
		`{"quote":"ok","start":-1,"end":2}`,
		`{"quote":"ok","start":10,"end":5}`,
		`{"quote":"ok","start":"bad"}`,
	}
	for _, raw := range invalidAnchors {
		_, err := env.svc.CreateThread(ctx, CreateThreadInput{
			WorkspaceID: env.wsID,
			PageID:      env.pageID,
			BlockID:     &env.blockID,
			AnchorJSON:  raw,
			RawText:     "Anchor check",
			AuthorID:    env.memberID,
		})
		if !errors.Is(err, ErrInvalidAnchor) || !errors.Is(err, ErrInvalidComment) {
			t.Fatalf("expected ErrInvalidAnchor for %q, got %v", raw, err)
		}
	}

	// Empty / "{}" anchor keeps block fallback label and nil AnchorData.
	plainBlockTh, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		BlockID:     &env.blockID,
		AnchorJSON:  "",
		RawText:     "Block-level comment",
		AuthorID:    env.memberID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if plainBlockTh.Anchor != "{}" || plainBlockTh.AnchorData != nil || plainBlockTh.AnchorLabel != "block "+env.blockID {
		t.Fatalf("unexpected plain block anchor view: %+v", plainBlockTh)
	}

	// Long multi-byte quote/prefix/suffix are trimmed and truncated by rune count.
	longQuote := "  " + strings.Repeat("é", 260) + "  "
	longPrefix := "  " + strings.Repeat("π", 80) + "  "
	longSuffix := "  " + strings.Repeat("λ", 80) + "  "
	payload, _ := json.Marshal(map[string]any{
		"quote":   longQuote,
		"start":   3,
		"end":     12,
		"prefix":  longPrefix,
		"suffix":  longSuffix,
		"unknown": "dropped",
	})
	anchoredTh, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		BlockID:     &env.blockID,
		AnchorJSON:  string(payload),
		RawText:     "Inline selection comment",
		AuthorID:    env.memberID,
	})
	if err != nil {
		t.Fatalf("CreateThread with valid anchor failed: %v", err)
	}
	if anchoredTh.AnchorData == nil {
		t.Fatalf("expected non-nil AnchorData")
	}
	if utf8.RuneCountInString(anchoredTh.AnchorData.Quote) != MaxAnchorQuoteRunes {
		t.Fatalf("expected Quote truncated to %d runes, got %d", MaxAnchorQuoteRunes, utf8.RuneCountInString(anchoredTh.AnchorData.Quote))
	}
	if utf8.RuneCountInString(anchoredTh.AnchorData.Prefix) != MaxAnchorContextRunes || utf8.RuneCountInString(anchoredTh.AnchorData.Suffix) != MaxAnchorContextRunes {
		t.Fatalf("expected Prefix/Suffix truncated to %d runes, got %d/%d", MaxAnchorContextRunes, utf8.RuneCountInString(anchoredTh.AnchorData.Prefix), utf8.RuneCountInString(anchoredTh.AnchorData.Suffix))
	}
	if anchoredTh.AnchorData.Start != 3 || anchoredTh.AnchorData.End != 12 {
		t.Fatalf("expected start=3 end=12, got %+v", anchoredTh.AnchorData)
	}
	if strings.Contains(anchoredTh.Anchor, "unknown") {
		t.Fatalf("expected unknown fields stripped from normalized Anchor, got %s", anchoredTh.Anchor)
	}
	wantLabel := "“" + strings.Repeat("é", MaxAnchorLabelQuoteRunes-1) + "…”"
	if anchoredTh.AnchorLabel != wantLabel {
		t.Fatalf("expected AnchorLabel=%q, got %q", wantLabel, anchoredTh.AnchorLabel)
	}

	// Short quote renders exact curly-quoted label without ellipsis and round-trips through ListThreads.
	shortTh, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		BlockID:     &env.blockID,
		AnchorJSON:  `{"quote":"  Anchored paragraph  ","start":0,"end":18}`,
		RawText:     "Short quote comment",
		AuthorID:    env.ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if shortTh.AnchorLabel != "“Anchored paragraph”" {
		t.Fatalf("expected short AnchorLabel, got %q", shortTh.AnchorLabel)
	}

	listed, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil || len(listed.Threads) != 3 {
		t.Fatalf("ListThreads failed: %+v err=%v", listed, err)
	}
	if listed.Threads[2].AnchorData == nil || listed.Threads[2].AnchorData.Quote != "Anchored paragraph" || listed.Threads[2].AnchorLabel != "“Anchored paragraph”" {
		t.Fatalf("expected AnchorData/AnchorLabel preserved in ListThreads, got %+v", listed.Threads[2])
	}

	// Soft-deleting the block overrides quote label with "anchor removed".
	if err := env.store.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := env.store.SoftDeleteBlockSubtreeTx(ctx, tx, env.wsID, env.pageID, env.blockID, env.ownerID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	listedOrphan, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil {
		t.Fatal(err)
	}
	for _, th := range listedOrphan.Threads {
		if !th.Orphaned || th.AnchorLabel != "anchor removed" {
			t.Fatalf("expected orphaned thread with 'anchor removed', got %+v", th)
		}
	}
}

func TestCommentReactionsValidationIdempotencyLimitsAndHydration(t *testing.T) {
	env := newCommentTestEnv(t)
	ctx := context.Background()

	th, err := env.svc.CreateThread(ctx, CreateThreadInput{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		BlockID:     &env.blockID,
		RawText:     "React to this comment",
		AuthorID:    env.ownerID,
	})
	if err != nil {
		t.Fatal(err)
	}
	c1 := th.Comments[0]

	opID := ids.New()
	c2, _, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID,
		ThreadID:    th.ID,
		PageID:      env.pageID,
		AuthorID:    env.memberID,
		RawText:     "Second comment",
		ClientOpID:  &opID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Emoji validation rejects empty, oversized, control chars, whitespace, invalid UTF-8, and HTML XSS.
	badEmojis := []string{
		"",
		"   ",
		strings.Repeat("a", MaxReactionEmojiBytes+1),
		"\xff",
		"👍\n🎉",
		"👍\x00",
		"👍 🎉",
		"<script>",
		"a>b",
		"a&b",
		`"x"`,
		`'x'`,
	}
	for _, bad := range badEmojis {
		if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, bad); !errors.Is(err, ErrInvalidEmoji) || !errors.Is(err, ErrInvalidComment) {
			t.Fatalf("expected ErrInvalidEmoji for %q, got %v", bad, err)
		}
		if _, err := env.svc.RemoveReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, bad); !errors.Is(err, ErrInvalidEmoji) {
			t.Fatalf("expected ErrInvalidEmoji on RemoveReaction for %q, got %v", bad, err)
		}
	}

	// AddReaction idempotency & multi-user Reacted flag.
	r1, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, " 👍🏽 ")
	if err != nil {
		t.Fatalf("AddReaction(owner): %v", err)
	}
	r1Dup, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, "👍🏽")
	if err != nil {
		t.Fatalf("AddReaction(owner dup): %v", err)
	}
	if len(r1) != 1 || len(r1Dup) != 1 || r1Dup[0].Emoji != "👍🏽" || r1Dup[0].Count != 1 || !r1Dup[0].Reacted {
		t.Fatalf("unexpected idempotent AddReaction result: %+v / %+v", r1, r1Dup)
	}

	rMember, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.memberID, "👍🏽")
	if err != nil {
		t.Fatalf("AddReaction(member): %v", err)
	}
	if len(rMember) != 1 || rMember[0].Count != 2 || !rMember[0].Reacted {
		t.Fatalf("expected count=2 reacted=true for member, got %+v", rMember)
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.memberID, "❤️"); err != nil {
		t.Fatalf("AddReaction(member heart): %v", err)
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c2.ID, env.ownerID, "🎉"); err != nil {
		t.Fatalf("AddReaction(c2): %v", err)
	}

	// Viewer-specific Reacted flag via ListThreadsForUser.
	ownerView, err := env.svc.ListThreadsForUser(ctx, env.wsID, env.pageID, "", 50, env.ownerID)
	if err != nil {
		t.Fatalf("ListThreadsForUser(owner): %v", err)
	}
	if ownerView.CurrentUserID != env.ownerID || len(ownerView.Threads) != 1 || len(ownerView.Threads[0].Comments) != 2 {
		t.Fatalf("unexpected ownerView: %+v", ownerView)
	}
	c1RxOwner := ownerView.Threads[0].Comments[0].Reactions
	if len(c1RxOwner) != 2 || c1RxOwner[0].Emoji != "👍🏽" || c1RxOwner[0].Count != 2 || !c1RxOwner[0].Reacted || c1RxOwner[1].Emoji != "❤️" || c1RxOwner[1].Count != 1 || c1RxOwner[1].Reacted {
		t.Fatalf("unexpected c1 reactions for owner: %+v", c1RxOwner)
	}
	c2RxOwner := ownerView.Threads[0].Comments[1].Reactions
	if len(c2RxOwner) != 1 || c2RxOwner[0].Emoji != "🎉" || !c2RxOwner[0].Reacted {
		t.Fatalf("unexpected c2 reactions for owner: %+v", c2RxOwner)
	}

	memberView, err := env.svc.ListThreadsForUser(ctx, env.wsID, env.pageID, "", 50, env.memberID)
	if err != nil {
		t.Fatalf("ListThreadsForUser(member): %v", err)
	}
	c2RxMember := memberView.Threads[0].Comments[1].Reactions
	if len(c2RxMember) != 1 || c2RxMember[0].Emoji != "🎉" || c2RxMember[0].Reacted {
		t.Fatalf("expected c2 reacted=false for member, got %+v", c2RxMember)
	}

	// ListThreads hydrates reactions without viewer (Reacted=false).
	anonView, err := env.svc.ListThreads(ctx, env.wsID, env.pageID, "", 50)
	if err != nil {
		t.Fatalf("ListThreads: %v", err)
	}
	if len(anonView.Threads[0].Comments[0].Reactions) != 2 || anonView.Threads[0].Comments[0].Reactions[0].Reacted {
		t.Fatalf("expected hydrated reactions with Reacted=false in ListThreads, got %+v", anonView.Threads[0].Comments[0].Reactions)
	}

	// Replayed Reply and EditComment hydrate reactions for caller/actor.
	replayedC2, replayed, err := env.svc.Reply(ctx, ReplyInput{
		WorkspaceID: env.wsID,
		ThreadID:    th.ID,
		PageID:      env.pageID,
		AuthorID:    env.memberID,
		RawText:     "Second comment",
		ClientOpID:  &opID,
	})
	if err != nil || !replayed || len(replayedC2.Reactions) != 1 || replayedC2.Reactions[0].Reacted {
		t.Fatalf("expected replayed Reply to hydrate reactions for member, got rep=%v rx=%+v err=%v", replayed, replayedC2.Reactions, err)
	}
	editedC2, err := env.svc.EditComment(ctx, EditCommentInput{
		WorkspaceID: env.wsID,
		CommentID:   c2.ID,
		ActorID:     env.ownerID,
		IsAdmin:     true,
		RawText:     "Edited second comment",
	})
	if err != nil || len(editedC2.Reactions) != 1 || !editedC2.Reactions[0].Reacted {
		t.Fatalf("expected EditComment to hydrate reactions for actor, got rx=%+v err=%v", editedC2.Reactions, err)
	}

	// RemoveReaction idempotency.
	rem1, err := env.svc.RemoveReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, "👍🏽")
	if err != nil {
		t.Fatalf("RemoveReaction(1): %v", err)
	}
	rem2, err := env.svc.RemoveReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, "👍🏽")
	if err != nil {
		t.Fatalf("RemoveReaction(2): %v", err)
	}
	if len(rem1) != 2 || len(rem2) != 2 || rem2[0].Count != 1 || rem2[0].Reacted {
		t.Fatalf("unexpected RemoveReaction result: %+v / %+v", rem1, rem2)
	}

	// Max 20 distinct emojis per comment: 20 allowed, 21st rejected, adding to existing emoji still allowed.
	for i := 2; i < MaxCommentReactionEmojis; i++ {
		emoji := fmt.Sprintf("e%d", i)
		if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, emoji); err != nil {
			t.Fatalf("AddReaction(%s) at %d failed: %v", emoji, i, err)
		}
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, "e20"); !errors.Is(err, ErrInvalidComment) {
		t.Fatalf("expected ErrInvalidComment on 21st distinct emoji, got %v", err)
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.memberID, "e2"); err != nil {
		t.Fatalf("expected adding to existing emoji at cap=20 to succeed, got %v", err)
	}

	// ACL / existence checks: CanView denial, wrong pageID, deleted comment, deleted page -> ErrNotFound.
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.privID, c1.ID, env.ownerID, "🔥"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for mismatched pageID, got %v", err)
	}
	env.svc.CanView = func(_ context.Context, _, pid, uid string) bool {
		return !(pid == env.pageID && uid == env.memberID)
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c1.ID, env.memberID, "🔥"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when CanView denies user, got %v", err)
	}
	env.svc.CanView = nil

	if err := env.svc.DeleteComment(ctx, env.wsID, c2.ID, env.memberID, false); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.AddReaction(ctx, env.wsID, env.pageID, c2.ID, env.ownerID, "🔥"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on deleted comment, got %v", err)
	}

	// Deleted comment shows no reactions in ListThreads.
	afterDel, err := env.svc.ListThreadsForUser(ctx, env.wsID, env.pageID, "", 50, env.ownerID)
	if err != nil {
		t.Fatal(err)
	}
	if len(afterDel.Threads[0].Comments[1].Reactions) != 0 {
		t.Fatalf("expected no reactions on deleted comment, got %+v", afterDel.Threads[0].Comments[1].Reactions)
	}

	// Soft-deleted page rejects AddReaction / RemoveReaction.
	if err := env.store.DeletePageSoft(ctx, env.wsID, env.pageID, env.ownerID, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.RemoveReaction(ctx, env.wsID, env.pageID, c1.ID, env.ownerID, "e2"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound on deleted page, got %v", err)
	}
}

func TestAggregateReactions(t *testing.T) {
	if got := AggregateReactions(nil, "u1"); got != nil {
		t.Fatalf("expected nil for empty rows, got %+v", got)
	}
	rows := []store.CommentReaction{
		{UserID: "u1", Emoji: "👍"},
		{UserID: "u2", Emoji: "🎉"},
		{UserID: "u2", Emoji: "👍"},
		{UserID: "u3", Emoji: "  "},
	}
	got := AggregateReactions(rows, "u1")
	if len(got) != 2 {
		t.Fatalf("expected 2 groups, got %+v", got)
	}
	if got[0] != (ReactionGroup{Emoji: "👍", Count: 2, Reacted: true}) {
		t.Fatalf("unexpected group 0: %+v", got[0])
	}
	if got[1] != (ReactionGroup{Emoji: "🎉", Count: 1, Reacted: false}) {
		t.Fatalf("unexpected group 1: %+v", got[1])
	}
}
