package store

import (
	"context"
	"database/sql"
	"errors"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestD3CollectionsPropertiesViewsConcurrentRowsAndTasks(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	assignee, err := st.CreateUser(ctx, "maya@local.metis", "hash", "Maya", false)
	if err != nil {
		t.Fatal(err)
	}

	coll, hostPage, err := st.CreateCollection(ctx, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Task Tracker",
		RowIDPrefix: "MET",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatalf("CreateCollection failed: %v", err)
	}
	if hostPage.Kind != "collection" || coll.RowIDPrefix != "MET" {
		t.Fatalf("unexpected collection/hostPage: %+v / %+v", coll, hostPage)
	}

	props, err := st.ListProperties(ctx, ws.ID, coll.ID)
	if err != nil || len(props) != 5 {
		t.Fatalf("expected 5 default properties, got %d (err=%v)", len(props), err)
	}
	propByName := make(map[string]Property)
	for _, p := range props {
		propByName[p.Name] = p
	}

	// Reject unsupported property type
	if _, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Bad", "unsupported_prop_type", `{}`); !errors.Is(err, ErrInvalidPropertyType) {
		t.Errorf("expected ErrInvalidPropertyType for unsupported_prop_type, got %v", err)
	}
	ptsProp, err := st.CreateProperty(ctx, ws.ID, coll.ID, "Points", "number", `{}`)
	if err != nil || ptsProp.Type != "number" {
		t.Fatalf("CreateProperty number failed: %+v err=%v", ptsProp, err)
	}

	views, err := st.ListViews(ctx, ws.ID, coll.ID)
	if err != nil || len(views) != 3 {
		t.Fatalf("expected 3 default views (Table/Board/List), got %d (err=%v)", len(views), err)
	}

	// Concurrent row creation MUST produce distinct sequential row_numbers 1..10
	now := time.Unix(1700000000, 0).UTC()
	var wg sync.WaitGroup
	errs := make(chan error, 10)
	codes := make(chan string, 10)
	for i := 0; i < 10; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			row, err := st.CreateCollectionRow(ctx, ws.ID, coll.ID, "Concurrent Task", owner.ID, map[string]string{
				propByName["Status"].ID:   `"todo"`,
				propByName["Priority"].ID: `"high"`,
				propByName["Owner"].ID:    `"` + assignee.ID + `"`,
				propByName["Due"].ID:      `"2026-12-01"`,
				ptsProp.ID:                `5`,
			}, now.Add(time.Duration(idx)*time.Second))
			if err != nil {
				errs <- err
				return
			}
			codes <- row.RowCode
		}(i)
	}
	wg.Wait()
	close(errs)
	close(codes)
	for err := range errs {
		t.Fatalf("concurrent CreateCollectionRow failed: %v", err)
	}
	seenCodes := make(map[string]bool)
	for c := range codes {
		if seenCodes[c] {
			t.Fatalf("duplicate row code %q under concurrent creation", c)
		}
		seenCodes[c] = true
	}
	if len(seenCodes) != 10 {
		t.Fatalf("expected 10 unique row codes, got %d", len(seenCodes))
	}

	// Verify ListCollectionRows + optimistic SetRowValues
	listed, _, _, err := st.ListCollectionRows(ctx, ws.ID, coll.ID, "", "", 50)
	if err != nil || len(listed) != 10 {
		t.Fatalf("ListCollectionRows failed: len=%d err=%v", len(listed), err)
	}
	firstRow := listed[0]
	statusPropID := propByName["Status"].ID
	staleVer := int64(99)
	if _, _, err := st.SetRowValues(ctx, ws.ID, firstRow.Page.ID, owner.ID, []RowValuePatch{{
		PropertyID:      statusPropID,
		Value:           `"doing"`,
		ExpectedVersion: &staleVer,
	}}, now); !errors.Is(err, ErrConflict) {
		t.Errorf("expected ErrConflict on stale property version, got %v", err)
	}
	curVer := firstRow.Values[statusPropID].Version
	newPageVer, cells, err := st.SetRowValues(ctx, ws.ID, firstRow.Page.ID, owner.ID, []RowValuePatch{{
		PropertyID:      statusPropID,
		Value:           `"doing"`,
		ExpectedVersion: &curVer,
	}}, now.Add(time.Minute))
	if err != nil || newPageVer != 2 || cells[statusPropID].Version != curVer+1 {
		t.Fatalf("SetRowValues failed: newPageVer=%d cells=%+v err=%v", newPageVer, cells, err)
	}

	// Verify ListUserAssignedTasks for Home My Tasks
	tasks, err := st.ListUserAssignedTasks(ctx, ws.ID, assignee.ID, 10)
	if err != nil || len(tasks) != 10 {
		t.Fatalf("ListUserAssignedTasks failed: len=%d err=%v", len(tasks), err)
	}
}

