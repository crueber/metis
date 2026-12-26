package dbview

import (
	"bytes"
	"encoding/csv"
	"errors"
	"strings"
	"testing"
)

func TestSanitizeCSVCell(t *testing.T) {
	cases := []struct {
		val       string
		isNumeric bool
		want      string
	}{
		{"", false, ""},
		{"normal text", false, "normal text"},
		{"=CMD()", false, "'=CMD()"},
		{"+1+1", false, "'+1+1"},
		{"-CMD()", true, "'-CMD()"},
		{"-10", true, "-10"},
		{"-10", false, "'-10"},
		{"+42.5", true, "+42.5"},
		{"  -3.14 ", true, "  -3.14 "},
		{"+Inf", true, "'+Inf"},
		{"-Inf", true, "'-Inf"},
		{"@SUM(A1:A2)", false, "'@SUM(A1:A2)"},
		{"\t=1", false, "'\t=1"},
		{"\r=1", false, "'\r=1"},
		{"  =1", false, "'  =1"},
		{"  +cmd", false, "'  +cmd"},
	}

	for _, tc := range cases {
		got := SanitizeCSVCell(tc.val, tc.isNumeric)
		if got != tc.want {
			t.Errorf("SanitizeCSVCell(%q, %v) = %q, want %q", tc.val, tc.isNumeric, got, tc.want)
		}
	}
}

func TestWriteCSV(t *testing.T) {
	var buf bytes.Buffer
	headers := []string{"=EvilHeader", "Amount", "Notes"}
	rows := [][]CSVCell{
		{
			{Text: "hello, \"world\"", Numeric: false},
			{Text: "-42.5", Numeric: true},
			{Text: "line1\nline2", Numeric: false},
		},
		{
			{Text: "@SUM(1,2)", Numeric: false},
			{Text: "-CMD()", Numeric: true},
			{Text: "  =1+1", Numeric: false},
		},
	}

	if err := WriteCSV(&buf, headers, rows); err != nil {
		t.Fatalf("WriteCSV failed: %v", err)
	}

	records, err := csv.NewReader(&buf).ReadAll()
	if err != nil {
		t.Fatalf("reading generated CSV failed: %v", err)
	}
	if len(records) != 3 {
		t.Fatalf("expected 3 records, got %d", len(records))
	}
	if records[0][0] != "'=EvilHeader" {
		t.Fatalf("unsanitized header: %q", records[0][0])
	}
	if records[1][0] != `hello, "world"` || records[1][1] != "-42.5" || records[1][2] != "line1\nline2" {
		t.Fatalf("unexpected row 1: %#v", records[1])
	}
	if records[2][0] != "'@SUM(1,2)" || records[2][1] != "'-CMD()" || records[2][2] != "'  =1+1" {
		t.Fatalf("unexpected row 2: %#v", records[2])
	}
}

func TestParseAndInferCSVAllTypesAndBOM(t *testing.T) {
	csvBody := "\xef\xbb\xbf" + strings.Join([]string{
		"Score,Name,Done,Due,Homepage,Email,Priority,Priority,Notes",
		"10,Task A,true,2026-01-01,https://example.com,a@acme.test,High,One,\"quoted, note\"",
		"20.5,Task B,false,2026-02-15T10:00:00Z,http://metis.local,b@acme.test,Low,Two,normal",
		"-3,Task C,YES,2026-03-20,https://packden.us,c@acme.test,High,Three,another note",
		"0,Task D,no,2026-04-01,https://docs.test,d@acme.test,Medium,Four,more text",
		"5,Task E,1,2026-05-01,https://a.test,e@acme.test,Low,Five,text five",
		"6,Task F,0,2026-06-01,https://b.test,f@acme.test,High,Six,text six",
	}, "\n")

	parsed, err := ParseAndInferCSV(strings.NewReader(csvBody), MaxCSVImportBytes, MaxCSVImportRows, MaxCSVImportCols)
	if err != nil {
		t.Fatalf("ParseAndInferCSV failed: %v", err)
	}
	if parsed.TotalRows != 6 || len(parsed.Rows) != 6 {
		t.Fatalf("TotalRows = %d, len(Rows) = %d", parsed.TotalRows, len(parsed.Rows))
	}

	wantTypes := map[string]string{
		"Score":        PropNumber,
		"Name":         PropTitle,
		"Done":         PropCheckbox,
		"Due":          PropDate,
		"Homepage":     "url",
		"Email":        "email",
		"Priority":     PropSelect,
		"Priority (2)": PropText, // 4 distinct out of 4 rows -> distinct*2 > nonEmpty -> text
		"Notes":        PropText,
	}

	if len(parsed.Columns) != len(wantTypes) {
		t.Fatalf("got %d columns, want %d", len(parsed.Columns), len(wantTypes))
	}
	for _, col := range parsed.Columns {
		want, ok := wantTypes[col.Name]
		if !ok {
			t.Fatalf("unexpected column name %q", col.Name)
		}
		if col.Type != want {
			t.Errorf("column %q type = %q, want %q", col.Name, col.Type, want)
		}
		if col.Name == "Priority" {
			wantOpts := []string{"High", "Low", "Medium"}
			if len(col.Options) != len(wantOpts) {
				t.Fatalf("Priority options = %v, want %v", col.Options, wantOpts)
			}
			for i := range wantOpts {
				if col.Options[i] != wantOpts[i] {
					t.Errorf("Priority option[%d] = %q, want %q", i, col.Options[i], wantOpts[i])
				}
			}
		}
	}

	if parsed.Rows[0]["Name"] != "Task A" || parsed.Rows[0]["Notes"] != "quoted, note" {
		t.Fatalf("unexpected row 0: %#v", parsed.Rows[0])
	}
}

