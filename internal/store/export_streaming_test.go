package store

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestPruneBlockRevisionsBatched(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "$argon2id$SECRET", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Revision Pruning Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()
	expiredBase := now.Add(-120 * 24 * time.Hour)
	cutoff := now.Add(-90 * 24 * time.Hour)

	multiBlockID := ids.New()
	singleBlockID := ids.New()

	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		for idx, bID := range []string{multiBlockID, singleBlockID} {
			orderKey := "a"
			if idx == 1 {
				orderKey = "b"
			}
			if _, err := st.InsertBlockTx(ctx, tx, Block{
				ID:          bID,
				WorkspaceID: ws.ID,
				PageID:      page.ID,
				Depth:       0,
				OrderKey:    orderKey,
				Type:        "paragraph",
				Props:       `{"text":[{"t":"text","v":"body"}]}`,
				PlainText:   "body",
				Version:     1,
				CreatedBy:   owner.ID,
				UpdatedBy:   owner.ID,
				CreatedAt:   now,
				UpdatedAt:   now,
			}); err != nil {
				return err
			}
		}

		// 6 old revisions on multiBlockID -> 5 eligible for deletion across multiple batches, newest (v6) must be retained.
		for v := int64(1); v <= 6; v++ {
			op := "update_text"
			if v == 1 {
				op = "insert"
			}
			if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
				WorkspaceID:  ws.ID,
				PageID:       page.ID,
				BlockID:      multiBlockID,
				PageVersion:  v,
				BlockVersion: v,
				Op:           op,
				BatchID:      ids.New(),
				ActorID:      owner.ID,
				CreatedAt:    expiredBase.Add(time.Duration(v) * time.Minute),
			}); err != nil {
				return err
			}
		}

		// 1 old revision on singleBlockID -> sole newest revision must be retained even though created_at < cutoff.
		if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID:  ws.ID,
			PageID:       page.ID,
			BlockID:      singleBlockID,
			PageVersion:  1,
			BlockVersion: 1,
			Op:           "insert",
			BatchID:      ids.New(),
			ActorID:      owner.ID,
			CreatedAt:    expiredBase,
		}); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify context cancellation is respected cleanly.
	canceledCtx, cancel := context.WithCancel(ctx)
	cancel()
	if _, err := st.PruneBlockRevisionsBatched(canceledCtx, cutoff, 2); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}

	// Delete 5 eligible rows using batchSize=2 (>1 batch: 2 + 2 + 1).
	deleted, err := st.PruneBlockRevisionsBatched(ctx, cutoff, 2)
	if err != nil {
		t.Fatalf("PruneBlockRevisionsBatched: %v", err)
	}
	if deleted != 5 {
		t.Fatalf("expected 5 expired revisions deleted, got %d", deleted)
	}

	var multiRemaining int
	var multiMaxVer int64
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(MAX(block_version), 0) FROM block_revision WHERE block_id = ?;`, multiBlockID).Scan(&multiRemaining, &multiMaxVer); err != nil {
		t.Fatal(err)
	}
	if multiRemaining != 1 || multiMaxVer != 6 {
		t.Fatalf("expected only newest revision (v6) retained for multiBlockID, got count=%d max_ver=%d", multiRemaining, multiMaxVer)
	}

	var singleRemaining int
	if err := st.Reader().QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE block_id = ?;`, singleBlockID).Scan(&singleRemaining); err != nil {
		t.Fatal(err)
	}
	if singleRemaining != 1 {
		t.Fatalf("expected sole revision retained for singleBlockID, got %d", singleRemaining)
	}

	// Idempotent second pass (also exercises default batchSize <= 0).
	deleted2, err := st.PruneBlockRevisionsBatched(ctx, cutoff, 0)
	if err != nil || deleted2 != 0 {
		t.Fatalf("expected 0 deletions on second pass, got %d (err=%v)", deleted2, err)
	}
}

func TestStreamWorkspaceExportJSONFileStorageKey(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "owner@local.metis", "$argon2id$SECRET", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	page, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "File Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	sha := strings.Repeat("a", 64)
	storageKey := "aa/aa/" + sha
	_, err = st.CreateFileRecord(ctx, FileRecord{
		WorkspaceID: ws.ID,
		PageID:      &page.ID,
		UploaderID:  owner.ID,
		Name:        "doc.pdf",
		MIME:        "application/pdf",
		SizeBytes:   1234,
		SHA256:      sha,
		StorageKey:  storageKey,
		Status:      "ready",
		CreatedAt:   time.Unix(1700000000, 0).UTC(),
	})
	if err != nil {
		t.Fatal(err)
	}

	var buf bytes.Buffer
	_, files, err := st.StreamWorkspaceExportJSON(ctx, ws.ID, &buf, 1000)
	if err != nil {
		t.Fatalf("StreamWorkspaceExportJSON: %v", err)
	}
	if !json.Valid(buf.Bytes()) {
		t.Fatalf("invalid workspace.json output")
	}
	if strings.Contains(buf.String(), "storage_key") {
		t.Fatalf("workspace.json must not serialize storage_key")
	}
	if len(files) != 1 || files[0].StorageKey != storageKey {
		t.Fatalf("expected ExportFileRef.StorageKey=%q, got %+v", storageKey, files)
	}
}
