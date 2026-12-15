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

func TestD2BlockRepoCRUDSubtreeFTSRevisionsIdempotencyLeases(t *testing.T) {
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

	page1, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Editor Spec",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	page2, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Target Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}

	now := time.Unix(1700000000, 0).UTC()
	b1ID := ids.New()
	b2ID := ids.New()
	childID := ids.New()
	batchID := ids.New()

	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		b1, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          b1ID,
			WorkspaceID: ws.ID,
			PageID:      page1.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Hello Metis"}]}`,
			PlainText:   "Hello Metis",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		if err != nil {
			return err
		}
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          b2ID,
			WorkspaceID: ws.ID,
			PageID:      page1.ID,
			Depth:       0,
			OrderKey:    "l",
			Type:        "paragraph",
			Props:       `{"text":[{"t":"text","v":"Second block"}]}`,
			PlainText:   "Second block",
			Version:     1,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		}); err != nil {
			return err
		}
		if _, err := st.InsertBlockTx(ctx, tx, Block{
			ID:            childID,
			WorkspaceID:   ws.ID,
			PageID:        page1.ID,
			ParentBlockID: &b1.ID,
			Depth:         1,
			OrderKey:      "V",
			Type:          "paragraph",
			Props:         `{"text":[{"t":"text","v":"Nested child"}]}`,
			PlainText:     "Nested child",
			Version:       1,
			CreatedBy:     owner.ID,
			UpdatedBy:     owner.ID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}); err != nil {
			return err
		}

		expected := int64(1)
		newVer, err := st.BumpPageVersionTx(ctx, tx, ws.ID, page1.ID, owner.ID, &expected, now)
		if err != nil {
			return err
		}
		if newVer != 2 {
			t.Fatalf("expected bumped page version 2, got %d", newVer)
		}

		// Mismatched expected version fails with ErrConflict
		if _, err := st.BumpPageVersionTx(ctx, tx, ws.ID, page1.ID, owner.ID, &expected, now); !errors.Is(err, ErrConflict) {
			t.Fatalf("expected ErrConflict on stale expected version, got %v", err)
		}

		afterJSON := b1.Props
		if _, err := st.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID:  ws.ID,
			PageID:       page1.ID,
			BlockID:      b1.ID,
			PageVersion:  newVer,
			BlockVersion: 1,
			Op:           "insert",
			OpID:         ids.New(),
			BatchID:      batchID,
			ActorID:      owner.ID,
			After:        &afterJSON,
			CreatedAt:    now,
		}); err != nil {
			return err
		}

		if err := st.UpsertBlockFTSTx(ctx, tx, ws.ID, page1.ID, b1.ID, page1.Title, b1.PlainText); err != nil {
			return err
		}
		if err := st.RebuildPageFTSBodyTx(ctx, tx, ws.ID, page1.ID); err != nil {
			return err
		}
		if err := st.ReplaceBlockPageLinksTx(ctx, tx, ws.ID, page1.ID, b1.ID, []string{page2.ID, page2.ID}); err != nil {
			return err
		}

		resp := `{"page_version":2}`
		if err := st.PutIdempotencyKeyTx(ctx, tx, IdempotencyRecord{
			WorkspaceID: ws.ID,
			ActorID:     owner.ID,
			Key:         "idem-1",
			RequestHash: "hash-abc",
			Status:      200,
			Response:    &resp,
			ResourceID:  &page1.ID,
			CreatedAt:   now,
			ExpiresAt:   now.Add(24 * time.Hour),
		}); err != nil {
			return err
		}

		liveCount, err := st.CountLiveBlocksTx(ctx, tx, page1.ID)
		if err != nil || liveCount != 3 {
			t.Fatalf("expected 3 live blocks, got %d (err=%v)", liveCount, err)
		}
		rootChildren, err := st.CountLiveChildrenTx(ctx, tx, page1.ID, nil)
		if err != nil || rootChildren != 2 {
			t.Fatalf("expected 2 root blocks, got %d (err=%v)", rootChildren, err)
		}
		return nil
	})
	if err != nil {
		t.Fatalf("tx failed: %v", err)
	}

	// Verify reads & FTS5 query
	blocks, err := st.ListLiveBlocksByPage(ctx, page1.ID)
	if err != nil || len(blocks) != 3 {
		t.Fatalf("ListLiveBlocksByPage failed: len=%d err=%v", len(blocks), err)
	}
	byIDs, err := st.GetBlocksByIDs(ctx, page1.ID, []string{b1ID, b2ID})
	if err != nil || len(byIDs) != 2 {
		t.Fatalf("GetBlocksByIDs failed: len=%d err=%v", len(byIDs), err)
	}
	win, err := st.ListLiveBlocksWindow(ctx, page1.ID, 2, 1)
	if err != nil || len(win) != 2 {
		t.Fatalf("ListLiveBlocksWindow failed: len=%d err=%v", len(win), err)
	}

	var matchedPageID string
	if err := st.Reader().QueryRowContext(ctx, `SELECT b.page_id FROM block_fts f JOIN block b ON b.rowid = f.rowid WHERE block_fts MATCH 'Metis';`).Scan(&matchedPageID); err != nil || matchedPageID != page1.ID {
		t.Fatalf("expected FTS5 match for Metis, got %q err=%v", matchedPageID, err)
	}

	revs, err := st.ListRevisionsSince(ctx, page1.ID, 1)
	if err != nil || len(revs) != 1 {
		t.Fatalf("ListRevisionsSince failed: len=%d err=%v", len(revs), err)
	}

	// Verify idempotency lookup
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		rec, err := st.GetIdempotencyKeyTx(ctx, tx, ws.ID, owner.ID, "idem-1", now.Add(time.Hour))
		if err != nil || rec.RequestHash != "hash-abc" || rec.Status != 200 {
			t.Fatalf("GetIdempotencyKeyTx mismatch: %+v err=%v", rec, err)
		}
		if _, err := st.GetIdempotencyKeyTx(ctx, tx, ws.ID, owner.ID, "idem-1", now.Add(25*time.Hour)); !errors.Is(err, ErrNotFound) {
			t.Fatalf("expected ErrNotFound for expired idempotency key, got %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify sibling order rebalance
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		return st.UpdateSiblingOrderKeysTx(ctx, tx, page1.ID, map[string]string{
			b1ID: "0001",
			b2ID: "0002",
		}, now)
	})
	if err != nil {
		t.Fatalf("UpdateSiblingOrderKeysTx failed: %v", err)
	}

	// Verify soft delete subtree & restore subtree
	err = st.WithTx(ctx, func(tx *sql.Tx) error {
		deleted, err := st.SoftDeleteBlockSubtreeTx(ctx, tx, ws.ID, page1.ID, b1ID, owner.ID, now)
		if err != nil || len(deleted) != 2 {
			t.Fatalf("expected 2 blocks deleted in subtree, got %v err=%v", deleted, err)
		}
		restored, err := st.RestoreBlockSubtreeTx(ctx, tx, ws.ID, page1.ID, b1ID, owner.ID, now.Add(time.Second))
		if err != nil || len(restored) != 2 {
			t.Fatalf("expected 2 blocks restored in subtree, got %d err=%v", len(restored), err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}

	// Verify leases DB fallback
	connID := "conn-1"
	if err := st.UpsertLease(ctx, LeaseRow{
		WorkspaceID: ws.ID,
		PageID:      page1.ID,
		BlockID:     b1ID,
		Field:       "text",
		HolderID:    owner.ID,
		ConnID:      &connID,
		ExpiresAt:   now.Add(15 * time.Second),
		CreatedAt:   now,
		UpdatedAt:   now,
	}); err != nil {
		t.Fatalf("UpsertLease failed: %v", err)
	}
	activeLeases, err := st.ListActiveLeases(ctx, page1.ID, now.Add(5*time.Second))
	if err != nil || len(activeLeases) != 1 || activeLeases[0].HolderID != owner.ID {
		t.Fatalf("ListActiveLeases mismatch: %+v err=%v", activeLeases, err)
	}
	if err := st.DeleteLease(ctx, page1.ID, b1ID, "text", owner.ID); err != nil {
		t.Fatalf("DeleteLease failed: %v", err)
	}
	if err := st.UpsertLease(ctx, LeaseRow{
		WorkspaceID: ws.ID,
		PageID:      page1.ID,
		BlockID:     ids.New(),
		Field:       "text",
		HolderID:    owner.ID,
		ExpiresAt:   now.Add(15 * time.Second),
		CreatedAt:   now,
		UpdatedAt:   now,
	}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound when upserting lease for missing block, got %v", err)
	}

	// Verify idempotent mention notification
	recipient, err := st.CreateUser(ctx, "maya@local.metis", "hash", "Maya", false)
	if err != nil {
		t.Fatal(err)
	}
	inserted, err := st.InsertMentionNotification(ctx, MentionNotificationInput{
		WorkspaceID:     ws.ID,
		RecipientUserID: recipient.ID,
		ActorID:         owner.ID,
		PageID:          page1.ID,
		BlockID:         b1ID,
		Payload:         `{"block_id":"` + b1ID + `"}`,
		CreatedAt:       now,
	})
	if err != nil || !inserted {
		t.Fatalf("expected first mention notification to insert, inserted=%t err=%v", inserted, err)
	}
	inserted2, err := st.InsertMentionNotification(ctx, MentionNotificationInput{
		WorkspaceID:     ws.ID,
		RecipientUserID: recipient.ID,
		ActorID:         owner.ID,
		PageID:          page1.ID,
		BlockID:         b1ID,
		Payload:         `{"block_id":"` + b1ID + `"}`,
		CreatedAt:       now,
	})
	if err != nil || inserted2 {
		t.Fatalf("expected duplicate unread mention notification to be skipped, inserted=%t err=%v", inserted2, err)
	}
}

func TestLeaseUpsertWithCutoffAndDeleteExact(t *testing.T) {
	tmpDir := t.TempDir()
	ctx := context.Background()
	st, err := Open(ctx, tmpDir, filepath.Join(tmpDir, "metis.db"), Options{NoLock: true})
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()

	owner, ws, err := st.EnsureStandaloneOwner(ctx, "lease-owner@local.metis", "", "Owner")
	if err != nil {
		t.Fatal(err)
	}
	other, err := st.CreateUser(ctx, "lease-other@local.metis", "hash", "Other", false)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, CreatePageInput{
		WorkspaceID: ws.ID,
		Title:       "Lease Cutoff Page",
		CreatedBy:   owner.ID,
	})
	if err != nil {
		t.Fatal(err)
	}
	now := time.Unix(1700000000, 0).UTC()
	bID := ids.New()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, Block{
			ID:          bID,
			WorkspaceID: ws.ID,
			PageID:      pg.ID,
			Depth:       0,
			OrderKey:    "V",
			Type:        "paragraph",
			Props:       `{"text":[]}`,
			CreatedBy:   owner.ID,
			UpdatedBy:   owner.ID,
			CreatedAt:   now,
			UpdatedAt:   now,
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}

	conn1 := "conn-1"
	lease1 := LeaseRow{
		ID:          ids.New(),
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     bID,
		Field:       "text",
		HolderID:    owner.ID,
		ConnID:      &conn1,
		ExpiresAt:   now.Add(15 * time.Second),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.UpsertLeaseWithCutoff(ctx, lease1, now.Add(-3*time.Second)); err != nil {
		t.Fatalf("initial UpsertLeaseWithCutoff: %v", err)
	}

	// Takeover at now+16s with cutoff=now+13s (< expires_at=now+15s) must fail with ErrConflict.
	conn2 := "conn-2"
	takeoverEarly := LeaseRow{
		ID:          ids.New(),
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     bID,
		Field:       "text",
		HolderID:    other.ID,
		ConnID:      &conn2,
		ExpiresAt:   now.Add(31 * time.Second),
		CreatedAt:   now.Add(16 * time.Second),
		UpdatedAt:   now.Add(16 * time.Second),
	}
	if err := st.UpsertLeaseWithCutoff(ctx, takeoverEarly, now.Add(13*time.Second)); !errors.Is(err, ErrConflict) {
		t.Fatalf("expected ErrConflict when cutoff < expires_at, got %v", err)
	}

	// Takeover with cutoff == expires_at (now+15s) succeeds.
	if err := st.UpsertLeaseWithCutoff(ctx, takeoverEarly, now.Add(15*time.Second)); err != nil {
		t.Fatalf("expected takeover when cutoff == expires_at, got %v", err)
	}

	// DeleteLeaseExact with stale leaseID or mismatched connID must NOT delete takeoverEarly.
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", other.ID, "", lease1.ID); err != nil {
		t.Fatalf("DeleteLeaseExact stale leaseID: %v", err)
	}
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", other.ID, "wrong-conn", ""); err != nil {
		t.Fatalf("DeleteLeaseExact wrong connID: %v", err)
	}
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", other.ID, "", ""); err != nil {
		t.Fatalf("DeleteLeaseExact empty connID on conn-bound row: %v", err)
	}
	got, err := st.GetLease(ctx, pg.ID, bID, "text")
	if err != nil || got.ID != takeoverEarly.ID {
		t.Fatalf("expected row %q to remain after mismatched DeleteLeaseExact, got %+v err=%v", takeoverEarly.ID, got, err)
	}

	// Matching connID deletes row.
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", other.ID, conn2, ""); err != nil {
		t.Fatalf("DeleteLeaseExact matching connID: %v", err)
	}
	if _, err := st.GetLease(ctx, pg.ID, bID, "text"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after matching connID delete, got %v", err)
	}

	// Re-insert conn-bound lease and delete by exact leaseID.
	if err := st.UpsertLeaseWithCutoff(ctx, lease1, now.Add(-3*time.Second)); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", owner.ID, "", lease1.ID); err != nil {
		t.Fatalf("DeleteLeaseExact matching leaseID: %v", err)
	}
	if _, err := st.GetLease(ctx, pg.ID, bID, "text"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after matching leaseID delete, got %v", err)
	}

	// Insert lease with nil ConnID and delete with empty connID + empty leaseID.
	unbound := LeaseRow{
		ID:          ids.New(),
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     bID,
		Field:       "text",
		HolderID:    owner.ID,
		ExpiresAt:   now.Add(15 * time.Second),
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	if err := st.UpsertLeaseWithCutoff(ctx, unbound, now); err != nil {
		t.Fatal(err)
	}
	if err := st.DeleteLeaseExact(ctx, pg.ID, bID, "", owner.ID, "", ""); err != nil {
		t.Fatalf("DeleteLeaseExact empty connID on unbound row: %v", err)
	}
	if _, err := st.GetLease(ctx, pg.ID, bID, "text"); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound after empty connID delete on unbound row, got %v", err)
	}
}
