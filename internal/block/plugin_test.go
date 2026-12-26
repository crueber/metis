package block

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestValidatePluginEnvelopeAndValidate(t *testing.T) {
	f1 := ids.New()
	f2 := ids.New()
	f3 := ids.New()

	raw := json.RawMessage(`{
		"_schema_version": 2,
		"_search_text": "hello plugin search",
		"_markdown": "## Plugin Heading\n\nBody text",
		"_preview_file_id": "` + f1 + `",
		"_file_ids": ["` + f1 + `", "` + f2 + `", "` + f2 + `", "` + f3 + `", ""],
		"custom_field": {"nested": [1, 2, 3]}
	}`)

	props, plain, err := Validate("acme.diagram", raw)
	if err != nil {
		t.Fatalf("Validate valid plugin props failed: %v", err)
	}
	if plain != "hello plugin search" {
		t.Fatalf("expected plain=%q, got %q", "hello plugin search", plain)
	}
	env := ExtractPluginEnvelope(props)
	if env.SchemaVersion != 2 || env.PreviewFileID != f1 || len(env.FileIDs) != 3 {
		t.Fatalf("unexpected envelope: %+v", env)
	}

	// ExtractFileIDs deduplicates preview + _file_ids.
	gotFiles := ExtractFileIDs("acme.diagram", raw)
	if len(gotFiles) != 3 || gotFiles[0] != f1 || gotFiles[1] != f2 || gotFiles[2] != f3 {
		t.Fatalf("ExtractFileIDs = %v, want [%s %s %s]", gotFiles, f1, f2, f3)
	}

	// Core image/file ExtractFileIDs.
	imgRaw := json.RawMessage(`{"file_id":"` + f1 + `"}`)
	if got := ExtractFileIDs(TypeImage, imgRaw); len(got) != 1 || got[0] != f1 {
		t.Fatalf("ExtractFileIDs(image) = %v", got)
	}
	if got := ExtractFileIDs(TypeImage, json.RawMessage(`{}`)); len(got) != 0 {
		t.Fatalf("ExtractFileIDs(empty image) = %v", got)
	}
	if got := ExtractFileIDs(TypeParagraph, json.RawMessage(`{"text":[]}`)); len(got) != 0 {
		t.Fatalf("ExtractFileIDs(paragraph) = %v", got)
	}
	if got := ExtractFileIDs("acme.diagram", nil); len(got) != 0 {
		t.Fatalf("ExtractFileIDs(empty) = %v", got)
	}

	// Invalid envelope cases.
	badCases := []struct {
		name string
		raw  string
	}{
		{"schema_version_zero", `{"_schema_version": 0}`},
		{"schema_version_string", `{"_schema_version": "1"}`},
		{"search_text_non_string", `{"_search_text": 123}`},
		{"search_text_too_large", `{"_search_text": "` + strings.Repeat("a", MaxPluginSearchTextBytes+1) + `"}`},
		{"search_text_control_char", `{"_search_text": "bad\u0007text"}`},
		{"markdown_non_string", `{"_markdown": true}`},
		{"markdown_too_large", `{"_markdown": "` + strings.Repeat("m", MaxPluginMarkdownBytes+1) + `"}`},
		{"markdown_control_char", `{"_markdown": "bad\u0007md"}`},
		{"preview_non_string", `{"_preview_file_id": 42}`},
		{"preview_bad_uuid", `{"_preview_file_id": "not-a-uuid"}`},
		{"file_ids_non_array", `{"_file_ids": "oops"}`},
		{"file_ids_bad_uuid", `{"_file_ids": ["not-a-uuid"]}`},
		{"file_ids_too_many", func() string {
			arr := make([]string, MaxPluginFileIDs+1)
			for i := range arr {
				arr[i] = ids.New()
			}
			b, _ := json.Marshal(map[string]any{"_file_ids": arr})
			return string(b)
		}()},
	}
	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Validate("acme.diagram", json.RawMessage(tc.raw)); !errors.Is(err, ErrInvalidProps) {
				t.Fatalf("expected ErrInvalidProps for %s, got %v", tc.name, err)
			}
			// ExtractPluginEnvelope safely returns zero value on invalid payload.
			env := ExtractPluginEnvelope(json.RawMessage(tc.raw))
			if env.SchemaVersion != 0 || env.SearchText != "" || env.PreviewFileID != "" || len(env.FileIDs) != 0 {
				t.Fatalf("expected zero envelope on invalid raw, got %+v", env)
			}
		})
	}
	if env := ExtractPluginEnvelope(json.RawMessage(`not json`)); env.SearchText != "" {
		t.Fatalf("expected zero envelope on bad json")
	}
}

