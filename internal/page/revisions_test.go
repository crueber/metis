package page

import (
	"context"
	"encoding/json"
	"path/filepath"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestRevisionsSessionsReconstructAndRestore(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "rev.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "rev@acme.test", "hash", "Rev User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "rev-ws", "Rev WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "History Page", CreatedBy: u.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	clock := time.Date(2026, 5, 1, 10, 0, 0, 0, time.UTC)
	lm := NewLeaseManager(st, func() time.Time { return clock })
	svc := NewService(st, lm)
	svc.Now = func() time.Time { return clock }

	b1ID := ids.New()
	res1, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     u.ID,
		ClientID:    "tab-1",
		BaseVersion: int64(pg.Version),
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: b1ID,
			Type:          "paragraph",
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"Version one"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("ApplyBatch v1: %v", err)
	}

	// Advance clock by 10m to start a second revision session and add/edit blocks
	clock = clock.Add(10 * time.Minute)
	lease, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1ID, "text", u.ID, "Rev User", "tab-1")
	if err != nil {
		t.Fatalf("AcquireOrRenew: %v", err)
	}
	b2ID := ids.New()
	res2, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     u.ID,
		ClientID:    "tab-1",
		BaseVersion: res1.PageVersion,
		Ops: []Op{
			{
				OpID:         ids.New(),
				Kind:         "update_text",
				BlockID:      b1ID,
				BlockVersion: 1,
				LeaseID:      lease.ID,
				Text:         []block.Span{{T: "text", V: "Version two"}},
			},
			{
				OpID:          ids.New(),
				Kind:          "insert",
				ClientBlockID: b2ID,
				AfterID:       &b1ID,
				Type:          "paragraph",
				Props:         json.RawMessage(`{"text":[{"t":"text","v":"Extra block"}]}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("ApplyBatch v2: %v", err)
	}

	// Verify ListRevisionSessions collapses into 2 distinct sessions
	sessions, err := svc.ListRevisionSessions(ctx, ws.ID, pg.ID, DefaultRevisionSessionGap)
	if err != nil {
		t.Fatalf("ListRevisionSessions: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 revision sessions, got %d", len(sessions))
	}

	// Reconstruct at v1 -> only b1 with "Version one"
	blocksAtV1, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, res1.PageVersion)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(v1): %v", err)
	}
	if len(blocksAtV1) != 1 || blocksAtV1[0].PlainText != "Version one" {
		t.Fatalf("unexpected blocks at v1: %+v", blocksAtV1)
	}

	// Restore to v1 -> creates new version > res2.PageVersion, soft-deletes b2, restores b1 text
	clock = clock.Add(10 * time.Minute)
	restoredVer, err := svc.RestoreToVersion(ctx, ws.ID, pg.ID, res1.PageVersion, u.ID)
	if err != nil {
		t.Fatalf("RestoreToVersion: %v", err)
	}
	if restoredVer <= res2.PageVersion {
		t.Fatalf("expected restoredVer > %d, got %d", res2.PageVersion, restoredVer)
	}
	snap, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil {
		t.Fatalf("GetSnapshot: %v", err)
	}
	if len(snap.Blocks) != 1 || snap.Blocks[0].PlainText != "Version one" {
		t.Fatalf("unexpected blocks after restore: %+v", snap.Blocks)
	}

	// Re-restore back to res2.PageVersion -> resurrects soft-deleted b2
	clock = clock.Add(10 * time.Minute)
	if _, err := svc.RestoreToVersion(ctx, ws.ID, pg.ID, res2.PageVersion, u.ID); err != nil {
		t.Fatalf("RestoreToVersion(v2): %v", err)
	}
	snap2, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil || len(snap2.Blocks) != 2 {
		t.Fatalf("expected 2 blocks after restoring v2, got %d err=%v", len(snap2.Blocks), err)
	}
}
