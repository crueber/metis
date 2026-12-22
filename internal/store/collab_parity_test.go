package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func openCollabTestStore(t *testing.T) *Store {
	t.Helper()
	ctx := context.Background()
	dir := t.TempDir()
	st, err := Open(ctx, dir, filepath.Join(dir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = st.Close() })
	return st
}

func TestCollabParitySchemaTriggersAndDoctor(t *testing.T) {
	ctx := context.Background()
	st := openCollabTestStore(t)

	// Verify audit_event triggers remain intact and block UPDATE/DELETE tampering.
	owner, ws, err := st.EnsureStandaloneOwner(ctx, "schema@local.metis", "hash", "Schema Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	evt, err := st.AppendAuditEvent(ctx, nil, AuditEventInput{
		WorkspaceID: ws.ID,
		ActorID:     owner.ID,
		Action:      "page.create",
		TargetType:  "page",
		TargetID:    ids.New(),
		Outcome:     "allow",
	})
	if err != nil {
		t.Fatalf("AppendAuditEvent: %v", err)
	}
	if _, err := st.Writer().ExecContext(ctx, `UPDATE audit_event SET action = 'tampered' WHERE id = ?;`, evt.ID); err == nil {
		t.Fatal("expected audit_event_no_update trigger to reject tampering")
	}
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM audit_event WHERE id = ?;`, evt.ID); err == nil {
		t.Fatal("expected audit_event_no_delete trigger to reject deletion")
	}

	report, err := st.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("DoctorVerify: %v", err)
	}
	if !report.IntegrityOK || !report.ChecksumsOK || !report.SchemaOK || !report.AuditChainOK {
		t.Fatalf("unexpected DoctorVerify failure: %+v", report)
	}
	for _, tbl := range []string{"comment_reaction", "page_meta_revision", "remote_outbox"} {
		if _, ok := report.TableCounts[tbl]; !ok {
			t.Errorf("DoctorVerify TableCounts missing %q", tbl)
		}
	}

	// Verify PG migration parity for new tables.
	migs, err := loadEmbeddedMigrations(".pg.sql")
	if err != nil {
		t.Fatalf("loadEmbeddedMigrations(.pg.sql): %v", err)
	}
	var pg0016 string
	for _, m := range migs {
		if m.version == 16 {
			pg0016 = strings.ToLower(m.content)
		}
	}
	if pg0016 == "" {
		t.Fatal("missing 0016 .pg.sql migration")
	}
	for _, want := range []string{
		"comment_ws_id_uq",
		"create table if not exists comment_reaction",
		"create table if not exists page_meta_revision",
		"create table if not exists remote_outbox",
		"deferrable initially deferred",
	} {
		if !strings.Contains(pg0016, want) {
			t.Errorf("0016 .pg.sql missing %q", want)
		}
	}
}

func TestCommentReactionsCRUDRenderBundleAndCascade(t *testing.T) {
	ctx := context.Background()
	st := openCollabTestStore(t)

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "rx-owner@local.metis", "hash", "Owner Alice")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	peer, err := st.CreateUser(ctx, "rx-peer@local.metis", "hash", "Peer Bob", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, ws.ID, peer.ID, "member", owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertWorkspaceMembership: %v", err)
	}

	pg, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Reactions Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	now := time.Now().UTC().Truncate(time.Millisecond)
	th, err := st.CreateThread(ctx, ws.ID, pg.ID, nil, "{}", `[{"t":"text","v":"Hello"}]`, "Hello", owner.ID, nil, now)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	c1 := th.Comments[0]
	c2, _, err := st.CreateComment(ctx, ws.ID, th.ID, pg.ID, peer.ID, `[{"t":"text","v":"Reply"}]`, "Reply", nil, now.Add(time.Second))
	if err != nil {
		t.Fatalf("CreateComment: %v", err)
	}

	// Idempotent AddCommentReaction.
	r1, err := st.AddCommentReaction(ctx, ws.ID, pg.ID, c1.ID, owner.ID, "👍")
	if err != nil {
		t.Fatalf("AddCommentReaction(1): %v", err)
	}
	r1Dup, err := st.AddCommentReaction(ctx, ws.ID, pg.ID, c1.ID, owner.ID, " 👍 ")
	if err != nil {
		t.Fatalf("AddCommentReaction(dup): %v", err)
	}
	if r1Dup.ID != r1.ID {
		t.Fatalf("expected idempotent reaction ID %s, got %s", r1.ID, r1Dup.ID)
	}
	if _, err := st.AddCommentReaction(ctx, ws.ID, pg.ID, c1.ID, peer.ID, "🎉"); err != nil {
		t.Fatalf("AddCommentReaction(peer): %v", err)
	}
	if _, err := st.AddCommentReaction(ctx, ws.ID, pg.ID, c2.ID, owner.ID, "❤️"); err != nil {
		t.Fatalf("AddCommentReaction(c2): %v", err)
	}

	byIDs, err := st.ListCommentReactionsByCommentIDs(ctx, []string{c1.ID, c2.ID})
	if err != nil {
		t.Fatalf("ListCommentReactionsByCommentIDs: %v", err)
	}
	if len(byIDs[c1.ID]) != 2 || len(byIDs[c2.ID]) != 1 {
		t.Fatalf("unexpected reaction counts: c1=%d c2=%d", len(byIDs[c1.ID]), len(byIDs[c2.ID]))
	}
	if byIDs[c1.ID][0].UserName != "Owner Alice" {
		t.Fatalf("expected joined UserName 'Owner Alice', got %q", byIDs[c1.ID][0].UserName)
	}

	// Render bundle includes CommentReactions.
	bundle, err := st.LoadPageRenderBundle(ctx, ws.ID, owner.ID, pg.ID, 50, false, now)
	if err != nil {
		t.Fatalf("LoadPageRenderBundle: %v", err)
	}
	if len(bundle.CommentReactions[c1.ID]) != 2 || len(bundle.CommentReactions[c2.ID]) != 1 {
		t.Fatalf("unexpected bundle CommentReactions: %+v", bundle.CommentReactions)
	}

	// Remove reaction (and verify idempotency).
	if err := st.RemoveCommentReaction(ctx, c1.ID, owner.ID, "👍"); err != nil {
		t.Fatalf("RemoveCommentReaction: %v", err)
	}
	if err := st.RemoveCommentReaction(ctx, c1.ID, owner.ID, "👍"); err != nil {
		t.Fatalf("RemoveCommentReaction(repeat): %v", err)
	}
	byPage, err := st.ListCommentReactionsByPage(ctx, pg.ID)
	if err != nil {
		t.Fatalf("ListCommentReactionsByPage: %v", err)
	}
	if len(byPage[c1.ID]) != 1 || byPage[c1.ID][0].Emoji != "🎉" {
		t.Fatalf("unexpected reactions after remove: %+v", byPage[c1.ID])
	}

	// Deleting comment cascades comment_reaction.
	if _, err := st.Writer().ExecContext(ctx, `DELETE FROM comment WHERE id = ?;`, c2.ID); err != nil {
		t.Fatalf("delete comment: %v", err)
	}
	byPageAfterDel, err := st.ListCommentReactionsByPage(ctx, pg.ID)
	if err != nil {
		t.Fatalf("ListCommentReactionsByPage after delete: %v", err)
	}
	if len(byPageAfterDel[c2.ID]) != 0 {
		t.Fatalf("expected cascade delete of reactions for %s, got %+v", c2.ID, byPageAfterDel[c2.ID])
	}
}

func TestPageMetaRevisionsMoveAndExportImport(t *testing.T) {
	ctx := context.Background()
	st := openCollabTestStore(t)

	owner, wsSrc, err := st.EnsureStandaloneOwner(ctx, "meta@local.metis", "hash", "Meta Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	wsDst, err := st.CreateWorkspaceWithKind(ctx, "meta-dst", "Meta Dst", owner.ID, "private")
	if err != nil {
		t.Fatalf("CreateWorkspaceWithKind: %v", err)
	}
	actor2, err := st.CreateUser(ctx, "actor2@local.metis", "hash", "Actor Two", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsSrc.ID, actor2.ID, "admin", owner.ID, time.Now().UTC()); err != nil {
		t.Fatalf("UpsertWorkspaceMembership: %v", err)
	}

	pg, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsSrc.ID, Title: "Original Title", CreatedBy: owner.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}
	fp0, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}

	t1 := time.Now().UTC().Truncate(time.Millisecond)
	pg, err = st.RenamePageByActor(ctx, wsSrc.ID, pg.ID, "Renamed Title", owner.ID, t1, actor2.ID)
	if err != nil {
		t.Fatalf("RenamePageByActor: %v", err)
	}
	icon1 := "🚀"
	pg, err = st.UpdatePageIcon(ctx, wsSrc.ID, pg.ID, &icon1, owner.ID, t1.Add(time.Second))
	if err != nil {
		t.Fatalf("UpdatePageIcon: %v", err)
	}
	cov1 := `{"kind":"gradient","value":"sunset"}`
	pg, err = st.UpdatePageCoverByActor(ctx, wsSrc.ID, pg.ID, &cov1, owner.ID, t1.Add(2*time.Second), actor2.ID)
	if err != nil {
		t.Fatalf("UpdatePageCoverByActor: %v", err)
	}
	pg, err = st.UpdatePageIconByActor(ctx, wsSrc.ID, pg.ID, nil, owner.ID, t1.Add(3*time.Second), owner.ID)
	if err != nil {
		t.Fatalf("UpdatePageIconByActor(clear): %v", err)
	}

	revs, err := st.ListPageMetaRevisions(ctx, pg.ID)
	if err != nil {
		t.Fatalf("ListPageMetaRevisions: %v", err)
	}
	if len(revs) != 4 {
		t.Fatalf("expected 4 meta revisions, got %d", len(revs))
	}
	if revs[0].ActorID != actor2.ID || revs[0].BeforeTitle == nil || *revs[0].BeforeTitle != "Original Title" || revs[0].AfterTitle == nil || *revs[0].AfterTitle != "Renamed Title" {
		t.Fatalf("unexpected rev[0]: %+v", revs[0])
	}
	if revs[1].ActorID != owner.ID || revs[1].BeforeIcon != nil || revs[1].AfterIcon == nil || *revs[1].AfterIcon != "🚀" {
		t.Fatalf("unexpected rev[1]: %+v", revs[1])
	}
	if revs[2].ActorID != actor2.ID || revs[2].BeforeCover != nil || revs[2].AfterCover == nil || *revs[2].AfterCover != cov1 {
		t.Fatalf("unexpected rev[2]: %+v", revs[2])
	}
	if revs[3].BeforeIcon == nil || *revs[3].BeforeIcon != "🚀" || revs[3].AfterIcon != nil {
		t.Fatalf("unexpected rev[3]: %+v", revs[3])
	}

	sinceRevs, err := st.ListPageMetaRevisionsSince(ctx, pg.ID, revs[1].PageVersion)
	if err != nil {
		t.Fatalf("ListPageMetaRevisionsSince: %v", err)
	}
	if len(sinceRevs) != 2 || sinceRevs[0].PageVersion != revs[2].PageVersion {
		t.Fatalf("unexpected ListPageMetaRevisionsSince: %+v", sinceRevs)
	}

	// Add thread, comment, and reaction so export/import + MovePageToWorkspace test both tables.
	th, err := st.CreateThread(ctx, wsSrc.ID, pg.ID, nil, "{}", `[{"t":"text","v":"Note"}]`, "Note", owner.ID, nil, t1)
	if err != nil {
		t.Fatalf("CreateThread: %v", err)
	}
	if _, err := st.AddCommentReaction(ctx, wsSrc.ID, pg.ID, th.Comments[0].ID, owner.ID, "🔥"); err != nil {
		t.Fatalf("AddCommentReaction: %v", err)
	}

	fp1, err := st.ContentFingerprint(ctx)
	if err != nil || fp1 == fp0 {
		t.Fatalf("expected ContentFingerprint to change after meta revisions + reaction")
	}

	// Export + Stream + Import round-trip.
	snap, err := st.ExportWorkspaceSnapshot(ctx, wsSrc.ID)
	if err != nil {
		t.Fatalf("ExportWorkspaceSnapshot: %v", err)
	}
	if len(snap.CommentReactions) != 1 || len(snap.PageMetaRevisions) != 4 {
		t.Fatalf("expected 1 reaction and 4 meta revisions in export, got rx=%d pmr=%d", len(snap.CommentReactions), len(snap.PageMetaRevisions))
	}
	subSnap, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{WorkspaceID: wsSrc.ID, RootPageID: pg.ID, IncludeSubpages: true})
	if err != nil {
		t.Fatalf("ExportPageSubtreeSnapshot: %v", err)
	}
	if len(subSnap.CommentReactions) != 1 || len(subSnap.PageMetaRevisions) != 4 {
		t.Fatalf("expected 1 reaction and 4 meta revisions in subtree export, got rx=%d pmr=%d", len(subSnap.CommentReactions), len(subSnap.PageMetaRevisions))
	}
	var streamBuf bytes.Buffer
	if _, _, err := st.StreamWorkspaceExportJSON(ctx, wsSrc.ID, &streamBuf, 5000); err != nil {
		t.Fatalf("StreamWorkspaceExportJSON: %v", err)
	}
	var streamed WorkspaceExport
	if err := json.Unmarshal(streamBuf.Bytes(), &streamed); err != nil {
		t.Fatalf("unmarshal streamed export: %v", err)
	}
	if len(streamed.CommentReactions) != 1 || len(streamed.PageMetaRevisions) != 4 {
		t.Fatalf("streamed export mismatch: rx=%d pmr=%d", len(streamed.CommentReactions), len(streamed.PageMetaRevisions))
	}

	newPageID := ids.New()
	impRes, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID: wsDst.ID,
		ActorID:     owner.ID,
		Export:      &snap,
		PageIDMap:   map[string]string{pg.ID: newPageID},
		Now:         t1.Add(time.Minute),
	})
	if err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx: %v", err)
	}
	if impRes.ImportedCommentReactions != 1 || impRes.ImportedPageMetaRevisions != 4 {
		t.Fatalf("unexpected import counts: %+v", impRes)
	}
	impMeta, err := st.ListPageMetaRevisions(ctx, newPageID)
	if err != nil || len(impMeta) != 4 {
		t.Fatalf("imported meta revisions mismatch: len=%d err=%v", len(impMeta), err)
	}
	impRx, err := st.ListCommentReactionsByPage(ctx, newPageID)
	if err != nil || len(impRx) != 1 {
		t.Fatalf("imported reactions mismatch: len=%d err=%v", len(impRx), err)
	}

	// MovePageToWorkspace re-keys comment_reaction and page_meta_revision workspace_id atomically.
	if _, err := st.MovePageToWorkspace(ctx, wsSrc.ID, wsDst.ID, pg.ID, owner.ID, t1.Add(2*time.Minute)); err != nil {
		t.Fatalf("MovePageToWorkspace: %v", err)
	}
	movedRevs, err := st.ListPageMetaRevisions(ctx, pg.ID)
	if err != nil || len(movedRevs) != 4 || movedRevs[0].WorkspaceID != wsDst.ID {
		t.Fatalf("expected moved page_meta_revision in wsDst, got %+v err=%v", movedRevs, err)
	}
	movedRx, err := st.ListCommentReactionsByPage(ctx, pg.ID)
	if err != nil || len(movedRx[th.Comments[0].ID]) != 1 || movedRx[th.Comments[0].ID][0].WorkspaceID != wsDst.ID {
		t.Fatalf("expected moved comment_reaction in wsDst, got %+v err=%v", movedRx, err)
	}
}

func TestAuditFilteredCursorAndFacets(t *testing.T) {
	ctx := context.Background()
	st := openCollabTestStore(t)

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "auditf@local.metis", "hash", "Audit Alice")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	bob, err := st.CreateUser(ctx, "auditbob@local.metis", "hash", "Audit Bob", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}

	base := time.Date(2026, 6, 1, 10, 0, 0, 0, time.UTC)
	inputs := []AuditEventInput{
		{WorkspaceID: ws.ID, ActorID: owner.ID, Action: "page.create", TargetType: "page", TargetID: "p1", Outcome: "allow", CreatedAt: base},
		{WorkspaceID: ws.ID, ActorID: bob.ID, Action: "page.edit", TargetType: "page", TargetID: "p1", Outcome: "allow", CreatedAt: base.Add(time.Second)},
		{WorkspaceID: ws.ID, ActorID: bob.ID, Action: "page.edit", TargetType: "page", TargetID: "p2", Outcome: "deny", CreatedAt: base.Add(2 * time.Second)},
		{WorkspaceID: ws.ID, ActorID: owner.ID, Action: "share.create", TargetType: "share_link", TargetID: "s1", Outcome: "allow", CreatedAt: base.Add(3 * time.Second)},
		{WorkspaceID: ws.ID, ActorID: bob.ID, Action: "page.edit", TargetType: "page", TargetID: "p3", Outcome: "allow", CreatedAt: base.Add(3 * time.Second)},
	}
	for _, in := range inputs {
		if _, err := st.AppendAuditEvent(ctx, nil, in); err != nil {
			t.Fatalf("AppendAuditEvent: %v", err)
		}
	}

	// Cursor pagination across all 5 events (limit 2 -> 2, 2, 1).
	var seen []string
	cursor := ""
	for pageNum := 0; pageNum < 5; pageNum++ {
		res, err := st.ListAuditEventsFiltered(ctx, AuditFilter{
			WorkspaceID: ws.ID,
			Cursor:      cursor,
			Limit:       2,
		})
		if err != nil {
			t.Fatalf("ListAuditEventsFiltered page %d: %v", pageNum, err)
		}
		for _, it := range res.Items {
			seen = append(seen, it.ID)
		}
		if !res.HasMore {
			break
		}
		if res.NextCursor == "" {
			t.Fatal("expected non-empty NextCursor when HasMore is true")
		}
		cursor = res.NextCursor
	}
	if len(seen) != 5 {
		t.Fatalf("expected 5 total events across cursor pages, got %d", len(seen))
	}
	uniq := make(map[string]bool)
	for _, id := range seen {
		if uniq[id] {
			t.Fatalf("duplicate event ID %s across cursor pages", id)
		}
		uniq[id] = true
	}

	// Filtered query: action + actor + outcome + since/until.
	filtered, err := st.ListAuditEventsFiltered(ctx, AuditFilter{
		WorkspaceID: ws.ID,
		Action:      "page.edit",
		ActorID:     bob.ID,
		Outcome:     "allow",
		Since:       formatTime(base.Add(time.Second)),
		Until:       formatTime(base.Add(3 * time.Second)),
	})
	if err != nil {
		t.Fatalf("ListAuditEventsFiltered(filtered): %v", err)
	}
	if len(filtered.Items) != 2 || filtered.HasMore {
		t.Fatalf("expected 2 filtered items, got %d (hasMore=%v)", len(filtered.Items), filtered.HasMore)
	}

	// Facets.
	facets, err := st.ListWorkspaceAuditFacets(ctx, ws.ID)
	if err != nil {
		t.Fatalf("ListWorkspaceAuditFacets: %v", err)
	}
	if len(facets.Actions) != 3 || len(facets.Actors) != 2 {
		t.Fatalf("unexpected facets: %+v", facets)
	}
}

func TestRemoteOutboxEnqueueCoalesceClaimRetryConflictAndDiscard(t *testing.T) {
	ctx := context.Background()
	st := openCollabTestStore(t)

	owner, _, err := st.EnsureStandaloneOwner(ctx, "outbox@local.metis", "hash", "Outbox Owner")
	if err != nil {
		t.Fatalf("EnsureStandaloneOwner: %v", err)
	}
	otherUser, err := st.CreateUser(ctx, "other-outbox@local.metis", "hash", "Other", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	conn, err := st.CreateRemoteConnection(ctx, RemoteConnection{
		UserID:    owner.ID,
		Name:      "Prod",
		ServerURL: "https://notes.example.com",
	})
	if err != nil {
		t.Fatalf("CreateRemoteConnection: %v", err)
	}

	now := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)

	// 1. Enqueue two consecutive update_text batches on page-1 -> coalesced into 1 row.
	b1 := `{"base_version":4,"ops":[{"op_id":"op1","kind":"update_text","block_id":"blk-1","block_version":7,"field":"text","spans":[{"t":"text","v":"Hel"}]}]}`
	item1, err := st.EnqueueRemoteOutbox(ctx, EnqueueOutboxInput{
		UserID: owner.ID, ConnID: conn.ID, BatchID: "batch-1",
		PageID: "page-1", PageTitle: "Spec", Method: "POST",
		Path: "/api/v1/workspaces/ws1/pages/page-1/ops", BaseVersion: 4, Body: b1, Now: now,
	})
	if err != nil {
		t.Fatalf("EnqueueRemoteOutbox(1): %v", err)
	}

	// Idempotent replay of exact same batch_id returns item1 without modifying it.
	item1Dup, err := st.EnqueueRemoteOutbox(ctx, EnqueueOutboxInput{
		UserID: owner.ID, ConnID: conn.ID, BatchID: "batch-1",
		PageID: "page-1", PageTitle: "Spec", Method: "POST",
		Path: "/api/v1/workspaces/ws1/pages/page-1/ops", BaseVersion: 4, Body: b1, Now: now,
	})
	if err != nil || item1Dup.DeviceSeq != item1.DeviceSeq {
		t.Fatalf("idempotent batch-1 mismatch: %+v err=%v", item1Dup, err)
	}

	b2 := `{"base_version":4,"ops":[{"op_id":"op2","kind":"update_text","block_id":"blk-1","block_version":8,"field":"text","spans":[{"t":"text","v":"Hello"}]},{"op_id":"op3","kind":"update_text","block_id":"blk-2","block_version":2,"field":"text","spans":[{"t":"text","v":"Second"}]}]}`
	coalesced, err := st.EnqueueRemoteOutbox(ctx, EnqueueOutboxInput{
		UserID: owner.ID, ConnID: conn.ID, BatchID: "batch-2",
		PageID: "page-1", PageTitle: "Spec v2", Method: "POST",
		Path: "/api/v1/workspaces/ws1/pages/page-1/ops", BaseVersion: 4, Body: b2, Now: now.Add(time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueRemoteOutbox(2): %v", err)
	}
	if coalesced.DeviceSeq != item1.DeviceSeq {
		t.Fatalf("expected coalescing into seq %d, got %d", item1.DeviceSeq, coalesced.DeviceSeq)
	}
	var parsedEnv struct {
		Ops []struct {
			BlockID      string `json:"block_id"`
			BlockVersion int64  `json:"block_version"`
			Spans        []struct {
				V string `json:"v"`
			} `json:"spans"`
		} `json:"ops"`
	}
	if err := json.Unmarshal([]byte(coalesced.Body), &parsedEnv); err != nil {
		t.Fatalf("unmarshal coalesced body: %v", err)
	}
	if len(parsedEnv.Ops) != 2 || parsedEnv.Ops[0].BlockVersion != 7 || parsedEnv.Ops[0].Spans[0].V != "Hello" || parsedEnv.Ops[1].BlockID != "blk-2" {
		t.Fatalf("unexpected coalesced ops: %+v", parsedEnv.Ops)
	}

	// 2. Structural op on page-1 must NOT coalesce; non-ops request on page-2 must NOT coalesce.
	b3 := `{"base_version":4,"ops":[{"op_id":"op4","kind":"insert_block","block_id":"blk-3","type":"paragraph","props":{}}]}`
	itemStruct, err := st.EnqueueRemoteOutbox(ctx, EnqueueOutboxInput{
		UserID: owner.ID, ConnID: conn.ID, BatchID: "batch-3",
		PageID: "page-1", PageTitle: "Spec v2", Method: "POST",
		Path: "/api/v1/workspaces/ws1/pages/page-1/ops", BaseVersion: 4, Body: b3, Now: now.Add(2 * time.Second),
	})
	if err != nil || itemStruct.DeviceSeq <= coalesced.DeviceSeq {
		t.Fatalf("expected structural op to insert new row: %+v err=%v", itemStruct, err)
	}

	itemPage2, err := st.EnqueueRemoteOutbox(ctx, EnqueueOutboxInput{
		UserID: owner.ID, ConnID: conn.ID, BatchID: "batch-4",
		PageID: "page-2", PageTitle: "Other", Method: "PATCH",
		Path: "/api/v1/workspaces/ws1/pages/page-2", BaseVersion: 1, Body: `{"title":"Other 2"}`, Now: now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("EnqueueRemoteOutbox(page-2): %v", err)
	}

	counts, err := st.CountRemoteOutboxStates(ctx, owner.ID, conn.ID)
	if err != nil || counts.Pending != 3 {
		t.Fatalf("unexpected counts: %+v err=%v", counts, err)
	}

	// 3. ClaimNextOutboxBatch claims FIFO page-1 first, then skips page-1 while 'sending' and claims page-2.
	dueConns, err := st.ListDueOutboxConns(ctx, now.Add(4*time.Second))
	if err != nil || len(dueConns) != 1 || dueConns[0] != conn.ID {
		t.Fatalf("ListDueOutboxConns = %v, %v", dueConns, err)
	}
	claimed1, err := st.ClaimNextOutboxBatch(ctx, conn.ID, now.Add(4*time.Second))
	if err != nil || claimed1.DeviceSeq != coalesced.DeviceSeq || claimed1.State != "sending" || claimed1.Attempts != 1 {
		t.Fatalf("ClaimNextOutboxBatch(1) = %+v, %v", claimed1, err)
	}
	claimed2, err := st.ClaimNextOutboxBatch(ctx, conn.ID, now.Add(4*time.Second))
	if err != nil || claimed2.DeviceSeq != itemPage2.DeviceSeq {
		t.Fatalf("expected ClaimNextOutboxBatch(2) to skip page-1 and claim page-2 (%d), got %+v err=%v", itemPage2.DeviceSeq, claimed2, err)
	}
	if _, err := st.ClaimNextOutboxBatch(ctx, conn.ID, now.Add(4*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when all pending pages are blocked, got %v", err)
	}

	// 4. Ack page-2 deletes it; retry page-1 respects nextRetryAt and transitions to 'dead' at maxAttempts=2.
	if err := st.MarkOutboxAcked(ctx, claimed2.DeviceSeq); err != nil {
		t.Fatalf("MarkOutboxAcked: %v", err)
	}
	retryAt := now.Add(30 * time.Second)
	if err := st.MarkOutboxRetry(ctx, claimed1.DeviceSeq, "503 unavailable", retryAt, 2); err != nil {
		t.Fatalf("MarkOutboxRetry(1): %v", err)
	}
	// Before retryAt, claimed1 is not due and itemStruct must not jump ahead of claimed1 on page-1.
	if _, err := st.ClaimNextOutboxBatch(ctx, conn.ID, now.Add(10*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound before retryAt, got %v", err)
	}
	claimed1Retry, err := st.ClaimNextOutboxBatch(ctx, conn.ID, retryAt.Add(time.Second))
	if err != nil || claimed1Retry.DeviceSeq != claimed1.DeviceSeq || claimed1Retry.Attempts != 2 {
		t.Fatalf("ClaimNextOutboxBatch(retry) = %+v, %v", claimed1Retry, err)
	}
	if err := st.MarkOutboxRetry(ctx, claimed1Retry.DeviceSeq, "503 still down", retryAt.Add(time.Minute), 2); err != nil {
		t.Fatalf("MarkOutboxRetry(dead): %v", err)
	}
	counts, _ = st.CountRemoteOutboxStates(ctx, owner.ID, conn.ID)
	if counts.Dead != 1 || counts.Pending != 1 {
		t.Fatalf("expected 1 dead and 1 pending, got %+v", counts)
	}

	// Reset dead item back to pending; wrong user rejected with ErrNotFound.
	if _, err := st.ResetOutboxItemForRetry(ctx, otherUser.ID, claimed1Retry.DeviceSeq, "", 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for wrong user reset, got %v", err)
	}
	resetItem, err := st.ResetOutboxItemForRetry(ctx, owner.ID, claimed1Retry.DeviceSeq, `{"base_version":5,"ops":[]}`, 5)
	if err != nil || resetItem.State != "pending" || resetItem.Attempts != 0 || resetItem.BaseVersion != 5 {
		t.Fatalf("ResetOutboxItemForRetry = %+v, %v", resetItem, err)
	}

	// Claim and mark conflict; verify page-1 structural item is blocked while conflict exists.
	claimedConf, err := st.ClaimNextOutboxBatch(ctx, conn.ID, retryAt.Add(2*time.Second))
	if err != nil {
		t.Fatalf("ClaimNextOutboxBatch(conf): %v", err)
	}
	if err := st.MarkOutboxConflict(ctx, claimedConf.DeviceSeq, "409 stale_page", `{"page_version":6}`); err != nil {
		t.Fatalf("MarkOutboxConflict: %v", err)
	}
	if _, err := st.ClaimNextOutboxBatch(ctx, conn.ID, retryAt.Add(3*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound while conflict blocks page-1, got %v", err)
	}

	// Discard conflict item (wrong user fails; owner succeeds), unblocking itemStruct.
	if err := st.DiscardOutboxItem(ctx, otherUser.ID, claimedConf.DeviceSeq); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for wrong user discard, got %v", err)
	}
	if err := st.DiscardOutboxItem(ctx, owner.ID, claimedConf.DeviceSeq); err != nil {
		t.Fatalf("DiscardOutboxItem: %v", err)
	}
	list, err := st.ListRemoteOutbox(ctx, owner.ID, conn.ID)
	if err != nil || len(list) != 1 || list[0].DeviceSeq != itemStruct.DeviceSeq {
		t.Fatalf("unexpected remaining outbox items: %+v err=%v", list, err)
	}
}
