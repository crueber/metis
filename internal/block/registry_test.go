package block

import (
	"encoding/json"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestRegistryAllTenTypesAndParseProps(t *testing.T) {
	types := KnownTypes()
	if len(types) != 19 {
		t.Fatalf("expected 19 core block types, got %d: %v", len(types), types)
	}
	for _, bt := range types {
		if !IsKnown(bt) {
			t.Errorf("IsKnown(%q) = false", bt)
		}
		if spec, ok := Lookup(bt); !ok || spec.Template != "blocks/"+bt+".html" {
			t.Errorf("Lookup(%q) unexpected: %+v ok=%v", bt, spec, ok)
		}
		if TemplateName(bt) != "blocks/"+bt+".html" {
			t.Errorf("TemplateName(%q) = %q", bt, TemplateName(bt))
		}
	}
	if IsKnown("future_widget") {
		t.Error("expected unknown type to return false")
	}
	if TemplateName("future_widget") != "blocks/unknown.html" {
		t.Errorf("expected unknown template fallback, got %q", TemplateName("future_widget"))
	}

	uid := ids.New()
	pageID := ids.New()
	cases := []struct {
		typ    string
		raw    string
		wantPT string
	}{
		{TypeParagraph, `{"text":[{"t":"text","v":"Hello "},{"t":"mention","id":"` + uid + `","v":"@Maya"}],"color":"blue","bg":"yellow"}`, "Hello @Maya"},
		{TypeHeading, `{"level":1,"toggleable":true,"open":true,"color":"purple","text":[{"t":"text","v":"Major Heading"}]}`, "Major Heading"},
		{TypeHeading, `{"level":3,"text":[{"t":"text","v":"Section"}]}`, "Section"},
		{TypeTodo, `{"checked":true,"text":[{"t":"text","v":"Ship D2"}]}`, "Ship D2"},
		{TypeCallout, `{"icon":"warn","tone":"warning","color":"orange","bg":"muted","text":[{"t":"text","v":"Watch out"}]}`, "Watch out"},
		{TypeToggle, `{"open":true,"color":"green","text":[{"t":"text","v":"Details"}]}`, "Details"},
		{TypeBlockquote, `{"color":"muted","bg":"blue","text":[{"t":"text","v":"Quoted text"}]}`, "Quoted text"},
		{TypeColumnList, `{}`, ""},
		{TypeColumn, `{"width":50}`, ""},
		{TypeEquation, `{"expression":"E = mc^2"}`, "E = mc^2"},
		{TypeTOC, `{}`, ""},
		{TypeBookmark, `{"url":"https://example.com/docs","title":"Docs","description":"Guide","site_name":"Example"}`, "Docs Guide Example https://example.com/docs"},
		{TypeCode, `{"language":"go","caption":"main.go","code":"fmt.Println()"}`, "main.go fmt.Println()"},
		{TypeDivider, `{}`, ""},
		{TypeImage, `{"file_id":"` + uid + `","caption":"Diagram","alt":"Arch","width":800,"height":450}`, "Diagram"},
		{TypeFile, `{"file_id":"` + uid + `","name":"Q4.pdf","size":1234,"mime":"application/pdf"}`, "Q4.pdf"},
		{TypeDatabase, `{"collection_id":"` + uid + `","view_id":"` + pageID + `"}`, ""},
		{TypeTable, `{"header":true,"rows":[[{"t":"text","v":"Col"}],[{"t":"link","href":"/w/acme/p/` + pageID + `","v":"Spec"}]]}`, "Col Spec"},
	}

	for _, tc := range cases {
		t.Run(tc.typ, func(t *testing.T) {
			norm, pt, err := Validate(tc.typ, json.RawMessage(tc.raw))
			if err != nil {
				t.Fatalf("Validate(%s) failed: %v", tc.typ, err)
			}
			if pt != tc.wantPT {
				t.Errorf("plainText = %q, want %q", pt, tc.wantPT)
			}
			if !strings.Contains(string(norm), `"props_schema_version":1`) {
				t.Errorf("expected upgraded props_schema_version:1 in %s", norm)
			}
			parsed, err := ParseProps(tc.typ, norm)
			if err != nil || parsed == nil {
				t.Fatalf("ParseProps(%s) failed: %v", tc.typ, err)
			}
			spec, _ := Lookup(tc.typ)
			pt2, err := spec.PlainText(norm)
			if err != nil || pt2 != tc.wantPT {
				t.Errorf("spec.PlainText(%s) = %q err=%v, want %q", tc.typ, pt2, err, tc.wantPT)
			}
		})
	}

	// Empty defaults and shorthand table cell upgrade (bookmark requires a non-empty http/https URL).
	for _, bt := range types {
		if bt == TypeBookmark {
			if _, _, err := Validate(bt, nil); err == nil {
				t.Errorf("Validate(%s, nil) expected error for empty URL", bt)
			}
			continue
		}
		if _, _, err := Validate(bt, nil); err != nil {
			t.Errorf("Validate(%s, nil) failed: %v", bt, err)
		}
	}
	if _, pt, err := Validate(TypeTable, json.RawMessage(`{"rows":[[{"t":"text","v":"A"},{"t":"text","v":"B"}]]}`)); err != nil || pt != "A B" {
		t.Errorf("table shorthand failed: pt=%q err=%v", pt, err)
	}
	if _, pt, err := Validate(TypeImage, json.RawMessage(`{"alt":"Only alt"}`)); err != nil || pt != "Only alt" {
		t.Errorf("image alt plainText = %q err=%v", pt, err)
	}
	if _, pt, err := Validate(TypeCode, json.RawMessage(`{"caption":"cap"}`)); err != nil || pt != "cap" {
		t.Errorf("code caption plainText = %q err=%v", pt, err)
	}
	if _, pt, err := Validate(TypeCode, json.RawMessage(`{"code":"x := 1"}`)); err != nil || pt != "x := 1" {
		t.Errorf("code body plainText = %q err=%v", pt, err)
	}
}

func TestValidateRejectionsAndLimits(t *testing.T) {
	badCases := []struct {
		name string
		typ  string
		raw  string
	}{
		{"empty_type", "", `{}`},
		{"unknown_prop", TypeParagraph, `{"text":[],"extra":1}`},
		{"bad_heading_type", TypeHeading, `{"level":"2"}`},
		{"bad_heading_level_0", TypeHeading, `{"level":0,"text":[]}`},
		{"bad_heading_level_4", TypeHeading, `{"level":4,"text":[]}`},
		{"bad_todo_checked", TypeTodo, `{"checked":"yes"}`},
		{"bad_callout_icon", TypeCallout, `{"icon":123}`},
		{"bad_callout_icon_len", TypeCallout, `{"icon":"` + strings.Repeat("a", 40) + `"}`},
		{"bad_callout_tone", TypeCallout, `{"tone":"neon","text":[]}`},
		{"bad_callout_tone_type", TypeCallout, `{"tone":123}`},
		{"bad_paragraph_color", TypeParagraph, `{"text":[],"color":"neon"}`},
		{"bad_paragraph_bg", TypeParagraph, `{"text":[],"bg":123}`},
		{"bad_heading_toggleable", TypeHeading, `{"level":2,"toggleable":"yes"}`},
		{"bad_heading_open", TypeHeading, `{"level":2,"open":"yes"}`},
		{"bad_heading_color", TypeHeading, `{"level":2,"color":"red;bg:blue"}`},
		{"bad_callout_color", TypeCallout, `{"color":"chartreuse"}`},
		{"bad_toggle_open", TypeToggle, `{"open":"yes"}`},
		{"bad_toggle_color", TypeToggle, `{"color":"invalid"}`},
		{"bad_blockquote_bg", TypeBlockquote, `{"bg":"invalid"}`},
		{"bad_column_list_prop", TypeColumnList, `{"x":1}`},
		{"bad_column_width_type", TypeColumn, `{"width":"50"}`},
		{"bad_column_width_low", TypeColumn, `{"width":9}`},
		{"bad_column_width_high", TypeColumn, `{"width":91}`},
		{"bad_column_width_neg", TypeColumn, `{"width":-10}`},
		{"bad_equation_type", TypeEquation, `{"expression":123}`},
		{"bad_equation_ctrl", TypeEquation, `{"expression":"a\x00b"}`},
		{"bad_equation_too_long", TypeEquation, `{"expression":"` + strings.Repeat("x", maxEquationRunes+1) + `"}`},
		{"bad_toc_prop", TypeTOC, `{"x":1}`},
		{"bad_bookmark_empty_url", TypeBookmark, `{"url":""}`},
		{"bad_bookmark_url_type", TypeBookmark, `{"url":123}`},
		{"bad_bookmark_url_scheme", TypeBookmark, `{"url":"javascript:alert(1)"}`},
		{"bad_bookmark_url_creds", TypeBookmark, `{"url":"https://user:pass@example.com"}`},
		{"bad_bookmark_url_space", TypeBookmark, `{"url":"https://example.com/a b"}`},
		{"bad_bookmark_url_backslash", TypeBookmark, `{"url":"https://example.com\\bad"}`},
		{"bad_bookmark_url_too_long", TypeBookmark, `{"url":"https://example.com/` + strings.Repeat("a", maxBookmarkURLLen) + `"}`},
		{"bad_bookmark_title_len", TypeBookmark, `{"url":"https://example.com","title":"` + strings.Repeat("t", maxBookmarkTitle+1) + `"}`},
		{"bad_bookmark_desc_len", TypeBookmark, `{"url":"https://example.com","description":"` + strings.Repeat("d", maxBookmarkDesc+1) + `"}`},
		{"bad_bookmark_site_len", TypeBookmark, `{"url":"https://example.com","site_name":"` + strings.Repeat("s", maxBookmarkSiteName+1) + `"}`},
		{"bad_code_lang_type", TypeCode, `{"language":1}`},
		{"bad_code_lang_newline", TypeCode, `{"language":"go\n"}`},
		{"bad_code_caption_type", TypeCode, `{"caption":1}`},
		{"bad_code_caption_newline", TypeCode, `{"caption":"a\nb"}`},
		{"bad_code_type", TypeCode, `{"code":1}`},
		{"bad_code_ctrl", TypeCode, `{"code":"a\x00b"}`},
		{"bad_code_too_big", TypeCode, `{"code":"` + strings.Repeat("x", maxCodeStringBytes+1) + `"}`},
		{"bad_divider_prop", TypeDivider, `{"x":true}`},
		{"bad_image_uuid_type", TypeImage, `{"file_id":1}`},
		{"bad_image_uuid", TypeImage, `{"file_id":"bad"}`},
		{"bad_image_caption_type", TypeImage, `{"caption":1}`},
		{"bad_image_caption", TypeImage, `{"caption":"a\x00b"}`},
		{"bad_image_alt_type", TypeImage, `{"alt":1}`},
		{"bad_image_alt", TypeImage, `{"alt":"a\x00b"}`},
		{"bad_image_width", TypeImage, `{"width":-5}`},
		{"bad_image_height", TypeImage, `{"height":-5}`},
		{"bad_file_uuid_type", TypeFile, `{"file_id":1}`},
		{"bad_file_uuid", TypeFile, `{"file_id":"bad"}`},
		{"bad_file_name_type", TypeFile, `{"name":1}`},
		{"bad_file_name", TypeFile, `{"name":"a\nb"}`},
		{"bad_file_size", TypeFile, `{"size_bytes":-1}`},
		{"bad_file_legacy_size", TypeFile, `{"size":-1}`},
		{"bad_file_mime_type", TypeFile, `{"mime":1}`},
		{"bad_file_mime", TypeFile, `{"mime":"text/\nplain"}`},
		{"bad_database_uuid_type", TypeDatabase, `{"collection_id":1}`},
		{"bad_database_uuid", TypeDatabase, `{"collection_id":"bad"}`},
		{"bad_database_view_type", TypeDatabase, `{"view_id":1}`},
		{"bad_database_view_uuid", TypeDatabase, `{"view_id":"bad"}`},
		{"bad_table_header", TypeTable, `{"header":"yes"}`},
		{"bad_table_rows", TypeTable, `{"rows":"bad"}`},
		{"bad_table_null_cell", TypeTable, `{"rows":[[null]]}`},
		{"bad_table_bad_cell", TypeTable, `{"rows":[[{"t":"text","v":"a","extra":1}]]}`},
		{"bad_table_bad_cell_arr", TypeTable, `{"rows":[[[{"t":"bad"}]]]}`},
		{"bad_table_row_versions_type", TypeTable, `{"rows":[[]],"row_versions":"bad"}`},
		{"bad_table_row_versions", TypeTable, `{"rows":[[]],"row_versions":[1,2]}`},
		{"bad_table_row_version_0", TypeTable, `{"rows":[[]],"row_versions":[0]}`},
		{"bad_table_too_many_rows", TypeTable, `{"rows":` + "[" + strings.Repeat("[],", maxTableRows) + "[]" + `}`},
		{"bad_table_too_many_cols", TypeTable, `{"rows":[[` + strings.Repeat(`[{"t":"text","v":"a"}],`, maxTableCols) + `[{"t":"text","v":"a"}]]]}`},
		{"bad_schema_version", TypeParagraph, `{"props_schema_version":99}`},
		{"bad_schema_type", TypeParagraph, `{"props_schema_version":"1"}`},
		{"not_object", TypeParagraph, `[]`},
		{"bad_json", TypeParagraph, `{`},
		{"invalid_utf8", TypeParagraph, "{\"text\":[{\"t\":\"text\",\"v\":\"\xff\"}]}"},
		{"nesting_over_8", "future_type", `{"a":{"b":{"c":{"d":{"e":{"f":{"g":{"h":{"i":1}}}}}}}}}`},
		{"props_over_64kb", TypeCode, `{"code":"` + strings.Repeat("x", MaxPropsBytes) + `"}`},
	}

	for _, tc := range badCases {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Validate(tc.typ, json.RawMessage(tc.raw)); err == nil {
				t.Fatalf("expected error for %s", tc.name)
			}
		})
	}
}

