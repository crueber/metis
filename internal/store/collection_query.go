package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"git.packden.us/crueber/metis/internal/ids"
)

// CollectionFilterRule is a parameterized SQL predicate for saved view filters.
type CollectionFilterRule struct {
	PropertyID   string
	PropertyType string
	Op           string // "eq" | "neq" | "contains"
	Value        string
	AltValue     string // optional normalized option label/id alternate
}

// QueryCollectionRowsInput configures global SQL filtering, sorting, counting, and keyset pagination.
type QueryCollectionRowsInput struct {
	WorkspaceID      string
	CollectionID     string
	SavedFilters     []CollectionFilterRule
	QuickFilter      string // "all" | "active" | "done"
	StatusPropertyID string
	StatusOptionIDs  []string // ordered option IDs for status option-order ranking
	SortKind         string   // "id" | "status" | "number" | "date" | "title" | "text"
	SortPropertyID   string
	SortDir          string // "asc" | "desc"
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

func encodeCollectionCursor(sortKind string, isNull bool, numVal float64, strVal string, rowNum int, pageID string) string {
	nullFlag := "0"
	if isNull {
		nullFlag = "1"
	}
	valPart := strVal
	if sortKind == "number" || sortKind == "id" || sortKind == "status" {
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
		if sortKind == "number" || sortKind == "id" || sortKind == "status" {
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

// QueryCollectionRows executes global SQL filtering, global SQL sorting (including status option-order rank),
// global counts (total and board columns), and stable (sort_key, row_number, id) keyset pagination.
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
		`SELECT row_id_prefix FROM collection WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
		in.WorkspaceID, in.CollectionID).Scan(&prefix); errors.Is(err, sql.ErrNoRows) {
		return QueryCollectionRowsResult{}, ErrNotFound
	} else if err != nil {
		return QueryCollectionRowsResult{}, err
	}

	var curKey *collectionCursorKey
	if strings.TrimSpace(in.Cursor) != "" {
		ck, err := decodeCollectionCursor(sortKind, in.Cursor)
		if err != nil {
			return QueryCollectionRowsResult{}, err
		}
		curKey = &ck
	}

	// Build saved-filter WHERE clause (used for TotalBeforeQF and all subsequent queries).
	baseWhere := []string{
		"p.workspace_id = ?",
		"p.collection_id = ?",
		"p.kind = 'row'",
		"p.deleted_at IS NULL",
	}
	baseArgs := []any{in.WorkspaceID, in.CollectionID}

	for _, f := range in.SavedFilters {
		target := strings.ToLower(strings.TrimSpace(f.Value))
		alt := strings.ToLower(strings.TrimSpace(f.AltValue))
		if alt == "" {
			alt = target
		}
		if f.PropertyType == "title" {
			switch f.Op {
			case "neq":
				baseWhere = append(baseWhere, "lower(p.title) != ?")
				baseArgs = append(baseArgs, target)
			case "contains":
				baseWhere = append(baseWhere, "instr(lower(p.title), ?) > 0")
				baseArgs = append(baseArgs, target)
			default:
				baseWhere = append(baseWhere, "lower(p.title) = ?")
				baseArgs = append(baseArgs, target)
			}
			continue
		}

		switch f.Op {
		case "neq":
			baseWhere = append(baseWhere, `NOT EXISTS (
				SELECT 1 FROM row_values fv
				WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
				  AND (lower(COALESCE(fv.sort_text, '')) = ? OR lower(COALESCE(fv.sort_text, '')) = ? OR lower(trim(fv.value, '"')) = ?)
			)`)
			baseArgs = append(baseArgs, f.PropertyID, target, alt, target)
		case "contains":
			baseWhere = append(baseWhere, `EXISTS (
				SELECT 1 FROM row_values fv
				WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
				  AND (instr(lower(COALESCE(fv.sort_text, '')), ?) > 0 OR instr(lower(trim(fv.value, '"')), ?) > 0)
			)`)
			baseArgs = append(baseArgs, f.PropertyID, target, target)
		default: // "eq"
			baseWhere = append(baseWhere, `EXISTS (
				SELECT 1 FROM row_values fv
				WHERE fv.workspace_id = p.workspace_id AND fv.row_page_id = p.id AND fv.property_id = ?
				  AND (lower(COALESCE(fv.sort_text, '')) = ? OR lower(COALESCE(fv.sort_text, '')) = ? OR lower(trim(fv.value, '"')) = ?)
			)`)
			baseArgs = append(baseArgs, f.PropertyID, target, alt, target)
		}
	}

	// Global count matching saved filters (before quickFilter).
	var totalBeforeQF int
	if err := s.reader.QueryRowContext(ctx,
		`SELECT COUNT(*) FROM page p WHERE `+strings.Join(baseWhere, " AND ")+`;`,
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
		if err := s.reader.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM page p WHERE `+strings.Join(filtWhere, " AND ")+`;`,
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
		bcRows, err := s.reader.QueryContext(ctx, `
			SELECT lower(COALESCE(gv.sort_text, '')), COUNT(*)
			FROM page p
			LEFT JOIN row_values gv ON gv.workspace_id = p.workspace_id AND gv.row_page_id = p.id AND gv.property_id = ?
			WHERE `+strings.Join(filtWhere, " AND ")+`
			GROUP BY lower(COALESCE(gv.sort_text, ''));`, bcArgs...)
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

	// Build SQL JOIN, sort expressions, ORDER BY, and keyset cursor predicate.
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
		// Build parameterized CASE rank over status option order.
		var caseParts strings.Builder
		var caseArgs []any
		if len(in.StatusOptionIDs) > 0 {
			caseParts.WriteString("CASE lower(COALESCE(sv.sort_text, ''))")
			for i, oid := range in.StatusOptionIDs {
				caseParts.WriteString(fmt.Sprintf(" WHEN ? THEN %d", i))
				caseArgs = append(caseArgs, strings.ToLower(oid))
			}
			caseParts.WriteString(" ELSE NULL END")
		} else {
			caseParts.WriteString("CASE lower(COALESCE(sv.sort_text, '')) WHEN 'todo' THEN 0 WHEN 'doing' THEN 1 WHEN 'done' THEN 2 ELSE NULL END")
		}
		rankExpr := caseParts.String()
		selectStrExpr = "''"

		// Note: we evaluate rank via a CTE/subquery so caseArgs are bound cleanly once in the SELECT projection!
		// We handle that by wrapping the base query in a CTE below.
		_ = caseArgs
		// Build query via CTE directly for status sort!
		return s.queryCollectionRowsWithCTE(ctx, prefix, in, filtWhere, filtArgs, totalBeforeQF, filteredTotal, boardCounts,
			joinSQL, joinArgs, rankExpr, caseArgs, true, sortKind, sortDir, curKey, limit)

	case "number":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		selectNullExpr = "CASE WHEN sv.sort_num IS NULL THEN 1 ELSE 0 END"
		selectNumExpr = "COALESCE(sv.sort_num, 0)"
		selectStrExpr = "''"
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

	case "date":
		joinSQL = ` LEFT JOIN row_values sv ON sv.workspace_id = p.workspace_id AND sv.row_page_id = p.id AND sv.property_id = ? `
		joinArgs = append(joinArgs, in.SortPropertyID)
		selectNullExpr = "CASE WHEN sv.sort_ts IS NULL OR sv.sort_ts = '' THEN 1 ELSE 0 END"
		selectNumExpr = "0"
		selectStrExpr = "COALESCE(sv.sort_ts, '')"
		orderExprs = []string{
			"(sv.sort_ts IS NULL OR sv.sort_ts = '') ASC",
			"sv.sort_ts " + dirSQL,
			"COALESCE(p.row_number, 0) ASC",
			"p.id ASC",
		}
		if curKey != nil {
			if curKey.isNull {
				cursorPred = "((sv.sort_ts IS NULL OR sv.sort_ts = '') AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?)))"
				cursorArgs = []any{curKey.rowNum, curKey.rowNum, curKey.pageID}
			} else {
				cursorPred = fmt.Sprintf("((sv.sort_ts IS NULL OR sv.sort_ts = '') OR (sv.sort_ts %s ?) OR (sv.sort_ts = ? AND (COALESCE(p.row_number, 0) > ? OR (COALESCE(p.row_number, 0) = ? AND p.id > ?))))", cmpOp)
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
		selectStrExpr = "''"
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

	sqlQuery := `SELECT ` + pageColumnsList("p") + `, ` + selectNullExpr + `, ` + selectNumExpr + `, ` + selectStrExpr + `
		FROM page p` + joinSQL + `
		WHERE ` + strings.Join(whereParts, " AND ") + `
		ORDER BY ` + strings.Join(orderExprs, ", ") + `
		LIMIT ?;`

	return s.scanAndHydrateCollectionQuery(ctx, prefix, in.WorkspaceID, sortKind, totalBeforeQF, filteredTotal, boardCounts, limit, sqlQuery, queryArgs)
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

	sqlQuery := `WITH ranked AS (
		SELECT ` + pageColumnsList("p") + `,
			CASE WHEN (` + rankExpr + `) IS NULL THEN 1 ELSE 0 END AS _sk_null,
			COALESCE((` + rankExpr + `), 0) AS _sk_num,
			'' AS _sk_str,
			COALESCE(p.row_number, 0) AS _rn
		FROM page p` + joinSQL + `
		WHERE ` + strings.Join(filtWhere, " AND ") + `
	)
	SELECT ` + pageColumnsList("ranked") + `, _sk_null, _sk_num, _sk_str
	FROM ranked ` + outerWhere + `
	ORDER BY _sk_null ASC, _sk_num ` + dirSQL + `, _rn ASC, id ASC
	LIMIT ?;`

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
		var p Page
		var teamspaceID, parentID, collID, ownerMemID, genRole, icon, archivedStr, deletedStr sql.NullString
		var rowNum sql.NullInt64
		var restricted int
		var createdStr, updatedStr string
		var skNull int
		var skNum float64
		var skStr string
		if err := rows.Scan(
			&p.ID, &p.WorkspaceID, &teamspaceID, &parentID, &collID, &ownerMemID, &genRole,
			&p.Kind, &p.Title, &icon, &p.Slug, &p.Depth, &restricted, &rowNum, &p.OrderKey,
			&p.Version, &p.ACLEpoch, &p.CreatedBy, &p.UpdatedBy, &createdStr, &updatedStr, &archivedStr, &deletedStr,
			&skNull, &skNum, &skStr,
		); err != nil {
			return QueryCollectionRowsResult{}, err
		}
		if teamspaceID.Valid {
			v := teamspaceID.String
			p.TeamspaceID = &v
		}
		if parentID.Valid {
			v := parentID.String
			p.ParentPageID = &v
		}
		if collID.Valid {
			v := collID.String
			p.CollectionID = &v
		}
		if ownerMemID.Valid {
			v := ownerMemID.String
			p.OwnerMemberID = &v
		}
		if genRole.Valid {
			v := genRole.String
			p.GeneralRole = &v
		}
		if icon.Valid {
			v := icon.String
			p.Icon = &v
		}
		p.Restricted = restricted == 1
		if rowNum.Valid {
			v := int(rowNum.Int64)
			p.RowNumber = &v
		}
		if t, perr := parseTime(createdStr); perr == nil {
			p.CreatedAt = t
		}
		if t, perr := parseTime(updatedStr); perr == nil {
			p.UpdatedAt = t
		}
		if archivedStr.Valid {
			if t, perr := parseTime(archivedStr.String); perr == nil {
				p.ArchivedAt = &t
			}
		}
		if deletedStr.Valid {
			if t, perr := parseTime(deletedStr.String); perr == nil {
				p.DeletedAt = &t
			}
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

	rowIDs := make([]string, len(entries))
	rowByID := make(map[string]*CollectionRow, len(entries))
	result := make([]CollectionRow, len(entries))
	for i, e := range entries {
		rn := 0
		if e.page.RowNumber != nil {
			rn = *e.page.RowNumber
		}
		result[i] = CollectionRow{
			Page:    e.page,
			RowCode: fmt.Sprintf("%s-%03d", prefix, rn),
			Values:  make(map[string]RowCellValue),
		}
		rowIDs[i] = e.page.ID
		rowByID[e.page.ID] = &result[i]
	}

	ph := placeholdersFor(len(rowIDs))
	args := make([]any, 0, len(rowIDs)+1)
	args = append(args, workspaceID)
	for _, id := range rowIDs {
		args = append(args, id)
	}
	// #nosec G202 -- IN placeholders derive from slice length; every ID is bound via ?
	vRows, err := s.reader.QueryContext(ctx, `
		SELECT row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at
		FROM row_values
		WHERE workspace_id = ? AND row_page_id IN (`+ph+`);`, args...)
	if err != nil {
		return QueryCollectionRowsResult{}, err
	}
	defer vRows.Close()

	for vRows.Next() {
		var rowPageID, updatedStr string
		var cv RowCellValue
		var st, sts sql.NullString
		var sn sql.NullFloat64
		if err := vRows.Scan(&rowPageID, &cv.PropertyID, &cv.Value, &st, &sn, &sts, &cv.Version, &updatedStr); err != nil {
			return QueryCollectionRowsResult{}, err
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
		if t, perr := parseTime(updatedStr); perr == nil {
			cv.UpdatedAt = t
		}
		if target, ok := rowByID[rowPageID]; ok {
			target.Values[cv.PropertyID] = cv
		}
	}
	if err := vRows.Err(); err != nil {
		return QueryCollectionRowsResult{}, err
	}

	res.Rows = result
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
