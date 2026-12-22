package dbview

import (
	"bytes"
	"encoding/csv"
	"errors"
	"fmt"
	"io"
	"math"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	MaxCSVImportBytes int64 = 2 << 20 // 2 MiB
	MaxCSVImportRows        = 2000
	MaxCSVImportCols        = 50
)

var (
	ErrCSVEmpty    = errors.New("csv is empty or missing headers")
	ErrCSVTooLarge = errors.New("csv exceeds import limit")
	ErrCSVInvalid  = errors.New("invalid csv input")
)

// CSVCell holds a cell string and whether it represents a numeric value for formula-injection checks.
type CSVCell struct {
	Text    string
	Numeric bool
}

// SanitizeCSVCell defends against spreadsheet formula injection by prefixing an apostrophe
// to values starting with (or trimming to) '=', '+', '-', '@', '\t', or '\r', except for
// valid finite numeric strings when isNumeric is true.
func SanitizeCSVCell(val string, isNumeric bool) string {
	if val == "" {
		return ""
	}
	if !isFormulaInjectionPrefix(val[0]) {
		trimmed := strings.TrimSpace(val)
		if trimmed == "" || !isFormulaInjectionPrefix(trimmed[0]) {
			return val
		}
	}
	if isNumeric {
		trimmed := strings.TrimSpace(val)
		if trimmed != "" && !strings.ContainsRune(trimmed, '_') {
			if f, err := strconv.ParseFloat(trimmed, 64); err == nil && !math.IsNaN(f) && !math.IsInf(f, 0) {
				return val
			}
		}
	}
	return "'" + val
}

func isFormulaInjectionPrefix(b byte) bool {
	switch b {
	case '=', '+', '-', '@', '\t', '\r':
		return true
	default:
		return false
	}
}

// WriteCSV writes headers and rows as RFC 4180 CSV with formula-injection sanitization.
func WriteCSV(w io.Writer, headers []string, rows [][]CSVCell) error {
	cw := csv.NewWriter(w)
	if len(headers) > 0 {
		sanitizedHeaders := make([]string, len(headers))
		for i, h := range headers {
			sanitizedHeaders[i] = SanitizeCSVCell(h, false)
		}
		if err := cw.Write(sanitizedHeaders); err != nil {
			return err
		}
	}
	for _, row := range rows {
		rec := make([]string, len(row))
		for i, cell := range row {
			rec[i] = SanitizeCSVCell(cell.Text, cell.Numeric)
		}
		if err := cw.Write(rec); err != nil {
			return err
		}
	}
	cw.Flush()
	return cw.Error()
}

// CSVColumnSpec describes a parsed CSV column and its inferred Metis property type.
type CSVColumnSpec struct {
	Header  string
	Name    string
	Type    string
	Options []string
}

// ParsedCSV holds parsed CSV column specs and row maps keyed by CSVColumnSpec.Name.
type ParsedCSV struct {
	Columns   []CSVColumnSpec
	Rows      []map[string]string
	TotalRows int
}

// ParseAndInferCSV parses a bounded CSV stream, strips an optional UTF-8 BOM,
// deduplicates column names, and infers Metis property types per column.
func ParseAndInferCSV(r io.Reader, maxBytes int64, maxRows int, maxCols int) (ParsedCSV, error) {
	if maxBytes <= 0 {
		maxBytes = MaxCSVImportBytes
	}
	if maxRows <= 0 {
		maxRows = MaxCSVImportRows
	}
	if maxCols <= 0 {
		maxCols = MaxCSVImportCols
	}

	raw, err := io.ReadAll(io.LimitReader(r, maxBytes+1))
	if err != nil {
		return ParsedCSV{}, fmt.Errorf("%w: %v", ErrCSVInvalid, err)
	}
	if int64(len(raw)) > maxBytes {
		return ParsedCSV{}, fmt.Errorf("%w: input exceeds %d bytes", ErrCSVTooLarge, maxBytes)
	}

	raw = bytes.TrimPrefix(raw, []byte{0xEF, 0xBB, 0xBF})
	if !utf8.Valid(raw) {
		return ParsedCSV{}, fmt.Errorf("%w: invalid UTF-8", ErrCSVInvalid)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return ParsedCSV{}, ErrCSVEmpty
	}

	cr := csv.NewReader(bytes.NewReader(raw))
	records, err := cr.ReadAll()
	if err != nil {
		return ParsedCSV{}, fmt.Errorf("%w: %v", ErrCSVInvalid, err)
	}
	if len(records) == 0 || len(records[0]) == 0 {
		return ParsedCSV{}, ErrCSVEmpty
	}

	headers := records[0]
	if len(headers) > maxCols {
		return ParsedCSV{}, fmt.Errorf("%w: column count %d exceeds max %d", ErrCSVTooLarge, len(headers), maxCols)
	}

	hasNonEmptyHeader := false
	for _, h := range headers {
		if strings.TrimSpace(h) != "" {
			hasNonEmptyHeader = true
			break
		}
	}
	if !hasNonEmptyHeader {
		return ParsedCSV{}, ErrCSVEmpty
	}

	dataRecords := records[1:]
	if len(dataRecords) > maxRows {
		return ParsedCSV{}, fmt.Errorf("%w: row count %d exceeds max %d", ErrCSVTooLarge, len(dataRecords), maxRows)
	}

	cols := make([]CSVColumnSpec, len(headers))
	usedNames := make(map[string]struct{}, len(headers))
	for i, h := range headers {
		trimmed := strings.TrimSpace(h)
		base := trimmed
		if base == "" {
			base = fmt.Sprintf("Column %d", i+1)
		}
		name := uniqueColName(base, usedNames)
		cols[i] = CSVColumnSpec{
			Header: trimmed,
			Name:   name,
		}
	}

	titleIdx := selectTitleColumnIndex(cols)
	for i := range cols {
		if i == titleIdx {
			cols[i].Type = PropTitle
			continue
		}
		colVals := make([]string, 0, len(dataRecords))
		for _, rec := range dataRecords {
			if i < len(rec) {
				if v := strings.TrimSpace(rec[i]); v != "" {
					colVals = append(colVals, v)
				}
			}
		}
		typ, opts := inferCSVColumnType(colVals)
		cols[i].Type = typ
		cols[i].Options = opts
	}

	rows := make([]map[string]string, len(dataRecords))
	for rIdx, rec := range dataRecords {
		rowMap := make(map[string]string, len(cols))
		for cIdx, col := range cols {
			if cIdx < len(rec) {
				rowMap[col.Name] = rec[cIdx]
			} else {
				rowMap[col.Name] = ""
			}
		}
		rows[rIdx] = rowMap
	}

	return ParsedCSV{
		Columns:   cols,
		Rows:      rows,
		TotalRows: len(rows),
	}, nil
}

