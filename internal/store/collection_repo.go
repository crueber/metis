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

var (
	ErrInvalidPropertyType = errors.New("invalid property type")
	ErrDuplicateProperty   = errors.New("a property with this name already exists")
)

var validPropertyTypes = map[string]bool{
	"title":            true,
	"text":             true,
	"number":           true,
	"select":           true,
	"status":           true,
	"date":             true,
	"person":           true,
	"checkbox":         true,
	"multi_select":     true,
	"url":              true,
	"email":            true,
	"phone":            true,
	"files":            true,
	"created_time":     true,
	"created_by":       true,
	"last_edited_time": true,
	"last_edited_by":   true,
	"relation":         true,
	"rollup":           true,
	"formula":          true,
}

var validViewKinds = map[string]bool{
	"table":    true,
	"board":    true,
	"list":     true,
	"calendar": true,
	"gallery":  true,
	"timeline": true,
}

type Collection struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	PageID        string     `json:"page_id"`
	Name          string     `json:"name"`
	SchemaVersion int        `json:"schema_version"`
	RowIDPrefix   string     `json:"row_id_prefix"`
	RowSeq        int        `json:"row_seq"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeletedAt     *time.Time `json:"deleted_at,omitempty"`
}

type Property struct {
	ID           string     `json:"id"`
	WorkspaceID  string     `json:"workspace_id"`
	CollectionID string     `json:"collection_id"`
	Name         string     `json:"name"`
	Type         string     `json:"type"`
	Config       string     `json:"config"`
	Position     string     `json:"position"`
	CreatedAt    time.Time  `json:"created_at"`
	UpdatedAt    time.Time  `json:"updated_at"`
	DeletedAt    *time.Time `json:"deleted_at,omitempty"`
}

type View struct {
	ID                 string     `json:"id"`
	WorkspaceID        string     `json:"workspace_id"`
	CollectionID       string     `json:"collection_id"`
	Name               string     `json:"name"`
	Slug               string     `json:"slug"`
	Kind               string     `json:"kind"` // table, board, list, calendar, gallery, timeline
	Position           string     `json:"position"`
	CreatedBy          string     `json:"created_by"`
	Filters            string     `json:"filters"`
	Sorts              string     `json:"sorts"`
	GroupByPropertyID  *string    `json:"group_by_property_id,omitempty"`
	VisiblePropertyIDs string     `json:"visible_property_ids"`
	CoverPropertyID    *string    `json:"cover_property_id,omitempty"`
	Aggregations       string     `json:"aggregations"`
	ViewOptions        string     `json:"view_options"`
	RowHeight          string     `json:"row_height"`
	ConfigVersion      int        `json:"config_version"`
	CreatedAt          time.Time  `json:"created_at"`
	UpdatedAt          time.Time  `json:"updated_at"`
	DeletedAt          *time.Time `json:"deleted_at,omitempty"`
}

type RowRelation struct {
	WorkspaceID     string    `json:"workspace_id"`
	SourceRowPageID string    `json:"source_row_page_id"`
	PropertyID      string    `json:"property_id"`
	TargetRowPageID string    `json:"target_row_page_id"`
	Position        int       `json:"position"`
	CreatedAt       time.Time `json:"created_at"`
}

type CollectionTemplate struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	CollectionID  string     `json:"collection_id"`
	Name          string     `json:"name"`
	Icon          string     `json:"icon"`
	DefaultValues string     `json:"default_values"`
	BlocksJSON    string     `json:"blocks_json"`
	IsDefault     bool       `json:"is_default"`
	Position      string     `json:"position"`
	CreatedBy     *string    `json:"created_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeletedAt     *time.Time `json:"deleted_at,omitempty"`
}

type CreateCollectionTemplateInput struct {
	WorkspaceID   string
	CollectionID  string
	Name          string
	Icon          string
	DefaultValues string
	BlocksJSON    string
	IsDefault     bool
	Position      string
	CreatedBy     *string
	Now           time.Time
}

type UpdateCollectionTemplateInput struct {
	Name          *string
	Icon          *string
	DefaultValues *string
	BlocksJSON    *string
	IsDefault     *bool
	Position      *string
	Now           time.Time
}

type CollectionRow struct {
	Page    Page                    `json:"page"`
	RowCode string                  `json:"row_code"`
	Values  map[string]RowCellValue `json:"values"` // keyed by property_id
}

type RowCellValue struct {
	PropertyID string    `json:"property_id"`
	Value      string    `json:"value"`
	SortText   *string   `json:"sort_text,omitempty"`
	SortNum    *float64  `json:"sort_num,omitempty"`
	SortTS     *string   `json:"sort_ts,omitempty"`
	Version    int64     `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type RowValuePatch struct {
	PropertyID      string
	Value           string
	ExpectedVersion *int64
}

type AssignedTask struct {
	RowPageID    string
	RowCode      string
	Title        string
	Slug         string
	CollectionID string
	Status       string
	Priority     string
	DueDate      string
	UpdatedAt    time.Time
}

type CreateCollectionInput struct {
	WorkspaceID  string
	ParentPageID *string
	Name         string
	RowIDPrefix  string
	Template     string // "" / "task_tracker" (default) or "blank"
	CreatedBy    string
}

// CreateCollection atomically creates a host page (kind='collection'), collection row,
// default properties (Title, Status, Priority, Owner, Due), and default Table/Board/List views.
func (s *Store) CreateCollection(ctx context.Context, in CreateCollectionInput) (Collection, Page, error) {
	if in.WorkspaceID == "" || in.CreatedBy == "" {
		return Collection{}, Page{}, errors.New("workspace_id and created_by are required")
	}

	var coll Collection
	var hostPage Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		coll, hostPage, err = s.createCollectionTx(ctx, tx, time.Now().UTC(), in)
		return err
	})
	return coll, hostPage, err
}

func (s *Store) createCollectionTx(ctx context.Context, tx *sql.Tx, now time.Time, in CreateCollectionInput) (Collection, Page, error) {
	tpl := strings.ToLower(strings.TrimSpace(in.Template))
	name := strings.TrimSpace(in.Name)
	if name == "" {
		switch tpl {
		case "notes":
			name = "Notes"
		case "reading", "reading_list":
			name = "Reading List"
		case "tasks", "task_tracker":
			name = "Task Tracker"
		default:
			name = "Untitled Database"
		}
	}
	prefix := strings.ToUpper(strings.TrimSpace(in.RowIDPrefix))
	if len(prefix) < 2 || len(prefix) > 6 {
		switch tpl {
		case "blank":
			prefix = "DB"
		case "notes":
			prefix = "NOTE"
		case "reading", "reading_list":
			prefix = "READ"
		default:
			prefix = "MET"
		}
	}

	nowStr := formatTime(now)
	depth := 0
	if in.ParentPageID != nil && *in.ParentPageID != "" {
		parent, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, in.WorkspaceID, *in.ParentPageID))
		if errors.Is(err, sql.ErrNoRows) {
			return Collection{}, Page{}, ErrNotFound
		}
		if err != nil {
			return Collection{}, Page{}, err
		}
		depth = parent.Depth + 1
		if depth > MaxPageDepth {
			return Collection{}, Page{}, ErrMaxDepth
		}
	}

	baseSlug := normalizeSlug(name, "database")
	slug, err := uniquePageSlugTx(ctx, tx, in.WorkspaceID, baseSlug, "")
	if err != nil {
		return Collection{}, Page{}, err
	}
	orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, in.WorkspaceID, in.ParentPageID, nil, "")
	if err != nil {
		return Collection{}, Page{}, err
	}

	var ownerMemberID *string
	if in.ParentPageID != nil && *in.ParentPageID != "" {
		var parentOwner sql.NullString
		if err := tx.QueryRowContext(ctx, `SELECT owner_member_id FROM page WHERE workspace_id = ? AND id = ?;`, in.WorkspaceID, *in.ParentPageID).Scan(&parentOwner); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return Collection{}, Page{}, err
		}
		if parentOwner.Valid && parentOwner.String != "" {
			v := parentOwner.String
			ownerMemberID = &v
		}
	}
	var wsKind string
	if err := tx.QueryRowContext(ctx, `SELECT kind FROM workspace WHERE id = ?;`, in.WorkspaceID).Scan(&wsKind); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return Collection{}, Page{}, err
	}
	if ownerMemberID == nil && wsKind != "shared" {
		var memID string
		merr := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, in.WorkspaceID, in.CreatedBy).Scan(&memID)
		if merr != nil && !errors.Is(merr, sql.ErrNoRows) {
			return Collection{}, Page{}, merr
		}
		if merr == nil && memID != "" {
			ownerMemberID = &memID
		}
	}

	hostPage := Page{
		ID:            ids.New(),
		WorkspaceID:   in.WorkspaceID,
		ParentPageID:  in.ParentPageID,
		OwnerMemberID: ownerMemberID,
		Kind:          "collection",
		Title:         name,
		Slug:          slug,
		Depth:         depth,
		OrderKey:      orderKey,
		Version:       1,
		ACLEpoch:      1,
		CreatedBy:     in.CreatedBy,
		UpdatedBy:     in.CreatedBy,
		CreatedAt:     now,
		UpdatedAt:     now,
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO page (
			id, workspace_id, parent_page_id, owner_member_id, kind, title, slug, depth,
			restricted, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, 'collection', ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?);`,
		hostPage.ID, hostPage.WorkspaceID, nullStringPtr(hostPage.ParentPageID), nullStringPtr(hostPage.OwnerMemberID),
		hostPage.Title, hostPage.Slug, hostPage.Depth, s.boolParam(false), hostPage.OrderKey,
		hostPage.CreatedBy, hostPage.UpdatedBy, nowStr, nowStr); err != nil {
		return Collection{}, Page{}, err
	}

	coll := Collection{
		ID:            ids.New(),
		WorkspaceID:   in.WorkspaceID,
		PageID:        hostPage.ID,
		Name:          name,
		SchemaVersion: 1,
		RowIDPrefix:   prefix,
		RowSeq:        0,
		CreatedAt:     now,
		UpdatedAt:     now,
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO collection (id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at)
		VALUES (?, ?, ?, ?, 1, ?, 0, ?, ?);`,
		coll.ID, coll.WorkspaceID, coll.PageID, coll.Name, coll.RowIDPrefix, nowStr, nowStr); err != nil {
		return Collection{}, Page{}, err
	}

	type seedProp struct {
		name   string
		typ    string
		config string
		pos    string
	}
	var defaultProps []seedProp
	switch tpl {
	case "blank":
		defaultProps = []seedProp{
			{"Name", "title", `{}`, "0001"},
			{"Category", "select", `{"options":[{"id":"general","label":"General","color":"slate"},{"id":"reference","label":"Reference","color":"amber"},{"id":"archive","label":"Archive","color":"sage"}]}`, "0002"},
			{"Notes", "text", `{}`, "0003"},
		}
	case "notes":
		defaultProps = []seedProp{
			{"Title", "title", `{}`, "0001"},
			{"Topic", "select", `{"options":[{"id":"idea","label":"Idea","color":"amber"},{"id":"meeting","label":"Meeting","color":"accent"},{"id":"reference","label":"Reference","color":"sage"},{"id":"journal","label":"Journal","color":"slate"}]}`, "0002"},
			{"Pinned", "checkbox", `{}`, "0003"},
			{"Date", "date", `{}`, "0004"},
			{"Summary", "text", `{}`, "0005"},
		}
	case "reading", "reading_list":
		defaultProps = []seedProp{
			{"Title", "title", `{}`, "0001"},
			{"Status", "status", `{"options":[{"id":"to_read","label":"To Read","color":"slate"},{"id":"reading","label":"Reading","color":"amber"},{"id":"finished","label":"Finished","color":"sage"}]}`, "0002"},
			{"Author", "text", `{}`, "0003"},
			{"Type", "select", `{"options":[{"id":"book","label":"Book","color":"accent"},{"id":"article","label":"Article","color":"amber"},{"id":"paper","label":"Paper","color":"sage"},{"id":"video","label":"Video","color":"slate"}]}`, "0004"},
			{"Rating", "select", `{"options":[{"id":"5","label":"5 / 5","color":"sage"},{"id":"4","label":"4 / 5","color":"sage"},{"id":"3","label":"3 / 5","color":"amber"},{"id":"2","label":"2 / 5","color":"slate"},{"id":"1","label":"1 / 5","color":"slate"}]}`, "0005"},
			{"Finished", "date", `{}`, "0006"},
		}
	default:
		defaultProps = []seedProp{
			{"Title", "title", `{}`, "0001"},
			{"Status", "status", `{"options":[{"id":"todo","label":"To Do","color":"slate"},{"id":"doing","label":"In Progress","color":"amber"},{"id":"done","label":"Done","color":"sage"}]}`, "0002"},
			{"Priority", "select", `{"options":[{"id":"low","label":"Low","color":"slate"},{"id":"medium","label":"Medium","color":"amber"},{"id":"high","label":"High","color":"accent"}]}`, "0003"},
			{"Owner", "person", `{}`, "0004"},
			{"Due", "date", `{}`, "0005"},
		}
	}
	var groupPropID string
	propIDs := make([]string, 0, len(defaultProps))
	for _, dp := range defaultProps {
		pid := ids.New()
		propIDs = append(propIDs, pid)
		if (dp.typ == "status" || dp.typ == "select") && groupPropID == "" {
			groupPropID = pid
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO property (id, workspace_id, collection_id, name, type, config, position, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			pid, in.WorkspaceID, coll.ID, dp.name, dp.typ, dp.config, dp.pos, nowStr, nowStr); err != nil {
			return Collection{}, Page{}, err
		}
	}

	visBytes, _ := json.Marshal(propIDs)
	visJSON := string(visBytes)
	var boardGroupPtr *string
	if groupPropID != "" {
		boardGroupPtr = &groupPropID
	}
	defaultViews := []struct {
		name    string
		slug    string
		kind    string
		pos     string
		groupBy *string
	}{
		{"Table", "table", "table", "0001", nil},
		{"Board", "board", "board", "0002", boardGroupPtr},
		{"List", "list", "list", "0003", nil},
	}
	for _, dv := range defaultViews {
		vid := ids.New()
		if _, err := tx.ExecContext(ctx, `INSERT INTO view (id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			vid, in.WorkspaceID, coll.ID, dv.name, dv.slug, dv.kind, dv.pos, in.CreatedBy, nowStr, nowStr); err != nil {
			return Collection{}, Page{}, err
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO view_config (view_id, workspace_id, filters, sorts, group_by_property_id, visible_property_ids, aggregations, view_options, row_height, version, updated_at)
			VALUES (?, ?, '[]', '[]', ?, ?, '{}', '{}', 'compact', 1, ?);`,
			vid, in.WorkspaceID, nullStringPtr(dv.groupBy), visJSON, nowStr); err != nil {
			return Collection{}, Page{}, err
		}
	}

	if !s.isPostgres() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
			hostPage.ID, in.WorkspaceID, hostPage.Title); err != nil {
			return Collection{}, Page{}, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A') WHERE id = ?;`, hostPage.ID); err != nil {
			return Collection{}, Page{}, err
		}
	}
	if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, in.WorkspaceID); err != nil {
		return Collection{}, Page{}, err
	}
	return coll, hostPage, nil
}

