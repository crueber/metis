package view

import (
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/block"
)

var updateGolden = flag.Bool("update", false, "update golden HTML files in testdata")

func goldenBlockProps(t *testing.T, blockType, state string) json.RawMessage {
	t.Helper()
	const sampleUUID = "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44"
	const sampleUserID = "0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c99"

	if state == "malformed" {
		switch blockType {
		case block.TypeParagraph:
			return json.RawMessage(`{"text":[{"t":"link","href":"javascript:alert(1)","v":"bad"}]}`)
		case block.TypeHeading:
			return json.RawMessage(`{"level":4,"text":[{"t":"text","v":"h4 forbidden"}]}`)
		case block.TypeBulletList:
			return json.RawMessage(`{"items":[{"text":[],"depth":9}]}`)
		case block.TypeNumberedList:
			return json.RawMessage(`{"start":0,"items":[{"text":[]}]}`)
		case block.TypeTodo:
			return json.RawMessage(`{"checked":"not-bool","text":[]}`)
		case block.TypeCallout:
			return json.RawMessage(`{"tone":"neon","text":[]}`)
		case block.TypeCode:
			return json.RawMessage(`{"language":"go\u0000bad","code":"x"}`)
		case block.TypeDivider:
			return json.RawMessage(`{"extra_unknown":"nope"}`)
		case block.TypeImage:
			return json.RawMessage(`{"file_id":"not-a-uuid","width":-5}`)
		case block.TypeFile:
			return json.RawMessage(`{"file_id":"bad-uuid","size_bytes":-1}`)
		case block.TypeDatabase:
			return json.RawMessage(`{"collection_id":"not-a-uuid"}`)
		case block.TypeTable:
			return json.RawMessage(`{"rows":[[[{"t":"link","href":"http://insecure.example","v":"x"}]]]}`)
		case block.TypeToggle:
			return json.RawMessage(`{"text":[{"t":"link","href":"javascript:alert(1)","v":"bad"}]}`)
		case block.TypeBlockquote:
			return json.RawMessage(`{"color":"neon-invalid","text":[]}`)
		case block.TypeColumnList:
			return json.RawMessage(`{"extra_unknown":true}`)
		case block.TypeColumn:
			return json.RawMessage(`{"width":5}`)
		case block.TypeEquation:
			return json.RawMessage(`{"expression":"a\u0000b"}`)
		case block.TypeTOC:
			return json.RawMessage(`{"extra_unknown":true}`)
		case block.TypeBookmark:
			return json.RawMessage(`{"url":"javascript:alert(1)"}`)
		}
	}

	switch blockType {
	case block.TypeParagraph:
		switch state {
		case "empty":
			return json.RawMessage(`{"text":[]}`)
		case "typical":
			return json.RawMessage(`{"text":[{"t":"text","v":"Hello "},{"t":"text","v":"world","m":["b"]},{"t":"text","v":" "},{"t":"code","v":"order_key"}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"text": []block.Span{
					{T: block.SpanText, V: strings.Repeat("Editorial ", 40), M: []string{"b", "i"}},
					{T: block.SpanMention, ID: sampleUserID, V: "@Maya"},
					{T: block.SpanText, V: " "},
					{T: block.SpanLink, Href: "https://metis.example/docs", V: "Spec", M: []string{"u"}},
				},
			})
		}

	case block.TypeHeading:
		switch state {
		case "empty":
			return json.RawMessage(`{"level":2,"text":[]}`)
		case "typical":
			return json.RawMessage(`{"level":2,"text":[{"t":"text","v":"Architecture Overview"}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"level": 3,
				"text": []block.Span{
					{T: block.SpanText, V: strings.Repeat("Section ", 20)},
					{T: block.SpanCode, V: "v1"},
				},
			})
		}

	case block.TypeBulletList:
		switch state {
		case "empty":
			return json.RawMessage(`{"items":[{"text":[]}]}`)
		case "typical":
			return json.RawMessage(`{"items":[{"text":[{"t":"text","v":"First item"}]},{"text":[{"t":"text","v":"Nested item"}],"depth":1}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"items": []block.ListItem{
					{Text: []block.Span{{T: block.SpanText, V: strings.Repeat("Bullet ", 15), M: []string{"b"}}}, Depth: 0},
					{Text: []block.Span{{T: block.SpanText, V: "Sub "}, {T: block.SpanLink, Href: "https://metis.example/docs", V: "Doc"}}, Depth: 2},
				},
			})
		}

	case block.TypeNumberedList:
		switch state {
		case "empty":
			return json.RawMessage(`{"start":1,"items":[{"text":[]}]}`)
		case "typical":
			return json.RawMessage(`{"start":1,"items":[{"text":[{"t":"text","v":"Step one"}]},{"text":[{"t":"text","v":"Substep"}],"depth":1},{"text":[{"t":"text","v":"Step two"}]}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"start": 3,
				"items": []block.ListItem{
					{Text: []block.Span{{T: block.SpanText, V: strings.Repeat("Step ", 15)}}, Depth: 0},
					{Text: []block.Span{{T: block.SpanText, V: "Nested alpha"}}, Depth: 1},
					{Text: []block.Span{{T: block.SpanText, V: "Nested roman"}}, Depth: 2},
				},
			})
		}

	case block.TypeTodo:
		switch state {
		case "empty":
			return json.RawMessage(`{"checked":false,"text":[]}`)
		case "typical":
			return json.RawMessage(`{"checked":true,"text":[{"t":"text","v":"Verify ACL order"}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"checked": false,
				"text": []block.Span{
					{T: block.SpanText, V: strings.Repeat("Checklist ", 25), M: []string{"s"}},
					{T: block.SpanLink, Href: "/w/acme/p/" + sampleUUID, V: "Task"},
				},
			})
		}

	case block.TypeCallout:
		switch state {
		case "empty":
			return json.RawMessage(`{"icon":"info","tone":"neutral","text":[]}`)
		case "typical":
			return json.RawMessage(`{"icon":"info","tone":"accent","text":[{"t":"text","v":"WAL mode enabled.","m":["b"]}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"icon": "warning",
				"tone": "warning",
				"text": []block.Span{
					{T: block.SpanText, V: strings.Repeat("Caution ", 30)},
					{T: block.SpanMention, ID: sampleUserID, V: "@Leo"},
				},
			})
		}

	case block.TypeCode:
		switch state {
		case "empty":
			return json.RawMessage(`{"language":"","code":""}`)
		case "typical":
			return json.RawMessage(`{"language":"go","caption":"internal/block/model.go","code":"type Block struct {\n\tID string\n}"}`)
		case "max":
			return mustJSON(t, map[string]any{
				"language": "sql",
				"caption":  strings.Repeat("query_", 20),
				"code":     strings.Repeat("SELECT * FROM block WHERE deleted_at IS NULL;\n", 40),
			})
		}

	case block.TypeDivider:
		return json.RawMessage(`{}`)

	case block.TypeImage:
		switch state {
		case "empty":
			return json.RawMessage(`{}`)
		case "typical":
			return json.RawMessage(`{"file_id":"` + sampleUUID + `","alt":"Architecture diagram","caption":"System overview","width":800,"height":450}`)
		case "max":
			return mustJSON(t, map[string]any{
				"file_id": sampleUUID,
				"alt":     strings.Repeat("Diagram ", 30),
				"caption": strings.Repeat("Caption ", 30),
				"width":   3840,
				"height":  2160,
			})
		}

	case block.TypeFile:
		switch state {
		case "empty":
			return json.RawMessage(`{}`)
		case "typical":
			return json.RawMessage(`{"file_id":"` + sampleUUID + `","name":"q4-plan.pdf","size_bytes":48213,"mime":"application/pdf"}`)
		case "max":
			return mustJSON(t, map[string]any{
				"file_id":    sampleUUID,
				"name":       strings.Repeat("archive-", 20) + ".tar.gz",
				"size_bytes": int64(25 * 1024 * 1024),
				"mime":       "application/gzip",
			})
		}

	case block.TypeDatabase:
		switch state {
		case "empty":
			return json.RawMessage(`{}`)
		case "typical":
			return json.RawMessage(`{"collection_id":"` + sampleUUID + `","view_id":"` + sampleUserID + `"}`)
		case "max":
			return json.RawMessage(`{"collection_id":"` + sampleUUID + `","view_id":"` + sampleUserID + `"}`)
		}

	case block.TypeTable:
		switch state {
		case "empty":
			return json.RawMessage(`{"rows":[],"header":true}`)
		case "typical":
			return json.RawMessage(`{"header":true,"rows":[[{"t":"text","v":"Key"}],[{"t":"code","v":"V"}]],"row_versions":[1,1]}`)
		case "max":
			rows := make([][][]block.Span, 6)
			vers := make([]int64, 6)
			for r := range rows {
				vers[r] = int64(r + 1)
				rows[r] = [][]block.Span{
					{{T: block.SpanText, V: strings.Repeat("Cell ", 10)}},
					{{T: block.SpanLink, Href: "https://metis.example", V: "Doc"}},
					{{T: block.SpanCode, V: "ok"}},
				}
			}
			return mustJSON(t, map[string]any{
				"header":       true,
				"rows":         rows,
				"row_versions": vers,
			})
		}

	case block.TypeToggle:
		switch state {
		case "empty":
			return json.RawMessage(`{"text":[]}`)
		case "typical":
			return json.RawMessage(`{"open":true,"text":[{"t":"text","v":"Toggle details"}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"open":  false,
				"color": "blue",
				"bg":    "blue",
				"text": []block.Span{
					{T: block.SpanText, V: "Styled toggle ", M: []string{"b"}},
					{T: block.SpanMath, V: "E=mc^2"},
				},
			})
		}

	case block.TypeBlockquote:
		switch state {
		case "empty":
			return json.RawMessage(`{"text":[]}`)
		case "typical":
			return json.RawMessage(`{"text":[{"t":"text","v":"Simplicity is prerequisite for reliability."}]}`)
		case "max":
			return mustJSON(t, map[string]any{
				"color": "muted",
				"text": []block.Span{
					{T: block.SpanText, V: strings.Repeat("Quote ", 20), Color: "blue"},
				},
			})
		}

	case block.TypeColumnList:
		return json.RawMessage(`{}`)

	case block.TypeColumn:
		switch state {
		case "empty":
			return json.RawMessage(`{}`)
		case "typical":
			return json.RawMessage(`{"width":50}`)
		case "max":
			return json.RawMessage(`{"width":75}`)
		}

	case block.TypeEquation:
		switch state {
		case "empty":
			return json.RawMessage(`{"expression":""}`)
		case "typical":
			return json.RawMessage(`{"expression":"\\frac{a+b}{\\sqrt{c^2+1}}"}`)
		case "max":
			return mustJSON(t, map[string]any{
				"expression": `\sum_{i=1}^{n} \alpha_i \cdot \int_{0}^{\infty} x^{2} + \text{ok}`,
			})
		}

	case block.TypeTOC:
		return json.RawMessage(`{}`)

	case block.TypeBookmark:
		switch state {
		case "empty":
			return json.RawMessage(`{"url":"https://metis.example"}`)
		case "typical":
			return json.RawMessage(`{"url":"https://metis.example/spec","title":"Metis Architecture","description":"Local-first notes & docs","site_name":"Metis"}`)
		case "max":
			return mustJSON(t, map[string]any{
				"url":         "https://metis.example/long/" + strings.Repeat("path/", 10),
				"title":       strings.Repeat("Bookmark Title ", 12),
				"description": strings.Repeat("Description text ", 20),
				"site_name":   "Metis Example Site",
			})
		}
	}

	t.Fatalf("unexpected blockType=%s state=%s", blockType, state)
	return nil
}

func mustJSON(t *testing.T, v any) json.RawMessage {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatalf("json.Marshal failed: %v", err)
	}
	return json.RawMessage(b)
}

func TestBlockRenderGolden120(t *testing.T) {
	renderer, err := NewRenderer("golden")
	if err != nil {
		t.Fatalf("NewRenderer failed: %v", err)
	}

	types := block.KnownTypes()
	if len(types) != 19 {
		t.Fatalf("expected 19 block types, got %d", len(types))
	}
	states := []string{"empty", "typical", "max", "malformed"}
	perms := []struct {
		mode    string
		canEdit bool
	}{
		{mode: "view", canEdit: false},
		{mode: "comment", canEdit: false},
		{mode: "edit", canEdit: true},
	}

	count := 0
	for _, bt := range types {
		for _, state := range states {
			for _, perm := range perms {
				count++
				caseName := bt + "__" + state + "__" + perm.mode
				t.Run(caseName, func(t *testing.T) {
					in := BlockInput{
						ID:       "0193f0c4-7a2e-7c31-9d0a-000000000001",
						Depth:    0,
						Type:     bt,
						OrderKey: "V",
						Version:  14,
						Props:    goldenBlockProps(t, bt, state),
					}

					rendered, renderErr := renderer.RenderBlock(in, perm.canEdit, nil)
					if state == "malformed" {
						if renderErr == nil {
							t.Fatalf("expected validation error for malformed %s, got nil (html=%s)", bt, rendered)
						}
						if rendered != "" {
							t.Fatalf("malformed block %s emitted partial HTML: %q", bt, rendered)
						}
						return
					}
					if renderErr != nil {
						t.Fatalf("RenderBlock failed for %s: %v", caseName, renderErr)
					}

					assertNoInlineExecutableScriptOrStyle(t, caseName, rendered)
					goldenPath := filepath.Join("testdata", caseName+".golden.html")
					if *updateGolden {
						if err := os.MkdirAll("testdata", 0o755); err != nil {
							t.Fatalf("mkdir testdata: %v", err)
						}
						if err := os.WriteFile(goldenPath, []byte(rendered), 0o644); err != nil {
							t.Fatalf("write golden %s: %v", goldenPath, err)
						}
						return
					}

					wantBytes, readErr := os.ReadFile(goldenPath)
					if readErr != nil {
						t.Fatalf("read golden %s: %v (run with -update to generate)", goldenPath, readErr)
					}
					if rendered != string(wantBytes) {
						t.Errorf("golden mismatch for %s:\ngot:\n%s\nwant:\n%s", caseName, rendered, string(wantBytes))
					}
				})
			}
		}
	}
	if count != 228 {
		t.Fatalf("expected 228 golden cases, ran %d", count)
	}
}
