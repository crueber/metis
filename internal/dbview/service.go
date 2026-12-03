package dbview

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
	"git.packden.us/crueber/metis/internal/store"
)

// Service coordinates collection schemas, typed cell validation, row projections, and My Tasks.
type Service struct {
	store *store.Store
	Now   func() time.Time
}

// NewService constructs a dbview Service backed by store.
func NewService(st *store.Store) *Service {
	return &Service{
		store: st,
		Now:   func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func mapStoreErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	if errors.Is(err, store.ErrConflict) {
		return ErrConflict
	}
	if errors.Is(err, store.ErrInvalidPropertyType) {
		return ErrInvalidPropertyType
	}
	return err
}

func (s *Service) CreateCollection(ctx context.Context, in store.CreateCollectionInput) (store.Collection, store.Page, error) {
	c, p, err := s.store.CreateCollection(ctx, in)
	return c, p, mapStoreErr(err)
}

func (s *Service) GetCollection(ctx context.Context, wsID, collectionID string) (store.Collection, error) {
	c, err := s.store.GetCollectionByID(ctx, wsID, collectionID)
	return c, mapStoreErr(err)
}

func (s *Service) GetCollectionByPageID(ctx context.Context, wsID, pageID string) (store.Collection, error) {
	c, err := s.store.GetCollectionByPageID(ctx, wsID, pageID)
	return c, mapStoreErr(err)
}

func (s *Service) GetCollectionBySlug(ctx context.Context, wsID, slug string) (store.Collection, store.Page, error) {
	c, p, err := s.store.GetCollectionBySlug(ctx, wsID, slug)
	return c, p, mapStoreErr(err)
}

// CreateRowInput defines inputs for creating a collection row with validated initial property values.
type CreateRowInput struct {
	WorkspaceID   string
	CollectionID  string
	Title         string
	ActorID       string
	InitialValues map[string]json.RawMessage
}

// CreateRow validates all initial values against the 8-type boundary and creates a row with sequential MET-### ID.
func (s *Service) CreateRow(ctx context.Context, in CreateRowInput) (store.CollectionRow, error) {
	props, err := s.store.ListProperties(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return store.CollectionRow{}, mapStoreErr(err)
	}
	propByID := make(map[string]store.Property, len(props))
	for _, p := range props {
		propByID[p.ID] = p
	}

	normalized := make(map[string]string, len(in.InitialValues))
	for pid, raw := range in.InitialValues {
		prop, ok := propByID[pid]
		if !ok {
			return store.CollectionRow{}, fmt.Errorf("%w: unknown property %q", ErrNotFound, pid)
		}
		norm, _, verr := ValidateCellValue(prop, raw)
		if verr != nil {
			return store.CollectionRow{}, verr
		}
		normalized[pid] = norm
		if prop.Type == PropTitle && strings.TrimSpace(in.Title) == "" {
			var titleStr string
			if json.Unmarshal([]byte(norm), &titleStr) == nil && strings.TrimSpace(titleStr) != "" {
				in.Title = titleStr
			}
		}
	}

	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "Untitled"
	}

	row, err := s.store.CreateCollectionRow(ctx, in.WorkspaceID, in.CollectionID, title, in.ActorID, normalized, s.nowUTC())
	return row, mapStoreErr(err)
}

// CellPatch represents a validated cell update with optional per-property version expectation.
type CellPatch struct {
	PropertyID      string          `json:"property_id"`
	Value           json.RawMessage `json:"value"`
	ExpectedVersion *int64          `json:"version,omitempty"`
}

// SetRowValuesInput updates one or more cells on a row page.
type SetRowValuesInput struct {
	WorkspaceID string
	RowPageID   string
	ActorID     string
	Patches     []CellPatch
}

// SetRowValues validates every patch at the 8-type boundary and persists them atomically with per-property version checks.
func (s *Service) SetRowValues(ctx context.Context, in SetRowValuesInput) (int64, map[string]store.RowCellValue, error) {
	if len(in.Patches) == 0 {
		return 0, nil, fmt.Errorf("%w: at least one patch is required", ErrInvalidCellValue)
	}
	rowPage, err := s.store.GetPageByID(ctx, in.WorkspaceID, in.RowPageID)
	if err != nil {
		return 0, nil, mapStoreErr(err)
	}
	if rowPage.Kind != "row" || rowPage.CollectionID == nil || rowPage.DeletedAt != nil {
		return 0, nil, ErrNotFound
	}

	props, err := s.store.ListProperties(ctx, in.WorkspaceID, *rowPage.CollectionID)
	if err != nil {
		return 0, nil, mapStoreErr(err)
	}
	propByID := make(map[string]store.Property, len(props))
	for _, p := range props {
		propByID[p.ID] = p
	}

	storePatches := make([]store.RowValuePatch, len(in.Patches))
	for i, cp := range in.Patches {
		prop, ok := propByID[cp.PropertyID]
		if !ok {
			return 0, nil, fmt.Errorf("%w: unknown property %q", ErrNotFound, cp.PropertyID)
		}
		norm, _, verr := ValidateCellValue(prop, cp.Value)
		if verr != nil {
			return 0, nil, verr
		}
		storePatches[i] = store.RowValuePatch{
			PropertyID:      cp.PropertyID,
			Value:           norm,
			ExpectedVersion: cp.ExpectedVersion,
		}
	}

	ver, cells, err := s.store.SetRowValues(ctx, in.WorkspaceID, in.RowPageID, in.ActorID, storePatches, s.nowUTC())
	return ver, cells, mapStoreErr(err)
}