func (s *Store) GetCollectionByID(ctx context.Context, workspaceID, collectionID string) (Collection, error) {
	query := `SELECT id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at, deleted_at
		FROM collection WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`
	c, err := scanCollection(s.reader.QueryRowContext(ctx, query, workspaceID, collectionID))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, ErrNotFound
	}
	return c, err
}

func (s *Store) GetCollectionByPageID(ctx context.Context, workspaceID, pageID string) (Collection, error) {
	query := `SELECT id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at, deleted_at
		FROM collection WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`
	c, err := scanCollection(s.reader.QueryRowContext(ctx, query, workspaceID, pageID))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, ErrNotFound
	}
	return c, err
}

func (s *Store) GetCollectionBySlug(ctx context.Context, workspaceID, slug string) (Collection, Page, error) {
	p, err := scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND slug = ? AND kind = 'collection' AND deleted_at IS NULL;`, workspaceID, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Collection{}, Page{}, ErrNotFound
	}
	if err != nil {
		return Collection{}, Page{}, err
	}
	c, err := s.GetCollectionByPageID(ctx, workspaceID, p.ID)
	if err != nil {
		return Collection{}, Page{}, err
	}
	return c, p, nil
}

func (s *Store) ListCollections(ctx context.Context, workspaceID string) ([]Collection, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.page_id, c.name, c.schema_version, c.row_id_prefix, c.row_seq, c.created_at, c.updated_at, c.deleted_at
		FROM collection c
		JOIN page p ON p.id = c.page_id AND p.workspace_id = c.workspace_id
		WHERE c.workspace_id = ? AND c.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY c.updated_at DESC, c.id DESC;`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Collection
	for rows.Next() {
		c, err := scanCollection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// Properties

func (s *Store) ListProperties(ctx context.Context, workspaceID, collectionID string) ([]Property, error) {
	query := `SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
		FROM property WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL ORDER BY position ASC, id ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var props []Property
	for rows.Next() {
		pr, err := scanProperty(rows)
		if err != nil {
			return nil, err
		}
		props = append(props, pr)
	}
	return props, rows.Err()
}

// ListPropertiesTx loads all live properties for collectionID inside an existing transaction.
func (s *Store) ListPropertiesTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID string) ([]Property, error) {
	query := `SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
		FROM property WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL ORDER BY position ASC, id ASC;`
	rows, err := tx.QueryContext(ctx, query, workspaceID, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var props []Property
	for rows.Next() {
		pr, err := scanProperty(rows)
		if err != nil {
			return nil, err
		}
		props = append(props, pr)
	}
	return props, rows.Err()
}

func (s *Store) CreateProperty(ctx context.Context, workspaceID, collectionID, name, propType, configJSON string) (Property, error) {
	if !validPropertyTypes[propType] {
		return Property{}, fmt.Errorf("%w: %q", ErrInvalidPropertyType, propType)
	}
	if strings.TrimSpace(name) == "" {
		return Property{}, errors.New("property name is required")
	}
	if strings.TrimSpace(configJSON) == "" {
		configJSON = "{}"
	}

	var prop Property
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)

		var maxPos string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), '') FROM property WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL;`, workspaceID, collectionID).Scan(&maxPos); err != nil {
			return err
		}
		pos := keyBetween(maxPos, "")

		prop = Property{
			ID:           ids.New(),
			WorkspaceID:  workspaceID,
			CollectionID: collectionID,
			Name:         strings.TrimSpace(name),
			Type:         propType,
			Config:       configJSON,
			Position:     pos,
			CreatedAt:    now,
			UpdatedAt:    now,
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO property (id, workspace_id, collection_id, name, type, config, position, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			prop.ID, prop.WorkspaceID, prop.CollectionID, prop.Name, prop.Type, prop.Config, prop.Position, nowStr, nowStr); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: duplicate property name or title column", ErrDuplicateProperty)
			}
			return err
		}
		updateViewCfgSQL := `
			UPDATE view_config
			SET visible_property_ids = json_insert(visible_property_ids, '$[#]', ?),
				version = version + 1,
				updated_at = ?
			WHERE workspace_id = ?
				AND view_id IN (SELECT id FROM view WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL)
				AND json_valid(visible_property_ids)
				AND json_array_length(visible_property_ids) > 0;`
		if s.isPostgres() {
			updateViewCfgSQL = `
			UPDATE view_config
			SET visible_property_ids = visible_property_ids || jsonb_build_array(?::text),
				version = version + 1,
				updated_at = ?
			WHERE workspace_id = ?
				AND view_id IN (SELECT id FROM view WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL)
				AND jsonb_typeof(visible_property_ids) = 'array'
				AND jsonb_array_length(visible_property_ids) > 0;`
		}
		if _, err := tx.ExecContext(ctx, updateViewCfgSQL,
			prop.ID, nowStr, workspaceID, workspaceID, collectionID); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `UPDATE collection SET schema_version = schema_version + 1, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, workspaceID, collectionID)
		return err
	})
	return prop, err
}

// UpdatePropertyTx updates a property's name, config, and position inside an existing transaction.
func (s *Store) UpdatePropertyTx(ctx context.Context, tx *sql.Tx, workspaceID, propertyID, name, configJSON, position string, now time.Time) (Property, error) {
	cur, err := scanProperty(tx.QueryRowContext(ctx, `SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
		FROM property WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, propertyID))
	if errors.Is(err, sql.ErrNoRows) {
		return Property{}, ErrNotFound
	}
	if err != nil {
		return Property{}, err
	}
	if strings.TrimSpace(name) != "" {
		cur.Name = strings.TrimSpace(name)
	}
	if strings.TrimSpace(configJSON) != "" {
		cur.Config = configJSON
	}
	if strings.TrimSpace(position) != "" {
		cur.Position = position
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	cur.UpdatedAt = now.UTC()
	nowStr := formatTime(cur.UpdatedAt)

	if _, err := tx.ExecContext(ctx, `UPDATE property SET name = ?, config = ?, position = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
		cur.Name, cur.Config, cur.Position, nowStr, workspaceID, propertyID); err != nil {
		if isUniqueViolation(err) {
			return Property{}, fmt.Errorf("%w: property name already exists", ErrDuplicateProperty)
		}
		return Property{}, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE collection SET schema_version = schema_version + 1, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, workspaceID, cur.CollectionID); err != nil {
		return Property{}, err
	}
	return cur, nil
}

func (s *Store) UpdateProperty(ctx context.Context, workspaceID, propertyID, name, configJSON, position string) (Property, error) {
	var updated Property
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var txErr error
		updated, txErr = s.UpdatePropertyTx(ctx, tx, workspaceID, propertyID, name, configJSON, position, time.Now().UTC())
		return txErr
	})
	return updated, err
}

func (s *Store) DeletePropertySoft(ctx context.Context, workspaceID, propertyID string, now time.Time) error {
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanProperty(tx.QueryRowContext(ctx, `SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
			FROM property WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, propertyID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Type == "title" {
			return fmt.Errorf("%w: cannot delete title property", ErrConflict)
		}
		if _, err := tx.ExecContext(ctx, `UPDATE property SET deleted_at = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, nowStr, workspaceID, propertyID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM row_relation WHERE workspace_id = ? AND property_id = ?;`, workspaceID, propertyID); err != nil {
			return err
		}
		if err := s.pruneDeletedPropertyFromViewsTx(ctx, tx, workspaceID, cur.CollectionID, propertyID, nowStr); err != nil {
			return err
		}
		if err := s.pruneDeletedPropertyFromTemplatesTx(ctx, tx, workspaceID, cur.CollectionID, propertyID, cur.Name, nowStr); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE collection SET schema_version = schema_version + 1, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, workspaceID, cur.CollectionID); err != nil {
			return err
		}
		return s.reindexCollectionRowsFTSTx(ctx, tx, workspaceID, cur.CollectionID)
	})
}

