package dbview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"sync"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

type dbTestEnv struct {
	store    *store.Store
	svc      *Service
	wsID     string
	userID   string
	coll     store.Collection
	collSlug string
	props    map[string]store.Property
	views    map[string]store.View
}

func newDBTestEnv(t *testing.T) *dbTestEnv {
	t.Helper()
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := store.Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = st.Close() })

	u, err := st.CreateUser(ctx, "maya@acme.test", "hash", "Maya", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "acme", "Acme", u.ID)
	if err != nil {
		t.Fatal(err)
	}

	svc := NewService(st)
	coll, hostPage, err := svc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Task Tracker",
		RowIDPrefix: "MET",
		CreatedBy:   u.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	propsList, err := svc.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	propsMap := make(map[string]store.Property, len(propsList))
	for _, p := range propsList {
		propsMap[p.Name] = p
	}

	viewsList, err := svc.ListViews(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	viewsMap := make(map[string]store.View, len(viewsList))
	for _, v := range viewsList {
		viewsMap[v.Slug] = v
	}

	return &dbTestEnv{
		store:    st,
		svc:      svc,
		wsID:     ws.ID,
		userID:   u.ID,
		coll:     coll,
		collSlug: hostPage.Slug,
		props:    propsMap,
		views:    viewsMap,
	}
}

func TestAllEightPropertyTypesValidationAndRoundtrip(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	if len(PropertyTypes()) != 8 {
		t.Fatalf("expected 8 property types, got %d", len(PropertyTypes()))
	}

	// Add the remaining 3 types (text, number, checkbox) alongside defaults (title, status, select, person, date).
	textProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Notes", PropText, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	numProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Estimate", PropNumber, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	chkProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Shipped", PropCheckbox, `{}`)
	if err != nil {
		t.Fatal(err)
	}

	row, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		Title:        "Launch D3",
		ActorID:      env.userID,
		InitialValues: map[string]json.RawMessage{
			env.props["Status"].ID:   json.RawMessage(`"In Progress"`), // normalized to "doing"
			env.props["Priority"].ID: json.RawMessage(`"high"`),
			env.props["Owner"].ID:    json.RawMessage(fmt.Sprintf("%q", env.userID)),
			env.props["Due"].ID:      json.RawMessage(`"2026-12-01"`),
			textProp.ID:              json.RawMessage(`"Schema + views"`),
			numProp.ID:               json.RawMessage(`42.5`),
			chkProp.ID:               json.RawMessage(`true`),
		},
	})
	if err != nil {
		t.Fatalf("CreateRow failed: %v", err)
	}
	if row.RowCode != "MET-001" {
		t.Errorf("RowCode = %q, want MET-001", row.RowCode)
	}

	proj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		ViewSlug:     "table",
	})
	if err != nil || len(proj.Rows) != 1 {
		t.Fatalf("ProjectView failed: %v", err)
	}
	pr := proj.Rows[0]
	if pr.StatusID != "doing" || pr.StatusLabel != "In Progress" || pr.Priority != "High" || pr.OwnerID != env.userID || pr.DueDate != "2026-12-01" {
		t.Errorf("unexpected projected row fields: %+v", pr)
	}
	if pr.Cells[numProp.ID].Display != "42.5" || pr.Cells[chkProp.ID].Display != "true" || pr.Cells[textProp.ID].Display != "Schema + views" {
		t.Errorf("unexpected extra cell displays: num=%q chk=%q txt=%q",
			pr.Cells[numProp.ID].Display, pr.Cells[chkProp.ID].Display, pr.Cells[textProp.ID].Display)
	}

	// Invalid boundary rejections across all 8 types.
	invalidCells := []struct {
		name string
		prop store.Property
		raw  string
	}{
		{"title_empty", env.props["Title"], `""`},
		{"title_null", env.props["Title"], `null`},
		{"title_number", env.props["Title"], `123`},
		{"text_ctrl", textProp, `"bad\u0000text"`},
		{"text_num", textProp, `42`},
		{"number_str", numProp, `"42"`},
		{"select_unknown", env.props["Priority"], `"critical"`},
		{"status_unknown", env.props["Status"], `"archived"`},
		{"date_bad", env.props["Due"], `"2026-02-30"`},
		{"date_num", env.props["Due"], `1700000000`},
		{"person_bad_uuid", env.props["Owner"], `"not-a-uuid"`},
		{"checkbox_str", chkProp, `"true"`},
	}
	for _, tc := range invalidCells {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ValidateCellValue(tc.prop, json.RawMessage(tc.raw)); !errors.Is(err, ErrInvalidCellValue) {
				t.Fatalf("expected ErrInvalidCellValue for %s, got %v", tc.name, err)
			}
		})
	}

	// Optimistic version check on SetRowValues.
	v1 := int64(1)
	if _, _, err := env.svc.SetRowValues(ctx, SetRowValuesInput{
		WorkspaceID: env.wsID,
		RowPageID:   row.Page.ID,
		ActorID:     env.userID,
		Patches:     []CellPatch{{PropertyID: numProp.ID, Value: json.RawMessage(`99`), ExpectedVersion: &v1}},
	}); err != nil {
		t.Fatalf("SetRowValues v1 failed: %v", err)
	}
	if _, _, err := env.svc.SetRowValues(ctx, SetRowValuesInput{
		WorkspaceID: env.wsID,
		RowPageID:   row.Page.ID,
		ActorID:     env.userID,
		Patches:     []CellPatch{{PropertyID: numProp.ID, Value: json.RawMessage(`100`), ExpectedVersion: &v1}},
	}); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict on stale cell version, got %v", err)
	}

	// Home My Tasks returns the assigned row.
	tasks, err := env.svc.ListMyTasks(ctx, env.wsID, env.userID, 10)
	if err != nil || len(tasks) != 1 || tasks[0].RowCode != "MET-001" {
		t.Errorf("ListMyTasks mismatch: %+v err=%v", tasks, err)
	}
}

