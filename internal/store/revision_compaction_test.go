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