func (s *Service) ListProperties(ctx context.Context, wsID, collectionID string) ([]store.Property, error) {
	props, err := s.store.ListProperties(ctx, wsID, collectionID)
	return props, mapStoreErr(err)
}

func (s *Service) CreateProperty(ctx context.Context, wsID, collectionID, name, propType, configJSON string) (store.Property, error) {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return store.Property{}, fmt.Errorf("%w: property name is required", ErrInvalidPropertyConfig)
	}
	if len([]rune(trimmed)) > 120 {
		return store.Property{}, fmt.Errorf("%w: property name exceeds 120 characters", ErrInvalidPropertyConfig)
	}
	if !IsValidPropertyType(propType) {
		return store.Property{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, propType)
	}
	if _, err := ParsePropertyConfig(configJSON); err != nil {
		return store.Property{}, err
	}
	p, err := s.store.CreateProperty(ctx, wsID, collectionID, trimmed, propType, configJSON)
	return p, mapStoreErr(err)
}

// UpdatePropertyInput describes changes to a property schema.
type UpdatePropertyInput struct {
	WorkspaceID  string
	PropertyID   string
	Name         string
	ConfigJSON   string
	Position     string
	NewType      string
	ConfirmLossy bool
}

// PropertyUpdateResult returns the updated property and any type-conversion impact metadata.
type PropertyUpdateResult struct {
	Property store.Property
	Impact   TypeChangeImpact
}

// UpdateProperty validates config and optionally changes property type, enforcing lossy-conversion confirmation (FR-050).
func (s *Service) UpdateProperty(ctx context.Context, in UpdatePropertyInput) (PropertyUpdateResult, error) {
	if strings.TrimSpace(in.ConfigJSON) != "" {
		if _, err := ParsePropertyConfig(in.ConfigJSON); err != nil {
			return PropertyUpdateResult{}, err
		}
	}

	var curProp store.Property
	err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		curProp, txErr = s.store.GetPropertyTx(ctx, tx, in.WorkspaceID, in.PropertyID)
		return txErr
	})
	if errors.Is(err, store.ErrNotFound) {
		return PropertyUpdateResult{}, ErrNotFound
	}
	if err != nil {
		return PropertyUpdateResult{}, err
	}

	impact := TypeChangeImpact{Allowed: true, Lossy: false}
	if in.NewType != "" && in.NewType != curProp.Type {
		impact, err = CheckPropertyTypeChange(curProp.Type, in.NewType)
		if err != nil {
			return PropertyUpdateResult{Impact: impact}, err
		}
		if impact.Lossy && !in.ConfirmLossy {
			return PropertyUpdateResult{Impact: impact}, fmt.Errorf("%w: %s", ErrLossyTypeChange, impact.Warning)
		}
	}

	updated, err := s.store.UpdateProperty(ctx, in.WorkspaceID, in.PropertyID, in.Name, in.ConfigJSON, in.Position)
	if err != nil {
		return PropertyUpdateResult{}, mapStoreErr(err)
	}

	if in.NewType != "" && in.NewType != curProp.Type {
		if err := s.store.WithTx(ctx, func(tx *sql.Tx) error {
			return s.store.UpdatePropertyTypeTx(ctx, tx, in.WorkspaceID, updated.CollectionID, in.PropertyID, in.NewType, s.nowUTC())
		}); err != nil {
			return PropertyUpdateResult{}, err
		}
		updated.Type = in.NewType
	}

	return PropertyUpdateResult{Property: updated, Impact: impact}, nil
}

func (s *Service) DeleteProperty(ctx context.Context, wsID, propertyID string) error {
	return mapStoreErr(s.store.DeletePropertySoft(ctx, wsID, propertyID, s.nowUTC()))
}

func (s *Service) ListViews(ctx context.Context, wsID, collectionID string) ([]store.View, error) {
	views, err := s.store.ListViews(ctx, wsID, collectionID)
	return views, mapStoreErr(err)
}

