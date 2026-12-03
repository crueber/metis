package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"
)

func TestUnit5ADuplicatePaginationPeersWatchesAndCollectionETagState(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := Open(ctx, tmp, filepath.Join(tmp, "unit5a.db"), Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	now := time.Now().UTC()
	owner, err := st.CreateUser(ctx, "u5a-owner@example.com", "h", "Owner", true)
	if err != nil {
		t.Fatal(err)
	}
	peer, err := st.CreateUser(ctx, "u5a-peer@example.com", "h", "Peer", false)
	if err != nil {
		t.Fatal(err)
	}
	outsider, err := st.CreateUser(ctx, "u5a-out@example.com", "h", "Outsider", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspaceWithKind(ctx, "u5a-ws", "Unit5A WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertWorkspaceMembership(ctx, ws.ID, peer.ID, "member", owner.ID, now); err != nil {
		t.Fatal(err)
	}
	otherWS, err := st.CreateWorkspaceWithKind(ctx, "u5a-other", "Other WS", outsider.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}

	// Shared peers directory excludes non-members like outsider.
	peers, err := st.ListSharedWorkspacePeers(ctx, owner.ID, 50)
	if err != nil {
		t.Fatal(err)
	}
	var sawPeer, sawOutsider bool
	for _, u := range peers {
		if u.ID == peer.ID {
			sawPeer = true
		}
		if u.ID == outsider.ID {
			sawOutsider = true
		}
	}
	if !sawPeer || sawOutsider {
		t.Fatalf("ListSharedWorkspacePeers unexpected: sawPeer=%v sawOutsider=%v (%+v)", sawPeer, sawOutsider, peers)
	}

	// Create pages: visible parent + restricted child + visible child.
	docParent, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Parent Doc",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, berr := st.InsertBlockTx(ctx, tx, Block{
			ID: "blk-dup-1", WorkspaceID: ws.ID, PageID: docParent.ID,
			Type: "paragraph", Props: `{"text":"hello"}`, OrderKey: "a0",
			Version: 1, CreatedBy: owner.ID, UpdatedBy: owner.ID, CreatedAt: now, UpdatedAt: now,
		})
		return berr
	}); err != nil {
		t.Fatal(err)
	}
	restrictedChild, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &docParent.ID,
		Title:        "Secret Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	isRestricted := true
	if _, err := st.UpdatePageShareSettings(ctx, ws.ID, restrictedChild.ID, nil, false, &isRestricted, nil, now); err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpsertPageACL(ctx, ws.ID, restrictedChild.ID, owner.ID, "full", owner.ID, now); err != nil {
		t.Fatal(err)
	}
	visibleChild, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &docParent.ID,
		Title:        "Public Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Child & workspace pagination with ACL filtering before limit/offset.
	canViewNonSecret := func(p Page) bool {
		return p.ID != restrictedChild.ID
	}
	childWin, err := st.ListSidebarChildPagesACL(ctx, ws.ID, peer.ID, &docParent.ID, "", 1, 0, canViewNonSecret)
	if err != nil {
		t.Fatal(err)
	}
	if len(childWin.Pages) != 1 || childWin.Pages[0].ID != visibleChild.ID || childWin.HasMore {
		t.Fatalf("unexpected ACL-filtered child window: %+v", childWin)
	}

	// Non-member sees empty paginated result.
	nonMemberWin, err := st.ListWorkspacePagesPaginated(ctx, ws.ID, outsider.ID, "", 10, 0, true, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(nonMemberWin.Pages) != 0 || nonMemberWin.HasMore {
		t.Fatalf("expected empty non-member window, got %+v", nonMemberWin)
	}

	// Workspace paginated window with ACL filtering + HasMore.
	wsWin, err := st.ListWorkspacePagesPaginated(ctx, ws.ID, peer.ID, "doc", 1, 0, true, canViewNonSecret)
	if err != nil {
		t.Fatal(err)
	}
	if len(wsWin.Pages) != 1 || !wsWin.HasMore || wsWin.NextOffset != 1 {
		t.Fatalf("unexpected workspace paginated window: %+v", wsWin)
	}

	// Watch cleanup helpers.
	if err := st.WatchPage(ctx, ws.ID, docParent.ID, peer.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.WatchPage(ctx, ws.ID, visibleChild.ID, peer.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePageWatches(ctx, ws.ID, docParent.ID, []string{peer.ID}); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteUserWorkspaceWatches(ctx, ws.ID, peer.ID); err != nil {
		t.Fatal(err)
	}
	watchers, err := st.ListPageWatchers(ctx, ws.ID, visibleChild.ID)
	if err != nil || len(watchers) != 0 {
		t.Fatalf("expected watches pruned, got %+v err=%v", watchers, err)
	}

	// ValidateMovePageToWorkspace rejects peer trying to move docParent with restrictedChild descendant into peer's own workspace.
	if _, err := st.UpsertWorkspaceMembership(ctx, otherWS.ID, peer.ID, "member", outsider.ID, now); err != nil {
		t.Fatal(err)
	}
	if err := st.ValidateMovePageToWorkspace(ctx, ws.ID, otherWS.ID, docParent.ID, peer.ID); !errors.Is(err, ErrForbidden) {
		t.Fatalf("expected ErrForbidden on restricted descendant move check, got %v", err)
	}

	// DuplicatePage on doc copies blocks & ACLs.
	dupDoc, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:        ws.ID,
		SourcePageID:       docParent.ID,
		Title:              "Parent Copy",
		Restricted:         true,
		CopyACLFromPageIDs: []string{restrictedChild.ID},
		ActorID:            owner.ID,
		Now:                now,
	})
	if err != nil {
		t.Fatalf("DuplicatePage doc: %v", err)
	}
	if dupDoc.Title != "Parent Copy" || !dupDoc.Restricted {
		t.Fatalf("unexpected dupDoc: %+v", dupDoc)
	}

	// Collection creation, GetCollectionETagState change detection, DuplicatePage collection, and row rejection.
	coll, hostPg, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID, Name: "Tracker", RowIDPrefix: "TRK", CreatedBy: owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateView(ctx, ws.ID, coll.ID, "Board", "board", owner.ID); err != nil {
		t.Fatal(err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusPropID string
	for _, pr := range props {
		if pr.Type == "status" || pr.Type == "text" {
			statusPropID = pr.ID
			break
		}
	}
	row1, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Visible Row", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	rowHidden, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Hidden Row", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	if statusPropID != "" {
		s := "doing"
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			_, uerr := st.UpsertRowCellValueTx(ctx, tx, ws.ID, row1.Page.ID, statusPropID, `"doing"`, &s, nil, nil, 0, "", owner.ID, now)
			return uerr
		}); err != nil {
			t.Fatal(err)
		}
	}

	etag1, err := st.GetCollectionETagState(ctx, ws.ID, coll.ID)
	if err != nil || etag1 == "" {
		t.Fatalf("GetCollectionETagState: %q err=%v", etag1, err)
	}
	if _, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Row Three", owner.ID, nil, now.Add(time.Second)); err != nil {
		t.Fatal(err)
	}
	etag2, err := st.GetCollectionETagState(ctx, ws.ID, coll.ID)
	if err != nil || etag2 == "" || etag2 == etag1 {
		t.Fatalf("expected ETag state to change after row add: before=%q after=%q err=%v", etag1, etag2, err)
	}

	dupCollPage, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  ws.ID,
		SourcePageID: hostPg.ID,
		Title:        "Tracker Copy",
		ActorID:      owner.ID,
		Now:          now,
		CanViewRow: func(p Page) bool {
			return p.ID != rowHidden.Page.ID
		},
	})
	if err != nil {
		t.Fatalf("DuplicatePage collection: %v", err)
	}
	dupColl, err := st.GetCollectionByPageID(ctx, ws.ID, dupCollPage.ID)
	if err != nil || dupCollPage.Kind != "collection" || dupColl.ID == coll.ID {
		t.Fatalf("expected duplicated collection page + new collection row, got page=%+v coll=%+v err=%v", dupCollPage, dupColl, err)
	}

	if _, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  ws.ID,
		SourcePageID: row1.Page.ID,
		ActorID:      owner.ID,
		Now:          now,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("expected ErrInvalidMove duplicating row page, got %v", err)
	}
}
