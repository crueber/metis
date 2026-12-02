package block

import (
	"encoding/json"
	"strings"
	"testing"

	"git.packden.us/crueber/metis/internal/ids"
)

func TestRegistryAllTenTypesAndParseProps(t *testing.T) {
	types := KnownTypes()
	if len(types) != 12 {
		t.Fatalf("expected 12 v1 block types, got %d: %v", len(types), types)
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
		{TypeParagraph, `{"text":[{"t":"text","v":"Hello "},{"t":"mention","id":"` + uid + `","v":"@Maya"}]}`, "Hello @Maya"},
		{TypeHeading, `{"level":1,"text":[{"t":"text","v":"Major Heading"}]}`, "Major Heading"},
		{TypeHeading, `{"level":3,"text":[{"t":"text","v":"Section"}]}`, "Section"},
		{TypeTodo, `{"checked":true,"text":[{"t":"text","v":"Ship D2"}]}`, "Ship D2"},
		{TypeCallout, `{"icon":"warn","tone":"warning","text":[{"t":"text","v":"Watch out"}]}`, "Watch out"},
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

	// Empty defaults and shorthand table cell upgrade
	for _, bt := range types {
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
}
