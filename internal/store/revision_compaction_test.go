package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestListAllPageBlocksIncludesLiveAndDeleted(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "All Blocks Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	liveRootID := ids.New()
	deletedRootID := ids.New()
	liveChildID := ids.New()

	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		for _, b := range []Block{
			{
				ID:          liveRootID,
				WorkspaceID: ws.ID,
				PageID:      page.ID,
				Depth:       0,
				OrderKey:    "V",
				Type:        "paragraph",
				Props:       `{}`,
				PlainText:   "Live root",
				Version:     1,
				CreatedBy:   owner.ID,
				UpdatedBy:   owner.ID,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
			{
				ID:          deletedRootID,
				WorkspaceID: ws.ID,
				PageID:      page.ID,
				Depth:       0,
				OrderKey:    "W",
				Type:        "paragraph",
				Props:       `{}`,
				PlainText:   "Deleted root",
				Version:     1,
				CreatedBy:   owner.ID,
				UpdatedBy:   owner.ID,
				CreatedAt:   now,
				UpdatedAt:   now,
			},
			{
				ID:            liveChildID,
				WorkspaceID:   ws.ID,
				PageID:        page.ID,
				ParentBlockID: &liveRootID,
				Depth:         1,
				OrderKey:      "V",
				Type:          "paragraph",
				Props:         `{}`,
				PlainText:     "Live child",
				Version:       1,
				CreatedBy:     owner.ID,
				UpdatedBy:     owner.ID,
				CreatedAt:     now,
				UpdatedAt:     now,
			},
		} {
			if _, err := st.InsertBlockTx(ctx, tx, b); err != nil {
				return err
			}
		}
		return st.SoftDeleteBlockVersionedTx(ctx, tx, page.ID, deletedRootID, 2, owner.ID, now)
	})
	if err != nil {
		t.Fatal(err)
	}

	got, err := st.ListAllPageBlocks(ctx, page.ID)
	if err != nil {
		t.Fatalf("ListAllPageBlocks: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("expected 3 blocks (2 live + 1 deleted), got %d", len(got))
	}
	if got[0].ID != liveRootID || got[1].ID != deletedRootID || got[2].ID != liveChildID {
		t.Fatalf("unexpected block ordering: %+v", []string{got[0].ID, got[1].ID, got[2].ID})
	}
	if got[1].DeletedAt == nil {
		t.Fatalf("expected deleted block %s to have DeletedAt set", deletedRootID)
	}

	var txBlocks []Block
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		txBlocks, txErr = st.ListAllPageBlocksTx(ctx, tx, page.ID)
		return txErr
	}); err != nil {
		t.Fatal(err)
	}
	if len(txBlocks) != len(got) {
		t.Fatalf("ListAllPageBlocks len %d != ListAllPageBlocksTx len %d", len(got), len(txBlocks))
	}
	for i := range got {
		if got[i].ID != txBlocks[i].ID {
			t.Fatalf("order mismatch at %d: %s vs %s", i, got[i].ID, txBlocks[i].ID)
		}
	}
}