func (s *Service) CreateView(ctx context.Context, wsID, collectionID, name, kind, createdBy string) (store.View, error) {
	switch kind {
	case ViewTable, ViewBoard, ViewList:
	default:
		return store.View{}, fmt.Errorf("%w: unsupported view kind %q", ErrInvalidView, kind)
	}
	v, err := s.store.CreateView(ctx, wsID, collectionID, name, kind, createdBy)
	return v, mapStoreErr(err)
}

// UpdateViewConfig validates JSON fields on view_config and persists the update.
func (s *Service) UpdateViewConfig(ctx context.Context, wsID, viewID string, in store.UpdateViewConfigInput) (store.View, error) {
	if in.Filters != nil && !json.Valid([]byte(*in.Filters)) {
		return store.View{}, fmt.Errorf("%w: invalid filters JSON", ErrInvalidView)
	}
	if in.Sorts != nil && !json.Valid([]byte(*in.Sorts)) {
		return store.View{}, fmt.Errorf("%w: invalid sorts JSON", ErrInvalidView)
	}
	if in.VisiblePropertyIDs != nil && !json.Valid([]byte(*in.VisiblePropertyIDs)) {
		return store.View{}, fmt.Errorf("%w: invalid visible_property_ids JSON", ErrInvalidView)
	}
	if in.RowHeight != nil && *in.RowHeight != "" && *in.RowHeight != "compact" && *in.RowHeight != "comfortable" {
		return store.View{}, fmt.Errorf("%w: invalid row_height %q", ErrInvalidView, *in.RowHeight)
	}
	v, err := s.store.UpdateViewConfig(ctx, wsID, viewID, in, s.nowUTC())
	return v, mapStoreErr(err)
}

// FilterRule represents a saved view_config filter predicate.
type FilterRule struct {
	PropertyID string `json:"property_id"`
	Op         string `json:"op"` // "eq" | "neq" | "contains"
	Value      string `json:"value"`
}

// SortRule represents a saved view_config sort rule.
type SortRule struct {
	PropertyID string `json:"property_id"`
	Dir        string `json:"dir"` // "asc" | "desc"
}

// ProjectViewInput configures a collection view projection.
type ProjectViewInput struct {
	WorkspaceID  string
	CollectionID string
	ViewID       string // optional; overrides ViewSlug
	ViewSlug     string // optional; defaults to first view (usually "table")
	QuickFilter  string // "all" | "active" | "done"
	SortBy       string // "id" | "status" | "priority" | <property_id>
	SortDir      string // "asc" | "desc"
	Limit        int
	Cursor       string
	CanViewRow   func(rowPage store.Page) bool
}

// ProjectedCell represents one formatted cell within a ProjectedRow.
type ProjectedCell struct {
	PropertyID   string   `json:"property_id"`
	PropertyName string   `json:"property_name"`
	Type         string   `json:"type"`
	RawValue     string   `json:"raw_value"`
	Display      string   `json:"display"`
	Version      int64    `json:"version"`
	SortText     *string  `json:"sort_text,omitempty"`
	SortNum      *float64 `json:"sort_num,omitempty"`
	SortTS       *string  `json:"sort_ts,omitempty"`
}

// ProjectedRow is the shared canonical row projection consumed by Table, Board, and List views.
type ProjectedRow struct {
	PageID       string                   `json:"page_id"`
	RowCode      string                   `json:"row_code"`
	RowNumber    int                      `json:"row_number"`
	Slug         string                   `json:"slug"`
	Title        string                   `json:"title"`
	OrderKey     string                   `json:"order_key"`
	PageVersion  int                      `json:"page_version"`
	UpdatedAt    time.Time                `json:"updated_at"`
	StatusID     string                   `json:"status_id"`
	StatusLabel  string                   `json:"status_label"`
	StatusTone   string                   `json:"status_tone"`
	Priority     string                   `json:"priority"`
	OwnerID      string                   `json:"owner_id"`
	DueDate      string                   `json:"due_date"`
	Cells        map[string]ProjectedCell `json:"cells"`
	VisibleCells []ProjectedCell          `json:"visible_cells"`
}

// BoardColumn represents a grouped column in Board view with count and empty placeholder.
type BoardColumn struct {
	Key        string         `json:"key"`
	Label      string         `json:"label"`
	Color      string         `json:"color,omitempty"`
	Count      int            `json:"count"`
	EmptyLabel string         `json:"empty_label,omitempty"`
	Rows       []ProjectedRow `json:"rows"`
}

