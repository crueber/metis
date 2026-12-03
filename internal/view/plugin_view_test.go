package view

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
)

func TestPluginBlockTemplateAndSlashMenu(t *testing.T) {
	r, err := NewRenderer("test-plugin")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	previewID := ids.New()
	attachID := ids.New()
	inputs := []BlockInput{
		{
			ID:       ids.New(),
			Type:     "acme.note-card",
			OrderKey: "a0",
			Version:  1,
			Props:    json.RawMessage(`{"_markdown":"Static card fallback","_preview_file_id":"` + previewID + `"}`),
		},
		{
			ID:       ids.New(),
			Type:     "pdf",
			OrderKey: "a05",
			Version:  1,
			Props:    json.RawMessage(`{"_markdown":"Spec.pdf","_file_ids":["` + attachID + `"]}`),
		},
		{
			ID:       ids.New(),
			Type:     "acme.note-card",
			OrderKey: "a1",
			Version:  1,
			Props:    json.RawMessage(`{"_markdown":"Only markdown fallback"}`),
		},
		{
			ID:       ids.New(),
			Type:     "acme.note-card",
			OrderKey: "a2",
			Version:  1,
			Props:    json.RawMessage(`{}`),
		},
		{
			ID:       ids.New(),
			Type:     "future.uninstalled",
			OrderKey: "a3",
			Version:  1,
			Props:    json.RawMessage(`{"raw":true}`),
		},
	}

	tree, _, _, _ := BuildBlockTree(inputs, true, nil)
	MarkPluginBlocks(tree, map[string]block.PluginManifest{
		"acme.note-card": {
			APIVersion: 1,
			Type:       "acme.note-card",
			Name:       "Note Card",
			Group:      "advanced",
			Entry:      "index.js",
			Aliases:    []string{"card", "sticky"},
		},
		"pdf": {
			APIVersion: 1,
			Type:       "pdf",
			Name:       "PDF",
			Group:      "media",
			Entry:      "index.js",
		},
	}, false)

	if !tree[0].IsPlugin || tree[0].PreviewFileID != previewID || tree[0].FallbackText != "Static card fallback" {
		t.Fatalf("unexpected plugin view b1: %+v", tree[0])
	}
	if !tree[1].IsPlugin || tree[1].FileID != attachID || tree[1].FallbackText != "Spec.pdf" {
		t.Fatalf("unexpected file-backed plugin view bPDF: %+v", tree[1])
	}
	if !tree[2].IsPlugin || tree[2].FallbackText != "Only markdown fallback" {
		t.Fatalf("unexpected plugin view b2: %+v", tree[2])
	}
	if !tree[3].IsPlugin {
		t.Fatalf("expected b3 to be marked IsPlugin via manifest")
	}
	if tree[4].IsPlugin {
		t.Fatalf("expected truly unknown block bUnknown to remain IsPlugin=false")
	}

	rec := httptest.NewRecorder()
	err = r.Render(rec, http.StatusOK, "page", PageData{
		Page: PageDetail{
			ID:           ids.New(),
			Title:        "Plugin Page",
			Version:      1,
			UpdatedLabel: "Just now",
			CanEdit:      true,
		},
		BlockTree: tree,
		SlashPlugins: []block.PluginManifest{
			{
				APIVersion:  1,
				Type:        "acme.note-card",
				Name:        "Note Card",
				Description: "Sticky card",
				Group:       "advanced",
				Aliases:     []string{"card", "sticky"},
			},
		},
	})
	if err != nil {
		t.Fatalf("Render page failed: %v", err)
	}
	if csp := rec.Header().Get("Content-Security-Policy"); !strings.Contains(csp, "frame-src 'self'") || !strings.Contains(csp, "object-src 'self'") || !strings.Contains(csp, "frame-ancestors 'self'") {
		t.Errorf("page editor CSP missing scoped same-origin frame directives: %q", csp)
	}
	html := rec.Body.String()
	for _, want := range []string{
		`class="doc-plugin"`,
		`data-plugin-type="acme.note-card"`,
		`/f/` + previewID,
		`class="doc-file-link doc-plugin-file"`,
		`/f/` + attachID,
		`Only markdown fallback`,
		`Unsupported block type: <code>future.uninstalled</code>`,
		`data-insert="acme.note-card"`,
		`data-aliases="card sticky"`,
		`Note Card`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("rendered page missing %q", want)
		}
	}
}

