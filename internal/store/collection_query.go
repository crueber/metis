package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	maxFilterNestingDepth = 3
	maxCollectionSortKeys = 5
)

// CollectionFilterRule is a parameterized SQL predicate for saved view filters.
type CollectionFilterRule struct {
	PropertyID   string
	PropertyType string
	Op           string // "eq" | "neq" | "contains" | "not_contains" | "is_empty" | "is_not_empty" | "gt" | "gte" | "lt" | "lte"
	Value        string
	AltValue     string     // optional normalized option label/id alternate
	NumValue     *float64   // optional numeric comparison value
	TSValue      *time.Time // optional timestamp comparison value
	TSUpper      *time.Time // optional upper timestamp bound for whole-day ranges [TSValue, TSUpper)
	MultiValues  []string   // optional list of target values (multi_select / relation / person)
}

// CollectionFilterNode holds either a leaf rule or a nested filter group.
type CollectionFilterNode struct {
	Rule  *CollectionFilterRule  `json:"rule,omitempty"`
	Group *CollectionFilterGroup `json:"group,omitempty"`
}

// CollectionFilterGroup combines rules or nested groups with "and" or "or" (max depth 3).
type CollectionFilterGroup struct {
	Op    string                 `json:"op"` // "and" | "or"
	Rules []CollectionFilterNode `json:"rules"`
}

// CollectionSortRule defines one sort key for multi-column collection sorting.
type CollectionSortRule struct {
	Kind       string // "id" | "status" | "number" | "date" | "title" | "text" | "created_time" | "last_edited_time" | "created_by" | "last_edited_by" | ...
	PropertyID string
	Dir        string // "asc" | "desc"
}

// QueryCollectionRowsInput configures global SQL filtering, sorting, counting, and keyset pagination.
type QueryCollectionRowsInput struct {
	WorkspaceID      string
	CollectionID     string
	SavedFilters     []CollectionFilterRule
	FilterGroup      *CollectionFilterGroup
	QuickFilter      string // "all" | "active" | "done"
	StatusPropertyID string
	StatusOptionIDs  []string // ordered option IDs for status option-order ranking
	SortKind         string   // "id" | "status" | "number" | "date" | "title" | "text"
	SortPropertyID   string
	SortDir          string // "asc" | "desc"
	Sorts            []CollectionSortRule
	GroupPropertyID  string // optional; when set, computes global board counts per group value
	Limit            int
	Cursor           string
}

// QueryCollectionRowsResult holds the paginated globally-sorted rows plus global counts.
type QueryCollectionRowsResult struct {
	Rows          []CollectionRow
	TotalBeforeQF int
	FilteredTotal int
	BoardCounts   map[string]int // keyed by lower(sort_text), "" for uncategorized
	HasMore       bool
	NextCursor    string
}

type collectionCursorKey struct {
	isNull bool
	numVal float64
	strVal string
	rowNum int
	pageID string
}

type multiSortCursorPart struct {
	Null bool    `json:"n,omitempty"`
	Num  float64 `json:"f,omitempty"`
	Str  string  `json:"s,omitempty"`
}

type multiSortCursorPayload struct {
	Keys     []multiSortCursorPart `json:"k"`
	OrderKey string                `json:"o"`
	PageID   string                `json:"-"`
}

func encodeCollectionCursor(sortKind string, isNull bool, numVal float64, strVal string, rowNum int, pageID string) string {
	nullFlag := "0"
	if isNull {
		nullFlag = "1"
	}
	valPart := strVal
	if isNumericSortKind(sortKind) {
		if !isNull {
			valPart = strconv.FormatFloat(numVal, 'g', -1, 64)
		} else {
			valPart = ""
		}
	}
	key := fmt.Sprintf("%s|%d|%s", nullFlag, rowNum, valPart)
	return ids.EncodeCursor(key, pageID)
}

func decodeCollectionCursor(sortKind, cursor string) (collectionCursorKey, error) {
	k, pid, err := ids.DecodeCursor(cursor)
	if err != nil || pid == "" {
		return collectionCursorKey{}, errors.New("invalid cursor")
	}
	parts := strings.SplitN(k, "|", 3)
	if len(parts) != 3 {
		return collectionCursorKey{}, errors.New("invalid cursor")
	}
	if parts[0] != "0" && parts[0] != "1" {
		return collectionCursorKey{}, errors.New("invalid cursor")
	}
	rowNum, err := strconv.Atoi(parts[1])
	if err != nil {
		return collectionCursorKey{}, errors.New("invalid cursor")
	}
	out := collectionCursorKey{
		isNull: parts[0] == "1",
		rowNum: rowNum,
		pageID: pid,
	}
	if !out.isNull {
		if isNumericSortKind(sortKind) {
			f, ferr := strconv.ParseFloat(parts[2], 64)
			if ferr != nil {
				return collectionCursorKey{}, errors.New("invalid cursor")
			}
			out.numVal = f
		} else {
			out.strVal = parts[2]
		}
	}
	return out, nil
}

func encodeMultiSortCursor(keys []multiSortCursorPart, orderKey, pageID string) string {
	b, _ := json.Marshal(multiSortCursorPayload{
		Keys:     keys,
		OrderKey: orderKey,
	})
	return ids.EncodeCursor(string(b), pageID)
}

func decodeMultiSortCursor(cursor string, keyCount int) (multiSortCursorPayload, error) {
	k, pid, err := ids.DecodeCursor(cursor)
	if err != nil || pid == "" {
		return multiSortCursorPayload{}, errors.New("invalid cursor")
	}
	var payload multiSortCursorPayload
	if err := json.Unmarshal([]byte(k), &payload); err != nil {
		return multiSortCursorPayload{}, errors.New("invalid cursor")
	}
	if len(payload.Keys) != keyCount {
		return multiSortCursorPayload{}, errors.New("invalid cursor")
	}
	payload.PageID = pid
	return payload, nil
}

func isNumericSortKind(kind string) bool {
	switch kind {
	case "id", "number", "checkbox", "status":
		return true
	default:
		return false
	}
}

func isPageLevelSortKind(kind string) bool {
	switch kind {
	case "id", "title", "created_time", "last_edited_time", "created_by", "last_edited_by":
		return true
	default:
		return false
	}
}

func parseFilterTimestamp(raw string) (time.Time, bool) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return time.Time{}, false
	}
	if t, err := parseTime(s); err == nil {
		return t, true
	}
	if t, err := time.Parse("2006-01-02", s); err == nil {
		return t.UTC(), true
	}
	return time.Time{}, false
}