func TestParseAndInferCSVTitleFallbackAndDeduplication(t *testing.T) {
	csvBody := "ID,ID,ID (2),\n1,a,b,c\n2,d,e,f\n"
	parsed, err := ParseAndInferCSV(strings.NewReader(csvBody), MaxCSVImportBytes, MaxCSVImportRows, MaxCSVImportCols)
	if err != nil {
		t.Fatalf("ParseAndInferCSV failed: %v", err)
	}
	// No "title" or "name" column -> col 0 becomes title.
	if parsed.Columns[0].Type != PropTitle {
		t.Fatalf("col 0 type = %q, want %q", parsed.Columns[0].Type, PropTitle)
	}
	wantNames := []string{"ID", "ID (2)", "ID (2) (2)", "Column 4"}
	for i, want := range wantNames {
		if parsed.Columns[i].Name != want {
			t.Errorf("col[%d].Name = %q, want %q", i, parsed.Columns[i].Name, want)
		}
	}
}

func TestParseAndInferCSVLimitsAndErrors(t *testing.T) {
	if _, err := ParseAndInferCSV(strings.NewReader(""), 1024, 10, 10); !errors.Is(err, ErrCSVEmpty) {
		t.Fatalf("expected ErrCSVEmpty on empty input, got %v", err)
	}
	if _, err := ParseAndInferCSV(strings.NewReader(" , \n1,2\n"), 1024, 10, 10); !errors.Is(err, ErrCSVEmpty) {
		t.Fatalf("expected ErrCSVEmpty on blank headers, got %v", err)
	}
	if _, err := ParseAndInferCSV(strings.NewReader("a,b\n1,2\n"), 4, 10, 10); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge on maxBytes, got %v", err)
	}
	if _, err := ParseAndInferCSV(strings.NewReader("a\n1\n2\n3\n"), 1024, 2, 10); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge on maxRows, got %v", err)
	}
	if _, err := ParseAndInferCSV(strings.NewReader("a,b,c\n1,2,3\n"), 1024, 10, 2); !errors.Is(err, ErrCSVTooLarge) {
		t.Fatalf("expected ErrCSVTooLarge on maxCols, got %v", err)
	}
	if _, err := ParseAndInferCSV(strings.NewReader("a\n\xff\n"), 1024, 10, 10); !errors.Is(err, ErrCSVInvalid) {
		t.Fatalf("expected ErrCSVInvalid on invalid UTF-8, got %v", err)
	}
}

func TestSanitizeCSVCellPercentAndCurrency(t *testing.T) {
	cases := []struct {
		val       string
		isNumeric bool
		want      string
	}{
		{"-42%", true, "-42%"},
		{"+12.5%", true, "+12.5%"},
		{"-$10.50", true, "-$10.50"},
		{"+€99.9", true, "+€99.9"},
		{"-CA$25", true, "-CA$25"},
		{"-1_000%", true, "'-1_000%"},
		{"-CMD()", true, "'-CMD()"},
		{"-42%", false, "'-42%"},
	}
	for _, tc := range cases {
		if got := SanitizeCSVCell(tc.val, tc.isNumeric); got != tc.want {
			t.Errorf("SanitizeCSVCell(%q, %v) = %q, want %q", tc.val, tc.isNumeric, got, tc.want)
		}
	}
}

func TestParseAndInferCSVPercentAndDateRange(t *testing.T) {
	csvBody := strings.Join([]string{
		"Name,Completion,Window,Ratio",
		"Alpha,42%,2026-01-01 → 2026-01-05,0.42",
		"Beta,-12.5%,2026-02-01..2026-02-03,1.5",
		"Gamma,75 %,2026-03-01 -> 2026-03-10,0",
	}, "\n")
	parsed, err := ParseAndInferCSV(strings.NewReader(csvBody), MaxCSVImportBytes, MaxCSVImportRows, MaxCSVImportCols)
	if err != nil {
		t.Fatalf("ParseAndInferCSV: %v", err)
	}
	if parsed.Columns[1].Type != PropNumber || parsed.Columns[1].NumberFormat != "percent" {
		t.Fatalf("Completion col = %+v, want number+percent", parsed.Columns[1])
	}
	if parsed.Columns[2].Type != PropDate {
		t.Fatalf("Window col = %+v, want date", parsed.Columns[2])
	}
	if parsed.Columns[3].Type != PropNumber || parsed.Columns[3].NumberFormat != "" {
		t.Fatalf("Ratio col = %+v, want plain number", parsed.Columns[3])
	}
}
