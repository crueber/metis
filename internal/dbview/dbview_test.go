package dbview

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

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

	if len(PropertyTypes()) != 20 {
		t.Fatalf("expected 20 property types, got %d", len(PropertyTypes()))
	}
	if !IsValidViewKind(ViewCalendar) || !IsValidViewKind(ViewGallery) || !IsValidViewKind(ViewTimeline) {
		t.Fatalf("expected calendar/gallery/timeline to be valid view kinds")
	}
	if !IsReadOnlyPropertyType(PropFormula) || !IsReadOnlyPropertyType(PropRollup) || !IsReadOnlyPropertyType(PropCreatedTime) || IsReadOnlyPropertyType(PropURL) {
		t.Fatalf("unexpected IsReadOnlyPropertyType result")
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

func TestAllTwentyPropertyTypesValidationFormattingAndReadOnlyGuards(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	msProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Tags", PropMultiSelect,
		`{"options":[{"id":"be","label":"Backend","color":"blue"},{"id":"fe","label":"Frontend","color":"sage"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	urlProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Website", PropURL, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	emailProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Contact", PropEmail, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	phoneProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Phone", PropPhone, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	filesProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Files", PropFiles, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	budgetProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Budget", PropNumber, `{"number_format":"currency","currency":"USD"}`)
	if err != nil {
		t.Fatal(err)
	}
	pctProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Progress", PropNumber, `{"number_format":"percent"}`)
	if err != nil {
		t.Fatal(err)
	}
	ctProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Created At", PropCreatedTime, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	cbProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Created By", PropCreatedBy, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	letProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Updated At", PropLastEditedTime, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	lebProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Updated By", PropLastEditedBy, `{}`)
	if err != nil {
		t.Fatal(err)
	}

	fileID := ids.New()
	row, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID:  env.wsID,
		CollectionID: env.coll.ID,
		Title:        "Rich Row",
		ActorID:      env.userID,
		InitialValues: map[string]json.RawMessage{
			msProp.ID:           json.RawMessage(`["Backend","fe","be"]`),
			urlProp.ID:          json.RawMessage(`"https://metis.example/docs"`),
			emailProp.ID:        json.RawMessage(`"team@metis.example"`),
			phoneProp.ID:        json.RawMessage(`"+1 (555) 123-4567"`),
			filesProp.ID:        json.RawMessage(fmt.Sprintf(`[{"file_id":%q,"name":"spec.pdf","mime":"application/pdf","size_bytes":2048}]`, fileID)),
			env.props["Due"].ID: json.RawMessage(`{"start":"2026-06-01","end":"2026-06-15"}`),
			budgetProp.ID:       json.RawMessage(`125.5`),
			pctProp.ID:          json.RawMessage(`0.42`),
		},
	})
	if err != nil {
		t.Fatalf("CreateRow failed: %v", err)
	}

	proj, err := env.svc.ProjectView(ctx, ProjectViewInput{WorkspaceID: env.wsID, CollectionID: env.coll.ID})
	if err != nil || len(proj.Rows) != 1 {
		t.Fatalf("ProjectView failed: %v", err)
	}
	pr := proj.Rows[0]
	if pr.Cells[msProp.ID].Display != "Backend, Frontend" {
		t.Fatalf("multi_select display = %q", pr.Cells[msProp.ID].Display)
	}
	if pr.Cells[budgetProp.ID].Display != "$125.50" || pr.Cells[pctProp.ID].Display != "42%" {
		t.Fatalf("number format display mismatch: budget=%q pct=%q", pr.Cells[budgetProp.ID].Display, pr.Cells[pctProp.ID].Display)
	}
	if pr.Cells[env.props["Due"].ID].Display != "2026-06-01 → 2026-06-15" {
		t.Fatalf("date range display = %q", pr.Cells[env.props["Due"].ID].Display)
	}
	if pr.Cells[cbProp.ID].Display != "Maya" || pr.Cells[lebProp.ID].Display != "Maya" || pr.Cells[ctProp.ID].Display == "" || pr.Cells[letProp.ID].Display == "" {
		t.Fatalf("system properties mismatch: cb=%q leb=%q ct=%q let=%q",
			pr.Cells[cbProp.ID].Display, pr.Cells[lebProp.ID].Display, pr.Cells[ctProp.ID].Display, pr.Cells[letProp.ID].Display)
	}

	// Reject invalid values across new types + read-only mutations.
	badCases := []struct {
		name string
		prop store.Property
		raw  string
	}{
		{"url_userinfo", urlProp, `"https://user:pass@metis.example"`},
		{"url_js", urlProp, `"javascript:alert(1)"`},
		{"email_display_name", emailProp, `"Maya <maya@metis.example>"`},
		{"email_nodot", emailProp, `"maya@localhost"`},
		{"phone_letters", phoneProp, `"call-me-now"`},
		{"files_bad_uuid", filesProp, `[{"file_id":"bad","name":"a.txt"}]`},
		{"date_inverted_range", env.props["Due"], `{"start":"2026-06-10","end":"2026-06-01"}`},
		{"readonly_created_time", ctProp, `"2026-01-01"`},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := ValidateCellValue(tc.prop, json.RawMessage(tc.raw)); !errors.Is(err, ErrInvalidCellValue) {
				t.Fatalf("expected ErrInvalidCellValue for %s, got %v", tc.name, err)
			}
		})
	}
	if _, _, err := env.svc.SetRowValues(ctx, SetRowValuesInput{
		WorkspaceID: env.wsID, RowPageID: row.Page.ID, ActorID: env.userID,
		Patches: []CellPatch{{PropertyID: ctProp.ID, Value: json.RawMessage(`"2026-01-01"`)}},
	}); !errors.Is(err, ErrInvalidCellValue) {
		t.Fatalf("expected ErrInvalidCellValue writing read-only property, got %v", err)
	}
}

func TestTwoWayRelationsRollupsFormulasAndCycleGuards(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	tasksColl, _, err := env.svc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: env.wsID, Name: "Sprint Tasks", RowIDPrefix: "TSK", Template: "blank", CreatedBy: env.userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	ptsProp, err := env.svc.CreateProperty(ctx, env.wsID, tasksColl.ID, "Points", PropNumber, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	doneProp, err := env.svc.CreateProperty(ctx, env.wsID, tasksColl.ID, "Done", PropCheckbox, `{}`)
	if err != nil {
		t.Fatal(err)
	}

	// Auto-create paired 2-way relation on Tasks when TwoWay=true and SyncedPropertyID=""
	relProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Tasks", PropRelation,
		fmt.Sprintf(`{"target_collection_id":%q,"two_way":true}`, tasksColl.ID))
	if err != nil {
		t.Fatal(err)
	}
	relCfg, _ := ParsePropertyConfig(relProp.Config)
	if relCfg.SyncedPropertyID == "" {
		t.Fatalf("expected paired synced_property_id on 2-way relation, got %s", relProp.Config)
	}

	// Rollups: sum(Points), count, percent_checked(Done), show_original(Title)
	taskProps, _ := env.svc.ListProperties(ctx, env.wsID, tasksColl.ID)
	var taskTitleProp store.Property
	for _, tp := range taskProps {
		if tp.Type == PropTitle {
			taskTitleProp = tp
			break
		}
	}
	sumRollup, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Total Points", PropRollup,
		fmt.Sprintf(`{"relation_property_id":%q,"target_property_id":%q,"aggregation":"sum"}`, relProp.ID, ptsProp.ID))
	if err != nil {
		t.Fatal(err)
	}
	pctRollup, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Done Pct", PropRollup,
		fmt.Sprintf(`{"relation_property_id":%q,"target_property_id":%q,"aggregation":"percent_checked"}`, relProp.ID, doneProp.ID))
	if err != nil {
		t.Fatal(err)
	}
	origRollup, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Task Names", PropRollup,
		fmt.Sprintf(`{"relation_property_id":%q,"target_property_id":%q,"aggregation":"show_original"}`, relProp.ID, taskTitleProp.ID))
	if err != nil {
		t.Fatal(err)
	}

	// Formula referencing rollup + self/cycle checks
	fScore, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Weighted", PropFormula,
		`{"expression":"prop(\"Total Points\") * 2"}`)
	if err != nil {
		t.Fatal(err)
	}
	fNested, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Label", PropFormula,
		`{"expression":"concat(prop(\"Title\"), \": \", format(prop(\"Weighted\")))"}`)
	if err != nil {
		t.Fatal(err)
	}

	// Self-reference and cycle must be rejected.
	if _, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "SelfRef", PropFormula,
		`{"expression":"prop(\"SelfRef\") + 1"}`); !errors.Is(err, ErrInvalidPropertyConfig) {
		t.Fatalf("expected ErrInvalidPropertyConfig for self-ref formula, got %v", err)
	}
	if _, err := env.svc.UpdateProperty(ctx, UpdatePropertyInput{
		WorkspaceID: env.wsID, PropertyID: fScore.ID,
		ConfigJSON: `{"expression":"length(prop(\"Label\"))"}`,
	}); !errors.Is(err, ErrInvalidPropertyConfig) {
		t.Fatalf("expected ErrInvalidPropertyConfig for formula cycle, got %v", err)
	}

	// Seed 3 target tasks (1 will be hidden via CanViewRow)
	t1, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: tasksColl.ID, Title: "Build", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{ptsProp.ID: json.RawMessage(`5`), doneProp.ID: json.RawMessage(`true`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	t2, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: tasksColl.ID, Title: "Test", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{ptsProp.ID: json.RawMessage(`3`), doneProp.ID: json.RawMessage(`false`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	tSecret, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: tasksColl.ID, Title: "Secret Task", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{ptsProp.ID: json.RawMessage(`100`), doneProp.ID: json.RawMessage(`true`)},
	})
	if err != nil {
		t.Fatal(err)
	}

	epic, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Epic One", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{
			relProp.ID: json.RawMessage(fmt.Sprintf(`[%q,%q,%q]`, t1.Page.ID, t2.Page.ID, tSecret.Page.ID)),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify reverse 2-way link synced onto t1.
	t1Proj, _, _, err := env.svc.ProjectRow(ctx, env.wsID, t1.Page.ID)
	if err != nil || len(t1Proj.Cells[relCfg.SyncedPropertyID].Links) != 1 {
		t.Fatalf("expected reverse 2-way link on t1, got %+v err=%v", t1Proj.Cells[relCfg.SyncedPropertyID], err)
	}

	// Project with CanViewRow hiding tSecret -> rollup must sum 5+3=8 (never 108!), pct=50%, show_original="Build, Test"
	proj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID,
		CanViewRow: func(rp store.Page) bool { return rp.ID != tSecret.Page.ID },
	})
	if err != nil || len(proj.Rows) != 1 {
		t.Fatalf("ProjectView failed: %v", err)
	}
	er := proj.Rows[0]
	if er.Cells[sumRollup.ID].Display != "8" || er.Cells[pctRollup.ID].Display != "50%" || er.Cells[origRollup.ID].Display != "Build, Test" {
		t.Fatalf("ACL-filtered rollup mismatch: sum=%q pct=%q orig=%q",
			er.Cells[sumRollup.ID].Display, er.Cells[pctRollup.ID].Display, er.Cells[origRollup.ID].Display)
	}
	if er.Cells[fScore.ID].Display != "16" || er.Cells[fNested.ID].Display != "Epic One: 16" {
		t.Fatalf("formula eval mismatch: weighted=%q label=%q", er.Cells[fScore.ID].Display, er.Cells[fNested.ID].Display)
	}

	// PreviewFormula
	prev, err := env.svc.PreviewFormulaACL(ctx, env.wsID, env.coll.ID, `prop("Total Points") + 4`, epic.Page.ID,
		func(rp store.Page) bool { return rp.ID != tSecret.Page.ID })
	if err != nil || !prev.Valid || prev.Display != "12" || prev.ResultType != "number" {
		t.Fatalf("PreviewFormula mismatch: %+v err=%v", prev, err)
	}
	badPrev, err := env.svc.PreviewFormula(ctx, env.wsID, env.coll.ID, `unknownFunc()`, "")
	if err != nil || badPrev.Valid || badPrev.Error == "" {
		t.Fatalf("expected invalid PreviewFormula result, got %+v err=%v", badPrev, err)
	}
}

func TestCompoundFiltersRelativeDatesMultiSortAggregationsAndViews(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	fixedNow := time.Date(2026, 6, 10, 12, 0, 0, 0, time.UTC)
	env.svc.Now = func() time.Time { return fixedNow }

	scoreProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Score", PropNumber, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	formulaProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Double", PropFormula, `{"expression":"prop(\"Score\") * 2"}`)
	if err != nil {
		t.Fatal(err)
	}
	chkProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Verified", PropCheckbox, `{}`)
	if err != nil {
		t.Fatal(err)
	}

	// Create rows: 1 assigned to userID due today, 1 unassigned due next week, 1 old.
	_, err = env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Today Mine", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{
			env.props["Owner"].ID: json.RawMessage(fmt.Sprintf("%q", env.userID)),
			env.props["Due"].ID:   json.RawMessage(`"2026-06-10"`),
			scoreProp.ID:          json.RawMessage(`10`),
			chkProp.ID:            json.RawMessage(`true`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Next Week", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{
			env.props["Due"].ID: json.RawMessage(`"2026-06-14"`),
			scoreProp.ID:        json.RawMessage(`20`),
			chkProp.ID:          json.RawMessage(`false`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	_, err = env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Old Low", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{
			env.props["Due"].ID: json.RawMessage(`"2026-01-01"`),
			scoreProp.ID:        json.RawMessage(`2`),
			chkProp.ID:          json.RawMessage(`false`),
		},
	})
	if err != nil {
		t.Fatal(err)
	}

	// Test all 3 new view kinds (calendar, gallery, timeline) + compound OR filter ($me + relative date + formula >= 30) + aggregations.
	calView, err := env.svc.CreateView(ctx, env.wsID, env.coll.ID, "Cal", ViewCalendar, env.userID)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateView(ctx, env.wsID, env.coll.ID, "Gal", ViewGallery, env.userID); err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateView(ctx, env.wsID, env.coll.ID, "Time", ViewTimeline, env.userID); err != nil {
		t.Fatal(err)
	}

	compoundJSON, _ := json.Marshal(FilterGroup{
		Op: "or",
		Rules: []FilterNode{
			{Group: &FilterGroup{
				Op: "and",
				Rules: []FilterNode{
					{Rule: &FilterRule{PropertyID: env.props["Owner"].ID, Op: "eq", Value: "$me"}},
					{Rule: &FilterRule{PropertyID: env.props["Due"].ID, Op: "eq", Value: "today"}},
				},
			}},
			{Rule: &FilterRule{PropertyID: formulaProp.ID, Op: "gte", Value: "30"}},
		},
	})
	sortsJSON, _ := json.Marshal([]SortRule{
		{PropertyID: formulaProp.ID, Dir: SortDesc},
		{PropertyID: env.props["Title"].ID, Dir: SortAsc},
	})
	aggsJSON, _ := json.Marshal(map[string]string{
		env.props["Title"].ID: "count_all",
		scoreProp.ID:          "median",
		formulaProp.ID:        "sum",
		chkProp.ID:            "percent_checked",
	})
	fStr, sStr, aStr := string(compoundJSON), string(sortsJSON), string(aggsJSON)
	if _, err := env.svc.UpdateViewConfig(ctx, env.wsID, calView.ID, store.UpdateViewConfigInput{
		Filters:      &fStr,
		Sorts:        &sStr,
		Aggregations: &aStr,
	}); err != nil {
		t.Fatal(err)
	}

	proj, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, ViewID: calView.ID,
		ViewerUserID: env.userID, Now: fixedNow,
	})
	if err != nil {
		t.Fatalf("ProjectView compound failed: %v", err)
	}
	if len(proj.Rows) != 2 || proj.Rows[0].Title != "Next Week" || proj.Rows[1].Title != "Today Mine" {
		t.Fatalf("expected [Next Week, Today Mine], got %+v", proj.Rows)
	}
	if proj.Aggregations[env.props["Title"].ID].Display != "2" ||
		proj.Aggregations[scoreProp.ID].Display != "15" ||
		proj.Aggregations[formulaProp.ID].Display != "60" ||
		proj.Aggregations[chkProp.ID].Display != "50%" {
		t.Fatalf("unexpected aggregations: %+v", proj.Aggregations)
	}
}

func TestTemplatesStarterBlocksAndCSVRoundTrip(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	blocksJSON := `[{"type":"heading","text":"Checklist"},{"type":"todo","props":{"checked":false,"text":[{"t":"text","v":"Verify"}]}}]`
	defVals := fmt.Sprintf(`{%q:"high"}`, env.props["Priority"].ID)
	tpl, err := env.svc.CreateTemplate(ctx, CreateTemplateInput{
		WorkspaceID:   env.wsID,
		CollectionID:  env.coll.ID,
		Name:          "Bug Triage",
		Icon:          "bug",
		DefaultValues: defVals,
		BlocksJSON:    blocksJSON,
		IsDefault:     true,
		CreatedBy:     &env.userID,
	})
	if err != nil {
		t.Fatalf("CreateTemplate: %v", err)
	}

	// Invalid starter block fails cleanly.
	if _, err := env.svc.CreateTemplate(ctx, CreateTemplateInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Name: "Bad",
		BlocksJSON: `[{"type":"heading","props":{"level":9,"text":[]}}]`,
	}); !errors.Is(err, ErrInvalidView) {
		t.Fatalf("expected ErrInvalidView on bad template block, got %v", err)
	}

	// CreateRow using default template inherits Priority=High and starter blocks.
	row, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "=SUM(1,2)", ActorID: env.userID,
		UseDefaultTemplate: true,
	})
	if err != nil {
		t.Fatalf("CreateRow with default template: %v", err)
	}
	if row.Values[env.props["Priority"].ID].Value != `"high"` {
		t.Fatalf("expected template Priority=high, got %+v", row.Values[env.props["Priority"].ID])
	}
	blks, err := env.store.ListLiveBlocksByPage(ctx, row.Page.ID)
	if err != nil || len(blks) != 2 {
		t.Fatalf("expected 2 starter blocks, got %d err=%v", len(blks), err)
	}

	// Formula-safe CSV export.
	csvBytes, fname, err := env.svc.ExportCollectionCSV(ctx, env.wsID, env.coll.ID, "table", env.userID, "https://metis.example", nil)
	if err != nil || !strings.HasSuffix(fname, ".csv") {
		t.Fatalf("ExportCollectionCSV failed: fname=%q err=%v", fname, err)
	}
	if !strings.Contains(string(csvBytes), "'=SUM(1,2)") {
		t.Fatalf("expected formula-injection apostrophe prefix in CSV: %s", string(csvBytes))
	}

	// Import CSV into a new collection.
	csvIn := "Title,Estimate,Active,Due\nAlpha,12,true,2026-07-01\nBeta,8,false,2026-07-02\n"
	impRes, err := env.svc.ImportCollectionCSV(ctx, ImportCSVInput{
		WorkspaceID: env.wsID, Title: "Imported Tasks", ActorID: env.userID, CSVData: []byte(csvIn),
	})
	if err != nil || impRes.ImportedRows != 2 || impRes.CreatedProps != 3 {
		t.Fatalf("ImportCollectionCSV failed: %+v err=%v", impRes, err)
	}
	impProj, err := env.svc.ProjectView(ctx, ProjectViewInput{WorkspaceID: env.wsID, CollectionID: impRes.Collection.ID})
	if err != nil || len(impProj.Rows) != 2 {
		t.Fatalf("ProjectView imported collection failed: %+v err=%v", impProj, err)
	}

	// Clean up template
	newName := "Bug Template"
	if _, err := env.svc.UpdateTemplate(ctx, env.wsID, tpl.ID, UpdateTemplateInput{Name: &newName}); err != nil {
		t.Fatal(err)
	}
	if err := env.svc.DeleteTemplate(ctx, env.wsID, tpl.ID); err != nil {
		t.Fatal(err)
	}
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

func TestCSVImportPercentDateRangeAutoSelectAndRowErrors(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	csvBody := strings.Join([]string{
		"Title,Progress,Window",
		"Launch,75%,2026-01-01 → 2026-01-05",
		"Negative,-12.5%,2026-02-01..2026-02-03",
		"Zero,0%,2026-03-01",
	}, "\n")
	res, err := env.svc.ImportCollectionCSV(ctx, ImportCSVInput{
		WorkspaceID: env.wsID,
		Title:       "CSV Parity",
		ActorID:     env.userID,
		CSVData:     []byte(csvBody),
	})
	if err != nil {
		t.Fatalf("ImportCollectionCSV new: %v", err)
	}
	if res.ImportedRows != 3 || res.SkippedRows != 0 || len(res.RowErrors) != 0 {
		t.Fatalf("unexpected import result: %+v", res)
	}

	props, err := env.svc.ListProperties(ctx, env.wsID, res.Collection.ID)
	if err != nil {
		t.Fatal(err)
	}
	var progProp, winProp store.Property
	for _, p := range props {
		if p.Name == "Progress" {
			progProp = p
		} else if p.Name == "Window" {
			winProp = p
		}
	}
	if progProp.ID == "" || winProp.ID == "" {
		t.Fatalf("missing inferred properties: %+v", props)
	}
	if progProp.Type != PropNumber || !strings.Contains(progProp.Config, `"percent"`) {
		t.Fatalf("Progress inferred = %+v, want number+percent", progProp)
	}
	if winProp.Type != PropDate {
		t.Fatalf("Window inferred = %+v, want date", winProp)
	}

	// Verify existing collection percent, bare ratio, unseen select option, and RowErrors on invalid row.
	pctColl, _, err := env.svc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: env.wsID, Name: "Pct Target", RowIDPrefix: "PCT", CreatedBy: env.userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pctProp, err := env.svc.CreateProperty(ctx, env.wsID, pctColl.ID, "Pct", PropNumber, `{"number_format":"percent"}`)
	if err != nil {
		t.Fatal(err)
	}
	res2, err := env.svc.ImportCollectionCSV(ctx, ImportCSVInput{
		WorkspaceID:  env.wsID,
		CollectionID: pctColl.ID,
		ActorID:      env.userID,
		CSVData:      []byte("Title,Pct,Priority\nOne,42%,Critical\nTwo,0.42,High\nBad,1_000,Low\n"),
	})
	if err != nil {
		t.Fatalf("ImportCollectionCSV existing: %v", err)
	}
	if res2.ImportedRows != 2 || res2.SkippedRows != 1 || len(res2.RowErrors) != 1 || res2.RowErrors[0].Row != 3 || res2.RowErrors[0].Column != "Pct" {
		t.Fatalf("unexpected existing import result: %+v", res2)
	}
	proj, err := env.svc.ProjectView(ctx, ProjectViewInput{WorkspaceID: env.wsID, CollectionID: pctColl.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(proj.Rows) != 2 {
		t.Fatalf("expected 2 rows, got %d", len(proj.Rows))
	}
	if proj.Rows[0].Cells[pctProp.ID].Display != "42%" || proj.Rows[1].Cells[pctProp.ID].Display != "42%" {
		t.Fatalf("unexpected percent displays: %q vs %q", proj.Rows[0].Cells[pctProp.ID].Display, proj.Rows[1].Cells[pctProp.ID].Display)
	}

	// Verify specific csvValueToJSON row_errors reasons and ErrInvalidCellValue wrapping.
	errColl, _, err := env.svc.CreateCollection(ctx, store.CreateCollectionInput{
		WorkspaceID: env.wsID, Name: "Typed Errors", RowIDPrefix: "ERR", CreatedBy: env.userID,
	})
	if err != nil {
		t.Fatal(err)
	}
	boolProp, err := env.svc.CreateProperty(ctx, env.wsID, errColl.ID, "Checked", PropCheckbox, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	numProp, err := env.svc.CreateProperty(ctx, env.wsID, errColl.ID, "Amount", PropNumber, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	dateProp, err := env.svc.CreateProperty(ctx, env.wsID, errColl.ID, "Deadline", PropDate, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		prop store.Property
		val  string
		want string
	}{
		{boolProp, "maybe", "invalid boolean (expected true/false)"},
		{numProp, "abc", "invalid number"},
		{dateProp, "not-a-date", "invalid date (expected YYYY-MM-DD)"},
	} {
		_, cerr := csvValueToJSON(tc.prop, tc.val)
		if !errors.Is(cerr, ErrInvalidCellValue) || !strings.Contains(cerr.Error(), tc.want) {
			t.Fatalf("csvValueToJSON(%s, %q) = %v, want ErrInvalidCellValue containing %q", tc.prop.Type, tc.val, cerr, tc.want)
		}
	}
	resErrs, err := env.svc.ImportCollectionCSV(ctx, ImportCSVInput{
		WorkspaceID:  env.wsID,
		CollectionID: errColl.ID,
		ActorID:      env.userID,
		CSVData:      []byte("Title,Checked,Amount,Deadline\nR1,maybe,1,2026-01-01\nR2,true,abc,2026-01-01\nR3,true,1,not-a-date\n"),
	})
	if err != nil {
		t.Fatalf("ImportCollectionCSV typed errors: %v", err)
	}
	if resErrs.ImportedRows != 0 || resErrs.SkippedRows != 3 || len(resErrs.RowErrors) != 3 {
		t.Fatalf("expected 3 row errors, got %+v", resErrs)
	}
	if !strings.Contains(resErrs.RowErrors[0].Reason, "invalid boolean (expected true/false)") ||
		!strings.Contains(resErrs.RowErrors[1].Reason, "invalid number") ||
		!strings.Contains(resErrs.RowErrors[2].Reason, "invalid date (expected YYYY-MM-DD)") {
		t.Fatalf("unexpected row error reasons: %+v", resErrs.RowErrors)
	}
}

func TestPropertyRenameFormulaRewriteDependenciesAndDeletePruning(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	scoreProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Score", PropNumber, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Score", PropNumber, `{}`); !errors.Is(err, ErrDuplicateProperty) {
		t.Fatalf("expected ErrDuplicateProperty, got %v", err)
	}
	formulaProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Double", PropFormula, `{"expression":"prop(\"Score\") * 2"}`)
	if err != nil {
		t.Fatal(err)
	}

	views, err := env.svc.ListViews(ctx, env.wsID, env.coll.ID)
	if err != nil || len(views) == 0 {
		t.Fatal(err)
	}
	fgJSON, _ := json.Marshal(FilterGroup{Op: "and", Rules: []FilterNode{{Rule: &FilterRule{PropertyID: scoreProp.ID, Op: "gt", Value: "0"}}}})
	sortsJSON, _ := json.Marshal([]SortRule{{PropertyID: scoreProp.ID, Dir: "desc"}})
	aggsJSON, _ := json.Marshal(map[string]string{scoreProp.ID: "sum"})
	voJSON, _ := json.Marshal(map[string]any{"date_property_id": scoreProp.ID})
	fgStr, sStr, aStr, voStr := string(fgJSON), string(sortsJSON), string(aggsJSON), string(voJSON)
	if _, err := env.svc.UpdateViewConfig(ctx, env.wsID, views[0].ID, store.UpdateViewConfigInput{
		Filters:           &fgStr,
		Sorts:             &sStr,
		GroupByPropertyID: &scoreProp.ID,
		CoverPropertyID:   &scoreProp.ID,
		Aggregations:      &aStr,
		ViewOptions:       &voStr,
	}); err != nil {
		t.Fatalf("UpdateViewConfig: %v", err)
	}

	defJSON, _ := json.Marshal(map[string]any{scoreProp.ID: 5})
	tpl, err := env.svc.CreateTemplate(ctx, CreateTemplateInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Name: "Scored", DefaultValues: string(defJSON),
	})
	if err != nil {
		t.Fatal(err)
	}

	deps, err := env.svc.InspectPropertyDependencies(ctx, env.wsID, env.coll.ID, scoreProp.ID)
	if err != nil {
		t.Fatalf("InspectPropertyDependencies: %v", err)
	}
	if !deps.HasImpact || len(deps.Formulas) != 1 || len(deps.Views) != 1 || len(deps.Templates) != 1 {
		t.Fatalf("unexpected dependencies: %+v", deps)
	}

	updRes, err := env.svc.UpdateProperty(ctx, UpdatePropertyInput{
		WorkspaceID: env.wsID, PropertyID: scoreProp.ID, Name: "Points",
	})
	if err != nil {
		t.Fatalf("UpdateProperty rename: %v", err)
	}
	if updRes.UpdatedFormulas != 1 {
		t.Fatalf("UpdatedFormulas = %d, want 1", updRes.UpdatedFormulas)
	}
	reloadedFormula, err := env.store.GetPropertyByID(ctx, env.wsID, formulaProp.ID)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(reloadedFormula.Config, `prop(\"Points\")`) {
		t.Fatalf("formula config not rewritten: %s", reloadedFormula.Config)
	}

	if err := env.svc.DeleteProperty(ctx, env.wsID, scoreProp.ID); err != nil {
		t.Fatalf("DeleteProperty: %v", err)
	}
	viewsAfter, _ := env.svc.ListViews(ctx, env.wsID, env.coll.ID)
	va := viewsAfter[0]
	if va.GroupByPropertyID != nil || va.CoverPropertyID != nil || strings.Contains(va.Filters, scoreProp.ID) || strings.Contains(va.Sorts, scoreProp.ID) || strings.Contains(va.Aggregations, scoreProp.ID) || strings.Contains(va.ViewOptions, scoreProp.ID) {
		t.Fatalf("dangling references not pruned from view: %+v", va)
	}
	tplAfter, _ := env.store.GetCollectionTemplateByID(ctx, env.wsID, tpl.ID)
	if strings.Contains(tplAfter.DefaultValues, scoreProp.ID) {
		t.Fatalf("dangling reference not pruned from template: %s", tplAfter.DefaultValues)
	}
}

func TestCheckboxNullCoalesceSort(t *testing.T) {
	env := newDBTestEnv(t)
	ctx := context.Background()

	chkProp, err := env.svc.CreateProperty(ctx, env.wsID, env.coll.ID, "Verified", PropCheckbox, `{}`)
	if err != nil {
		t.Fatal(err)
	}
	rNil, err := env.svc.CreateRow(ctx, CreateRowInput{WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Untouched", ActorID: env.userID})
	if err != nil {
		t.Fatal(err)
	}
	rFalse, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Unchecked", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{chkProp.ID: json.RawMessage(`false`)},
	})
	if err != nil {
		t.Fatal(err)
	}
	rTrue, err := env.svc.CreateRow(ctx, CreateRowInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, Title: "Checked", ActorID: env.userID,
		InitialValues: map[string]json.RawMessage{chkProp.ID: json.RawMessage(`true`)},
	})
	if err != nil {
		t.Fatal(err)
	}

	projDesc, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, SortBy: chkProp.ID, SortDir: SortDesc,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(projDesc.Rows) != 3 || projDesc.Rows[0].PageID != rTrue.Page.ID {
		t.Fatalf("expected Checked first on DESC, got %+v", projDesc.Rows)
	}
	// On ASC, Untouched (nil -> 0) and Unchecked (false -> 0) must both precede Checked (true -> 1).
	projAsc, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, SortBy: chkProp.ID, SortDir: SortAsc,
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(projAsc.Rows) != 3 || projAsc.Rows[2].PageID != rTrue.Page.ID {
		t.Fatalf("expected Checked last on ASC (after nil & false), got %+v", projAsc.Rows)
	}
	// Also verify in-memory search+sort path matches!
	projMem, err := env.svc.ProjectView(ctx, ProjectViewInput{
		WorkspaceID: env.wsID, CollectionID: env.coll.ID, SortBy: chkProp.ID, SortDir: SortAsc, SearchQuery: "e",
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(projMem.Rows) != 3 || projMem.Rows[2].PageID != rTrue.Page.ID {
		t.Fatalf("in-memory checkbox ASC expected Checked last, got %+v", projMem.Rows)
	}
	_ = rNil
	_ = rFalse
}