func (s *Store) tsQueryParam(t time.Time) any {
	if s.isPostgres() {
		return t.UTC()
	}
	return formatTime(t)
}

func (s *Store) buildFilterGroupSQL(group *CollectionFilterGroup, depth int) (string, []any, error) {
	if group == nil || len(group.Rules) == 0 {
		return "", nil, nil
	}
	if depth > maxFilterNestingDepth {
		return "", nil, fmt.Errorf("filter group exceeds maximum nesting depth (%d)", maxFilterNestingDepth)
	}
	op := " AND "
	if strings.EqualFold(strings.TrimSpace(group.Op), "or") {
		op = " OR "
	}

	parts := make([]string, 0, len(group.Rules))
	var args []any
	for _, node := range group.Rules {
		if node.Group != nil {
			subSQL, subArgs, err := s.buildFilterGroupSQL(node.Group, depth+1)
			if err != nil {
				return "", nil, err
			}
			if subSQL != "" {
				parts = append(parts, "("+subSQL+")")
				args = append(args, subArgs...)
			}
			continue
		}
		if node.Rule != nil {
			rSQL, rArgs := s.buildFilterRuleSQL(*node.Rule)
			if rSQL != "" {
				parts = append(parts, "("+rSQL+")")
				args = append(args, rArgs...)
			}
		}
	}
	if len(parts) == 0 {
		return "", nil, nil
	}
	return strings.Join(parts, op), args, nil
}

