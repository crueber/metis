package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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

func TestExportAndImportLargeSubtreePerformanceAndIntegrity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Now().UTC().Truncate(time.Second)
	owner, err := st.CreateUser(ctx, "large-xfer@example.com", "h", "Large Xfer", true)
	if err != nil {
		t.Fatal(err)
	}
	srcWS, err := st.CreateWorkspaceWithKind(ctx, "large-src", "Large Src", owner.ID, "private")
	if err != nil {
		t.Fatal(err)
	}
	dstWS, err := st.CreateWorkspaceWithKind(ctx, "large-dst", "Large Dst", owner.ID, "shared")
	if err != nil {
		t.Fatal(err)
	}
	existingDst, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: dstWS.ID,
		Title:       "Existing Destination Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	// Seed 600-page subtree (1 root + 25 sections + 574 leaves = 600 pages > 500 chunk boundary)
	// and 6 blocks per page = 3,600 blocks total.
	const totalPages = 600
	const blocksPerPage = 6
	const sectionCount = 25

	rootPg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "Atlas Root PhoenixAnchorToken",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	sectionIDs := make([]string, 0, sectionCount)
	allPageIDs := make([]string, 0, totalPages)
	allPageIDs = append(allPageIDs, rootPg.ID)

	for i := 0; i < sectionCount; i++ {
		sec, serr := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID:  srcWS.ID,
			ParentPageID: &rootPg.ID,
			Title:        fmt.Sprintf("Section %02d", i+1),
			CreatedBy:    owner.ID,
		})
		if serr != nil {
			t.Fatal(serr)
		}
		sectionIDs = append(sectionIDs, sec.ID)
		allPageIDs = append(allPageIDs, sec.ID)
	}

	leafCount := totalPages - 1 - sectionCount
	var deepLeafID string
	for i := 0; i < leafCount; i++ {
		parentID := sectionIDs[i%sectionCount]
		title := "Shared Topic Note"
		if i == leafCount-1 {
			title = "Final Leaf DeepLeafNebulaToken"
		}
		leaf, lerr := st.CreatePage(ctx, CreatePageInput{
			WorkspaceID:  srcWS.ID,
			ParentPageID: &parentID,
			Title:        title,
			CreatedBy:    owner.ID,
		})
		if lerr != nil {
			t.Fatal(lerr)
		}
		allPageIDs = append(allPageIDs, leaf.ID)
		deepLeafID = leaf.ID
	}

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		for pIdx, pid := range allPageIDs {
			orderKey := ""
			for bIdx := 0; bIdx < blocksPerPage; bIdx++ {
				orderKey = keyBetween(orderKey, "")
				txt := fmt.Sprintf("Body paragraph %d-%d", pIdx, bIdx)
				if pid == deepLeafID && bIdx == blocksPerPage-1 {
					txt = "Unique tail marker DeepBodyQuartzToken"
				}
				if _, berr := st.InsertBlockTx(ctx, tx, Block{
					ID:          ids.New(),
					WorkspaceID: srcWS.ID,
					PageID:      pid,
					OrderKey:    orderKey,
					Type:        "paragraph",
					Props:       `{"spans":[{"text":"` + txt + `"}]}`,
					PlainText:   txt,
					Version:     1,
					CreatedBy:   owner.ID,
					UpdatedBy:   owner.ID,
					CreatedAt:   now,
					UpdatedAt:   now,
				}); berr != nil {
					return berr
				}
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	expStart := time.Now()
	exp, err := st.ExportPageSubtreeSnapshot(ctx, ExportPageSubtreeInput{
		WorkspaceID:     srcWS.ID,
		RootPageID:      rootPg.ID,
		IncludeSubpages: true,
		MaxPages:        5000,
	})
	if err != nil {
		t.Fatalf("ExportPageSubtreeSnapshot: %v", err)
	}
	expDur := time.Since(expStart)
	if len(exp.Pages) != totalPages {
		t.Fatalf("expected %d exported pages, got %d", totalPages, len(exp.Pages))
	}
	if len(exp.Blocks) != totalPages*blocksPerPage {
		t.Fatalf("expected %d exported blocks, got %d", totalPages*blocksPerPage, len(exp.Blocks))
	}

	pageIDMap := make(map[string]string, len(exp.Pages))
	for _, p := range exp.Pages {
		pageIDMap[p.ID] = ids.New()
	}
	prepBlocks := make([]PreparedImportBlock, 0, len(exp.Blocks))
	for _, b := range exp.Blocks {
		newPID := pageIDMap[b.PageID]
		var links []string
		if b.PageID == deepLeafID && b.OrderKey == "V" {
			links = []string{pageIDMap[rootPg.ID], existingDst.ID}
		}
		prepBlocks = append(prepBlocks, PreparedImportBlock{
			SourceID:  b.ID,
			NewID:     ids.New(),
			NewPageID: newPID,
			Depth:     b.Depth,
			OrderKey:  b.OrderKey,
			Type:      b.Type,
			Props:     b.Props,
			PlainText: b.PlainText,
			Version:   b.Version,
			CreatedBy: b.CreatedBy,
			CreatedAt: b.CreatedAt,
			UpdatedAt: b.UpdatedAt,
			PageLinks: links,
		})
	}

	st.ResetQueryCount()
	impStart := time.Now()
	impRes, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID:  dstWS.ID,
		ActorID:      owner.ID,
		StripPrivacy: true,
		Export:       &exp,
		PageIDMap:    pageIDMap,
		Blocks:       prepBlocks,
		Now:          now,
	})
	impDur := time.Since(impStart)
	qCount := st.QueryCount()
	if err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx(600 pages / 3600 blocks): %v", err)
	}
	t.Logf("600-page / 3600-block export=%s import=%s queries=%d", expDur.Round(time.Millisecond), impDur.Round(time.Millisecond), qCount)

	if impRes.ImportedPages != totalPages {
		t.Fatalf("expected %d imported pages, got %d", totalPages, impRes.ImportedPages)
	}
	if impRes.ImportedBlocks != totalPages*blocksPerPage {
		t.Fatalf("expected %d imported blocks, got %d", totalPages*blocksPerPage, impRes.ImportedBlocks)
	}
	if impDur >= 10*time.Second {
		t.Fatalf("expected 600-page import well under 10s, took %s", impDur)
	}

	// Verify unique non-empty slugs and working FTS search on both title & deep body tokens.
	titleSearch, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: dstWS.ID, Query: "PhoenixAnchorToken", Limit: 10})
	if err != nil || len(titleSearch.Hits) != 1 || titleSearch.Hits[0].PageID != pageIDMap[rootPg.ID] {
		t.Fatalf("expected FTS hit for imported root title, got %+v err=%v", titleSearch, err)
	}
	leafSearch, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: dstWS.ID, Query: "DeepBodyQuartzToken", Limit: 10})
	if err != nil || len(leafSearch.Hits) != 1 || leafSearch.Hits[0].PageID != pageIDMap[deepLeafID] {
		t.Fatalf("expected FTS hit for imported deep leaf block body, got %+v err=%v", leafSearch, err)
	}

	// Verify batched page_link entries point cleanly from imported leaf to both mapped root and pre-existing page.
	blRoot, err := st.ListBacklinks(ctx, dstWS.ID, pageIDMap[rootPg.ID])
	if err != nil || len(blRoot) != 1 || blRoot[0].SourcePageID != pageIDMap[deepLeafID] {
		t.Fatalf("expected backlink to mapped root, got %+v err=%v", blRoot, err)
	}
	blExisting, err := st.ListBacklinks(ctx, dstWS.ID, existingDst.ID)
	if err != nil || len(blExisting) != 1 || blExisting[0].SourcePageID != pageIDMap[deepLeafID] {
		t.Fatalf("expected backlink to existing dst page, got %+v err=%v", blExisting, err)
	}
}