// ProjectedView is the unified output of ProjectView for Table, Board, and List rendering.
type ProjectedView struct {
	Collection        store.Collection `json:"collection"`
	View              store.View       `json:"view"`
	Views             []store.View     `json:"views"`
	Properties        []store.Property `json:"properties"`
	VisibleProperties []store.Property `json:"visible_properties"`
	QuickFilter       string           `json:"quick_filter"`
	SortBy            string           `json:"sort_by"`
	SortDir           string           `json:"sort_dir"`
	TotalCount        int              `json:"total_count"`
	Rows              []ProjectedRow   `json:"rows"`
	BoardColumns      []BoardColumn    `json:"board_columns,omitempty"`
	HasMore           bool             `json:"has_more"`
	NextCursor        string           `json:"next_cursor,omitempty"`
}

// ProjectView builds a single shared row projection serving Table, Board, and List views.
func (s *Service) ProjectView(ctx context.Context, in ProjectViewInput) (ProjectedView, error) {
	coll, err := s.store.GetCollectionByID(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	views, err := s.store.ListViews(ctx, in.WorkspaceID, in.CollectionID)
	if err != nil {
		return ProjectedView{}, mapStoreErr(err)
	}
	if len(views) == 0 {
		return ProjectedView{}, ErrNotFound
	}

	activeView := views[0]
	foundView := in.ViewID == "" && in.ViewSlug == ""
	for _, v := range views {
		if in.ViewID != "" && v.ID == in.ViewID {
			activeView = v
			foundView = true
			break
		}
		if in.ViewID == "" && in.ViewSlug != "" && v.Slug == in.ViewSlug {
			activeView = v
			foundView = true
			break
		}
	}
	if !foundView {
		return ProjectedView{}, ErrNotFound
	}

	quickFilter := strings.ToLower(strings.TrimSpace(in.QuickFilter))
	switch quickFilter {
	case "", FilterAll:
		quickFilter = FilterAll
	case FilterActive, FilterDone:
	default:
		return ProjectedView{}, fmt.Errorf("%w: invalid quick_filter %q", ErrInvalidView, in.QuickFilter)
	}

	var savedFilters []FilterRule
	_ = json.Unmarshal([]byte(activeView.Filters), &savedFilters)
	var savedSorts []SortRule
	_ = json.Unmarshal([]byte(activeView.Sorts), &savedSorts)

	sortBy := strings.TrimSpace(in.SortBy)
	sortDir := strings.ToLower(strings.TrimSpace(in.SortDir))
	if sortBy == "" {
		if len(savedSorts) > 0 && strings.TrimSpace(savedSorts[0].PropertyID) != "" {
			sortBy = strings.TrimSpace(savedSorts[0].PropertyID)
			if sortDir == "" && strings.EqualFold(savedSorts[0].Dir, SortDesc) {
				sortDir = SortDesc
			}
		} else {
			sortBy = "id"
		}
	}
	if sortDir != SortDesc {
		sortDir = SortAsc
	}

	propByID := make(map[string]store.Property, len(props))
	var statusProp, priorityProp, ownerProp, dueProp *store.Property
	for i := range props {
		p := props[i]
		propByID[p.ID] = p
		if p.Type == PropStatus && statusProp == nil {
			statusProp = &props[i]
		}
		if p.Type == PropSelect && strings.EqualFold(p.Name, "priority") && priorityProp == nil {
			priorityProp = &props[i]
		}
		if p.Type == PropPerson && ownerProp == nil {
			ownerProp = &props[i]
		}
		if p.Type == PropDate && dueProp == nil {
			dueProp = &props[i]
		}
	}

	visibleProps := resolveVisibleProperties(activeView.VisiblePropertyIDs, props, propByID)
	statusCfg := PropertyConfig{}
	if statusProp != nil {
		statusCfg, _ = ParsePropertyConfig(statusProp.Config)
	}

	// Determine SQL sort strategy and group-by property for global SQL filtering/sorting/counting.
	sortKind := "id"
	sortPropID := ""
	switch strings.ToLower(sortBy) {
	case "id", "":
		sortKind = "id"
	case "status":
		if statusProp != nil {
			sortKind = "status"
			sortPropID = statusProp.ID
		}
	case "priority":
		if priorityProp != nil {
			sortKind = "text"
			sortPropID = priorityProp.ID
		}
	default:
		if p, ok := propByID[sortBy]; ok {
			sortPropID = p.ID
			switch p.Type {
			case PropStatus:
				sortKind = "status"
			case PropNumber, PropCheckbox:
				sortKind = "number"
			case PropDate:
				sortKind = "date"
			case PropTitle:
				sortKind = "title"
			default:
				sortKind = "text"
			}
		} else {
			// Also allow matching by property name (case-insensitive)
			for _, p := range props {
				if strings.EqualFold(p.Name, sortBy) {
					sortPropID = p.ID
					switch p.Type {
					case PropStatus:
						sortKind = "status"
					case PropNumber, PropCheckbox:
						sortKind = "number"
					case PropDate:
						sortKind = "date"
					case PropTitle:
						sortKind = "title"
					default:
						sortKind = "text"
					}
					break
				}
			}
		}
	}

	var statusOptionIDs []string
	if sortKind == "status" {
		cfg := statusCfg
		if sp, ok := propByID[sortPropID]; ok && (statusProp == nil || sp.ID != statusProp.ID) {
			cfg, _ = ParsePropertyConfig(sp.Config)
		}
		for _, o := range cfg.Options {
			statusOptionIDs = append(statusOptionIDs, o.ID)
		}
	}

	var groupProp *store.Property
	if activeView.Kind == ViewBoard || activeView.GroupByPropertyID != nil {
		groupProp = statusProp
		if activeView.GroupByPropertyID != nil {
			if gp, ok := propByID[*activeView.GroupByPropertyID]; ok {
				groupProp = &gp
			}
		}
		if groupProp == nil {
			for i := range props {
				if props[i].Type == PropSelect {
					groupProp = &props[i]
					break
				}
			}
		}
	}

	sqlFilters := make([]store.CollectionFilterRule, 0, len(savedFilters))
	for _, f := range savedFilters {
		p, ok := propByID[f.PropertyID]
		if !ok {
			continue
		}
		alt := ""
		if p.Type == PropStatus || p.Type == PropSelect {
			if cfg, cerr := ParsePropertyConfig(p.Config); cerr == nil {
				for _, o := range cfg.Options {
					if strings.EqualFold(o.ID, f.Value) || strings.EqualFold(o.Label, f.Value) {
						alt = o.ID
						break
					}
				}
			}
		}
		sqlFilters = append(sqlFilters, store.CollectionFilterRule{
			PropertyID:   f.PropertyID,
			PropertyType: p.Type,
			Op:           f.Op,
			Value:        f.Value,
			AltValue:     alt,
		})
	}

	statusPropID := ""
	if statusProp != nil {
		statusPropID = statusProp.ID
	}
	groupPropID := ""
	if groupProp != nil {
		groupPropID = groupProp.ID
	}

	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}

	var qRes store.QueryCollectionRowsResult
	if in.CanViewRow != nil {
		qRes, err = s.queryCollectionRowsACLFiltered(ctx, store.QueryCollectionRowsInput{
			WorkspaceID:      in.WorkspaceID,
			CollectionID:     in.CollectionID,
			SavedFilters:     sqlFilters,
			QuickFilter:      quickFilter,
			StatusPropertyID: statusPropID,
			StatusOptionIDs:  statusOptionIDs,
			SortKind:         sortKind,
			SortPropertyID:   sortPropID,
			SortDir:          sortDir,
			GroupPropertyID:  groupPropID,
			Limit:            limit,
			Cursor:           in.Cursor,
		}, in.CanViewRow)
	} else {
		qRes, err = s.store.QueryCollectionRows(ctx, store.QueryCollectionRowsInput{
			WorkspaceID:      in.WorkspaceID,
			CollectionID:     in.CollectionID,
			SavedFilters:     sqlFilters,
			QuickFilter:      quickFilter,
			StatusPropertyID: statusPropID,
			StatusOptionIDs:  statusOptionIDs,
			SortKind:         sortKind,
			SortPropertyID:   sortPropID,
			SortDir:          sortDir,
			GroupPropertyID:  groupPropID,
			Limit:            limit,
			Cursor:           in.Cursor,
		})
	}
	if err != nil {
		if strings.Contains(err.Error(), "invalid cursor") {
			return ProjectedView{}, fmt.Errorf("%w: invalid cursor", ErrInvalidView)
		}
		return ProjectedView{}, mapStoreErr(err)
	}

	filtered := make([]ProjectedRow, 0, len(qRes.Rows))
	for _, r := range qRes.Rows {
		filtered = append(filtered, buildProjectedRow(r, props, visibleProps, statusProp, statusCfg, priorityProp, ownerProp, dueProp))
	}

	var boardCols []BoardColumn
	if activeView.Kind == ViewBoard || activeView.GroupByPropertyID != nil {
		boardCols = buildBoardColumnsWithGlobalCounts(filtered, groupProp, qRes.BoardCounts, qRes.FilteredTotal)
	}

	return ProjectedView{
		Collection:        coll,
		View:              activeView,
		Views:             views,
		Properties:        props,
		VisibleProperties: visibleProps,
		QuickFilter:       quickFilter,
		SortBy:            sortBy,
		SortDir:           sortDir,
		TotalCount:        qRes.TotalBeforeQF,
		Rows:              filtered,
		BoardColumns:      boardCols,
		HasMore:           qRes.HasMore,
		NextCursor:        qRes.NextCursor,
	}, nil
}