func (s *Store) buildFilterRuleSQL(f CollectionFilterRule) (string, []any) {
	isPG := s.isPostgres()
	op := strings.ToLower(strings.TrimSpace(f.Op))
	if op == "" {
		op = "eq"
	}

	containsTitleExpr := "instr(lower(p.title), ?) > 0"
	unquoteValExpr := `lower(trim(fv.value, '"'))`
	containsValExpr := `(instr(lower(COALESCE(fv.sort_text, '')), ?) > 0 OR instr(lower(trim(fv.value, '"')), ?) > 0)`
	if isPG {
		containsTitleExpr = "strpos(lower(p.title), ?) > 0"
		unquoteValExpr = `lower(btrim(fv.value::text, '"'))`
		containsValExpr = `(strpos(lower(COALESCE(fv.sort_text, '')), ?) > 0 OR strpos(lower(btrim(fv.value::text, '"')), ?) > 0)`
	}

	target := strings.ToLower(strings.TrimSpace(f.Value))
	alt := strings.ToLower(strings.TrimSpace(f.AltValue))
	if alt == "" {
		alt = target
	}

	switch f.PropertyType {
	case "title":
		switch op {
		case "is_empty":
			return "(p.title IS NULL OR trim(p.title) = '')", nil
		case "is_not_empty":
			return "(p.title IS NOT NULL AND trim(p.title) != '')", nil
		case "neq":
			return "lower(p.title) != ?", []any{target}
		case "contains":
			return containsTitleExpr, []any{target}
		case "not_contains":
			return "NOT (" + containsTitleExpr + ")", []any{target}
		case "gt":
			return "lower(p.title) > ?", []any{target}
		case "gte":
			return "lower(p.title) >= ?", []any{target}
		case "lt":
			return "lower(p.title) < ?", []any{target}
		case "lte":
			return "lower(p.title) <= ?", []any{target}
		default:
			return "lower(p.title) = ?", []any{target}
		}

	case "created_time", "last_edited_time":
		col := "p.created_at"
		if f.PropertyType == "last_edited_time" {
			col = "p.updated_at"
		}
		switch op {
		case "is_empty":
			return col + " IS NULL", nil
		case "is_not_empty":
			return col + " IS NOT NULL", nil
		}
		var tsStart time.Time
		var hasTS bool
		if f.TSValue != nil {
			tsStart = f.TSValue.UTC()
			hasTS = true
		} else {
			tsStart, hasTS = parseFilterTimestamp(f.Value)
		}
		if !hasTS {
			if op == "neq" {
				return "1 = 1", nil
			}
			return "1 = 0", nil
		}
		if f.TSUpper != nil && (op == "eq" || op == "neq") {
			tsExpr := col + " >= ? AND " + col + " < ?"
			if op == "neq" {
				tsExpr = "NOT (" + tsExpr + ")"
			}
			return tsExpr, []any{s.tsQueryParam(tsStart), s.tsQueryParam(f.TSUpper.UTC())}
		}
		cmpSQL := "="
		switch op {
		case "neq":
			cmpSQL = "!="
		case "gt":
			cmpSQL = ">"
		case "gte":
			cmpSQL = ">="
		case "lt":
			cmpSQL = "<"
		case "lte":
			cmpSQL = "<="
		}
		return col + " " + cmpSQL + " ?", []any{s.tsQueryParam(tsStart)}

	case "created_by", "last_edited_by":
		rawCol := "p.created_by"
		if f.PropertyType == "last_edited_by" {
			rawCol = "p.updated_by"
		}
		castCol := "CAST(" + rawCol + " AS text)"
		switch op {
		case "is_empty":
			return rawCol + " IS NULL", nil
		case "is_not_empty":
			return rawCol + " IS NOT NULL", nil
		}
		if len(f.MultiValues) > 0 {
			vals := normalizeLowerValues(f.MultiValues)
			if len(vals) == 0 {
				if op == "neq" || op == "not_contains" {
					return "1 = 1", nil
				}
				return "1 = 0", nil
			}
			ph, args := inClauseArgs(vals)
			if op == "neq" || op == "not_contains" {
				return "lower(" + castCol + ") NOT IN (" + ph + ")", args
			}
			return "lower(" + castCol + ") IN (" + ph + ")", args
		}
		switch op {
		case "neq":
			return "lower(" + castCol + ") != ?", []any{target}
		case "contains":
			if isPG {
				return "strpos(lower(" + castCol + "), ?) > 0", []any{target}
			}
			return "instr(lower(" + castCol + "), ?) > 0", []any{target}
		case "not_contains":
			if isPG {
				return "strpos(lower(" + castCol + "), ?) = 0", []any{target}
			}
			return "instr(lower(" + castCol + "), ?) = 0", []any{target}
		default:
			return "lower(" + castCol + ") = ?", []any{target}
		}
	}

	// Empty / non-empty checks for row_values-backed properties.
	switch op {
	case "is_empty":
		return `NOT EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND CAST(fv.value AS text) NOT IN ('null', '""', '[]', '{}', '')
		)`, []any{f.PropertyID}
	case "is_not_empty":
		return `EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND CAST(fv.value AS text) NOT IN ('null', '""', '[]', '{}', '')
		)`, []any{f.PropertyID}
	}

	// Numeric comparisons (NumValue or number property).
	var numVal float64
	var hasNum bool
	if f.NumValue != nil {
		numVal = *f.NumValue
		hasNum = true
	} else if f.PropertyType == "number" && strings.TrimSpace(f.Value) != "" {
		if parsed, err := strconv.ParseFloat(strings.TrimSpace(f.Value), 64); err == nil {
			numVal = parsed
			hasNum = true
		}
	}
	if hasNum && (op == "gt" || op == "gte" || op == "lt" || op == "lte" || op == "eq" || op == "neq") {
		cmpSQL := "="
		switch op {
		case "gt":
			cmpSQL = ">"
		case "gte":
			cmpSQL = ">="
		case "lt":
			cmpSQL = "<"
		case "lte":
			cmpSQL = "<="
		}
		if op == "neq" {
			return `NOT EXISTS (
				SELECT 1 FROM row_values fv
				WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
				  AND fv.sort_num IS NOT NULL AND fv.sort_num = ?
			)`, []any{f.PropertyID, numVal}
		}
		return `EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND fv.sort_num IS NOT NULL AND fv.sort_num ` + cmpSQL + ` ?
		)`, []any{f.PropertyID, numVal}
	}

	// Date / timestamp comparisons (TSValue or date property).
	if f.TSValue != nil || f.PropertyType == "date" {
		var tsStart time.Time
		var hasTS bool
		if f.TSValue != nil {
			tsStart = f.TSValue.UTC()
			hasTS = true
		} else {
			tsStart, hasTS = parseFilterTimestamp(f.Value)
		}
		if hasTS && (f.TSUpper != nil || op == "gt" || op == "gte" || op == "lt" || op == "lte" || op == "eq" || op == "neq") {
			tsLHS := "datetime(fv.sort_ts)"
			tsBound := func(t time.Time) (string, any) {
				return "datetime(?)", formatTime(t)
			}
			if isPG {
				tsLHS = "fv.sort_ts"
				tsBound = func(t time.Time) (string, any) {
					return "?", t.UTC()
				}
			}
			if f.TSUpper != nil && (op == "eq" || op == "neq") {
				b1Expr, b1Arg := tsBound(tsStart)
				b2Expr, b2Arg := tsBound(f.TSUpper.UTC())
				existsPrefix := "EXISTS"
				if op == "neq" {
					existsPrefix = "NOT EXISTS"
				}
				return existsPrefix + ` (
					SELECT 1 FROM row_values fv
					WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
					  AND fv.sort_ts IS NOT NULL AND ` + tsLHS + ` >= ` + b1Expr + ` AND ` + tsLHS + ` < ` + b2Expr + `
				)`, []any{f.PropertyID, b1Arg, b2Arg}
			}
			if f.TSValue != nil || op == "gt" || op == "gte" || op == "lt" || op == "lte" {
				cmpSQL := "="
				switch op {
				case "gt":
					cmpSQL = ">"
				case "gte":
					cmpSQL = ">="
				case "lt":
					cmpSQL = "<"
				case "lte":
					cmpSQL = "<="
				}
				bExpr, bArg := tsBound(tsStart)
				existsPrefix := "EXISTS"
				if op == "neq" {
					existsPrefix = "NOT EXISTS"
					cmpSQL = "="
				}
				return existsPrefix + ` (
					SELECT 1 FROM row_values fv
					WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
					  AND fv.sort_ts IS NOT NULL AND ` + tsLHS + ` ` + cmpSQL + ` ` + bExpr + `
				)`, []any{f.PropertyID, bArg}
			}
		}
	}

	// Multi-value match (multi_select, relation, person).
	if len(f.MultiValues) > 0 {
		vals := normalizeLowerValues(f.MultiValues)
		if len(vals) == 0 {
			if op == "neq" || op == "not_contains" {
				return "1 = 1", nil
			}
			return "1 = 0", nil
		}
		ph, inArgs := inClauseArgs(vals)
		arrayCond := `EXISTS (SELECT 1 FROM json_each(CASE WHEN json_type(fv.value) = 'array' THEN fv.value ELSE '[]' END) je WHERE lower(CAST(je.value AS text)) IN (` + ph + `))`
		if isPG {
			arrayCond = `EXISTS (SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(fv.value) = 'array' THEN fv.value ELSE '[]'::jsonb END) je(val) WHERE lower(je.val) IN (` + ph + `))`
		}
		existsPrefix := "EXISTS"
		if op == "neq" || op == "not_contains" {
			existsPrefix = "NOT EXISTS"
		}
		args := make([]any, 0, 1+len(inArgs)*3)
		args = append(args, f.PropertyID)
		args = append(args, inArgs...)
		args = append(args, inArgs...)
		args = append(args, inArgs...)
		return existsPrefix + ` (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND (lower(COALESCE(fv.sort_text, '')) IN (` + ph + `) OR ` + unquoteValExpr + ` IN (` + ph + `) OR ` + arrayCond + `)
		)`, args
	}

	arrayElemEq := `EXISTS (SELECT 1 FROM json_each(CASE WHEN json_type(fv.value) = 'array' THEN fv.value ELSE '[]' END) je WHERE lower(CAST(je.value AS text)) = ?)`
	if isPG {
		arrayElemEq = `EXISTS (SELECT 1 FROM jsonb_array_elements_text(CASE WHEN jsonb_typeof(fv.value) = 'array' THEN fv.value ELSE '[]'::jsonb END) je(val) WHERE lower(je.val) = ?)`
	}

	switch op {
	case "neq":
		return `NOT EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND (lower(COALESCE(fv.sort_text, '')) = ? OR lower(COALESCE(fv.sort_text, '')) = ? OR ` + unquoteValExpr + ` = ? OR ` + arrayElemEq + `)
		)`, []any{f.PropertyID, target, alt, target, target}
	case "contains":
		return `EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND ` + containsValExpr + `
		)`, []any{f.PropertyID, target, target}
	case "not_contains":
		return `NOT EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND ` + containsValExpr + `
		)`, []any{f.PropertyID, target, target}
	case "gt", "gte", "lt", "lte":
		cmpSQL := ">"
		switch op {
		case "gte":
			cmpSQL = ">="
		case "lt":
			cmpSQL = "<"
		case "lte":
			cmpSQL = "<="
		}
		return `EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND fv.sort_text IS NOT NULL AND fv.sort_text != '' AND lower(fv.sort_text) ` + cmpSQL + ` ?
		)`, []any{f.PropertyID, target}
	default: // "eq"
		return `EXISTS (
			SELECT 1 FROM row_values fv
			WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
			  AND (lower(COALESCE(fv.sort_text, '')) = ? OR lower(COALESCE(fv.sort_text, '')) = ? OR ` + unquoteValExpr + ` = ? OR ` + arrayElemEq + `)
		)`, []any{f.PropertyID, target, alt, target, target}
	}
}

