package page

import (
	"context"
	"encoding/json"
	"testing"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
)

func TestListBlockOpsConversionAndSpans(t *testing.T) {
	ctx := context.Background()
	env := newTestEnv(t)

	atomicTrue := true
	b1 := ids.New()
	resp, err := env.svc.ApplyBatch(ctx, BatchRequest{
		WorkspaceID: env.wsID,
		PageID:      env.pageID,
		ActorID:     env.userA,
		BaseVersion: 1,
		Atomic:      &atomicTrue,
		Ops: []Op{
			{
				OpID:    ids.New(),
				Kind:    "insert",
				BlockID: b1,
				Type:    block.TypeParagraph,
				Props:   json.RawMessage(`{"text":[{"t":"text","v":"First bullet"}]}`),
			},
			{
				OpID:         ids.New(),
				Kind:         "convert",
				BlockID:      b1,
				BlockVersion: 1,
				Type:         block.TypeBulletList,
				Props:        json.RawMessage(`{"items":[{"text":[]}]}`),
			},
			{
				OpID:         ids.New(),
				Kind:         "update_props",
				BlockID:      b1,
				BlockVersion: 2,
				Patch:        json.RawMessage(`{"items":[{"text":[{"t":"text","v":"One"}],"depth":0},{"text":[{"t":"text","v":"Two"}],"depth":1}]}`),
			},
			{
				OpID:         ids.New(),
				Kind:         "convert",
				BlockID:      b1,
				BlockVersion: 3,
				Type:         block.TypeNumberedList,
				Props:        json.RawMessage(`{"start":2}`),
			},
			{
				OpID:         ids.New(),
				Kind:         "convert",
				BlockID:      b1,
				BlockVersion: 4,
				Type:         block.TypeTodo,
				Props:        json.RawMessage(`{}`),
			},
		},
	})
	if err != nil {
		t.Fatalf("ApplyBatch list ops failed: %v", err)
	}
	if len(resp.Applied) != 5 {
		t.Fatalf("expected 5 applied ops, got %d", len(resp.Applied))
	}

	// Verify helper functions for list spans and multi-item todo text replacement.
	spans, err := extractBlockSpans(block.TypeBulletList, json.RawMessage(`{"items":[{"text":[{"t":"text","v":"A"}]},{"text":[{"t":"text","v":"B"}]}]}`))
	if err != nil || block.PlainText(spans) != "A\nB" {
		t.Fatalf("extractBlockSpans(bullet_list) = %q err=%v", block.PlainText(spans), err)
	}
	replaced, err := replaceBlockTextProps(block.TypeTodo, json.RawMessage(`{"checked":false,"text":[],"items":[{"checked":true,"text":[{"t":"text","v":"Old"}]}]}`), []block.Span{{T: block.SpanText, V: "New"}})
	if err != nil {
		t.Fatalf("replaceBlockTextProps(todo): %v", err)
	}
	var tp block.TodoProps
	_ = json.Unmarshal(replaced, &tp)
	if len(tp.Items) != 1 || block.PlainText(tp.Items[0].Text) != "New" {
		t.Fatalf("expected multi-item todo Items[0].Text updated, got %+v", tp)
	}
}
