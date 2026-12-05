package page

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"path/filepath"
	"strings"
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

type blockExpectation struct {
	ID            string
	ParentBlockID string
	Depth         int
	Type          string
	PlainText     string
	Props         string
}

func snapshotExpectations(blocks []store.Block) []blockExpectation {
	out := make([]blockExpectation, 0, len(blocks))
	for _, b := range blocks {
		pid := ""
		if b.ParentBlockID != nil {
			pid = *b.ParentBlockID
		}
		out = append(out, blockExpectation{
			ID:            b.ID,
			ParentBlockID: pid,
			Depth:         b.Depth,
			Type:          b.Type,
			PlainText:     b.PlainText,
			Props:         b.Props,
		})
	}
	return out
}

func assertBlocksMatch(t *testing.T, label string, got []store.Block, want []blockExpectation) {
	t.Helper()
	gotExp := snapshotExpectations(got)
	if len(gotExp) != len(want) {
		t.Fatalf("%s: block count = %d, want %d\n got=%+v\nwant=%+v", label, len(gotExp), len(want), gotExp, want)
	}
	for i := range want {
		if gotExp[i] != want[i] {
			t.Fatalf("%s: block[%d] mismatch:\n got=%+v\nwant=%+v", label, i, gotExp[i], want[i])
		}
	}
}

