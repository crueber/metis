package page

import (
	"context"
	"encoding/json"
	"errors"
	"testing"
	"time"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

func TestGroupRevisionSessions(t *testing.T) {
	t0 := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)

	t.Run("empty", func(t *testing.T) {
		got := GroupRevisionSessions(nil, 0)
		if len(got) != 0 {
			t.Fatalf("expected 0 sessions, got %d", len(got))
		}
	})

	t.Run("coalesces_same_actor_within_gap_splits_on_gap_and_actor", func(t *testing.T) {
		revs := []store.BlockRevision{
			{ID: "r1", BlockID: "b1", PageVersion: 2, ActorID: "u1", CreatedAt: t0},
			{ID: "r2", BlockID: "b1", PageVersion: 3, ActorID: "u1", CreatedAt: t0.Add(30 * time.Second)},
			{ID: "r3", BlockID: "b2", PageVersion: 4, ActorID: "u1", CreatedAt: t0.Add(4 * time.Minute)},
			{ID: "r4", BlockID: "b2", PageVersion: 5, ActorID: "u2", CreatedAt: t0.Add(4*time.Minute + 10*time.Second)},
			{ID: "r5", BlockID: "b3", PageVersion: 6, ActorID: "u2", CreatedAt: t0.Add(11 * time.Minute)},
		}

		sessions := GroupRevisionSessions(revs, 0)
		if len(sessions) != 3 {
			t.Fatalf("expected 3 logical sessions, got %d: %+v", len(sessions), sessions)
		}

		if sessions[0].Version != 1 || sessions[0].ActorID != "u1" || sessions[0].StartPageVersion != 2 || sessions[0].EndPageVersion != 4 || sessions[0].OpCount != 3 || len(sessions[0].BlockIDs) != 2 {
			t.Fatalf("unexpected session 0: %+v", sessions[0])
		}
		if sessions[1].Version != 2 || sessions[1].ActorID != "u2" || sessions[1].StartPageVersion != 5 || sessions[1].EndPageVersion != 5 || sessions[1].OpCount != 1 {
			t.Fatalf("unexpected session 1: %+v", sessions[1])
		}
		if sessions[2].Version != 3 || sessions[2].ActorID != "u2" || sessions[2].StartPageVersion != 6 || sessions[2].EndPageVersion != 6 || sessions[2].OpCount != 1 {
			t.Fatalf("unexpected session 2: %+v", sessions[2])
		}
	})
}