func TestSetDeferEditableAndMarkPluginBlocksNested(t *testing.T) {
	r, err := NewRenderer("test-defer")
	if err != nil {
		t.Fatalf("NewRenderer: %v", err)
	}

	parentID := ids.New()
	childID := ids.New()
	inputs := []BlockInput{
		{
			ID:       parentID,
			Type:     "paragraph",
			OrderKey: "a0",
			Version:  1,
			Props:    json.RawMessage(`{"text":[{"t":"text","v":"Parent paragraph"}]}`),
		},
		{
			ID:       childID,
			ParentID: parentID,
			Depth:    1,
			Type:     "acme.note-card",
			OrderKey: "a1",
			Version:  1,
			Props:    json.RawMessage(`{"_markdown":"Child card"}`),
		},
	}

	tree, _, _, err := BuildBlockTree(inputs, true, nil)
	if err != nil {
		t.Fatalf("BuildBlockTree: %v", err)
	}
	MarkPluginBlocks(tree, map[string]block.PluginManifest{
		"acme.note-card": {
			APIVersion: 1,
			Type:       "acme.note-card",
			Name:       "Nested Note Card",
			Group:      "advanced",
			Entry:      "index.js",
		},
	}, true)
	if len(tree) != 1 || len(tree[0].Children) != 1 {
		t.Fatalf("expected nested child block, got %+v", tree)
	}
	if !tree[0].Children[0].IsPlugin || !tree[0].Children[0].CanEdit {
		t.Fatalf("expected nested child plugin marked editable before defer: %+v", tree[0].Children[0])
	}

	SetDeferEditable(tree)
	if !tree[0].DeferEditable || !tree[0].Children[0].DeferEditable {
		t.Fatalf("expected DeferEditable=true on parent and child")
	}

	rec := httptest.NewRecorder()
	err = r.Render(rec, http.StatusOK, "page", PageData{
		Page: PageDetail{
			ID:           ids.New(),
			Title:        "Deferred Editable Page",
			Version:      1,
			UpdatedLabel: "Just now",
			CanEdit:      true,
		},
		BlockTree: tree,
	})
	if err != nil {
		t.Fatalf("Render deferred page: %v", err)
	}
	html := rec.Body.String()
	if strings.Contains(html, `contenteditable="`) {
		t.Errorf("deferred editable page should omit SSR contenteditable, got:\n%s", html)
	}
	if !strings.Contains(html, `data-can-edit="false"`) {
		t.Errorf("expected data-can-edit=\"false\" on deferred plugin block")
	}

	if _, err := r.RenderBlock(BlockInput{
		ID:       ids.New(),
		Type:     "paragraph",
		OrderKey: "a0",
		Version:  1,
		Props:    json.RawMessage(`{invalid`),
	}, true, nil); err == nil {
		t.Fatalf("expected RenderBlock error on invalid props")
	}

	if _, err := r.RenderBlock(BlockInput{
		ID:       ids.New(),
		Type:     "acme.note-card",
		OrderKey: "a0",
		Version:  1,
		Props:    json.RawMessage(`{"_markdown":"blocked"}`),
	}, false, nil); err == nil {
		t.Fatalf("expected RenderBlock error for plugin template guard")
	}

	fragRec := httptest.NewRecorder()
	if err := r.RenderFragment(fragRec, http.StatusOK, "nonexistent_fragment", struct{}{}); err == nil {
		t.Fatalf("expected RenderFragment error for missing fragment")
	} else if fragRec.Code != http.StatusInternalServerError {
		t.Fatalf("expected 500 on failed fragment, got %d", fragRec.Code)
	}
}