func TestExportMarkdownAllBlockTypes(t *testing.T) {
	fid := ids.New()
	cases := []struct {
		name      string
		blockType string
		raw       string
		plain     string
		depth     int
		want      string
	}{
		{"heading", TypeHeading, `{"level":2,"text":[{"t":"text","v":"Sec"}]}`, "", 0, "## Sec\n\n"},
		{"heading_default_lvl", TypeHeading, `{"level":9}`, "Hi", 0, "## Hi\n\n"},
		{"todo_checked", TypeTodo, `{"checked":true,"text":[{"t":"text","v":"Ship"}]}`, "", 1, "  - [x] Ship\n"},
		{"todo_unchecked", TypeTodo, `{"checked":false}`, "Plan", -1, "- [ ] Plan\n"},
		{"code", TypeCode, `{"language":"go","code":"fmt.Println(1)"}`, "", 0, "```go\nfmt.Println(1)\n```\n\n"},
		{"code_fallback", TypeCode, `{"language":"sh"}`, "echo hi", 0, "```sh\necho hi\n```\n\n"},
		{"divider", TypeDivider, `{}`, "", 0, "---\n\n"},
		{"callout", TypeCallout, `{"text":[{"t":"text","v":"Note"}]}`, "", 0, "> Note\n\n"},
		{"table", TypeTable, `{"header":true,"rows":[[[{"t":"text","v":"A|B"}]],[[{"t":"text","v":"1\n2"}]]]}`, "", 0, "| A\\|B |\n| --- |\n| 1 2 |\n\n"},
		{"table_rich_spans", TypeTable, `{"header":true,"rows":[[[{"t":"text","v":"Bold","m":["b"]}],[{"t":"text","v":"Ital","m":["i"]}]],[[{"t":"code","v":"a` + "`" + `b"}],[{"t":"math","v":"x^2"},{"t":"text","v":" "},{"t":"link","v":"Docs","m":["b"],"href":"https://example.com"}]]]}`, "", 0, "| **Bold** | *Ital* |\n| --- | --- |\n| ``a`b`` | $x^2$ [**Docs**](https://example.com) |\n\n"},
		{"table_empty", TypeTable, `{"rows":[]}`, "", 0, ""},
		{"image", TypeImage, `{"file_id":"` + fid + `","caption":"Cap"}`, "", 0, "![Cap](/f/" + fid + ")\n\n"},
		{"file", TypeFile, `{"file_id":"` + fid + `","name":"spec.pdf"}`, "", 0, "[spec.pdf](/f/" + fid + ")\n\n"},
		{"file_default_name", TypeFile, `{"file_id":"` + fid + `"}`, "", 0, "[Attachment](/f/" + fid + ")\n\n"},
		{"paragraph", TypeParagraph, `{}`, "Hello", 1, "  Hello\n\n"},
		{"empty_paragraph", TypeParagraph, `{}`, "", 0, ""},
		{"plugin_markdown", "acme.card", `{"_markdown":"**Card**","_search_text":"Card"}`, "", 0, "**Card**\n\n"},
		{"plugin_search_fallback", "acme.card", `{"_search_text":"Search fallback"}`, "", 1, "  Search fallback\n\n"},
		{"plugin_empty", "acme.card", `{"foo":1}`, "", 0, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := ExportMarkdown(tc.blockType, json.RawMessage(tc.raw), tc.plain, tc.depth)
			if got != tc.want {
				t.Fatalf("ExportMarkdown(%s) = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestSpansToMarkdown(t *testing.T) {
	pid := ids.New()
	uid := ids.New()
	spans := []Span{
		{T: SpanText, V: "b", M: []string{"b"}},
		{T: SpanText, V: " "},
		{T: SpanText, V: "i", M: []string{"i"}},
		{T: SpanText, V: " "},
		{T: SpanText, V: "s", M: []string{"s"}},
		{T: SpanText, V: " "},
		{T: SpanText, V: "u", M: []string{"u"}},
		{T: SpanText, V: " "},
		{T: SpanCode, V: "plain"},
		{T: SpanText, V: " "},
		{T: SpanCode, V: "`wrap`"},
		{T: SpanText, V: " "},
		{T: SpanMath, V: "a+b"},
		{T: SpanText, V: " "},
		{T: SpanLink, V: "Link", M: []string{"i"}, Href: "https://example.com"},
		{T: SpanText, V: " "},
		{T: SpanLink, V: "Bad", Href: "javascript:alert(1)"},
		{T: SpanText, V: " "},
		{T: SpanMention, Kind: "page", ID: pid, V: "PageLink", Href: "/w/ws/p/" + pid},
		{T: SpanText, V: " "},
		{T: SpanMention, Kind: "page", ID: pid, V: "PageNoHref"},
		{T: SpanText, V: " "},
		{T: SpanMention, Kind: "user", ID: uid, V: "@Alice"},
		{T: SpanText, V: " "},
		{T: SpanMention, Kind: "date", V: "2026-12-26"},
	}
	want := "**b** *i* ~~s~~ <u>u</u> `plain` `` `wrap` `` $a+b$ [*Link*](https://example.com) Bad [PageLink](/w/ws/p/" + pid + ") PageNoHref @Alice 2026-12-26"
	if got := SpansToMarkdown(spans); got != want {
		t.Fatalf("SpansToMarkdown() = %q, want %q", got, want)
	}
	if got := SpansToMarkdown(nil); got != "" {
		t.Fatalf("SpansToMarkdown(nil) = %q, want empty", got)
	}
}

func TestValidatePluginManifest(t *testing.T) {
	valid := []byte(`{
		"api_version": 1,
		"type": "acme.diagram",
		"name": "Diagram",
		"description": "Mermaid diagram",
		"group": "visual",
		"entry": "index.js",
		"style": "style.css",
		"aliases": ["mermaid", "flow"],
		"paste": {"priority": 10, "code_fences": ["mermaid"], "html_selectors": ["[data-diagram]"]}
	}`)
	m, err := ValidatePluginManifest(valid)
	if err != nil {
		t.Fatalf("valid manifest rejected: %v", err)
	}
	if m.Sandbox != "trusted" || m.TrailingParagraph == nil || !*m.TrailingParagraph || m.ReadOnlyCapable == nil || !*m.ReadOnlyCapable {
		t.Fatalf("defaults not applied: %+v", m)
	}

	// Default group when omitted.
	minimal := []byte(`{"api_version":1,"type":"pdf","name":"PDF","entry":"./index.js"}`)
	m2, err := ValidatePluginManifest(minimal)
	if err != nil || m2.Group != "advanced" || m2.Entry != "index.js" {
		t.Fatalf("minimal manifest failed: m=%+v err=%v", m2, err)
	}

	bad := []struct {
		name string
		raw  string
	}{
		{"unknown_field", `{"api_version":1,"type":"pdf","name":"PDF","entry":"index.js","extra":1}`},
		{"bad_api_version", `{"api_version":2,"type":"pdf","name":"PDF","entry":"index.js"}`},
		{"bad_type", `{"api_version":1,"type":"BAD TYPE","name":"PDF","entry":"index.js"}`},
		{"shadow_core", `{"api_version":1,"type":"paragraph","name":"Para","entry":"index.js"}`},
		{"empty_name", `{"api_version":1,"type":"pdf","name":"   ","entry":"index.js"}`},
		{"bad_group", `{"api_version":1,"type":"pdf","name":"PDF","group":"bad\u0007","entry":"index.js"}`},
		{"unsupported_sandbox", `{"api_version":1,"type":"pdf","name":"PDF","entry":"index.js","sandbox":"iframe"}`},
		{"entry_traversal", `{"api_version":1,"type":"pdf","name":"PDF","entry":"../evil.js"}`},
		{"entry_abs", `{"api_version":1,"type":"pdf","name":"PDF","entry":"/etc/passwd.js"}`},
		{"entry_wrong_ext", `{"api_version":1,"type":"pdf","name":"PDF","entry":"index.txt"}`},
		{"style_wrong_ext", `{"api_version":1,"type":"pdf","name":"PDF","entry":"index.js","style":"style.js"}`},
		{"style_traversal", `{"api_version":1,"type":"pdf","name":"PDF","entry":"index.js","style":"../a.css"}`},
	}
	for _, tc := range bad {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := ValidatePluginManifest([]byte(tc.raw)); !errors.Is(err, ErrInvalidPluginManifest) {
				t.Fatalf("expected ErrInvalidPluginManifest for %s, got %v", tc.name, err)
			}
		})
	}
}

func TestDiscoverEmbeddedPlugins(t *testing.T) {
	if got, err := DiscoverEmbeddedPlugins(nil, "static/blocks"); err != nil || len(got) != 0 {
		t.Fatalf("nil fs: got=%v err=%v", got, err)
	}
	if got, err := DiscoverEmbeddedPlugins(fstest.MapFS{}, "static/blocks"); err != nil || len(got) != 0 {
		t.Fatalf("missing dir: got=%v err=%v", got, err)
	}

	fsys := fstest.MapFS{
		"static/blocks/zeta/manifest.json":  {Data: []byte(`{"api_version":1,"type":"zeta","name":"Zeta","entry":"index.js","style":"style.css"}`)},
		"static/blocks/zeta/index.js":       {Data: []byte(`export default { type: 'zeta' };`)},
		"static/blocks/zeta/style.css":      {Data: []byte(`.z{}`)},
		"static/blocks/alpha/manifest.json": {Data: []byte(`{"api_version":1,"type":"alpha","name":"Alpha","entry":"index.js"}`)},
		"static/blocks/alpha/index.js":      {Data: []byte(`export default { type: 'alpha' };`)},
		"static/blocks/no-manifest/foo.js":  {Data: []byte(`// ignored`)},
		"static/blocks/README.md":           {Data: []byte(`ignored file`)},
	}
	got, err := DiscoverEmbeddedPlugins(fsys, "static/blocks")
	if err != nil {
		t.Fatalf("DiscoverEmbeddedPlugins failed: %v", err)
	}
	if len(got) != 2 || got[0].Type != "alpha" || got[1].Type != "zeta" {
		t.Fatalf("unexpected discovered order: %+v", got)
	}
	if got[1].EntryURL != "/static/blocks/zeta/index.js" || got[1].StyleURL != "/static/blocks/zeta/style.css" || got[1].Source != "builtin" {
		t.Fatalf("unexpected URLs: %+v", got[1])
	}

	// Missing entry error.
	badEntry := fstest.MapFS{
		"static/blocks/p1/manifest.json": {Data: []byte(`{"api_version":1,"type":"p1","name":"P1","entry":"index.js"}`)},
	}
	if _, err := DiscoverEmbeddedPlugins(badEntry, "static/blocks"); err == nil {
		t.Fatal("expected error for missing embedded entry")
	}

	// Missing style error.
	badStyle := fstest.MapFS{
		"static/blocks/p1/manifest.json": {Data: []byte(`{"api_version":1,"type":"p1","name":"P1","entry":"index.js","style":"style.css"}`)},
		"static/blocks/p1/index.js":      {Data: []byte(`export default {};`)},
	}
	if _, err := DiscoverEmbeddedPlugins(badStyle, "static/blocks"); err == nil {
		t.Fatal("expected error for missing embedded style")
	}

	// Duplicate type error.
	dup := fstest.MapFS{
		"static/blocks/a/manifest.json": {Data: []byte(`{"api_version":1,"type":"same","name":"A","entry":"index.js"}`)},
		"static/blocks/a/index.js":      {Data: []byte(`export default {};`)},
		"static/blocks/b/manifest.json": {Data: []byte(`{"api_version":1,"type":"same","name":"B","entry":"index.js"}`)},
		"static/blocks/b/index.js":      {Data: []byte(`export default {};`)},
	}
	if _, err := DiscoverEmbeddedPlugins(dup, "static/blocks"); err == nil {
		t.Fatal("expected error for duplicate embedded plugin type")
	}
}

func TestDiscoverDiskPlugins(t *testing.T) {
	if got, dirs, err := DiscoverDiskPlugins(""); err != nil || len(got) != 0 || len(dirs) != 0 {
		t.Fatalf("empty dir: got=%v dirs=%v err=%v", got, dirs, err)
	}
	if got, dirs, err := DiscoverDiskPlugins(filepath.Join(t.TempDir(), "does-not-exist")); err != nil || len(got) != 0 || len(dirs) != 0 {
		t.Fatalf("missing dir: got=%v dirs=%v err=%v", got, dirs, err)
	}

	root := t.TempDir()
	plugDir := filepath.Join(root, "note-card")
	if err := os.MkdirAll(plugDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "manifest.json"), []byte(`{"api_version":1,"type":"acme.note-card","name":"Note Card","entry":"index.js","style":"style.css"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "index.js"), []byte(`export default { type: 'acme.note-card' };`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(plugDir, "style.css"), []byte(`.nc{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	// Directory without manifest is ignored.
	_ = os.MkdirAll(filepath.Join(root, "empty-dir"), 0o700)

	// Symlink escaping pluginsDir is ignored.
	outside := t.TempDir()
	_ = os.WriteFile(filepath.Join(outside, "manifest.json"), []byte(`{"api_version":1,"type":"escaped","name":"Escaped","entry":"index.js"}`), 0o600)
	_ = os.WriteFile(filepath.Join(outside, "index.js"), []byte(`export default {};`), 0o600)
	_ = os.Symlink(outside, filepath.Join(root, "escape-link"))

	got, dirs, err := DiscoverDiskPlugins(root)
	if err != nil {
		t.Fatalf("DiscoverDiskPlugins failed: %v", err)
	}
	if len(got) != 1 || got[0].Type != "acme.note-card" || got[0].Source != "disk" {
		t.Fatalf("unexpected disk plugins: %+v", got)
	}
	if got[0].EntryURL != "/plugins/note-card/index.js" || got[0].StyleURL != "/plugins/note-card/style.css" {
		t.Fatalf("unexpected URLs: %+v", got[0])
	}
	if dirs["note-card"] == "" || dirs["escape-link"] != "" {
		t.Fatalf("unexpected dirs map: %+v", dirs)
	}

	// Missing entry file fails discovery.
	badRoot := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badRoot, "broken"), 0o700)
	_ = os.WriteFile(filepath.Join(badRoot, "broken", "manifest.json"), []byte(`{"api_version":1,"type":"broken","name":"Broken","entry":"index.js"}`), 0o600)
	if _, _, err := DiscoverDiskPlugins(badRoot); err == nil {
		t.Fatal("expected error for missing disk plugin entry")
	}

	// Missing style file fails discovery.
	badStyle := t.TempDir()
	_ = os.MkdirAll(filepath.Join(badStyle, "broken"), 0o700)
	_ = os.WriteFile(filepath.Join(badStyle, "broken", "manifest.json"), []byte(`{"api_version":1,"type":"broken","name":"Broken","entry":"index.js","style":"style.css"}`), 0o600)
	_ = os.WriteFile(filepath.Join(badStyle, "broken", "index.js"), []byte(`export default {};`), 0o600)
	if _, _, err := DiscoverDiskPlugins(badStyle); err == nil {
		t.Fatal("expected error for missing disk plugin style")
	}
}