func normalizeLowerValues(vals []string) []string {
	seen := make(map[string]bool, len(vals))
	out := make([]string, 0, len(vals))
	for _, v := range vals {
		nv := strings.ToLower(strings.TrimSpace(v))
		if nv == "" || seen[nv] {
			continue
		}
		seen[nv] = true
		out = append(out, nv)
	}
	return out
}

// QueryCollectionRows executes global SQL filtering, global SQL sorting (including status option-order rank
// and multi-column sorting), global counts (total and board columns), and stable keyset pagination.
func (s *Store) QueryCollectionRows(ctx context.Context, in QueryCollectionRowsInput) (QueryCollectionRowsResult, error) {
	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	sortDir := strings.ToLower(strings.TrimSpace(in.SortDir))
	if sortDir != "desc" {
		sortDir = "asc"
	}
	sortKind := in.SortKind
	if sortKind == "" {
		sortKind = "id"
	}

	var prefix string
	if err := s.reader.QueryRowContext(ctx,
		s.rebind(`SELECT row_id_prefix FROM collection WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
		in.WorkspaceID, in.CollectionID).Scan(&prefix); errors.Is(err, sql.ErrNoRows) {
		return QueryCollectionRowsResult{}, ErrNotFound
	} else if err != nil {
		return QueryCollectionRowsResult{}, err
	}

	// Build saved-filter WHERE clause (used for TotalBeforeQF and all subsequent queries).
	baseWhere := []string{
		"p.workspace_id = ?",
		"p.collection_id = ?",
		"p.kind = 'row'",
		"p.deleted_at IS NULL",
	}
	baseArgs := []any{in.WorkspaceID, in.CollectionID}

	var activeFilterGroup *CollectionFilterGroup
	if in.FilterGroup != nil {
		activeFilterGroup = in.FilterGroup
	} else if len(in.SavedFilters) > 0 {
		nodes := make([]CollectionFilterNode, 0, len(in.SavedFilters))
		for i := range in.SavedFilters {
			r := in.SavedFilters[i]
			nodes = append(nodes, CollectionFilterNode{Rule: &r})
		}
		activeFilterGroup = &CollectionFilterGroup{Op: "and", Rules: nodes}
	}
	if activeFilterGroup != nil {
		fSQL, fArgs, err := s.buildFilterGroupSQL(activeFilterGroup, 1)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		if fSQL != "" {
			baseWhere = append(baseWhere, "("+fSQL+")")
			baseArgs = append(baseArgs, fArgs...)
		}
	}

	// Global count matching saved filters (before quickFilter).
	var totalBeforeQF int
	// #nosec G202 -- baseWhere holds constant parameterized SQL predicates; all values bound via ?
	if err := s.reader.QueryRowContext(ctx,
		s.rebind(`SELECT COUNT(*) FROM page p WHERE `+strings.Join(baseWhere, " AND ")+`;`),
		baseArgs...).Scan(&totalBeforeQF); err != nil {
		return QueryCollectionRowsResult{}, err
	}

	// Apply quickFilter ("active" | "done") on top of baseWhere.
	filtWhere := append([]string(nil), baseWhere...)
	filtArgs := append([]any(nil), baseArgs...)
	if in.StatusPropertyID != "" {
		switch in.QuickFilter {
		case "done":
			filtWhere = append(filtWhere, `EXISTS (
				SELECT 1 FROM row_values qf
				WHERE qf.workspace_id = p.workspace_id AND qf.row_page_id = p.id AND qf.property_id = ?
				  AND lower(COALESCE(qf.sort_text, '')) = 'done'
			)`)
			filtArgs = append(filtArgs, in.StatusPropertyID)
		case "active":
			filtWhere = append(filtWhere, `NOT EXISTS (
				SELECT 1 FROM row_values qf
				WHERE qf.workspace_id = p.workspace_id AND qf.row_page_id = p.id AND qf.property_id = ?
				  AND lower(COALESCE(qf.sort_text, '')) = 'done'
			)`)
			filtArgs = append(filtArgs, in.StatusPropertyID)
		}
	}

	filteredTotal := totalBeforeQF
	if in.QuickFilter == "done" || in.QuickFilter == "active" {
		// #nosec G202 -- filtWhere holds constant parameterized SQL predicates; all values bound via ?
		if err := s.reader.QueryRowContext(ctx,
			s.rebind(`SELECT COUNT(*) FROM page p WHERE `+strings.Join(filtWhere, " AND ")+`;`),
			filtArgs...).Scan(&filteredTotal); err != nil {
			return QueryCollectionRowsResult{}, err
		}
	}

	// Global board counts per group column across ALL filtered rows (never page-local).
	var boardCounts map[string]int
	if in.GroupPropertyID != "" {
		boardCounts = make(map[string]int)
		bcArgs := append([]any{in.GroupPropertyID}, filtArgs...)
		// #nosec G202 -- filtWhere holds constant SQL fragments; all filter values bound via ?
		bcRows, err := s.reader.QueryContext(ctx, s.rebind(`
			SELECT lower(COALESCE(gv.sort_text, '')), COUNT(*)
			FROM page p
			LEFT JOIN row_values gv ON gv.workspace_id = p.workspace_id AND gv.row_page_id = p.id AND gv.property_id = ?
			WHERE `+strings.Join(filtWhere, " AND ")+`
			GROUP BY lower(COALESCE(gv.sort_text, ''));`), bcArgs...)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		for bcRows.Next() {
			var gKey string
			var cnt int
			if err := bcRows.Scan(&gKey, &cnt); err != nil {
				_ = bcRows.Close()
				return QueryCollectionRowsResult{}, err
			}
			boardCounts[gKey] = cnt
		}
		if err := bcRows.Close(); err != nil {
			return QueryCollectionRowsResult{}, err
		}
		if err := bcRows.Err(); err != nil {
			return QueryCollectionRowsResult{}, err
		}
	}

	// Multi-column sort path when Sorts is provided.
	if len(in.Sorts) > 0 {
		return s.queryCollectionRowsMultiSort(ctx, prefix, in, filtWhere, filtArgs, totalBeforeQF, filteredTotal, boardCounts, limit)
	}

	var curKey *collectionCursorKey
	if strings.TrimSpace(in.Cursor) != "" {
		ck, err := decodeCollectionCursor(sortKind, in.Cursor)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		curKey = &ck
	}

	// Build SQL JOIN, sort expressions, ORDER BY, and keyset cursor predicate (single-sort fallback).
	isPG := s.isPostgres()
	var joinSQL string
	var joinArgs []any
	var selectNullExpr, selectNumExpr, selectStrExpr string
	var orderExprs []string
	var cursorPred string
	var cursorArgs []any

	dirSQL := "ASC"
	cmpOp := ">"
	if sortDir == "desc" {
		dirSQL = "DESC"
		cmpOp = "<"
	}

	switch sortKind {
	case "status":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		rankExpr, caseArgs := buildStatusRankExpr("sv", in.StatusOptionIDs)
		return s.queryCollectionRowsWithCTE(ctx, prefix, in, filtWhere, filtArgs, totalBeforeQF, filteredTotal, boardCounts,
			joinSQL, joinArgs, rankExpr, caseArgs, true, sortKind, sortDir, curKey, limit)

	case "number":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		selectNullExpr = "CASE WHEN sv.sort_num IS NULL THEN 1 ELSE 0 END"
		selectNumExpr = "COALESCE(sv.sort_num, 0)"
		selectStrExpr = "CAST('' AS text)"
		orderExprs = []string{
			"(sv.sort_num IS NULL) ASC",
			"sv.sort_num " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			if curKey.isNull {
				cursorPred = "(sv.sort_num IS NULL AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?)))"
				cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
			} else {
				cursorPred = fmt.Sprintf("((sv.sort_num IS NULL) OR (sv.sort_num %s ?) OR (sv.sort_num = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", cmpOp)
				cursorArgs = []any{curKey.numVal, curKey.numVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
			}
		}

	case "checkbox":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		selectNullExpr = "0"
		selectNumExpr = "COALESCE(sv.sort_num, 0)"
		selectStrExpr = "CAST('' AS text)"
		orderExprs = []string{
			"COALESCE(sv.sort_num, 0) " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			cursorPred = fmt.Sprintf("((COALESCE(sv.sort_num, 0) %s ?) OR (COALESCE(sv.sort_num, 0) = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", cmpOp)
			cursorArgs = []any{curKey.numVal, curKey.numVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
		}

	case "date":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		dateNullPred := "(sv.sort_ts IS NULL OR sv.sort_ts = '')"
		selectStrExpr = "COALESCE(sv.sort_ts, '')"
		if isPG {
			dateNullPred = "(sv.sort_ts IS NULL)"
			selectStrExpr = `COALESCE(to_char(sv.sort_ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), '')`
		}
		selectNullExpr = "CASE WHEN " + dateNullPred + " THEN 1 ELSE 0 END"
		selectNumExpr = "0"
		orderExprs = []string{
			dateNullPred + " ASC",
			"sv.sort_ts " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			if curKey.isNull {
				cursorPred = "(" + dateNullPred + " AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?)))"
				cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
			} else {
				cursorPred = fmt.Sprintf("(%s OR (sv.sort_ts %s ?) OR (sv.sort_ts = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", dateNullPred, cmpOp)
				cursorArgs = []any{curKey.strVal, curKey.strVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
			}
		}

	case "title":
		selectNullExpr = "CASE WHEN p.title = '' THEN 1 ELSE 0 END"
		selectNumExpr = "0"
		selectStrExpr = "lower(p.title)"
		orderExprs = []string{
			"(p.title = '') ASC",
			"lower(p.title) " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			if curKey.isNull {
				cursorPred = "(p.title = '' AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?)))"
				cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
			} else {
				cursorPred = fmt.Sprintf("((p.title = '') OR (lower(p.title) %s ?) OR (lower(p.title) = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", cmpOp)
				cursorArgs = []any{curKey.strVal, curKey.strVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
			}
		}

	case "text":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		selectNullExpr = "CASE WHEN sv.sort_text IS NULL OR sv.sort_text = '' THEN 1 ELSE 0 END"
		selectNumExpr = "0"
		selectStrExpr = "lower(COALESCE(sv.sort_text, ''))"
		orderExprs = []string{
			"(sv.sort_text IS NULL OR sv.sort_text = '') ASC",
			"lower(COALESCE(sv.sort_text, '')) " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			if curKey.isNull {
				cursorPred = "((sv.sort_text IS NULL OR sv.sort_text = '') AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?)))"
				cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
			} else {
				cursorPred = fmt.Sprintf("((sv.sort_text IS NULL OR sv.sort_text = '') OR (lower(COALESCE(sv.sort_text, '')) %s ?) OR (lower(COALESCE(sv.sort_text, '')) = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", cmpOp)
				cursorArgs = []any{curKey.strVal, curKey.strVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
			}
		}

	default: // "id"
		selectNullExpr = "0"
		selectNumExpr = "COALESCE(p.row_number, 0)"
		selectStrExpr = "CAST('' AS text)"
		orderExprs = []string{
			"COALESCE(p.row_number, 0) " + dirSQL,
			"p.id " + dirSQL,
		}
		if curKey != nil {
			cursorPred = fmt.Sprintf("(COALESCE(p.row_number, 0) %s ? OR (COALESCE(p.row_number, 0) = ? AND p.id %s ?))", cmpOp, cmpOp)
			cursorArgs = []any{int(curKey.numVal), int(curKey.numVal), curKey.pageID}
		}
	}

	whereParts := append([]string(nil), filtWhere...)
	queryArgs := make([]any, 0, len(joinArgs)+len(filtArgs)+len(cursorArgs)+1)
	queryArgs = append(queryArgs, joinArgs...)
	queryArgs = append(queryArgs, filtArgs...)
	if cursorPred != "" {
		whereParts = append(whereParts, cursorPred)
		queryArgs = append(queryArgs, cursorArgs...)
	}
	queryArgs = append(queryArgs, limit+1)

	// #nosec G202 -- SQL expressions and WHERE predicates are built from constant fragments; values bound via ?
	sqlQuery := s.rebind(`SELECT ` + pageColumnsList("p") + `, ` + selectNullExpr + `, ` + selectNumExpr + `, ` + selectStrExpr + `
		FROM page p` + joinSQL + `
		WHERE ` + strings.Join(whereParts, " AND ") + `
		ORDER BY ` + strings.Join(orderExprs, ", ") + `
		LIMIT ?;`)

	return s.scanAndHydrateCollectionQuery(ctx, prefix, in.WorkspaceID, sortKind, totalBeforeQF, filteredTotal, boardCounts, limit, sqlQuery, queryArgs)
}

func buildStatusRankExpr(alias string, statusOptionIDs []string) (string, []any) {
	var caseParts strings.Builder
	var caseArgs []any
	if len(statusOptionIDs) > 0 {
		caseParts.WriteString("CASE lower(COALESCE(" + alias + ".sort_text, ''))")
		for i, oid := range statusOptionIDs {
			caseParts.WriteString(fmt.Sprintf(" WHEN ? THEN %d", i))
			caseArgs = append(caseArgs, strings.ToLower(oid))
		}
		caseParts.WriteString(" ELSE NULL END")
	} else {
		caseParts.WriteString("CASE lower(COALESCE(" + alias + ".sort_text, '')) WHEN 'todo' THEN 0 WHEN 'doing' THEN 1 WHEN 'done' THEN 2 ELSE NULL END")
	}
	return caseParts.String(), caseArgs
}

func (s *Store) queryCollectionRowsMultiSort(
	ctx context.Context,
	prefix string,
	in QueryCollectionRowsInput,
	filtWhere []string,
	filtArgs []any,
	totalBeforeQF, filteredTotal int,
	boardCounts map[string]int,
	limit int,
) (QueryCollectionRowsResult, error) {
	sorts := in.Sorts
	if len(sorts) > maxCollectionSortKeys {
		sorts = sorts[:maxCollectionSortKeys]
	}

	var curPayload *multiSortCursorPayload
	if strings.TrimSpace(in.Cursor) != "" {
		cp, err := decodeMultiSortCursor(in.Cursor, len(sorts))
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		curPayload = &cp
	}

	isPG := s.isPostgres()
	var selectExprs []string
	var outerCols []string
	var selectArgs []any
	var joinParts []string
	var joinArgs []any
	var orderExprs []string

	for i, sr := range sorts {
		kind := strings.ToLower(strings.TrimSpace(sr.Kind))
		if kind == "" {
			kind = "id"
		}
		dir := "ASC"
		if strings.EqualFold(strings.TrimSpace(sr.Dir), "desc") {
			dir = "DESC"
		}
		nullAlias := fmt.Sprintf("_sk%d_null", i)
		valAlias := fmt.Sprintf("_sk%d_val", i)
		outerCols = append(outerCols, nullAlias, valAlias)

		svAlias := fmt.Sprintf("sv%d", i)
		if !isPageLevelSortKind(kind) {
			joinParts = append(joinParts, fmt.Sprintf(
				` LEFT JOIN row_values %s ON %s.workspace_id = p.workspace_id AND %s.row_page_id = p.id AND %s.property_id = ?`,
				svAlias, svAlias, svAlias, svAlias,
			))
			joinArgs = append(joinArgs, sr.PropertyID)
		}

		switch kind {
		case "id":
			selectExprs = append(selectExprs,
				"0 AS "+nullAlias,
				"COALESCE(p.row_number, 0) AS "+valAlias,
			)
		case "number":
			selectExprs = append(selectExprs,
				fmt.Sprintf("CASE WHEN %s.sort_num IS NULL THEN 1 ELSE 0 END AS %s", svAlias, nullAlias),
				fmt.Sprintf("COALESCE(%s.sort_num, 0) AS %s", svAlias, valAlias),
			)
		case "checkbox":
			selectExprs = append(selectExprs,
				"0 AS "+nullAlias,
				fmt.Sprintf("COALESCE(%s.sort_num, 0) AS %s", svAlias, valAlias),
			)
		case "status":
			rankExpr, caseArgs := buildStatusRankExpr(svAlias, in.StatusOptionIDs)
			selectExprs = append(selectExprs,
				fmt.Sprintf("CASE WHEN (%s) IS NULL THEN 1 ELSE 0 END AS %s", rankExpr, nullAlias),
				fmt.Sprintf("COALESCE((%s), 0) AS %s", rankExpr, valAlias),
			)
			selectArgs = append(selectArgs, caseArgs...)
			selectArgs = append(selectArgs, caseArgs...)
		case "date":
			if isPG {
				selectExprs = append(selectExprs,
					fmt.Sprintf("CASE WHEN %s.sort_ts IS NULL THEN 1 ELSE 0 END AS %s", svAlias, nullAlias),
					fmt.Sprintf(`COALESCE(to_char(%s.sort_ts AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.US"Z"'), '') AS %s`, svAlias, valAlias),
				)
			} else {
				selectExprs = append(selectExprs,
					fmt.Sprintf("CASE WHEN %s.sort_ts IS NULL OR %s.sort_ts = '' THEN 1 ELSE 0 END AS %s", svAlias, svAlias, nullAlias),
					fmt.Sprintf("COALESCE(%s.sort_ts, '') AS %s", svAlias, valAlias),
				)
			}
		case "created_time":
			if isPG {
				selectExprs = append(selectExprs,
					"0 AS "+nullAlias,
					`to_char(p.created_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS `+valAlias,
				)
			} else {
				selectExprs = append(selectExprs,
					"0 AS "+nullAlias,
					"p.created_at AS "+valAlias,
				)
			}
		case "last_edited_time":
			if isPG {
				selectExprs = append(selectExprs,
					"0 AS "+nullAlias,
					`to_char(p.updated_at AT TIME ZONE 'UTC', 'YYYY-MM-DD"T"HH24:MI:SS.MS"Z"') AS `+valAlias,
				)
			} else {
				selectExprs = append(selectExprs,
					"0 AS "+nullAlias,
					"p.updated_at AS "+valAlias,
				)
			}
		case "title":
			selectExprs = append(selectExprs,
				"CASE WHEN p.title = '' THEN 1 ELSE 0 END AS "+nullAlias,
				"lower(p.title) AS "+valAlias,
			)
		case "created_by":
			selectExprs = append(selectExprs,
				"0 AS "+nullAlias,
				"CAST(p.created_by AS text) AS "+valAlias,
			)
		case "last_edited_by":
			selectExprs = append(selectExprs,
				"0 AS "+nullAlias,
				"CAST(p.updated_by AS text) AS "+valAlias,
			)
		default:
			selectExprs = append(selectExprs,
				fmt.Sprintf("CASE WHEN %s.sort_text IS NULL OR %s.sort_text = '' THEN 1 ELSE 0 END AS %s", svAlias, svAlias, nullAlias),
				fmt.Sprintf("lower(COALESCE(%s.sort_text, '')) AS %s", svAlias, valAlias),
			)
		}

		orderExprs = append(orderExprs, nullAlias+" ASC", valAlias+" "+dir)
	}
	orderExprs = append(orderExprs, "order_key ASC", "id ASC")

	var outerWhere string
	var cursorArgs []any
	if curPayload != nil {
		var buildCursorPred func(idx int) string
		buildCursorPred = func(idx int) string {
			if idx >= len(sorts) {
				cursorArgs = append(cursorArgs, curPayload.OrderKey, curPayload.OrderKey, curPayload.PageID)
				return "(order_key > ? OR (order_key = ? AND id > ?))"
			}
			part := curPayload.Keys[idx]
			nullAlias := fmt.Sprintf("_sk%d_null", idx)
			valAlias := fmt.Sprintf("_sk%d_val", idx)
			if part.Null {
				rest := buildCursorPred(idx + 1)
				return fmt.Sprintf("(%s = 1 AND %s)", nullAlias, rest)
			}
			cmpOp := ">"
			if strings.EqualFold(strings.TrimSpace(sorts[idx].Dir), "desc") {
				cmpOp = "<"
			}
			var valArg any
			if isNumericSortKind(strings.ToLower(strings.TrimSpace(sorts[idx].Kind))) {
				valArg = part.Num
			} else {
				valArg = part.Str
			}
			cursorArgs = append(cursorArgs, valArg, valArg)
			rest := buildCursorPred(idx + 1)
			return fmt.Sprintf("(%s = 1 OR (%s = 0 AND (%s %s ? OR (%s = ? AND %s))))", nullAlias, nullAlias, valAlias, cmpOp, valAlias, rest)
		}
		outerWhere = "WHERE " + buildCursorPred(0)
	}

	queryArgs := make([]any, 0, len(selectArgs)+len(joinArgs)+len(filtArgs)+len(cursorArgs)+1)
	queryArgs = append(queryArgs, selectArgs...)
	queryArgs = append(queryArgs, joinArgs...)
	queryArgs = append(queryArgs, filtArgs...)
	queryArgs = append(queryArgs, cursorArgs...)
	queryArgs = append(queryArgs, limit+1)

	// #nosec G202 -- SQL CTE projections, joins, and predicates are built from constant fragments; values bound via ?
	sqlQuery := s.rebind(`WITH ranked AS (
		SELECT ` + pageColumnsList("p") + `, ` + strings.Join(selectExprs, ", ") + `
		FROM page p` + strings.Join(joinParts, "") + `
		WHERE ` + strings.Join(filtWhere, " AND ") + `
	)
	SELECT ` + pageColumnsList("ranked") + `, ` + strings.Join(outerCols, ", ") + `
	FROM ranked ` + outerWhere + `
	ORDER BY ` + strings.Join(orderExprs, ", ") + `
	LIMIT ?;`)

	rows, err := s.reader.QueryContext(ctx, sqlQuery, queryArgs...)
	if err != nil {
		return QueryCollectionRowsResult{}, err
	}
	defer rows.Close()

	type multiEntry struct {
		page Page
		keys []multiSortCursorPart
	}
	var entries []multiEntry
	for rows.Next() {
		nullFlags := make([]int, len(sorts))
		numVals := make([]float64, len(sorts))
		strVals := make([]string, len(sorts))
		extras := make([]any, 0, len(sorts)*2)
		for i, sr := range sorts {
			extras = append(extras, &nullFlags[i])
			if isNumericSortKind(strings.ToLower(strings.TrimSpace(sr.Kind))) {
				extras = append(extras, &numVals[i])
			} else {
				extras = append(extras, &strVals[i])
			}
		}
		p, err := scanPageWithExtras(rows, extras...)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		parts := make([]multiSortCursorPart, len(sorts))
		for i, sr := range sorts {
			parts[i].Null = nullFlags[i] != 0
			if isNumericSortKind(strings.ToLower(strings.TrimSpace(sr.Kind))) {
				parts[i].Num = numVals[i]
			} else {
				parts[i].Str = strVals[i]
			}
		}
		entries = append(entries, multiEntry{page: p, keys: parts})
	}
	if err := rows.Err(); err != nil {
		return QueryCollectionRowsResult{}, err
	}

	hasMore := len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}

	res := QueryCollectionRowsResult{
		TotalBeforeQF: totalBeforeQF,
		FilteredTotal: filteredTotal,
		BoardCounts:   boardCounts,
		HasMore:       hasMore,
	}
	if len(entries) == 0 {
		return res, nil
	}

	pages := make([]Page, len(entries))
	for i, e := range entries {
		pages[i] = e.page
	}
	hydrated, err := s.hydrateCollectionRows(ctx, prefix, in.WorkspaceID, pages)
	if err != nil {
		return QueryCollectionRowsResult{}, err
	}
	res.Rows = hydrated
	if hasMore {
		last := entries[len(entries)-1]
		res.NextCursor = encodeMultiSortCursor(last.keys, last.page.OrderKey, last.page.ID)
	}
	return res, nil
}

