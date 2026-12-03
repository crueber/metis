package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"io"
	"time"
)

// ErrExportTooLarge is returned when a streamed workspace export exceeds its row or byte budget.
var ErrExportTooLarge = errors.New("workspace export exceeds maximum size or row budget")

type ExportWorkspace struct {
	ID          string    `json:"id"`
	Slug        string    `json:"slug"`
	Name        string    `json:"name"`
	Plan        string    `json:"plan"`
	TreeVersion int       `json:"tree_version"`
	Settings    string    `json:"settings"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type ExportMember struct {
	MembershipID string    `json:"membership_id"`
	UserID       string    `json:"user_id"`
	Email        string    `json:"email"`
	DisplayName  string    `json:"display_name"`
	AvatarColor  string    `json:"avatar_color"`
	Role         string    `json:"role"`
	CreatedAt    time.Time `json:"created_at"`
}

type ExportPage struct {
	ID            string     `json:"id"`
	ParentPageID  *string    `json:"parent_page_id,omitempty"`
	CollectionID  *string    `json:"collection_id,omitempty"`
	OwnerMemberID *string    `json:"owner_member_id,omitempty"`
	Kind          string     `json:"kind"`
	Title         string     `json:"title"`
	Icon          *string    `json:"icon,omitempty"`
	Slug          string     `json:"slug"`
	Depth         int        `json:"depth"`
	RowNumber     *int       `json:"row_number,omitempty"`
	OrderKey      string     `json:"order_key"`
	Version       int        `json:"version"`
	CreatedBy     string     `json:"created_by"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	ArchivedAt    *time.Time `json:"archived_at,omitempty"`
}

type ExportBlock struct {
	ID            string    `json:"id"`
	PageID        string    `json:"page_id"`
	ParentBlockID *string   `json:"parent_block_id,omitempty"`
	Depth         int       `json:"depth"`
	OrderKey      string    `json:"order_key"`
	Type          string    `json:"type"`
	Props         string    `json:"props"`
	PlainText     string    `json:"plain_text"`
	Version       int64     `json:"version"`
	CreatedBy     string    `json:"created_by"`
	CreatedAt     time.Time `json:"created_at"`
	UpdatedAt     time.Time `json:"updated_at"`
}

type ExportRowValue struct {
	RowPageID  string    `json:"row_page_id"`
	PropertyID string    `json:"property_id"`
	Value      string    `json:"value"`
	Version    int64     `json:"version"`
	UpdatedAt  time.Time `json:"updated_at"`
}

type ExportComment struct {
	ID         string     `json:"id"`
	ThreadID   string     `json:"thread_id"`
	PageID     string     `json:"page_id"`
	AuthorID   string     `json:"author_id"`
	AuthorName string     `json:"author_name"`
	Body       string     `json:"body"`
	BodyText   string     `json:"body_text"`
	CreatedAt  time.Time  `json:"created_at"`
	EditedAt   *time.Time `json:"edited_at,omitempty"`
}

type ExportThread struct {
	ID         string          `json:"id"`
	PageID     string          `json:"page_id"`
	BlockID    *string         `json:"block_id,omitempty"`
	Anchor     string          `json:"anchor"`
	Status     string          `json:"status"`
	ResolvedBy *string         `json:"resolved_by,omitempty"`
	ResolvedAt *time.Time      `json:"resolved_at,omitempty"`
	CreatedBy  string          `json:"created_by"`
	CreatedAt  time.Time       `json:"created_at"`
	Comments   []ExportComment `json:"comments,omitempty"`
}

type ExportFileRef struct {
	ID         string    `json:"id"`
	PageID     *string   `json:"page_id,omitempty"`
	BlockID    *string   `json:"block_id,omitempty"`
	UploaderID string    `json:"uploader_id"`
	Name       string    `json:"name"`
	MIME       string    `json:"mime"`
	SizeBytes  int64     `json:"size_bytes"`
	SHA256     string    `json:"sha256"`
	StorageKey string    `json:"-"`
	Width      *int      `json:"width,omitempty"`
	Height     *int      `json:"height,omitempty"`
	CreatedAt  time.Time `json:"created_at"`
}

