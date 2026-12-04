package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestExportPageSubtreeSnapshotScopeAndLimits(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	owner, err := st.CreateUser(ctx, "subtree-owner@example.com", "h", "Owner", true)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspaceWithKind(ctx, "subtree-ws", "Subtree WS", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}

	root, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Book Root",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	child, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &root.ID,
		Title:        "Chapter 1",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	grandchild, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &child.ID,
		Title:        "Section 1.1",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	trashedChild, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &root.ID,
		Title:        "Deleted Child",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.DeletePageSoft(ctx, ws.ID, trashedChild.ID, owner.ID, now); err != nil {
		t.Fatal(err)
	}
	unrelated, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Unrelated Sibling",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	coll, collHost, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID:  ws.ID,
		ParentPageID: &child.ID,
		Name:         "Chapter DB",
		RowIDPrefix:  "CHP",
		CreatedBy:    owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	row, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Row One", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}

	for _, pgID := range []string{root.ID, child.ID, grandchild.ID, unrelated.ID} {
		pid := pgID
		if err := st.WithTx(ctx, func(tx *sql.Tx) error {
			_, berr := st.InsertBlockTx(ctx, tx, Block{
				ID:          ids.New(),
				WorkspaceID: ws.ID,
				PageID:      pid,
				OrderKey:    "V",
				Type:        "paragraph",
				Props:       `{"spans":[{"text":"Hello"}]}`,
				PlainText:   "Hello",
				Version:     1,
				CreatedBy:   owner.ID,
				UpdatedBy:   owner.ID,
				CreatedAt:   now,
				UpdatedAt:   now,
			})
			return berr
		}); err != nil {
			t.Fatal(err)
		}
	}

	// 1. Subtree export includes root + descendants + embedded collection + row, excludes unrelated & trashed.
	expFull, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     ws.ID,
		RootPageID:      root.ID,
		IncludeSubpages: true,
	})
	if err != nil {
		t.Fatalf("ExportPageSubtreeSnapshot(full): %v", err)
	}
	if len(expFull.Pages) == 0 || expFull.Pages[0].ID != root.ID {
		t.Fatalf("expected root page first in subtree export, got %+v", expFull.Pages)
	}
	gotPages := make(map[string]ExportPage, len(expFull.Pages))
	for _, p := range expFull.Pages {
		gotPages[p.ID] = p
	}
	for _, wantID := range []string{root.ID, child.ID, grandchild.ID, collHost.ID, row.Page.ID} {
		if _, ok := gotPages[wantID]; !ok {
			t.Fatalf("missing expected page %s in subtree export", wantID)
		}
	}
	for _, unwantID := range []string{unrelated.ID, trashedChild.ID} {
		if _, ok := gotPages[unwantID]; ok {
			t.Fatalf("unexpected page %s in subtree export", unwantID)
		}
	}
	if len(expFull.Collections) != 1 || expFull.Collections[0].ID != coll.ID {
		t.Fatalf("expected 1 collection %s, got %+v", coll.ID, expFull.Collections)
	}

	// 2. Single-page export excludes child/grandchild/collection-on-child.
	expSingle, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     ws.ID,
		RootPageID:      root.ID,
		IncludeSubpages: false,
	})
	if err != nil {
		t.Fatalf("ExportPageSubtreeSnapshot(single): %v", err)
	}
	if len(expSingle.Pages) != 1 || expSingle.Pages[0].ID != root.ID {
		t.Fatalf("expected only root page in single-page export, got %+v", expSingle.Pages)
	}
	if len(expSingle.Collections) != 0 {
		t.Fatalf("expected 0 child collections in single-page export, got %d", len(expSingle.Collections))
	}

	// 3. MaxPages cap triggers ErrExportTooLarge.
	if _, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     ws.ID,
		RootPageID:      root.ID,
		IncludeSubpages: true,
		MaxPages:        2,
	}); !errors.Is(err, ErrExportTooLarge) {
		t.Fatalf("expected ErrExportTooLarge for MaxPages=2, got %v", err)
	}

	// 4. Independent row export is rejected.
	if _, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID: ws.ID,
		RootPageID:  row.Page.ID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("expected ErrInvalidMove for row export, got %v", err)
	}
}