func TestUnknownTypePreservedReadOnly(t *testing.T) {
	raw := json.RawMessage(`{"future_field":"keep-me","nested":{"a":1}}`)
	norm, pt, err := Validate("future_embed_v2", raw)
	if err != nil {
		t.Fatalf("Validate unknown failed: %v", err)
	}
	if pt != "" {
		t.Errorf("expected empty plain text for unknown type, got %q", pt)
	}
	if string(norm) != `{"future_field":"keep-me","nested":{"a":1}}` {
		t.Errorf("unknown props altered: %s", norm)
	}
	parsed, err := ParseProps("future_embed_v2", raw)
	if err != nil {
		t.Fatalf("ParseProps unknown failed: %v", err)
	}
	up, ok := parsed.(UnknownProps)
	if !ok || !up.ReadOnly || up.Type != "future_embed_v2" {
		t.Errorf("unexpected UnknownProps: %#v", parsed)
	}
}

func TestConversionsAndExtractors(t *testing.T) {
	if !CanConvert(TypeParagraph, TypeHeading) || !CanConvert(TypeTodo, TypeCode) || !CanConvert(TypeCode, TypeCallout) {
		t.Error("expected text-bearing types to be mutually convertible")
	}
	if CanConvert(TypeParagraph, TypeDivider) || CanConvert(TypeImage, TypeFile) || CanConvert("unknown", TypeParagraph) {
		t.Error("expected incompatible or unknown conversion to be disallowed")
	}

	uid := ids.New()
	pageID := ids.New()
	src := json.RawMessage(`{"text":[{"t":"text","v":"Read "},{"t":"link","href":"/w/acme/p/` + pageID + `","v":"Doc"},{"t":"mention","id":"` + uid + `","v":"@Sam"}]}`)

	if same, err := ConvertProps(TypeParagraph, TypeParagraph, src); err != nil || len(same) == 0 {
		t.Fatalf("same-type ConvertProps failed: %v", err)
	}
	if _, err := ConvertProps(TypeParagraph, TypeDivider, src); err == nil {
		t.Fatal("expected error converting paragraph to divider")
	}
	if _, err := ConvertProps(TypeParagraph, TypeHeading, src); err != nil {
		t.Fatalf("ConvertProps paragraph->heading failed: %v", err)
	}

	converted, err := ConvertProps(TypeParagraph, TypeTodo, src)
	if err != nil {
		t.Fatalf("ConvertProps paragraph->todo failed: %v", err)
	}
	var todo TodoProps
	if err := json.Unmarshal(converted, &todo); err != nil || todo.Checked || len(todo.Text) != 3 {
		t.Fatalf("unexpected converted todo: %+v err=%v", todo, err)
	}

	codeRaw, err := ConvertProps(TypeTodo, TypeCode, converted)
	if err != nil {
		t.Fatalf("ConvertProps todo->code failed: %v", err)
	}
	backRaw, err := ConvertProps(TypeCode, TypeCallout, codeRaw)
	if err != nil {
		t.Fatalf("ConvertProps code->callout failed: %v", err)
	}
	var callout CalloutProps
	if err := json.Unmarshal(backRaw, &callout); err != nil || PlainText(callout.Text) != "Read Doc @Sam" {
		t.Fatalf("unexpected callout after roundtrip: %+v err=%v", callout, err)
	}
	if _, err := ConvertProps(TypeCallout, TypeParagraph, backRaw); err != nil {
		t.Fatalf("ConvertProps callout->paragraph failed: %v", err)
	}

	links, mentions, err := ExtractLinksAndMentions(TypeParagraph, src)
	if err != nil || len(links) != 1 || links[0] != pageID || len(mentions) != 1 || mentions[0] != uid {
		t.Errorf("ExtractLinksAndMentions = (%v, %v, %v)", links, mentions, err)
	}
	tableRaw := json.RawMessage(`{"rows":[[{"t":"link","href":"/w/acme/p/` + pageID + `","v":"Doc"}],[{"t":"mention","id":"` + uid + `","v":"@Sam"}]]}`)
	normTable, _, err := Validate(TypeTable, tableRaw)
	if err != nil {
		t.Fatal(err)
	}
	tLinks, tMentions, err := ExtractLinksAndMentions(TypeTable, normTable)
	if err != nil || len(tLinks) != 1 || len(tMentions) != 1 {
		t.Errorf("ExtractLinksAndMentions(table) = (%v, %v, %v)", tLinks, tMentions, err)
	}
	if l, m, err := ExtractLinksAndMentions(TypeDivider, json.RawMessage(`{}`)); err != nil || len(l) != 0 || len(m) != 0 {
		t.Errorf("ExtractLinksAndMentions(divider) unexpected: %v %v %v", l, m, err)
	}
	if l, m, err := ExtractLinksAndMentions("future_type", json.RawMessage(`{}`)); err != nil || len(l) != 0 || len(m) != 0 {
		t.Errorf("ExtractLinksAndMentions(unknown) unexpected: %v %v %v", l, m, err)
	}

	// New text-convertible types (toggle, blockquote) and non-convertible types (column_list, column, equation, toc, bookmark).
	if !CanConvert(TypeParagraph, TypeToggle) || !CanConvert(TypeToggle, TypeBlockquote) || !CanConvert(TypeBlockquote, TypeParagraph) {
		t.Error("expected toggle and blockquote to be text-convertible")
	}
	for _, nc := range []string{TypeColumnList, TypeColumn, TypeEquation, TypeTOC, TypeBookmark} {
		if CanConvert(TypeParagraph, nc) || CanConvert(nc, TypeParagraph) {
			t.Errorf("expected %s not to be text-convertible", nc)
		}
	}
	togRaw, err := ConvertProps(TypeParagraph, TypeToggle, src)
	if err != nil {
		t.Fatalf("ConvertProps paragraph->toggle failed: %v", err)
	}
	bqRaw, err := ConvertProps(TypeToggle, TypeBlockquote, togRaw)
	if err != nil {
		t.Fatalf("ConvertProps toggle->blockquote failed: %v", err)
	}
	for _, tc := range []struct {
		name string
		typ  string
		raw  json.RawMessage
	}{
		{"toggle", TypeToggle, togRaw},
		{"blockquote", TypeBlockquote, bqRaw},
	} {
		l, m, err := ExtractLinksAndMentions(tc.typ, tc.raw)
		if err != nil || len(l) != 1 || l[0] != pageID || len(m) != 1 || m[0] != uid {
			t.Errorf("ExtractLinksAndMentions(%s) = (%v, %v, %v)", tc.name, l, m, err)
		}
	}

	// Bookmark allows http:// without credentials.
	if _, _, err := Validate(TypeBookmark, json.RawMessage(`{"url":"http://example.com/a"}`)); err != nil {
		t.Errorf("expected http bookmark URL to be allowed: %v", err)
	}
	// Column width 0 (auto) and boundary values 10..90.
	for _, raw := range []string{`{"width":0}`, `{"width":10}`, `{"width":90}`} {
		if _, _, err := Validate(TypeColumn, json.RawMessage(raw)); err != nil {
			t.Errorf("expected valid column %s: %v", raw, err)
		}
	}

	// ExportMarkdown coverage for the 7 new block types.
	mdCases := []struct {
		name string
		typ  string
		raw  string
		pt   string
		want string
	}{
		{"toggle_closed", TypeToggle, `{"text":[{"t":"text","v":"More <info>"}]}`, "", "<details><summary>More &lt;info&gt;</summary></details>\n\n"},
		{"toggle_open", TypeToggle, `{"open":true,"text":[{"t":"text","v":"Open"}]}`, "", "<details open><summary>Open</summary></details>\n\n"},
		{"blockquote", TypeBlockquote, `{"text":[{"t":"text","v":"Line 1\nLine 2"}]}`, "", "> Line 1\n> Line 2\n\n"},
		{"equation", TypeEquation, `{"expression":"x^2 + 1"}`, "", "$$\nx^2 + 1\n$$\n\n"},
		{"toc", TypeTOC, `{}`, "", "<!-- toc -->\n\n"},
		{"bookmark_titled", TypeBookmark, `{"url":"https://example.com","title":"Example"}`, "", "[Example](https://example.com)\n\n"},
		{"bookmark_fallback", TypeBookmark, `{"url":"https://example.com"}`, "", "[https://example.com](https://example.com)\n\n"},
		{"column_list", TypeColumnList, `{}`, "", ""},
		{"column", TypeColumn, `{"width":50}`, "", ""},
	}
	for _, tc := range mdCases {
		if got := ExportMarkdown(tc.typ, json.RawMessage(tc.raw), tc.pt, 0); got != tc.want {
			t.Errorf("ExportMarkdown(%s) = %q, want %q", tc.name, got, tc.want)
		}
	}

	// ParseProps + validation error coverage for Card 2 types.
	parseCases := []struct {
		typ string
		raw string
	}{
		{TypeToggle, `{"open":true,"color":"blue","bg":"yellow","text":[{"t":"text","v":"T"}]}`},
		{TypeBlockquote, `{"color":"red","text":[{"t":"text","v":"Q"}]}`},
		{TypeColumnList, `{}`},
		{TypeColumn, `{"width":40}`},
		{TypeEquation, `{"expression":"x^2"}`},
		{TypeTOC, `{}`},
		{TypeBookmark, `{"url":"https://example.com/p","title":"Title","description":"Desc","site_name":"Site"}`},
	}
	for _, tc := range parseCases {
		if _, err := ParseProps(tc.typ, json.RawMessage(tc.raw)); err != nil {
			t.Errorf("ParseProps(%s) failed: %v", tc.typ, err)
		}
	}
	badCases := []struct {
		typ string
		raw string
	}{
		{TypeParagraph, `{"color":"neon"}`},
		{TypeParagraph, `{"bg":"neon"}`},
		{TypeToggle, `{"open":"bad"}`},
		{TypeColumn, `{"width":5}`},
		{TypeColumn, `{"width":95}`},
		{TypeEquation, `{"expression":123}`},
		{TypeBookmark, `{"url":"javascript:alert(1)"}`},
		{TypeBookmark, `{"url":"https://user:pass@example.com"}`},
		{TypeBookmark, `{"url":"https://"}`},
		{TypeBookmark, `{"url":"https://example.com","title":"bad\u0000control"}`},
	}
	for _, tc := range badCases {
		if _, _, err := Validate(tc.typ, json.RawMessage(tc.raw)); err == nil {
			t.Errorf("expected Validate(%s, %s) to fail", tc.typ, tc.raw)
		}
	}
}

