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