func (s *Store) queryCollectionRowsWithCTE(
	ctx context.Context,
	prefix string,
	in QueryCollectionRowsInput,
	filtWhere []string,
	filtArgs []any,
	totalBeforeQF, filteredTotal int,
	boardCounts map[string]int,
	joinSQL string,
	joinArgs []any,
	rankExpr string,
	caseArgs []any,
	numericRank bool,
	sortKind, sortDir string,
	curKey *collectionCursorKey,
	limit int,
) (QueryCollectionRowsResult, error) {
	dirSQL := "ASC"
	cmpOp := ">"
	if sortDir == "desc" {
		dirSQL = "DESC"
		cmpOp = "<"
	}
	var outerWhere string
	var cursorArgs []any
	if curKey != nil {
		if curKey.isNull {
			outerWhere = "WHERE (_sk_null = 1 AND (_rn > ? OR (_rn = ? AND id > ?)))"
			cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
		} else {
			outerWhere = fmt.Sprintf("WHERE (_sk_null = 1 OR (_sk_num %s ?) OR (_sk_num = ? AND (_rn > ? OR (_rn = ? AND id > ?))))", cmpOp)
			cursorArgs = []any{curKey.numVal, curKey.numVal, curKey.rowNum, curKey.rowNum, curKey.pageID}
		}
	}
	_ = numericRank

	var queryArgs []any
	queryArgs = append(queryArgs, caseArgs...)
	queryArgs = append(queryArgs, caseArgs...)
	queryArgs = append(queryArgs, joinArgs...)
	queryArgs = append(queryArgs, filtArgs...)
	queryArgs = append(queryArgs, cursorArgs...)
	queryArgs = append(queryArgs, limit+1)

	// #nosec G202 -- SQL CTE projections, joins, and predicates are built from constant fragments; values bound via ?
	sqlQuery := s.rebind(`WITH ranked AS (
		SELECT ` + pageColumnsList("p") + `,
			CASE WHEN (` + rankExpr + `) IS NULL THEN 1 ELSE 0 END AS _sk_null,
			COALESCE((` + rankExpr + `), 0) AS _sk_num,
			CAST('' AS text) AS _sk_str,
			COALESCE(p.row_number, 0) AS _rn
		FROM page p` + joinSQL + `
		WHERE ` + strings.Join(filtWhere, " AND ") + `
	)
	SELECT ` + pageColumnsList("ranked") + `, _sk_null, _sk_num, _sk_str
	FROM ranked ` + outerWhere + `
	ORDER BY _sk_null ASC, _sk_num ` + dirSQL + `, _rn ASC, id ASC
	LIMIT ?;`)

	return s.scanAndHydrateCollectionQuery(ctx, prefix, in.WorkspaceID, sortKind, totalBeforeQF, filteredTotal, boardCounts, limit, sqlQuery, queryArgs)
}