func (s *Store) pruneDeletedPropertyFromViewsTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID, propertyID, nowStr string) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT v.id, COALESCE(vc.filters, '[]'), COALESCE(vc.sorts, '[]'), vc.group_by_property_id,
			COALESCE(vc.visible_property_ids, '[]'), vc.cover_property_id,
			COALESCE(vc.aggregations, '{}'), COALESCE(vc.view_options, '{}')
		FROM view v
		LEFT JOIN view_config vc ON vc.view_id = v.id
		WHERE v.workspace_id = ? AND v.collection_id = ? AND v.deleted_at IS NULL;`,
		workspaceID, collectionID)
	if err != nil {
		return err
	}
	type vcRow struct {
		viewID     string
		filters    string
		sorts      string
		groupBy    sql.NullString
		visibleIDs string
		coverProp  sql.NullString
		aggs       string
		viewOpts   string
	}
	var items []vcRow
	for rows.Next() {
		var r vcRow
		if serr := rows.Scan(&r.viewID, &r.filters, &r.sorts, &r.groupBy, &r.visibleIDs, &r.coverProp, &r.aggs, &r.viewOpts); serr != nil {
			_ = rows.Close()
			return serr
		}
		items = append(items, r)
	}
	if cerr := rows.Close(); cerr != nil {
		return cerr
	}
	if rerr := rows.Err(); rerr != nil {
		return rerr
	}

	for _, it := range items {
		changed := false
		nextFilters, fChg := prunePropertyFromFiltersJSON(it.filters, propertyID)
		changed = changed || fChg
		nextSorts, sChg := prunePropertyFromSortsJSON(it.sorts, propertyID)
		changed = changed || sChg
		nextVisible, vChg := prunePropertyFromStringArrayJSON(it.visibleIDs, propertyID)
		changed = changed || vChg
		nextAggs, aChg := prunePropertyFromMapJSON(it.aggs, propertyID)
		changed = changed || aChg
		nextViewOpts, voChg := prunePropertyFromViewOptionsJSON(it.viewOpts, propertyID)
		changed = changed || voChg

		var nextGroupBy *string
		if it.groupBy.Valid && it.groupBy.String != "" {
			if it.groupBy.String == propertyID {
				changed = true
			} else {
				v := it.groupBy.String
				nextGroupBy = &v
			}
		}
		var nextCover *string
		if it.coverProp.Valid && it.coverProp.String != "" {
			if it.coverProp.String == propertyID {
				changed = true
			} else {
				v := it.coverProp.String
				nextCover = &v
			}
		}
		if !changed {
			continue
		}
		if _, uerr := tx.ExecContext(ctx, `UPDATE view_config
			SET filters = ?, sorts = ?, group_by_property_id = ?, visible_property_ids = ?, cover_property_id = ?, aggregations = ?, view_options = ?, version = version + 1, updated_at = ?
			WHERE view_id = ? AND workspace_id = ?;`,
			nextFilters, nextSorts, nullStringPtr(nextGroupBy), nextVisible, nullStringPtr(nextCover), nextAggs, nextViewOpts, nowStr, it.viewID, workspaceID); uerr != nil {
			return uerr
		}
	}
	return nil
}

func (s *Store) pruneDeletedPropertyFromTemplatesTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID, propertyID, propName, nowStr string) error {
	rows, err := tx.QueryContext(ctx, `SELECT id, default_values FROM collection_template WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL;`,
		workspaceID, collectionID)
	if err != nil {
		return err
	}
	type tplRow struct {
		id      string
		defVals string
	}
	var items []tplRow
	for rows.Next() {
		var r tplRow
		if serr := rows.Scan(&r.id, &r.defVals); serr != nil {
			_ = rows.Close()
			return serr
		}
		items = append(items, r)
	}
	if cerr := rows.Close(); cerr != nil {
		return cerr
	}
	if rerr := rows.Err(); rerr != nil {
		return rerr
	}

	for _, it := range items {
		trimmed := strings.TrimSpace(it.defVals)
		if trimmed == "" || trimmed == "{}" {
			continue
		}
		var m map[string]json.RawMessage
		if uerr := json.Unmarshal([]byte(trimmed), &m); uerr != nil || len(m) == 0 {
			continue
		}
		changed := false
		if _, ok := m[propertyID]; ok {
			delete(m, propertyID)
			changed = true
		}
		for k := range m {
			if strings.EqualFold(strings.TrimSpace(k), strings.TrimSpace(propName)) {
				delete(m, k)
				changed = true
			}
		}
		if !changed {
			continue
		}
		b, _ := json.Marshal(m)
		if len(m) == 0 {
			b = []byte("{}")
		}
		if _, uerr := tx.ExecContext(ctx, `UPDATE collection_template SET default_values = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			string(b), nowStr, workspaceID, it.id); uerr != nil {
			return uerr
		}
	}
	return nil
}

func prunePropertyFromFiltersJSON(raw, propertyID string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "{}" || trimmed == "null" {
		return raw, false
	}
	if strings.HasPrefix(trimmed, "[") {
		var rules []map[string]any
		if json.Unmarshal([]byte(trimmed), &rules) != nil {
			return raw, false
		}
		kept := make([]map[string]any, 0, len(rules))
		changed := false
		for _, r := range rules {
			if pid, _ := r["property_id"].(string); pid == propertyID {
				changed = true
				continue
			}
			kept = append(kept, r)
		}
		if !changed {
			return raw, false
		}
		b, _ := json.Marshal(kept)
		return string(b), true
	}
	if strings.HasPrefix(trimmed, "{") {
		var grp map[string]any
		if json.Unmarshal([]byte(trimmed), &grp) != nil {
			return raw, false
		}
		nextGrp, changed := prunePropertyFromFilterGroupMap(grp, propertyID)
		if !changed {
			return raw, false
		}
		if nextGrp == nil {
			return "[]", true
		}
		b, _ := json.Marshal(nextGrp)
		return string(b), true
	}
	return raw, false
}

func prunePropertyFromFilterGroupMap(grp map[string]any, propertyID string) (map[string]any, bool) {
	rawRules, _ := grp["rules"].([]any)
	if len(rawRules) == 0 {
		return grp, false
	}
	kept := make([]any, 0, len(rawRules))
	changed := false
	for _, nodeAny := range rawRules {
		node, ok := nodeAny.(map[string]any)
		if !ok {
			kept = append(kept, nodeAny)
			continue
		}
		if ruleMap, ok := node["rule"].(map[string]any); ok && ruleMap != nil {
			if pid, _ := ruleMap["property_id"].(string); pid == propertyID {
				changed = true
				continue
			}
			kept = append(kept, node)
			continue
		}
		if subGrp, ok := node["group"].(map[string]any); ok && subGrp != nil {
			nextSub, subChg := prunePropertyFromFilterGroupMap(subGrp, propertyID)
			if subChg {
				changed = true
				if nextSub == nil {
					continue
				}
				nodeCopy := make(map[string]any, len(node))
				for k, v := range node {
					nodeCopy[k] = v
				}
				nodeCopy["group"] = nextSub
				kept = append(kept, nodeCopy)
				continue
			}
			kept = append(kept, node)
			continue
		}
		kept = append(kept, nodeAny)
	}
	if !changed {
		return grp, false
	}
	if len(kept) == 0 {
		return nil, true
	}
	out := make(map[string]any, len(grp))
	for k, v := range grp {
		out[k] = v
	}
	out["rules"] = kept
	return out, true
}

func prunePropertyFromSortsJSON(raw, propertyID string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return raw, false
	}
	var sorts []map[string]any
	if json.Unmarshal([]byte(trimmed), &sorts) != nil {
		return raw, false
	}
	kept := make([]map[string]any, 0, len(sorts))
	changed := false
	for _, s := range sorts {
		if pid, _ := s["property_id"].(string); pid == propertyID {
			changed = true
			continue
		}
		kept = append(kept, s)
	}
	if !changed {
		return raw, false
	}
	b, _ := json.Marshal(kept)
	return string(b), true
}

func prunePropertyFromStringArrayJSON(raw, propertyID string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "[]" || trimmed == "null" {
		return raw, false
	}
	var arr []string
	if json.Unmarshal([]byte(trimmed), &arr) != nil {
		return raw, false
	}
	kept := make([]string, 0, len(arr))
	changed := false
	for _, id := range arr {
		if id == propertyID {
			changed = true
			continue
		}
		kept = append(kept, id)
	}
	if !changed {
		return raw, false
	}
	b, _ := json.Marshal(kept)
	return string(b), true
}

func prunePropertyFromMapJSON(raw, propertyID string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return raw, false
	}
	var m map[string]any
	if json.Unmarshal([]byte(trimmed), &m) != nil {
		return raw, false
	}
	if _, ok := m[propertyID]; !ok {
		return raw, false
	}
	delete(m, propertyID)
	if len(m) == 0 {
		return "{}", true
	}
	b, _ := json.Marshal(m)
	return string(b), true
}

func prunePropertyFromViewOptionsJSON(raw, propertyID string) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || trimmed == "null" {
		return raw, false
	}
	var m map[string]any
	if json.Unmarshal([]byte(trimmed), &m) != nil {
		return raw, false
	}
	changed := false
	for _, k := range []string{"date_property_id", "cover_source"} {
		if v, _ := m[k].(string); v == propertyID {
			delete(m, k)
			changed = true
		}
	}
	if !changed {
		return raw, false
	}
	if len(m) == 0 {
		return "{}", true
	}
	b, _ := json.Marshal(m)
	return string(b), true
}

// Views

const selectViewJoinConfig = `
	SELECT v.id, v.workspace_id, v.collection_id, v.name, v.slug, v.kind, v.position, v.created_by,
		COALESCE(vc.filters, '[]'), COALESCE(vc.sorts, '[]'), vc.group_by_property_id,
		COALESCE(vc.visible_property_ids, '[]'), vc.cover_property_id,
		COALESCE(vc.aggregations, '{}'), COALESCE(vc.view_options, '{}'),
		COALESCE(vc.row_height, 'compact'),
		COALESCE(vc.version, 1), v.created_at, v.updated_at, v.deleted_at
	FROM view v
	LEFT JOIN view_config vc ON vc.view_id = v.id`