func TestImportDuplicateAndReindexCompactRevisionsAndPageFTS(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, srcWS, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	dstWS, err := st.CreateWorkspace(ctx, "dst-compact", "Destination Compact", owner.ID)
	if err != nil {
		t.Fatal(err)
	}

	srcPage, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: srcWS.ID,
		Title:       "CompactImportTitle",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	srcBlockID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          srcBlockID,
			WorkspaceID: srcWS.ID,
			PageID:      srcPage.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"UniqueImportedBodyToken"}]}`,
			PlainText:   "UniqueImportedBodyToken",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		if err := st.UpsertBlockFTSTx(ctx, tx, srcWS.ID, srcPage.ID, srcBlockID, srcPage.Title, "UniqueImportedBodyToken"); err != nil {
			return err
		}
		return st.RebuildPageFTSBodyTx(ctx, tx, srcWS.ID, srcPage.ID)
	}); err != nil {
		t.Fatal(err)
	}

	// SQLite page_fts.body must remain empty after RebuildPageFTSBodyTx.
	var srcBody string
	if err := st.Reader().QueryRowContext(ctx, `SELECT body FROM page_fts WHERE page_id = ?;`, srcPage.ID).Scan(&srcBody); err != nil {
		t.Fatal(err)
	}
	if srcBody != "" {
		t.Fatalf("expected empty page_fts.body after RebuildPageFTSBodyTx, got %q", srcBody)
	}

	// DuplicatePage must not populate block_revision.after.
	dupPage, err := st.DuplicatePage(ctx, DuplicatePageInput{
		WorkspaceID:  srcWS.ID,
		SourcePageID: srcPage.ID,
		Title:        "Dup Compact",
		ActorID:      owner.ID,
		Now:          now,
	})
	if err != nil {
		t.Fatalf("DuplicatePage: %v", err)
	}
	var nonNullAfter int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ? AND after IS NOT NULL;`, dupPage.ID).Scan(&nonNullAfter); err != nil {
		t.Fatal(err)
	}
	if nonNullAfter != 0 {
		t.Fatalf("expected 0 block_revision rows with non-NULL after on DuplicatePage, got %d", nonNullAfter)
	}

	// ImportWorkspaceSnapshotTx must write 0 block_revision rows and empty page_fts.body.
	exp, err := st.ExportWorkspaceSnapshot(ctx, srcWS.ID)
	if err != nil {
		t.Fatalf("ExportWorkspaceSnapshot: %v", err)
	}
	newPageID := ids.New()
	newBlockID := ids.New()
	var importBlocks []PreparedImportBlock
	for _, b := range exp.Blocks {
		if b.PageID != srcPage.ID {
			continue
		}
		importBlocks = append(importBlocks, PreparedImportBlock{
			SourceID:  b.ID,
			NewID:     newBlockID,
			NewPageID: newPageID,
			Depth:     b.Depth,
			OrderKey:  b.OrderKey,
			Type:      b.Type,
			Props:     b.Props,
			PlainText: b.PlainText,
			Version:   1,
		})
	}
	impRes, err := st.ImportWorkspaceSnapshotTx(ctx, ImportWorkspaceInput{
		WorkspaceID: dstWS.ID,
		ActorID:     owner.ID,
		Export: &WorkspaceExport{
			Pages:  []ExportPage{{ID: srcPage.ID, Kind: "doc", Title: srcPage.Title, Slug: srcPage.Slug, OrderKey: "V"}},
			Blocks: exp.Blocks,
		},
		PageIDMap:  map[string]string{srcPage.ID: newPageID},
		BlockIDMap: map[string]string{srcBlockID: newBlockID},
		Blocks:     importBlocks,
		Now:        now,
	})
	if err != nil {
		t.Fatalf("ImportWorkspaceSnapshotTx: %v", err)
	}
	if impRes.ImportedBlocks != 1 {
		t.Fatalf("expected 1 imported block, got %+v", impRes)
	}

	var impRevCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, newPageID).Scan(&impRevCount); err != nil {
		t.Fatal(err)
	}
	if impRevCount != 0 {
		t.Fatalf("expected 0 block_revision rows for freshly imported v1 page, got %d", impRevCount)
	}

	var impBody string
	if err := st.Reader().QueryRowContext(ctx, `SELECT body FROM page_fts WHERE page_id = ?;`, newPageID).Scan(&impBody); err != nil {
		t.Fatal(err)
	}
	if impBody != "" {
		t.Fatalf("expected empty page_fts.body on import, got %q", impBody)
	}

	// ReindexWorkspaceSearch preserves title-only page_fts and full block_fts search.
	if err := st.ReindexWorkspaceSearch(ctx, dstWS.ID); err != nil {
		t.Fatalf("ReindexWorkspaceSearch: %v", err)
	}
	if err := st.Reader().QueryRowContext(ctx, `SELECT body FROM page_fts WHERE page_id = ?;`, newPageID).Scan(&impBody); err != nil {
		t.Fatal(err)
	}
	if impBody != "" {
		t.Fatalf("expected empty page_fts.body after ReindexWorkspaceSearch, got %q", impBody)
	}

	titleHits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: dstWS.ID, Query: "CompactImportTitle", TitleOnly: true})
	if err != nil || len(titleHits.Hits) != 1 || titleHits.Hits[0].PageID != newPageID {
		t.Fatalf("expected title search hit after reindex, got %+v err=%v", titleHits, err)
	}
	bodyHits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: dstWS.ID, Query: "UniqueImportedBodyToken"})
	if err != nil || len(bodyHits.Hits) != 1 || bodyHits.Hits[0].PageID != newPageID {
		t.Fatalf("expected body search hit via block_fts after reindex, got %+v err=%v", bodyHits, err)
	}
}