func TestConcurrentRowCreationUniqueSequentialCodes(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	const n = 12
	var wg sync.WaitGroup
	wg.Add(n)
	start := make(chan struct{})
	codes := make(chan string, n)
	errs := make(chan error, n)

	for i := 0; i < n; i++ {
		go func(idx int) {
			defer wg.Done()
			<-start
			row, err := env.svc.CreateRow(ctx, CreateRowInput{
				WorkspaceID:  env.wsID,
				CollectionID: env.coll.ID,
				Title:        fmt.Sprintf("Concurrent %d", idx),
				ActorID:      env.userID,
			})
			if err != nil {
				errs <- err
				return
			}
			codes <- row.RowCode
		}(i)
	}
	close(start)
	wg.Wait()
	close(codes)
	close(errs)

	for err := range errs {
		t.Fatalf("concurrent CreateRow failed: %v", err)
	}
	seen := make(map[string]bool, n)
	for c := range codes {
		if seen[c] {
			t.Fatalf("duplicate row code generated: %q", c)
		}
		seen[c] = true
	}
	if len(seen) != n {
		t.Fatalf("expected %d distinct row codes, got %d", n, len(seen))
	}
}

func TestSharedProjectionTableBoardListFilterAndDeterministicSort(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	// Seed 4 rows across To Do (2) and Done (2), with no In Progress items so Board tests "No items".
	inputs := []struct {
		title    string
		status   string
		priority string
	}{
		{"Alpha", "done", "medium"},
		{"Beta", "todo", "high"},
		{"Gamma", "todo", "low"},
		{"Delta", "done", "high"},
	}
	for _, in := range inputs {
		_, err := env.svc.CreateRow(ctx, CreateRowInput{
			WorkspaceID:  env.wsID,
			CollectionID: env.coll.ID,
			Title:        in.title,
			ActorID:      env.userID,
			InitialValues: map[string]json.RawMessage{
				env.props["Status"].ID:   json.RawMessage(fmt.Sprintf("%q", in.status)),
				env.props["Priority"].ID: json.RawMessage(fmt.Sprintf("%q", in.priority)),
			},
		})
		if err != nil {
			t.Fatal(err)
		}
	}

	// Table, Board, and List share identical filtered & sorted row slice.
	tableProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewSlug: "table", QuickFilter: FilterAll, SortBy: "status",
	})
	if err != nil {
		t.Fatal(err)
	}
	boardProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewSlug: "board", QuickFilter: FilterAll, SortBy: "status",
	})
	if err != nil {
		t.Fatal(err)
	}
	listProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewSlug: "list", QuickFilter: FilterAll, SortBy: "status",
	})
	if err != nil {
		t.Fatal(err)
	}

	if len(tableProj.Rows) != 4 || len(boardProj.Rows) != 4 || len(listProj.Rows) != 4 {
		t.Fatalf("expected 4 rows across all views, got %d/%d/%d", len(tableProj.Rows), len(boardProj.Rows), len(listProj.Rows))
	}
	for i := range tableProj.Rows {
		if tableProj.Rows[i].RowCode != boardProj.Rows[i].RowCode || tableProj.Rows[i].RowCode != listProj.Rows[i].RowCode {
			t.Fatalf("shared projection order mismatch at %d", i)
		}
	}
	// Deterministic status order + ID tiebreak: todo (MET-002, MET-003), then done (MET-001, MET-004).
	wantOrder := []string{"MET-002", "MET-003", "MET-001", "MET-004"}
	for i, w := range wantOrder {
		if tableProj.Rows[i].RowCode != w {
			t.Errorf("row[%d] = %s, want %s", i, tableProj.Rows[i].RowCode, w)
		}
	}

	// Board columns: To Do (2), In Progress (0, "No items"), Done (2).
	if len(boardProj.BoardColumns) != 3 {
		t.Fatalf("expected 3 board columns, got %d", len(boardProj.BoardColumns))
	}
	if boardProj.BoardColumns[0].Count != 2 || boardProj.BoardColumns[1].Count != 0 || boardProj.BoardColumns[1].EmptyLabel != "No items" || boardProj.BoardColumns[2].Count != 2 {
		t.Errorf("unexpected board columns: %+v", boardProj.BoardColumns)
	}

	// Quick filter Active excludes Done (2 rows); Done shows Done only (2 rows).
	activeProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewSlug: "table", QuickFilter: FilterActive,
	})
	if err != nil || len(activeProj.Rows) != 2 || activeProj.TotalCount != 4 {
		t.Fatalf("FilterActive mismatch: len=%d total=%d err=%v", len(activeProj.Rows), activeProj.TotalCount, err)
	}
	doneProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewSlug: "board", QuickFilter: FilterDone,
	})
	if err != nil || len(doneProj.Rows) != 2 || doneProj.BoardColumns[0].Count != 0 || doneProj.BoardColumns[2].Count != 2 {
		t.Fatalf("FilterDone mismatch: %+v err=%v", doneProj, err)
	}
}