func (s *Store) ListViews(ctx context.Context, workspaceID, collectionID string) ([]View, error) {
	query := selectViewJoinConfig + ` WHERE v.workspace_id = ? AND v.collection_id = ? AND v.deleted_at IS NULL ORDER BY v.position ASC, v.id ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var views []View
	for rows.Next() {
		v, err := scanView(rows)
		if err != nil {
			return nil, err
		}
		views = append(views, v)
	}
	return views, rows.Err()
}

func (s *Store) GetViewByID(ctx context.Context, workspaceID, viewID string) (View, error) {
	v, err := scanView(s.reader.QueryRowContext(ctx, selectViewJoinConfig+` WHERE v.workspace_id = ? AND v.id = ? AND v.deleted_at IS NULL;`, workspaceID, viewID))
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, ErrNotFound
	}
	return v, err
}

func (s *Store) GetViewBySlug(ctx context.Context, workspaceID, collectionID, slug string) (View, error) {
	v, err := scanView(s.reader.QueryRowContext(ctx, selectViewJoinConfig+` WHERE v.workspace_id = ? AND v.collection_id = ? AND v.slug = ? AND v.deleted_at IS NULL;`, workspaceID, collectionID, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return View{}, ErrNotFound
	}
	return v, err
}

func (s *Store) CreateView(ctx context.Context, workspaceID, collectionID, name, kind, createdBy string) (View, error) {
	if strings.TrimSpace(name) == "" {
		return View{}, errors.New("view name is required")
	}
	if !validViewKinds[kind] {
		return View{}, fmt.Errorf("invalid view kind %q", kind)
	}

	var v View
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)
		baseSlug := normalizeSlug(name, kind)
		slug := baseSlug
		for i := 2; i < 1000; i++ {
			var exists int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM view WHERE collection_id = ? AND slug = ? AND deleted_at IS NULL;`, collectionID, slug).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			slug = fmt.Sprintf("%s-%d", truncateSlugBase(baseSlug, 50), i)
		}

		var maxPos string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(position), '') FROM view WHERE collection_id = ? AND deleted_at IS NULL;`, collectionID).Scan(&maxPos); err != nil {
			return err
		}
		pos := keyBetween(maxPos, "")

		v = View{
			ID:                 ids.New(),
			WorkspaceID:        workspaceID,
			CollectionID:       collectionID,
			Name:               strings.TrimSpace(name),
			Slug:               slug,
			Kind:               kind,
			Position:           pos,
			CreatedBy:          createdBy,
			Filters:            "[]",
			Sorts:              "[]",
			VisiblePropertyIDs: "[]",
			Aggregations:       "{}",
			ViewOptions:        "{}",
			RowHeight:          "compact",
			ConfigVersion:      1,
			CreatedAt:          now,
			UpdatedAt:          now,
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO view (id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			v.ID, v.WorkspaceID, v.CollectionID, v.Name, v.Slug, v.Kind, v.Position, v.CreatedBy, nowStr, nowStr); err != nil {
			return err
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO view_config (view_id, workspace_id, filters, sorts, visible_property_ids, aggregations, view_options, row_height, version, updated_at)
			VALUES (?, ?, '[]', '[]', '[]', '{}', '{}', 'compact', 1, ?);`, v.ID, workspaceID, nowStr)
		return err
	})
	return v, err
}

type UpdateViewConfigInput struct {
	Filters            *string
	Sorts              *string
	GroupByPropertyID  *string
	ClearGroupBy       bool
	VisiblePropertyIDs *string
	CoverPropertyID    *string
	Aggregations       *string
	ViewOptions        *string
	RowHeight          *string
	Name               *string
}

func (s *Store) UpdateViewConfig(ctx context.Context, workspaceID, viewID string, in UpdateViewConfigInput, now time.Time) (View, error) {
	var updated View
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanView(tx.QueryRowContext(ctx, selectViewJoinConfig+` WHERE v.workspace_id = ? AND v.id = ? AND v.deleted_at IS NULL;`, workspaceID, viewID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
			cur.Name = strings.TrimSpace(*in.Name)
		}
		if in.Filters != nil {
			cur.Filters = *in.Filters
		}
		if in.Sorts != nil {
			cur.Sorts = *in.Sorts
		}
		if in.ClearGroupBy {
			cur.GroupByPropertyID = nil
		} else if in.GroupByPropertyID != nil {
			v := *in.GroupByPropertyID
			cur.GroupByPropertyID = &v
		}
		if in.VisiblePropertyIDs != nil {
			cur.VisiblePropertyIDs = *in.VisiblePropertyIDs
		}
		if in.CoverPropertyID != nil {
			v := *in.CoverPropertyID
			cur.CoverPropertyID = &v
		}
		if in.Aggregations != nil {
			v := strings.TrimSpace(*in.Aggregations)
			if v == "" {
				v = "{}"
			}
			cur.Aggregations = v
		}
		if in.ViewOptions != nil {
			v := strings.TrimSpace(*in.ViewOptions)
			if v == "" {
				v = "{}"
			}
			cur.ViewOptions = v
		}
		if in.RowHeight != nil && *in.RowHeight != "" {
			cur.RowHeight = *in.RowHeight
		}
		cur.ConfigVersion++
		cur.UpdatedAt = now.UTC()
		nowStr := formatTime(cur.UpdatedAt)

		if _, err := tx.ExecContext(ctx, `UPDATE view SET name = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`, cur.Name, nowStr, workspaceID, viewID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE view_config
			SET filters = ?, sorts = ?, group_by_property_id = ?, visible_property_ids = ?, cover_property_id = ?, aggregations = ?, view_options = ?, row_height = ?, version = ?, updated_at = ?
			WHERE view_id = ? AND workspace_id = ?;`,
			cur.Filters, cur.Sorts, nullStringPtr(cur.GroupByPropertyID), cur.VisiblePropertyIDs, nullStringPtr(cur.CoverPropertyID), cur.Aggregations, cur.ViewOptions, cur.RowHeight, cur.ConfigVersion, nowStr, viewID, workspaceID)
		updated = cur
		return err
	})
	return updated, err
}

// Rows & Values

// CreateCollectionRow atomically increments collection.row_seq, inserts a page (kind='row'),
// and writes initial row_values with typed sort projections.
func (s *Store) CreateCollectionRow(ctx context.Context, workspaceID, collectionID, title, actorID string, initialValues map[string]string, now time.Time) (CollectionRow, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	title = strings.TrimSpace(title)
	if title == "" {
		title = "Untitled"
	}

	var out CollectionRow
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(now)
		var rowSeq int
		var prefix, hostPageID string
		var ownerMemberID sql.NullString

		err := tx.QueryRowContext(ctx, `
			UPDATE collection
			SET row_seq = row_seq + 1, updated_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL
			RETURNING row_seq, row_id_prefix, page_id;`,
			nowStr, workspaceID, collectionID).Scan(&rowSeq, &prefix, &hostPageID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if err := tx.QueryRowContext(ctx, `SELECT owner_member_id FROM page WHERE workspace_id = ? AND id = ?;`, workspaceID, hostPageID).Scan(&ownerMemberID); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}
		var ownerPtr *string
		if ownerMemberID.Valid {
			v := ownerMemberID.String
			ownerPtr = &v
		}

		var maxOrder string
		if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(order_key), '') FROM page WHERE collection_id = ? AND kind = 'row' AND deleted_at IS NULL;`, collectionID).Scan(&maxOrder); err != nil {
			return err
		}
		orderKey := keyBetween(maxOrder, "")

		slugBase := strings.ToLower(fmt.Sprintf("%s-%03d", prefix, rowSeq))
		slug, err := uniquePageSlugTx(ctx, tx, workspaceID, slugBase, "")
		if err != nil {
			return err
		}

		rowPage := Page{
			ID:            ids.New(),
			WorkspaceID:   workspaceID,
			CollectionID:  &collectionID,
			OwnerMemberID: ownerPtr,
			Kind:          "row",
			Title:         title,
			Slug:          slug,
			Depth:         0,
			RowNumber:     &rowSeq,
			OrderKey:      orderKey,
			Version:       1,
			ACLEpoch:      1,
			CreatedBy:     actorID,
			UpdatedBy:     actorID,
			CreatedAt:     now.UTC(),
			UpdatedAt:     now.UTC(),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO page (
				id, workspace_id, collection_id, owner_member_id, kind, title, slug, depth,
				restricted, row_number, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, 'row', ?, ?, 0, ?, ?, ?, 1, 1, ?, ?, ?, ?);`,
			rowPage.ID, rowPage.WorkspaceID, collectionID, nullStringPtr(rowPage.OwnerMemberID),
			rowPage.Title, rowPage.Slug, s.boolParam(false), rowSeq, rowPage.OrderKey,
			rowPage.CreatedBy, rowPage.UpdatedBy, nowStr, nowStr); err != nil {
			return err
		}

		if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
				rowPage.ID, workspaceID, rowPage.Title); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A') WHERE id = ?;`, rowPage.ID); err != nil {
				return err
			}
		}

		// Load properties to validate & compute sort projections
		propRows, err := tx.QueryContext(ctx, `SELECT id, type, config FROM property WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL;`, workspaceID, collectionID)
		if err != nil {
			return err
		}
		type propMeta struct {
			typ string
			cfg string
		}
		propMetaMap := make(map[string]propMeta)
		var titlePropID string
		for propRows.Next() {
			var pid, ptype, pcfg string
			if err := propRows.Scan(&pid, &ptype, &pcfg); err != nil {
				_ = propRows.Close()
				return err
			}
			propMetaMap[pid] = propMeta{typ: ptype, cfg: pcfg}
			if ptype == "title" {
				titlePropID = pid
			}
		}
		if err := propRows.Close(); err != nil {
			return err
		}

		valuesMap := make(map[string]RowCellValue)
		if titlePropID != "" {
			if _, has := initialValues[titlePropID]; !has {
				if initialValues == nil {
					initialValues = make(map[string]string)
				}
				encoded, _ := json.Marshal(title)
				initialValues[titlePropID] = string(encoded)
			}
		}

		for pid, rawVal := range initialValues {
			pm, ok := propMetaMap[pid]
			if !ok {
				continue
			}
			if rawVal == "" {
				rawVal = "null"
			}
			var st, sn, sts any
			if pm.typ == "relation" {
				targets := parseRelationTargetIDs(rawVal)
				syncedPropID := parseRelationConfigSyncedPropID(pm.cfg)
				if err := s.SyncRowRelationsTx(ctx, tx, workspaceID, rowPage.ID, pid, targets, syncedPropID, now); err != nil {
					return err
				}
				stPtr, err := s.resolveRelationSortTextTx(ctx, tx, workspaceID, targets)
				if err != nil {
					return err
				}
				if stPtr != nil {
					st = *stPtr
				}
			} else {
				st, sn, sts = computeSortProjectionsWithConfig(pm.typ, pm.cfg, rawVal)
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?);`,
				workspaceID, rowPage.ID, pid, rawVal, st, sn, sts, nowStr); err != nil {
				return err
			}
			valuesMap[pid] = RowCellValue{
				PropertyID: pid,
				Value:      rawVal,
				SortText:   toNullStringPtr(st),
				SortNum:    toNullFloatPtr(sn),
				SortTS:     toNullStringPtr(sts),
				Version:    1,
				UpdatedAt:  now.UTC(),
			}
		}

		if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, rowPage.ID, rowPage.Title); err != nil {
			return err
		}

		out = CollectionRow{
			Page:    rowPage,
			RowCode: fmt.Sprintf("%s-%03d", prefix, rowSeq),
			Values:  valuesMap,
		}
		return nil
	})
	return out, err
}

func (s *Store) ListCollectionRows(ctx context.Context, workspaceID, collectionID, afterOrderKey, afterID string, limit int) ([]CollectionRow, bool, string, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}

	var prefix string
	if err := s.reader.QueryRowContext(ctx, `SELECT row_id_prefix FROM collection WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, collectionID).Scan(&prefix); errors.Is(err, sql.ErrNoRows) {
		return nil, false, "", ErrNotFound
	} else if err != nil {
		return nil, false, "", err
	}

	var rows *sql.Rows
	var err error
	if afterOrderKey != "" {
		rows, err = s.reader.QueryContext(ctx, selectPageColumns+`
			WHERE collection_id = ? AND kind = 'row' AND deleted_at IS NULL
			AND (order_key > ? OR (order_key = ? AND id > ?))
			ORDER BY order_key ASC, id ASC LIMIT ?;`,
			collectionID, afterOrderKey, afterOrderKey, afterID, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, selectPageColumns+`
			WHERE collection_id = ? AND kind = 'row' AND deleted_at IS NULL
			ORDER BY order_key ASC, id ASC LIMIT ?;`,
			collectionID, limit+1)
	}
	if err != nil {
		return nil, false, "", err
	}
	defer rows.Close()

	var pages []Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, false, "", err
		}
		pages = append(pages, p)
	}
	if err := rows.Err(); err != nil {
		return nil, false, "", err
	}

	hasMore := len(pages) > limit
	if hasMore {
		pages = pages[:limit]
	}

	if len(pages) == 0 {
		return nil, false, "", nil
	}

	rowIDs := make([]string, len(pages))
	rowByID := make(map[string]*CollectionRow, len(pages))
	result := make([]CollectionRow, len(pages))
	for i, p := range pages {
		rowNum := 0
		if p.RowNumber != nil {
			rowNum = *p.RowNumber
		}
		result[i] = CollectionRow{
			Page:    p,
			RowCode: fmt.Sprintf("%s-%03d", prefix, rowNum),
			Values:  make(map[string]RowCellValue),
		}
		rowIDs[i] = p.ID
		rowByID[p.ID] = &result[i]
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(rowIDs)), ",")
	args := make([]any, 0, len(rowIDs)+1)
	args = append(args, workspaceID)
	for _, id := range rowIDs {
		args = append(args, id)
	}

	// #nosec G202 -- IN placeholders derive from slice length; every ID is bound via ?
	vRows, err := s.reader.QueryContext(ctx, `
		SELECT row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at
		FROM row_values
		WHERE workspace_id = ? AND row_page_id IN (`+placeholders+`);`, args...)
	if err != nil {
		return nil, false, "", err
	}
	defer vRows.Close()

	for vRows.Next() {
		var rowPageID string
		var updAt SQLTime
		var cv RowCellValue
		var st, sts sql.NullString
		var sn sql.NullFloat64
		if err := vRows.Scan(&rowPageID, &cv.PropertyID, &cv.Value, &st, &sn, &sts, &cv.Version, &updAt); err != nil {
			return nil, false, "", err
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
		cv.UpdatedAt = updAt.Time()
		if target, ok := rowByID[rowPageID]; ok {
			target.Values[cv.PropertyID] = cv
		}
	}
	if err := vRows.Err(); err != nil {
		return nil, false, "", err
	}

	var nextCursor string
	if hasMore {
		last := pages[len(pages)-1]
		nextCursor = ids.EncodeCursor(last.OrderKey, last.ID)
	}
	return result, hasMore, nextCursor, nil
}