func TestMigration0013CompactsRevisionsAndPageFTSAndVacuums(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "pre0013.db")
	ctx := context.Background()

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		rawDB.Close()
		t.Fatalf("load migrations: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);
	`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	for _, m := range mFiles {
		if m.version >= 13 {
			continue
		}
		if _, err := rawDB.ExecContext(ctx, m.content); err != nil {
			rawDB.Close()
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := rawDB.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			rawDB.Close()
			t.Fatalf("record migration %d: %v", m.version, err)
		}
	}

	nowStr := "2026-12-01T12:00:00.000Z"
	userID := ids.New()
	wsID := ids.New()
	untouchedPageID := ids.New()
	editedPageID := ids.New()
	deletedPageID := ids.New()
	editedBlockID := ids.New()

	if _, err := rawDB.ExecContext(ctx, `INSERT INTO app_user (id, email, display_name, oidc_tier) VALUES (?, 'owner@acme.test', 'Owner', 'metis_admin');`, userID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO workspace (id, slug, name, kind, owner_user_id) VALUES (?, 'acme', 'Acme', 'private', ?);`, wsID, userID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'owner', ?, ?);`, ids.New(), wsID, userID, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	// Untouched v1 page with 40 blocks and bloated v1 insert revisions + bloated page_fts.body.
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, version, created_by, updated_by, created_at, updated_at) VALUES (?, ?, 'doc', 'UntouchedV1Title', 'untouched-v1', 0, 'V', 1, ?, ?, ?, ?);`,
		untouchedPageID, wsID, userID, userID, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	bigText := strings.Repeat("CompactionBenchmarkPayload ", 120)
	for i := 0; i < 40; i++ {
		blkID := ids.New()
		okey := string(rune('A'+(i/26))) + string(rune('a'+(i%26)))
		pt := "UntouchedBodyToken " + bigText
		props := `{"text":[{"t":"text","v":"` + pt + `"}]}`
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at) VALUES (?, ?, ?, 0, ?, 'paragraph', ?, ?, 1, ?, ?, ?, ?);`,
			blkID, wsID, untouchedPageID, okey, props, pt, userID, userID, nowStr, nowStr); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO block_fts (block_id, page_id, workspace_id, title, body) VALUES (?, ?, ?, 'UntouchedV1Title', ?);`,
			blkID, untouchedPageID, wsID, pt); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
		afterJSON, _ := json.Marshal(Block{
			ID: blkID, WorkspaceID: wsID, PageID: untouchedPageID, OrderKey: okey,
			Type: "paragraph", Props: props, PlainText: pt, Version: 1,
		})
		if _, err := rawDB.ExecContext(ctx, `INSERT INTO block_revision (id, workspace_id, page_id, block_id, page_version, block_version, op, batch_id, actor_id, before, after, created_at) VALUES (?, ?, ?, ?, 1, 1, 'insert', ?, ?, NULL, ?, ?);`,
			ids.New(), wsID, untouchedPageID, blkID, ids.New(), userID, string(afterJSON), nowStr); err != nil {
			rawDB.Close()
			t.Fatal(err)
		}
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, 'UntouchedV1Title', ?);`,
		untouchedPageID, wsID, strings.Repeat("UntouchedBodyToken "+bigText, 20)); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	// Edited page (version 3) with v1 insert (after), v2 update_text (before + after), v3 delete (before + after).
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, version, created_by, updated_by, created_at, updated_at) VALUES (?, ?, 'doc', 'EditedHistoryTitle', 'edited-history', 0, 'W', 3, ?, ?, ?, ?);`,
		editedPageID, wsID, userID, userID, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, ?, 0, 'V', 'paragraph', '{}', 'EditedV2Text', 3, ?, ?, ?, ?, ?);`,
		editedBlockID, wsID, editedPageID, userID, userID, nowStr, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	v1After := `{"id":"` + editedBlockID + `","plain_text":"InitialV1Text","version":1}`
	v2Before := `{"id":"` + editedBlockID + `","plain_text":"InitialV1Text","version":1}`
	v2After := `{"id":"` + editedBlockID + `","plain_text":"EditedV2Text","version":2}`
	v3Before := `{"id":"` + editedBlockID + `","plain_text":"EditedV2Text","version":2}`
	v3After := `{"id":"` + editedBlockID + `","plain_text":"EditedV2Text","version":3}`
	batchID := ids.New()
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO block_revision (id, workspace_id, page_id, block_id, page_version, block_version, op, batch_id, actor_id, before, after, created_at) VALUES
		(?, ?, ?, ?, 1, 1, 'insert', ?, ?, NULL, ?, ?),
		(?, ?, ?, ?, 2, 2, 'update_text', ?, ?, ?, ?, ?),
		(?, ?, ?, ?, 3, 3, 'delete', ?, ?, ?, ?, ?);`,
		ids.New(), wsID, editedPageID, editedBlockID, batchID, userID, v1After, nowStr,
		ids.New(), wsID, editedPageID, editedBlockID, batchID, userID, v2Before, v2After, nowStr,
		ids.New(), wsID, editedPageID, editedBlockID, batchID, userID, v3Before, v3After, nowStr,
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, 'EditedHistoryTitle', 'bloated stale body text');`,
		editedPageID, wsID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	// Soft-deleted page should be excluded from rebuilt page_fts.
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, version, created_by, updated_by, created_at, updated_at, deleted_at) VALUES (?, ?, 'doc', 'TrashedPageTitle', 'trashed-page', 0, 'X', 1, ?, ?, ?, ?, ?);`,
		deletedPageID, wsID, userID, userID, nowStr, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, 'TrashedPageTitle', 'stale');`,
		deletedPageID, wsID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}

	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	beforeInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeSize := beforeInfo.Size()

	// Re-open with store.Open to apply Migration 0013 + automatic VACUUM + checkpoint.
	st, err := Open(ctx, tmpDir, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open after 0012 failed: %v", err)
	}
	defer st.Close()

	afterInfo, err := os.Stat(dbPath)
	if err != nil {
		t.Fatal(err)
	}
	afterSize := afterInfo.Size()
	if afterSize >= beforeSize {
		t.Fatalf("expected physical DB size to shrink after Migration 0013 + VACUUM: before=%d after=%d", beforeSize, afterSize)
	}

	// 1. Untouched v1 page's insert revisions were compacted away.
	var untouchedRevCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, untouchedPageID).Scan(&untouchedRevCount); err != nil {
		t.Fatal(err)
	}
	if untouchedRevCount != 0 {
		t.Fatalf("expected 0 revisions for untouched v1 page, got %d", untouchedRevCount)
	}

	// 2. Edited page retains all 3 revision steps with after=NULL and preserved before payloads.
	rows, err := st.Reader().QueryContext(ctx, `SELECT page_version, op, before, after FROM block_revision WHERE page_id = ? ORDER BY page_version ASC;`, editedPageID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type revRow struct {
		pageVer int64
		op      string
		before  sql.NullString
		after   sql.NullString
	}
	var gotRevs []revRow
	for rows.Next() {
		var r revRow
		if err := rows.Scan(&r.pageVer, &r.op, &r.before, &r.after); err != nil {
			t.Fatal(err)
		}
		gotRevs = append(gotRevs, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(gotRevs) != 3 {
		t.Fatalf("expected 3 revisions on edited page, got %d", len(gotRevs))
	}
	for _, r := range gotRevs {
		if r.after.Valid {
			t.Fatalf("expected after=NULL on compacted revision v%d (%s), got %q", r.pageVer, r.op, r.after.String)
		}
	}
	if gotRevs[1].before.String != v2Before || gotRevs[2].before.String != v3Before {
		t.Fatalf("expected preserved before snapshots, got v2=%q v3=%q", gotRevs[1].before.String, gotRevs[2].before.String)
	}

	// 3. page_fts contains only live non-archived pages with empty body ''.
	var pageFTSCount, nonEmptyBodyCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM page_fts;`).Scan(&pageFTSCount); err != nil {
		t.Fatal(err)
	}
	if pageFTSCount != 2 {
		t.Fatalf("expected 2 live pages in page_fts, got %d", pageFTSCount)
	}
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM page_fts WHERE body != '';`).Scan(&nonEmptyBodyCount); err != nil {
		t.Fatal(err)
	}
	if nonEmptyBodyCount != 0 {
		t.Fatalf("expected 0 page_fts rows with non-empty body, got %d", nonEmptyBodyCount)
	}

	// 4. Title search (page_fts) and body search (block_fts) both work.
	titleHits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsID, Query: "UntouchedV1Title", TitleOnly: true})
	if err != nil || len(titleHits.Hits) != 1 || titleHits.Hits[0].PageID != untouchedPageID {
		t.Fatalf("expected title search hit after 0013, got %+v err=%v", titleHits, err)
	}
	bodyHits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsID, Query: "UntouchedBodyToken"})
	if err != nil || len(bodyHits.Hits) == 0 || bodyHits.Hits[0].PageID != untouchedPageID {
		t.Fatalf("expected block_fts body search hit after 0013, got %+v err=%v", bodyHits, err)
	}

	// 5. DoctorVerify passes cleanly (checksums, FTS5, integrity, audit chain).
	rep, err := st.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("DoctorVerify: %v", err)
	}
	if !rep.IntegrityOK || !rep.ChecksumsOK || !rep.SchemaOK || !rep.FTS5OK || !rep.AuditChainOK {
		t.Fatalf("DoctorVerify failed after Migration 0013: %+v", rep)
	}
}

func TestMigration0014ExternalContentBlockFTSAutoVacuumAndMultiWorkspaceSearch(t *testing.T) {
	tmpDir := t.TempDir()
	dbPath := filepath.Join(tmpDir, "pre0014.db")
	ctx := context.Background()

	rawDB, err := sql.Open("sqlite", dbPath)
	if err != nil {
		t.Fatalf("open sqlite: %v", err)
	}
	mFiles, err := loadEmbeddedSQLiteMigrations()
	if err != nil {
		rawDB.Close()
		t.Fatalf("load migrations: %v", err)
	}
	if _, err := rawDB.ExecContext(ctx, `
		CREATE TABLE IF NOT EXISTS schema_migration (
			version    INTEGER PRIMARY KEY,
			name       TEXT NOT NULL,
			checksum   TEXT NOT NULL,
			applied_at TEXT NOT NULL DEFAULT (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
		);
	`); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	for _, m := range mFiles {
		if m.version >= 14 {
			continue
		}
		if _, err := rawDB.ExecContext(ctx, m.content); err != nil {
			rawDB.Close()
			t.Fatalf("apply migration %d: %v", m.version, err)
		}
		if _, err := rawDB.ExecContext(ctx, "INSERT INTO schema_migration (version, name, checksum) VALUES (?, ?, ?);", m.version, m.name, m.checksum); err != nil {
			rawDB.Close()
			t.Fatalf("record migration %d: %v", m.version, err)
		}
	}

	nowStr := "2026-12-01T12:00:00.000Z"
	userID := ids.New()
	wsID := ids.New()
	insertOnlyPageID := ids.New()
	editedPageID := ids.New()
	blkInsertOnlyID := ids.New()
	blkEditedID := ids.New()

	if _, err := rawDB.ExecContext(ctx, `INSERT INTO app_user (id, email, display_name, oidc_tier) VALUES (?, 'm14@acme.test', 'Owner', 'metis_admin');`, userID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO workspace (id, slug, name, kind, owner_user_id) VALUES (?, 'm14', 'M14', 'private', ?);`, wsID, userID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at) VALUES (?, ?, ?, 'owner', ?, ?);`, ids.New(), wsID, userID, nowStr, nowStr); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, version, created_by, updated_by, created_at, updated_at) VALUES
		(?, ?, 'doc', 'InsertOnlyPage', 'insert-only', 0, 'V', 2, ?, ?, ?, ?),
		(?, ?, 'doc', 'EditedPage', 'edited-page', 0, 'W', 3, ?, ?, ?, ?);`,
		insertOnlyPageID, wsID, userID, userID, nowStr, nowStr,
		editedPageID, wsID, userID, userID, nowStr, nowStr,
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES
		(?, ?, 'InsertOnlyPage', ''),
		(?, ?, 'EditedPage', '');`, insertOnlyPageID, wsID, editedPageID, wsID); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO block (id, workspace_id, page_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at) VALUES
		(?, ?, ?, 0, 'V', 'paragraph', '{"text":[{"t":"text","v":"UniqueMigration14Alpha"}]}', 'UniqueMigration14Alpha', 1, ?, ?, ?, ?),
		(?, ?, ?, 0, 'V', 'paragraph', '{"text":[{"t":"text","v":"UniqueMigration14Beta"}]}', 'UniqueMigration14Beta', 2, ?, ?, ?, ?);`,
		blkInsertOnlyID, wsID, insertOnlyPageID, userID, userID, nowStr, nowStr,
		blkEditedID, wsID, editedPageID, userID, userID, nowStr, nowStr,
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if _, err := rawDB.ExecContext(ctx, `INSERT INTO block_revision (id, workspace_id, page_id, block_id, page_version, block_version, op, batch_id, actor_id, before, after, created_at) VALUES
		(?, ?, ?, ?, 2, 1, 'insert', ?, ?, NULL, NULL, ?),
		(?, ?, ?, ?, 2, 1, 'insert', ?, ?, NULL, NULL, ?),
		(?, ?, ?, ?, 3, 2, 'update_text', ?, ?, '{"_rd":1}', NULL, ?);`,
		ids.New(), wsID, insertOnlyPageID, blkInsertOnlyID, ids.New(), userID, nowStr,
		ids.New(), wsID, editedPageID, blkEditedID, ids.New(), userID, nowStr,
		ids.New(), wsID, editedPageID, blkEditedID, ids.New(), userID, nowStr,
	); err != nil {
		rawDB.Close()
		t.Fatal(err)
	}
	if err := rawDB.Close(); err != nil {
		t.Fatal(err)
	}

	st, err := Open(ctx, tmpDir, dbPath, Options{NoLock: true})
	if err != nil {
		t.Fatalf("store.Open applying 0014: %v", err)
	}
	defer st.Close()

	// 1. PRAGMA auto_vacuum == 2 (INCREMENTAL)
	var autoVacuum int
	if err := st.Reader().QueryRowContext(ctx, `PRAGMA auto_vacuum;`).Scan(&autoVacuum); err != nil {
		t.Fatal(err)
	}
	if autoVacuum != 2 {
		t.Fatalf("expected PRAGMA auto_vacuum = 2 (INCREMENTAL), got %d", autoVacuum)
	}

	// 2. page_link_source_block_idx exists
	var idxCount int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM sqlite_master WHERE type = 'index' AND name = 'page_link_source_block_idx';`).Scan(&idxCount); err != nil {
		t.Fatal(err)
	}
	if idxCount != 1 {
		t.Fatalf("expected page_link_source_block_idx to exist")
	}

	// 3. Insert-only page's revisions deleted; edited page's revisions preserved.
	var ioRevs, edRevs int
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, insertOnlyPageID).Scan(&ioRevs)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, editedPageID).Scan(&edRevs)
	if ioRevs != 0 || edRevs != 2 {
		t.Fatalf("unexpected revision counts after 0014: insertOnly=%d (want 0), edited=%d (want 2)", ioRevs, edRevs)
	}

	// 4. External-content block_fts populated & triggers maintain it automatically on soft-delete/restore/archive.
	hits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsID, Query: "UniqueMigration14Alpha"})
	if err != nil || len(hits.Hits) != 1 || hits.Hits[0].PageID != insertOnlyPageID {
		t.Fatalf("expected block_fts hit for UniqueMigration14Alpha, got %+v err=%v", hits, err)
	}

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.SoftDeleteBlockSubtreeTx(ctx, tx, wsID, insertOnlyPageID, blkInsertOnlyID, userID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hitsAfterDel, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsID, Query: "UniqueMigration14Alpha"})
	if err != nil || len(hitsAfterDel.Hits) != 0 {
		t.Fatalf("expected 0 hits after block soft-delete trigger, got %+v err=%v", hitsAfterDel, err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.RestoreBlockSubtreeTx(ctx, tx, wsID, insertOnlyPageID, blkInsertOnlyID, userID, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	hitsAfterRestore, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsID, Query: "UniqueMigration14Alpha"})
	if err != nil || len(hitsAfterRestore.Hits) != 1 {
		t.Fatalf("expected 1 hit after block restore trigger, got %+v err=%v", hitsAfterRestore, err)
	}

	// 5. Multi-workspace saturation does not starve a second workspace's search results.
	wsB, err := st.CreateWorkspace(ctx, "ws-b", "Workspace B", userID)
	if err != nil {
		t.Fatal(err)
	}
	pageB, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: wsB.ID, Title: "B Target", CreatedBy: userID})
	if err != nil {
		t.Fatal(err)
	}
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		// 350 matching blocks in wsA with higher term frequency so they outrank wsB in global top-250.
		for i := 0; i < 350; i++ {
			if _, err := st.InsertBlockTx(ctx, tx, Block{
				ID: ids.New(), WorkspaceID: wsID, PageID: editedPageID, Depth: 0, OrderKey: ids.New(),
				Type: "paragraph", Props: `{}`, PlainText: "StarveToken StarveToken StarveToken", Version: 1,
				CreatedBy: userID, UpdatedBy: userID, CreatedAt: now, UpdatedAt: now,
			}); err != nil {
				return err
			}
		}
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID: ids.New(), WorkspaceID: wsB.ID, PageID: pageB.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{}`, PlainText: "StarveToken once in workspace B", Version: 1,
			CreatedBy: userID, UpdatedBy: userID, CreatedAt: now, UpdatedAt: now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wsBHits, err := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsB.ID, Query: "StarveToken", Limit: 10})
	if err != nil || len(wsBHits.Hits) != 1 || wsBHits.Hits[0].PageID != pageB.ID {
		t.Fatalf("expected wsB hit without multi-workspace starvation, got %+v err=%v", wsBHits, err)
	}

	// 6. CompactSQLite, post-compaction search, & DoctorVerify succeed cleanly.
	if err := st.CompactSQLite(ctx); err != nil {
		t.Fatalf("CompactSQLite: %v", err)
	}
	if postHits, serr := st.SearchWorkspaceFTS(ctx, SearchQuery{WorkspaceID: wsB.ID, Query: "StarveToken", Limit: 10}); serr != nil || len(postHits.Hits) != 1 {
		t.Fatalf("SearchWorkspaceFTS after CompactSQLite failed: hits=%+v err=%v", postHits, serr)
	}
	rep, err := st.DoctorVerify(ctx)
	if err != nil {
		t.Fatalf("DoctorVerify: %v", err)
	}
	if !rep.IntegrityOK || !rep.ChecksumsOK || !rep.SchemaOK || !rep.FTS5OK || !rep.AuditChainOK {
		t.Fatalf("DoctorVerify failed after 0014: %+v", rep)
	}
}