func resolveVisibleProperties(rawJSON string, allProps []store.Property, propByID map[string]store.Property) []store.Property {
	var idsList []string
	if err := json.Unmarshal([]byte(rawJSON), &idsList); err != nil || len(idsList) == 0 {
		out := make([]store.Property, len(allProps))
		copy(out, allProps)
		return out
	}
	seen := make(map[string]bool, len(idsList))
	out := make([]store.Property, 0, len(idsList))
	for _, id := range idsList {
		if p, ok := propByID[id]; ok && !seen[id] {
			seen[id] = true
			out = append(out, p)
		}
	}
	if len(out) == 0 {
		out = append(out, allProps...)
	}
	return out
}

func buildProjectedRow(
	r store.CollectionRow,
	allProps []store.Property,
	visibleProps []store.Property,
	statusProp *store.Property,
	statusCfg PropertyConfig,
	priorityProp, ownerProp, dueProp *store.Property,
) ProjectedRow {
	rowNum := 0
	if r.Page.RowNumber != nil {
		rowNum = *r.Page.RowNumber
	}

	cells := make(map[string]ProjectedCell, len(allProps))
	for _, prop := range allProps {
		cv, exists := r.Values[prop.ID]
		raw := "null"
		var ver int64
		if exists {
			raw = cv.Value
			ver = cv.Version
		} else if prop.Type == PropTitle {
			b, _ := json.Marshal(r.Page.Title)
			raw = string(b)
		}
		cells[prop.ID] = ProjectedCell{
			PropertyID:   prop.ID,
			PropertyName: prop.Name,
			Type:         prop.Type,
			RawValue:     raw,
			Display:      FormatDisplayValue(prop, raw),
			Version:      ver,
			SortText:     cv.SortText,
			SortNum:      cv.SortNum,
			SortTS:       cv.SortTS,
		}
	}

	visCells := make([]ProjectedCell, len(visibleProps))
	for i, vp := range visibleProps {
		visCells[i] = cells[vp.ID]
	}

	var statusID, statusLabel, statusTone string
	if statusProp != nil {
		if sc, ok := cells[statusProp.ID]; ok {
			if sc.SortText != nil {
				statusID = *sc.SortText
			}
			statusLabel = sc.Display
			for _, o := range statusCfg.Options {
				if strings.EqualFold(o.ID, statusID) || strings.EqualFold(o.Label, statusLabel) {
					statusID = o.ID
					statusLabel = o.Label
					statusTone = o.Color
					break
				}
			}
		}
	}

	var priority string
	if priorityProp != nil {
		priority = cells[priorityProp.ID].Display
	}
	var ownerID string
	if ownerProp != nil {
		if oc, ok := cells[ownerProp.ID]; ok && oc.SortText != nil {
			ownerID = *oc.SortText
		}
	}
	var due string
	if dueProp != nil {
		due = cells[dueProp.ID].Display
	}

	return ProjectedRow{
		PageID:       r.Page.ID,
		RowCode:      r.RowCode,
		RowNumber:    rowNum,
		Slug:         r.Page.Slug,
		Title:        r.Page.Title,
		OrderKey:     r.Page.OrderKey,
		PageVersion:  r.Page.Version,
		UpdatedAt:    r.Page.UpdatedAt,
		StatusID:     statusID,
		StatusLabel:  statusLabel,
		StatusTone:   statusTone,
		Priority:     priority,
		OwnerID:      ownerID,
		DueDate:      due,
		Cells:        cells,
		VisibleCells: visCells,
	}
}