// WorkspaceExport contains portable workspace data for ZIP/JSON export.
// Strictly excludes password hashes, sessions, share-link secrets, invite tokens, and audit internals.
type WorkspaceExport struct {
	ExportedAt  time.Time        `json:"exported_at"`
	Workspace   ExportWorkspace  `json:"workspace"`
	Members     []ExportMember   `json:"members"`
	Pages       []ExportPage     `json:"pages"`
	Blocks      []ExportBlock    `json:"blocks"`
	Collections []Collection     `json:"collections"`
	Properties  []Property       `json:"properties"`
	Views       []View           `json:"views"`
	RowValues   []ExportRowValue `json:"row_values"`
	Threads     []ExportThread   `json:"threads"`
	Files       []ExportFileRef  `json:"files"`
}

// ExportWorkspaceSnapshot builds a complete, secret-free workspace snapshot suitable for export.
func (s *Store) ExportWorkspaceSnapshot(ctx context.Context, workspaceID string) (WorkspaceExport, error) {
	ws, err := s.GetWorkspaceByID(ctx, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}

	out := WorkspaceExport{
		ExportedAt: time.Now().UTC(),
		Workspace: ExportWorkspace{
			ID:          ws.ID,
			Slug:        ws.Slug,
			Name:        ws.Name,
			Plan:        ws.Plan,
			TreeVersion: ws.TreeVersion,
			Settings:    ws.Settings,
			CreatedAt:   ws.CreatedAt,
			UpdatedAt:   ws.UpdatedAt,
		},
	}

	// Members (excluding password hashes & auth credentials)
	wmList, err := s.ListWorkspaceMembers(ctx, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for _, wm := range wmList {
		out.Members = append(out.Members, ExportMember{
			MembershipID: wm.MembershipID,
			UserID:       wm.UserID,
			Email:        wm.Email,
			DisplayName:  wm.DisplayName,
			AvatarColor:  wm.AvatarColor,
			Role:         wm.Role,
			CreatedAt:    wm.CreatedAt,
		})
	}

	// Live & archived pages (excluding trashed)
	pRows, err := s.reader.QueryContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND deleted_at IS NULL ORDER BY depth ASC, order_key ASC, id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for pRows.Next() {
		p, err := scanPage(pRows)
		if err != nil {
			_ = pRows.Close()
			return WorkspaceExport{}, err
		}
		out.Pages = append(out.Pages, ExportPage{
			ID:            p.ID,
			ParentPageID:  p.ParentPageID,
			CollectionID:  p.CollectionID,
			OwnerMemberID: p.OwnerMemberID,
			Kind:          p.Kind,
			Title:         p.Title,
			Icon:          p.Icon,
			Slug:          p.Slug,
			Depth:         p.Depth,
			RowNumber:     p.RowNumber,
			OrderKey:      p.OrderKey,
			Version:       p.Version,
			CreatedBy:     p.CreatedBy,
			CreatedAt:     p.CreatedAt,
			UpdatedAt:     p.UpdatedAt,
			ArchivedAt:    p.ArchivedAt,
		})
	}
	if err := pRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := pRows.Err(); err != nil {
		return WorkspaceExport{}, err
	}

	// Live blocks on non-deleted pages
	// #nosec G202 -- blockSelectColsWithAlias returns a constant column list; workspace bound via ?
	bRows, err := s.reader.QueryContext(ctx, `
		SELECT `+blockSelectColsWithAlias("b")+`
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY b.page_id ASC, b.depth ASC, b.order_key ASC, b.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for bRows.Next() {
		b, err := scanBlock(bRows)
		if err != nil {
			_ = bRows.Close()
			return WorkspaceExport{}, err
		}
		out.Blocks = append(out.Blocks, ExportBlock{
			ID:            b.ID,
			PageID:        b.PageID,
			ParentBlockID: b.ParentBlockID,
			Depth:         b.Depth,
			OrderKey:      b.OrderKey,
			Type:          b.Type,
			Props:         b.Props,
			PlainText:     b.PlainText,
			Version:       b.Version,
			CreatedBy:     b.CreatedBy,
			CreatedAt:     b.CreatedAt,
			UpdatedAt:     b.UpdatedAt,
		})
	}
	if err := bRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := bRows.Err(); err != nil {
		return WorkspaceExport{}, err
	}

	// Collections, properties, views, row values
	cRows, err := s.reader.QueryContext(ctx, `SELECT id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at, deleted_at
		FROM collection WHERE workspace_id = ? AND deleted_at IS NULL ORDER BY created_at ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for cRows.Next() {
		c, err := scanCollection(cRows)
		if err != nil {
			_ = cRows.Close()
			return WorkspaceExport{}, err
		}
		out.Collections = append(out.Collections, c)
	}
	if err := cRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}

	for _, c := range out.Collections {
		props, err := s.ListProperties(ctx, workspaceID, c.ID)
		if err != nil {
			return WorkspaceExport{}, err
		}
		out.Properties = append(out.Properties, props...)

		views, err := s.ListViews(ctx, workspaceID, c.ID)
		if err != nil {
			return WorkspaceExport{}, err
		}
		out.Views = append(out.Views, views...)
	}

	rvRows, err := s.reader.QueryContext(ctx, `
		SELECT rv.row_page_id, rv.property_id, rv.value, rv.version, rv.updated_at
		FROM row_values rv
		JOIN page p ON p.id = rv.row_page_id AND p.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY rv.row_page_id ASC, rv.property_id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for rvRows.Next() {
		var rv ExportRowValue
		var updatedStr string
		if err := rvRows.Scan(&rv.RowPageID, &rv.PropertyID, &rv.Value, &rv.Version, &updatedStr); err != nil {
			_ = rvRows.Close()
			return WorkspaceExport{}, err
		}
		if t, err := parseTime(updatedStr); err == nil {
			rv.UpdatedAt = t
		}
		out.RowValues = append(out.RowValues, rv)
	}
	if err := rvRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}

	// Threads & comments on non-deleted pages
	thRows, err := s.reader.QueryContext(ctx, `
		SELECT t.id, t.workspace_id, t.page_id, t.block_id, t.anchor, t.status, t.resolved_by, t.resolved_at, t.created_by, t.created_at, t.updated_at, t.deleted_at
		FROM thread t
		JOIN page p ON p.id = t.page_id AND p.workspace_id = t.workspace_id
		WHERE t.workspace_id = ? AND t.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY t.created_at ASC, t.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	threadIdx := make(map[string]int)
	for thRows.Next() {
		th, err := scanThread(thRows)
		if err != nil {
			_ = thRows.Close()
			return WorkspaceExport{}, err
		}
		threadIdx[th.ID] = len(out.Threads)
		out.Threads = append(out.Threads, ExportThread{
			ID:         th.ID,
			PageID:     th.PageID,
			BlockID:    th.BlockID,
			Anchor:     th.Anchor,
			Status:     th.Status,
			ResolvedBy: th.ResolvedBy,
			ResolvedAt: th.ResolvedAt,
			CreatedBy:  th.CreatedBy,
			CreatedAt:  th.CreatedAt,
		})
	}
	if err := thRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}

	cmRows, err := s.reader.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
			c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
		FROM comment c
		JOIN app_user u ON u.id = c.author_id
		JOIN thread t ON t.id = c.thread_id
		WHERE c.workspace_id = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL
		ORDER BY c.created_at ASC, c.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for cmRows.Next() {
		cm, err := scanComment(cmRows)
		if err != nil {
			_ = cmRows.Close()
			return WorkspaceExport{}, err
		}
		if idx, ok := threadIdx[cm.ThreadID]; ok {
			out.Threads[idx].Comments = append(out.Threads[idx].Comments, ExportComment{
				ID:         cm.ID,
				ThreadID:   cm.ThreadID,
				PageID:     cm.PageID,
				AuthorID:   cm.AuthorID,
				AuthorName: cm.AuthorName,
				Body:       cm.Body,
				BodyText:   cm.BodyText,
				CreatedAt:  cm.CreatedAt,
				EditedAt:   cm.EditedAt,
			})
		}
	}
	if err := cmRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}

	// File references (ready / non-deleted)
	fRows, err := s.reader.QueryContext(ctx, selectFileCols+` WHERE workspace_id = ? AND deleted_at IS NULL AND status = 'ready' ORDER BY created_at ASC;`, workspaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return WorkspaceExport{}, err
	}
	if fRows != nil {
		for fRows.Next() {
			f, err := scanFileRecord(fRows)
			if err != nil {
				_ = fRows.Close()
				return WorkspaceExport{}, err
			}
			out.Files = append(out.Files, ExportFileRef{
				ID:         f.ID,
				PageID:     f.PageID,
				BlockID:    f.BlockID,
				UploaderID: f.UploaderID,
				Name:       f.Name,
				MIME:       f.MIME,
				SizeBytes:  f.SizeBytes,
				SHA256:     f.SHA256,
				StorageKey: f.StorageKey,
				Width:      f.Width,
				Height:     f.Height,
				CreatedAt:  f.CreatedAt,
			})
		}
		if err := fRows.Close(); err != nil {
			return WorkspaceExport{}, err
		}
	}

	return out, nil
}