func TestValidateCalloutDefaultIconsAndExplicitPreserved(t *testing.T) {
	toneCases := []struct {
		raw  string
		tone string
		icon string
	}{
		{`{}`, "neutral", "note"},
		{`{"tone":"neutral"}`, "neutral", "note"},
		{`{"tone":"info"}`, "info", "info"},
		{`{"tone":"warning"}`, "warning", "warning"},
		{`{"tone":"success"}`, "success", "check"},
		{`{"tone":"danger"}`, "danger", "alert"},
		{`{"tone":"accent"}`, "accent", "tip"},
		{`{"icon":"","tone":"danger"}`, "danger", "alert"},
		{`{"icon":"info","tone":"neutral"}`, "neutral", "info"},
		{`{"icon":"info","tone":"accent"}`, "accent", "info"},
		{`{"icon":"alert","tone":"warning"}`, "warning", "alert"},
	}
	for _, tc := range toneCases {
		parsed, err := ParseProps(TypeCallout, json.RawMessage(tc.raw))
		if err != nil {
			t.Fatalf("ParseProps(%s) failed: %v", tc.raw, err)
		}
		cp, ok := parsed.(CalloutProps)
		if !ok {
			t.Fatalf("expected CalloutProps, got %T", parsed)
		}
		if cp.Tone != tc.tone || cp.Icon != tc.icon {
			t.Errorf("ParseProps(%s) = tone:%q icon:%q, want tone:%q icon:%q", tc.raw, cp.Tone, cp.Icon, tc.tone, tc.icon)
		}
	}
}