func buildBoardColumnsWithGlobalCounts(rows []ProjectedRow, groupProp *store.Property, globalCounts map[string]int, globalTotal int) []BoardColumn {
	if groupProp == nil {
		cnt := len(rows)
		if globalTotal > cnt {
			cnt = globalTotal
		}
		col := BoardColumn{
			Key:   "",
			Label: "All Items",
			Count: cnt,
			Rows:  rows,
		}
		if cnt == 0 {
			col.EmptyLabel = "No items"
		}
		return []BoardColumn{col}
	}

	cfg, _ := ParsePropertyConfig(groupProp.Config)
	cols := make([]BoardColumn, 0, len(cfg.Options)+1)
	colIdx := make(map[string]int, len(cfg.Options))
	for _, opt := range cfg.Options {
		colIdx[strings.ToLower(opt.ID)] = len(cols)
		cols = append(cols, BoardColumn{
			Key:   opt.ID,
			Label: opt.Label,
			Color: opt.Color,
		})
	}

	var uncategorized []ProjectedRow
	for _, r := range rows {
		cell := r.Cells[groupProp.ID]
		key := ""
		if cell.SortText != nil {
			key = strings.ToLower(*cell.SortText)
		}
		if idx, ok := colIdx[key]; ok {
			cols[idx].Rows = append(cols[idx].Rows, r)
		} else {
			uncategorized = append(uncategorized, r)
		}
	}

	uncatGlobal := len(uncategorized)
	if globalCounts != nil {
		uncatGlobal = 0
		for k, cnt := range globalCounts {
			if idx, ok := colIdx[strings.ToLower(k)]; ok {
				cols[idx].Count += cnt
			} else {
				uncatGlobal += cnt
			}
		}
	} else {
		for i := range cols {
			cols[i].Count = len(cols[i].Rows)
		}
	}

	for i := range cols {
		if cols[i].Count == 0 {
			cols[i].EmptyLabel = "No items"
		}
	}
	if uncatGlobal > 0 || len(uncategorized) > 0 || len(cols) == 0 {
		col := BoardColumn{
			Key:   "",
			Label: "Uncategorized",
			Count: uncatGlobal,
			Rows:  uncategorized,
		}
		if uncatGlobal == 0 {
			col.EmptyLabel = "No items"
		}
		cols = append(cols, col)
	}
	return cols
}