func TestD4ThreadsCommentsBacklinksAndSearchFTS5(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}

	pTarget, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Database Architecture",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	pSource, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Weekly Sync Notes",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()
	blockID := ids.New()
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          blockID,
			WorkspaceID: ws.ID,
			PageID:      pSource.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"SQLite WAL latency benchmark notes"}]}`,
			PlainText:   "SQLite WAL latency benchmark notes",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		if err := st.UpsertBlockFTSTx(ctx, tx, ws.ID, pSource.ID, blockID, pSource.Title, "SQLite WAL latency benchmark notes"); err != nil {
			return err
		}
		if err := st.RebuildPageFTSBodyTx(ctx, tx, ws.ID, pSource.ID); err != nil {
			return err
		}
		return st.ReplaceBlockPageLinksTx(ctx, tx, ws.ID, pSource.ID, blockID, []string{pTarget.ID})
	})
	if err != nil {
		t.Fatal(err)
	}

	// Threads & Comments
	op1 := "op-1"
	th, err := st.CreateThread(ctx, ws.ID, pTarget.ID, nil, `{}`, `[{"t":"text","v":"First comment"}]`, "First comment", owner.ID, &op1, now)
	if err != nil {
		t.Fatal(err)
	}
	op2 := "op-2"
	cm, replayed, err := st.CreateComment(ctx, ws.ID, th.ID, pTarget.ID, owner.ID, `[{"t":"text","v":"Reply text"}]`, "Reply text", &op2, now.Add(time.Second))
	if err != nil || replayed {
		t.Fatalf("CreateComment failed: replayed=%t err=%v", replayed, err)
	}
	cmReplay, replayed2, err := st.CreateComment(ctx, ws.ID, th.ID, pTarget.ID, owner.ID, `[{"t":"text","v":"Reply text"}]`, "Reply text", &op2, now.Add(2*time.Second))
	if err != nil || !replayed2 || cmReplay.ID != cm.ID {
		t.Fatalf("expected idempotent comment replay, replayed=%t err=%v", replayed2, err)
	}

	if _, err := st.SetThreadStatus(ctx, ws.ID, th.ID, "resolved", owner.ID, now.Add(3*time.Second)); err != nil {
		t.Fatal(err)
	}
	openCnt, err := st.CountOpenThreadsByPage(ctx, ws.ID, pTarget.ID)
	if err != nil || openCnt != 0 {
		t.Fatalf("expected 0 open threads after resolve, got %d (err=%v)", openCnt, err)
	}

	// Backlinks
	backlinks, err := st.ListBacklinks(ctx, ws.ID, pTarget.ID)
	if err != nil || len(backlinks) != 1 || backlinks[0].SourcePageID != pSource.ID {
		t.Fatalf("ListBacklinks mismatch: %+v err=%v", backlinks, err)
	}

	// Search FTS5 (title, body with <mark> snippet, filters, punctuation safety)
	res, err := st.SearchWorkspaceFTS(ctx, SearchQuery{
		WorkspaceID: ws.ID,
		Query:       "benchmark! (latency)",
		AuthorID:    owner.ID,
	})
	if err != nil || len(res.Hits) != 1 || res.Hits[0].PageID != pSource.ID || !strings.Contains(res.Hits[0].Snippet, "<mark>") {
		t.Fatalf("SearchWorkspaceFTS body match failed: %+v err=%v", res, err)
	}
	titleOnlyRes, err := st.SearchWorkspaceFTS(ctx, SearchQuery{
		WorkspaceID: ws.ID,
		Query:       "benchmark",
		TitleOnly:   true,
	})
	if err != nil || len(titleOnlyRes.Hits) != 0 {
		t.Fatalf("expected 0 hits for TitleOnly search on body-only term, got %+v err=%v", titleOnlyRes, err)
	}

	// Reindex search keeps results intact
	if err := st.ReindexWorkspaceSearch(ctx, ws.ID); err != nil {
		t.Fatalf("ReindexWorkspaceSearch failed: %v", err)
	}
	resAfter, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: ws.ID, Query: "Architecture"})
	if err != nil || len(resAfter.Hits) == 0 || resAfter.Hits[0].PageID != pTarget.ID {
		t.Fatalf("expected title hit after reindex, got %+v err=%v", resAfter, err)
	}
}

func TestExplainQueryPlanSixHotQueries(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	_, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}

	queries := []struct {
		name     string
		sql      string
		args     []any
		wantText string
	}{
		{
			name:     "page_tree_idx",
			sql:      `EXPLAIN QUERY PLAN SELECT id FROM page WHERE workspace_id = ? AND parent_page_id IS NULL AND deleted_at IS NULL ORDER BY order_key;`,
			args:     []any{ws.ID},
			wantText: "page_tree_idx",
		},
		{
			name:     "block_page_idx",
			sql:      `EXPLAIN QUERY PLAN SELECT id FROM block WHERE page_id = ? AND deleted_at IS NULL ORDER BY parent_block_id, order_key;`,
			args:     []any{"p1"},
			wantText: "block_page_idx",
		},
		{
			name:     "page_collection_idx",
			sql:      `EXPLAIN QUERY PLAN SELECT id FROM page WHERE collection_id = ? AND kind = 'row' AND deleted_at IS NULL ORDER BY order_key;`,
			args:     []any{"c1"},
			wantText: "page_collection_idx",
		},
		{
			name:     "row_values_text_idx",
			sql:      `EXPLAIN QUERY PLAN SELECT row_page_id FROM row_values WHERE property_id = ? AND sort_text = ?;`,
			args:     []any{"pr1", "u1"},
			wantText: "row_values_text_idx",
		},
		{
			name:     "thread_page_idx",
			sql:      `EXPLAIN QUERY PLAN SELECT id FROM thread WHERE page_id = ? AND status = 'open' AND deleted_at IS NULL ORDER BY created_at;`,
			args:     []any{"p1"},
			wantText: "thread_page_idx",
		},
		{
			name:     "block_fts_virtual_index",
			sql:      `EXPLAIN QUERY PLAN SELECT rowid FROM block_fts WHERE block_fts MATCH ?;`,
			args:     []any{`"metis"*`},
			wantText: "VIRTUAL TABLE INDEX",
		},
		{
			name:     "block_fts_join_block_rowid",
			sql:      `EXPLAIN QUERY PLAN SELECT id FROM block WHERE rowid = ? AND deleted_at IS NULL;`,
			args:     []any{1},
			wantText: "INTEGER PRIMARY KEY",
		},
		{
			name: "block_fts_join_cte_rowid",
			sql: `EXPLAIN QUERY PLAN
				WITH fts AS MATERIALIZED (
					SELECT rowid AS rid, snippet(block_fts, 0, '<mark>', '</mark>', '…', 18) AS snip, bm25(block_fts) AS rnk
					FROM block_fts WHERE block_fts MATCH ? ORDER BY rnk ASC LIMIT 250
				)
				SELECT p.id, b.id, fts.snip
				FROM fts
				CROSS JOIN block b NOT INDEXED ON b.rowid = fts.rid
				CROSS JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
				WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.archived_at IS NULL
				ORDER BY fts.rnk ASC LIMIT 20;`,
			args:     []any{`"metis"*`, ws.ID},
			wantText: "INTEGER PRIMARY KEY",
		},
	}

	for _, q := range queries {
		rows, err := st.Reader().QueryContext(ctx, q.sql, q.args...)
		if err != nil {
			t.Fatalf("%s query failed: %v", q.name, err)
		}
		var planLines []string
		for rows.Next() {
			var id, parent, notused int
			var detail string
			if err := rows.Scan(&id, &parent, &notused, &detail); err != nil {
				_ = rows.Close()
				t.Fatal(err)
			}
			planLines = append(planLines, detail)
		}
		_ = rows.Close()
		joined := strings.Join(planLines, " | ")
		if !strings.Contains(joined, q.wantText) {
			t.Errorf("%s: expected %q in query plan, got: %s", q.name, q.wantText, joined)
		}
	}
}