func TestReverseDeltasAllOpsReconstructAndStorageInvariants(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "rev-all.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "ops@acme.test", "hash", "Ops User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "ops-ws", "Ops WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "All Ops", CreatedBy: u.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	clock := time.Date(2026, 5, 2, 9, 0, 0, 0, time.UTC)
	lm := NewLeaseManager(st, func() time.Time { return clock })
	svc := NewService(st, lm)
	svc.Now = func() time.Time { return clock }

	expectedByVer := make(map[int64][]blockExpectation)
	expectedByVer[int64(pg.Version)] = []blockExpectation{}

	recordSnap := func(ver int64) {
		t.Helper()
		snap, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
		if err != nil {
			t.Fatalf("GetSnapshot(v%d): %v", ver, err)
		}
		expectedByVer[ver] = snapshotExpectations(snap.Blocks)
	}

	b1 := ids.New()
	b2 := ids.New()
	b3 := ids.New()

	// v2: insert b1, b2
	res, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: int64(pg.Version),
		Ops: []Op{
			{OpID: ids.New(), Kind: "insert", ClientBlockID: b1, Type: block.TypeParagraph, Props: json.RawMessage(`{"text":[{"t":"text","v":"AlphaBeta"}]}`)},
			{OpID: ids.New(), Kind: "insert", ClientBlockID: b2, AfterID: &b1, Type: block.TypeTodo, Props: json.RawMessage(`{"checked":false,"text":[{"t":"text","v":"Task"}]}`)},
		},
	})
	if err != nil {
		t.Fatalf("insert batch: %v", err)
	}
	recordSnap(res.PageVersion)

	// v3: update_text on b1
	lease1, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, b1, "text", u.ID, "Ops User", "tab-1")
	if err != nil {
		t.Fatalf("lease b1: %v", err)
	}
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "update_text", BlockID: b1, BlockVersion: 1, LeaseID: lease1.ID, Text: []block.Span{{T: "text", V: "HelloWorld"}}}},
	})
	if err != nil {
		t.Fatalf("update_text: %v", err)
	}
	recordSnap(res.PageVersion)

	// v4: update_props on b2
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "update_props", BlockID: b2, BlockVersion: 1, Patch: json.RawMessage(`{"checked":true}`)}},
	})
	if err != nil {
		t.Fatalf("update_props: %v", err)
	}
	recordSnap(res.PageVersion)

	// v5: indent b2 under b1
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "indent", BlockID: b2}},
	})
	if err != nil {
		t.Fatalf("indent: %v", err)
	}
	recordSnap(res.PageVersion)

	// v6: outdent b2 back to root
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "outdent", BlockID: b2}},
	})
	if err != nil {
		t.Fatalf("outdent: %v", err)
	}
	recordSnap(res.PageVersion)

	// v7: move b2 before b1
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "move", BlockID: b2, AfterID: nil}},
	})
	if err != nil {
		t.Fatalf("move: %v", err)
	}
	recordSnap(res.PageVersion)

	// v8: convert b1 paragraph -> heading
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "convert", BlockID: b1, BlockVersion: 2, Type: block.TypeHeading, Props: json.RawMessage(`{"level":2}`)}},
	})
	if err != nil {
		t.Fatalf("convert: %v", err)
	}
	recordSnap(res.PageVersion)

	// v9: split b1 at offset 5 ("Hello" | "World") -> creates b3
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "split", BlockID: b1, BlockVersion: 3, LeaseID: lease1.ID, Offset: 5, IntoID: b3}},
	})
	if err != nil {
		t.Fatalf("split: %v", err)
	}
	recordSnap(res.PageVersion)

	// v10: merge b3 back into b1
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "merge", BlockID: b3, IntoID: b1, LeaseID: lease1.ID}},
	})
	if err != nil {
		t.Fatalf("merge: %v", err)
	}
	recordSnap(res.PageVersion)

	// v11: delete b2
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "delete", BlockID: b2}},
	})
	if err != nil {
		t.Fatalf("delete: %v", err)
	}
	recordSnap(res.PageVersion)

	// v12: restore b2
	res, err = svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "restore", BlockID: b2}},
	})
	if err != nil {
		t.Fatalf("restore: %v", err)
	}
	recordSnap(res.PageVersion)

	maxVer := res.PageVersion

	// Verify DB block_revision storage invariants.
	revs, err := st.ListRevisionsSince(ctx, pg.ID, 0)
	if err != nil {
		t.Fatalf("ListRevisionsSince: %v", err)
	}
	if len(revs) == 0 {
		t.Fatal("expected non-empty revisions")
	}
	seenSplitNil := false
	for _, r := range revs {
		if r.After != nil {
			t.Fatalf("op %q (block=%s v=%d): expected after IS NULL, got %s", r.Op, r.BlockID, r.BlockVersion, *r.After)
		}
		if r.Op == "insert" {
			if r.Before != nil {
				t.Fatalf("insert revision should have before IS NULL, got %s", *r.Before)
			}
			continue
		}
		if r.Op == "split" && r.Before == nil {
			seenSplitNil = true
			continue
		}
		if r.Before == nil || *r.Before == "" {
			t.Fatalf("op %q (block=%s) unexpectedly had empty before", r.Op, r.BlockID)
		}
		var m map[string]json.RawMessage
		if err := json.Unmarshal([]byte(*r.Before), &m); err != nil {
			t.Fatalf("unmarshal before delta for %q: %v", r.Op, err)
		}
		if _, ok := m["_rd"]; !ok {
			t.Fatalf("op %q before delta missing _rd marker: %s", r.Op, *r.Before)
		}
		if r.Op == "move" || r.Op == "indent" || r.Op == "outdent" || r.Op == "delete" || r.Op == "restore" {
			if _, hasProps := m["props"]; hasProps {
				t.Fatalf("op %q before delta must not duplicate props: %s", r.Op, *r.Before)
			}
			if _, hasPT := m["plain_text"]; hasPT {
				t.Fatalf("op %q before delta must not duplicate plain_text: %s", r.Op, *r.Before)
			}
		}
		if r.Op == "delete" {
			rawDel, hasDel := m["deleted_at"]
			if !hasDel || string(rawDel) != "null" {
				t.Fatalf("delete delta must include explicit deleted_at:null, got %s", *r.Before)
			}
		}
	}
	if !seenSplitNil {
		t.Fatal("expected split newly-created block revision with before IS NULL")
	}

	// Verify accurate backwards reconstruction across EVERY page version 1..maxVer.
	for ver := int64(1); ver <= maxVer; ver++ {
		got, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, ver)
		if err != nil {
			t.Fatalf("ReconstructBlocksAtVersion(v%d): %v", ver, err)
		}
		assertBlocksMatch(t, fmt.Sprintf("v%d", ver), got, expectedByVer[ver])
	}

	// Verify RestoreToVersion to v5 (b2 indented under b1) and v9 (split state with b3) round-trip cleanly.
	restoredV5, err := svc.RestoreToVersion(ctx, ws.ID, pg.ID, 5, u.ID)
	if err != nil {
		t.Fatalf("RestoreToVersion(v5): %v", err)
	}
	snapV5, err := svc.GetSnapshot(ctx, ws.ID, pg.ID, 0, nil)
	if err != nil {
		t.Fatalf("GetSnapshot after restore v5: %v", err)
	}
	assertBlocksMatch(t, "after RestoreToVersion(v5)", snapV5.Blocks, expectedByVer[5])

	// Reconstruct v12 after RestoreToVersion(v5) to prove RestoreToVersion itself wrote valid reverse deltas.
	gotV12, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, maxVer)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(v%d) after restore: %v", maxVer, err)
	}
	assertBlocksMatch(t, "v12 after restore v5", gotV12, expectedByVer[maxVer])

	// Verify RestoreToVersion rows also have after IS NULL and compact before deltas.
	postRevs, err := st.ListRevisionsSince(ctx, pg.ID, maxVer)
	if err != nil {
		t.Fatalf("ListRevisionsSince post-restore: %v", err)
	}
	for _, r := range postRevs {
		if r.After != nil {
			t.Fatalf("RestoreToVersion op %q (page_v=%d) expected after IS NULL, got %s", r.Op, restoredV5, *r.After)
		}
		if r.Before != nil && !strings.Contains(*r.Before, `"_rd":1`) {
			t.Fatalf("RestoreToVersion op %q expected _rd delta, got %s", r.Op, *r.Before)
		}
	}
}

