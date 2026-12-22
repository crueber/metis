package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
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
	ID              string     `json:"id"`
	ParentPageID    *string    `json:"parent_page_id,omitempty"`
	CollectionID    *string    `json:"collection_id,omitempty"`
	OwnerMemberID   *string    `json:"owner_member_id,omitempty"`
	OwnerUserID     *string    `json:"owner_user_id,omitempty"`
	GeneralRole     *string    `json:"general_role,omitempty"`
	Kind            string     `json:"kind"`
	Title           string     `json:"title"`
	Icon            *string    `json:"icon,omitempty"`
	Cover           *string    `json:"cover,omitempty"`
	Slug            string     `json:"slug"`
	Depth           int        `json:"depth"`
	Restricted      bool       `json:"restricted,omitempty"`
	RowNumber       *int       `json:"row_number,omitempty"`
	OrderKey        string     `json:"order_key"`
	Version         int        `json:"version"`
	CreatedBy       string     `json:"created_by"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ArchivedAt      *time.Time `json:"archived_at,omitempty"`
	EditProtected   bool       `json:"edit_protected,omitempty"`
	ProtectManagers bool       `json:"protect_managers,omitempty"`
}

type ExportPageACL struct {
	ID        string    `json:"id"`
	PageID    string    `json:"page_id"`
	UserID    string    `json:"user_id"`
	Role      string    `json:"role"`
	CreatedBy *string   `json:"created_by,omitempty"`
	CreatedAt time.Time `json:"created_at"`
	UpdatedAt time.Time `json:"updated_at"`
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
	ExportedAt          time.Time            `json:"exported_at"`
	Workspace           ExportWorkspace      `json:"workspace"`
	Members             []ExportMember       `json:"members"`
	Pages               []ExportPage         `json:"pages"`
	PageACLs            []ExportPageACL      `json:"page_acls,omitempty"`
	Blocks              []ExportBlock        `json:"blocks"`
	Collections         []Collection         `json:"collections"`
	Properties          []Property           `json:"properties"`
	Views               []View               `json:"views"`
	CollectionTemplates []CollectionTemplate `json:"collection_templates,omitempty"`
	RowValues           []ExportRowValue     `json:"row_values"`
	RowRelations        []RowRelation        `json:"row_relations,omitempty"`
	Threads             []ExportThread       `json:"threads"`
	CommentReactions    []CommentReaction    `json:"comment_reactions,omitempty"`
	PageMetaRevisions   []PageMetaRevision   `json:"page_meta_revisions,omitempty"`
	PageTemplates       []PageTemplate       `json:"page_templates,omitempty"`
	Files               []ExportFileRef      `json:"files"`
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
	memberUserByMemID := buildMemberUserMap(wmList)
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
		out.Pages = append(out.Pages, buildExportPage(p, memberUserByMemID))
	}
	if err := pRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := pRows.Err(); err != nil {
		return WorkspaceExport{}, err
	}

	// Page ACL grants on non-deleted pages
	aclRows, err := s.reader.QueryContext(ctx, `
		SELECT pa.id, pa.page_id, pa.user_id, pa.role, pa.created_by, pa.created_at, pa.updated_at
		FROM page_acl pa
		JOIN page p ON p.id = pa.page_id AND p.workspace_id = pa.workspace_id
		WHERE pa.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY pa.page_id ASC, pa.created_at ASC, pa.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for aclRows.Next() {
		ea, err := scanExportPageACL(aclRows)
		if err != nil {
			_ = aclRows.Close()
			return WorkspaceExport{}, err
		}
		out.PageACLs = append(out.PageACLs, ea)
	}
	if err := aclRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := aclRows.Err(); err != nil {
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

		tpls, err := s.ListCollectionTemplates(ctx, workspaceID, c.ID)
		if err != nil {
			return WorkspaceExport{}, err
		}
		out.CollectionTemplates = append(out.CollectionTemplates, tpls...)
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
		var updatedAt SQLTime
		if err := rvRows.Scan(&rv.RowPageID, &rv.PropertyID, &rv.Value, &rv.Version, &updatedAt); err != nil {
			_ = rvRows.Close()
			return WorkspaceExport{}, err
		}
		rv.UpdatedAt = updatedAt.Time()
		out.RowValues = append(out.RowValues, rv)
	}
	if err := rvRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}

	rrRows, err := s.reader.QueryContext(ctx, s.rebind(`
		SELECT rr.workspace_id, rr.source_row_page_id, rr.property_id, rr.target_row_page_id, rr.position, rr.created_at
		FROM row_relation rr
		JOIN page sp ON sp.id = rr.source_row_page_id AND sp.workspace_id = rr.workspace_id
		JOIN page tp ON tp.id = rr.target_row_page_id AND tp.workspace_id = rr.workspace_id
		JOIN property pr ON pr.id = rr.property_id AND pr.workspace_id = rr.workspace_id
		WHERE rr.workspace_id = ? AND sp.deleted_at IS NULL AND tp.deleted_at IS NULL AND pr.deleted_at IS NULL
		ORDER BY rr.source_row_page_id ASC, rr.property_id ASC, rr.position ASC, rr.target_row_page_id ASC;`), workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for rrRows.Next() {
		var rr RowRelation
		var createdAt SQLTime
		if err := rrRows.Scan(&rr.WorkspaceID, &rr.SourceRowPageID, &rr.PropertyID, &rr.TargetRowPageID, &rr.Position, &createdAt); err != nil {
			_ = rrRows.Close()
			return WorkspaceExport{}, err
		}
		rr.CreatedAt = createdAt.Time()
		out.RowRelations = append(out.RowRelations, rr)
	}
	if err := rrRows.Close(); err != nil {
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

	// Comment reactions on non-deleted comments/threads/pages
	rxRows, err := s.reader.QueryContext(ctx, `
		SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
		FROM comment_reaction cr
		LEFT JOIN app_user u ON u.id = cr.user_id
		JOIN comment c ON c.id = cr.comment_id AND c.workspace_id = cr.workspace_id
		JOIN thread t ON t.id = c.thread_id AND t.workspace_id = c.workspace_id
		JOIN page p ON p.id = cr.page_id AND p.workspace_id = cr.workspace_id
		WHERE cr.workspace_id = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY cr.created_at ASC, cr.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for rxRows.Next() {
		r, err := scanCommentReaction(rxRows)
		if err != nil {
			_ = rxRows.Close()
			return WorkspaceExport{}, err
		}
		out.CommentReactions = append(out.CommentReactions, r)
	}
	if err := rxRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := rxRows.Err(); err != nil {
		return WorkspaceExport{}, err
	}

	// Page metadata revisions on non-deleted pages
	pmrRows, err := s.reader.QueryContext(ctx, `
		SELECT pmr.id, pmr.workspace_id, pmr.page_id, pmr.page_version, pmr.actor_id,
			pmr.before_title, pmr.before_icon, pmr.before_cover,
			pmr.after_title, pmr.after_icon, pmr.after_cover, pmr.created_at
		FROM page_meta_revision pmr
		JOIN page p ON p.id = pmr.page_id AND p.workspace_id = pmr.workspace_id
		WHERE pmr.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY pmr.page_id ASC, pmr.page_version ASC, pmr.id ASC;`, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	for pmrRows.Next() {
		pmr, err := scanPageMetaRevision(pmrRows)
		if err != nil {
			_ = pmrRows.Close()
			return WorkspaceExport{}, err
		}
		out.PageMetaRevisions = append(out.PageMetaRevisions, pmr)
	}
	if err := pmrRows.Close(); err != nil {
		return WorkspaceExport{}, err
	}
	if err := pmrRows.Err(); err != nil {
		return WorkspaceExport{}, err
	}

	pageTpls, err := s.ListPageTemplates(ctx, workspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	out.PageTemplates = pageTpls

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

// ExportPageSubtreeInput configures a scoped live page (or subtree) snapshot export.
type ExportPageSubtreeInput struct {
	WorkspaceID     string
	RootPageID      string
	IncludeSubpages bool
	MaxPages        int
}

const exportInClauseChunkSize = 500

func chunkStrings(vals []string, size int) [][]string {
	if len(vals) == 0 {
		return nil
	}
	if size <= 0 || len(vals) <= size {
		return [][]string{vals}
	}
	chunks := make([][]string, 0, (len(vals)+size-1)/size)
	for i := 0; i < len(vals); i += size {
		end := i + size
		if end > len(vals) {
			end = len(vals)
		}
		chunks = append(chunks, vals[i:end])
	}
	return chunks
}

// ExportPageSubtreeSnapshot builds a secret-free snapshot covering RootPageID and either
// only its own hosted collections/rows (IncludeSubpages=false) or its full live descendant
// subtree (IncludeSubpages=true). Soft-deleted descendants are excluded.
func extractEmbeddedDatabaseCollectionID(propsJSON string) string {
	trimmed := strings.TrimSpace(propsJSON)
	if trimmed == "" {
		return ""
	}
	var payload struct {
		CollectionID string `json:"collection_id"`
	}
	if err := json.Unmarshal([]byte(trimmed), &payload); err != nil {
		return ""
	}
	cid := strings.TrimSpace(payload.CollectionID)
	if cid == "" {
		return ""
	}
	return strings.ToLower(cid)
}

func (s *Store) ExportPageSubtreeSnapshot(ctx context.Context, in ExportPageSubtreeInput) (WorkspaceExport, error) {
	if strings.TrimSpace(in.WorkspaceID) == "" || strings.TrimSpace(in.RootPageID) == "" {
		return WorkspaceExport{}, errors.New("workspace_id and root_page_id are required")
	}
	maxPages := in.MaxPages
	if maxPages <= 0 {
		maxPages = 5000
	}

	ws, err := s.GetWorkspaceByID(ctx, in.WorkspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	root, err := s.GetPageByID(ctx, in.WorkspaceID, in.RootPageID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	if root.Kind == "row" {
		return WorkspaceExport{}, fmt.Errorf("%w: database rows cannot be transferred independently", ErrInvalidMove)
	}

	pageSet := map[string]struct{}{root.ID: {}}
	collSet := map[string]struct{}{}
	frontier := []string{root.ID}
	checkedCollPages := map[string]struct{}{}
	embeddedHostParent := map[string]string{}

	for {
		beforePages, beforeColls := len(pageSet), len(collSet)

		if in.IncludeSubpages {
			for len(frontier) > 0 {
				var nextFrontier []string
				for _, chunk := range chunkStrings(frontier, exportInClauseChunkSize) {
					inPH, inArgs := inClauseArgs(chunk)
					args := append([]any{in.WorkspaceID}, inArgs...)
					// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
					rows, qerr := s.reader.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND deleted_at IS NULL AND parent_page_id IN (`+inPH+`);`, args...)
					if qerr != nil {
						return WorkspaceExport{}, qerr
					}
					var found []string
					for rows.Next() {
						var id string
						if serr := rows.Scan(&id); serr != nil {
							_ = rows.Close()
							return WorkspaceExport{}, serr
						}
						found = append(found, id)
					}
					if cerr := rows.Close(); cerr != nil {
						return WorkspaceExport{}, cerr
					}
					if rerr := rows.Err(); rerr != nil {
						return WorkspaceExport{}, rerr
					}
					for _, id := range found {
						if _, ok := pageSet[id]; !ok {
							pageSet[id] = struct{}{}
							nextFrontier = append(nextFrontier, id)
							if len(pageSet) > maxPages {
								return WorkspaceExport{}, ErrExportTooLarge
							}
						}
					}
				}
				frontier = nextFrontier
			}
		}

		var uncheckedPages []string
		for pid := range pageSet {
			if _, ok := checkedCollPages[pid]; !ok {
				uncheckedPages = append(uncheckedPages, pid)
			}
		}
		sort.Strings(uncheckedPages)
		var newColls []string
		for _, chunk := range chunkStrings(uncheckedPages, exportInClauseChunkSize) {
			pPH, pArgs := inClauseArgs(chunk)
			cArgs := append([]any{in.WorkspaceID}, pArgs...)
			// #nosec G202 -- pPH only expands fixed "?,?" placeholders for parameterized IDs
			cRows, cerr := s.reader.QueryContext(ctx, `SELECT id FROM collection WHERE workspace_id = ? AND deleted_at IS NULL AND page_id IN (`+pPH+`);`, cArgs...)
			if cerr != nil {
				return WorkspaceExport{}, cerr
			}
			for cRows.Next() {
				var cid string
				if serr := cRows.Scan(&cid); serr != nil {
					_ = cRows.Close()
					return WorkspaceExport{}, serr
				}
				if _, seen := collSet[cid]; !seen {
					collSet[cid] = struct{}{}
					newColls = append(newColls, cid)
				}
			}
			if cerr := cRows.Close(); cerr != nil {
				return WorkspaceExport{}, cerr
			}
			if err := cRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}

			// Discover databases embedded via type='database' blocks even if their collection host page lives outside pageSet.
			// #nosec G202 -- pPH only expands fixed "?,?" placeholders for parameterized IDs
			bRows, berr := s.reader.QueryContext(ctx, `SELECT page_id, props FROM block WHERE workspace_id = ? AND deleted_at IS NULL AND type = 'database' AND page_id IN (`+pPH+`) ORDER BY page_id, order_key, id;`, cArgs...)
			if berr != nil {
				return WorkspaceExport{}, berr
			}
			embedderByColl := make(map[string]string)
			var candidateColls []string
			for bRows.Next() {
				var embedPageID, rawProps string
				if serr := bRows.Scan(&embedPageID, &rawProps); serr != nil {
					_ = bRows.Close()
					return WorkspaceExport{}, serr
				}
				cid := extractEmbeddedDatabaseCollectionID(rawProps)
				if cid == "" {
					continue
				}
				if _, seen := collSet[cid]; seen {
					continue
				}
				if _, queued := embedderByColl[cid]; !queued {
					embedderByColl[cid] = embedPageID
					candidateColls = append(candidateColls, cid)
				}
			}
			if cerr := bRows.Close(); cerr != nil {
				return WorkspaceExport{}, cerr
			}
			if err := bRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}
			if len(candidateColls) > 0 {
				sort.Strings(candidateColls)
				for _, ccChunk := range chunkStrings(candidateColls, exportInClauseChunkSize) {
					ccPH, ccArgs := inClauseArgs(ccChunk)
					ecArgs := append([]any{in.WorkspaceID}, ccArgs...)
					// #nosec G202 -- ccPH only expands fixed "?,?" placeholders for parameterized IDs
					ecRows, eerr := s.reader.QueryContext(ctx, `
						SELECT c.id, c.page_id
						FROM collection c
						JOIN page p ON p.workspace_id = c.workspace_id AND p.id = c.page_id AND p.deleted_at IS NULL
						WHERE c.workspace_id = ? AND c.deleted_at IS NULL AND c.id IN (`+ccPH+`);`, ecArgs...)
					if eerr != nil {
						return WorkspaceExport{}, eerr
					}
					for ecRows.Next() {
						var cid, hostPageID string
						if serr := ecRows.Scan(&cid, &hostPageID); serr != nil {
							_ = ecRows.Close()
							return WorkspaceExport{}, serr
						}
						if _, seen := collSet[cid]; !seen {
							collSet[cid] = struct{}{}
							newColls = append(newColls, cid)
						}
						if _, exists := pageSet[hostPageID]; !exists {
							pageSet[hostPageID] = struct{}{}
							if embPID := embedderByColl[cid]; embPID != "" {
								embeddedHostParent[hostPageID] = embPID
							}
							if len(pageSet) > maxPages {
								_ = ecRows.Close()
								return WorkspaceExport{}, ErrExportTooLarge
							}
						}
					}
					if cerr := ecRows.Close(); cerr != nil {
						return WorkspaceExport{}, cerr
					}
					if err := ecRows.Err(); err != nil {
						return WorkspaceExport{}, err
					}
				}
			}

			for _, pid := range chunk {
				checkedCollPages[pid] = struct{}{}
			}
		}

		if len(newColls) > 0 {
			sort.Strings(newColls)
			for _, chunk := range chunkStrings(newColls, exportInClauseChunkSize) {
				cPH, collArgs := inClauseArgs(chunk)
				rpArgs := append([]any{in.WorkspaceID}, collArgs...)
				// #nosec G202 -- cPH only expands fixed "?,?" placeholders for parameterized IDs
				rpRows, rerr := s.reader.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND deleted_at IS NULL AND kind = 'row' AND collection_id IN (`+cPH+`);`, rpArgs...)
				if rerr != nil {
					return WorkspaceExport{}, rerr
				}
				for rpRows.Next() {
					var pid string
					if serr := rpRows.Scan(&pid); serr != nil {
						_ = rpRows.Close()
						return WorkspaceExport{}, serr
					}
					if _, ok := pageSet[pid]; !ok {
						pageSet[pid] = struct{}{}
						frontier = append(frontier, pid)
						if len(pageSet) > maxPages {
							_ = rpRows.Close()
							return WorkspaceExport{}, ErrExportTooLarge
						}
					}
				}
				if cerr := rpRows.Close(); cerr != nil {
					return WorkspaceExport{}, cerr
				}
				if err := rpRows.Err(); err != nil {
					return WorkspaceExport{}, err
				}
			}
		}

		if len(pageSet) == beforePages && len(collSet) == beforeColls && (!in.IncludeSubpages || len(frontier) == 0) {
			break
		}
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

	wmList, err := s.ListWorkspaceMembers(ctx, in.WorkspaceID)
	if err != nil {
		return WorkspaceExport{}, err
	}
	memberUserByMemID := buildMemberUserMap(wmList)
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

	allPageIDs := sortedKeys(pageSet)
	pageChunks := chunkStrings(allPageIDs, exportInClauseChunkSize)

	scannedByID := make(map[string]Page, len(allPageIDs))
	exportPages := make([]ExportPage, 0, len(allPageIDs))
	for _, chunk := range pageChunks {
		pagePH, pageArgs := inClauseArgs(chunk)
		pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		pRows, err := s.reader.QueryContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND deleted_at IS NULL AND id IN (`+pagePH+`);`, pQueryArgs...)
		if err != nil {
			return WorkspaceExport{}, err
		}
		for pRows.Next() {
			p, err := scanPage(pRows)
			if err != nil {
				_ = pRows.Close()
				return WorkspaceExport{}, err
			}
			scannedByID[p.ID] = p
			exportPages = append(exportPages, buildExportPage(p, memberUserByMemID))
		}
		if err := pRows.Close(); err != nil {
			return WorkspaceExport{}, err
		}
		if err := pRows.Err(); err != nil {
			return WorkspaceExport{}, err
		}
	}

	epByID := make(map[string]ExportPage, len(exportPages))
	for i := range exportPages {
		ep := exportPages[i]
		if ep.Kind != "row" {
			if ep.ID == root.ID {
				ep.ParentPageID = nil
			} else if ep.ParentPageID != nil {
				if _, ok := pageSet[*ep.ParentPageID]; !ok {
					ep.ParentPageID = nil
				}
			}
			if ep.ParentPageID == nil && ep.ID != root.ID {
				if embID, ok := embeddedHostParent[ep.ID]; ok {
					if embPage, exists := scannedByID[embID]; !exists || embPage.Kind == "row" {
						embID = root.ID
					}
					embCopy := embID
					ep.ParentPageID = &embCopy
				}
			}
		}
		epByID[ep.ID] = ep
	}

	calcRelativeDepth := func(id string) int {
		seen := make(map[string]bool)
		depth := 0
		curID := id
		for curID != "" && curID != root.ID && depth <= MaxPageDepth+2 {
			if seen[curID] {
				break
			}
			seen[curID] = true
			curEP, ok := epByID[curID]
			if !ok || curEP.ParentPageID == nil || *curEP.ParentPageID == "" {
				break
			}
			depth++
			curID = *curEP.ParentPageID
		}
		return depth
	}

	var nonRootPages []ExportPage
	var rootExport *ExportPage
	for i := range exportPages {
		ep := epByID[exportPages[i].ID]
		if ep.Kind != "row" {
			if ep.ID == root.ID {
				ep.Depth = 0
				cp := ep
				rootExport = &cp
				continue
			}
			ep.Depth = calcRelativeDepth(ep.ID)
		}
		nonRootPages = append(nonRootPages, ep)
	}
	sort.Slice(nonRootPages, func(i, j int) bool {
		if nonRootPages[i].Depth != nonRootPages[j].Depth {
			return nonRootPages[i].Depth < nonRootPages[j].Depth
		}
		if nonRootPages[i].OrderKey != nonRootPages[j].OrderKey {
			return nonRootPages[i].OrderKey < nonRootPages[j].OrderKey
		}
		return nonRootPages[i].ID < nonRootPages[j].ID
	})
	if rootExport != nil {
		out.Pages = append(out.Pages, *rootExport)
	}
	out.Pages = append(out.Pages, nonRootPages...)

	// Blocks scoped to subtree pages (chunked IN queries).
	for _, chunk := range pageChunks {
		pagePH, pageArgs := inClauseArgs(chunk)
		pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
		// #nosec G202 -- blockSelectColsWithAlias and pagePH are constant column list and fixed placeholders
		bRows, err := s.reader.QueryContext(ctx, `
			SELECT `+blockSelectColsWithAlias("b")+`
			FROM block b
			WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND b.page_id IN (`+pagePH+`);`, pQueryArgs...)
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
	}
	sort.Slice(out.Blocks, func(i, j int) bool {
		if out.Blocks[i].PageID != out.Blocks[j].PageID {
			return out.Blocks[i].PageID < out.Blocks[j].PageID
		}
		if out.Blocks[i].Depth != out.Blocks[j].Depth {
			return out.Blocks[i].Depth < out.Blocks[j].Depth
		}
		if out.Blocks[i].OrderKey != out.Blocks[j].OrderKey {
			return out.Blocks[i].OrderKey < out.Blocks[j].OrderKey
		}
		return out.Blocks[i].ID < out.Blocks[j].ID
	})

	// Collections hosted on subtree pages.
	if len(collSet) > 0 {
		for _, chunk := range chunkStrings(sortedKeys(collSet), exportInClauseChunkSize) {
			collPH, collArgs := inClauseArgs(chunk)
			cQueryArgs := append([]any{in.WorkspaceID}, collArgs...)
			// #nosec G202 -- collPH only expands fixed "?,?" placeholders
			cRows, err := s.reader.QueryContext(ctx, `SELECT id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at, deleted_at
				FROM collection WHERE workspace_id = ? AND deleted_at IS NULL AND id IN (`+collPH+`);`, cQueryArgs...)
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
			if err := cRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}
		}
		sort.Slice(out.Collections, func(i, j int) bool {
			if !out.Collections[i].CreatedAt.Equal(out.Collections[j].CreatedAt) {
				return out.Collections[i].CreatedAt.Before(out.Collections[j].CreatedAt)
			}
			return out.Collections[i].ID < out.Collections[j].ID
		})
		for _, c := range out.Collections {
			props, err := s.ListProperties(ctx, in.WorkspaceID, c.ID)
			if err != nil {
				return WorkspaceExport{}, err
			}
			out.Properties = append(out.Properties, props...)
			views, err := s.ListViews(ctx, in.WorkspaceID, c.ID)
			if err != nil {
				return WorkspaceExport{}, err
			}
			out.Views = append(out.Views, views...)
			tpls, err := s.ListCollectionTemplates(ctx, in.WorkspaceID, c.ID)
			if err != nil {
				return WorkspaceExport{}, err
			}
			out.CollectionTemplates = append(out.CollectionTemplates, tpls...)
		}

		for _, chunk := range pageChunks {
			pagePH, pageArgs := inClauseArgs(chunk)
			pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
			rvRows, err := s.reader.QueryContext(ctx, `
				SELECT rv.row_page_id, rv.property_id, rv.value, rv.version, rv.updated_at
				FROM row_values rv
				WHERE rv.workspace_id = ? AND rv.row_page_id IN (`+pagePH+`);`, pQueryArgs...)
			if err != nil {
				return WorkspaceExport{}, err
			}
			for rvRows.Next() {
				var rv ExportRowValue
				var updatedAt SQLTime
				if err := rvRows.Scan(&rv.RowPageID, &rv.PropertyID, &rv.Value, &rv.Version, &updatedAt); err != nil {
					_ = rvRows.Close()
					return WorkspaceExport{}, err
				}
				rv.UpdatedAt = updatedAt.Time()
				out.RowValues = append(out.RowValues, rv)
			}
			if err := rvRows.Close(); err != nil {
				return WorkspaceExport{}, err
			}
			if err := rvRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}

			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
			rrRows, err := s.reader.QueryContext(ctx, s.rebind(`
				SELECT rr.workspace_id, rr.source_row_page_id, rr.property_id, rr.target_row_page_id, rr.position, rr.created_at
				FROM row_relation rr
				WHERE rr.workspace_id = ? AND rr.source_row_page_id IN (`+pagePH+`);`), pQueryArgs...)
			if err != nil {
				return WorkspaceExport{}, err
			}
			for rrRows.Next() {
				var rr RowRelation
				var createdAt SQLTime
				if err := rrRows.Scan(&rr.WorkspaceID, &rr.SourceRowPageID, &rr.PropertyID, &rr.TargetRowPageID, &rr.Position, &createdAt); err != nil {
					_ = rrRows.Close()
					return WorkspaceExport{}, err
				}
				if _, ok := pageSet[rr.TargetRowPageID]; !ok {
					continue
				}
				rr.CreatedAt = createdAt.Time()
				out.RowRelations = append(out.RowRelations, rr)
			}
			if err := rrRows.Close(); err != nil {
				return WorkspaceExport{}, err
			}
			if err := rrRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}
		}
		sort.Slice(out.RowValues, func(i, j int) bool {
			if out.RowValues[i].RowPageID != out.RowValues[j].RowPageID {
				return out.RowValues[i].RowPageID < out.RowValues[j].RowPageID
			}
			return out.RowValues[i].PropertyID < out.RowValues[j].PropertyID
		})
		sort.Slice(out.RowRelations, func(i, j int) bool {
			if out.RowRelations[i].SourceRowPageID != out.RowRelations[j].SourceRowPageID {
				return out.RowRelations[i].SourceRowPageID < out.RowRelations[j].SourceRowPageID
			}
			if out.RowRelations[i].PropertyID != out.RowRelations[j].PropertyID {
				return out.RowRelations[i].PropertyID < out.RowRelations[j].PropertyID
			}
			if out.RowRelations[i].Position != out.RowRelations[j].Position {
				return out.RowRelations[i].Position < out.RowRelations[j].Position
			}
			return out.RowRelations[i].TargetRowPageID < out.RowRelations[j].TargetRowPageID
		})
	}

	// Threads & comments scoped to subtree pages.
	for _, chunk := range pageChunks {
		pagePH, pageArgs := inClauseArgs(chunk)
		pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
		thRows, err := s.reader.QueryContext(ctx, `
			SELECT t.id, t.workspace_id, t.page_id, t.block_id, t.anchor, t.status, t.resolved_by, t.resolved_at, t.created_by, t.created_at, t.updated_at, t.deleted_at
			FROM thread t
			WHERE t.workspace_id = ? AND t.deleted_at IS NULL AND t.page_id IN (`+pagePH+`);`, pQueryArgs...)
		if err != nil {
			return WorkspaceExport{}, err
		}
		for thRows.Next() {
			th, err := scanThread(thRows)
			if err != nil {
				_ = thRows.Close()
				return WorkspaceExport{}, err
			}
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
		if err := thRows.Err(); err != nil {
			return WorkspaceExport{}, err
		}
	}
	sort.Slice(out.Threads, func(i, j int) bool {
		if !out.Threads[i].CreatedAt.Equal(out.Threads[j].CreatedAt) {
			return out.Threads[i].CreatedAt.Before(out.Threads[j].CreatedAt)
		}
		return out.Threads[i].ID < out.Threads[j].ID
	})

	if len(out.Threads) > 0 {
		threadIdx := make(map[string]int, len(out.Threads))
		for i, th := range out.Threads {
			threadIdx[th.ID] = i
		}
		for _, chunk := range pageChunks {
			pagePH, pageArgs := inClauseArgs(chunk)
			pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
			cmRows, err := s.reader.QueryContext(ctx, `
				SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
					c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
				FROM comment c
				JOIN app_user u ON u.id = c.author_id
				JOIN thread t ON t.id = c.thread_id
				WHERE c.workspace_id = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL AND c.page_id IN (`+pagePH+`);`, pQueryArgs...)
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
			if err := cmRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}
		}
		for i := range out.Threads {
			if len(out.Threads[i].Comments) > 1 {
				sort.Slice(out.Threads[i].Comments, func(a, b int) bool {
					if !out.Threads[i].Comments[a].CreatedAt.Equal(out.Threads[i].Comments[b].CreatedAt) {
						return out.Threads[i].Comments[a].CreatedAt.Before(out.Threads[i].Comments[b].CreatedAt)
					}
					return out.Threads[i].Comments[a].ID < out.Threads[i].Comments[b].ID
				})
			}
		}
	}

	// Comment reactions and page metadata revisions scoped to subtree pages.
	for _, chunk := range pageChunks {
		pagePH, pageArgs := inClauseArgs(chunk)
		pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
		rxRows, err := s.reader.QueryContext(ctx, `
			SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
			FROM comment_reaction cr
			LEFT JOIN app_user u ON u.id = cr.user_id
			JOIN comment c ON c.id = cr.comment_id AND c.workspace_id = cr.workspace_id
			JOIN thread t ON t.id = c.thread_id AND t.workspace_id = c.workspace_id
			WHERE cr.workspace_id = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL AND cr.page_id IN (`+pagePH+`);`, pQueryArgs...)
		if err != nil {
			return WorkspaceExport{}, err
		}
		for rxRows.Next() {
			r, err := scanCommentReaction(rxRows)
			if err != nil {
				_ = rxRows.Close()
				return WorkspaceExport{}, err
			}
			out.CommentReactions = append(out.CommentReactions, r)
		}
		if err := rxRows.Close(); err != nil {
			return WorkspaceExport{}, err
		}
		if err := rxRows.Err(); err != nil {
			return WorkspaceExport{}, err
		}

		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders
		pmrRows, err := s.reader.QueryContext(ctx, `
			SELECT id, workspace_id, page_id, page_version, actor_id,
				before_title, before_icon, before_cover,
				after_title, after_icon, after_cover, created_at
			FROM page_meta_revision
			WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`, pQueryArgs...)
		if err != nil {
			return WorkspaceExport{}, err
		}
		for pmrRows.Next() {
			pmr, err := scanPageMetaRevision(pmrRows)
			if err != nil {
				_ = pmrRows.Close()
				return WorkspaceExport{}, err
			}
			out.PageMetaRevisions = append(out.PageMetaRevisions, pmr)
		}
		if err := pmrRows.Close(); err != nil {
			return WorkspaceExport{}, err
		}
		if err := pmrRows.Err(); err != nil {
			return WorkspaceExport{}, err
		}
	}
	sort.Slice(out.CommentReactions, func(i, j int) bool {
		if !out.CommentReactions[i].CreatedAt.Equal(out.CommentReactions[j].CreatedAt) {
			return out.CommentReactions[i].CreatedAt.Before(out.CommentReactions[j].CreatedAt)
		}
		return out.CommentReactions[i].ID < out.CommentReactions[j].ID
	})
	sort.Slice(out.PageMetaRevisions, func(i, j int) bool {
		if out.PageMetaRevisions[i].PageID != out.PageMetaRevisions[j].PageID {
			return out.PageMetaRevisions[i].PageID < out.PageMetaRevisions[j].PageID
		}
		if out.PageMetaRevisions[i].PageVersion != out.PageMetaRevisions[j].PageVersion {
			return out.PageMetaRevisions[i].PageVersion < out.PageMetaRevisions[j].PageVersion
		}
		return out.PageMetaRevisions[i].ID < out.PageMetaRevisions[j].ID
	})

	// File references scoped to subtree pages (ready / non-deleted).
	for _, chunk := range pageChunks {
		pagePH, pageArgs := inClauseArgs(chunk)
		pQueryArgs := append([]any{in.WorkspaceID}, pageArgs...)
		// #nosec G202 -- selectFileCols and pagePH are constant column list and fixed placeholders
		fRows, err := s.reader.QueryContext(ctx, selectFileCols+` WHERE workspace_id = ? AND deleted_at IS NULL AND status = 'ready' AND page_id IN (`+pagePH+`);`, pQueryArgs...)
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
			if err := fRows.Err(); err != nil {
				return WorkspaceExport{}, err
			}
		}
	}
	sort.Slice(out.Files, func(i, j int) bool {
		if !out.Files[i].CreatedAt.Equal(out.Files[j].CreatedAt) {
			return out.Files[i].CreatedAt.Before(out.Files[j].CreatedAt)
		}
		return out.Files[i].ID < out.Files[j].ID
	})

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
	memberUserByMemID := buildMemberUserMap(wmList)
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
		ep := buildExportPage(p, memberUserByMemID)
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
	var tpls []CollectionTemplate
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
		ct, err := s.ListCollectionTemplates(ctx, workspaceID, c.ID)
		if err != nil {
			return nil, nil, err
		}
		tpls = append(tpls, ct...)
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
	if err := writeRaw(`,"collection_templates":`); err != nil {
		return nil, nil, err
	}
	if err := writeVal(tpls); err != nil {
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
		var updatedAt SQLTime
		if err := rvRows.Scan(&rv.RowPageID, &rv.PropertyID, &rv.Value, &rv.Version, &updatedAt); err != nil {
			_ = rvRows.Close()
			return nil, nil, err
		}
		rv.UpdatedAt = updatedAt.Time()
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

	// Stream page_acls
	if err := writeRaw(`],"page_acls":[`); err != nil {
		return nil, nil, err
	}
	aclRows, err := s.reader.QueryContext(ctx, `
		SELECT pa.id, pa.page_id, pa.user_id, pa.role, pa.created_by, pa.created_at, pa.updated_at
		FROM page_acl pa
		JOIN page p ON p.id = pa.page_id AND p.workspace_id = pa.workspace_id
		WHERE pa.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY pa.page_id ASC, pa.created_at ASC, pa.id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for aclRows.Next() {
		if err := countRow(); err != nil {
			_ = aclRows.Close()
			return nil, nil, err
		}
		ea, err := scanExportPageACL(aclRows)
		if err != nil {
			_ = aclRows.Close()
			return nil, nil, err
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = aclRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(ea); err != nil {
			_ = aclRows.Close()
			return nil, nil, err
		}
	}
	if err := aclRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := aclRows.Err(); err != nil {
		return nil, nil, err
	}

	// Stream row_relations
	if err := writeRaw(`],"row_relations":[`); err != nil {
		return nil, nil, err
	}
	rrRows, err := s.reader.QueryContext(ctx, s.rebind(`
		SELECT rr.workspace_id, rr.source_row_page_id, rr.property_id, rr.target_row_page_id, rr.position, rr.created_at
		FROM row_relation rr
		JOIN page sp ON sp.id = rr.source_row_page_id AND sp.workspace_id = rr.workspace_id
		JOIN page tp ON tp.id = rr.target_row_page_id AND tp.workspace_id = rr.workspace_id
		JOIN property pr ON pr.id = rr.property_id AND pr.workspace_id = rr.workspace_id
		WHERE rr.workspace_id = ? AND sp.deleted_at IS NULL AND tp.deleted_at IS NULL AND pr.deleted_at IS NULL
		ORDER BY rr.source_row_page_id ASC, rr.property_id ASC, rr.position ASC, rr.target_row_page_id ASC;`), workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for rrRows.Next() {
		if err := countRow(); err != nil {
			_ = rrRows.Close()
			return nil, nil, err
		}
		var rr RowRelation
		var createdAt SQLTime
		if err := rrRows.Scan(&rr.WorkspaceID, &rr.SourceRowPageID, &rr.PropertyID, &rr.TargetRowPageID, &rr.Position, &createdAt); err != nil {
			_ = rrRows.Close()
			return nil, nil, err
		}
		rr.CreatedAt = createdAt.Time()
		if !first {
			if err := writeRaw(","); err != nil {
				_ = rrRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(rr); err != nil {
			_ = rrRows.Close()
			return nil, nil, err
		}
	}
	if err := rrRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := rrRows.Err(); err != nil {
		return nil, nil, err
	}

	// Stream comment_reactions
	if err := writeRaw(`],"comment_reactions":[`); err != nil {
		return nil, nil, err
	}
	rxRows, err := s.reader.QueryContext(ctx, `
		SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
		FROM comment_reaction cr
		LEFT JOIN app_user u ON u.id = cr.user_id
		JOIN comment c ON c.id = cr.comment_id AND c.workspace_id = cr.workspace_id
		JOIN thread t ON t.id = c.thread_id AND t.workspace_id = c.workspace_id
		JOIN page p ON p.id = cr.page_id AND p.workspace_id = cr.workspace_id
		WHERE cr.workspace_id = ? AND c.deleted_at IS NULL AND t.deleted_at IS NULL AND p.deleted_at IS NULL
		ORDER BY cr.created_at ASC, cr.id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for rxRows.Next() {
		if err := countRow(); err != nil {
			_ = rxRows.Close()
			return nil, nil, err
		}
		r, err := scanCommentReaction(rxRows)
		if err != nil {
			_ = rxRows.Close()
			return nil, nil, err
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = rxRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(r); err != nil {
			_ = rxRows.Close()
			return nil, nil, err
		}
	}
	if err := rxRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := rxRows.Err(); err != nil {
		return nil, nil, err
	}

	// Stream page_meta_revisions
	if err := writeRaw(`],"page_meta_revisions":[`); err != nil {
		return nil, nil, err
	}
	pmrRows, err := s.reader.QueryContext(ctx, `
		SELECT pmr.id, pmr.workspace_id, pmr.page_id, pmr.page_version, pmr.actor_id,
			pmr.before_title, pmr.before_icon, pmr.before_cover,
			pmr.after_title, pmr.after_icon, pmr.after_cover, pmr.created_at
		FROM page_meta_revision pmr
		JOIN page p ON p.id = pmr.page_id AND p.workspace_id = pmr.workspace_id
		WHERE pmr.workspace_id = ? AND p.deleted_at IS NULL
		ORDER BY pmr.page_id ASC, pmr.page_version ASC, pmr.id ASC;`, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	first = true
	for pmrRows.Next() {
		if err := countRow(); err != nil {
			_ = pmrRows.Close()
			return nil, nil, err
		}
		pmr, err := scanPageMetaRevision(pmrRows)
		if err != nil {
			_ = pmrRows.Close()
			return nil, nil, err
		}
		if !first {
			if err := writeRaw(","); err != nil {
				_ = pmrRows.Close()
				return nil, nil, err
			}
		}
		first = false
		if err := writeVal(pmr); err != nil {
			_ = pmrRows.Close()
			return nil, nil, err
		}
	}
	if err := pmrRows.Close(); err != nil {
		return nil, nil, err
	}
	if err := pmrRows.Err(); err != nil {
		return nil, nil, err
	}

	// Stream page_templates
	if err := writeRaw(`],"page_templates":[`); err != nil {
		return nil, nil, err
	}
	pageTpls, err := s.ListPageTemplates(ctx, workspaceID)
	if err != nil {
		return nil, nil, err
	}
	for i, pt := range pageTpls {
		if err := countRow(); err != nil {
			return nil, nil, err
		}
		if i > 0 {
			if err := writeRaw(","); err != nil {
				return nil, nil, err
			}
		}
		if err := writeVal(pt); err != nil {
			return nil, nil, err
		}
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

	insertCutoffStr := formatTime(time.Now().UTC().Add(-24 * time.Hour))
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
					WHERE br.op = 'insert'
					  AND br.created_at < ?
					  AND NOT EXISTS (
						SELECT 1
						FROM block_revision o
						WHERE o.page_id = br.page_id
						  AND o.op <> 'insert'
					  )
					ORDER BY br.created_at ASC, br.id ASC
					LIMIT ?
				);`, insertCutoffStr, batchSize)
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

func buildMemberUserMap(wmList []WorkspaceMember) map[string]string {
	m := make(map[string]string, len(wmList))
	for _, wm := range wmList {
		if wm.MembershipID != "" && wm.UserID != "" {
			m[wm.MembershipID] = wm.UserID
		}
	}
	return m
}

func buildExportPage(p Page, memberUserByMemID map[string]string) ExportPage {
	var ownerUserID *string
	if p.OwnerMemberID != nil && *p.OwnerMemberID != "" {
		if uid, ok := memberUserByMemID[*p.OwnerMemberID]; ok && uid != "" {
			u := uid
			ownerUserID = &u
		}
	}
	return ExportPage{
		ID:              p.ID,
		ParentPageID:    p.ParentPageID,
		CollectionID:    p.CollectionID,
		OwnerMemberID:   p.OwnerMemberID,
		OwnerUserID:     ownerUserID,
		GeneralRole:     p.GeneralRole,
		Kind:            p.Kind,
		Title:           p.Title,
		Icon:            p.Icon,
		Cover:           p.Cover,
		Slug:            p.Slug,
		Depth:           p.Depth,
		Restricted:      p.Restricted,
		RowNumber:       p.RowNumber,
		OrderKey:        p.OrderKey,
		Version:         p.Version,
		CreatedBy:       p.CreatedBy,
		CreatedAt:       p.CreatedAt,
		UpdatedAt:       p.UpdatedAt,
		ArchivedAt:      p.ArchivedAt,
		EditProtected:   p.EditProtected,
		ProtectManagers: p.ProtectManagers,
	}
}

func scanExportPageACL(row rowScanner) (ExportPageACL, error) {
	var ea ExportPageACL
	var createdBy sql.NullString
	var createdAt, updatedAt SQLTime
	if err := row.Scan(&ea.ID, &ea.PageID, &ea.UserID, &ea.Role, &createdBy, &createdAt, &updatedAt); err != nil {
		return ExportPageACL{}, err
	}
	if createdBy.Valid && createdBy.String != "" {
		v := createdBy.String
		ea.CreatedBy = &v
	}
	ea.CreatedAt = createdAt.Time()
	ea.UpdatedAt = updatedAt.Time()
	return ea, nil
}

// PropsRewriteMaps configures ID and workspace-slug rewriting inside block or comment JSON payloads.
type PropsRewriteMaps struct {
	SrcWorkspaceSlug string
	DstWorkspaceSlug string
	FileIDMap        map[string]string
	PageIDMap        map[string]string
	MovedPageSet     map[string]struct{}
	CollectionIDMap  map[string]string
	ViewIDMap        map[string]string
}

// RewritePropsLinksAndIDs rewrites file, page, collection, view, and internal link references
// inside a JSON props or rich-text spans string, reporting whether any value changed.
func RewritePropsLinksAndIDs(raw string, maps PropsRewriteMaps) (string, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}", false
	}
	var val any
	if err := json.Unmarshal([]byte(trimmed), &val); err != nil {
		return raw, false
	}
	changed := false
	rewritten := rewriteJSONValue("", val, maps, &changed)
	if !changed {
		return raw, false
	}
	out, err := json.Marshal(rewritten)
	if err != nil {
		return raw, false
	}
	return string(out), true
}

func rewriteJSONValue(key string, val any, maps PropsRewriteMaps, changed *bool) any {
	switch v := val.(type) {
	case map[string]any:
		if typ, _ := v["t"].(string); typ == "mention" {
			if kind, _ := v["k"].(string); kind == "page" {
				if rawID, ok := v["id"].(string); ok && len(maps.PageIDMap) > 0 {
					if mapped, exists := lookupMapCI(maps.PageIDMap, rawID); exists && mapped != rawID {
						v["id"] = mapped
						*changed = true
					}
				}
			}
		}
		for k, item := range v {
			v[k] = rewriteJSONValue(k, item, maps, changed)
		}
		return v
	case []any:
		for i, item := range v {
			if key == "_file_ids" && len(maps.FileIDMap) > 0 {
				if s, ok := item.(string); ok {
					if mapped, exists := maps.FileIDMap[s]; exists && mapped != s {
						v[i] = mapped
						*changed = true
						continue
					}
				}
			}
			v[i] = rewriteJSONValue("", item, maps, changed)
		}
		return v
	case string:
		switch key {
		case "file_id", "scene_file_id", "_preview_file_id":
			if mapped, exists := maps.FileIDMap[v]; exists && mapped != v {
				*changed = true
				return mapped
			}
		case "page_id":
			if mapped, exists := lookupMapCI(maps.PageIDMap, v); exists && mapped != v {
				*changed = true
				return mapped
			}
		case "collection_id":
			if mapped, exists := lookupMapCI(maps.CollectionIDMap, v); exists && mapped != v {
				*changed = true
				return mapped
			}
		case "view_id":
			if mapped, exists := lookupMapCI(maps.ViewIDMap, v); exists && mapped != v {
				*changed = true
				return mapped
			}
		case "href", "url":
			if rw, ok := rewriteInternalPageURL(v, maps); ok {
				*changed = true
				return rw
			}
		}
		if len(maps.FileIDMap) > 0 {
			if strings.HasPrefix(v, "/f/") {
				idPart := strings.TrimPrefix(v, "/f/")
				suffix := ""
				if idx := strings.IndexAny(idPart, "?#"); idx >= 0 {
					suffix = idPart[idx:]
					idPart = idPart[:idx]
				}
				if mapped, exists := maps.FileIDMap[idPart]; exists && mapped != idPart {
					*changed = true
					return "/f/" + mapped + suffix
				}
			}
			if strings.HasPrefix(v, "/api/v1/files/") {
				idPart := strings.TrimPrefix(v, "/api/v1/files/")
				suffix := ""
				if idx := strings.IndexAny(idPart, "?#"); idx >= 0 {
					suffix = idPart[idx:]
					idPart = idPart[:idx]
				}
				if mapped, exists := maps.FileIDMap[idPart]; exists && mapped != idPart {
					*changed = true
					return "/api/v1/files/" + mapped + suffix
				}
			}
		}
		return v
	default:
		return val
	}
}

func lookupMapCI(m map[string]string, k string) (string, bool) {
	if len(m) == 0 || k == "" {
		return "", false
	}
	if v, ok := m[k]; ok {
		return v, true
	}
	if v, ok := m[strings.ToLower(k)]; ok {
		return v, true
	}
	return "", false
}

func rewriteInternalPageURL(rawURL string, maps PropsRewriteMaps) (string, bool) {
	if maps.DstWorkspaceSlug == "" || !strings.HasPrefix(rawURL, "/") || strings.HasPrefix(rawURL, "//") {
		return rawURL, false
	}
	u, err := url.Parse(rawURL)
	if err != nil || u.Scheme != "" || u.Host != "" || !strings.HasPrefix(u.Path, "/") {
		return rawURL, false
	}
	trimmed := strings.TrimPrefix(u.Path, "/")
	parts := strings.Split(trimmed, "/")

	var newPath string
	switch {
	case len(parts) >= 4 && parts[0] == "w" && parts[2] == "p":
		pid := strings.ToLower(parts[3])
		if !ids.IsValid(pid) {
			return rawURL, false
		}
		newPID, ok := resolveTargetPageForRewrite(pid, parts[1], maps)
		if !ok {
			return rawURL, false
		}
		rest := ""
		if len(parts) > 4 {
			rest = "/" + strings.Join(parts[4:], "/")
		}
		newPath = "/w/" + maps.DstWorkspaceSlug + "/p/" + newPID + rest

	case len(parts) >= 6 && parts[0] == "r" && parts[1] != "" && parts[2] == "w" && parts[4] == "p":
		pid := strings.ToLower(parts[5])
		if !ids.IsValid(pid) {
			return rawURL, false
		}
		newPID, ok := resolveTargetPageForRewrite(pid, parts[3], maps)
		if !ok {
			return rawURL, false
		}
		rest := ""
		if len(parts) > 6 {
			rest = "/" + strings.Join(parts[6:], "/")
		}
		newPath = "/r/" + parts[1] + "/w/" + maps.DstWorkspaceSlug + "/p/" + newPID + rest

	case len(parts) >= 2 && parts[0] == "p":
		pid := strings.ToLower(parts[1])
		if !ids.IsValid(pid) {
			return rawURL, false
		}
		newPID, ok := resolveTargetPageForRewrite(pid, "", maps)
		if !ok {
			return rawURL, false
		}
		rest := ""
		if len(parts) > 2 {
			rest = "/" + strings.Join(parts[2:], "/")
		}
		newPath = "/w/" + maps.DstWorkspaceSlug + "/p/" + newPID + rest

	default:
		return rawURL, false
	}

	if u.RawQuery != "" {
		newPath += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		newPath += "#" + u.Fragment
	}
	if newPath == rawURL {
		return rawURL, false
	}
	return newPath, true
}

func resolveTargetPageForRewrite(pid, wsSlug string, maps PropsRewriteMaps) (string, bool) {
	if len(maps.PageIDMap) > 0 {
		if mapped, ok := lookupMapCI(maps.PageIDMap, pid); ok {
			return mapped, true
		}
		return "", false
	}
	if len(maps.MovedPageSet) > 0 {
		if _, ok := maps.MovedPageSet[pid]; ok {
			_ = wsSlug
			return pid, true
		}
	}
	return "", false
}

// ImportWarning describes a fail-closed privacy, ACL, or media adjustment during workspace import.
type ImportWarning struct {
	Code         string `json:"code"`
	Message      string `json:"message"`
	PageID       string `json:"page_id,omitempty"`
	SourcePageID string `json:"source_page_id,omitempty"`
	UserID       string `json:"user_id,omitempty"`
	FileID       string `json:"file_id,omitempty"`
}

// PreparedImportBlock carries a validated, remapped block ready for transactional persistence.
type PreparedImportBlock struct {
	SourceID      string
	NewID         string
	NewPageID     string
	ParentBlockID *string
	Depth         int
	OrderKey      string
	Type          string
	Props         string
	PlainText     string
	Version       int64
	CreatedBy     string
	CreatedAt     time.Time
	UpdatedAt     time.Time
	PageLinks     []string
}

// PreparedImportFile carries a validated, page-scoped file record ready for transactional persistence.
type PreparedImportFile struct {
	SourceID   string
	NewID      string
	NewPageID  string
	NewBlockID *string
	UploaderID string
	Name       string
	MIME       string
	SizeBytes  int64
	SHA256     string
	StorageKey string
	Width      *int
	Height     *int
	CreatedAt  time.Time
}

// ImportWorkspaceInput configures an atomic full-model workspace import inside a single DB transaction.
type ImportWorkspaceInput struct {
	WorkspaceID        string
	ActorID            string
	TargetParentPageID *string
	StripPrivacy       bool
	Export             *WorkspaceExport
	PageIDMap          map[string]string
	PageCovers         map[string]*string
	CollectionIDMap    map[string]string
	PropertyIDMap      map[string]string
	ViewIDMap          map[string]string
	BlockIDMap         map[string]string
	FileIDMap          map[string]string
	Blocks             []PreparedImportBlock
	Files              []PreparedImportFile
	CommentBodies      map[string]string
	InitialWarnings    []ImportWarning
	Now                time.Time
	BeforeCommit       func() error
}

// ImportWorkspaceResult summarizes counts and structured warnings from an atomic workspace import.
type ImportWorkspaceResult struct {
	ImportedPages             int
	ImportedRows              int
	ImportedCollections       int
	ImportedBlocks            int
	ImportedFiles             int
	ImportedThreads           int
	ImportedComments          int
	ImportedCommentReactions  int
	ImportedPageMetaRevisions int
	ImportedPageTemplates     int
	ImportedACLs              int
	FirstPageID               string
	Warnings                  []ImportWarning
}

// ImportWorkspaceSnapshotTx atomically imports pages (doc, collection, row), privacy/ACL metadata,
// collections, properties, views, row_values, files, blocks, page_links, threads, comments, and FTS
// inside a single writer transaction.
func (s *Store) ImportWorkspaceSnapshotTx(ctx context.Context, in ImportWorkspaceInput) (ImportWorkspaceResult, error) {
	var res ImportWorkspaceResult
	res.Warnings = append([]ImportWarning(nil), in.InitialWarnings...)
	if in.WorkspaceID == "" || in.ActorID == "" || in.Export == nil {
		return res, errors.New("workspace_id, actor_id, and export are required")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	// Fail closed at store boundary if any file attempts to enter without a page_id.
	for _, fl := range in.Files {
		if fl.NewPageID == "" {
			return res, errors.New("imported file requires non-empty page_id")
		}
	}

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var wsKind string
		if err := tx.QueryRowContext(ctx, `SELECT kind FROM workspace WHERE id = ? AND deleted_at IS NULL;`, in.WorkspaceID).Scan(&wsKind); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		var actorMemID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, in.WorkspaceID, in.ActorID).Scan(&actorMemID); errors.Is(err, sql.ErrNoRows) {
			return ErrForbidden
		} else if err != nil {
			return err
		}

		// Load active destination workspace memberships.
		activeDstMembers := make(map[string]string) // user_id -> membership_id
		mRows, err := tx.QueryContext(ctx, `
			SELECT m.user_id, m.id
			FROM membership m
			JOIN app_user u ON u.id = m.user_id
			WHERE m.workspace_id = ? AND u.deactivated_at IS NULL;`, in.WorkspaceID)
		if err != nil {
			return err
		}
		for mRows.Next() {
			var uid, mid string
			if serr := mRows.Scan(&uid, &mid); serr != nil {
				_ = mRows.Close()
				return serr
			}
			activeDstMembers[uid] = mid
		}
		if err := mRows.Close(); err != nil {
			return err
		}
		if err := mRows.Err(); err != nil {
			return err
		}

		// Load existing app_user IDs referenced by attribution fields to preserve valid FKs.
		existingUsers, err := loadExistingAppUsersTx(ctx, tx, in.Export, in.Blocks, in.Files, in.ActorID)
		if err != nil {
			return err
		}
		resolveUser := func(uid, fallback string) string {
			if uid != "" && existingUsers[uid] {
				return uid
			}
			return fallback
		}

		exportMemberUserByMemID := make(map[string]string, len(in.Export.Members))
		for _, em := range in.Export.Members {
			if em.MembershipID != "" && em.UserID != "" {
				exportMemberUserByMemID[em.MembershipID] = em.UserID
			}
		}

		resolvePagePrivacy := func(src ExportPage, newPageID string) (ownerMemID *string, restricted bool, generalRole *string) {
			if in.StripPrivacy {
				if wsKind != "shared" {
					memID := actorMemID
					return &memID, false, nil
				}
				return nil, false, nil
			}
			restricted = src.Restricted
			if src.GeneralRole != nil {
				gr := strings.TrimSpace(*src.GeneralRole)
				if gr == "view" || gr == "comment" || gr == "edit" {
					generalRole = &gr
				}
			}
			var srcOwnerUID string
			if src.OwnerUserID != nil && *src.OwnerUserID != "" {
				srcOwnerUID = *src.OwnerUserID
			} else if src.OwnerMemberID != nil && *src.OwnerMemberID != "" {
				srcOwnerUID = exportMemberUserByMemID[*src.OwnerMemberID]
			}
			hadOwner := srcOwnerUID != "" || (src.OwnerMemberID != nil && *src.OwnerMemberID != "")

			if wsKind != "shared" {
				memID := actorMemID
				ownerMemID = &memID
				if hadOwner && srcOwnerUID != "" && srcOwnerUID != in.ActorID {
					res.Warnings = append(res.Warnings, ImportWarning{
						Code:         "private_owner_unmapped",
						Message:      "Private page owner was reassigned to the destination private workspace owner.",
						PageID:       newPageID,
						SourcePageID: src.ID,
						UserID:       srcOwnerUID,
					})
				}
				return ownerMemID, restricted, generalRole
			}

			if hadOwner {
				if dstMemID, ok := activeDstMembers[srcOwnerUID]; ok && srcOwnerUID != "" {
					mid := dstMemID
					ownerMemID = &mid
					return ownerMemID, restricted, generalRole
				}
				// Fail closed: do NOT widen an unmapped private page to workspace-visible.
				res.Warnings = append(res.Warnings, ImportWarning{
					Code:         "private_owner_unmapped",
					Message:      "Private page owner is not an active member of the destination workspace; page was kept restricted.",
					PageID:       newPageID,
					SourcePageID: src.ID,
					UserID:       srcOwnerUID,
				})
				return nil, true, nil
			}
			return nil, restricted, generalRole
		}

		// Pre-compute page plain-text bodies in memory from blocks so FTS can be populated in batches
		// during import without per-page SELECTs or O(N^2) FTS5 DELETE scans.
		pageBodyParts := make(map[string][]string, len(in.PageIDMap))
		for _, b := range in.Blocks {
			if b.NewPageID == "" || strings.TrimSpace(b.PlainText) == "" {
				continue
			}
			pageBodyParts[b.NewPageID] = append(pageBodyParts[b.NewPageID], b.PlainText)
		}
		pageBodyByNewID := make(map[string]string, len(pageBodyParts))
		for pid, parts := range pageBodyParts {
			pageBodyByNewID[pid] = strings.Join(parts, "\n")
		}

		// Preload non-deleted slugs once for O(1) conflict-free slug allocation inside the tx.
		usedSlugs := make(map[string]bool)
		slugRows, err := tx.QueryContext(ctx, `SELECT slug FROM page WHERE workspace_id = ? AND deleted_at IS NULL;`, in.WorkspaceID)
		if err != nil {
			return err
		}
		for slugRows.Next() {
			var sl string
			if serr := slugRows.Scan(&sl); serr != nil {
				_ = slugRows.Close()
				return serr
			}
			usedSlugs[sl] = true
		}
		if err := slugRows.Close(); err != nil {
			return err
		}
		if err := slugRows.Err(); err != nil {
			return err
		}
		allocSlug := func(base string) string {
			candidate := base
			if !usedSlugs[candidate] {
				usedSlugs[candidate] = true
				return candidate
			}
			for i := 2; i < 1000; i++ {
				candidate = fmt.Sprintf("%s-%d", truncateSlugBase(base, 54), i)
				if !usedSlugs[candidate] {
					usedSlugs[candidate] = true
					return candidate
				}
			}
			for {
				candidate = fmt.Sprintf("%s-%s", truncateSlugBase(base, 48), ids.New()[:8])
				if !usedSlugs[candidate] {
					usedSlugs[candidate] = true
					return candidate
				}
			}
		}

		var targetParentID string
		var targetParentDepth int
		var hasTargetParent bool
		if in.TargetParentPageID != nil && strings.TrimSpace(*in.TargetParentPageID) != "" {
			targetParentID = strings.TrimSpace(*in.TargetParentPageID)
			var parentKind string
			if err := tx.QueryRowContext(ctx, `SELECT depth, kind FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
				in.WorkspaceID, targetParentID).Scan(&targetParentDepth, &parentKind); errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			} else if err != nil {
				return err
			}
			if parentKind == "row" {
				return fmt.Errorf("%w: target parent page cannot be a database row", ErrInvalidMove)
			}
			hasTargetParent = true
		}

		// 1. Insert non-row pages (doc + collection) in topological parent-before-child order using batched INSERTs.
		nonRowPages := sortNonRowExportPages(in.Export.Pages)
		importedPageDepth := make(map[string]int, len(in.Export.Pages))
		importedPageArchived := make(map[string]bool, len(in.Export.Pages))
		importedPageByNewID := make(map[string]ExportPage, len(in.Export.Pages))
		validTargetPages := make(map[string]bool, len(in.Export.Pages))
		pageSiblingLastOrder := make(map[string]string)

		nextPageOrderKey := func(parentPtr *string, srcOrderKey string) (string, error) {
			pKey := ""
			if parentPtr != nil {
				pKey = *parentPtr
			}
			last, loaded := pageSiblingLastOrder[pKey]
			if !loaded {
				if pKey != "" && validTargetPages[pKey] {
					last = ""
				} else if pKey == "" {
					if qerr := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(order_key), '') FROM page WHERE workspace_id = ? AND parent_page_id IS NULL AND deleted_at IS NULL;`, in.WorkspaceID).Scan(&last); qerr != nil {
						return "", qerr
					}
				} else {
					if qerr := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(order_key), '') FROM page WHERE workspace_id = ? AND parent_page_id = ? AND deleted_at IS NULL;`, in.WorkspaceID, pKey).Scan(&last); qerr != nil {
						return "", qerr
					}
				}
				pageSiblingLastOrder[pKey] = last
			}
			trimmedOK := strings.TrimSpace(srcOrderKey)
			var okKey string
			if pKey != "" && validTargetPages[pKey] && trimmedOK != "" && trimmedOK > last {
				okKey = trimmedOK
			} else {
				okKey = keyBetween(last, "")
			}
			pageSiblingLastOrder[pKey] = okKey
			return okKey, nil
		}

		type pendingPageFTSEntry struct {
			pageID string
			title  string
		}
		var pendingPageFTS []pendingPageFTSEntry
		isPG := s.isPostgres()

		const pageBatchLimit = 50
		type pageInsertRow struct {
			id              string
			parentPtr       *string
			ownerMemID      *string
			kind            string
			title           string
			icon            *string
			cover           *string
			slug            string
			depth           int
			restricted      bool
			generalRole     *string
			orderKey        string
			createdBy       string
			createdAt       time.Time
			updatedAt       time.Time
			archivedVal     any
			editProtected   bool
			protectManagers bool
			body            string
		}
		nonRowBatch := make([]pageInsertRow, 0, pageBatchLimit)
		nonRowBatchIDs := make(map[string]bool, pageBatchLimit)

		flushNonRowBatch := func() error {
			if len(nonRowBatch) == 0 {
				return nil
			}
			rowTuple := `(?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?, ?, ?, ?)`
			cols := `id, workspace_id, parent_page_id, collection_id, owner_member_id, kind, title, icon, cover, slug, depth, restricted, general_role, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at, archived_at, edit_protected, protect_managers`
			argsPerRow := 20
			if isPG {
				cols += `, search`
				rowTuple = `(?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?, ?, ?, ?, setweight(to_tsvector('english', coalesce(?, '')), 'A') || setweight(to_tsvector('english', coalesce(?, '')), 'B'))`
				argsPerRow = 22
			}
			args := make([]any, 0, len(nonRowBatch)*argsPerRow)
			for _, pr := range nonRowBatch {
				cStr := formatTime(pr.createdAt)
				uStr := formatTime(pr.updatedAt)
				args = append(args,
					pr.id, in.WorkspaceID, nullStringPtr(pr.parentPtr), nullStringPtr(pr.ownerMemID),
					pr.kind, pr.title, nullStringPtr(pr.icon), nullStringPtr(pr.cover), pr.slug, pr.depth,
					s.boolParam(pr.restricted), nullStringPtr(pr.generalRole), pr.orderKey,
					pr.createdBy, pr.createdBy, cStr, uStr, pr.archivedVal,
					s.boolParam(pr.editProtected), s.boolParam(pr.protectManagers),
				)
				if isPG {
					args = append(args, pr.title, pr.body)
				}
			}
			// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
			q := `INSERT INTO page (` + cols + `) VALUES ` + repeatValuesPlaceholders(rowTuple, len(nonRowBatch)) + `;`
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
			nonRowBatch = nonRowBatch[:0]
			clear(nonRowBatchIDs)
			return nil
		}

		for _, src := range nonRowPages {
			newPageID, ok := in.PageIDMap[src.ID]
			if !ok || newPageID == "" {
				continue
			}
			kind := strings.TrimSpace(src.Kind)
			if kind != "collection" {
				kind = "doc"
			}
			title := strings.TrimSpace(src.Title)
			if title == "" {
				title = "Untitled"
			}
			var parentPtr *string
			depth := 0
			if src.ParentPageID != nil && *src.ParentPageID != "" {
				if np, pok := in.PageIDMap[*src.ParentPageID]; pok {
					if pd, dok := importedPageDepth[np]; dok {
						if pd+1 <= MaxPageDepth {
							pCopy := np
							parentPtr = &pCopy
							depth = pd + 1
						} else if hasTargetParent {
							return fmt.Errorf("%w: page nesting exceeds maximum depth (%d)", ErrInvalidMove, MaxPageDepth)
						}
					}
				}
			}
			if parentPtr == nil && hasTargetParent {
				if targetParentDepth+1 > MaxPageDepth {
					return fmt.Errorf("%w: page nesting exceeds maximum depth (%d)", ErrInvalidMove, MaxPageDepth)
				}
				pCopy := targetParentID
				parentPtr = &pCopy
				depth = targetParentDepth + 1
			}

			// Flush buffered parents before inserting any child referencing a buffered parent_page_id.
			if (parentPtr != nil && nonRowBatchIDs[*parentPtr]) || len(nonRowBatch) >= pageBatchLimit {
				if err := flushNonRowBatch(); err != nil {
					return err
				}
			}

			baseSlug := normalizeSlug(src.Slug, normalizeSlug(title, "untitled"))
			slug := allocSlug(baseSlug)
			orderKey, oerr := nextPageOrderKey(parentPtr, src.OrderKey)
			if oerr != nil {
				return oerr
			}

			ownerMemID, restricted, generalRole := resolvePagePrivacy(src, newPageID)
			editProtected := src.EditProtected
			protectManagers := src.ProtectManagers
			if in.StripPrivacy {
				editProtected = false
				protectManagers = false
			}
			createdBy := resolveUser(src.CreatedBy, in.ActorID)
			createdAt := src.CreatedAt.UTC()
			if createdAt.IsZero() {
				createdAt = now
			}
			updatedAt := src.UpdatedAt.UTC()
			if updatedAt.IsZero() {
				updatedAt = now
			}
			var archivedVal any
			if src.ArchivedAt != nil && !src.ArchivedAt.IsZero() {
				archivedVal = formatTime(src.ArchivedAt.UTC())
				importedPageArchived[newPageID] = true
			}

			var impCover *string
			if mappedCover, ok := in.PageCovers[src.ID]; ok {
				impCover = mappedCover
			} else if src.Cover != nil {
				if pc, pok := ParsePageCover(*src.Cover); pok && pc.Kind != "image" {
					cCopy := *src.Cover
					impCover = &cCopy
				}
			}

			nonRowBatch = append(nonRowBatch, pageInsertRow{
				id:              newPageID,
				parentPtr:       parentPtr,
				ownerMemID:      ownerMemID,
				kind:            kind,
				title:           title,
				icon:            src.Icon,
				cover:           impCover,
				slug:            slug,
				depth:           depth,
				restricted:      restricted,
				generalRole:     generalRole,
				orderKey:        orderKey,
				createdBy:       createdBy,
				createdAt:       createdAt,
				updatedAt:       updatedAt,
				archivedVal:     archivedVal,
				editProtected:   editProtected,
				protectManagers: protectManagers,
				body:            pageBodyByNewID[newPageID],
			})
			nonRowBatchIDs[newPageID] = true

			importedPageDepth[newPageID] = depth
			importedPageByNewID[newPageID] = src
			validTargetPages[newPageID] = true
			if !isPG && !importedPageArchived[newPageID] {
				pendingPageFTS = append(pendingPageFTS, pendingPageFTSEntry{
					pageID: newPageID,
					title:  title,
				})
			}
			if res.FirstPageID == "" {
				res.FirstPageID = newPageID
			}
			res.ImportedPages++
		}
		if err := flushNonRowBatch(); err != nil {
			return err
		}

		// 2. Insert collections, properties, views, view_configs.
		collPrefixByNewID := make(map[string]string, len(in.Export.Collections))
		collMaxRowNum := make(map[string]int, len(in.Export.Collections))
		for _, srcRow := range in.Export.Pages {
			if srcRow.Kind != "row" || srcRow.CollectionID == nil {
				continue
			}
			if newCID, ok := in.CollectionIDMap[*srcRow.CollectionID]; ok && srcRow.RowNumber != nil && *srcRow.RowNumber > collMaxRowNum[newCID] {
				collMaxRowNum[newCID] = *srcRow.RowNumber
			}
		}

		for _, c := range in.Export.Collections {
			newCID, ok := in.CollectionIDMap[c.ID]
			if !ok || newCID == "" {
				continue
			}
			newHostID, hok := in.PageIDMap[c.PageID]
			if !hok || newHostID == "" {
				continue
			}
			prefix := strings.ToUpper(strings.TrimSpace(c.RowIDPrefix))
			if len(prefix) < 2 || len(prefix) > 6 {
				prefix = "MET"
			}
			schemaVer := c.SchemaVersion
			if schemaVer < 1 {
				schemaVer = 1
			}
			rowSeq := c.RowSeq
			if collMaxRowNum[newCID] > rowSeq {
				rowSeq = collMaxRowNum[newCID]
			}
			cCreated := c.CreatedAt.UTC()
			if cCreated.IsZero() {
				cCreated = now
			}
			cUpdated := c.UpdatedAt.UTC()
			if cUpdated.IsZero() {
				cUpdated = now
			}
			name := strings.TrimSpace(c.Name)
			if name == "" {
				name = "Untitled Database"
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO collection (
					id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				newCID, in.WorkspaceID, newHostID, name, schemaVer, prefix, rowSeq, formatTime(cCreated), formatTime(cUpdated)); err != nil {
				return err
			}
			collPrefixByNewID[newCID] = prefix
			res.ImportedCollections++
		}

		propTypeByNewID := make(map[string]string, len(in.Export.Properties))
		propCfgByNewID := make(map[string]string, len(in.Export.Properties))
		seenCollTitleProp := make(map[string]bool)
		seenCollPropName := make(map[string]bool)
		for idx, pr := range in.Export.Properties {
			newPID, ok := in.PropertyIDMap[pr.ID]
			if !ok || newPID == "" {
				continue
			}
			newCID, cok := in.CollectionIDMap[pr.CollectionID]
			if !cok || newCID == "" {
				continue
			}
			if !validPropertyTypes[pr.Type] {
				continue
			}
			if pr.Type == "title" {
				if seenCollTitleProp[newCID] {
					continue
				}
				seenCollTitleProp[newCID] = true
			}
			pname := strings.TrimSpace(pr.Name)
			if pname == "" {
				pname = "Property"
			}
			nameKey := newCID + ":" + strings.ToLower(pname)
			if seenCollPropName[nameKey] {
				pname = fmt.Sprintf("%s %d", pname, idx+1)
				nameKey = newCID + ":" + strings.ToLower(pname)
			}
			seenCollPropName[nameKey] = true

			cfg := strings.TrimSpace(pr.Config)
			if cfg == "" || !json.Valid([]byte(cfg)) {
				cfg = "{}"
			}
			cfg = remapPropertyConfigJSON(cfg, in.CollectionIDMap, in.PropertyIDMap)
			pos := strings.TrimSpace(pr.Position)
			if pos == "" {
				pos = fmt.Sprintf("%04d", idx+1)
			}
			pCreated := pr.CreatedAt.UTC()
			if pCreated.IsZero() {
				pCreated = now
			}
			pUpdated := pr.UpdatedAt.UTC()
			if pUpdated.IsZero() {
				pUpdated = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO property (
					id, workspace_id, collection_id, name, type, config, position, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				newPID, in.WorkspaceID, newCID, pname, pr.Type, cfg, pos, formatTime(pCreated), formatTime(pUpdated)); err != nil {
				return err
			}
			propTypeByNewID[newPID] = pr.Type
			propCfgByNewID[newPID] = cfg
		}

		seenViewSlug := make(map[string]bool)
		for idx, v := range in.Export.Views {
			newVID, ok := in.ViewIDMap[v.ID]
			if !ok || newVID == "" {
				continue
			}
			newCID, cok := in.CollectionIDMap[v.CollectionID]
			if !cok || newCID == "" {
				continue
			}
			vKind := v.Kind
			if !validViewKinds[vKind] {
				vKind = "table"
			}
			vName := strings.TrimSpace(v.Name)
			if vName == "" {
				vName = "View"
			}
			vSlug := normalizeSlug(v.Slug, normalizeSlug(vName, "view"))
			for n := 2; seenViewSlug[newCID+":"+vSlug]; n++ {
				vSlug = fmt.Sprintf("%s-%d", truncateSlugBase(vSlug, 50), n)
			}
			seenViewSlug[newCID+":"+vSlug] = true

			vPos := strings.TrimSpace(v.Position)
			if vPos == "" {
				vPos = fmt.Sprintf("%04d", idx+1)
			}
			vCreatedBy := resolveUser(v.CreatedBy, in.ActorID)
			vCreated := v.CreatedAt.UTC()
			if vCreated.IsZero() {
				vCreated = now
			}
			vUpdated := v.UpdatedAt.UTC()
			if vUpdated.IsZero() {
				vUpdated = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO view (
					id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				newVID, in.WorkspaceID, newCID, vName, vSlug, vKind, vPos, vCreatedBy, formatTime(vCreated), formatTime(vUpdated)); err != nil {
				return err
			}

			var remappedGroup *string
			if v.GroupByPropertyID != nil && *v.GroupByPropertyID != "" {
				if mp, ok := in.PropertyIDMap[*v.GroupByPropertyID]; ok && ids.IsValid(mp) {
					remappedGroup = &mp
				}
			}
			var remappedCover *string
			if v.CoverPropertyID != nil && *v.CoverPropertyID != "" {
				if mp, ok := in.PropertyIDMap[*v.CoverPropertyID]; ok && ids.IsValid(mp) {
					remappedCover = &mp
				}
			}
			filters := strings.TrimSpace(v.Filters)
			if filters == "" || !json.Valid([]byte(filters)) {
				filters = "[]"
			}
			sorts := strings.TrimSpace(v.Sorts)
			if sorts == "" || !json.Valid([]byte(sorts)) {
				sorts = "[]"
			}
			vis := strings.TrimSpace(v.VisiblePropertyIDs)
			if vis == "" || !json.Valid([]byte(vis)) {
				vis = "[]"
			}
			aggs := strings.TrimSpace(v.Aggregations)
			if aggs == "" || !json.Valid([]byte(aggs)) {
				aggs = "{}"
			}
			viewOpts := strings.TrimSpace(v.ViewOptions)
			if viewOpts == "" || !json.Valid([]byte(viewOpts)) {
				viewOpts = "{}"
			}
			filters = remapPropertyRefsInJSON(filters, in.PropertyIDMap)
			sorts = remapPropertyRefsInJSON(sorts, in.PropertyIDMap)
			vis = remapJSONIDList(vis, in.PropertyIDMap)
			aggs = remapPropertyRefsInJSON(aggs, in.PropertyIDMap)
			viewOpts = remapPropertyRefsInJSON(viewOpts, in.PropertyIDMap)
			rowHeight := strings.TrimSpace(v.RowHeight)
			if rowHeight == "" {
				rowHeight = "compact"
			}
			cfgVer := v.ConfigVersion
			if cfgVer < 1 {
				cfgVer = 1
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO view_config (
					view_id, workspace_id, filters, sorts, group_by_property_id, visible_property_ids, cover_property_id, aggregations, view_options, row_height, version, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				newVID, in.WorkspaceID, filters, sorts, nullStringPtr(remappedGroup), vis, nullStringPtr(remappedCover), aggs, viewOpts, rowHeight, cfgVer, formatTime(vUpdated)); err != nil {
				return err
			}
		}

		// Import collection_templates (preserving at most one is_default per collection).
		seenDefaultTpl := make(map[string]bool)
		for idx, ct := range in.Export.CollectionTemplates {
			newCID, cok := in.CollectionIDMap[ct.CollectionID]
			if !cok || newCID == "" {
				continue
			}
			tName := strings.TrimSpace(ct.Name)
			if tName == "" {
				tName = "Template"
			}
			defVals := strings.TrimSpace(ct.DefaultValues)
			if defVals == "" || !json.Valid([]byte(defVals)) {
				defVals = "{}"
			}
			defVals = remapPropertyRefsInJSON(defVals, in.PropertyIDMap)
			blocksJSON := strings.TrimSpace(ct.BlocksJSON)
			if blocksJSON == "" || !json.Valid([]byte(blocksJSON)) {
				blocksJSON = "[]"
			}
			isDef := ct.IsDefault && !seenDefaultTpl[newCID]
			if isDef {
				seenDefaultTpl[newCID] = true
			}
			pos := strings.TrimSpace(ct.Position)
			if pos == "" {
				pos = fmt.Sprintf("%04d", idx+1)
			}
			var createdBy *string
			if ct.CreatedBy != nil && *ct.CreatedBy != "" && existingUsers[*ct.CreatedBy] {
				cb := *ct.CreatedBy
				createdBy = &cb
			} else {
				cb := in.ActorID
				createdBy = &cb
			}
			tCreated := ct.CreatedAt.UTC()
			if tCreated.IsZero() {
				tCreated = now
			}
			tUpdated := ct.UpdatedAt.UTC()
			if tUpdated.IsZero() {
				tUpdated = now
			}
			if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO collection_template (
					id, workspace_id, collection_id, name, icon, default_values, blocks_json, is_default, position, created_by, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`),
				ids.New(), in.WorkspaceID, newCID, tName, strings.TrimSpace(ct.Icon),
				defVals, blocksJSON, s.boolParam(isDef), pos, nullStringPtr(createdBy),
				formatTime(tCreated), formatTime(tUpdated)); err != nil {
				return err
			}
		}

		// 3. Insert collection row pages & row_values using batched INSERTs.
		usedRowNum := make(map[string]map[int]bool)
		nextRowOrder := make(map[string]string)
		type rowPageInsertRow struct {
			id              string
			collID          string
			ownerMemID      *string
			title           string
			icon            *string
			slug            string
			restricted      bool
			generalRole     *string
			rowNum          int
			orderKey        string
			createdBy       string
			createdAt       time.Time
			updatedAt       time.Time
			archivedVal     any
			editProtected   bool
			protectManagers bool
			body            string
		}
		rowPageBatch := make([]rowPageInsertRow, 0, pageBatchLimit)
		flushRowPageBatch := func() error {
			if len(rowPageBatch) == 0 {
				return nil
			}
			rowTuple := `(?, ?, NULL, ?, ?, 'row', ?, ?, ?, 0, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?, ?, ?, ?)`
			cols := `id, workspace_id, parent_page_id, collection_id, owner_member_id, kind, title, icon, slug, depth, restricted, general_role, row_number, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at, archived_at, edit_protected, protect_managers`
			argsPerRow := 18
			if isPG {
				cols += `, search`
				rowTuple = `(?, ?, NULL, ?, ?, 'row', ?, ?, ?, 0, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?, ?, ?, ?, setweight(to_tsvector('english', coalesce(?, '')), 'A') || setweight(to_tsvector('english', coalesce(?, '')), 'B'))`
				argsPerRow = 20
			}
			args := make([]any, 0, len(rowPageBatch)*argsPerRow)
			for _, rr := range rowPageBatch {
				cStr := formatTime(rr.createdAt)
				uStr := formatTime(rr.updatedAt)
				args = append(args,
					rr.id, in.WorkspaceID, rr.collID, nullStringPtr(rr.ownerMemID),
					rr.title, nullStringPtr(rr.icon), rr.slug,
					s.boolParam(rr.restricted), nullStringPtr(rr.generalRole), rr.rowNum, rr.orderKey,
					rr.createdBy, rr.createdBy, cStr, uStr, rr.archivedVal,
					s.boolParam(rr.editProtected), s.boolParam(rr.protectManagers),
				)
				if isPG {
					args = append(args, rr.title, rr.body)
				}
			}
			// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
			q := `INSERT INTO page (` + cols + `) VALUES ` + repeatValuesPlaceholders(rowTuple, len(rowPageBatch)) + `;`
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
			rowPageBatch = rowPageBatch[:0]
			return nil
		}

		for _, src := range in.Export.Pages {
			if src.Kind != "row" || src.CollectionID == nil {
				continue
			}
			newRowID, ok := in.PageIDMap[src.ID]
			if !ok || newRowID == "" {
				continue
			}
			newCID, cok := in.CollectionIDMap[*src.CollectionID]
			if !cok || newCID == "" {
				continue
			}
			if usedRowNum[newCID] == nil {
				usedRowNum[newCID] = make(map[int]bool)
			}
			rowNum := 0
			if src.RowNumber != nil && *src.RowNumber > 0 {
				rowNum = *src.RowNumber
			} else {
				rowNum = 1
			}
			for usedRowNum[newCID][rowNum] {
				rowNum++
			}
			usedRowNum[newCID][rowNum] = true
			if rowNum > collMaxRowNum[newCID] {
				collMaxRowNum[newCID] = rowNum
			}

			prefix := collPrefixByNewID[newCID]
			if prefix == "" {
				prefix = "MET"
			}
			title := strings.TrimSpace(src.Title)
			if title == "" {
				title = "Untitled"
			}
			baseSlug := normalizeSlug(src.Slug, strings.ToLower(fmt.Sprintf("%s-%03d", prefix, rowNum)))
			slug := allocSlug(baseSlug)
			orderKey := strings.TrimSpace(src.OrderKey)
			if orderKey == "" || orderKey <= nextRowOrder[newCID] {
				orderKey = keyBetween(nextRowOrder[newCID], "")
			}
			nextRowOrder[newCID] = orderKey

			ownerMemID, restricted, generalRole := resolvePagePrivacy(src, newRowID)
			createdBy := resolveUser(src.CreatedBy, in.ActorID)
			createdAt := src.CreatedAt.UTC()
			if createdAt.IsZero() {
				createdAt = now
			}
			updatedAt := src.UpdatedAt.UTC()
			if updatedAt.IsZero() {
				updatedAt = now
			}
			var archivedVal any
			if src.ArchivedAt != nil && !src.ArchivedAt.IsZero() {
				archivedVal = formatTime(src.ArchivedAt.UTC())
				importedPageArchived[newRowID] = true
			}

			rowPageBatch = append(rowPageBatch, rowPageInsertRow{
				id:              newRowID,
				collID:          newCID,
				ownerMemID:      ownerMemID,
				title:           title,
				icon:            src.Icon,
				slug:            slug,
				restricted:      restricted,
				generalRole:     generalRole,
				rowNum:          rowNum,
				orderKey:        orderKey,
				createdBy:       createdBy,
				createdAt:       createdAt,
				updatedAt:       updatedAt,
				archivedVal:     archivedVal,
				editProtected:   src.EditProtected,
				protectManagers: src.ProtectManagers,
				body:            pageBodyByNewID[newRowID],
			})
			if len(rowPageBatch) >= pageBatchLimit {
				if err := flushRowPageBatch(); err != nil {
					return err
				}
			}

			importedPageByNewID[newRowID] = src
			validTargetPages[newRowID] = true
			if !isPG && !importedPageArchived[newRowID] {
				pendingPageFTS = append(pendingPageFTS, pendingPageFTSEntry{
					pageID: newRowID,
					title:  title,
				})
			}
			res.ImportedRows++
		}
		if err := flushRowPageBatch(); err != nil {
			return err
		}

		for newCID, maxSeq := range collMaxRowNum {
			if maxSeq > 0 {
				if _, err := tx.ExecContext(ctx, `UPDATE collection SET row_seq = CASE WHEN row_seq < ? THEN ? ELSE row_seq END WHERE workspace_id = ? AND id = ?;`,
					maxSeq, maxSeq, in.WorkspaceID, newCID); err != nil {
					return err
				}
			}
		}

		pageTitleByNewID := make(map[string]string, len(importedPageByNewID))
		for npID, sp := range importedPageByNewID {
			t := strings.TrimSpace(sp.Title)
			if t == "" {
				t = "Untitled"
			}
			pageTitleByNewID[npID] = t
		}

		type rowValInsertRow struct {
			newRowID  string
			newPropID string
			val       string
			st        any
			sn        any
			sts       any
			ver       int64
			updStr    string
		}
		dedupRowVals := make([]rowValInsertRow, 0, len(in.Export.RowValues))
		rowValIdx := make(map[string]int, len(in.Export.RowValues))
		inferredRelations := make([]RowRelation, 0)
		for _, rv := range in.Export.RowValues {
			newRowID, ok1 := in.PageIDMap[rv.RowPageID]
			newPropID, ok2 := in.PropertyIDMap[rv.PropertyID]
			if !ok1 || !ok2 || newRowID == "" || newPropID == "" {
				continue
			}
			val := strings.TrimSpace(rv.Value)
			if val == "" || !json.Valid([]byte(val)) {
				val = "null"
			}
			var st, sn, sts any
			if propTypeByNewID[newPropID] == "relation" {
				remappedVal, remappedIDs := remapRelationCellValueJSON(val, in.PageIDMap, true)
				val = remappedVal
				titles := make([]string, 0, len(remappedIDs))
				for pos, tid := range remappedIDs {
					if t := pageTitleByNewID[tid]; t != "" {
						titles = append(titles, t)
					}
					inferredRelations = append(inferredRelations, RowRelation{
						WorkspaceID:     in.WorkspaceID,
						SourceRowPageID: newRowID,
						PropertyID:      newPropID,
						TargetRowPageID: tid,
						Position:        pos,
						CreatedAt:       now,
					})
				}
				if len(titles) > 0 {
					st = strings.Join(titles, ", ")
				}
			} else {
				if propTypeByNewID[newPropID] == "files" && len(in.FileIDMap) > 0 {
					val = remapFilesCellValueJSON(val, in.FileIDMap)
				}
				st, sn, sts = computeSortProjectionsWithConfig(propTypeByNewID[newPropID], propCfgByNewID[newPropID], val)
			}
			ver := rv.Version
			if ver < 1 {
				ver = 1
			}
			upd := rv.UpdatedAt.UTC()
			if upd.IsZero() {
				upd = now
			}
			rec := rowValInsertRow{
				newRowID:  newRowID,
				newPropID: newPropID,
				val:       val,
				st:        st,
				sn:        sn,
				sts:       sts,
				ver:       ver,
				updStr:    formatTime(upd),
			}
			k := newRowID + ":" + newPropID
			if idx, exists := rowValIdx[k]; exists {
				dedupRowVals[idx] = rec
			} else {
				rowValIdx[k] = len(dedupRowVals)
				dedupRowVals = append(dedupRowVals, rec)
			}
		}
		const rowValBatchLimit = 100
		for start := 0; start < len(dedupRowVals); start += rowValBatchLimit {
			end := start + rowValBatchLimit
			if end > len(dedupRowVals) {
				end = len(dedupRowVals)
			}
			chunk := dedupRowVals[start:end]
			args := make([]any, 0, len(chunk)*9)
			for _, rv := range chunk {
				args = append(args, in.WorkspaceID, rv.newRowID, rv.newPropID, rv.val, rv.st, rv.sn, rv.sts, rv.ver, rv.updStr)
			}
			// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
			q := `INSERT INTO row_values (
					workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at
				) VALUES ` + repeatValuesPlaceholders(`(?, ?, ?, ?, ?, ?, ?, ?, ?)`, len(chunk)) + `
				ON CONFLICT (row_page_id, property_id) DO UPDATE SET
					value = excluded.value, sort_text = excluded.sort_text, sort_num = excluded.sort_num,
					sort_ts = excluded.sort_ts, version = excluded.version, updated_at = excluded.updated_at;`
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}

		// Import row_relation rows (prefer explicit RowRelations from snapshot, plus any inferred from relation cells).
		seenRowRel := make(map[string]bool, len(in.Export.RowRelations)+len(inferredRelations))
		rowRelsToInsert := make([]RowRelation, 0, len(in.Export.RowRelations)+len(inferredRelations))
		for _, rr := range in.Export.RowRelations {
			newSrc, ok1 := in.PageIDMap[rr.SourceRowPageID]
			newProp, ok2 := in.PropertyIDMap[rr.PropertyID]
			newTgt, ok3 := in.PageIDMap[rr.TargetRowPageID]
			if !ok1 || !ok2 || !ok3 || newSrc == "" || newProp == "" || newTgt == "" {
				continue
			}
			k := newSrc + ":" + newProp + ":" + newTgt
			if seenRowRel[k] {
				continue
			}
			seenRowRel[k] = true
			createdAt := rr.CreatedAt.UTC()
			if createdAt.IsZero() {
				createdAt = now
			}
			rowRelsToInsert = append(rowRelsToInsert, RowRelation{
				WorkspaceID:     in.WorkspaceID,
				SourceRowPageID: newSrc,
				PropertyID:      newProp,
				TargetRowPageID: newTgt,
				Position:        rr.Position,
				CreatedAt:       createdAt,
			})
		}
		for _, rr := range inferredRelations {
			k := rr.SourceRowPageID + ":" + rr.PropertyID + ":" + rr.TargetRowPageID
			if seenRowRel[k] {
				continue
			}
			seenRowRel[k] = true
			rowRelsToInsert = append(rowRelsToInsert, rr)
		}
		for start := 0; start < len(rowRelsToInsert); start += rowValBatchLimit {
			end := start + rowValBatchLimit
			if end > len(rowRelsToInsert) {
				end = len(rowRelsToInsert)
			}
			chunk := rowRelsToInsert[start:end]
			args := make([]any, 0, len(chunk)*6)
			for _, rr := range chunk {
				args = append(args, in.WorkspaceID, rr.SourceRowPageID, rr.PropertyID, rr.TargetRowPageID, rr.Position, formatTime(rr.CreatedAt))
			}
			// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
			q := s.rebind(`INSERT INTO row_relation (
					workspace_id, source_row_page_id, property_id, target_row_page_id, position, created_at
				) VALUES ` + repeatValuesPlaceholders(`(?, ?, ?, ?, ?, ?)`, len(chunk)) + `
				ON CONFLICT (source_row_page_id, property_id, target_row_page_id) DO NOTHING;`)
			if _, err := tx.ExecContext(ctx, q, args...); err != nil {
				return err
			}
		}

		// 4. Insert page_acl grants strictly for active destination workspace members (fail closed).
		if !in.StripPrivacy {
			for _, g := range in.Export.PageACLs {
				newPageID, ok := in.PageIDMap[g.PageID]
				if !ok || newPageID == "" {
					continue
				}
				switch g.Role {
				case "full", "edit", "comment", "view", "none":
				default:
					continue
				}
				if _, isMember := activeDstMembers[g.UserID]; !isMember || (wsKind != "shared" && g.UserID != in.ActorID) {
					res.Warnings = append(res.Warnings, ImportWarning{
						Code:         "page_acl_user_unmapped",
						Message:      "Page ACL grant dropped because user is not an active member of the destination workspace.",
						PageID:       newPageID,
						SourcePageID: g.PageID,
						UserID:       g.UserID,
					})
					continue
				}
				createdBy := in.ActorID
				if g.CreatedBy != nil && *g.CreatedBy != "" && existingUsers[*g.CreatedBy] {
					createdBy = *g.CreatedBy
				}
				gCreated := g.CreatedAt.UTC()
				if gCreated.IsZero() {
					gCreated = now
				}
				gUpdated := g.UpdatedAt.UTC()
				if gUpdated.IsZero() {
					gUpdated = now
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO page_acl (
						id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?)
					ON CONFLICT (page_id, user_id) DO UPDATE SET role = excluded.role, updated_at = excluded.updated_at;`,
					ids.New(), in.WorkspaceID, newPageID, g.UserID, g.Role, createdBy, formatTime(gCreated), formatTime(gUpdated)); err != nil {
					return err
				}
				res.ImportedACLs++
			}
		}

		// 5. Insert file records (all guaranteed to carry non-empty NewPageID).
		for _, fl := range in.Files {
			if fl.NewPageID == "" {
				return errors.New("imported file requires page_id")
			}
			createdAt := fl.CreatedAt.UTC()
			if createdAt.IsZero() {
				createdAt = now
			}
			if _, err := s.CreateFileRecordTx(ctx, tx, FileRecord{
				ID:          fl.NewID,
				WorkspaceID: in.WorkspaceID,
				PageID:      &fl.NewPageID,
				BlockID:     fl.NewBlockID,
				UploaderID:  resolveUser(fl.UploaderID, in.ActorID),
				Name:        fl.Name,
				MIME:        fl.MIME,
				SizeBytes:   fl.SizeBytes,
				SHA256:      fl.SHA256,
				StorageKey:  fl.StorageKey,
				Width:       fl.Width,
				Height:      fl.Height,
				Status:      "ready",
				CreatedAt:   createdAt,
			}); err != nil {
				return err
			}
			res.ImportedFiles++
		}

		// 6. Insert blocks, page_links, and FTS entries using batched INSERTs.
		siblingLastOrder := make(map[string]string)
		usedSiblingOrder := make(map[string]bool)

		const blockBatchLimit = 50
		type rawPageLink struct {
			sourcePageID string
			blockID      string
			targetPageID string
		}
		var rawPageLinks []rawPageLink
		unknownLinkTargets := make(map[string]struct{})

		blockBatch := make([]Block, 0, blockBatchLimit)
		blockBatchIDs := make(map[string]bool, blockBatchLimit)

		flushBlockBatch := func() error {
			if len(blockBatch) > 0 {
				rowTuple := `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`
				cols := `id, workspace_id, page_id, parent_block_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at`
				argsPerRow := 14
				if isPG {
					cols += `, search`
					rowTuple = `(?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, to_tsvector('english', coalesce(?, '')))`
					argsPerRow = 15
				}
				args := make([]any, 0, len(blockBatch)*argsPerRow)
				for _, blk := range blockBatch {
					args = append(args,
						blk.ID, blk.WorkspaceID, blk.PageID, nullStringPtr(blk.ParentBlockID), blk.Depth, blk.OrderKey,
						blk.Type, blk.Props, blk.PlainText, blk.Version, blk.CreatedBy, blk.UpdatedBy,
						formatTime(blk.CreatedAt), formatTime(blk.UpdatedAt),
					)
					if isPG {
						args = append(args, blk.PlainText)
					}
				}
				// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
				q := `INSERT INTO block (` + cols + `) VALUES ` + repeatValuesPlaceholders(rowTuple, len(blockBatch)) + `;`
				if _, err := tx.ExecContext(ctx, q, args...); err != nil {
					if isUniqueViolation(err) {
						return fmt.Errorf("%w: duplicate sibling order_key or id", ErrConflict)
					}
					return err
				}
				blockBatch = blockBatch[:0]
				clear(blockBatchIDs)
			}
			return nil
		}

		for _, b := range in.Blocks {
			if b.NewPageID == "" {
				continue
			}
			parentKey := ""
			if b.ParentBlockID != nil {
				parentKey = *b.ParentBlockID
			}
			sibKey := b.NewPageID + ":" + parentKey
			okKey := strings.TrimSpace(b.OrderKey)
			if okKey == "" || usedSiblingOrder[sibKey+":"+okKey] {
				okKey = keyBetween(siblingLastOrder[sibKey], "")
			}
			usedSiblingOrder[sibKey+":"+okKey] = true
			if okKey > siblingLastOrder[sibKey] {
				siblingLastOrder[sibKey] = okKey
			}

			blockID := b.NewID
			if blockID == "" {
				blockID = ids.New()
			}
			props := b.Props
			if props == "" {
				props = "{}"
			}
			depth := b.Depth
			if depth < 0 {
				depth = 0
			} else if depth > 4 {
				depth = 4
			}
			ver := b.Version
			if ver < 1 {
				ver = 1
			}
			createdBy := resolveUser(b.CreatedBy, in.ActorID)
			bCreated := b.CreatedAt.UTC()
			if bCreated.IsZero() {
				bCreated = now
			}
			bUpdated := b.UpdatedAt.UTC()
			if bUpdated.IsZero() {
				bUpdated = now
			}

			if (b.ParentBlockID != nil && blockBatchIDs[*b.ParentBlockID]) || len(blockBatch) >= blockBatchLimit {
				if err := flushBlockBatch(); err != nil {
					return err
				}
			}

			inserted := Block{
				ID:            blockID,
				WorkspaceID:   in.WorkspaceID,
				PageID:        b.NewPageID,
				ParentBlockID: b.ParentBlockID,
				Depth:         depth,
				OrderKey:      okKey,
				Type:          b.Type,
				Props:         props,
				PlainText:     b.PlainText,
				Version:       ver,
				CreatedBy:     createdBy,
				UpdatedBy:     createdBy,
				CreatedAt:     bCreated,
				UpdatedAt:     bUpdated,
			}

			blockBatch = append(blockBatch, inserted)
			blockBatchIDs[inserted.ID] = true

			for _, targetID := range b.PageLinks {
				if targetID == "" {
					continue
				}
				if !validTargetPages[targetID] {
					unknownLinkTargets[targetID] = struct{}{}
				}
				rawPageLinks = append(rawPageLinks, rawPageLink{
					sourcePageID: b.NewPageID,
					blockID:      inserted.ID,
					targetPageID: targetID,
				})
			}

			res.ImportedBlocks++
		}
		if err := flushBlockBatch(); err != nil {
			return err
		}

		// Verify unknown page_link targets in chunked queries, then batch-insert page_link rows.
		if len(unknownLinkTargets) > 0 {
			for _, chunk := range chunkStrings(sortedKeys(unknownLinkTargets), exportInClauseChunkSize) {
				ph, inArgs := inClauseArgs(chunk)
				qArgs := append([]any{in.WorkspaceID}, inArgs...)
				// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized IDs
				lRows, qerr := tx.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND deleted_at IS NULL AND id IN (`+ph+`);`, qArgs...)
				if qerr != nil {
					return qerr
				}
				for lRows.Next() {
					var id string
					if serr := lRows.Scan(&id); serr != nil {
						_ = lRows.Close()
						return serr
					}
					validTargetPages[id] = true
				}
				if cerr := lRows.Close(); cerr != nil {
					return cerr
				}
				if rerr := lRows.Err(); rerr != nil {
					return rerr
				}
			}
		}
		if len(rawPageLinks) > 0 {
			seenLinks := make(map[string]bool, len(rawPageLinks))
			validLinks := make([]rawPageLink, 0, len(rawPageLinks))
			for _, pl := range rawPageLinks {
				if !validTargetPages[pl.targetPageID] {
					continue
				}
				k := pl.blockID + ":" + pl.targetPageID
				if seenLinks[k] {
					continue
				}
				seenLinks[k] = true
				validLinks = append(validLinks, pl)
			}
			const linkBatchLimit = 100
			for start := 0; start < len(validLinks); start += linkBatchLimit {
				end := start + linkBatchLimit
				if end > len(validLinks) {
					end = len(validLinks)
				}
				chunk := validLinks[start:end]
				args := make([]any, 0, len(chunk)*6)
				for _, pl := range chunk {
					args = append(args, ids.New(), in.WorkspaceID, pl.sourcePageID, pl.targetPageID, pl.blockID, nowStr)
				}
				// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
				q := `INSERT INTO page_link (id, workspace_id, source_page_id, target_page_id, block_id, created_at) VALUES ` +
					repeatValuesPlaceholders(`(?, ?, ?, ?, ?, ?)`, len(chunk)) + `;`
				if _, err := tx.ExecContext(ctx, q, args...); err != nil {
					return err
				}
			}
		}

		// Batch-insert SQLite page_fts rows directly (block_fts triggers populate on INSERT INTO block; PostgreSQL tsvector columns were written inline above).
		if !isPG {
			const ftsBatchLimit = 100
			for start := 0; start < len(pendingPageFTS); start += ftsBatchLimit {
				end := start + ftsBatchLimit
				if end > len(pendingPageFTS) {
					end = len(pendingPageFTS)
				}
				chunk := pendingPageFTS[start:end]
				args := make([]any, 0, len(chunk)*3)
				for _, pe := range chunk {
					args = append(args, pe.pageID, in.WorkspaceID, pe.title)
				}
				// #nosec G202 -- repeatValuesPlaceholders only repeats a constant parameterized VALUES tuple
				q := `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES ` +
					repeatValuesPlaceholders(`(?, ?, ?, '')`, len(chunk)) + `;`
				if _, err := tx.ExecContext(ctx, q, args...); err != nil {
					return err
				}
			}
		}

		// 7. Insert threads, comments, comment_reactions, and page_meta_revisions.
		commentIDMap := make(map[string]string)
		for _, th := range in.Export.Threads {
			newPageID, ok := in.PageIDMap[th.PageID]
			if !ok || newPageID == "" {
				continue
			}
			newThreadID := ids.New()
			var newBlockID *string
			if th.BlockID != nil && *th.BlockID != "" {
				if nb, bok := in.BlockIDMap[*th.BlockID]; bok && nb != "" {
					nbCopy := nb
					newBlockID = &nbCopy
				}
			}
			anchor := strings.TrimSpace(th.Anchor)
			if anchor == "" || !json.Valid([]byte(anchor)) {
				anchor = "{}"
			}
			status := th.Status
			if status != "open" && status != "resolved" {
				status = "open"
			}
			var resolvedBy *string
			var resolvedAtVal any
			if status == "resolved" {
				if th.ResolvedBy != nil && *th.ResolvedBy != "" && existingUsers[*th.ResolvedBy] {
					rb := *th.ResolvedBy
					resolvedBy = &rb
				}
				if th.ResolvedAt != nil && !th.ResolvedAt.IsZero() {
					resolvedAtVal = formatTime(th.ResolvedAt.UTC())
				} else {
					resolvedAtVal = nowStr
				}
			}
			thCreatedBy := resolveUser(th.CreatedBy, in.ActorID)
			thCreatedAt := th.CreatedAt.UTC()
			if thCreatedAt.IsZero() {
				thCreatedAt = now
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO thread (
					id, workspace_id, page_id, block_id, anchor, status, resolved_by, resolved_at, created_by, created_at, updated_at
				) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
				newThreadID, in.WorkspaceID, newPageID, nullStringPtr(newBlockID), anchor, status,
				nullStringPtr(resolvedBy), resolvedAtVal, thCreatedBy, formatTime(thCreatedAt), formatTime(thCreatedAt)); err != nil {
				return err
			}
			res.ImportedThreads++

			for _, cm := range th.Comments {
				authorID := resolveUser(cm.AuthorID, in.ActorID)
				body := cm.Body
				if rewritten, hasRW := in.CommentBodies[cm.ID]; hasRW {
					body = rewritten
				}
				body = strings.TrimSpace(body)
				if body == "" || !json.Valid([]byte(body)) {
					body = "[]"
				}
				cmCreated := cm.CreatedAt.UTC()
				if cmCreated.IsZero() {
					cmCreated = now
				}
				var editedAtVal any
				if cm.EditedAt != nil && !cm.EditedAt.IsZero() {
					editedAtVal = formatTime(cm.EditedAt.UTC())
				}
				newCommentID := ids.New()
				if _, err := tx.ExecContext(ctx, `INSERT INTO comment (
						id, workspace_id, thread_id, page_id, author_id, body, body_text, client_op_id, created_at, edited_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, NULL, ?, ?);`,
					newCommentID, in.WorkspaceID, newThreadID, newPageID, authorID, body, cm.BodyText, formatTime(cmCreated), editedAtVal); err != nil {
					return err
				}
				if cm.ID != "" {
					commentIDMap[cm.ID] = newCommentID
				}
				res.ImportedComments++
			}
		}

		for _, cr := range in.Export.CommentReactions {
			newPageID, ok := in.PageIDMap[cr.PageID]
			if !ok || newPageID == "" {
				continue
			}
			newCommentID, cok := commentIDMap[cr.CommentID]
			if !cok || newCommentID == "" {
				continue
			}
			emoji := strings.TrimSpace(cr.Emoji)
			if emoji == "" {
				continue
			}
			rxUserID := resolveUser(cr.UserID, in.ActorID)
			rxCreated := cr.CreatedAt.UTC()
			if rxCreated.IsZero() {
				rxCreated = now
			}
			rxRes, err := tx.ExecContext(ctx, `
				INSERT INTO comment_reaction (id, workspace_id, page_id, comment_id, user_id, emoji, created_at)
				VALUES (?, ?, ?, ?, ?, ?, ?)
				ON CONFLICT (comment_id, user_id, emoji) DO NOTHING;`,
				ids.New(), in.WorkspaceID, newPageID, newCommentID, rxUserID, emoji, formatTime(rxCreated))
			if err != nil {
				return err
			}
			if n, _ := rxRes.RowsAffected(); n > 0 {
				res.ImportedCommentReactions += int(n)
			}
		}

		for _, pmr := range in.Export.PageMetaRevisions {
			newPageID, ok := in.PageIDMap[pmr.PageID]
			if !ok || newPageID == "" {
				continue
			}
			actorID := ""
			if pmr.ActorID != "" {
				actorID = resolveUser(pmr.ActorID, in.ActorID)
			}
			pmrCreated := pmr.CreatedAt.UTC()
			if pmrCreated.IsZero() {
				pmrCreated = now
			}
			if _, err := s.InsertPageMetaRevisionTx(ctx, tx, PageMetaRevision{
				WorkspaceID: in.WorkspaceID,
				PageID:      newPageID,
				PageVersion: pmr.PageVersion,
				ActorID:     actorID,
				BeforeTitle: pmr.BeforeTitle,
				BeforeIcon:  pmr.BeforeIcon,
				BeforeCover: pmr.BeforeCover,
				AfterTitle:  pmr.AfterTitle,
				AfterIcon:   pmr.AfterIcon,
				AfterCover:  pmr.AfterCover,
				CreatedAt:   pmrCreated,
			}); err != nil {
				return err
			}
			res.ImportedPageMetaRevisions++
		}

		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`,
			nowStr, in.WorkspaceID); err != nil {
			return err
		}

		if len(in.Export.PageTemplates) > 0 {
			fileIDMap := make(map[string]string, len(in.Files))
			for _, fl := range in.Files {
				if fl.SourceID != "" && fl.NewID != "" {
					fileIDMap[fl.SourceID] = fl.NewID
				}
			}
			for _, pt := range in.Export.PageTemplates {
				name := strings.TrimSpace(pt.Name)
				if name == "" {
					name = "Untitled Template"
				}
				desc := strings.TrimSpace(pt.Description)
				blocksJSON := strings.TrimSpace(pt.BlocksJSON)
				if blocksJSON == "" || !json.Valid([]byte(blocksJSON)) {
					blocksJSON = "[]"
				}
				var impCover *string
				if pt.Cover != nil && strings.TrimSpace(*pt.Cover) != "" {
					if pc, ok := ParsePageCover(*pt.Cover); ok && pc.Kind == "image" {
						if mappedFileID, fok := fileIDMap[pc.FileID]; fok && mappedFileID != "" {
							pc.FileID = mappedFileID
							if normCover, _, nerr := NormalizePageCover(pc); nerr == nil {
								impCover = &normCover
							}
						}
					} else {
						cCopy := strings.TrimSpace(*pt.Cover)
						impCover = &cCopy
					}
				}
				createdBy := resolveUser(pt.CreatedBy, in.ActorID)
				ptCreated := pt.CreatedAt.UTC()
				if ptCreated.IsZero() {
					ptCreated = now
				}
				ptUpdated := pt.UpdatedAt.UTC()
				if ptUpdated.IsZero() {
					ptUpdated = now
				}
				if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO page_template (
						id, workspace_id, name, description, icon, cover, blocks_json, created_by, created_at, updated_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`),
					ids.New(), in.WorkspaceID, name, desc, nullStringPtr(trimOptionalPtr(pt.Icon)),
					nullStringPtr(impCover), blocksJSON, createdBy, formatTime(ptCreated), formatTime(ptUpdated)); err != nil {
					return err
				}
				res.ImportedPageTemplates++
			}
		}

		if in.BeforeCommit != nil {
			if err := in.BeforeCommit(); err != nil {
				return err
			}
		}
		return nil
	})
	return res, err
}

func loadExistingAppUsersTx(
	ctx context.Context,
	tx *sql.Tx,
	exp *WorkspaceExport,
	blocks []PreparedImportBlock,
	files []PreparedImportFile,
	actorID string,
) (map[string]bool, error) {
	candidates := map[string]struct{}{actorID: {}}
	addIfValid := func(id string) {
		if ids.IsValid(id) {
			candidates[id] = struct{}{}
		}
	}
	for _, p := range exp.Pages {
		addIfValid(p.CreatedBy)
	}
	for _, v := range exp.Views {
		addIfValid(v.CreatedBy)
	}
	for _, ct := range exp.CollectionTemplates {
		if ct.CreatedBy != nil {
			addIfValid(*ct.CreatedBy)
		}
	}
	for _, g := range exp.PageACLs {
		if g.CreatedBy != nil {
			addIfValid(*g.CreatedBy)
		}
	}
	for _, b := range blocks {
		addIfValid(b.CreatedBy)
	}
	for _, fl := range files {
		addIfValid(fl.UploaderID)
	}
	for _, th := range exp.Threads {
		addIfValid(th.CreatedBy)
		if th.ResolvedBy != nil {
			addIfValid(*th.ResolvedBy)
		}
		for _, cm := range th.Comments {
			addIfValid(cm.AuthorID)
		}
	}
	for _, cr := range exp.CommentReactions {
		addIfValid(cr.UserID)
	}
	for _, pmr := range exp.PageMetaRevisions {
		addIfValid(pmr.ActorID)
	}
	for _, pt := range exp.PageTemplates {
		addIfValid(pt.CreatedBy)
	}

	existing := make(map[string]bool, len(candidates))
	if len(candidates) == 0 {
		return existing, nil
	}
	for _, chunk := range chunkStrings(sortedKeys(candidates), exportInClauseChunkSize) {
		ph, args := inClauseArgs(chunk)
		// #nosec G202 -- ph only expands fixed "?,?" placeholders for parameterized UUIDs
		rows, err := tx.QueryContext(ctx, `SELECT id FROM app_user WHERE id IN (`+ph+`);`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			var uid string
			if err := rows.Scan(&uid); err != nil {
				_ = rows.Close()
				return nil, err
			}
			existing[uid] = true
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
	}
	return existing, nil
}

func repeatValuesPlaceholders(rowTuple string, count int) string {
	var b strings.Builder
	b.Grow(count * (len(rowTuple) + 2))
	for i := 0; i < count; i++ {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(rowTuple)
	}
	return b.String()
}

func sortNonRowExportPages(pages []ExportPage) []ExportPage {
	var nonRows []ExportPage
	byID := make(map[string]ExportPage, len(pages))
	for _, p := range pages {
		if p.Kind == "row" {
			continue
		}
		nonRows = append(nonRows, p)
		byID[p.ID] = p
	}
	sort.Slice(nonRows, func(i, j int) bool {
		if nonRows[i].Depth != nonRows[j].Depth {
			return nonRows[i].Depth < nonRows[j].Depth
		}
		if nonRows[i].OrderKey != nonRows[j].OrderKey {
			return nonRows[i].OrderKey < nonRows[j].OrderKey
		}
		return nonRows[i].ID < nonRows[j].ID
	})

	ordered := make([]ExportPage, 0, len(nonRows))
	placed := make(map[string]bool, len(nonRows))
	for len(ordered) < len(nonRows) {
		progressed := false
		for _, p := range nonRows {
			if placed[p.ID] {
				continue
			}
			hasValidParent := p.ParentPageID != nil && *p.ParentPageID != "" && *p.ParentPageID != p.ID
			if hasValidParent {
				if _, exists := byID[*p.ParentPageID]; !exists {
					hasValidParent = false
				}
			}
			if !hasValidParent || placed[*p.ParentPageID] {
				ordered = append(ordered, p)
				placed[p.ID] = true
				progressed = true
			}
		}
		if !progressed {
			// Cycle or orphan fallback: append remaining in sorted order.
			for _, p := range nonRows {
				if !placed[p.ID] {
					ordered = append(ordered, p)
					placed[p.ID] = true
				}
			}
		}
	}
	return ordered
}