func TestServiceListReconstructAndRestoreVersions(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1 := ids.New()
	b2 := ids.New()

	// Batch 1 (page v2): insert b1
	r1, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		ClientID:       "conn-1",
		IdempotencyKey: ids.New(),
		BaseVersion:    1,
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: b1,
			Type:          "paragraph",
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"Sentence one."}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("batch 1 failed: %v", err)
	}

	// Batch 2 (page v3): edit b1 45s later by same actor -> stays logical session 1
	env.advance(45 * time.Second)
	lease, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userA, "Alice", "conn-1")
	if err != nil {
		t.Fatalf("AcquireOrRenew failed: %v", err)
	}
	r2, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		ClientID:       "conn-1",
		IdempotencyKey: ids.New(),
		BaseVersion:    r1.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      b1,
			BlockVersion: 1,
			LeaseID:      lease.ID,
			Text:         []block.Span{{T: block.SpanText, V: "Sentence one. Sentence two."}},
		}},
	})
	if err != nil {
		t.Fatalf("batch 2 failed: %v", err)
	}

	// Batch 3 (page v4): 10m later -> delete b1 and insert b2 -> logical session 2
	env.advance(10 * time.Minute)
	r3, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		ClientID:       "conn-1",
		IdempotencyKey: ids.New(),
		BaseVersion:    r2.PageVersion,
		Ops: []Op{
			{
				OpID:    ids.New(),
				Kind:    "delete",
				BlockID: b1,
			},
			{
				OpID:          ids.New(),
				Kind:          "insert",
				ClientBlockID: b2,
				Type:          "paragraph",
				Props:         json.RawMessage(`{"text":[{"t":"text","v":"Replaced content."}]}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("batch 3 failed: %v", err)
	}

	sessions, err := env.svc.ListRevisionSessions(ctx, env.wsID, env.pageID, DefaultRevisionSessionGap)
	if err != nil {
		t.Fatalf("ListRevisionSessions failed: %v", err)
	}
	if len(sessions) != 2 {
		t.Fatalf("expected 2 logical edit sessions across 3 sync commits, got %d: %+v", len(sessions), sessions)
	}
	if sessions[0].Version != 1 || sessions[0].OpCount != 2 || sessions[0].StartPageVersion != 2 || sessions[0].EndPageVersion != 3 {
		t.Fatalf("unexpected session 1: %+v", sessions[0])
	}
	if sessions[1].Version != 2 || sessions[1].OpCount != 2 || sessions[1].StartPageVersion != 4 || sessions[1].EndPageVersion != 4 {
		t.Fatalf("unexpected session 2: %+v", sessions[1])
	}

	// Reconstruct at page v3 -> b1 live with "Sentence one. Sentence two.", b2 absent.
	atV3, err := env.svc.ReconstructBlocksAtVersion(ctx, env.wsID, env.pageID, r2.PageVersion)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(3) failed: %v", err)
	}
	if len(atV3) != 1 || atV3[0].ID != b1 || atV3[0].PlainText != "Sentence one. Sentence two." {
		t.Fatalf("unexpected reconstruction at v3: %+v", atV3)
	}

	// Reconstruct at page v4 -> b2 live with "Replaced content.", b1 deleted.
	atV4, err := env.svc.ReconstructBlocksAtVersion(ctx, env.wsID, env.pageID, r3.PageVersion)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(4) failed: %v", err)
	}
	if len(atV4) != 1 || atV4[0].ID != b2 || atV4[0].PlainText != "Replaced content." {
		t.Fatalf("unexpected reconstruction at v4: %+v", atV4)
	}

	// Invalid/future version -> ErrNotFound
	if _, err := env.svc.ReconstructBlocksAtVersion(ctx, env.wsID, env.pageID, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for future version, got %v", err)
	}

	// Non-destructive RestoreToVersion(3) -> bumps to page v5, revives b1, soft-deletes b2.
	env.advance(10 * time.Minute)
	restoredVer, err := env.svc.RestoreToVersion(ctx, env.wsID, env.pageID, r2.PageVersion, env.userA)
	if err != nil {
		t.Fatalf("RestoreToVersion(3) failed: %v", err)
	}
	if restoredVer != r3.PageVersion+1 {
		t.Fatalf("expected restored page version %d, got %d", r3.PageVersion+1, restoredVer)
	}

	snap, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil {
		t.Fatalf("GetSnapshot after restore: %v", err)
	}
	if len(snap.Blocks) != 1 || snap.Blocks[0].ID != b1 || snap.Blocks[0].PlainText != "Sentence one. Sentence two." {
		t.Fatalf("unexpected live blocks after restore to v3: %+v", snap.Blocks)
	}

	// Because restore is non-destructive, we can restore forward back to v4!
	env.advance(10 * time.Minute)
	reRestoredVer, err := env.svc.RestoreToVersion(ctx, env.wsID, env.pageID, r3.PageVersion, env.userA)
	if err != nil {
		t.Fatalf("RestoreToVersion(4) failed: %v", err)
	}
	if reRestoredVer != restoredVer+1 {
		t.Fatalf("expected re-restored page version %d, got %d", restoredVer+1, reRestoredVer)
	}
	snap2, err := env.svc.GetSnapshot(ctx, env.wsID, env.pageID, 0, nil)
	if err != nil {
		t.Fatalf("GetSnapshot after forward restore: %v", err)
	}
	if len(snap2.Blocks) != 1 || snap2.Blocks[0].ID != b2 || snap2.Blocks[0].PlainText != "Replaced content." {
		t.Fatalf("unexpected live blocks after forward restore to v4: %+v", snap2.Blocks)
	}

	// Workspace isolation / deleted page checks
	if _, err := env.svc.ListRevisionSessions(ctx, "wrong-ws", env.pageID, 0); !errors.Is(err, ErrNotFound) {
		t.Fatalf("expected ErrNotFound for wrong workspace, got %v", err)
	}
	if err := env.store.DeletePageSoft(ctx, env.wsID, env.pageID, env.userA, env.now); err != nil {
		t.Fatalf("DeletePageSoft: %v", err)
	}
	if _, err := env.svc.ListRevisionSessions(ctx, env.wsID, env.pageID, 0); !errors.Is(err, ErrPageDeleted) {
		t.Fatalf("expected ErrPageDeleted for trashed page, got %v", err)
	}
}
