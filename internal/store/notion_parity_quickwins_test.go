package store

import (
	"context"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestQuickWinsOrderKeyFTSArchiveAndPurge(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	now := time.Unix(1700000100, 0).UTC()
	owner, err := st.CreateUser(ctx, "qw-owner@acme.test", "hash", "Jordan Alvarez", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "qw-ws", "Quick Wins WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	// 1. nextSiblingPageOrderKeyTx: after_page_id="" places at FIRST position; cross-parent after_page_id ignored.
	pA, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Alpha", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pB, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Beta", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pC, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Kind: "doc", Title: "Gamma", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	emptyAfter := ""
	movedC, err := st.MovePage(ctx, ws.ID, pC.ID, nil, &emptyAfter, owner.ID, now)
	if err != nil {
		t.Fatalf("MovePage to first: %v", err)
	}
	if movedC.OrderKey >= pA.OrderKey {
		t.Fatalf("expected Gamma order_key (%q) < Alpha (%q) when after_page_id=\"\"", movedC.OrderKey, pA.OrderKey)
	}

	childOfA, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, ParentPageID: &pA.ID, Kind: "doc", Title: "Nested", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	// Passing childOfA as after_page_id when moving pB at root must NOT use childOfA's order_key.
	movedB, err := st.MovePage(ctx, ws.ID, pB.ID, nil, &childOfA.ID, owner.ID, now)
	if err != nil {
		t.Fatalf("MovePage with cross-parent after_page_id: %v", err)
	}
	if movedB.OrderKey <= pA.OrderKey {
		t.Fatalf("expected cross-parent after_page_id to fall back to end (> %q), got %q", pA.OrderKey, movedB.OrderKey)
	}

	// 2. Archive listing + FTS clear/restore.
	if _, err := st.SetPageArchived(ctx, ws.ID, pB.ID, true, owner.ID, now); err != nil {
		t.Fatalf("SetPageArchived(true): %v", err)
	}
	archivedList, err := st.ListArchivedPages(ctx, ws.ID)
	if err != nil || len(archivedList) != 1 || archivedList[0].ID != pB.ID {
		t.Fatalf("expected [Beta] in ListArchivedPages, got %+v (err=%v)", archivedList, err)
	}
	if _, err := st.SetPageArchived(ctx, ws.ID, pB.ID, false, owner.ID, now); err != nil {
		t.Fatalf("SetPageArchived(false): %v", err)
	}
	archivedList, err = st.ListArchivedPages(ctx, ws.ID)
	if err != nil || len(archivedList) != 0 {
		t.Fatalf("expected empty ListArchivedPages after unarchive, got %+v (err=%v)", archivedList, err)
	}

	// 3. FTS indexing of row_values + DeletePropertySoft clearing group_by_property_id.
	coll, _, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Specs",
		Template:    "tasks",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection: %v", err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	views, err := st.ListViews(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	notesProp, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Notes", "text", "{}")
	if err != nil {
		t.Fatalf("CreateProperty: %v", err)
	}
	var statusPropID, ownerPropID string
	for _, pr := range props {
		if pr.Type == "status" {
			statusPropID = pr.ID
		} else if pr.Type == "person" {
			ownerPropID = pr.ID
		}
	}
	var boardViewID string
	for _, v := range views {
		if v.Kind == "board" {
			boardViewID = v.ID
			break
		}
	}
	if _, err := st.UpdateViewConfig(ctx, ws.ID, boardViewID, UpdateViewConfigInput{GroupByPropertyID: &statusPropID}, now); err != nil {
		t.Fatalf("UpdateViewConfig: %v", err)
	}

	row, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Row Headline", owner.ID, map[string]string{
		notesProp.ID: `"ZirconiumTelemetryToken"`,
		ownerPropID:  `"` + owner.ID + `"`,
	}, now)
	if err != nil {
		t.Fatalf("CreateCollectionRow: %v", err)
	}
	if _, _, err := st.SetRowValues(ctx, ws.ID, row.Page.ID, owner.ID, []RowValuePatch{
		{PropertyID: notesProp.ID, Value: `"CobaltUpdatedCellToken"`},
	}, now); err != nil {
		t.Fatalf("SetRowValues: %v", err)
	}

	// Cell text must match normal search, and NOT match TitleOnly search.
	resCell, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "CobaltUpdatedCellToken", Limit: 10})
	if err != nil || len(resCell.Hits) == 0 || resCell.Hits[0].PageID != row.Page.ID {
		t.Fatalf("expected row cell search hit for CobaltUpdatedCellToken, got %+v (err=%v)", resCell, err)
	}
	if !strings.Contains(resCell.Hits[0].Snippet, "CobaltUpdatedCellToken") {
		t.Fatalf("expected snippet to contain matched cell token, got %q", resCell.Hits[0].Snippet)
	}
	resPerson, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "Alvarez", Limit: 10})
	if err != nil || len(resPerson.Hits) == 0 || resPerson.Hits[0].PageID != row.Page.ID {
		t.Fatalf("expected row person search hit for Alvarez, got %+v (err=%v)", resPerson, err)
	}
	resTitleOnly, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "CobaltUpdatedCellToken", TitleOnly: true, Limit: 10})
	if err != nil || len(resTitleOnly.Hits) != 0 {
		t.Fatalf("expected 0 TitleOnly hits for row cell token, got %+v (err=%v)", resTitleOnly, err)
	}

	// ReindexWorkspaceSearch preserves row cell FTS and keeps doc page_fts.body == ''.
	if err := st.ReindexWorkspaceSearch(ctx, ws.ID); err != nil {
		t.Fatalf("ReindexWorkspaceSearch: %v", err)
	}
	var docBody string
	if err := st.Reader().QueryRowContext(ctx, `SELECT body FROM page_fts WHERE page_id = ?;`, pA.ID).Scan(&docBody); err != nil || docBody != "" {
		t.Fatalf("expected empty doc page_fts.body, got %q (err=%v)", docBody, err)
	}
	resAfterReindex, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "CobaltUpdatedCellToken", Limit: 10})
	if err != nil || len(resAfterReindex.Hits) == 0 {
		t.Fatalf("expected row cell hit after ReindexWorkspaceSearch, got %+v (err=%v)", resAfterReindex, err)
	}

	// DeletePropertySoft must clear view_config.group_by_property_id and drop deleted prop text from row FTS.
	if err := st.DeletePropertySoft(ctx, ws.ID, statusPropID, now); err != nil {
		t.Fatalf("DeletePropertySoft(status): %v", err)
	}
	vList, err := st.ListViews(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range vList {
		if v.ID == boardViewID && v.GroupByPropertyID != nil {
			t.Fatalf("expected deleted property cleared from group_by_property_id, got %q", *v.GroupByPropertyID)
		}
	}
	if err := st.DeletePropertySoft(ctx, ws.ID, notesProp.ID, now); err != nil {
		t.Fatalf("DeletePropertySoft(notes): %v", err)
	}
	resAfterPropDel, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "CobaltUpdatedCellToken", Limit: 10})
	if err != nil || len(resAfterPropDel.Hits) != 0 {
		t.Fatalf("expected 0 hits after property soft-delete, got %+v (err=%v)", resAfterPropDel, err)
	}

	// 4. PurgeTrashedPages permanently deletes trashed subtree and removes from DB.
	if err := st.DeletePageSoft(ctx, ws.ID, pA.ID, owner.ID, now); err != nil {
		t.Fatalf("DeletePageSoft(pA): %v", err)
	}
	rep, err := st.PurgeTrashedPages(ctx, ws.ID, []string{pA.ID}, now)
	if err != nil {
		t.Fatalf("PurgeTrashedPages: %v", err)
	}
	if rep.PagesPurged != 2 {
		t.Fatalf("expected 2 pages purged (pA + childOfA), got %+v", rep)
	}
	if _, err := st.GetPageByID(ctx, ws.ID, pA.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound after permanent purge, got %v", err)
	}
	if _, err := st.GetPageByID(ctx, ws.ID, childOfA.ID); err != ErrNotFound {
		t.Fatalf("expected ErrNotFound for child after permanent purge, got %v", err)
	}
}