func uniqueColName(base string, used map[string]struct{}) string {
	key := strings.ToLower(base)
	if _, exists := used[key]; !exists {
		used[key] = struct{}{}
		return base
	}
	for suffix := 2; ; suffix++ {
		candidate := fmt.Sprintf("%s (%d)", base, suffix)
		cKey := strings.ToLower(candidate)
		if _, exists := used[cKey]; !exists {
			used[cKey] = struct{}{}
			return candidate
		}
	}
}

func selectTitleColumnIndex(cols []CSVColumnSpec) int {
	if len(cols) == 0 {
		return 0
	}
	if strings.EqualFold(cols[0].Header, "title") || strings.EqualFold(cols[0].Header, "name") {
		return 0
	}
	for i, c := range cols {
		if strings.EqualFold(c.Header, "title") {
			return i
		}
	}
	for i, c := range cols {
		if strings.EqualFold(c.Header, "name") {
			return i
		}
	}
	return 0
}

func inferCSVColumnType(nonEmpty []string) (string, []string) {
	if len(nonEmpty) == 0 {
		return PropText, nil
	}

	allBool := true
	allNum := true
	allDate := true
	allURL := true
	allEmail := true
	maxRunes := 0
	distinctSet := make(map[string]struct{})

	for _, v := range nonEmpty {
		if allBool && !isCSVBool(v) {
			allBool = false
		}
		if allNum && !isCSVNumber(v) {
			allNum = false
		}
		if allDate && !isCSVDate(v) {
			allDate = false
		}
		if allURL && !isCSVURL(v) {
			allURL = false
		}
		if allEmail && !isCSVEmail(v) {
			allEmail = false
		}
		if rc := utf8.RuneCountInString(v); rc > maxRunes {
			maxRunes = rc
		}
		distinctSet[v] = struct{}{}
	}

	switch {
	case allBool:
		return PropCheckbox, nil
	case allNum:
		return PropNumber, nil
	case allDate:
		return PropDate, nil
	case allURL:
		return "url", nil
	case allEmail:
		return "email", nil
	}

	distinctCount := len(distinctSet)
	if len(nonEmpty) >= 3 && distinctCount <= 12 && distinctCount*2 <= len(nonEmpty) && maxRunes <= 40 {
		opts := make([]string, 0, distinctCount)
		for k := range distinctSet {
			opts = append(opts, k)
		}
		sort.Strings(opts)
		return PropSelect, opts
	}

	return PropText, nil
}

func isCSVBool(s string) bool {
	switch strings.ToLower(s) {
	case "true", "false", "yes", "no", "1", "0":
		return true
	default:
		return false
	}
}

func isCSVNumber(s string) bool {
	if strings.ContainsRune(s, '_') {
		return false
	}
	f, err := strconv.ParseFloat(s, 64)
	return err == nil && !math.IsNaN(f) && !math.IsInf(f, 0)
}

func isCSVDate(s string) bool {
	for _, layout := range []string{
		"2006-01-02",
		time.RFC3339Nano,
		time.RFC3339,
		"2006-01-02T15:04:05",
		"2006-01-02 15:04:05",
	} {
		if _, err := time.Parse(layout, s); err == nil {
			return true
		}
	}
	return false
}

func isCSVURL(s string) bool {
	lower := strings.ToLower(s)
	var rest string
	switch {
	case strings.HasPrefix(lower, "https://"):
		rest = s[len("https://"):]
	case strings.HasPrefix(lower, "http://"):
		rest = s[len("http://"):]
	default:
		return false
	}
	if rest == "" {
		return false
	}
	return !strings.ContainsAny(s, " \t\r\n")
}

func isCSVEmail(s string) bool {
	if strings.ContainsAny(s, " \t\r\n") {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at != strings.LastIndexByte(s, '@') {
		return false
	}
	domain := s[at+1:]
	if len(domain) < 3 || !strings.ContainsRune(domain, '.') {
		return false
	}
	if domain[0] == '.' || domain[len(domain)-1] == '.' || strings.Contains(domain, "..") {
		return false
	}
	return true
}