func TestReconstructMixedLegacyFullJSONAndCompactDeltas(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "rev-legacy.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "leg@acme.test", "hash", "Leg User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "leg-ws", "Leg WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Legacy Mix", CreatedBy: u.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	now := time.Date(2026, 5, 3, 12, 0, 0, 0, time.UTC)
	bID := ids.New()
	bV1 := store.Block{
		ID:          bID,
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		Depth:       0,
		OrderKey:    "a0",
		Type:        block.TypeParagraph,
		Props:       `{"text":[{"t":"text","v":"Legacy V1"}]}`,
		PlainText:   "Legacy V1",
		Version:     1,
		CreatedBy:   u.ID,
		UpdatedBy:   u.ID,
		CreatedAt:   now,
		UpdatedAt:   now,
	}
	bV2 := bV1
	bV2.Props = `{"text":[{"t":"text","v":"Legacy V2"}]}`
	bV2.PlainText = "Legacy V2"
	bV2.Version = 2
	bV2.UpdatedAt = now.Add(time.Minute)

	// Insert block at v2 in DB and seed legacy full-JSON block_revision rows for v2 (insert) & v3 (update_text).
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := st.InsertBlockTx(ctx, tx, bV2); err != nil {
			return err
		}
		if _, err := st.BumpPageVersionTx(ctx, tx, ws.ID, pg.ID, u.ID, nil, now); err != nil {
			return err
		}
		if _, err := st.BumpPageVersionTx(ctx, tx, ws.ID, pg.ID, u.ID, nil, now.Add(time.Minute)); err != nil {
			return err
		}
		v1Raw, _ := json.Marshal(bV1)
		v1Str := string(v1Raw)
		v2Raw, _ := json.Marshal(bV2)
		v2Str := string(v2Raw)
		if _, err := st.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
			WorkspaceID: ws.ID, PageID: pg.ID, BlockID: bID,
			PageVersion: 2, BlockVersion: 1, Op: "insert", OpID: ids.New(), BatchID: ids.New(), ActorID: u.ID,
			Before: nil, After: &v1Str, CreatedAt: now,
		}); err != nil {
			return err
		}
		if _, err := st.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
			WorkspaceID: ws.ID, PageID: pg.ID, BlockID: bID,
			PageVersion: 3, BlockVersion: 2, Op: "update_text", OpID: ids.New(), BatchID: ids.New(), ActorID: u.ID,
			Before: &v1Str, After: &v2Str, CreatedAt: now.Add(time.Minute),
		}); err != nil {
			return err
		}
		return nil
	}); err != nil {
		t.Fatalf("seed legacy: %v", err)
	}

	lm := NewLeaseManager(st, func() time.Time { return now.Add(2 * time.Minute) })
	svc := NewService(st, lm)
	svc.Now = func() time.Time { return now.Add(2 * time.Minute) }

	// Apply a new compact-delta update_text (v4) and delete (v5) on top of the legacy history.
	lease, err := lm.AcquireOrRenew(ctx, ws.ID, pg.ID, bID, "text", u.ID, "Leg User", "tab-1")
	if err != nil {
		t.Fatalf("lease: %v", err)
	}
	res4, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: 3,
		Ops: []Op{{OpID: ids.New(), Kind: "update_text", BlockID: bID, BlockVersion: 2, LeaseID: lease.ID, Text: []block.Span{{T: "text", V: "Compact V4"}}}},
	})
	if err != nil {
		t.Fatalf("ApplyBatch v4: %v", err)
	}
	if _, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID, PageID: pg.ID, ActorID: u.ID, ClientID: "tab-1", BaseVersion: res4.PageVersion,
		Ops: []Op{{OpID: ids.New(), Kind: "delete", BlockID: bID}},
	}); err != nil {
		t.Fatalf("ApplyBatch v5: %v", err)
	}

	// Reconstruct v1 (empty), v2 (Legacy V1), v3 (Legacy V2), v4 (Compact V4), v5 (deleted -> empty).
	for ver, wantTexts := range map[int64][]string{
		1: {},
		2: {"Legacy V1"},
		3: {"Legacy V2"},
		4: {"Compact V4"},
		5: {},
	} {
		blocks, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, ver)
		if err != nil {
			t.Fatalf("ReconstructBlocksAtVersion(v%d): %v", ver, err)
		}
		if len(blocks) != len(wantTexts) {
			t.Fatalf("v%d: got %d blocks, want %d", ver, len(blocks), len(wantTexts))
		}
		for i, wt := range wantTexts {
			if blocks[i].PlainText != wt {
				t.Fatalf("v%d[%d]: got %q, want %q", ver, i, blocks[i].PlainText, wt)
			}
		}
	}
}