func (s *Store) scanAndHydrateCollectionQuery(
	ctx context.Context,
	prefix, workspaceID, sortKind string,
	totalBeforeQF, filteredTotal int,
	boardCounts map[string]int,
	limit int,
	sqlQuery string,
	queryArgs []any,
) (QueryCollectionRowsResult, error) {
	rows, err := s.reader.QueryContext(ctx, sqlQuery, queryArgs...)
	if err != nil {
		return QueryCollectionRowsResult{}, err
	}
	defer rows.Close()

	type scannedEntry struct {
		page   Page
		isNull bool
		numVal float64
		strVal string
	}
	var entries []scannedEntry
	for rows.Next() {
		var skNull int
		var skNum float64
		var skStr string
		p, err := scanPageWithExtras(rows, &skNull, &skNum, &skStr)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		entries = append(entries, scannedEntry{
			page:   p,
			isNull: skNull != 0,
			numVal: skNum,
			strVal: skStr,
		})
	}
	if err := rows.Err(); err != nil {
		return QueryCollectionRowsResult{}, err
	}

	hasMore := len(entries) > limit
	if hasMore {
		entries = entries[:limit]
	}

	res := QueryCollectionRowsResult{
		TotalBeforeQF: totalBeforeQF,
		FilteredTotal: filteredTotal,
		BoardCounts:   boardCounts,
		HasMore:       hasMore,
	}
	if len(entries) == 0 {
		return res, nil
	}

	pages := make([]Page, len(entries))
	for i, e := range entries {
		pages[i] = e.page
	}
	hydrated, err := s.hydrateCollectionRows(ctx, prefix, workspaceID, pages)
	if err != nil {
		return QueryCollectionRowsResult{}, err
	}
	res.Rows = hydrated
	if hasMore {
		last := entries[len(entries)-1]
		rn := 0
		if last.page.RowNumber != nil {
			rn = *last.page.RowNumber
		}
		res.NextCursor = encodeCollectionCursor(sortKind, last.isNull, last.numVal, last.strVal, rn, last.page.ID)
	}
	return res, nil
}

