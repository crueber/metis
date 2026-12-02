package block

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestListBlocksValidationConversionLinksAndExport(t *testing.T) {
	uid := ids.New()
	pid := ids.New()

	// 1. Bullet list validation + plain text + links/mentions + Markdown export.
	bulletRaw := json.RawMessage(`{
		"items": [
			{"text": [{"t": "text", "v": "Top "}, {"t": "mention", "id": "` + uid + `", "v": "@Alice"}], "depth": 0},
			{"text": [{"t": "link", "href": "/w/acme/p/` + pid + `", "v": "Spec"}], "depth": 1}
		]
	}`)
	normB, plainB, err := Validate(TypeBulletList, bulletRaw)
	if err != nil {
		t.Fatalf("Validate bullet_list: %v", err)
	}
	if plainB != "Top @Alice\nSpec" {
		t.Fatalf("bullet plainText = %q", plainB)
	}
	links, mentions, err := ExtractLinksAndMentions(TypeBulletList, normB)
	if err != nil || len(links) != 1 || links[0] != pid || len(mentions) != 1 || mentions[0] != uid {
		t.Fatalf("ExtractLinksAndMentions(bullet_list) = links=%v mentions=%v err=%v", links, mentions, err)
	}
	if md := ExportMarkdown(TypeBulletList, normB, plainB, 0); md != "- Top @Alice\n  - Spec\n\n" {
		t.Fatalf("ExportMarkdown(bullet_list) = %q", md)
	}

	// 1b. ParseProps and PlainText spec callbacks on bullet_list, numbered_list, and todo.
	if p, err := ParseProps(TypeBulletList, normB); err != nil {
		t.Fatalf("ParseProps bullet_list: %v", err)
	} else if bp := p.(BulletListProps); len(bp.Items) != 2 {
		t.Fatalf("unexpected BulletListProps: %+v", bp)
	}
	if spec, ok := Lookup(TypeBulletList); !ok {
		t.Fatal("missing bullet_list spec")
	} else if pt, err := spec.PlainText(normB); err != nil || pt != plainB {
		t.Fatalf("bullet_list spec.PlainText = %q err=%v", pt, err)
	}
	if _, _, err := Validate(TypeBulletList, json.RawMessage(`{"items":[]}`)); err != nil {
		t.Fatalf("empty bullet items validate: %v", err)
	}

	// 2. Numbered list validation + custom start + nested counters in Markdown export.
	numRaw := json.RawMessage(`{
		"start": 3,
		"items": [
			{"text": [{"t": "text", "v": "Third"}], "depth": 0},
			{"text": [{"t": "text", "v": "Nested A"}], "depth": 1},
			{"text": [{"t": "text", "v": "Nested B"}], "depth": 1},
			{"text": [{"t": "text", "v": "Fourth"}], "depth": 0}
		]
	}`)
	normN, plainN, err := Validate(TypeNumberedList, numRaw)
	if err != nil {
		t.Fatalf("Validate numbered_list: %v", err)
	}
	if !strings.Contains(plainN, "Third") || !strings.Contains(plainN, "Fourth") {
		t.Fatalf("numbered plainText = %q", plainN)
	}
	wantNumMD := "3. Third\n  1. Nested A\n  2. Nested B\n4. Fourth\n\n"
	if md := ExportMarkdown(TypeNumberedList, normN, plainN, 0); md != wantNumMD {
		t.Fatalf("ExportMarkdown(numbered_list) = %q, want %q", md, wantNumMD)
	}

	// 3. Multi-item Todo validation + legacy mirror + links/mentions + Markdown export.
	todoRaw := json.RawMessage(`{
		"items": [
			{"checked": true, "text": [{"t": "text", "v": "Done task"}], "depth": 0},
			{"checked": false, "text": [{"t": "text", "v": "Sub task"}], "depth": 1}
		]
	}`)
	normT, plainT, err := Validate(TypeTodo, todoRaw)
	if err != nil {
		t.Fatalf("Validate multi-item todo: %v", err)
	}
	if plainT != "Done task\nSub task" {
		t.Fatalf("todo plainText = %q", plainT)
	}
	parsedT, err := ParseProps(TypeTodo, normT)
	if err != nil {
		t.Fatalf("ParseProps todo: %v", err)
	}
	tp := parsedT.(TodoProps)
	if !tp.Checked || PlainText(tp.Text) != "Done task" || len(tp.NormalizedItems()) != 2 {
		t.Fatalf("unexpected TodoProps: %+v", tp)
	}
	if md := ExportMarkdown(TypeTodo, normT, plainT, 0); md != "- [x] Done task\n  - [ ] Sub task\n" {
		t.Fatalf("ExportMarkdown(multi-item todo) = %q", md)
	}

	// 4. Conversions: bullet -> numbered -> todo -> paragraph -> bullet preserve all items/text.
	asNum, err := ConvertProps(TypeBulletList, TypeNumberedList, normB)
	if err != nil {
		t.Fatalf("ConvertProps bullet -> numbered: %v", err)
	}
	asTodo, err := ConvertProps(TypeNumberedList, TypeTodo, asNum)
	if err != nil {
		t.Fatalf("ConvertProps numbered -> todo: %v", err)
	}
	var convTodo TodoProps
	_ = json.Unmarshal(asTodo, &convTodo)
	if len(convTodo.Items) != 2 || convTodo.Items[1].Depth != 1 {
		t.Fatalf("list->list conversion lost items/depth: %+v", convTodo)
	}
	asPara, err := ConvertProps(TypeTodo, TypeParagraph, asTodo)
	if err != nil {
		t.Fatalf("ConvertProps todo -> paragraph: %v", err)
	}
	var convPara ParagraphProps
	_ = json.Unmarshal(asPara, &convPara)
	if PlainText(convPara.Text) != "Top @Alice\nSpec" {
		t.Fatalf("todo -> paragraph text = %q", PlainText(convPara.Text))
	}
	backBullet, err := ConvertProps(TypeParagraph, TypeBulletList, asPara)
	if err != nil {
		t.Fatalf("ConvertProps paragraph -> bullet: %v", err)
	}
	var convBullet BulletListProps
	_ = json.Unmarshal(backBullet, &convBullet)
	if len(convBullet.Items) != 1 || PlainText(convBullet.Items[0].Text) != "Top @Alice\nSpec" {
		t.Fatalf("paragraph -> bullet items = %+v", convBullet.Items)
	}

	if p, err := ParseProps(TypeNumberedList, normN); err != nil {
		t.Fatalf("ParseProps numbered_list: %v", err)
	} else if np := p.(NumberedListProps); np.Start != 3 || len(np.Items) != 4 {
		t.Fatalf("unexpected NumberedListProps: %+v", np)
	}
	if _, _, err := ExtractLinksAndMentions(TypeTodo, normT); err != nil {
		t.Fatalf("ExtractLinksAndMentions(todo): %v", err)
	}
	if spec, ok := Lookup(TypeTodo); ok {
		if pt, err := spec.PlainText(normT); err != nil || pt != plainT {
			t.Fatalf("todo spec.PlainText = %q err=%v", pt, err)
		}
		if pt, err := spec.PlainText(json.RawMessage(`{"checked":false,"text":[{"t":"text","v":"Legacy"}]}`)); err != nil || pt != "Legacy" {
			t.Fatalf("legacy todo spec.PlainText = %q err=%v", pt, err)
		}
	}
	// Conversions covering remaining list/text combinations.
	if _, err := ConvertProps(TypeTodo, TypeBulletList, normT); err != nil {
		t.Fatalf("ConvertProps todo -> bullet_list: %v", err)
	}
	if _, err := ConvertProps(TypeParagraph, TypeNumberedList, json.RawMessage(`{"text":[{"t":"text","v":"P"}]}`)); err != nil {
		t.Fatalf("ConvertProps paragraph -> numbered_list: %v", err)
	}
	if _, err := ConvertProps(TypeParagraph, TypeTodo, json.RawMessage(`{"text":[{"t":"text","v":"P"}]}`)); err != nil {
		t.Fatalf("ConvertProps paragraph -> todo: %v", err)
	}

	// 5. Invalid list payloads fail closed.
	for _, tc := range []struct {
		typ string
		raw string
	}{
		{TypeBulletList, `{"items":"bad"}`},
		{TypeBulletList, `{"items":[{"text":[],"depth":5}]}`},
		{TypeBulletList, `{"items":[{"text":[],"checked":true}]}`},
		{TypeBulletList, `{"items":[null]}`},
		{TypeNumberedList, `{"start":0,"items":[{"text":[]}]}`},
		{TypeNumberedList, `{"start":10000,"items":[{"text":[]}]}`},
		{TypeTodo, `{"items":[{"text":[],"checked":"yes"}]}`},
	} {
		if _, _, err := Validate(tc.typ, json.RawMessage(tc.raw)); !errors.Is(err, ErrInvalidProps) {
			t.Errorf("Validate(%s, %s) expected ErrInvalidProps, got %v", tc.typ, tc.raw, err)
		}
	}
}