// SetRowValues updates cell values for a row page with per-property optimistic version checks.
func (s *Store) SetRowValues(ctx context.Context, workspaceID, rowPageID, actorID string, patches []RowValuePatch, now time.Time) (int64, map[string]RowCellValue, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var newPageVersion int64
	updatedCells := make(map[string]RowCellValue, len(patches))

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		rowPage, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND kind = 'row' AND deleted_at IS NULL;`, workspaceID, rowPageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if rowPage.CollectionID == nil {
			return ErrNotFound
		}

		nowStr := formatTime(now)
		newTitle := rowPage.Title
		titleChanged := false

		for _, patch := range patches {
			var ptype, pcfg string
			err := tx.QueryRowContext(ctx, `SELECT type, config FROM property WHERE workspace_id = ? AND collection_id = ? AND id = ? AND deleted_at IS NULL;`,
				workspaceID, *rowPage.CollectionID, patch.PropertyID).Scan(&ptype, &pcfg)
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: property %s not found", ErrNotFound, patch.PropertyID)
			}
			if err != nil {
				return err
			}

			var curVersion int64
			err = tx.QueryRowContext(ctx, `SELECT version FROM row_values WHERE row_page_id = ? AND property_id = ?;`, rowPageID, patch.PropertyID).Scan(&curVersion)
			exists := true
			if errors.Is(err, sql.ErrNoRows) {
				exists = false
				curVersion = 0
			} else if err != nil {
				return err
			}

			if patch.ExpectedVersion != nil && curVersion != *patch.ExpectedVersion {
				return fmt.Errorf("%w: property %s version expected %d, got %d", ErrConflict, patch.PropertyID, *patch.ExpectedVersion, curVersion)
			}

			rawVal := patch.Value
			if strings.TrimSpace(rawVal) == "" {
				rawVal = "null"
			}
			var st, sn, sts any
			if ptype == "relation" {
				targets := parseRelationTargetIDs(rawVal)
				syncedPropID := parseRelationConfigSyncedPropID(pcfg)
				if err := s.SyncRowRelationsTx(ctx, tx, workspaceID, rowPageID, patch.PropertyID, targets, syncedPropID, now); err != nil {
					return err
				}
				stPtr, err := s.resolveRelationSortTextTx(ctx, tx, workspaceID, targets)
				if err != nil {
					return err
				}
				if stPtr != nil {
					st = *stPtr
				}
			} else {
				st, sn, sts = computeSortProjectionsWithConfig(ptype, pcfg, rawVal)
			}
			nextVer := curVersion + 1

			if exists {
				if _, err := tx.ExecContext(ctx, `UPDATE row_values SET value = ?, sort_text = ?, sort_num = ?, sort_ts = ?, version = ?, updated_at = ?
					WHERE row_page_id = ? AND property_id = ?;`,
					rawVal, st, sn, sts, nextVer, nowStr, rowPageID, patch.PropertyID); err != nil {
					return err
				}
			} else {
				if _, err := tx.ExecContext(ctx, `INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
					workspaceID, rowPageID, patch.PropertyID, rawVal, st, sn, sts, nextVer, nowStr); err != nil {
					return err
				}
			}

			if ptype == "title" {
				var sTitle string
				if err := json.Unmarshal([]byte(rawVal), &sTitle); err == nil && strings.TrimSpace(sTitle) != "" {
					newTitle = strings.TrimSpace(sTitle)
					titleChanged = true
				}
			}

			updatedCells[patch.PropertyID] = RowCellValue{
				PropertyID: patch.PropertyID,
				Value:      rawVal,
				SortText:   toNullStringPtr(st),
				SortNum:    toNullFloatPtr(sn),
				SortTS:     toNullStringPtr(sts),
				Version:    nextVer,
				UpdatedAt:  now.UTC(),
			}
		}

		newPageVersion = int64(rowPage.Version) + 1
		if titleChanged {
			if _, err := tx.ExecContext(ctx, `UPDATE page SET title = ?, version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
				newTitle, newPageVersion, actorID, nowStr, workspaceID, rowPageID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE page SET version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
				newPageVersion, actorID, nowStr, workspaceID, rowPageID); err != nil {
				return err
			}
		}
		if rowPage.ArchivedAt == nil {
			if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, rowPageID, newTitle); err != nil {
				return err
			}
		}
		return nil
	})
	return newPageVersion, updatedCells, err
}

const maxRowFTSSearchBytes = 16 * 1024

func (s *Store) collectRowValuesSearchTextTx(ctx context.Context, tx *sql.Tx, workspaceID, rowPageID string) (string, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT p.type, p.name, p.config, rv.value
		FROM row_values rv
		JOIN property p ON p.id = rv.property_id AND p.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = ? AND rv.row_page_id = ? AND p.deleted_at IS NULL
		ORDER BY p.position ASC, p.id ASC;`, workspaceID, rowPageID)
	if err != nil {
		return "", err
	}
	type rawCell struct {
		ptype, pname, pcfg, rawVal string
	}
	var cells []rawCell
	for rows.Next() {
		var c rawCell
		if serr := rows.Scan(&c.ptype, &c.pname, &c.pcfg, &c.rawVal); serr != nil {
			_ = rows.Close()
			return "", serr
		}
		cells = append(cells, c)
	}
	if cerr := rows.Close(); cerr != nil {
		return "", cerr
	}
	if err := rows.Err(); err != nil {
		return "", err
	}

	var parts []string
	for _, c := range cells {
		if c.ptype == "title" ||
			c.ptype == "created_time" || c.ptype == "created_by" ||
			c.ptype == "last_edited_time" || c.ptype == "last_edited_by" ||
			c.ptype == "rollup" || c.ptype == "formula" {
			continue
		}
		raw := strings.TrimSpace(c.rawVal)
		if raw == "" || raw == "null" {
			continue
		}
		switch c.ptype {
		case "multi_select":
			labels := resolveMultiSelectLabels(c.pcfg, raw)
			if len(labels) > 0 {
				parts = append(parts, strings.Join(labels, " "))
			}
			continue
		case "files":
			names := extractFileRefNames(raw)
			if len(names) > 0 {
				parts = append(parts, strings.Join(names, " "))
			}
			continue
		case "relation":
			targets := parseRelationTargetIDs(raw)
			if len(targets) > 0 {
				if stPtr, err := s.resolveRelationSortTextTx(ctx, tx, workspaceID, targets); err == nil && stPtr != nil && *stPtr != "" {
					parts = append(parts, *stPtr)
				}
			}
			continue
		case "date":
			if start, end := parseDateRangeJSON(raw); start != "" || end != "" {
				if start != "" {
					parts = append(parts, start)
				}
				if end != "" && end != start {
					parts = append(parts, end)
				}
				continue
			}
		}

		var strVal string
		if strings.HasPrefix(raw, `"`) {
			if err := json.Unmarshal([]byte(raw), &strVal); err != nil {
				strVal = strings.Trim(raw, `"`)
			}
		} else if c.ptype == "person" {
			var pMap map[string]any
			if json.Unmarshal([]byte(raw), &pMap) == nil {
				if uid, ok := pMap["user_id"].(string); ok && uid != "" {
					strVal = uid
				} else if id, ok := pMap["id"].(string); ok && id != "" {
					strVal = id
				}
			}
		} else {
			strVal = raw
		}
		strVal = strings.TrimSpace(strVal)
		if strVal == "" {
			continue
		}
		switch c.ptype {
		case "checkbox":
			if strVal == "true" && strings.TrimSpace(c.pname) != "" {
				parts = append(parts, strings.TrimSpace(c.pname))
			}
		case "select", "status":
			resolved := strVal
			var cfg struct {
				Options []struct {
					ID    string `json:"id"`
					Label string `json:"label"`
				} `json:"options"`
			}
			if json.Unmarshal([]byte(c.pcfg), &cfg) == nil {
				for _, opt := range cfg.Options {
					if strings.EqualFold(opt.ID, strVal) || strings.EqualFold(opt.Label, strVal) {
						if strings.TrimSpace(opt.Label) != "" {
							resolved = strings.TrimSpace(opt.Label)
						}
						break
					}
				}
			}
			parts = append(parts, resolved)
		case "person":
			var disp string
			if err := tx.QueryRowContext(ctx, `SELECT display_name FROM app_user WHERE id = ?;`, strVal).Scan(&disp); err == nil && strings.TrimSpace(disp) != "" {
				parts = append(parts, strings.TrimSpace(disp))
			}
		default:
			parts = append(parts, strVal)
		}
	}

	joined := strings.Join(parts, " ")
	if len(joined) > maxRowFTSSearchBytes {
		joined = joined[:maxRowFTSSearchBytes]
	}
	return joined, nil
}

