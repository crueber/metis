package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestMigration0015DatabaseParity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "pre0015.db")

	rawDB, err := sql.Open("sqlite", fmt.Sprintf("file:%s?_pragma=busy_timeout(5000)&_pragma=journal_mode(WAL)", filepath.ToSlash(dbPath)))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);`); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}

	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, "PRAGMA foreign_keys = OFF;"); err != nil {
		_ = rawDB.Close()
		t.Fatal(err)
	}
	for _, m := range mFiles {
		if m.version >= 15 {
			continue
		}
		tx, err := rawDB.BeginTx(ctx, nil)
		if err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, m.content); err != nil {
			_ = tx.Rollback()
			_ = rawDB.Close()
			t.Fatalf("apply pre-0015 migration %s: %v", m.name, err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			_ = tx.Rollback()
			_ = rawDB.Close()
			t.Fatal(err)
		}
		if err := tx.Commit(); err != nil {
			_ = rawDB.Close()
			t.Fatal(err)
		}
	}

	// Seed pre-0015 user/workspace/collection/property/view/view_config to verify preservation.
	uid := ids.New()
	wsID := ids.New()
	memID := ids.New()
	pageID := ids.New()
	collID := ids.New()
	propID := ids.New()
	viewID := ids.New()
	nowStr := formatTime(time.Unix(1700000000, 0).UTC())
	for _, stmt := range []struct {
		q    string
		args []any
	}{
		{`INSERT INTO app_user (id, email, display_name, created_at) VALUES (?, 'u@local.metis', 'User', ?);`, []any{uid, nowStr}},
		{`INSERT INTO workspace (id, slug, name, kind, created_at, updated_at) VALUES (?, 'ws0015', 'WS', 'local', ?, ?);`, []any{wsID, nowStr, nowStr}},
		{`INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'owner', ?, ?);`, []any{memID, wsID, uid, nowStr, nowStr}},
		{`INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, created_by, updated_by, created_at, updated_at) VALUES (?, ?, 'collection', 'Tracker', 'tracker', 0, 'V', ?, ?, ?, ?);`, []any{pageID, wsID, uid, uid, nowStr, nowStr}},
		{`INSERT INTO collection (id, workspace_id, page_id, name, created_at, updated_at) VALUES (?, ?, ?, 'Tracker', ?, ?);`, []any{collID, wsID, pageID, nowStr, nowStr}},
		{`INSERT INTO property (id, workspace_id, collection_id, name, type, config, position, created_at, updated_at) VALUES (?, ?, ?, 'Title', 'title', '{}', '0001', ?, ?);`, []any{propID, wsID, collID, nowStr, nowStr}},
		{`INSERT INTO view (id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at) VALUES (?, ?, ?, 'Table', 'table', 'table', '0001', ?, ?, ?);`, []any{viewID, wsID, collID, uid, nowStr, nowStr}},
		{`INSERT INTO view_config (view_id, workspace_id, filters, sorts, visible_property_ids, updated_at) VALUES (?, ?, '[]', '[]', '[]', ?);`, []any{viewID, wsID, nowStr}},
	} {
		if _, err := rawDB.ExecContext(ctx, stmt.q, stmt.args...); err != nil {
			_ = rawDB.Close()
			t.Fatalf("seed pre-0015: %v", err)
		}
	}
	_ = rawDB.Close()

	st, err := Open(ctx, tmpDir, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open applying 0015: %v", err)
	}
	defer st.Close()

	rep, err := st.DoctorVerify(ctx)
	if err != nil || !rep.IntegrityOK || !rep.ChecksumsOK || !rep.SchemaOK {
		t.Fatalf("DoctorVerify failed after 0015: %+v err=%v", rep, err)
	}

	// Verify all 20 property types can be created and persisted.
	all20 := []string{
		"text", "number", "select", "status", "date", "person", "checkbox",
		"multi_select", "url", "email", "phone", "files",
		"created_time", "created_by", "last_edited_time", "last_edited_by",
		"relation", "rollup", "formula",
	}
	for i, pt := range all20 {
		pr, err := st.CreateProperty(ctx, wsID, collID, fmt.Sprintf("Prop_%d_%s", i, pt), pt, `{}`)
		if err != nil || pr.Type != pt {
			t.Fatalf("CreateProperty(%s) failed: %+v err=%v", pt, pr, err)
		}
	}

	// Verify all 6 view kinds can be created & UpdateViewConfig persists Aggregations & ViewOptions.
	for _, vk := range []string{"board", "list", "calendar", "gallery", "timeline"} {
		v, err := st.CreateView(ctx, wsID, collID, "View "+vk, vk, uid)
		if err != nil || v.Kind != vk {
			t.Fatalf("CreateView(%s) failed: %+v err=%v", vk, v, err)
		}
		aggs := `{"` + propID + `":"count"}`
		opts := `{"date_property_id":"` + propID + `"}`
		updated, err := st.UpdateViewConfig(ctx, wsID, v.ID, UpdateViewConfigInput{
			Aggregations: &aggs,
			ViewOptions:  &opts,
		}, time.Unix(1700000100, 0).UTC())
		if err != nil || updated.Aggregations != aggs || updated.ViewOptions != opts {
			t.Fatalf("UpdateViewConfig(%s) failed: %+v err=%v", vk, updated, err)
		}
	}

	// Existing seeded view must have default '{}' aggregations & view_options.
	origView, err := st.GetViewByID(ctx, wsID, viewID)
	if err != nil || origView.Aggregations != "{}" || origView.ViewOptions != "{}" {
		t.Fatalf("seeded view after 0015 mismatch: %+v err=%v", origView, err)
	}
}

func TestTwoWayRowRelationSyncBatchLoadAndSortProjections(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700001000, 0).UTC()

	collA, _, err := st.CreateCollection(ctx, CreateCollectionInput{WorkspaceID: ws.ID, Name: "Projects", Template: "blank", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	collB, _, err := st.CreateCollection(ctx, CreateCollectionInput{WorkspaceID: ws.ID, Name: "Tasks", Template: "blank", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	// Create 2-way relation properties A -> B and B -> A.
	relAtoB, err := st.CreateProperty(ctx, ws.ID, collA.ID, "Tasks", "relation", `{"target_collection_id":"`+collB.ID+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	relBtoA, err := st.CreateProperty(ctx, ws.ID, collB.ID, "Project", "relation", `{"target_collection_id":"`+collA.ID+`","synced_property_id":"`+relAtoB.ID+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateProperty(ctx, ws.ID, relAtoB.ID, "", `{"target_collection_id":"`+collB.ID+`","synced_property_id":"`+relBtoA.ID+`"}`, ""); err != nil {
		t.Fatal(err)
	}

	// Additional rich property types on Projects for sort projection + FTS verification.
	tagsProp, err := st.CreateProperty(ctx, ws.ID, collA.ID, "Tags", "multi_select", `{"options":[{"id":"be","label":"Backend"},{"id":"fe","label":"Frontend"}]}`)
	if err != nil {
		t.Fatal(err)
	}
	urlProp, err := st.CreateProperty(ctx, ws.ID, collA.ID, "Website", "url", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	filesProp, err := st.CreateProperty(ctx, ws.ID, collA.ID, "Attachments", "files", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	winProp, err := st.CreateProperty(ctx, ws.ID, collA.ID, "Window", "date", `{}`)
	if err != nil {
		t.Fatal(err)
	}

	proj1, err := st.CreateCollectionRow(ctx, ws.ID, collA.ID, "Apollo", owner.ID, map[string]string{
		tagsProp.ID:  `["be","fe"]`,
		urlProp.ID:   `"HTTPS://Example.COM/Apollo"`,
		filesProp.ID: `[{"id":"f1","name":"roadmap.pdf"}]`,
		winProp.ID:   `{"start":"2026-01-01","end":"2026-01-15"}`,
	}, now)
	if err != nil {
		t.Fatal(err)
	}
	if got := proj1.Values[tagsProp.ID].SortText; got == nil || *got != "Backend, Frontend" {
		t.Fatalf("multi_select SortText mismatch: %+v", proj1.Values[tagsProp.ID])
	}
	if got := proj1.Values[urlProp.ID].SortText; got == nil || *got != "https://example.com/apollo" {
		t.Fatalf("url SortText mismatch: %+v", proj1.Values[urlProp.ID])
	}
	if got := proj1.Values[filesProp.ID].SortText; got == nil || *got != "roadmap.pdf" {
		t.Fatalf("files SortText mismatch: %+v", proj1.Values[filesProp.ID])
	}
	if gotTS, gotTxt := proj1.Values[winProp.ID].SortTS, proj1.Values[winProp.ID].SortText; gotTS == nil || *gotTS != "2026-01-01" || gotTxt == nil || *gotTxt != "2026-01-01..2026-01-15" {
		t.Fatalf("date range projection mismatch: %+v", proj1.Values[winProp.ID])
	}

	task1, err := st.CreateCollectionRow(ctx, ws.ID, collB.ID, "Build API", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	task2, err := st.CreateCollectionRow(ctx, ws.ID, collB.ID, "Write Docs", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}

	// Link proj1 -> [task1, task2] via SetRowValues. Must sync reverse B -> A on both task1 & task2!
	if _, _, err := st.SetRowValues(ctx, ws.ID, proj1.Page.ID, owner.ID, []RowValuePatch{
		{PropertyID: relAtoB.ID, Value: `["` + task1.Page.ID + `","` + task2.Page.ID + `"]`},
	}, now.Add(time.Second)); err != nil {
		t.Fatalf("SetRowValues relation: %v", err)
	}

	rels, err := st.ListRowRelationsBySources(ctx, ws.ID, []string{proj1.Page.ID, task1.Page.ID, task2.Page.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(rels) != 4 {
		t.Fatalf("expected 4 row_relation rows (2 forward + 2 reverse), got %d: %+v", len(rels), rels)
	}

	batchVals, err := st.ListRowCellValuesForPages(ctx, ws.ID, []string{proj1.Page.ID, task1.Page.ID, task2.Page.ID})
	if err != nil {
		t.Fatal(err)
	}
	var task1RevCell *RowCellValue
	for i := range batchVals[task1.Page.ID] {
		if batchVals[task1.Page.ID][i].PropertyID == relBtoA.ID {
			task1RevCell = &batchVals[task1.Page.ID][i]
		}
	}
	if task1RevCell == nil || task1RevCell.Value != `["`+proj1.Page.ID+`"]` || task1RevCell.SortText == nil || *task1RevCell.SortText != "Apollo" {
		t.Fatalf("expected synced reverse cell on task1, got %+v", task1RevCell)
	}

	// Search by relation target title ("Build") or multi_select label ("Backend") or file ("roadmap").
	for _, q := range []string{"Backend", "roadmap", "Build"} {
		res, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: q})
		if err != nil || len(res.Hits) == 0 {
			t.Fatalf("expected FTS hit for %q, got %+v err=%v", q, res, err)
		}
	}

	// Unlink task1 via UpsertRowCellValueTx (keeping only task2).
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, uerr := st.UpsertRowCellValueTx(ctx, tx, ws.ID, proj1.Page.ID, relAtoB.ID, `["`+task2.Page.ID+`"]`, nil, nil, nil, 0, "", owner.ID, now.Add(2*time.Second))
		return uerr
	}); err != nil {
		t.Fatalf("UpsertRowCellValueTx relation: %v", err)
	}

	t1Cells, err := st.ListRowCellValues(ctx, ws.ID, task1.Page.ID)
	if err != nil {
		t.Fatal(err)
	}
	if c := t1Cells[relBtoA.ID]; c.Value != "[]" || c.SortText != nil {
		t.Fatalf("expected task1 reverse relation cleared, got %+v", c)
	}

	// Non-existent target row must fail with ErrNotFound.
	if _, _, err := st.SetRowValues(ctx, ws.ID, proj1.Page.ID, owner.ID, []RowValuePatch{
		{PropertyID: relAtoB.ID, Value: `["` + ids.New() + `"]`},
	}, now.Add(3*time.Second)); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for missing relation target, got %v", err)
	}
}

func TestCollectionTemplateCRUDAndDefaultExclusivity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	coll, _, err := st.CreateCollection(ctx, CreateCollectionInput{WorkspaceID: ws.ID, Name: "Bugs", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700002000, 0).UTC()
	t1, err := st.CreateCollectionTemplate(ctx, CreateCollectionTemplateInput{
		WorkspaceID:   ws.ID,
		CollectionID:  coll.ID,
		Name:          "Bug Report",
		Icon:          "bug",
		DefaultValues: `{"severity":"high"}`,
		BlocksJSON:    `[{"type":"heading","text":"Repro Steps"}]`,
		IsDefault:     true,
		CreatedBy:     &owner.ID,
		Now:           now,
	})
	if err != nil || !t1.IsDefault {
		t.Fatalf("CreateCollectionTemplate t1: %+v err=%v", t1, err)
	}

	t2, err := st.CreateCollectionTemplate(ctx, CreateCollectionTemplateInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		Name:         "Feature Spec",
		IsDefault:    true,
		CreatedBy:    &owner.ID,
		Now:          now.Add(time.Second),
	})
	if err != nil || !t2.IsDefault {
		t.Fatalf("CreateCollectionTemplate t2: %+v err=%v", t2, err)
	}

	// Only t2 may be default now.
	t1Reload, err := st.GetCollectionTemplateByID(ctx, ws.ID, t1.ID)
	if err != nil || t1Reload.IsDefault {
		t.Fatalf("expected t1.IsDefault=false after t2 created as default, got %+v err=%v", t1Reload, err)
	}
	defTpl, err := st.GetDefaultCollectionTemplate(ctx, ws.ID, coll.ID)
	if err != nil || defTpl.ID != t2.ID {
		t.Fatalf("expected default template t2 (%s), got %+v err=%v", t2.ID, defTpl, err)
	}

	// Update t1 back to default; t2 must clear.
	isTrue := true
	newName := "Critical Bug"
	if _, err := st.UpdateCollectionTemplate(ctx, ws.ID, t1.ID, UpdateCollectionTemplateInput{
		Name:      &newName,
		IsDefault: &isTrue,
		Now:       now.Add(2 * time.Second),
	}); err != nil {
		t.Fatal(err)
	}
	defTpl2, err := st.GetDefaultCollectionTemplate(ctx, ws.ID, coll.ID)
	if err != nil || defTpl2.ID != t1.ID || defTpl2.Name != "Critical Bug" {
		t.Fatalf("expected t1 as default after UpdateCollectionTemplate, got %+v err=%v", defTpl2, err)
	}

	list, err := st.ListCollectionTemplates(ctx, ws.ID, coll.ID)
	if err != nil || len(list) != 2 {
		t.Fatalf("expected 2 templates, got %d err=%v", len(list), err)
	}

	if err := st.DeleteCollectionTemplateSoft(ctx, ws.ID, t1.ID, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.GetDefaultCollectionTemplate(ctx, ws.ID, coll.ID); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for default template after soft delete, got %v", err)
	}
}

func TestCompoundFilterGroupsAndMultiColumnSortPagination(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	coll, _, err := st.CreateCollection(ctx, CreateCollectionInput{WorkspaceID: ws.ID, Name: "Backlog", Template: "tasks", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	var statusID, dueID string
	for _, p := range props {
		if p.Type == "status" {
			statusID = p.ID
		} else if p.Type == "date" {
			dueID = p.ID
		}
	}
	scoreProp, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Score", "number", `{}`)
	if err != nil {
		t.Fatal(err)
	}
	tagsProp, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Tags", "multi_select", `{"options":[{"id":"ops","label":"Ops"},{"id":"sec","label":"Security"}]}`)
	if err != nil {
		t.Fatal(err)
	}

	base := time.Unix(1700003000, 0).UTC()
	seed := []struct {
		title  string
		status string
		score  string
		due    string
		tags   string
	}{
		{"Alpha", `"todo"`, `10`, `"2026-05-01"`, `["ops"]`},
		{"Beta", `"todo"`, `30`, `"2026-05-02"`, `["sec"]`},
		{"Gamma", `"doing"`, `30`, `"2026-05-03"`, `["ops","sec"]`},
		{"Delta", `"doing"`, `20`, ``, `[]`},
		{"Epsilon", `"done"`, `50`, `"2026-05-04"`, `["sec"]`},
	}
	for i, s := range seed {
		vals := map[string]string{
			statusID:    s.status,
			tagsProp.ID: s.tags,
		}
		if s.score != "" {
			vals[scoreProp.ID] = s.score
		}
		if s.due != "" {
			vals[dueID] = s.due
		}
		if _, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, s.title, owner.ID, vals, base.Add(time.Duration(i)*time.Second)); err != nil {
			t.Fatal(err)
		}
	}

	// Compound filter: (status == todo AND score >= 20) OR (tags contains "ops" AND due is_not_empty)
	// Matches: Beta (todo, 30), Alpha (ops, has due), Gamma (ops, has due). Excludes Delta (empty due) & Epsilon (done).
	ten := 20.0
	res, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		FilterGroup: &CollectionFilterGroup{
			Op: "or",
			Rules: []CollectionFilterNode{
				{Group: &CollectionFilterGroup{
					Op: "and",
					Rules: []CollectionFilterNode{
						{Rule: &CollectionFilterRule{PropertyID: statusID, PropertyType: "status", Op: "eq", Value: "todo"}},
						{Rule: &CollectionFilterRule{PropertyID: scoreProp.ID, PropertyType: "number", Op: "gte", NumValue: &ten}},
					},
				}},
				{Group: &CollectionFilterGroup{
					Op: "and",
					Rules: []CollectionFilterNode{
						{Rule: &CollectionFilterRule{PropertyID: tagsProp.ID, PropertyType: "multi_select", Op: "eq", MultiValues: []string{"ops"}}},
						{Rule: &CollectionFilterRule{PropertyID: dueID, PropertyType: "date", Op: "is_not_empty"}},
					},
				}},
			},
		},
		Sorts: []CollectionSortRule{
			{Kind: "number", PropertyID: scoreProp.ID, Dir: "desc"},
			{Kind: "title", Dir: "asc"},
		},
	})
	if err != nil {
		t.Fatalf("compound QueryCollectionRows failed: %v", err)
	}
	if len(res.Rows) != 3 {
		t.Fatalf("expected 3 rows, got %d", len(res.Rows))
	}
	// Score desc (30, 30, 10), tie broken by title asc (Beta before Gamma).
	if res.Rows[0].Page.Title != "Beta" || res.Rows[1].Page.Title != "Gamma" || res.Rows[2].Page.Title != "Alpha" {
		t.Fatalf("unexpected multi-sort order: %s, %s, %s", res.Rows[0].Page.Title, res.Rows[1].Page.Title, res.Rows[2].Page.Title)
	}

	// Verify depth > 3 is rejected.
	deep := &CollectionFilterGroup{
		Op: "and",
		Rules: []CollectionFilterNode{{Group: &CollectionFilterGroup{
			Op: "or",
			Rules: []CollectionFilterNode{{Group: &CollectionFilterGroup{
				Op: "and",
				Rules: []CollectionFilterNode{{Group: &CollectionFilterGroup{
					Op:    "or",
					Rules: []CollectionFilterNode{{Rule: &CollectionFilterRule{PropertyType: "title", Op: "eq", Value: "Alpha"}}},
				}}},
			}}},
		}}},
	}
	if _, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		FilterGroup:  deep,
	}); err == nil {
		t.Fatal("expected error for filter nesting depth > 3")
	}

	// Verify multi-sort cursor pagination over all 5 rows with limit=2 (2 + 2 + 1).
	var collected []string
	cursor := ""
	for {
		pageRes, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
			WorkspaceID:     ws.ID,
			CollectionID:    coll.ID,
			StatusOptionIDs: []string{"todo", "doing", "done"},
			Sorts: []CollectionSortRule{
				{Kind: "status", PropertyID: statusID, Dir: "asc"},
				{Kind: "number", PropertyID: scoreProp.ID, Dir: "desc"},
				{Kind: "title", Dir: "asc"},
			},
			Limit:  2,
			Cursor: cursor,
		})
		if err != nil {
			t.Fatalf("multi-sort paginate failed: %v", err)
		}
		for _, r := range pageRes.Rows {
			collected = append(collected, r.Page.Title)
		}
		if !pageRes.HasMore {
			break
		}
		cursor = pageRes.NextCursor
	}
	// Expected: todo (Beta 30, Alpha 10), doing (Gamma 30, Delta 20), done (Epsilon 50).
	wantOrder := []string{"Beta", "Alpha", "Gamma", "Delta", "Epsilon"}
	if strings.Join(collected, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("multi-sort paginated order mismatch: got %v, want %v", collected, wantOrder)
	}

	// Test is_empty + not_contains + date TSValue/TSUpper range.
	emptyDueRes, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		FilterGroup: &CollectionFilterGroup{
			Op: "and",
			Rules: []CollectionFilterNode{
				{Rule: &CollectionFilterRule{PropertyID: dueID, PropertyType: "date", Op: "is_empty"}},
			},
		},
	})
	if err != nil || len(emptyDueRes.Rows) != 1 || emptyDueRes.Rows[0].Page.Title != "Delta" {
		t.Fatalf("is_empty date mismatch: %+v err=%v", emptyDueRes.Rows, err)
	}

	dayStart := time.Date(2026, 5, 2, 0, 0, 0, 0, time.UTC)
	dayEnd := time.Date(2026, 5, 3, 0, 0, 0, 0, time.UTC)
	dateEqRes, err := st.QueryCollectionRows(ctx, QueryCollectionRowsInput{
		WorkspaceID:  ws.ID,
		CollectionID: coll.ID,
		FilterGroup: &CollectionFilterGroup{
			Op: "and",
			Rules: []CollectionFilterNode{
				{Rule: &CollectionFilterRule{PropertyID: dueID, PropertyType: "date", Op: "eq", TSValue: &dayStart, TSUpper: &dayEnd}},
				{Rule: &CollectionFilterRule{PropertyType: "title", Op: "not_contains", Value: "alpha"}},
			},
		},
	})
	if err != nil || len(dateEqRes.Rows) != 1 || dateEqRes.Rows[0].Page.Title != "Beta" {
		t.Fatalf("TSValue/TSUpper + not_contains mismatch: %+v err=%v", dateEqRes.Rows, err)
	}
}

func TestExportImportDuplicateMoveAndFingerprintParity(t *testing.T) {
	ctx := context.Background()
	tmpDir := t.TempDir()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, wsSrc, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	wsDst, err := st.CreateWorkspace(ctx, "dest-ws", "Dest WS", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700004000, 0).UTC()
	coll, hostPg, err := st.CreateCollection(ctx, CreateCollectionInput{WorkspaceID: wsSrc.ID, Name: "Roadmap", Template: "blank", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	props, err := st.ListProperties(ctx, wsSrc.ID, coll.ID)
	if err != nil {
		t.Fatal(err)
	}
	titlePropID := props[0].ID

	// Self-relation property + calendar view with compound filter, aggregations, view_options.
	relProp, err := st.CreateProperty(ctx, wsSrc.ID, coll.ID, "Depends On", "relation", `{"target_collection_id":"`+coll.ID+`"}`)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.UpdateProperty(ctx, wsSrc.ID, relProp.ID, "", `{"target_collection_id":"`+coll.ID+`","synced_property_id":"`+relProp.ID+`"}`, ""); err != nil {
		t.Fatal(err)
	}
	calView, err := st.CreateView(ctx, wsSrc.ID, coll.ID, "Calendar", "calendar", owner.ID)
	if err != nil {
		t.Fatal(err)
	}
	compoundFilter := `{"op":"and","rules":[{"rule":{"property_id":"` + titlePropID + `","op":"is_not_empty"}}]}`
	aggs := `{"` + titlePropID + `":"count"}`
	opts := `{"date_property_id":"` + titlePropID + `"}`
	if _, err := st.UpdateViewConfig(ctx, wsSrc.ID, calView.ID, UpdateViewConfigInput{
		Filters:      &compoundFilter,
		Aggregations: &aggs,
		ViewOptions:  &opts,
	}, now); err != nil {
		t.Fatal(err)
	}

	fpBefore, err := st.ContentFingerprint(ctx)
	if err != nil {
		t.Fatal(err)
	}
	tpl, err := st.CreateCollectionTemplate(ctx, CreateCollectionTemplateInput{
		WorkspaceID:   wsSrc.ID,
		CollectionID:  coll.ID,
		Name:          "Milestone",
		DefaultValues: `{"` + titlePropID + `":"New Milestone"}`,
		IsDefault:     true,
		CreatedBy:     &owner.ID,
		Now:           now,
	})
	if err != nil {
		t.Fatal(err)
	}
	fpAfterTpl, err := st.ContentFingerprint(ctx)
	if err != nil || fpAfterTpl == fpBefore {
		t.Fatalf("expected ContentFingerprint to change after CreateCollectionTemplate")
	}

	r1, err := st.CreateCollectionRow(ctx, wsSrc.ID, coll.ID, "Milestone 1", owner.ID, nil, now)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := st.CreateCollectionRow(ctx, wsSrc.ID, coll.ID, "Milestone 2", owner.ID, map[string]string{
		relProp.ID: `["` + r1.Page.ID + `"]`,
	}, now.Add(time.Second))
	if err != nil {
		t.Fatal(err)
	}
	fpAfterRel, err := st.ContentFingerprint(ctx)
	if err != nil || fpAfterRel == fpAfterTpl {
		t.Fatalf("expected ContentFingerprint to change after relation write")
	}

	// Verify ExportWorkspaceSnapshot + StreamWorkspaceExportJSON parity.
	snap, err := st.ExportWorkspaceSnapshot(ctx, wsSrc.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(snap.CollectionTemplates) != 1 || len(snap.RowRelations) != 2 {
		t.Fatalf("expected 1 template and 2 row_relations (2-way self-relation) in snapshot, got tpls=%d rels=%d", len(snap.CollectionTemplates), len(snap.RowRelations))
	}
	var streamedBuf bytes.Buffer
	if _, _, err := st.StreamWorkspaceExportJSON(ctx, wsSrc.ID, &streamedBuf, 10000); err != nil {
		t.Fatal(err)
	}
	var streamedSnap WorkspaceExport
	if err := json.Unmarshal(streamedBuf.Bytes(), &streamedSnap); err != nil {
		t.Fatalf("unmarshal streamed export: %v", err)
	}
	if len(streamedSnap.CollectionTemplates) != 1 || len(streamedSnap.RowRelations) != 2 {
		t.Fatalf("streamed export missing templates/relations: tpls=%d rels=%d", len(streamedSnap.CollectionTemplates), len(streamedSnap.RowRelations))
	}

	// Import snapshot into wsDst with fresh IDs and verify remapping.
	pageMap := make(map[string]string, len(snap.Pages))
	for _, p := range snap.Pages {
		pageMap[p.ID] = ids.New()
	}
	collMap := make(map[string]string, len(snap.Collections))
	for _, c := range snap.Collections {
		collMap[c.ID] = ids.New()
	}
	propMap := make(map[string]string, len(snap.Properties))
	for _, pr := range snap.Properties {
		propMap[pr.ID] = ids.New()
	}
	viewMap := make(map[string]string, len(snap.Views))
	for _, v := range snap.Views {
		viewMap[v.ID] = ids.New()
	}
	if _, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID:     wsDst.ID,
		ActorID:         owner.ID,
		Export:          &snap,
		PageIDMap:       pageMap,
		CollectionIDMap: collMap,
		PropertyIDMap:   propMap,
		ViewIDMap:       viewMap,
		Now:             now.Add(2 * time.Second),
	}); err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx: %v", err)
	}

	impCollID := collMap[coll.ID]
	impCalView, err := st.GetViewByID(ctx, wsDst.ID, viewMap[calView.ID])
	if err != nil || impCalView.Kind != "calendar" {
		t.Fatalf("imported calendar view mismatch: %+v err=%v", impCalView, err)
	}
	newTitlePropID := propMap[titlePropID]
	if !strings.Contains(impCalView.Filters, newTitlePropID) || !strings.Contains(impCalView.Aggregations, newTitlePropID) || !strings.Contains(impCalView.ViewOptions, newTitlePropID) {
		t.Fatalf("expected view_config property IDs remapped to %s: filters=%s aggs=%s opts=%s", newTitlePropID, impCalView.Filters, impCalView.Aggregations, impCalView.ViewOptions)
	}
	impRelProp, err := st.GetPropertyByID(ctx, wsDst.ID, propMap[relProp.ID])
	if err != nil || !strings.Contains(impRelProp.Config, impCollID) || !strings.Contains(impRelProp.Config, propMap[relProp.ID]) {
		t.Fatalf("expected imported relation config remapped: %+v err=%v", impRelProp, err)
	}
	impTpls, err := st.ListCollectionTemplates(ctx, wsDst.ID, impCollID)
	if err != nil || len(impTpls) != 1 || impTpls[0].ID == tpl.ID || !strings.Contains(impTpls[0].DefaultValues, newTitlePropID) {
		t.Fatalf("expected imported template with remapped default_values: %+v err=%v", impTpls, err)
	}
	impR2Rels, err := st.ListRowRelationsBySources(ctx, wsDst.ID, []string{pageMap[r2.Page.ID]})
	if err != nil || len(impR2Rels) != 1 || impR2Rels[0].TargetRowPageID != pageMap[r1.Page.ID] {
		t.Fatalf("expected imported row_relation remapped to new row IDs: %+v err=%v", impR2Rels, err)
	}

	// DuplicatePage on hostPg in wsSrc and verify templates, view_config, and self-relations are duplicated cleanly.
	dupPage, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  wsSrc.ID,
		SourcePageID: hostPg.ID,
		Title:        "Roadmap Copy",
		ActorID:      owner.ID,
		Now:          now.Add(3 * time.Second),
	})
	if err != nil {
		t.Fatalf("DuplicatePage: %v", err)
	}
	dupColl, err := st.GetCollectionByPageID(ctx, wsSrc.ID, dupPage.ID)
	if err != nil {
		t.Fatal(err)
	}
	dupTpls, err := st.ListCollectionTemplates(ctx, wsSrc.ID, dupColl.ID)
	if err != nil || len(dupTpls) != 1 {
		t.Fatalf("expected 1 duplicated template, got %+v err=%v", dupTpls, err)
	}
	dupRows, _, _, err := st.ListCollectionRows(ctx, wsSrc.ID, dupColl.ID, "", "", 10)
	if err != nil || len(dupRows) != 2 {
		t.Fatalf("expected 2 duplicated rows, got %d err=%v", len(dupRows), err)
	}
	dupRels, err := st.ListRowRelationsBySources(ctx, wsSrc.ID, []string{dupRows[0].Page.ID, dupRows[1].Page.ID})
	if err != nil || len(dupRels) != 2 {
		t.Fatalf("expected 2 duplicated row_relations (2-way self-relation), got %+v err=%v", dupRels, err)
	}
	for _, dr := range dupRels {
		if dr.TargetRowPageID == r1.Page.ID || dr.TargetRowPageID == r2.Page.ID {
			t.Fatalf("expected duplicated self-relation to target duplicated rows, not original %s", dr.TargetRowPageID)
		}
	}

	// MovePageToWorkspace: move hostPg to wsDst and verify collection_template + row_relation move cleanly.
	if _, err := st.MovePageToWorkspace(ctx, wsSrc.ID, wsDst.ID, hostPg.ID, owner.ID, now.Add(4*time.Second)); err != nil {
		t.Fatalf("MovePageToWorkspace: %v", err)
	}
	movedTpls, err := st.ListCollectionTemplates(ctx, wsDst.ID, coll.ID)
	if err != nil || len(movedTpls) != 1 {
		t.Fatalf("expected moved template in wsDst, got %+v err=%v", movedTpls, err)
	}
	movedRels, err := st.ListRowRelationsBySources(ctx, wsDst.ID, []string{r2.Page.ID})
	if err != nil || len(movedRels) != 1 || movedRels[0].WorkspaceID != wsDst.ID {
		t.Fatalf("expected moved row_relation in wsDst, got %+v err=%v", movedRels, err)
	}
}