// ProjectRow loads and projects a single row page (kind='row') with its collection and properties for S10 Row Detail.
func (s *Service) ProjectRow(ctx context.Context, wsID, rowPageID string) (ProjectedRow, store.Collection, []store.Property, error) {
	rowPage, err := s.store.GetPageByID(ctx, wsID, rowPageID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}
	if rowPage.Kind != "row" || rowPage.CollectionID == nil || rowPage.DeletedAt != nil {
		return ProjectedRow{}, store.Collection{}, nil, ErrNotFound
	}
	coll, err := s.store.GetCollectionByID(ctx, wsID, *rowPage.CollectionID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}
	props, err := s.store.ListProperties(ctx, wsID, coll.ID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, mapStoreErr(err)
	}

	cellsMap, err := s.store.ListRowCellValues(ctx, wsID, rowPageID)
	if err != nil {
		return ProjectedRow{}, store.Collection{}, nil, err
	}

	rowNum := 0
	if rowPage.RowNumber != nil {
		rowNum = *rowPage.RowNumber
	}
	rawRow := store.CollectionRow{
		Page:    rowPage,
		RowCode: fmt.Sprintf("%s-%03d", coll.RowIDPrefix, rowNum),
		Values:  cellsMap,
	}

	var statusProp, priorityProp, ownerProp, dueProp *store.Property
	for i := range props {
		p := props[i]
		if p.Type == PropStatus && statusProp == nil {
			statusProp = &props[i]
		}
		if p.Type == PropSelect && strings.EqualFold(p.Name, "priority") && priorityProp == nil {
			priorityProp = &props[i]
		}
		if p.Type == PropPerson && ownerProp == nil {
			ownerProp = &props[i]
		}
		if p.Type == PropDate && dueProp == nil {
			dueProp = &props[i]
		}
	}
	var statusCfg PropertyConfig
	if statusProp != nil {
		statusCfg, _ = ParsePropertyConfig(statusProp.Config)
	}
	pr := buildProjectedRow(rawRow, props, props, statusProp, statusCfg, priorityProp, ownerProp, dueProp)
	return pr, coll, props, nil
}

// ListMyTasks returns live collection rows assigned to userID via a person property for Home "My Tasks".
func (s *Service) ListMyTasks(ctx context.Context, wsID, userID string, limit int) ([]store.AssignedTask, error) {
	tasks, err := s.store.ListUserAssignedTasks(ctx, wsID, userID, limit)
	return tasks, mapStoreErr(err)
}