func TestReconstructUntouchedV1PageWithZeroRevisions(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "rev-v1.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "v1@acme.test", "hash", "V1 User", false)
	if err != nil {
		t.Fatalf("CreateUser: %v", err)
	}
	ws, err := st.CreateWorkspace(ctx, "v1-ws", "V1 WS", u.ID)
	if err != nil {
		t.Fatalf("CreateWorkspace: %v", err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Untouched V1", CreatedBy: u.ID})
	if err != nil {
		t.Fatalf("CreatePage: %v", err)
	}

	now := time.Now().UTC()
	if err := st.WithTx(ctx, func(tx *sql.Tx) error {
		_, err := st.InsertBlockTx(ctx, tx, store.Block{
			ID: ids.New(), WorkspaceID: ws.ID, PageID: pg.ID,
			Depth: 0, OrderKey: "a0", Type: block.TypeParagraph,
			Props: `{"text":[{"t":"text","v":"Seeded V1"}]}`, PlainText: "Seeded V1",
			Version: 1, CreatedBy: u.ID, UpdatedBy: u.ID, CreatedAt: now, UpdatedAt: now,
		})
		return err
	}); err != nil {
		t.Fatalf("InsertBlockTx: %v", err)
	}

	svc := NewService(st, NewLeaseManager(st, nil))
	blocks, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, 1)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(v1): %v", err)
	}
	if len(blocks) != 1 || blocks[0].PlainText != "Seeded V1" {
		t.Fatalf("unexpected v1 blocks: %+v", blocks)
	}
}