func TestPropertyTypeChangeLossyWarningAndViewConfig(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	txtProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Score", PropText, `{}`)
	if err != nil {
		t.Fatal(err)
	}

	// Lossy change text -> number without confirmation must return ErrLossyTypeChange.
	res, err := env.svc.UpdateProperty(ctx, UpdatePropertyInput{
		WorkspaceID: env.wsID,
		PropertyID:  txtProp.ID,
		NewType:     PropNumber,
	})
	if !errors.Is(err, ErrLossyTypeChange) || !res.Impact.Lossy || res.Impact.Warning == "" {
		t.Fatalf("expected ErrLossyTypeChange with warning, got res=%+v err=%v", res, err)
	}

	// With ConfirmLossy: true, succeeds!
	res2, err := env.svc.UpdateProperty(ctx, UpdatePropertyInput{
		WorkspaceID:  env.wsID,
		PropertyID:   txtProp.ID,
		NewType:      PropNumber,
		ConfirmLossy: true,
	})
	if err != nil || res2.Property.Type != PropNumber {
		t.Fatalf("confirmed type change failed: %+v err=%v", res2, err)
	}

	// Title type cannot be changed.
	if _, err := env.svc.UpdateProperty(ctx, UpdatePropertyInput{
		WorkspaceID:  env.wsID,
		PropertyID:   env.props["Title"].ID,
		NewType:      PropText,
		ConfirmLossy: true,
	}); !errors.Is(err, ErrInvalidPropertyType) {
		t.Fatalf("expected ErrInvalidPropertyType changing title, got %v", err)
	}

	// Create custom view & update view config.
	v, err := env.svc.CreateView(ctx, env.wsID, env.coll.ID, "High Priority", ViewList, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	filtersJSON, _ := json.Marshal([]FilterRule{{PropertyID: env.props["Priority"].ID, Op: "eq", Value: "high"}})
	fStr := string(filtersJSON)
	updatedView, err := env.svc.UpdateViewConfig(ctx, env.wsID, v.ID, store.UpdateViewConfigInput{
		Filters: &fStr,
	})
	if err != nil || updatedView.ConfigVersion != 2 {
		t.Fatalf("UpdateViewConfig failed: %+v err=%v", updatedView, err)
	}

	// Create 2 rows and test ProjectRow + saved filter + DeleteProperty + SortBy priority/desc + GetCollection lookups.
	rHigh, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "High Item", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{env.props["Priority"].ID: json.RawMessage(`"high"`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Low Item", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{env.props["Priority"].ID: json.RawMessage(`"low"`)},
	}); err != nil {
		t.Fatal(err)
	}

	filteredProj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewID: v.ID, SortBy: "priority", SortDir: SortDesc,
	})
	if err != nil || len(filteredProj.Rows) != 1 || filteredProj.Rows[0].PageID != rHigh.Page.ID {
		t.Fatalf("saved filter projection mismatch: len=%d err=%v", len(filteredProj.Rows), err)
	}

	pr, gotColl, gotProps, err := env.svc.ProjectRow(ctx, env.wsID, rHigh.Page.ID)
	if err != nil || pr.RowCode != rHigh.RowCode || gotColl.ID != env.coll.ID || len(gotProps) == 0 {
		t.Fatalf("ProjectRow mismatch: pr=%+v coll=%+v props=%d err=%v", pr, gotColl, len(gotProps), err)
	}

	if c1, err := env.svc.GetCollection(ctx, env.wsID, env.coll.ID); err != nil || c1.ID != env.coll.ID {
		t.Fatalf("GetCollection failed: %v", err)
	}
	if c2, err := env.svc.GetCollectionByPageID(ctx, env.wsID, env.coll.PageID); err != nil || c2.ID != env.coll.ID {
		t.Fatalf("GetCollectionByPageID failed: %v", err)
	}
	if c3, _, err := env.svc.GetCollectionBySlug(ctx, env.wsID, env.collSlug); err != nil || c3.ID != env.coll.ID {
		t.Fatalf("GetCollectionBySlug failed: %v", err)
	}

	if err := env.svc.DeleteProperty(ctx, env.wsID, txtProp.ID); err != nil {
		t.Fatalf("DeleteProperty failed: %v", err)
	}
	_ = ids.New()
}