func (s *Service) queryCollectionRowsACLFiltered(
	ctx context.Context,
	in store.QueryCollectionRowsInput,
	canViewRow func(store.Page) bool,
) (store.QueryCollectionRowsResult, error) {
	const batchLimit = 200
	const maxScanBatches = 100

	limit := in.Limit
	if limit <= 0 || limit > 200 {
		limit = 200
	}

	var boardCounts map[string]int
	if in.GroupPropertyID != "" {
		boardCounts = make(map[string]int)
	}

	var window []store.CollectionRow
	var totalBeforeQF, filteredTotal int
	hasMore := false

	if strings.TrimSpace(in.Cursor) == "" {
		cur := ""
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.QuickFilter = FilterAll
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = cur
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				totalBeforeQF++
				if !rowMatchesQuickFilter(r, in.QuickFilter, in.StatusPropertyID) {
					continue
				}
				filteredTotal++
				if boardCounts != nil {
					gKey := ""
					if cv, ok := r.Values[in.GroupPropertyID]; ok && cv.SortText != nil {
						gKey = strings.ToLower(*cv.SortText)
					}
					boardCounts[gKey]++
				}
				if len(window) < limit {
					window = append(window, r)
				} else {
					hasMore = true
				}
			}
			if !res.HasMore || res.NextCursor == "" {
				break
			}
			cur = res.NextCursor
		}
	} else {
		// Collect paginated visible window starting after in.Cursor.
		cur := in.Cursor
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = cur
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				if len(window) < limit {
					window = append(window, r)
				} else {
					hasMore = true
					break
				}
			}
			if hasMore || !res.HasMore || res.NextCursor == "" {
				break
			}
			cur = res.NextCursor
		}

		// Compute global ACL-filtered totals and board column counts across the collection.
		curAll := ""
		for batch := 0; batch < maxScanBatches; batch++ {
			qIn := in
			qIn.QuickFilter = FilterAll
			qIn.GroupPropertyID = ""
			qIn.Limit = batchLimit
			qIn.Cursor = curAll
			res, err := s.store.QueryCollectionRows(ctx, qIn)
			if err != nil {
				return store.QueryCollectionRowsResult{}, err
			}
			for _, r := range res.Rows {
				if !canViewRow(r.Page) {
					continue
				}
				totalBeforeQF++
				if !rowMatchesQuickFilter(r, in.QuickFilter, in.StatusPropertyID) {
					continue
				}
				filteredTotal++
				if boardCounts != nil {
					gKey := ""
					if cv, ok := r.Values[in.GroupPropertyID]; ok && cv.SortText != nil {
						gKey = strings.ToLower(*cv.SortText)
					}
					boardCounts[gKey]++
				}
			}
			if !res.HasMore || res.NextCursor == "" {
				break
			}
			curAll = res.NextCursor
		}
	}

	var nextCursor string
	if hasMore && len(window) > 0 {
		nextCursor = encodeCollectionRowCursor(in.SortKind, in.SortPropertyID, in.StatusOptionIDs, window[len(window)-1])
	}

	return store.QueryCollectionRowsResult{
		Rows:          window,
		TotalBeforeQF: totalBeforeQF,
		FilteredTotal: filteredTotal,
		BoardCounts:   boardCounts,
		HasMore:       hasMore,
		NextCursor:    nextCursor,
	}, nil
}

func rowMatchesQuickFilter(r store.CollectionRow, quickFilter, statusPropID string) bool {
	if statusPropID == "" || (quickFilter != FilterDone && quickFilter != FilterActive) {
		return true
	}
	cv, ok := r.Values[statusPropID]
	isDone := ok && cv.SortText != nil && strings.EqualFold(*cv.SortText, "done")
	if quickFilter == FilterDone {
		return isDone
	}
	return !isDone
}

func encodeCollectionRowCursor(sortKind, sortPropID string, statusOptionIDs []string, r store.CollectionRow) string {
	rn := 0
	if r.Page.RowNumber != nil {
		rn = *r.Page.RowNumber
	}
	isNull := false
	var numVal float64
	var strVal string

	switch sortKind {
	case "status":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortText == nil || *cv.SortText == "" {
			isNull = true
		} else {
			needle := strings.ToLower(*cv.SortText)
			foundRank := -1
			if len(statusOptionIDs) > 0 {
				for i, oid := range statusOptionIDs {
					if strings.ToLower(oid) == needle {
						foundRank = i
						break
					}
				}
			} else {
				switch needle {
				case "todo":
					foundRank = 0
				case "doing":
					foundRank = 1
				case "done":
					foundRank = 2
				}
			}
			if foundRank < 0 {
				isNull = true
			} else {
				numVal = float64(foundRank)
			}
		}
	case "number":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortNum == nil {
			isNull = true
		} else {
			numVal = *cv.SortNum
		}
	case "date":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortTS == nil || *cv.SortTS == "" {
			isNull = true
		} else {
			strVal = *cv.SortTS
		}
	case "title":
		if r.Page.Title == "" {
			isNull = true
		} else {
			strVal = strings.ToLower(r.Page.Title)
		}
	case "text":
		cv, ok := r.Values[sortPropID]
		if !ok || cv.SortText == nil || *cv.SortText == "" {
			isNull = true
		} else {
			strVal = strings.ToLower(*cv.SortText)
		}
	default: // "id"
		numVal = float64(rn)
	}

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
	key := fmt.Sprintf("%s|%d|%s", nullFlag, rn, valPart)
	return ids.EncodeCursor(key, r.Page.ID)
}