func (s *Store) hydrateCollectionRows(ctx context.Context, prefix, workspaceID string, pages []Page) ([]CollectionRow, error) {
	rowIDs := make([]string, len(pages))
	rowByID := make(map[string]*CollectionRow, len(pages))
	result := make([]CollectionRow, len(pages))
	for i, p := range pages {
		rn := 0
		if p.RowNumber != nil {
			rn = *p.RowNumber
		}
		result[i] = CollectionRow{
			Page:    p,
			RowCode: fmt.Sprintf("%s-%03d", prefix, rn),
			Values:  make(map[string]RowCellValue),
		}
		rowIDs[i] = p.ID
		rowByID[p.ID] = &result[i]
	}

	ph := placeholdersFor(len(rowIDs))
	args := make([]any, 0, len(rowIDs)+1)
	args = append(args, workspaceID)
	for _, id := range rowIDs {
		args = append(args, id)
	}
	// #nosec G202 -- IN placeholders derive from slice length; every ID is bound via ?
	vRows, err := s.reader.QueryContext(ctx, s.rebind(`
		SELECT row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at
		FROM row_values
		WHERE workspace_id = ? AND row_page_id IN (`+ph+`);`), args...)
	if err != nil {
		return nil, err
	}
	defer vRows.Close()

	for vRows.Next() {
		var rowPageID string
		var updatedAt SQLTime
		var cv RowCellValue
		var st, sts sql.NullString
		var sn sql.NullFloat64
		if err := vRows.Scan(&rowPageID, &cv.PropertyID, &cv.Value, &st, &sn, &sts, &cv.Version, &updatedAt); err != nil {
			return nil, err
		}
		if st.Valid {
			v := st.String
			cv.SortText = &v
		}
		if sn.Valid {
			v := sn.Float64
			cv.SortNum = &v
		}
		if sts.Valid {
			v := sts.String
			cv.SortTS = &v
		}
		cv.UpdatedAt = updatedAt.Time()
		if target, ok := rowByID[rowPageID]; ok {
			target.Values[cv.PropertyID] = cv
		}
	}
	if err := vRows.Err(); err != nil {
		return nil, err
	}
	return result, nil
}