// StreamWorkspaceExportJSON streams workspace.json directly to w row-by-row under a strict maxRows
// budget (aborting early on either row limit or downstream io.Writer byte-limit errors) without
// materializing blocks, row_values, or threads in memory.
func (s *Store) StreamWorkspaceExportJSON(ctx context.Context, workspaceID string, w io.Writer, maxRows int) ([]ExportPage, []ExportFileRef, error) {
	if maxRows <= 0 {
		maxRows = 250_000
	}
	ws, err := s.GetWorkspaceByID(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	rowCount := 0
	countRow := func() error {
		rowCount++
		if rowCount > maxRows {
			return ErrExportTooLarge
		}
		return nil
	}
	writeRaw := func(s string) error {
		_, err := io.WriteString(w, s)
		return err
	}
	writeVal := func(v any) error {
		b, err := json.Marshal(v)
		if err != nil {
			return err
		}
		_, err = w.Write(b)
		return err
	}

	if err := writeRaw(`{"exported_at":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(time.Now().UTC()); err != nil {
		return nil, nil, err
	}
	if err := writeRaw(`,"workspace":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(ExportWorkspace{
		ID: ws.ID, Slug: ws.Slug, Name: ws.Name, Plan: ws.Plan,
		TreeVersion: ws.TreeVersion, Settings: ws.Settings, CreatedAt: ws.CreatedAt, UpdatedAt: ws.UpdatedAt,
	}); err != nil {
		return nil, nil, err
	}

	wmList, err := s.ListWorkspaceMembers(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	members := make([]ExportMember, 0, len(wmList))
	for _, wm := range wmList {
		members = append(members, ExportMember{
			MembershipID: wm.MembershipID, UserID: wm.UserID, Email: wm.Email,
			DisplayName: wm.DisplayName, AvatarColor: wm.AvatarColor, Role: wm.Role, CreatedAt: wm.CreatedAt,
		})
	}
	if err := writeRaw(`,"members":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(members); err != nil {
		return nil, nil, err
	}

	// Stream pages
	if err := writeRaw(`,"pages":[`); err != nil {
		return nil, nil, err
	}
	var pages []ExportPage
	pRows, err := s.reader.QueryContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND deleted_at IS NULL ORDER BY depth ASC, order_key ASC, id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first := true
	for pRows.Next() {
		if err := countRow(); err != nil {
			_ = pRows.Close()
			return nil, nil, err
		}
		p, err := scanPage(pRows)
		if err != nil {
			_ = pRows.Close()
			return nil, nil, err
		}
		ep := ExportPage{
			ID: p.ID, ParentPageID: p.ParentPageID, CollectionID: p.CollectionID,
			OwnerMemberID: p.OwnerMemberID, Kind: p.Kind, Title: p.Title, Icon: p.Icon, Slug: p.Slug,
			Depth: p.Depth, RowNumber: p.RowNumber, OrderKey: p.OrderKey, Version: p.Version,
			CreatedBy: p.CreatedBy, CreatedAt: p.CreatedAt, UpdatedAt: p.UpdatedAt, ArchivedAt: p.ArchivedAt,
		}
		pages = append(pages, ep)
		if !first {
			if err := writeRaw(","); err != nil {
				_ = pRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(ep); err != nil {
			_ = pRows.Close()
			return nil, nil, err
		}
	}
	if err := pRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := pRows.Err(); err != nil {
		return nil, nil, err
	}

	// Stream blocks directly without buffering in RAM
	if err := writeRaw(`],"blocks":[`); err != nil {
		return nil, nil, err
	}
	// #nosec G202 -- blockSelectColsWithAlias returns a constant column list; workspace bound via ?
	bRows, err := s.reader.QueryContext(ctx, `
		SELECT `+blockSelectColsWithAlias("b")+`
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY b.page_id ASC, b.depth ASC, b.order_key ASC, b.id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for bRows.Next() {
		if err := countRow(); err != nil {
			_ = bRows.Close()
			return nil, nil, err
		}
		b, err := scanBlock(bRows)
		if err != nil {
			_ = bRows.Close()
			return nil, nil, err
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = bRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(ExportBlock{
			ID: b.ID, PageID: b.PageID, ParentBlockID: b.ParentBlockID, Depth: b.Depth,
			OrderKey: b.OrderKey, Type: b.Type, Props: b.Props, PlainText: b.PlainText,
			Version: b.Version, CreatedBy: b.CreatedBy, CreatedAt: b.CreatedAt, UpdatedAt: b.UpdatedAt,
		}); err != nil {
			_ = bRows.Close()
			return nil, nil, err
		}
	}
	if err := bRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := bRows.Err(); err != nil {
		return nil, nil, err
	}

	// Collections, properties, views
	var colls []Collection
	cRows, err := s.reader.QueryContext(ctx, `SELECT id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at, deleted_at
		FROM collection WHERE workspace_id = ? AND deleted_at IS NULL ORDER BY created_at ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	for cRows.Next() {
		c, err := scanCollection(cRows)
		if err != nil {
			_ = cRows.Close()
			return nil, nil, err
		}
		colls = append(colls, c)
	}
	_ = cRows.Close()
	var props []Property
	var views []View
	for _, c := range colls {
		cp, err := s.ListProperties(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, nil, err
		}
		props = append(props, cp...)
		cv, err := s.ListViews(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, nil, err
		}
		views = append(views, cv...)
	}
	if err := writeRaw(`],"collections":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(colls); err != nil {
		return nil, nil, err
	}
	if err := writeRaw(`,"properties":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(props); err != nil {
		return nil, nil, err
	}
	if err := writeRaw(`,"views":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(views); err != nil {
		return nil, nil, err
	}

	// Stream row_values
	if err := writeRaw(`,"row_values":[`); err != nil {
		return nil, nil, err
	}
	rvRows, err := s.reader.QueryContext(ctx, `
		SELECT rv.row_page_id, rv.property_id, rv.value, rv.version, rv.updated_at
		FROM row_values rv
		JOIN page p ON p.id = rv.row_page_id AND p.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY rv.row_page_id ASC, rv.property_id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for rvRows.Next() {
		if err := countRow(); err != nil {
			_ = rvRows.Close()
			return nil, nil, err
		}
		var rv ExportRowValue
		var updatedStr string
		if err := rvRows.Scan(&rv.RowPageID, &rv.PropertyID, &rv.Value, &rv.Version, &updatedStr); err != nil {
			_ = rvRows.Close()
			return nil, nil, err
		}
		if t, err := parseTime(updatedStr); err == nil {
			rv.UpdatedAt = t
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = rvRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(rv); err != nil {
			_ = rvRows.Close()
			return nil, nil, err
		}
	}
	_ = rvRows.Close()

	// Stream threads with their comments
	if err := writeRaw(`],"threads":[`); err != nil {
		return nil, nil, err
	}
	thRows, err := s.reader.QueryContext(ctx, `
		SELECT t.id, t.workspace_id, t.page_id, t.block_id, t.anchor, t.status, t.resolved_by, t.resolved_at, t.created_by, t.created_at, t.updated_at, t.deleted_at
		FROM thread t
		JOIN page p ON p.id = t.page_id AND p.workspace_id = t.workspace_id
		WHERE t.workspace_id = ? AND t.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY t.created_at ASC, t.id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for thRows.Next() {
		if err := countRow(); err != nil {
			_ = thRows.Close()
			return nil, nil, err
		}
		th, err := scanThread(thRows)
		if err != nil {
			_ = thRows.Close()
			return nil, nil, err
		}
		cms, _ := s.ListThreadComments(ctx, workspaceID, th.ID)
		exComments := make([]ExportComment, 0, len(cms))
		for _, cm := range cms {
			if err := countRow(); err != nil {
				_ = thRows.Close()
				return nil, nil, err
			}
			exComments = append(exComments, ExportComment{
				ID: cm.ID, ThreadID: cm.ThreadID, PageID: cm.PageID,
				AuthorID: cm.AuthorID, AuthorName: cm.AuthorName, Body: cm.Body,
				BodyText: cm.BodyText, CreatedAt: cm.CreatedAt, EditedAt: cm.EditedAt,
			})
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = thRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(ExportThread{
			ID: th.ID, PageID: th.PageID, BlockID: th.BlockID, Anchor: th.Anchor,
			Status: th.Status, ResolvedBy: th.ResolvedBy, ResolvedAt: th.ResolvedAt,
			CreatedBy: th.CreatedBy, CreatedAt: th.CreatedAt, Comments: exComments,
		}); err != nil {
			_ = thRows.Close()
			return nil, nil, err
		}
	}
	_ = thRows.Close()

	// Stream files
	if err := writeRaw(`],"files":[`); err != nil {
		return nil, nil, err
	}
	var files []ExportFileRef
	fRows, err := s.reader.QueryContext(ctx, selectFileCols+` WHERE workspace_id = ? AND deleted_at IS NULL AND status = 'ready' ORDER BY created_at ASC;`, workspaceID)
	if err != nil && !errors.Is(err, sql.ErrNoRows) {
		return nil, nil, err
	}
	first = true
	if fRows != nil {
		for fRows.Next() {
			if err := countRow(); err != nil {
				_ = fRows.Close()
				return nil, nil, err
			}
			f, err := scanFileRecord(fRows)
			if err != nil {
				_ = fRows.Close()
				return nil, nil, err
			}
			ef := ExportFileRef{
				ID: f.ID, PageID: f.PageID, BlockID: f.BlockID, UploaderID: f.UploaderID,
				Name: f.Name, MIME: f.MIME, SizeBytes: f.SizeBytes, SHA256: f.SHA256,
				StorageKey: f.StorageKey, Width: f.Width, Height: f.Height, CreatedAt: f.CreatedAt,
			}
			files = append(files, ef)
			if !first {
				if err := writeRaw(","); err != nil {
					_ = fRows.Close()
					return nil, nil, err
				}
			}
			first = false
			if err := writeVal(ef); err != nil {
				_ = fRows.Close()
				return nil, nil, err
			}
		}
		_ = fRows.Close()
	}

	if err := writeRaw(`]}`); err != nil {
		return nil, nil, err
	}
	return pages, files, nil
}

func blockSelectColsWithAlias(alias string) string {
	return alias + ".id, " + alias + ".workspace_id, " + alias + ".page_id, " + alias + ".parent_block_id, " +
		alias + ".depth, " + alias + ".order_key, " + alias + ".type, " + alias + ".props, " + alias + ".plain_text, " +
		alias + ".version, " + alias + ".created_by, " + alias + ".updated_by, " + alias + ".created_at, " +
		alias + ".updated_at, " + alias + ".deleted_at"
}

const defaultRevisionPruneBatchSize = 1000

// PruneBlockRevisionsBatched deletes block_revision rows older than cutoff in bounded
// transactions of at most batchSize rows while preserving the newest revision for every block.
func (s *Store) PruneBlockRevisionsBatched(ctx context.Context, cutoff time.Time, batchSize int) (int64, error) {
	if batchSize <= 0 {
		batchSize = defaultRevisionPruneBatchSize
	}
	cutoffStr := formatTime(cutoff)
	var totalDeleted int64

	for {
		if err := ctx.Err(); err != nil {
			return totalDeleted, err
		}
		var batchDeleted int64
		err := s.WithTx(ctx, func(tx *sql.Tx) error {
			res, err := tx.ExecContext(ctx, `
				DELETE FROM block_revision
				WHERE id IN (
					SELECT br.id
					FROM block_revision br
					WHERE br.created_at < ?
					  AND EXISTS (
						SELECT 1
						FROM block_revision newer
						WHERE newer.block_id = br.block_id
						  AND (newer.block_version > br.block_version
						       OR (newer.block_version = br.block_version AND newer.id > br.id))
					  )
					ORDER BY br.created_at ASC, br.id ASC
					LIMIT ?
				);`, cutoffStr, batchSize)
			if err != nil {
				return err
			}
			n, err := res.RowsAffected()
			if err != nil {
				return err
			}
			batchDeleted = n
			return nil
		})
		if err != nil {
			return totalDeleted, err
		}
		totalDeleted += batchDeleted
		if batchDeleted < int64(batchSize) {
			break
		}
	}
	return totalDeleted, nil
}