func TestCompactPropsPatchOmittedPlainTextAndSkipInsertRevisions(t *testing.T) {
	ctx := context.Background()
	tmp := t.TempDir()
	st, err := store.Open(ctx, tmp, filepath.Join(tmp, "rev-compact.db"), store.Options{NoLock: true})
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	defer st.Close()

	u, err := st.CreateUser(ctx, "cmp@acme.test", "hash", "Compact User", false)
	if err != nil {
		t.Fatal(err)
	}
	ws, err := st.CreateWorkspace(ctx, "cmp-ws", "Compact WS", u.ID)
	if err != nil {
		t.Fatal(err)
	}
	pg, err := st.CreatePage(ctx, store.CreatePageInput{WorkspaceID: ws.ID, Title: "Compact Deltas", CreatedBy: u.ID})
	if err != nil {
		t.Fatal(err)
	}

	lm := NewLeaseManager(st, nil)
	svc := NewService(st, lm)

	// 1. SkipInsertRevisions on empty page skips insert revisions.
	todoID := ids.New()
	longText := strings.Repeat("LongTodoBody ", 30)
	res1, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:         ws.ID,
		PageID:              pg.ID,
		ActorID:             u.ID,
		BaseVersion:         int64(pg.Version),
		SkipInsertRevisions: true,
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: todoID,
			Type:          block.TypeTodo,
			Props:         json.RawMessage(fmt.Sprintf(`{"checked":false,"text":[{"t":"text","v":%q}]}`, longText)),
		}},
	})
	if err != nil {
		t.Fatalf("SkipInsertRevisions ApplyBatch: %v", err)
	}
	revs1, err := st.ListRevisionsSince(ctx, pg.ID, 0)
	if err != nil || len(revs1) != 0 {
		t.Fatalf("expected 0 revisions when SkipInsertRevisions=true on empty page, got %d err=%v", len(revs1), err)
	}

	// 2. SkipInsertRevisions does NOT skip once page already has live blocks.
	extraID := ids.New()
	res2, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID:         ws.ID,
		PageID:              pg.ID,
		ActorID:             u.ID,
		BaseVersion:         res1.PageVersion,
		SkipInsertRevisions: true,
		Ops: []Op{{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: extraID,
			AfterID:       &todoID,
			Type:          block.TypeParagraph,
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"Second"}]}`),
		}},
	})
	if err != nil {
		t.Fatalf("second ApplyBatch: %v", err)
	}
	revs2, err := st.ListRevisionsSince(ctx, pg.ID, res1.PageVersion)
	if err != nil || len(revs2) != 1 {
		t.Fatalf("expected 1 revision when page already has live blocks, got %d err=%v", len(revs2), err)
	}

	// 3. update_props toggling checked emits compact props_patch without duplicating text or plain_text,
	//    and ReconstructBlocksAtVersion restores exact Props and PlainText.
	res3, err := svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		ActorID:     u.ID,
		BaseVersion: res2.PageVersion,
		Ops: []Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      todoID,
			BlockVersion: 1,
			Patch:        json.RawMessage(`{"checked":true}`),
		}},
	})
	if err != nil {
		t.Fatalf("update_props: %v", err)
	}
	revs3, err := st.ListRevisionsSince(ctx, pg.ID, res2.PageVersion)
	if err != nil || len(revs3) != 1 || revs3[0].Before == nil {
		t.Fatalf("expected 1 update_props revision, got %+v err=%v", revs3, err)
	}
	var deltaMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(*revs3[0].Before), &deltaMap); err != nil {
		t.Fatal(err)
	}
	if _, hasPatch := deltaMap["props_patch"]; !hasPatch {
		t.Fatalf("expected compact props_patch in delta, got %s", *revs3[0].Before)
	}
	if _, hasFullProps := deltaMap["props"]; hasFullProps {
		t.Fatalf("expected props_patch instead of full props, got %s", *revs3[0].Before)
	}
	if _, hasPT := deltaMap["plain_text"]; hasPT {
		t.Fatalf("expected plain_text omitted when props_patch is present, got %s", *revs3[0].Before)
	}

	// Verify props_del also round-trips cleanly via reverseBlockDelta / applyReverseBlockDelta.
	prevBlk := store.Block{
		ID: "b1", WorkspaceID: ws.ID, PageID: pg.ID, Type: block.TypeCode,
		Props: `{"language":"go","code":"fmt.Println(1)","props_schema_version":1}`, PlainText: "fmt.Println(1)", Version: 1,
	}
	nextBlk := prevBlk
	nextBlk.Props = `{"language":"go","caption":"added caption","code":"fmt.Println(1)","props_schema_version":1}`
	nextBlk.Version = 2
	delDelta := reverseBlockDelta(prevBlk, nextBlk)
	if delDelta == nil || !strings.Contains(*delDelta, `"props_del":["caption"]`) {
		t.Fatalf("expected props_del for added key, got %v", delDelta)
	}
	restoredBlk, ok := applyReverseBlockDelta(nextBlk, true, *delDelta, ws.ID, pg.ID, "b1")
	if !ok || restoredBlk.Props != prevBlk.Props || restoredBlk.PlainText != prevBlk.PlainText {
		t.Fatalf("applyReverseBlockDelta props_del mismatch: got %+v want %+v", restoredBlk, prevBlk)
	}

	// Reconstruct before update_props (res2.PageVersion) -> todo checked=false, exact Props & PlainText.
	snapAtRes2, err := svc.ReconstructBlocksAtVersion(ctx, ws.ID, pg.ID, res2.PageVersion)
	if err != nil {
		t.Fatalf("ReconstructBlocksAtVersion(res2): %v", err)
	}
	if len(snapAtRes2) != 2 || !strings.Contains(snapAtRes2[0].Props, `"checked":false`) || snapAtRes2[0].PlainText != longText {
		t.Fatalf("unexpected reconstructed block at res2 (curVer=%d): %+v", res3.PageVersion, snapAtRes2)
	}
}