func TestProjectViewCanViewRowACLEnforcement(t *testing.T) {
	ctx := context.Background()
	env := newDBTestEnv(t)

	statusProp := env.props["Status"]
	create := func(title, status string) store.CollectionRow {
		r, err := env.svc.CreateRow(ctx, CreateRowInput{
			WorkspaceID:  env.wsID,
			CollectionID: env.coll.ID,
			Title:        title,
			ActorID:      env.userID,
			InitialValues: map[string]json.RawMessage{
				statusProp.ID: json.RawMessage(`"` + status + `"`),
			},
		})
		if err != nil {
			t.Fatalf("CreateRow(%q): %v", title, err)
		}
		return r
	}

	rVisible1 := create("Alpha Visible", "todo")
	rHidden1 := create("Beta Hidden", "todo")
	rHidden2 := create("Gamma Hidden", "done")
	rVisible2 := create("Delta Visible", "doing")

	canView := func(pg store.Page) bool {
		return pg.ID != rHidden1.Page.ID && pg.ID != rHidden2.Page.ID
	}

	// Table view: TotalCount, Rows, and cursor pagination exclude hidden rows completely.
	p1, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		ViewSlug:     "table",
		Limit:        1,
		CanViewRow:   canView,
	})
	if err != nil {
		t.Fatalf("ProjectView table page 1: %v", err)
	}
	if p1.TotalCount != 2 || len(p1.Rows) != 1 || p1.Rows[0].PageID != rVisible1.Page.ID || p1.NextCursor == "" {
		t.Fatalf("unexpected table page 1: total=%d rows=%+v cursor=%q", p1.TotalCount, p1.Rows, p1.NextCursor)
	}
	p2, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		ViewSlug:     "table",
		Limit:        1,
		Cursor:       p1.NextCursor,
		CanViewRow:   canView,
	})
	if err != nil {
		t.Fatalf("ProjectView table page 2: %v", err)
	}
	if p2.TotalCount != 2 || len(p2.Rows) != 1 || p2.Rows[0].PageID != rVisible2.Page.ID || p2.NextCursor != "" {
		t.Fatalf("unexpected table page 2: total=%d rows=%+v cursor=%q", p2.TotalCount, p2.Rows, p2.NextCursor)
	}

	// Quick filter must not surface hidden rows even on status match.
	qf, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		ViewSlug:     "table",
		QuickFilter:  FilterDone,
		CanViewRow:   canView,
	})
	if err != nil {
		t.Fatalf("ProjectView quick filter: %v", err)
	}
	if qf.TotalCount != 2 || len(qf.Rows) != 0 {
		t.Fatalf("expected TotalCount=2 visible rows and 0 done rows on quick filter, got total=%d rows=%+v", qf.TotalCount, qf.Rows)
	}

	// Board view & column counts must exclude hidden rows.
	board, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		ViewSlug:     "board",
		CanViewRow:   canView,
	})
	if err != nil {
		t.Fatalf("ProjectView board: %v", err)
	}
	if board.TotalCount != 2 {
		t.Fatalf("expected board TotalCount=2, got %d", board.TotalCount)
	}
	for _, col := range board.BoardColumns {
		for _, row := range col.Rows {
			if row.PageID == rHidden1.Page.ID || row.PageID == rHidden2.Page.ID {
				t.Fatalf("hidden row %s leaked into board column %s", row.PageID, col.Key)
			}
		}
		if col.Key == "todo" && col.Count != 1 {
			t.Fatalf("expected todo count=1, got %d", col.Count)
		}
		if col.Key == "doing" && col.Count != 1 {
			t.Fatalf("expected doing count=1, got %d", col.Count)
		}
		if col.Key == "done" && col.Count != 0 {
			t.Fatalf("expected done count=0, got %d", col.Count)
		}
	}
}