func TestPruneInsertOnlyRevisions24hAndOperationalArtifacts(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "prune.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "prune@local.metis", "hash", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	pgOldInsert, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Old Insert Only", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pgFreshInsert, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Fresh Insert Only", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}
	pgEdited, err := st.CreatePage(ctx, CreatePageInput{WorkspaceID: ws.ID, Title: "Edited Page", CreatedBy: owner.ID})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Now().UTC()
	oldTime := now.Add(-25 * time.Hour)
	freshTime := now.Add(-1 * time.Hour)

	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		b1 := ids.New()
		b2 := ids.New()
		b3 := ids.New()
		for _, rev := range []BlockRevision{
			{WorkspaceID: ws.ID, PageID: pgOldInsert.ID, BlockID: b1, PageVersion: 2, BlockVersion: 1, Op: "insert", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: oldTime},
			{WorkspaceID: ws.ID, PageID: pgFreshInsert.ID, BlockID: b2, PageVersion: 2, BlockVersion: 1, Op: "insert", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: freshTime},
			{WorkspaceID: ws.ID, PageID: pgEdited.ID, BlockID: b3, PageVersion: 2, BlockVersion: 1, Op: "insert", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: oldTime},
			{WorkspaceID: ws.ID, PageID: pgEdited.ID, BlockID: b3, PageVersion: 3, BlockVersion: 2, Op: "update_text", BatchID: ids.New(), ActorID: owner.ID, CreatedAt: oldTime.Add(time.Minute)},
		} {
			if _, err := st.AppendBlockRevisionTx(ctx, tx, rev); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}

	deleted, err := st.PruneBlockRevisionsBatched(ctx, now.Add(-90*24*time.Hour), 10)
	if err != nil {
		t.Fatalf("PruneBlockRevisionsBatched: %v", err)
	}
	if deleted != 1 {
		t.Fatalf("expected 1 old insert-only revision deleted, got %d", deleted)
	}

	var oldCnt, freshCnt, edCnt int
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, pgOldInsert.ID).Scan(&oldCnt)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, pgFreshInsert.ID).Scan(&freshCnt)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, pgEdited.ID).Scan(&edCnt)
	if oldCnt != 0 || freshCnt != 1 || edCnt != 2 {
		t.Fatalf("unexpected remaining revisions: old=%d fresh=%d edited=%d", oldCnt, freshCnt, edCnt)
	}

	// Seed expired & active OAuth codes/tokens, slug aliases, and SQL leases.
	clientID := "cli-" + ids.New()
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO oauth_client (client_id, client_name, created_at) VALUES (?, 'Test', ?);`, clientID, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO oauth_auth_code (code_hash, client_id, user_id, redirect_uri, code_challenge, expires_at, used_at, created_at) VALUES
		('c_exp', ?, ?, 'http://localhost/cb', 'ch', ?, NULL, ?),
		('c_used', ?, ?, 'http://localhost/cb', 'ch', ?, ?, ?),
		('c_live', ?, ?, 'http://localhost/cb', 'ch', ?, NULL, ?);`,
		clientID, owner.ID, formatTime(now.Add(-time.Minute)), formatTime(now),
		clientID, owner.ID, formatTime(now.Add(time.Hour)), formatTime(now.Add(-time.Second)), formatTime(now),
		clientID, owner.ID, formatTime(now.Add(time.Hour)), formatTime(now),
	); err != nil {
		t.Fatal(err)
	}
	old8d := formatTime(now.Add(-8 * 24 * time.Hour))
	old2d := formatTime(now.Add(-2 * 24 * time.Hour))
	fut1d := formatTime(now.Add(24 * time.Hour))
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO oauth_token (id, client_id, user_id, access_token_hash, refresh_token_hash, access_expires_at, refresh_expires_at, revoked_at, created_at) VALUES
		(?, ?, ?, 'at_exp', 'rt_exp', ?, ?, NULL, ?),
		(?, ?, ?, 'at_rev_old', 'rt_rev_old', ?, ?, ?, ?),
		(?, ?, ?, 'at_rev_recent', 'rt_rev_recent', ?, ?, ?, ?),
		(?, ?, ?, 'at_refresh_live', 'rt_refresh_live', ?, ?, NULL, ?);`,
		ids.New(), clientID, owner.ID, old8d, old8d, old8d,
		ids.New(), clientID, owner.ID, fut1d, fut1d, old8d, old8d,
		ids.New(), clientID, owner.ID, fut1d, fut1d, old2d, old2d,
		ids.New(), clientID, owner.ID, old8d, fut1d, old8d,
	); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO page_slug_alias (id, workspace_id, slug, page_id, created_at, expires_at) VALUES
		(?, ?, 'old-slug', ?, ?, ?),
		(?, ?, 'live-slug', ?, ?, ?);`,
		ids.New(), ws.ID, pgOldInsert.ID, formatTime(now), formatTime(now.Add(-time.Minute)),
		ids.New(), ws.ID, pgOldInsert.ID, formatTime(now), fut1d,
	); err != nil {
		t.Fatal(err)
	}
	shID := ids.New()
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO share_link (id, workspace_id, page_id, kind, slug, token_hash, role, created_by, created_at) VALUES (?, ?, ?, 'publish', 'shslug', 'shhash', 'view', ?, ?);`,
		shID, ws.ID, pgOldInsert.ID, owner.ID, formatTime(now)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Writer().ExecContext(ctx, `INSERT INTO publish_slug_alias (id, old_workspace_id, old_slug, share_link_id, created_at, expires_at) VALUES
		(?, ?, 'pub-exp', ?, ?, ?),
		(?, ?, 'pub-live', ?, ?, ?);`,
		ids.New(), ws.ID, shID, formatTime(now), formatTime(now.Add(-time.Minute)),
		ids.New(), ws.ID, shID, formatTime(now), fut1d,
	); err != nil {
		t.Fatal(err)
	}
	blkID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID: blkID, WorkspaceID: ws.ID, PageID: pgOldInsert.ID, Depth: 0, OrderKey: "V",
			Type: "paragraph", Props: `{}`, Version: 1, CreatedBy: owner.ID, UpdatedBy: owner.ID, CreatedAt: now, UpdatedAt: now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if err := st.UpsertLease(ctx, LeaseRow{
		ID: ids.New(), WorkspaceID: ws.ID, PageID: pgOldInsert.ID, BlockID: blkID, Field: "text",
		HolderID: owner.ID, ExpiresAt: now.Add(-2 * time.Minute), CreatedAt: now, UpdatedAt: now,
	}); err != nil {
		t.Fatal(err)
	}

	pruned, err := st.PruneExpiredOAuthAndAliasesAndLeases(ctx, now)
	if err != nil {
		t.Fatalf("PruneExpiredOAuthAndAliasesAndLeases: %v", err)
	}
	// 2 auth codes + 2 oauth tokens + 1 page_slug_alias + 1 publish_slug_alias + 1 lease = 7
	if pruned != 7 {
		t.Fatalf("expected 7 pruned operational rows, got %d", pruned)
	}

	var remCodes, remTokens, remPageAliases, remPubAliases, remLeases int
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_auth_code;`).Scan(&remCodes)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM oauth_token;`).Scan(&remTokens)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM page_slug_alias;`).Scan(&remPageAliases)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM publish_slug_alias;`).Scan(&remPubAliases)
	_ = st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM lease;`).Scan(&remLeases)
	if remCodes != 1 || remTokens != 2 || remPageAliases != 1 || remPubAliases != 1 || remLeases != 0 {
		t.Fatalf("unexpected remaining counts: codes=%d tokens=%d pageAliases=%d pubAliases=%d leases=%d",
			remCodes, remTokens, remPageAliases, remPubAliases, remLeases)
	}
}