func (s *Store) upsertRowPageFTSTx(ctx context.Context, tx *sql.Tx, workspaceID, rowPageID, title string) error {
	rowBody, err := s.collectRowValuesSearchTextTx(ctx, tx, workspaceID, rowPageID)
	if err != nil {
		return err
	}
	if s.isPostgres() {
		_, err := tx.ExecContext(ctx, `
			UPDATE page
			SET search = setweight(to_tsvector('english', coalesce(?, '')), 'A') || setweight(to_tsvector('english', coalesce(?, '')), 'B')
			WHERE workspace_id = ? AND id = ?;`,
			title, rowBody, workspaceID, rowPageID)
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE page_id = ?;`, rowPageID); err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, ?);`,
		rowPageID, workspaceID, title, rowBody)
	return err
}

func (s *Store) reindexCollectionRowsFTSTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID string) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, title FROM page
		WHERE workspace_id = ? AND collection_id = ? AND kind = 'row' AND deleted_at IS NULL AND archived_at IS NULL;`,
		workspaceID, collectionID)
	if err != nil {
		return err
	}
	type rowTarget struct {
		id, title string
	}
	var targets []rowTarget
	for rows.Next() {
		var rt rowTarget
		if serr := rows.Scan(&rt.id, &rt.title); serr != nil {
			_ = rows.Close()
			return serr
		}
		targets = append(targets, rt)
	}
	if cerr := rows.Close(); cerr != nil {
		return cerr
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, rt := range targets {
		if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, rt.id, rt.title); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) DeleteViewSoft(ctx context.Context, workspaceID, viewID string, now time.Time) error {
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var collID string
		if err := tx.QueryRowContext(ctx, `SELECT collection_id FROM view WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, viewID).Scan(&collID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}
		var cnt int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM view WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL;`, workspaceID, collID).Scan(&cnt); err != nil {
			return err
		}
		if cnt <= 1 {
			return fmt.Errorf("%w: cannot delete the last view", ErrConflict)
		}
		_, err := tx.ExecContext(ctx, `UPDATE view SET deleted_at = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, nowStr, workspaceID, viewID)
		return err
	})
}

