package page

import (
	"context"
	"encoding/json"
	"errors"
	"testing"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
)

func TestColumnParentingInvariants(t *testing.T) {
	env := newTestEnv(t)
	ctx := context.Background()

	// Helper to run an op batch and assert error / success.
	apply := func(baseVer int64, ops ...Op) (BatchResponse, error) {
		return env.svc.ApplyBatch(ctx, BatchRequest{
			WorkspaceID:    env.wsID,
			PageID:         env.pageID,
			ActorID:        env.userA,
			IdempotencyKey: ids.New(),
			BaseVersion:    baseVer,
			Atomic:         ptrBool(true),
			Ops:            ops,
		})
	}

	// 1) Inserting a column at root or under a paragraph must fail with ErrInvalidMove.
	rootParaID := ids.New()
	res, err := apply(1, Op{
		OpID:          ids.New(),
		Kind:          "insert",
		ClientBlockID: rootParaID,
		Type:          block.TypeParagraph,
		Props:         json.RawMessage(`{"text":[{"t":"text","v":"root"}]}`),
	})
	if err != nil {
		t.Fatalf("seed root para: %v", err)
	}
	ver := res.PageVersion

	if _, err := apply(ver, Op{
		OpID:          ids.New(),
		Kind:          "insert",
		ClientBlockID: ids.New(),
		Type:          block.TypeColumn,
		Props:         json.RawMessage(`{"width":50}`),
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("insert column at root: got err=%v, want ErrInvalidMove", err)
	}

	if _, err := apply(ver, Op{
		OpID:          ids.New(),
		Kind:          "insert",
		ClientBlockID: ids.New(),
		ParentID:      &rootParaID,
		Type:          block.TypeColumn,
		Props:         json.RawMessage(`{"width":50}`),
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("insert column under paragraph: got err=%v, want ErrInvalidMove", err)
	}

	// 2) Valid column_list -> column -> paragraph -> nested child setup.
	colListID := ids.New()
	col1ID := ids.New()
	col2ID := ids.New()
	p1ID := ids.New()
	p2ID := ids.New()
	nestedID := ids.New()

	res, err = apply(ver,
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: colListID,
			AfterID:       &rootParaID,
			Type:          block.TypeColumnList,
			Props:         json.RawMessage(`{}`),
		},
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: col1ID,
			ParentID:      &colListID,
			Prepend:       ptrBool(false),
			Type:          block.TypeColumn,
			Props:         json.RawMessage(`{"width":50}`),
		},
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: col2ID,
			ParentID:      &colListID,
			AfterID:       &col1ID,
			Type:          block.TypeColumn,
			Props:         json.RawMessage(`{"width":50}`),
		},
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: p1ID,
			ParentID:      &col1ID,
			Prepend:       ptrBool(false),
			Type:          block.TypeParagraph,
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"c1-p1"}]}`),
		},
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: p2ID,
			ParentID:      &col1ID,
			AfterID:       &p1ID,
			Type:          block.TypeParagraph,
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"c1-p2"}]}`),
		},
		Op{
			OpID:          ids.New(),
			Kind:          "insert",
			ClientBlockID: nestedID,
			ParentID:      &p1ID,
			Prepend:       ptrBool(false),
			Type:          block.TypeParagraph,
			Props:         json.RawMessage(`{"text":[{"t":"text","v":"nested"}]}`),
		},
	)
	if err != nil {
		t.Fatalf("valid column_list batch: %v", err)
	}
	ver = res.PageVersion

	// 3) Inserting non-column directly under column_list must fail.
	if _, err := apply(ver, Op{
		OpID:          ids.New(),
		Kind:          "insert",
		ClientBlockID: ids.New(),
		ParentID:      &colListID,
		Type:          block.TypeParagraph,
		Props:         json.RawMessage(`{"text":[]}`),
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("insert paragraph under column_list: got err=%v, want ErrInvalidMove", err)
	}

	// 4) Outdenting direct child of column (depth=2) out into column_list must fail.
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "outdent",
		BlockID: p2ID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("outdent direct child of column: got err=%v, want ErrInvalidMove", err)
	}

	// 5) Outdenting column out of column_list must fail.
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "outdent",
		BlockID: col1ID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("outdent column: got err=%v, want ErrInvalidMove", err)
	}

	// 6) Outdenting nested child (depth=3) inside column to depth=2 inside column succeeds.
	res, err = apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "outdent",
		BlockID: nestedID,
	})
	if err != nil {
		t.Fatalf("outdent nested block inside column: %v", err)
	}
	ver = res.PageVersion

	blocks, err := env.store.ListLiveBlocksByPage(ctx, env.pageID)
	if err != nil {
		t.Fatalf("ListLiveBlocksByPage: %v", err)
	}
	foundNested := false
	for _, b := range blocks {
		if b.ID == nestedID {
			foundNested = true
			if b.Depth != 2 || b.ParentBlockID == nil || *b.ParentBlockID != col1ID {
				t.Fatalf("outdented nested block parent/depth mismatch: parent=%v depth=%d, want col1 depth=2", b.ParentBlockID, b.Depth)
			}
		}
	}
	if !foundNested {
		t.Fatalf("nested block %s not found in live blocks", nestedID)
	}

	// 7) Indenting column or column_list or indenting root block into column_list must fail.
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "indent",
		BlockID: col2ID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("indent column: got err=%v, want ErrInvalidMove", err)
	}
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "indent",
		BlockID: colListID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("indent column_list: got err=%v, want ErrInvalidMove", err)
	}
	afterColsID := ids.New()
	res, err = apply(ver, Op{
		OpID:          ids.New(),
		Kind:          "insert",
		ClientBlockID: afterColsID,
		AfterID:       &colListID,
		Type:          block.TypeParagraph,
		Props:         json.RawMessage(`{"text":[{"t":"text","v":"after"}]}`),
	})
	if err != nil {
		t.Fatalf("insert after column_list: %v", err)
	}
	ver = res.PageVersion
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "indent",
		BlockID: afterColsID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("indent paragraph into column_list: got err=%v, want ErrInvalidMove", err)
	}

	// 8) Moving paragraph into column_list or column to root must fail.
	if _, err := apply(ver, Op{
		OpID:     ids.New(),
		Kind:     "move",
		BlockID:  afterColsID,
		ParentID: &colListID,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("move paragraph into column_list: got err=%v, want ErrInvalidMove", err)
	}
	if _, err := apply(ver, Op{
		OpID:     ids.New(),
		Kind:     "move",
		BlockID:  col1ID,
		ParentID: nil,
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("move column to root: got err=%v, want ErrInvalidMove", err)
	}

	// 9) Block-unwrap delete on non-empty column or column_list must fail.
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "delete",
		BlockID: col1ID,
		Mode:    "block",
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("block-delete non-empty column: got err=%v, want ErrInvalidMove", err)
	}
	if _, err := apply(ver, Op{
		OpID:    ids.New(),
		Kind:    "delete",
		BlockID: colListID,
		Mode:    "block",
	}); !errors.Is(err, ErrInvalidMove) {
		t.Fatalf("block-delete non-empty column_list: got err=%v, want ErrInvalidMove", err)
	}
}

func ptrBool(v bool) *bool { return &v }