func TestImportWorkspaceSnapshotStripPrivacyNestingAndRepeatTrashSlugs(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	localOwner, privateWS, err := st.EnsureStandaloneOwner(ctx, "local@metis.local", "", "Local Owner")
	if err != nil {
		t.Fatal(err)
	}
	targetOwner, err := st.CreateUser(ctx, "host-owner@example.com", "h", "Host Owner", true)
	if err != nil {
		t.Fatal(err)
	}
	sharedWS, err := st.CreateWorkspaceWithKind(ctx, "shared-target", "Shared Target", targetOwner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}

	localPg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: privateWS.ID,
		Title:       "Repeated Note",
		CreatedBy:   localOwner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, uerr := tx.ExecContext(ctx, `UPDATE page SET edit_protected = 1 WHERE workspace_id = ? AND id = ?;`, privateWS.ID, localPg.ID)
		return uerr
	}); err != nil {
		t.Fatal(err)
	}
	childPg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID:  privateWS.ID,
		ParentPageID: &localPg.ID,
		Title:        "Child Note",
		CreatedBy:    localOwner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	destAnchor, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: sharedWS.ID,
		Title:       "Anchor Parent",
		CreatedBy:   targetOwner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	exp, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     privateWS.ID,
		RootPageID:      localPg.ID,
		IncludeSubpages: true,
	})
	if err != nil {
		t.Fatal(err)
	}
	// Inject a stale page ACL to confirm StripPrivacy drops it.
	exp.PageACLs = append(exp.PageACLs, ExportPageACL{
		ID:     ids.New(),
		PageID: localPg.ID,
		UserID: targetOwner.ID,
		Role:   "view",
	})

	runImportUnderAnchor := func() string {
		res, ierr := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
			WorkspaceID:        sharedWS.ID,
			ActorID:            targetOwner.ID,
			TargetParentPageID: &destAnchor.ID,
			StripPrivacy:       true,
			Export:             &exp,
			PageIDMap: map[string]string{
				localPg.ID: ids.New(),
				childPg.ID: ids.New(),
			},
			Now: now,
		})
		if ierr != nil {
			t.Fatalf("ImportWorkspaceSnapshotTx: %v", ierr)
		}
		return res.FirstPageID
	}

	// Import, soft-delete to Trash, and re-import the exact same title/slug multiple times.
	firstID := runImportUnderAnchor()
	got, err := st.GetPageByID(ctx, sharedWS.ID, firstID)
	if err != nil {
		t.Fatal(err)
	}
	if got.ParentPageID == nil || *got.ParentPageID != destAnchor.ID {
		t.Fatalf("expected parent %s, got %+v", destAnchor.ID, got.ParentPageID)
	}
	if got.Restricted || got.OwnerMemberID != nil || got.EditProtected {
		t.Fatalf("expected StripPrivacy to clear restrictions/owner/edit_protected, got %+v", got)
	}
	if acls, err := st.ListPageACL(ctx, sharedWS.ID, firstID); err != nil || len(acls) != 0 {
		t.Fatalf("expected 0 page ACL grants after StripPrivacy, got %+v err=%v", acls, err)
	}

	if err := st.DeletePageSoft(ctx, sharedWS.ID, firstID, targetOwner.ID, now); err != nil {
		t.Fatal(err)
	}
	secondID := runImportUnderAnchor()
	if err := st.DeletePageSoft(ctx, sharedWS.ID, secondID, targetOwner.ID, now); err != nil {
		t.Fatal(err)
	}
	thirdID := runImportUnderAnchor()
	gotThird, err := st.GetPageByID(ctx, sharedWS.ID, thirdID)
	if err != nil {
		t.Fatalf("expected third import after two trashed copies of same name to succeed: %v", err)
	}
	if gotThird.Title != "Repeated Note" {
		t.Fatalf("unexpected title: %q", gotThird.Title)
	}

	// Max depth enforcement when TargetParentPageID is already at MaxPageDepth.
	deepParent := destAnchor
	for i := 1; i <= MaxPageDepth; i++ {
		if deepParent.Depth >= MaxPageDepth {
			break
		}
		deepParent, err = st.CreatePage(ctx, CreatePageInput{
			WorkspaceID:  sharedWS.ID,
			ParentPageID: &deepParent.ID,
			Title:        "Deep",
			CreatedBy:    targetOwner.ID,
		})
		if err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID:        sharedWS.ID,
		ActorID:            targetOwner.ID,
		TargetParentPageID: &deepParent.ID,
		StripPrivacy:       true,
		Export:             &exp,
		PageIDMap: map[string]string{
			localPg.ID: ids.New(),
			childPg.ID: ids.New(),
		},
		Now: now,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("expected ErrInvalidMove when nesting exceeds MaxPageDepth, got %v", err)
	}
}