func (s *Store) GetPropertyByID(ctx context.Context, workspaceID, propertyID string) (Property, error) {
	var p Property
	var createdAt, updatedAt SQLTime
	var del SQLNullTime
	err := s.reader.QueryRowContext(ctx, `SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
		FROM property WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, propertyID).Scan(
		&p.ID, &p.WorkspaceID, &p.CollectionID, &p.Name, &p.Type, &p.Config, &p.Position, &createdAt, &updatedAt, &del)
	if errors.Is(err, sql.ErrNoRows) {
		return Property{}, ErrNotFound
	}
	if err != nil {
		return Property{}, err
	}
	p.CreatedAt = createdAt.Time()
	p.UpdatedAt = updatedAt.Time()
	return p, nil
}

// ListUserAssignedTasks returns live collection rows assigned to userID via a 'person' property for Home "My Tasks".
func (s *Store) ListUserAssignedTasks(ctx context.Context, workspaceID, userID string, limit int) ([]AssignedTask, error) {
	if limit <= 0 {
		limit = 20
	}
	dueExpr := `COALESCE((
				SELECT rv_d.sort_ts FROM row_values rv_d
				JOIN property pr_d ON pr_d.id = rv_d.property_id
				WHERE rv_d.row_page_id = p.id AND pr_d.type = 'date' AND pr_d.deleted_at IS NULL
				LIMIT 1
			), '')`
	if s.isPostgres() {
		dueExpr = `COALESCE((
				SELECT rv_d.sort_ts::text FROM row_values rv_d
				JOIN property pr_d ON pr_d.id = rv_d.property_id
				WHERE rv_d.row_page_id = p.id AND pr_d.type = 'date' AND pr_d.deleted_at IS NULL
				LIMIT 1
			), '')`
	}
	// #nosec G202 -- dueExpr is a constant dialect-selected SQL expression; all values bound via ?
	query := `
		SELECT p.id, c.row_id_prefix, COALESCE(p.row_number, 0), p.title, p.slug, c.id, p.updated_at,
			COALESCE((
				SELECT rv_s.sort_text FROM row_values rv_s
				JOIN property pr_s ON pr_s.id = rv_s.property_id
				WHERE rv_s.row_page_id = p.id AND pr_s.type = 'status' AND pr_s.deleted_at IS NULL
				LIMIT 1
			), '') AS status_val,
			COALESCE((
				SELECT rv_p.sort_text FROM row_values rv_p
				JOIN property pr_p ON pr_p.id = rv_p.property_id
				WHERE rv_p.row_page_id = p.id AND pr_p.type = 'select' AND lower(pr_p.name) = 'priority' AND pr_p.deleted_at IS NULL
				LIMIT 1
			), '') AS priority_val,
			` + dueExpr + ` AS due_val
		FROM row_values rv
		JOIN property pr ON pr.id = rv.property_id
		JOIN page p ON p.id = rv.row_page_id
		JOIN collection c ON c.id = p.collection_id
		WHERE rv.workspace_id = ? AND pr.type = 'person' AND pr.deleted_at IS NULL
			AND rv.sort_text = ? AND p.kind = 'row' AND p.deleted_at IS NULL AND p.archived_at IS NULL
			AND c.deleted_at IS NULL
		ORDER BY p.updated_at DESC
		LIMIT ?;`

	rows, err := s.reader.QueryContext(ctx, query, workspaceID, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var tasks []AssignedTask
	for rows.Next() {
		var t AssignedTask
		var prefix string
		var rowNum int
		var updatedAt SQLTime
		if err := rows.Scan(&t.RowPageID, &prefix, &rowNum, &t.Title, &t.Slug, &t.CollectionID, &updatedAt, &t.Status, &t.Priority, &t.DueDate); err != nil {
			return nil, err
		}
		t.RowCode = fmt.Sprintf("%s-%03d", prefix, rowNum)
		t.UpdatedAt = updatedAt.Time()
		tasks = append(tasks, t)
	}
	return tasks, rows.Err()
}

func computeSortProjectionsWithConfig(propType, propConfig, rawJSON string) (sortText any, sortNum any, sortTS any) {
	var parsed any
	if err := json.Unmarshal([]byte(rawJSON), &parsed); err != nil || parsed == nil {
		return nil, nil, nil
	}

	switch propType {
	case "title", "text", "url", "email", "phone":
		if s, ok := parsed.(string); ok && s != "" {
			return strings.ToLower(s), nil, nil
		}
	case "select", "status":
		switch v := parsed.(type) {
		case string:
			if v != "" {
				return v, nil, nil
			}
		case map[string]any:
			if id, ok := v["id"].(string); ok && id != "" {
				return id, nil, nil
			}
			if label, ok := v["label"].(string); ok && label != "" {
				return label, nil, nil
			}
		}
	case "multi_select":
		labels := resolveMultiSelectLabels(propConfig, rawJSON)
		if len(labels) > 0 {
			return strings.Join(labels, ", "), nil, nil
		}
	case "files":
		names := extractFileRefNames(rawJSON)
		if len(names) > 0 {
			return strings.Join(names, ", "), nil, nil
		}
	case "person":
		switch v := parsed.(type) {
		case string:
			if v != "" {
				return v, nil, nil
			}
		case map[string]any:
			if uid, ok := v["user_id"].(string); ok && uid != "" {
				return uid, nil, nil
			}
			if id, ok := v["id"].(string); ok && id != "" {
				return id, nil, nil
			}
		}
	case "number":
		switch v := parsed.(type) {
		case float64:
			return nil, v, nil
		case string:
			if f, err := strconv.ParseFloat(v, 64); err == nil {
				return nil, f, nil
			}
		}
	case "checkbox":
		if b, ok := parsed.(bool); ok {
			if b {
				return "1", 1.0, nil
			}
			return "0", 0.0, nil
		}
	case "date":
		switch v := parsed.(type) {
		case string:
			if s := strings.TrimSpace(v); s != "" {
				return s, nil, s
			}
		case map[string]any:
			start, _ := v["start"].(string)
			end, _ := v["end"].(string)
			start = strings.TrimSpace(start)
			end = strings.TrimSpace(end)
			if start != "" {
				st := start
				if end != "" {
					st = start + ".." + end
				}
				return st, nil, start
			}
			if end != "" {
				return end, nil, end
			}
		}
	case "created_time", "created_by", "last_edited_time", "last_edited_by", "relation", "rollup", "formula":
		return nil, nil, nil
	}
	return nil, nil, nil
}

func resolveMultiSelectLabels(propConfig, rawJSON string) []string {
	var arr []any
	if err := json.Unmarshal([]byte(rawJSON), &arr); err != nil || len(arr) == 0 {
		return nil
	}
	optLabelByKey := make(map[string]string)
	if strings.TrimSpace(propConfig) != "" {
		var cfg struct {
			Options []struct {
				ID    string `json:"id"`
				Label string `json:"label"`
			} `json:"options"`
		}
		if json.Unmarshal([]byte(propConfig), &cfg) == nil {
			for _, opt := range cfg.Options {
				lbl := strings.TrimSpace(opt.Label)
				if lbl == "" {
					lbl = strings.TrimSpace(opt.ID)
				}
				if opt.ID != "" {
					optLabelByKey[strings.ToLower(strings.TrimSpace(opt.ID))] = lbl
				}
				if opt.Label != "" {
					optLabelByKey[strings.ToLower(strings.TrimSpace(opt.Label))] = lbl
				}
			}
		}
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		var key, fallback string
		switch v := item.(type) {
		case string:
			key = strings.TrimSpace(v)
			fallback = key
		case map[string]any:
			if id, ok := v["id"].(string); ok && strings.TrimSpace(id) != "" {
				key = strings.TrimSpace(id)
			}
			if lbl, ok := v["label"].(string); ok && strings.TrimSpace(lbl) != "" {
				fallback = strings.TrimSpace(lbl)
				if key == "" {
					key = fallback
				}
			} else {
				fallback = key
			}
		}
		if key == "" {
			continue
		}
		if lbl, ok := optLabelByKey[strings.ToLower(key)]; ok && lbl != "" {
			out = append(out, lbl)
		} else if fallback != "" {
			out = append(out, fallback)
		}
	}
	return out
}

func extractFileRefNames(rawJSON string) []string {
	var arr []any
	if err := json.Unmarshal([]byte(rawJSON), &arr); err != nil || len(arr) == 0 {
		return nil
	}
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		switch v := item.(type) {
		case map[string]any:
			for _, k := range []string{"name", "file_name", "title", "id"} {
				if s, ok := v[k].(string); ok && strings.TrimSpace(s) != "" {
					out = append(out, strings.TrimSpace(s))
					break
				}
			}
		case string:
			if s := strings.TrimSpace(v); s != "" {
				out = append(out, s)
			}
		}
	}
	return out
}

func parseDateRangeJSON(rawJSON string) (start, end string) {
	var m map[string]any
	if err := json.Unmarshal([]byte(rawJSON), &m); err != nil || m == nil {
		return "", ""
	}
	if s, ok := m["start"].(string); ok {
		start = strings.TrimSpace(s)
	}
	if e, ok := m["end"].(string); ok {
		end = strings.TrimSpace(e)
	}
	return start, end
}

func parseRelationConfigSyncedPropID(cfgJSON string) string {
	var cfg struct {
		SyncedPropertyID string `json:"synced_property_id"`
	}
	if strings.TrimSpace(cfgJSON) != "" {
		_ = json.Unmarshal([]byte(cfgJSON), &cfg)
	}
	return strings.TrimSpace(cfg.SyncedPropertyID)
}

func parseRelationTargetIDs(rawJSON string) []string {
	trimmed := strings.TrimSpace(rawJSON)
	if trimmed == "" || trimmed == "null" {
		return nil
	}
	var arr []any
	if err := json.Unmarshal([]byte(trimmed), &arr); err != nil {
		return nil
	}
	seen := make(map[string]bool, len(arr))
	out := make([]string, 0, len(arr))
	for _, item := range arr {
		var id string
		switch v := item.(type) {
		case string:
			id = strings.TrimSpace(v)
		case map[string]any:
			if s, ok := v["id"].(string); ok {
				id = strings.TrimSpace(s)
			}
		}
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func (s *Store) resolveRelationSortTextTx(ctx context.Context, tx *sql.Tx, workspaceID string, targetIDs []string) (*string, error) {
	if len(targetIDs) == 0 {
		return nil, nil
	}
	titleByID := make(map[string]string, len(targetIDs))
	for _, chunk := range chunkStrings(targetIDs, 500) {
		ph, args := inClauseArgs(chunk)
		qArgs := append([]any{workspaceID}, args...)
		// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized IDs
		rows, err := tx.QueryContext(ctx, s.rebind(`SELECT id, title FROM page WHERE workspace_id = ? AND deleted_at IS NULL AND id IN (`+ph+`);`), qArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var id, title string
			if serr := rows.Scan(&id, &title); serr != nil {
				_ = rows.Close()
				return nil, serr
			}
			titleByID[id] = strings.TrimSpace(title)
		}
		if cerr := rows.Close(); cerr != nil {
			return nil, cerr
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, rerr
		}
	}
	titles := make([]string, 0, len(targetIDs))
	for _, tid := range targetIDs {
		if t := titleByID[tid]; t != "" {
			titles = append(titles, t)
		}
	}
	if len(titles) == 0 {
		return nil, nil
	}
	joined := strings.Join(titles, ", ")
	return &joined, nil
}

func toNullStringPtr(v any) *string {
	if s, ok := v.(string); ok {
		return &s
	}
	return nil
}

func toNullFloatPtr(v any) *float64 {
	if f, ok := v.(float64); ok {
		return &f
	}
	return nil
}

func scanCollection(row rowScanner) (Collection, error) {
	var c Collection
	var createdAt, updatedAt SQLTime
	var deleted SQLNullTime
	if err := row.Scan(&c.ID, &c.WorkspaceID, &c.PageID, &c.Name, &c.SchemaVersion, &c.RowIDPrefix, &c.RowSeq, &createdAt, &updatedAt, &deleted); err != nil {
		return Collection{}, err
	}
	c.CreatedAt = createdAt.Time()
	c.UpdatedAt = updatedAt.Time()
	c.DeletedAt = deleted.Ptr()
	return c, nil
}

func scanProperty(row rowScanner) (Property, error) {
	var p Property
	var createdAt, updatedAt SQLTime
	var deleted SQLNullTime
	if err := row.Scan(&p.ID, &p.WorkspaceID, &p.CollectionID, &p.Name, &p.Type, &p.Config, &p.Position, &createdAt, &updatedAt, &deleted); err != nil {
		return Property{}, err
	}
	p.CreatedAt = createdAt.Time()
	p.UpdatedAt = updatedAt.Time()
	p.DeletedAt = deleted.Ptr()
	return p, nil
}

func scanView(row rowScanner) (View, error) {
	var v View
	var groupBy, cover sql.NullString
	var createdAt, updatedAt SQLTime
	var deleted SQLNullTime
	if err := row.Scan(
		&v.ID, &v.WorkspaceID, &v.CollectionID, &v.Name, &v.Slug, &v.Kind, &v.Position, &v.CreatedBy,
		&v.Filters, &v.Sorts, &groupBy, &v.VisiblePropertyIDs, &cover, &v.Aggregations, &v.ViewOptions, &v.RowHeight,
		&v.ConfigVersion, &createdAt, &updatedAt, &deleted,
	); err != nil {
		return View{}, err
	}
	if strings.TrimSpace(v.Aggregations) == "" {
		v.Aggregations = "{}"
	}
	if strings.TrimSpace(v.ViewOptions) == "" {
		v.ViewOptions = "{}"
	}
	if groupBy.Valid {
		val := groupBy.String
		v.GroupByPropertyID = &val
	}
	if cover.Valid {
		val := cover.String
		v.CoverPropertyID = &val
	}
	v.CreatedAt = createdAt.Time()
	v.UpdatedAt = updatedAt.Time()
	v.DeletedAt = deleted.Ptr()
	return v, nil
}

// SyncRowRelationsTx replaces row_relation links for (sourceRowPageID, propertyID), validates
// target row pages exist in workspaceID, and maintains reverse links and row_values when
// syncedPropertyID is configured for 2-way relation sync.
func (s *Store) SyncRowRelationsTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID, sourceRowPageID, propertyID string,
	targetRowPageIDs []string,
	syncedPropertyID string,
	now time.Time,
) error {
	if workspaceID == "" || sourceRowPageID == "" || propertyID == "" {
		return errors.New("workspace_id, source_row_page_id, and property_id are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	seen := make(map[string]bool, len(targetRowPageIDs))
	targets := make([]string, 0, len(targetRowPageIDs))
	for _, tid := range targetRowPageIDs {
		tid = strings.TrimSpace(tid)
		if tid == "" || seen[tid] {
			continue
		}
		seen[tid] = true
		targets = append(targets, tid)
	}

	if len(targets) > 0 {
		foundTargets := make(map[string]bool, len(targets))
		for _, chunk := range chunkStrings(targets, 500) {
			ph, args := inClauseArgs(chunk)
			qArgs := append([]any{workspaceID}, args...)
			// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized IDs
			rows, err := tx.QueryContext(ctx, s.rebind(`SELECT id FROM page WHERE workspace_id = ? AND kind = 'row' AND deleted_at IS NULL AND id IN (`+ph+`);`), qArgs...)
			if err != nil {
				return err
			}
			for rows.Next() {
				var id string
				if serr := rows.Scan(&id); serr != nil {
					_ = rows.Close()
					return serr
				}
				foundTargets[id] = true
			}
			if cerr := rows.Close(); cerr != nil {
				return cerr
			}
			if rerr := rows.Err(); rerr != nil {
				return rerr
			}
		}
		for _, tid := range targets {
			if !foundTargets[tid] {
				return fmt.Errorf("%w: target row page %s not found", ErrNotFound, tid)
			}
		}
	}

	var oldTargets []string
	if syncedPropertyID != "" {
		oldRows, err := tx.QueryContext(ctx, s.rebind(`
			SELECT target_row_page_id
			FROM row_relation
			WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ?
			ORDER BY position ASC, target_row_page_id ASC;`),
			workspaceID, sourceRowPageID, propertyID)
		if err != nil {
			return err
		}
		for oldRows.Next() {
			var tid string
			if serr := oldRows.Scan(&tid); serr != nil {
				_ = oldRows.Close()
				return serr
			}
			oldTargets = append(oldTargets, tid)
		}
		if cerr := oldRows.Close(); cerr != nil {
			return cerr
		}
		if rerr := oldRows.Err(); rerr != nil {
			return rerr
		}
	}

	if _, err := tx.ExecContext(ctx, s.rebind(`DELETE FROM row_relation WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ?;`),
		workspaceID, sourceRowPageID, propertyID); err != nil {
		return err
	}
	for pos, tid := range targets {
		if _, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO row_relation (workspace_id, source_row_page_id, property_id, target_row_page_id, position, created_at)
			VALUES (?, ?, ?, ?, ?, ?);`),
			workspaceID, sourceRowPageID, propertyID, tid, pos, nowStr); err != nil {
			return err
		}
	}

	if syncedPropertyID == "" {
		return nil
	}

	var revCollID, revType string
	err := tx.QueryRowContext(ctx, s.rebind(`
		SELECT collection_id, type
		FROM property
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
		workspaceID, syncedPropertyID).Scan(&revCollID, &revType)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err != nil {
		return err
	}
	if revType != "relation" {
		return nil
	}

	oldSet := make(map[string]bool, len(oldTargets))
	for _, id := range oldTargets {
		oldSet[id] = true
	}
	newSet := make(map[string]bool, len(targets))
	for _, id := range targets {
		newSet[id] = true
	}

	affectedRevRows := make([]string, 0)
	affectedSeen := make(map[string]bool)

	for _, oldTID := range oldTargets {
		if newSet[oldTID] {
			continue
		}
		if oldTID == sourceRowPageID && syncedPropertyID == propertyID {
			continue
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`
			DELETE FROM row_relation
			WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ? AND target_row_page_id = ?;`),
			workspaceID, oldTID, syncedPropertyID, sourceRowPageID); err != nil {
			return err
		}
		if !affectedSeen[oldTID] {
			affectedSeen[oldTID] = true
			affectedRevRows = append(affectedRevRows, oldTID)
		}
	}

	for _, newTID := range targets {
		if oldSet[newTID] {
			continue
		}
		if newTID == sourceRowPageID && syncedPropertyID == propertyID {
			continue
		}
		var targetRowCollID sql.NullString
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT collection_id FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
			workspaceID, newTID).Scan(&targetRowCollID); err != nil {
			return err
		}
		if !targetRowCollID.Valid || targetRowCollID.String != revCollID {
			continue
		}
		var exists int
		err := tx.QueryRowContext(ctx, s.rebind(`
			SELECT 1 FROM row_relation
			WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ? AND target_row_page_id = ?;`),
			workspaceID, newTID, syncedPropertyID, sourceRowPageID).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			var nextPos int
			if err := tx.QueryRowContext(ctx, s.rebind(`
				SELECT COALESCE(MAX(position), -1) + 1
				FROM row_relation
				WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ?;`),
				workspaceID, newTID, syncedPropertyID).Scan(&nextPos); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`
				INSERT INTO row_relation (workspace_id, source_row_page_id, property_id, target_row_page_id, position, created_at)
				VALUES (?, ?, ?, ?, ?, ?);`),
				workspaceID, newTID, syncedPropertyID, sourceRowPageID, nextPos, nowStr); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		if !affectedSeen[newTID] {
			affectedSeen[newTID] = true
			affectedRevRows = append(affectedRevRows, newTID)
		}
	}

	for _, revRowID := range affectedRevRows {
		revRows, err := tx.QueryContext(ctx, s.rebind(`
			SELECT target_row_page_id
			FROM row_relation
			WHERE workspace_id = ? AND source_row_page_id = ? AND property_id = ?
			ORDER BY position ASC, target_row_page_id ASC;`),
			workspaceID, revRowID, syncedPropertyID)
		if err != nil {
			return err
		}
		revTargets := make([]string, 0)
		for revRows.Next() {
			var tid string
			if serr := revRows.Scan(&tid); serr != nil {
				_ = revRows.Close()
				return serr
			}
			revTargets = append(revTargets, tid)
		}
		if cerr := revRows.Close(); cerr != nil {
			return cerr
		}
		if rerr := revRows.Err(); rerr != nil {
			return rerr
		}

		valBytes, err := json.Marshal(revTargets)
		if err != nil {
			return err
		}
		sortText, err := s.resolveRelationSortTextTx(ctx, tx, workspaceID, revTargets)
		if err != nil {
			return err
		}
		var stAny any
		if sortText != nil {
			stAny = *sortText
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at)
			VALUES (?, ?, ?, ?, ?, NULL, NULL, 1, ?)
			ON CONFLICT (row_page_id, property_id) DO UPDATE SET
				value = excluded.value,
				sort_text = excluded.sort_text,
				sort_num = NULL,
				sort_ts = NULL,
				version = row_values.version + 1,
				updated_at = excluded.updated_at;`),
			workspaceID, revRowID, syncedPropertyID, string(valBytes), stAny, nowStr); err != nil {
			return err
		}
		var revTitle string
		var revArchived sql.NullString
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT title, archived_at FROM page WHERE workspace_id = ? AND id = ?;`),
			workspaceID, revRowID).Scan(&revTitle, &revArchived); err == nil && !revArchived.Valid {
			if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, revRowID, revTitle); err != nil {
				return err
			}
		}
	}
	return nil
}

// ListRowRelationsBySources returns ordered row_relation entries for the given source row pages.
func (s *Store) ListRowRelationsBySources(ctx context.Context, workspaceID string, sourceRowPageIDs []string) ([]RowRelation, error) {
	if workspaceID == "" || len(sourceRowPageIDs) == 0 {
		return nil, nil
	}
	var out []RowRelation
	for _, chunk := range chunkStrings(sourceRowPageIDs, 500) {
		ph, args := inClauseArgs(chunk)
		qArgs := append([]any{workspaceID}, args...)
		// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized IDs
		rows, err := s.reader.QueryContext(ctx, s.rebind(`
			SELECT workspace_id, source_row_page_id, property_id, target_row_page_id, position, created_at
			FROM row_relation
			WHERE workspace_id = ? AND source_row_page_id IN (`+ph+`)
			ORDER BY source_row_page_id ASC, property_id ASC, position ASC, target_row_page_id ASC;`), qArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rr RowRelation
			var createdAt SQLTime
			if serr := rows.Scan(&rr.WorkspaceID, &rr.SourceRowPageID, &rr.PropertyID, &rr.TargetRowPageID, &rr.Position, &createdAt); serr != nil {
				_ = rows.Close()
				return nil, serr
			}
			rr.CreatedAt = createdAt.Time()
			out = append(out, rr)
		}
		if cerr := rows.Close(); cerr != nil {
			return nil, cerr
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, rerr
		}
	}
	return out, nil
}

// ListRowCellValuesForPages batch-loads row_values keyed by row_page_id for rollup evaluation without N+1 queries.
func (s *Store) ListRowCellValuesForPages(ctx context.Context, workspaceID string, pageIDs []string) (map[string][]RowCellValue, error) {
	out := make(map[string][]RowCellValue, len(pageIDs))
	if workspaceID == "" || len(pageIDs) == 0 {
		return out, nil
	}
	for _, chunk := range chunkStrings(pageIDs, 500) {
		ph, args := inClauseArgs(chunk)
		qArgs := append([]any{workspaceID}, args...)
		// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized IDs
		rows, err := s.reader.QueryContext(ctx, s.rebind(`
			SELECT row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at
			FROM row_values
			WHERE workspace_id = ? AND row_page_id IN (`+ph+`)
			ORDER BY row_page_id ASC, property_id ASC;`), qArgs...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var rowPageID string
			var cv RowCellValue
			var st, sts sql.NullString
			var sn sql.NullFloat64
			var updAt SQLTime
			if serr := rows.Scan(&rowPageID, &cv.PropertyID, &cv.Value, &st, &sn, &sts, &cv.Version, &updAt); serr != nil {
				_ = rows.Close()
				return nil, serr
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
			cv.UpdatedAt = updAt.Time()
			out[rowPageID] = append(out[rowPageID], cv)
		}
		if cerr := rows.Close(); cerr != nil {
			return nil, cerr
		}
		if rerr := rows.Err(); rerr != nil {
			return nil, rerr
		}
	}
	return out, nil
}

// Collection Templates

const selectCollectionTemplateCols = `
	SELECT id, workspace_id, collection_id, name, icon, default_values, blocks_json, is_default, position, created_by, created_at, updated_at, deleted_at
	FROM collection_template`

func scanCollectionTemplate(row rowScanner) (CollectionTemplate, error) {
	var ct CollectionTemplate
	var isDef SQLBool
	var createdBy sql.NullString
	var createdAt, updatedAt SQLTime
	var deleted SQLNullTime
	if err := row.Scan(
		&ct.ID, &ct.WorkspaceID, &ct.CollectionID, &ct.Name, &ct.Icon,
		&ct.DefaultValues, &ct.BlocksJSON, &isDef, &ct.Position,
		&createdBy, &createdAt, &updatedAt, &deleted,
	); err != nil {
		return CollectionTemplate{}, err
	}
	ct.IsDefault = bool(isDef)
	if createdBy.Valid && createdBy.String != "" {
		v := createdBy.String
		ct.CreatedBy = &v
	}
	ct.CreatedAt = createdAt.Time()
	ct.UpdatedAt = updatedAt.Time()
	ct.DeletedAt = deleted.Ptr()
	return ct, nil
}

func (s *Store) ListCollectionTemplates(ctx context.Context, workspaceID, collectionID string) ([]CollectionTemplate, error) {
	rows, err := s.reader.QueryContext(ctx, s.rebind(selectCollectionTemplateCols+`
		WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL
		ORDER BY position ASC, id ASC;`), workspaceID, collectionID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CollectionTemplate
	for rows.Next() {
		ct, serr := scanCollectionTemplate(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, ct)
	}
	return out, rows.Err()
}

func (s *Store) GetCollectionTemplateByID(ctx context.Context, workspaceID, templateID string) (CollectionTemplate, error) {
	ct, err := scanCollectionTemplate(s.reader.QueryRowContext(ctx, s.rebind(selectCollectionTemplateCols+`
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`), workspaceID, templateID))
	if errors.Is(err, sql.ErrNoRows) {
		return CollectionTemplate{}, ErrNotFound
	}
	return ct, err
}

func (s *Store) GetDefaultCollectionTemplate(ctx context.Context, workspaceID, collectionID string) (CollectionTemplate, error) {
	ct, err := scanCollectionTemplate(s.reader.QueryRowContext(ctx, s.rebind(selectCollectionTemplateCols+`
		WHERE workspace_id = ? AND collection_id = ? AND is_default = ? AND deleted_at IS NULL
		ORDER BY position ASC, id ASC LIMIT 1;`), workspaceID, collectionID, s.boolParam(true)))
	if errors.Is(err, sql.ErrNoRows) {
		return CollectionTemplate{}, ErrNotFound
	}
	return ct, err
}

func (s *Store) CreateCollectionTemplate(ctx context.Context, in CreateCollectionTemplateInput) (CollectionTemplate, error) {
	if in.WorkspaceID == "" || in.CollectionID == "" {
		return CollectionTemplate{}, errors.New("workspace_id and collection_id are required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return CollectionTemplate{}, errors.New("template name is required")
	}
	defVals := strings.TrimSpace(in.DefaultValues)
	if defVals == "" {
		defVals = "{}"
	} else if !json.Valid([]byte(defVals)) {
		return CollectionTemplate{}, errors.New("invalid default_values JSON")
	}
	blocksJSON := strings.TrimSpace(in.BlocksJSON)
	if blocksJSON == "" {
		blocksJSON = "[]"
	} else if !json.Valid([]byte(blocksJSON)) {
		return CollectionTemplate{}, errors.New("invalid blocks_json JSON")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var out CollectionTemplate
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM collection WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
			in.WorkspaceID, in.CollectionID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		pos := strings.TrimSpace(in.Position)
		if pos == "" {
			var maxPos string
			if err := tx.QueryRowContext(ctx, s.rebind(`SELECT COALESCE(MAX(position), '') FROM collection_template WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL;`),
				in.WorkspaceID, in.CollectionID).Scan(&maxPos); err != nil {
				return err
			}
			pos = keyBetween(maxPos, "")
		}

		if in.IsDefault {
			if _, err := tx.ExecContext(ctx, s.rebind(`
				UPDATE collection_template
				SET is_default = ?, updated_at = ?
				WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL AND is_default = ?;`),
				s.boolParam(false), nowStr, in.WorkspaceID, in.CollectionID, s.boolParam(true)); err != nil {
				return err
			}
		}

		out = CollectionTemplate{
			ID:            ids.New(),
			WorkspaceID:   in.WorkspaceID,
			CollectionID:  in.CollectionID,
			Name:          name,
			Icon:          strings.TrimSpace(in.Icon),
			DefaultValues: defVals,
			BlocksJSON:    blocksJSON,
			IsDefault:     in.IsDefault,
			Position:      pos,
			CreatedBy:     in.CreatedBy,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		_, err := tx.ExecContext(ctx, s.rebind(`
			INSERT INTO collection_template (
				id, workspace_id, collection_id, name, icon, default_values, blocks_json, is_default, position, created_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`),
			out.ID, out.WorkspaceID, out.CollectionID, out.Name, out.Icon,
			out.DefaultValues, out.BlocksJSON, s.boolParam(out.IsDefault), out.Position,
			nullStringPtr(out.CreatedBy), nowStr, nowStr)
		return err
	})
	return out, err
}

func (s *Store) UpdateCollectionTemplate(ctx context.Context, workspaceID, templateID string, in UpdateCollectionTemplateInput) (CollectionTemplate, error) {
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var out CollectionTemplate
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanCollectionTemplate(tx.QueryRowContext(ctx, s.rebind(selectCollectionTemplateCols+`
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`), workspaceID, templateID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Name != nil && strings.TrimSpace(*in.Name) != "" {
			cur.Name = strings.TrimSpace(*in.Name)
		}
		if in.Icon != nil {
			cur.Icon = strings.TrimSpace(*in.Icon)
		}
		if in.DefaultValues != nil {
			dv := strings.TrimSpace(*in.DefaultValues)
			if dv == "" {
				dv = "{}"
			} else if !json.Valid([]byte(dv)) {
				return errors.New("invalid default_values JSON")
			}
			cur.DefaultValues = dv
		}
		if in.BlocksJSON != nil {
			bj := strings.TrimSpace(*in.BlocksJSON)
			if bj == "" {
				bj = "[]"
			} else if !json.Valid([]byte(bj)) {
				return errors.New("invalid blocks_json JSON")
			}
			cur.BlocksJSON = bj
		}
		if in.IsDefault != nil {
			cur.IsDefault = *in.IsDefault
		}
		if in.Position != nil && strings.TrimSpace(*in.Position) != "" {
			cur.Position = strings.TrimSpace(*in.Position)
		}
		cur.UpdatedAt = now

		if cur.IsDefault {
			if _, err := tx.ExecContext(ctx, s.rebind(`
				UPDATE collection_template
				SET is_default = ?, updated_at = ?
				WHERE workspace_id = ? AND collection_id = ? AND id != ? AND deleted_at IS NULL AND is_default = ?;`),
				s.boolParam(false), nowStr, workspaceID, cur.CollectionID, cur.ID, s.boolParam(true)); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE collection_template
			SET name = ?, icon = ?, default_values = ?, blocks_json = ?, is_default = ?, position = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
			cur.Name, cur.Icon, cur.DefaultValues, cur.BlocksJSON, s.boolParam(cur.IsDefault), cur.Position, nowStr, workspaceID, templateID); err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

func (s *Store) DeleteCollectionTemplateSoft(ctx context.Context, workspaceID, templateID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	res, err := s.writer.ExecContext(ctx, s.rebind(`
		UPDATE collection_template
		SET deleted_at = ?, is_default = ?, updated_at = ?
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
		nowStr, s.boolParam(false), nowStr, workspaceID, templateID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
