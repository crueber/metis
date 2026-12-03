package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func runUnit5BFullModelStoreSuite(t *testing.T, st *Store) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	now := time.Now().UTC().Truncate(time.Second)

	alice, err := st.CreateUser(ctx, "u5b-alice-"+ids.New()[:6]+"@example.com", "h", "Alice", true)
	if err != nil {
		t.Fatal(err)
	}
	bob, err := st.CreateUser(ctx, "u5b-bob-"+ids.New()[:6]+"@example.com", "h", "Bob", true)
	if err != nil {
		t.Fatal(err)
	}
	carol, err := st.CreateUser(ctx, "u5b-carol-"+ids.New()[:6]+"@example.com", "h", "Carol", true)
	if err != nil {
		t.Fatal(err)
	}
	dave, err := st.CreateUser(ctx, "u5b-dave-"+ids.New()[:6]+"@example.com", "h", "Dave", true)
	if err != nil {
		t.Fatal(err)
	}

	wsSrc, err := st.CreateWorkspaceWithKind(ctx, "u5b-src-"+ids.New()[:6], "Source WS", alice.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsSrc.ID, bob.ID, "member", alice.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsSrc.ID, carol.ID, "member", alice.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsSrc.ID, dave.ID, "member", alice.ID, now); err != nil {
		t.Fatal(err)
	}

	// Destination shared workspace has Bob (member) and Carol (member) and Dave (deactivated), NOT Alice.
	wsDst, err := st.CreateWorkspaceWithKind(ctx, "u5b-dst-"+ids.New()[:6], "Dest WS", bob.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsDst.ID, carol.ID, "member", bob.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, wsDst.ID, dave.ID, "member", bob.ID, now); err != nil {
		t.Fatal(err)
	}

	// 1. Seed pages: private owned by Alice, private owned by Bob, archived doc, restricted doc with ACLs, collection + views + rows + values + threads/comments.
	aliceMem, err := st.GetWorkspaceMembership(ctx, wsSrc.ID, alice.ID)
	if err != nil {
		t.Fatal(err)
	}
	bobMem, err := st.GetWorkspaceMembership(ctx, wsSrc.ID, bob.ID)
	if err != nil {
		t.Fatal(err)
	}

	alicePrivate, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:   wsSrc.ID,
		OwnerMemberID: &aliceMem.ID,
		Title:         "Alice Secret",
		CreatedBy:     alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	bobPrivate, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:   wsSrc.ID,
		OwnerMemberID: &bobMem.ID,
		Title:         "Bob Private",
		CreatedBy:     bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	restrictedPg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Restricted Spec",
		Restricted:  true,
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPageACL(ctx, wsSrc.ID, restrictedPg.ID, bob.ID, "full", alice.ID, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPageACL(ctx, wsSrc.ID, restrictedPg.ID, alice.ID, "full", alice.ID, now); err != nil {
		t.Fatal(err)
	}

	archivedPg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Archived Notes",
		CreatedBy:   bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE page SET archived_at = ? WHERE workspace_id = ? AND id = ?;`, formatTime(now), wsSrc.ID, archivedPg.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}

	coll, collHost, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: wsSrc.ID,
		Name:        "Sprint Tracker",
		RowIDPrefix: "SPR",
		CreatedBy:   bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	props, err := st.ListProperties(ctx, wsSrc.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID string
	for _, pr := range props {
		if pr.Type == "status" {
			statusPropID = pr.ID
			break
		}
	}
	row1, err := st.CreateCollectionRow(ctx, wsSrc.ID, coll.ID, "Ship Unit 5B", bob.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if statusPropID != "" {
		stText := "doing"
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			_, uerr := st.UpsertRowCellValueTx(ctx, tx, wsSrc.ID, row1.Page.ID, statusPropID, `"doing"`, &stText, nil, nil, 0, "", bob.ID, now)
			return uerr
		}); err != nil {
			t.Fatal(err)
		}
	}

	// Block on bobPrivate linking to restrictedPg, plus thread & comment.
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, berr := st.InsertBlockTx(ctx, tx, Block{
			ID:          blkID,
			WorkspaceID: wsSrc.ID,
			PageID:      bobPrivate.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"link","href":"/w/` + wsSrc.Slug + `/p/` + restrictedPg.ID + `","v":"Spec"}]}`,
			PlainText:   "Spec",
			Version:     1,
			CreatedBy:   bob.ID,
			UpdatedBy:   bob.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		if berr != nil {
			return berr
		}
		return st.ReplaceBlockPageLinksTx(ctx, tx, wsSrc.ID, bobPrivate.ID, blkID, []string{restrictedPg.ID})
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateThread(ctx, wsSrc.ID, bobPrivate.ID, &blkID, `{}`, `[{"t":"text","v":"Looks great"}]`, "Looks great", bob.ID, nil, now); err != nil {
		t.Fatal(err)
	}

	// 2. Verify ExportWorkspaceSnapshot & StreamWorkspaceExportJSON include full model & page_acls.
	snap, err := st.ExportWorkspaceSnapshot(ctx, wsSrc.ID)
	if err != nil {
		t.Fatalf("ExportWorkspaceSnapshot: %v", err)
	}
	if len(snap.PageACLs) < 2 || len(snap.Collections) < 2 || len(snap.Threads) != 1 {
		t.Fatalf("expected full export metadata, got acls=%d colls=%d threads=%d", len(snap.PageACLs), len(snap.Collections), len(snap.Threads))
	}
	var sawAliceOwner, sawArchived bool
	for _, ep := range snap.Pages {
		if ep.ID == alicePrivate.ID {
			if ep.OwnerUserID == nil || *ep.OwnerUserID != alice.ID {
				t.Fatalf("expected OwnerUserID=%s on alicePrivate, got %+v", alice.ID, ep.OwnerUserID)
			}
			sawAliceOwner = true
		}
		if ep.ID == archivedPg.ID && ep.ArchivedAt != nil {
			sawArchived = true
		}
	}
	if !sawAliceOwner || !sawArchived {
		t.Fatalf("export missing owner_user_id (%v) or archived_at (%v)", sawAliceOwner, sawArchived)
	}

	var streamBuf bytes.Buffer
	if _, _, err := st.StreamWorkspaceExportJSON(ctx, wsSrc.ID, &streamBuf, 5000); err != nil {
		t.Fatalf("StreamWorkspaceExportJSON: %v", err)
	}
	var streamed WorkspaceExport
	if err := json.Unmarshal(streamBuf.Bytes(), &streamed); err != nil {
		t.Fatalf("unmarshal streamed JSON: %v", err)
	}
	if len(streamed.PageACLs) != len(snap.PageACLs) || len(streamed.Pages) != len(snap.Pages) {
		t.Fatalf("streamed vs snapshot mismatch: streamed=%d/%d snap=%d/%d",
			len(streamed.Pages), len(streamed.PageACLs), len(snap.Pages), len(snap.PageACLs))
	}

	// 3. Test atomic ImportWorkspaceSnapshotTx rollback via BeforeCommit hook.
	pageIDMap := map[string]string{}
	collIDMap := map[string]string{}
	propIDMap := map[string]string{}
	viewIDMap := map[string]string{}
	blockIDMap := map[string]string{}
	for _, p := range snap.Pages {
		pageIDMap[p.ID] = ids.New()
	}
	for _, c := range snap.Collections {
		collIDMap[c.ID] = ids.New()
	}
	for _, pr := range snap.Properties {
		propIDMap[pr.ID] = ids.New()
	}
	for _, v := range snap.Views {
		viewIDMap[v.ID] = ids.New()
	}
	var prepBlocks []PreparedImportBlock
	for _, b := range snap.Blocks {
		nb := ids.New()
		blockIDMap[b.ID] = nb
		rw, _ := RewritePropsLinksAndIDs(b.Props, PropsRewriteMaps{
			SrcWorkspaceSlug: wsSrc.Slug,
			DstWorkspaceSlug: wsDst.Slug,
			PageIDMap:        pageIDMap,
			CollectionIDMap:  collIDMap,
			ViewIDMap:        viewIDMap,
		})
		prepBlocks = append(prepBlocks, PreparedImportBlock{
			SourceID:  b.ID,
			NewID:     nb,
			NewPageID: pageIDMap[b.PageID],
			Depth:     b.Depth,
			OrderKey:  b.OrderKey,
			Type:      b.Type,
			Props:     rw,
			PlainText: b.PlainText,
			Version:   b.Version,
			CreatedBy: b.CreatedBy,
			CreatedAt: b.CreatedAt,
			UpdatedAt: b.UpdatedAt,
			PageLinks: []string{pageIDMap[restrictedPg.ID]},
		})
	}

	var initialDstPages int
	if err := st.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM page WHERE workspace_id = ?;`, wsDst.ID).Scan(&initialDstPages); err != nil {
		t.Fatal(err)
	}

	sentinelErr := errors.New("simulated mid-import failure")
	_, err = st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID:     wsDst.ID,
		ActorID:         bob.ID,
		Export:          &snap,
		PageIDMap:       pageIDMap,
		CollectionIDMap: collIDMap,
		PropertyIDMap:   propIDMap,
		ViewIDMap:       viewIDMap,
		BlockIDMap:      blockIDMap,
		Blocks:          prepBlocks,
		Now:             now,
		BeforeCommit:    func() error { return sentinelErr },
	})
	if !errors.Is(err, sentinelErr) {
		t.Fatalf("expected sentinelErr, got %v", err)
	}
	var dstPageCount int
	if err := st.Writer().QueryRowContext(ctx, `SELECT COUNT(*) FROM page WHERE workspace_id = ?;`, wsDst.ID).Scan(&dstPageCount); err != nil {
		t.Fatal(err)
	}
	if dstPageCount != initialDstPages {
		t.Fatalf("expected %d pages in wsDst after rolled-back import, got %d", initialDstPages, dstPageCount)
	}

	// 4. Commit full-model import into wsDst & verify privacy, ACL warnings, backlinks, collections, rows, archived state.
	impRes, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID:     wsDst.ID,
		ActorID:         bob.ID,
		Export:          &snap,
		PageIDMap:       pageIDMap,
		CollectionIDMap: collIDMap,
		PropertyIDMap:   propIDMap,
		ViewIDMap:       viewIDMap,
		BlockIDMap:      blockIDMap,
		Blocks:          prepBlocks,
		Now:             now,
	})
	if err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx: %v", err)
	}
	wantNonRow := 0
	for _, p := range snap.Pages {
		if p.Kind != "row" {
			wantNonRow++
		}
	}
	if impRes.ImportedPages != wantNonRow || impRes.ImportedRows != 1 || impRes.ImportedCollections != len(snap.Collections) || impRes.ImportedThreads != 1 || impRes.ImportedACLs != 1 {
		t.Fatalf("unexpected import result: %+v (want nonRow=%d colls=%d)", impRes, wantNonRow, len(snap.Collections))
	}
	// Warnings must record Alice's unmapped private owner AND Alice's dropped page_acl grant.
	var sawOwnerWarn, sawACLWarn bool
	for _, w := range impRes.Warnings {
		if w.Code == "private_owner_unmapped" && w.UserID == alice.ID {
			sawOwnerWarn = true
		}
		if w.Code == "page_acl_user_unmapped" && w.UserID == alice.ID {
			sawACLWarn = true
		}
	}
	if !sawOwnerWarn || !sawACLWarn {
		t.Fatalf("expected both private_owner_unmapped and page_acl_user_unmapped warnings for Alice, got %+v", impRes.Warnings)
	}

	gotAliceImp, err := st.GetPageByID(ctx, wsDst.ID, pageIDMap[alicePrivate.ID])
	if err != nil || !gotAliceImp.Restricted || gotAliceImp.OwnerMemberID != nil || gotAliceImp.GeneralRole != nil {
		t.Fatalf("unmapped private page MUST stay locked down restricted=true, got %+v err=%v", gotAliceImp, err)
	}
	gotBobImp, err := st.GetPageByID(ctx, wsDst.ID, pageIDMap[bobPrivate.ID])
	if err != nil || gotBobImp.OwnerMemberID == nil {
		t.Fatalf("expected Bob's private owner remapped in wsDst, got %+v err=%v", gotBobImp, err)
	}
	gotArchivedImp, err := st.GetPageByID(ctx, wsDst.ID, pageIDMap[archivedPg.ID])
	if err != nil || gotArchivedImp.ArchivedAt == nil {
		t.Fatalf("expected archived_at preserved on imported page, got %+v err=%v", gotArchivedImp, err)
	}
	gotCollHost, err := st.GetPageByID(ctx, wsDst.ID, pageIDMap[collHost.ID])
	if err != nil || gotCollHost.Kind != "collection" {
		t.Fatalf("expected collection host kind preserved, got %+v err=%v", gotCollHost, err)
	}
	backlinks, err := st.ListBacklinks(ctx, wsDst.ID, pageIDMap[restrictedPg.ID])
	if err != nil || len(backlinks) != 1 || backlinks[0].SourcePageID != pageIDMap[bobPrivate.ID] {
		t.Fatalf("expected remapped backlink in wsDst, got %+v err=%v", backlinks, err)
	}

	// 5. MovePageToWorkspace: link rewrite, publish alias + creator transfer, watch pruning.
	// Deactivate Dave in app_user to test deactivated watcher pruning.
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := tx.ExecContext(ctx, `UPDATE app_user SET deactivated_at = ? WHERE id = ?;`, formatTime(now), dave.ID)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	moveRoot, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Move Published Root",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPageACL(ctx, wsSrc.ID, moveRoot.ID, bob.ID, "full", alice.ID, now); err != nil {
		t.Fatal(err)
	}
	moveChild, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  wsSrc.ID,
		ParentPageID: &moveRoot.ID,
		Title:        "Move Child Target",
		CreatedBy:    bob.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	unmovedPage, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: wsSrc.ID,
		Title:       "Unmoved Source Page",
		CreatedBy:   alice.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Colliding publish link in wsDst + publish link created by Alice on moveRoot in wsSrc.
	pubSlug := "unit5bpub123"
	dstCollidingPage := pageIDMap[bobPrivate.ID]
	if _, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsDst.ID,
		PageID:      &dstCollidingPage,
		Kind:        "publish",
		Slug:        pubSlug,
		Role:        "view",
		CreatedBy:   bob.ID,
		Now:         now,
	}); err != nil {
		t.Fatal(err)
	}
	movedPubLink, err := st.CreateShareLink(ctx, CreateShareLinkInput{
		WorkspaceID: wsSrc.ID,
		PageID:      &moveRoot.ID,
		Kind:        "publish",
		Slug:        pubSlug,
		Role:        "view",
		CreatedBy:   alice.ID, // Alice is NOT a member of wsDst!
		Now:         now,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Block on moveRoot linking to moveChild AND unmovedPage + plugin link.
	mvBlkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, berr := st.InsertBlockTx(ctx, tx, Block{
			ID:          mvBlkID,
			WorkspaceID: wsSrc.ID,
			PageID:      moveRoot.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"link","href":"/w/` + wsSrc.Slug + `/p/` + moveChild.ID + `","v":"Child"},{"t":"link","href":"/w/` + wsSrc.Slug + `/p/` + unmovedPage.ID + `","v":"SrcOnly"}]}`,
			PlainText:   "Child SrcOnly",
			Version:     1,
			CreatedBy:   bob.ID,
			UpdatedBy:   bob.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); berr != nil {
			return berr
		}
		return st.ReplaceBlockPageLinksTx(ctx, tx, wsSrc.ID, moveRoot.ID, mvBlkID, []string{moveChild.ID, unmovedPage.ID})
	}); err != nil {
		t.Fatal(err)
	}

	// Watchers on moveRoot: alice (not in dst), bob (authorized in dst), carol (in dst, but restricted/denied below), dave (deactivated).
	for _, uid := range []string{alice.ID, bob.ID, carol.ID, dave.ID} {
		if err := st.WatchPage(ctx, wsSrc.ID, moveRoot.ID, uid, now); err != nil {
			t.Fatal(err)
		}
	}
	// Make moveRoot restricted with full for Bob and none for Carol (so Carol has membership in dst but NO canView).
	restrictTrue := true
	if _, err := st.UpdatePageShareSettings(ctx, wsSrc.ID, moveRoot.ID, nil, false, &restrictTrue, nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPageACL(ctx, wsSrc.ID, moveRoot.ID, carol.ID, "none", alice.ID, now); err != nil {
		t.Fatal(err)
	}

	moved, err := st.MovePageToWorkspace(ctx, wsSrc.ID, wsDst.ID, moveRoot.ID, bob.ID, now)
	if err != nil {
		t.Fatalf("MovePageToWorkspace: %v", err)
	}
	if moved.WorkspaceID != wsDst.ID {
		t.Fatalf("expected moved page in wsDst, got %s", moved.WorkspaceID)
	}

	// Verify link rewriting on moved block (moveChild -> wsDst.Slug, unmovedPage -> stays wsSrc.Slug).
	mvBlocks, err := st.ListLiveBlocksByPage(ctx, moveRoot.ID)
	if err != nil || len(mvBlocks) != 1 {
		t.Fatalf("moved blocks = %d err=%v", len(mvBlocks), err)
	}
	wantChildHref := "/w/" + wsDst.Slug + "/p/" + moveChild.ID
	wantUnmovedHref := "/w/" + wsSrc.Slug + "/p/" + unmovedPage.ID
	if !strings.Contains(mvBlocks[0].Props, wantChildHref) || !strings.Contains(mvBlocks[0].Props, wantUnmovedHref) {
		t.Fatalf("moved block links mismatch: got %s (want %s and %s)", mvBlocks[0].Props, wantChildHref, wantUnmovedHref)
	}

	// Verify intra-subtree backlink preserved in wsDst and cross-boundary link severed.
	dstBacklinks, err := st.ListBacklinks(ctx, wsDst.ID, moveChild.ID)
	if err != nil || len(dstBacklinks) != 1 || dstBacklinks[0].SourcePageID != moveRoot.ID {
		t.Fatalf("expected intra-subtree backlink in wsDst, got %+v err=%v", dstBacklinks, err)
	}
	srcBacklinks, err := st.ListBacklinks(ctx, wsSrc.ID, unmovedPage.ID)
	if err != nil || len(srcBacklinks) != 0 {
		t.Fatalf("expected severed cross-boundary backlink in wsSrc, got %+v err=%v", srcBacklinks, err)
	}

	// Verify share_link ownership transferred from non-member Alice to mover Bob, slug disambiguated, and alias resolves.
	gotSL, err := st.GetShareLinkByID(ctx, wsDst.ID, movedPubLink.ID)
	if err != nil {
		t.Fatalf("GetShareLinkByID: %v", err)
	}
	if gotSL.CreatedBy != bob.ID {
		t.Fatalf("expected share_link.created_by transferred to %s, got %s", bob.ID, gotSL.CreatedBy)
	}
	if gotSL.Slug == pubSlug {
		t.Fatalf("expected colliding publish slug disambiguated, still %q", gotSL.Slug)
	}
	aliasRes, err := st.GetPublishedPageAliasByWorkspaceAndSlug(ctx, wsSrc.Slug, pubSlug, now)
	if err != nil {
		t.Fatalf("GetPublishedPageAliasByWorkspaceAndSlug: %v", err)
	}
	if aliasRes.NewWorkspaceSlug != wsDst.Slug || aliasRes.Link.Slug != gotSL.Slug || aliasRes.Page.ID != moveRoot.ID {
		t.Fatalf("unexpected publish alias resolution: %+v (want ws=%s slug=%s)", aliasRes, wsDst.Slug, gotSL.Slug)
	}

	// Verify page_watch: only Bob survives!
	watchers, err := st.ListPageWatchers(ctx, wsDst.ID, moveRoot.ID)
	if err != nil {
		t.Fatalf("ListPageWatchers: %v", err)
	}
	if len(watchers) != 1 || watchers[0] != bob.ID {
		t.Fatalf("expected only bob [%s] watching moved page, got %v", bob.ID, watchers)
	}
}

func TestUnit5BSQLiteStoreFullModelAndMoveIntegrity(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := Open(ctx, tmp, filepath.Join(tmp, "u5b.db"), Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()
	runUnit5BFullModelStoreSuite(t, st)
}

func TestUnit5BPGStoreFullModelAndMoveIntegrity(t *testing.T) {
	st, cleanup := openIsolatedPGStore(t)
	defer cleanup()
	runUnit5BFullModelStoreSuite(t, st)
}
