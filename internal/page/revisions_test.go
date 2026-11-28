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
			// Different actor -> new logical version
			{ID: "r4", BlockID: "b2", PageVersion: 5, ActorID: "u2", CreatedAt: t0.Add(4*time.Minute + 10*time.Second)},
			// Same actor u2 after 6m gap (> default 5m) -> new logical version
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

func TestServiceListRevisionSessions(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	b1 := ids.New()

	// Batch 1: insert block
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

	// Acquire lease and send a second edit 45s later by same actor -> stays 1 logical edit session.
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

	// Third edit 10 minutes later -> starts logical session v2.
	env.advance(10 * time.Minute)
	lease2, err := env.leases.AcquireOrRenew(ctx, env.wsID, env.pageID, b1, "text", env.userA, "Alice", "conn-1")
	if err != nil {
		t.Fatalf("AcquireOrRenew 2 failed: %v", err)
	}
	if _, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:    env.wsID,
		PageID:         env.pageID,
		ActorID:        env.userA,
		ClientID:       "conn-1",
		IdempotencyKey: ids.New(),
		BaseVersion:    r2.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_text",
			BlockID:      b1,
			BlockVersion: 2,
			LeaseID:      lease2.ID,
			Text:         []block.Span{{T: block.SpanText, V: "Later revision."}},
		}},
	}); err != nil {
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
	if sessions[1].Version != 2 || sessions[1].OpCount != 1 || sessions[1].StartPageVersion != 4 || sessions[1].EndPageVersion != 4 {
		t.Fatalf("unexpected session 2: %+v", sessions[1])
	}

	// Workspace isolation / missing page check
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
