package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"
	"unicode"

	"git.packden.us/crueber/metis/internal/ids"
)

const (
	MaxPageDepth                  = 9 // 10 nesting levels: depth 0..9
	DefaultSidebarInlineLimit     = 200
	DefaultSidebarWindowPerParent = 100
	base62Alphabet                = "0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz"
	slugAliasDuration             = 365 * 24 * time.Hour
)

var (
	ErrMaxDepth    = errors.New("maximum page nesting depth (10) exceeded")
	ErrInvalidMove = errors.New("invalid page move")
)

type Page struct {
	ID              string     `json:"id"`
	WorkspaceID     string     `json:"workspace_id"`
	ParentPageID    *string    `json:"parent_page_id,omitempty"`
	CollectionID    *string    `json:"collection_id,omitempty"`
	OwnerMemberID   *string    `json:"owner_member_id,omitempty"`
	GeneralRole     *string    `json:"general_role,omitempty"`
	Kind            string     `json:"kind"`
	Title           string     `json:"title"`
	Icon            *string    `json:"icon,omitempty"`
	Slug            string     `json:"slug"`
	Depth           int        `json:"depth"`
	Restricted      bool       `json:"restricted"`
	RowNumber       *int       `json:"row_number,omitempty"`
	OrderKey        string     `json:"order_key"`
	Version         int        `json:"version"`
	ACLEpoch        int        `json:"acl_epoch"`
	CreatedBy       string     `json:"created_by"`
	UpdatedBy       string     `json:"updated_by"`
	CreatedAt       time.Time  `json:"created_at"`
	UpdatedAt       time.Time  `json:"updated_at"`
	ArchivedAt      *time.Time `json:"archived_at,omitempty"`
	DeletedAt       *time.Time `json:"deleted_at,omitempty"`
	EditProtected   bool       `json:"edit_protected"`
	ProtectManagers bool       `json:"protect_managers"`
}

type CreatePageInput struct {
	WorkspaceID        string
	ParentPageID       *string
	CollectionID       *string
	OwnerMemberID      *string
	Kind               string
	Title              string
	Icon               *string
	AfterPageID        *string
	Restricted         bool
	GeneralRole        *string
	CopyACLFromPageIDs []string
	CreatedBy          string
}

type PageSlugResolution struct {
	Page          Page
	CanonicalSlug string
	IsAlias       bool
}

func (s *Store) CreatePage(ctx context.Context, in CreatePageInput) (Page, error) {
	if in.WorkspaceID == "" || in.CreatedBy == "" {
		return Page{}, errors.New("workspace_id and created_by are required")
	}
	if in.Kind == "" {
		in.Kind = "doc"
	}
	switch in.Kind {
	case "doc", "collection", "row":
	default:
		return Page{}, fmt.Errorf("%w: invalid page kind %q", ErrInvalidMove, in.Kind)
	}
	title := strings.TrimSpace(in.Title)
	if title == "" {
		title = "Untitled"
	}

	var created Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)

		depth := 0
		ownerMemberID := in.OwnerMemberID

		if in.ParentPageID != nil && *in.ParentPageID != "" {
			parent, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, in.WorkspaceID, *in.ParentPageID))
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: parent page not found", ErrNotFound)
			}
			if err != nil {
				return err
			}
			depth = parent.Depth + 1
			if depth > MaxPageDepth {
				return ErrMaxDepth
			}
			if ownerMemberID == nil {
				ownerMemberID = parent.OwnerMemberID
			}
		}

		// In private/local workspaces, default unset owner_member_id to caller's membership.
		if ownerMemberID == nil || *ownerMemberID == "" {
			var wsKind string
			_ = tx.QueryRowContext(ctx, `SELECT kind FROM workspace WHERE id = ?;`, in.WorkspaceID).Scan(&wsKind)
			if wsKind != "shared" {
				var memberID string
				if err := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, in.WorkspaceID, in.CreatedBy).Scan(&memberID); err == nil {
					ownerMemberID = &memberID
				}
			}
		}

		baseSlug := normalizeSlug(title, "untitled")
		slug, err := uniquePageSlugTx(ctx, tx, in.WorkspaceID, baseSlug, "")
		if err != nil {
			return err
		}

		orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, in.WorkspaceID, in.ParentPageID, in.AfterPageID, "")
		if err != nil {
			return err
		}

		created = Page{
			ID:            ids.New(),
			WorkspaceID:   in.WorkspaceID,
			ParentPageID:  in.ParentPageID,
			CollectionID:  in.CollectionID,
			OwnerMemberID: ownerMemberID,
			Kind:          in.Kind,
			Title:         title,
			Icon:          in.Icon,
			Slug:          slug,
			Depth:         depth,
			Restricted:    in.Restricted,
			GeneralRole:   in.GeneralRole,
			OrderKey:      orderKey,
			Version:       1,
			ACLEpoch:      1,
			CreatedBy:     in.CreatedBy,
			UpdatedBy:     in.CreatedBy,
			CreatedAt:     now,
			UpdatedAt:     now,
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO page (
				id, workspace_id, parent_page_id, collection_id, owner_member_id,
				kind, title, icon, slug, depth, restricted, general_role, order_key, version, acl_epoch,
				created_by, updated_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?);`,
			created.ID, created.WorkspaceID, nullStringPtr(created.ParentPageID),
			nullStringPtr(created.CollectionID), nullStringPtr(created.OwnerMemberID),
			created.Kind, created.Title, nullStringPtr(created.Icon), created.Slug, created.Depth,
			s.boolParam(created.Restricted), nullStringPtr(created.GeneralRole),
			created.OrderKey, created.CreatedBy, created.UpdatedBy, nowStr, nowStr); err != nil {
			return err
		}

		for _, srcACLPageID := range in.CopyACLFromPageIDs {
			if srcACLPageID == "" {
				continue
			}
			if err := copyPageACLTx(ctx, tx, created.WorkspaceID, srcACLPageID, created.ID, in.CreatedBy, nowStr); err != nil {
				return err
			}
		}

		if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
				created.ID, created.WorkspaceID, created.Title); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A') WHERE id = ?;`, created.ID); err != nil {
				return err
			}
		}

		_, err = tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, in.WorkspaceID)
		return err
	})
	return created, err
}

func (s *Store) GetPageByID(ctx context.Context, workspaceID, pageID string) (Page, error) {
	p, err := scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID))
	if errors.Is(err, sql.ErrNoRows) {
		return Page{}, ErrNotFound
	}
	return p, err
}

// GetPageBySlugOrAlias resolves a live page by slug or active page_slug_alias (for 301 redirects).
// When workspaceID is empty (legacy /p/{slug}), searches across workspaces for live pages/aliases.
func (s *Store) GetPageBySlugOrAlias(ctx context.Context, workspaceID, slug string, now time.Time) (PageSlugResolution, error) {
	nowStr := formatTime(now)
	if workspaceID != "" {
		p, err := scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND slug = ? AND deleted_at IS NULL;`, workspaceID, slug))
		if err == nil {
			return PageSlugResolution{Page: p, CanonicalSlug: p.Slug, IsAlias: false}, nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return PageSlugResolution{}, err
		}

		var pageID string
		err = s.reader.QueryRowContext(ctx, `SELECT page_id FROM page_slug_alias WHERE workspace_id = ? AND slug = ? AND expires_at > ?;`, workspaceID, slug, nowStr).Scan(&pageID)
		if errors.Is(err, sql.ErrNoRows) {
			return PageSlugResolution{}, ErrNotFound
		}
		if err != nil {
			return PageSlugResolution{}, err
		}
		p, err = scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return PageSlugResolution{}, ErrNotFound
		}
		if err != nil {
			return PageSlugResolution{}, err
		}
		return PageSlugResolution{Page: p, CanonicalSlug: p.Slug, IsAlias: true}, nil
	}

	p, err := scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE slug = ? AND deleted_at IS NULL ORDER BY created_at ASC LIMIT 1;`, slug))
	if err == nil {
		return PageSlugResolution{Page: p, CanonicalSlug: p.Slug, IsAlias: false}, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return PageSlugResolution{}, err
	}

	var wsID, pageID string
	err = s.reader.QueryRowContext(ctx, `SELECT workspace_id, page_id FROM page_slug_alias WHERE slug = ? AND expires_at > ? ORDER BY created_at DESC LIMIT 1;`, slug, nowStr).Scan(&wsID, &pageID)
	if errors.Is(err, sql.ErrNoRows) {
		return PageSlugResolution{}, ErrNotFound
	}
	if err != nil {
		return PageSlugResolution{}, err
	}
	p, err = scanPage(s.reader.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, wsID, pageID))
	if errors.Is(err, sql.ErrNoRows) {
		return PageSlugResolution{}, ErrNotFound
	}
	if err != nil {
		return PageSlugResolution{}, err
	}
	return PageSlugResolution{Page: p, CanonicalSlug: p.Slug, IsAlias: true}, nil
}

// RenamePage updates the title and cosmetic slug, recording the prior slug in page_slug_alias (12-month TTL),
// bumping page.version and workspace.tree_version, and updating page_fts.
func (s *Store) RenamePage(ctx context.Context, workspaceID, pageID, newTitle, updatedBy string, now time.Time) (Page, error) {
	cleanTitle := strings.TrimSpace(newTitle)
	if cleanTitle == "" {
		cleanTitle = "Untitled"
	}

	var updated Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		nowUTC := now.UTC()
		nowStr := formatTime(nowUTC)
		oldSlug := cur.Slug
		baseSlug := normalizeSlug(cleanTitle, "untitled")
		newSlug, err := uniquePageSlugTx(ctx, tx, workspaceID, baseSlug, cur.ID)
		if err != nil {
			return err
		}

		cur.Title = cleanTitle
		cur.Slug = newSlug
		cur.Version++
		cur.UpdatedBy = updatedBy
		cur.UpdatedAt = nowUTC

		if _, err := tx.ExecContext(ctx, `UPDATE page SET title = ?, slug = ?, version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			cur.Title, cur.Slug, cur.Version, cur.UpdatedBy, nowStr, workspaceID, pageID); err != nil {
			return err
		}

		if oldSlug != "" && oldSlug != newSlug {
			expStr := formatTime(nowUTC.Add(slugAliasDuration))
			if _, err := tx.ExecContext(ctx, `INSERT INTO page_slug_alias (id, workspace_id, slug, page_id, created_at, expires_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT(workspace_id, slug) DO UPDATE SET page_id = excluded.page_id, expires_at = excluded.expires_at;`,
				ids.New(), workspaceID, oldSlug, pageID, nowStr, expStr); err != nil {
				return err
			}
		}

		if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `UPDATE page_fts SET title = ? WHERE page_id = ? AND workspace_id = ?;`, cur.Title, pageID, workspaceID); err != nil {
				return err
			}
			_, _ = tx.ExecContext(ctx, `UPDATE block_fts SET title = ? WHERE page_id = ? AND workspace_id = ?;`, cur.Title, pageID, workspaceID)
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE page p
				SET search = setweight(to_tsvector('english', coalesce(p.title, '')), 'A') ||
					setweight(to_tsvector('english', coalesce((
						SELECT string_agg(b.plain_text, E'\n')
						FROM block b
						WHERE b.page_id = p.id AND b.deleted_at IS NULL AND b.plain_text <> ''
					), '')), 'B')
				WHERE p.workspace_id = ? AND p.id = ?;`, workspaceID, pageID); err != nil {
				return err
			}
		}
		if cur.Kind == "collection" {
			_, _ = tx.ExecContext(ctx, `UPDATE collection SET name = ?, updated_at = ? WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`, cur.Title, nowStr, workspaceID, pageID)
		} else if cur.Kind == "row" && cur.CollectionID != nil && *cur.CollectionID != "" {
			var titlePropID string
			if tx.QueryRowContext(ctx, `SELECT id FROM property WHERE workspace_id = ? AND collection_id = ? AND type = 'title' AND deleted_at IS NULL LIMIT 1;`, workspaceID, *cur.CollectionID).Scan(&titlePropID) == nil && titlePropID != "" {
				if rawTitle, merr := json.Marshal(cur.Title); merr == nil {
					_, _ = tx.ExecContext(ctx, `INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, version, updated_at)
						VALUES (?, ?, ?, ?, ?, 1, ?)
						ON CONFLICT(row_page_id, property_id) DO UPDATE SET value = excluded.value, sort_text = excluded.sort_text, version = row_values.version + 1, updated_at = excluded.updated_at;`,
						workspaceID, pageID, titlePropID, string(rawTitle), cur.Title, nowStr)
				}
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}

		updated = cur
		return nil
	})
	return updated, err
}

func (s *Store) UpdatePageIcon(ctx context.Context, workspaceID, pageID string, icon *string, updatedBy string, now time.Time) (Page, error) {
	var updated Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		cur.Icon = icon
		cur.Version++
		cur.UpdatedBy = updatedBy
		cur.UpdatedAt = now.UTC()
		nowStr := formatTime(cur.UpdatedAt)

		if _, err := tx.ExecContext(ctx, `UPDATE page SET icon = ?, version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			nullStringPtr(cur.Icon), cur.Version, cur.UpdatedBy, nowStr, workspaceID, pageID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}
		updated = cur
		return nil
	})
	return updated, err
}

// ListSidebarPages lists live, non-archived pages visible to viewerUserID in workspaceID.
func (s *Store) ListSidebarPages(ctx context.Context, workspaceID, viewerUserID string) ([]Page, error) {
	// #nosec G202 -- selectPageColumns is a constant column list; all values bound via ?
	query := selectPageColumns + `
		WHERE workspace_id = ? AND deleted_at IS NULL AND archived_at IS NULL AND kind != 'row'
		AND (
			owner_member_id IS NULL
			OR owner_member_id IN (
				SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?
			)
		)
		ORDER BY depth ASC, parent_page_id ASC, order_key ASC, id ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID, workspaceID, viewerUserID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var pages []Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		pages = append(pages, p)
	}
	return pages, rows.Err()
}

// SidebarPageList holds a paginated slice of direct child (or root) sidebar pages
// alongside a map of which returned pages themselves have live visible child pages.
type SidebarPageList struct {
	Pages       []Page
	HasChildren map[string]bool
	HasMore     bool
	NextOffset  int
}

// SidebarWindow holds a bounded sidebar tree window containing top-level roots plus
// the active page's ancestor chain and immediate siblings.
type SidebarWindow struct {
	Pages           []Page
	HasChildren     map[string]bool
	HasMoreRoots    bool
	NextRootsOffset int
}

// ListSidebarChildPages lists a bounded page of live, non-archived child pages (or root pages
// when parentPageID is nil/empty) visible to viewerUserID, plus whether each returned page has children.
func (s *Store) ListSidebarChildPages(ctx context.Context, workspaceID, viewerUserID string, parentPageID *string, limit, offset int) (SidebarPageList, error) {
	if limit <= 0 {
		limit = DefaultSidebarWindowPerParent
	}
	if limit > DefaultSidebarInlineLimit {
		limit = DefaultSidebarInlineLimit
	}
	if offset < 0 {
		offset = 0
	}

	parentCond := `p.parent_page_id IS NULL`
	args := []any{workspaceID, viewerUserID, workspaceID}
	if parentPageID != nil && *parentPageID != "" {
		parentCond = `p.parent_page_id = ?`
		args = append(args, *parentPageID)
	}
	args = append(args, workspaceID, viewerUserID, limit+1, offset)

	// #nosec G202 -- constant column list and static parent predicate; all values bound via ?
	query := `SELECT ` + pageColumnsList("p") + `,
		EXISTS (
			SELECT 1 FROM page c
			WHERE c.workspace_id = p.workspace_id
			  AND c.parent_page_id = p.id
			  AND c.deleted_at IS NULL AND c.archived_at IS NULL AND c.kind != 'row'
			  AND (
				c.owner_member_id IS NULL
				OR c.owner_member_id IN (
					SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?
				)
			  )
		) AS has_children
		FROM page p
		WHERE p.workspace_id = ?
		  AND ` + parentCond + `
		  AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row'
		  AND (
			p.owner_member_id IS NULL
			OR p.owner_member_id IN (
				SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?
			)
		  )
		ORDER BY p.order_key ASC, p.id ASC
		LIMIT ? OFFSET ?;`

	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return SidebarPageList{}, err
	}
	defer rows.Close()

	out := SidebarPageList{
		HasChildren: make(map[string]bool),
	}
	for rows.Next() {
		var hasChildInt int
		p, err := scanPageWithExtras(rows, &hasChildInt)
		if err != nil {
			return SidebarPageList{}, err
		}
		out.Pages = append(out.Pages, p)
		if hasChildInt != 0 {
			out.HasChildren[p.ID] = true
		}
	}
	if err := rows.Err(); err != nil {
		return SidebarPageList{}, err
	}
	if len(out.Pages) > limit {
		out.HasMore = true
		out.NextOffset = offset + limit
		out.Pages = out.Pages[:limit]
	}
	return out, nil
}

// ListSidebarWindow loads root sidebar pages plus the active page's ancestor chain and
// immediate siblings so large workspaces render bounded sidebar trees cleanly.
func (s *Store) ListSidebarWindow(ctx context.Context, workspaceID, viewerUserID, activePageID string, perParentLimit int) (SidebarWindow, error) {
	if perParentLimit <= 0 {
		perParentLimit = DefaultSidebarWindowPerParent
	}
	roots, err := s.ListSidebarChildPages(ctx, workspaceID, viewerUserID, nil, perParentLimit, 0)
	if err != nil {
		return SidebarWindow{}, err
	}

	win := SidebarWindow{
		HasChildren:     make(map[string]bool, len(roots.HasChildren)),
		HasMoreRoots:    roots.HasMore,
		NextRootsOffset: roots.NextOffset,
	}
	for k, v := range roots.HasChildren {
		if v {
			win.HasChildren[k] = true
		}
	}

	seen := make(map[string]bool, len(roots.Pages))
	addPage := func(p Page) {
		if seen[p.ID] {
			return
		}
		seen[p.ID] = true
		win.Pages = append(win.Pages, p)
	}
	for _, p := range roots.Pages {
		addPage(p)
	}

	if activePageID != "" {
		chain, cerr := s.GetPageAncestry(ctx, workspaceID, activePageID)
		if cerr != nil && !errors.Is(cerr, ErrNotFound) {
			return SidebarWindow{}, cerr
		}
		var viewerMemberID string
		checkedMem := false
		for _, anc := range chain {
			if anc.DeletedAt != nil || anc.ArchivedAt != nil || anc.Kind == "row" {
				continue
			}
			if anc.OwnerMemberID != nil && *anc.OwnerMemberID != "" {
				if !checkedMem {
					checkedMem = true
					if mem, merr := s.GetWorkspaceMembership(ctx, workspaceID, viewerUserID); merr == nil {
						viewerMemberID = mem.ID
					}
				}
				if *anc.OwnerMemberID != viewerMemberID {
					continue
				}
			}
			addPage(anc)
			children, lerr := s.ListSidebarChildPages(ctx, workspaceID, viewerUserID, &anc.ID, perParentLimit, 0)
			if lerr != nil {
				return SidebarWindow{}, lerr
			}
			if len(children.Pages) > 0 {
				win.HasChildren[anc.ID] = true
			}
			for _, cp := range children.Pages {
				addPage(cp)
			}
			for k, v := range children.HasChildren {
				if v {
					win.HasChildren[k] = true
				}
			}
		}
	}

	sort.Slice(win.Pages, func(i, j int) bool {
		a, b := win.Pages[i], win.Pages[j]
		if a.Depth != b.Depth {
			return a.Depth < b.Depth
		}
		ap, bp := "", ""
		if a.ParentPageID != nil {
			ap = *a.ParentPageID
		}
		if b.ParentPageID != nil {
			bp = *b.ParentPageID
		}
		if ap != bp {
			return ap < bp
		}
		if a.OrderKey != b.OrderKey {
			return a.OrderKey < b.OrderKey
		}
		return a.ID < b.ID
	})
	return win, nil
}

// GetPageAncestry returns the ancestor chain from root down to pageID (inclusive) for breadcrumbs.
func (s *Store) GetPageAncestry(ctx context.Context, workspaceID, pageID string) ([]Page, error) {
	// #nosec G202 -- recursive CTE is constant SQL; all values bound via ?
	query := `
		WITH RECURSIVE chain(id, parent_page_id, lvl) AS (
			SELECT id, parent_page_id, 0 FROM page WHERE workspace_id = ? AND id = ?
			UNION ALL
			SELECT p.id, p.parent_page_id, c.lvl + 1
			FROM page p
			JOIN chain c ON p.id = c.parent_page_id AND p.workspace_id = ?
			WHERE c.lvl < 10
		)
		SELECT ` + pageColumnsList("p") + `
		FROM page p
		JOIN chain c ON p.id = c.id
		WHERE p.workspace_id = ?
		ORDER BY c.lvl DESC;`

	rows, err := s.reader.QueryContext(ctx, query, workspaceID, pageID, workspaceID, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var chain []Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		chain = append(chain, p)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(chain) == 0 {
		return nil, ErrNotFound
	}
	return chain, nil
}

// MovePage reparents and/or reorders a page within its workspace, checking cycles and enforcing the depth 0..9 cap across its subtree.
func (s *Store) MovePage(ctx context.Context, workspaceID, pageID string, newParentID, afterPageID *string, updatedBy string, now time.Time) (Page, error) {
	var moved Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		newDepth := 0
		targetOwner := cur.OwnerMemberID

		if newParentID != nil && *newParentID != "" {
			if *newParentID == pageID {
				return fmt.Errorf("%w: cannot move page under itself", ErrInvalidMove)
			}
			// Cycle check: ensure newParentID is not a descendant of pageID
			var isDescendant int
			err := tx.QueryRowContext(ctx, `
				WITH RECURSIVE sub(id, lvl) AS (
					SELECT id, 0 FROM page WHERE workspace_id = ? AND id = ?
					UNION ALL
					SELECT p.id, s.lvl + 1 FROM page p JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
					WHERE s.lvl < 10
				)
				SELECT 1 FROM sub WHERE id = ? LIMIT 1;`, workspaceID, pageID, workspaceID, *newParentID).Scan(&isDescendant)
			if err == nil && isDescendant == 1 {
				return fmt.Errorf("%w: cannot move page under its own descendant", ErrInvalidMove)
			}
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return err
			}

			parent, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, *newParentID))
			if errors.Is(err, sql.ErrNoRows) {
				return fmt.Errorf("%w: target parent not found", ErrNotFound)
			}
			if err != nil {
				return err
			}
			newDepth = parent.Depth + 1
			targetOwner = parent.OwnerMemberID
		} else if targetOwner == nil {
			var wsKind string
			_ = tx.QueryRowContext(ctx, `SELECT kind FROM workspace WHERE id = ?;`, workspaceID).Scan(&wsKind)
			if wsKind != "shared" {
				var memberID string
				if err := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, workspaceID, updatedBy).Scan(&memberID); err == nil {
					targetOwner = &memberID
				}
			}
		}

		// Compute subtree relative depth to ensure no descendant exceeds MaxPageDepth (9)
		var maxDescendantDepth int
		if err := tx.QueryRowContext(ctx, `
			WITH RECURSIVE sub(id, depth, lvl) AS (
				SELECT id, depth, 0 FROM page WHERE workspace_id = ? AND id = ?
				UNION ALL
				SELECT p.id, p.depth, s.lvl + 1 FROM page p JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
				WHERE p.deleted_at IS NULL AND s.lvl < 10
			)
			SELECT COALESCE(MAX(depth), ?) FROM sub;`, workspaceID, pageID, workspaceID, cur.Depth).Scan(&maxDescendantDepth); err != nil {
			return err
		}
		subtreeSpan := maxDescendantDepth - cur.Depth
		if newDepth+subtreeSpan > MaxPageDepth {
			return ErrMaxDepth
		}

		orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, workspaceID, newParentID, afterPageID, pageID)
		if err != nil {
			return err
		}

		nowUTC := now.UTC()
		nowStr := formatTime(nowUTC)
		depthDelta := newDepth - cur.Depth

		// F11: If moving out of a restricted ancestor's subtree and the page is not already
		// restricted itself, atomically propagate the nearest restricted ancestor's restriction
		// and ACL grants onto the moved page so it cannot bypass access restrictions.
		var inheritFrom *Page
		if !cur.Restricted && cur.ParentPageID != nil && *cur.ParentPageID != "" {
			oldAnc, aerr := listPageAncestorsTx(ctx, tx, workspaceID, *cur.ParentPageID)
			if aerr != nil {
				return aerr
			}
			var nearestRestricted *Page
			for i := range oldAnc {
				if oldAnc[i].Restricted {
					nearestRestricted = &oldAnc[i]
					break
				}
			}
			if nearestRestricted != nil {
				staysUnder := false
				if newParentID != nil && *newParentID != "" {
					if *newParentID == nearestRestricted.ID {
						staysUnder = true
					} else {
						newAnc, nerr := listPageAncestorsTx(ctx, tx, workspaceID, *newParentID)
						if nerr != nil {
							return nerr
						}
						for _, a := range newAnc {
							if a.ID == nearestRestricted.ID {
								staysUnder = true
								break
							}
						}
					}
				}
				if !staysUnder {
					inheritFrom = nearestRestricted
				}
			}
		}

		cur.ParentPageID = newParentID
		cur.OwnerMemberID = targetOwner
		cur.Depth = newDepth
		cur.OrderKey = orderKey
		cur.Version++
		cur.ACLEpoch++
		cur.UpdatedBy = updatedBy
		cur.UpdatedAt = nowUTC
		if inheritFrom != nil {
			cur.Restricted = true
			cur.GeneralRole = inheritFrom.GeneralRole
		}

		if _, err := tx.ExecContext(ctx, `UPDATE page
			SET parent_page_id = ?, owner_member_id = ?, depth = ?, order_key = ?,
				restricted = ?, general_role = ?,
				version = ?, acl_epoch = ?, updated_by = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ?;`,
			nullStringPtr(cur.ParentPageID), nullStringPtr(cur.OwnerMemberID),
			cur.Depth, cur.OrderKey, s.boolParam(cur.Restricted), nullStringPtr(cur.GeneralRole),
			cur.Version, cur.ACLEpoch, cur.UpdatedBy, nowStr, workspaceID, pageID); err != nil {
			return err
		}
		if inheritFrom != nil {
			if err := copyPageACLTx(ctx, tx, workspaceID, inheritFrom.ID, pageID, updatedBy, nowStr); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
				return err
			}
		}

		// Update descendants' depth, owner_member_id, and acl_epoch
		if _, err := tx.ExecContext(ctx, `
			WITH RECURSIVE desc_ids(id, lvl) AS (
				SELECT id, 1 FROM page WHERE workspace_id = ? AND parent_page_id = ? AND deleted_at IS NULL
				UNION ALL
				SELECT p.id, d.lvl + 1 FROM page p JOIN desc_ids d ON p.parent_page_id = d.id AND p.workspace_id = ?
				WHERE p.deleted_at IS NULL AND d.lvl < 10
			)
			UPDATE page
			SET depth = depth + ?,
				owner_member_id = ?,
				acl_epoch = acl_epoch + 1,
				updated_at = ?
			WHERE workspace_id = ? AND id IN (SELECT id FROM desc_ids);`,
			workspaceID, pageID, workspaceID, depthDelta, nullStringPtr(cur.OwnerMemberID), nowStr, workspaceID); err != nil {
			return err
		}

		// Cascade owner updates to collection rows hosted on moved page or its descendants.
		if _, err := tx.ExecContext(ctx, `
			WITH RECURSIVE moved_hosts(id, lvl) AS (
				SELECT id, 0 FROM page WHERE workspace_id = ? AND id = ?
				UNION ALL
				SELECT p.id, m.lvl + 1 FROM page p JOIN moved_hosts m ON p.parent_page_id = m.id AND p.workspace_id = ?
				WHERE p.deleted_at IS NULL AND m.lvl < 10
			)
			UPDATE page
			SET owner_member_id = ?,
				acl_epoch = acl_epoch + 1,
				updated_at = ?
			WHERE workspace_id = ? AND kind = 'row' AND deleted_at IS NULL
			  AND collection_id IN (SELECT id FROM collection WHERE workspace_id = ? AND page_id IN (SELECT id FROM moved_hosts));`,
			workspaceID, pageID, workspaceID, nullStringPtr(cur.OwnerMemberID), nowStr, workspaceID, workspaceID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}

		moved = cur
		return nil
	})
	return moved, err
}

// MovePageToWorkspace atomically moves a page, its descendant subpages, embedded collections/rows,
// blocks, comments, files, share links, and FTS index entries from srcWorkspaceID into dstWorkspaceID.
func (s *Store) MovePageToWorkspace(ctx context.Context, srcWorkspaceID, dstWorkspaceID, pageID, updatedBy string, now time.Time) (Page, error) {
	if srcWorkspaceID == "" || dstWorkspaceID == "" || pageID == "" || updatedBy == "" {
		return Page{}, fmt.Errorf("%w: workspace and page IDs are required", ErrInvalidMove)
	}
	if srcWorkspaceID == dstWorkspaceID {
		return Page{}, fmt.Errorf("%w: source and destination workspaces are identical", ErrInvalidMove)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)

	var moved Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `PRAGMA defer_foreign_keys = ON;`); err != nil {
				return err
			}
		}

		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, srcWorkspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Kind == "row" {
			return fmt.Errorf("%w: database rows cannot be moved across workspaces independently", ErrInvalidMove)
		}

		var dstKind string
		if err := tx.QueryRowContext(ctx, `SELECT kind FROM workspace WHERE id = ? AND deleted_at IS NULL;`, dstWorkspaceID).Scan(&dstKind); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		var dstMemID string
		if err := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, dstWorkspaceID, updatedBy).Scan(&dstMemID); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		// Collect full subtree of pages and hosted collections (fixed point).
		pageSet := map[string]struct{}{pageID: {}}
		collSet := map[string]struct{}{}
		expandParents := func() error {
			for {
				added := false
				inPH, inArgs := inClauseArgs(sortedKeys(pageSet))
				args := append([]any{srcWorkspaceID}, inArgs...)
				// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
				rows, err := tx.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND parent_page_id IN (`+inPH+`);`, args...)
				if err != nil {
					return err
				}
				var found []string
				for rows.Next() {
					var id string
					if err := rows.Scan(&id); err != nil {
						_ = rows.Close()
						return err
					}
					found = append(found, id)
				}
				_ = rows.Close()
				if err := rows.Err(); err != nil {
					return err
				}
				for _, id := range found {
					if _, ok := pageSet[id]; !ok {
						pageSet[id] = struct{}{}
						added = true
					}
				}
				if !added {
					return nil
				}
			}
		}

		for {
			beforePages, beforeColls := len(pageSet), len(collSet)
			if err := expandParents(); err != nil {
				return err
			}
			inPH, inArgs := inClauseArgs(sortedKeys(pageSet))
			args := append([]any{srcWorkspaceID}, inArgs...)
			// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
			cRows, err := tx.QueryContext(ctx, `SELECT id FROM collection WHERE workspace_id = ? AND page_id IN (`+inPH+`);`, args...)
			if err != nil {
				return err
			}
			for cRows.Next() {
				var cid string
				if err := cRows.Scan(&cid); err != nil {
					_ = cRows.Close()
					return err
				}
				collSet[cid] = struct{}{}
			}
			_ = cRows.Close()
			if err := cRows.Err(); err != nil {
				return err
			}

			if len(collSet) > 0 {
				cPH, cArgs := inClauseArgs(sortedKeys(collSet))
				rpArgs := append([]any{srcWorkspaceID}, cArgs...)
				// #nosec G202 -- cPH only expands fixed "?,?" placeholders for parameterized IDs
				rpRows, err := tx.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND collection_id IN (`+cPH+`);`, rpArgs...)
				if err != nil {
					return err
				}
				for rpRows.Next() {
					var pid string
					if err := rpRows.Scan(&pid); err != nil {
						_ = rpRows.Close()
						return err
					}
					pageSet[pid] = struct{}{}
				}
				_ = rpRows.Close()
				if err := rpRows.Err(); err != nil {
					return err
				}
			}
			if len(pageSet) == beforePages && len(collSet) == beforeColls {
				break
			}
		}

		pageIDs := sortedKeys(pageSet)
		collIDs := sortedKeys(collSet)
		pagePH, pageArgs := inClauseArgs(pageIDs)

		// Load moved pages to resolve any live slug collisions in dstWorkspaceID cleanly.
		type slugEntry struct {
			id      string
			slug    string
			deleted bool
		}
		var entries []slugEntry
		sArgs := append([]any{srcWorkspaceID}, pageArgs...)
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		sRows, err := tx.QueryContext(ctx, `SELECT id, slug, CASE WHEN deleted_at IS NOT NULL THEN 1 ELSE 0 END FROM page WHERE workspace_id = ? AND id IN (`+pagePH+`);`, sArgs...)
		if err != nil {
			return err
		}
		for sRows.Next() {
			var e slugEntry
			var delInt int
			if err := sRows.Scan(&e.id, &e.slug, &delInt); err != nil {
				_ = sRows.Close()
				return err
			}
			e.deleted = delInt == 1
			entries = append(entries, e)
		}
		_ = sRows.Close()
		if err := sRows.Err(); err != nil {
			return err
		}

		for _, e := range entries {
			if e.deleted {
				continue
			}
			var conflict int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM page WHERE workspace_id = ? AND slug = ? AND deleted_at IS NULL LIMIT 1;`, dstWorkspaceID, e.slug).Scan(&conflict)
			if err == nil {
				newSlug, uerr := uniqueCrossWorkspaceSlugTx(ctx, tx, srcWorkspaceID, dstWorkspaceID, e.slug)
				if uerr != nil {
					return uerr
				}
				if _, uerr := tx.ExecContext(ctx, `UPDATE page SET slug = ? WHERE workspace_id = ? AND id = ?;`, newSlug, srcWorkspaceID, e.id); uerr != nil {
					return uerr
				}
			} else if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, dstWorkspaceID, nil, nil, pageID)
		if err != nil {
			return err
		}

		var ownerMemberVal any
		if dstKind != "shared" {
			ownerMemberVal = dstMemID
		}

		// Clean up source-workspace-scoped transient/member-specific rows before moving.
		for _, stmt := range []string{
			`DELETE FROM page_slug_alias WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`DELETE FROM access_request WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`DELETE FROM lease WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
		} {
			qArgs := append([]any{srcWorkspaceID}, pageArgs...)
			if _, err := tx.ExecContext(ctx, stmt, qArgs...); err != nil {
				return err
			}
		}
		for _, stmt := range []string{
			`DELETE FROM page_acl WHERE workspace_id = ? AND page_id IN (` + pagePH + `) AND user_id NOT IN (SELECT user_id FROM membership WHERE workspace_id = ?);`,
			`DELETE FROM user_page_state WHERE workspace_id = ? AND page_id IN (` + pagePH + `) AND user_id NOT IN (SELECT user_id FROM membership WHERE workspace_id = ?);`,
			`DELETE FROM notification WHERE workspace_id = ? AND page_id IN (` + pagePH + `) AND user_id NOT IN (SELECT user_id FROM membership WHERE workspace_id = ?);`,
		} {
			qArgs := append(append([]any{srcWorkspaceID}, pageArgs...), dstWorkspaceID)
			if _, err := tx.ExecContext(ctx, stmt, qArgs...); err != nil {
				return err
			}
		}

		// Sever wiki links crossing the source/destination boundary.
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		if _, err := tx.ExecContext(ctx, `UPDATE page_link SET target_page_id = NULL WHERE workspace_id = ? AND source_page_id IN (`+pagePH+`) AND target_page_id IS NOT NULL AND target_page_id NOT IN (`+pagePH+`);`,
			append(append([]any{srcWorkspaceID}, pageArgs...), pageArgs...)...); err != nil {
			return err
		}
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		if _, err := tx.ExecContext(ctx, `UPDATE page_link SET target_page_id = NULL WHERE workspace_id = ? AND source_page_id NOT IN (`+pagePH+`) AND target_page_id IN (`+pagePH+`);`,
			append(append([]any{srcWorkspaceID}, pageArgs...), pageArgs...)...); err != nil {
			return err
		}

		// Delete old FTS5 index entries before mutating workspace_id (SQLite only; Postgres uses search tsvector on page/block rows).
		if !s.isPostgres() {
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`, append([]any{srcWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `DELETE FROM block_fts WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`, append([]any{srcWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
		}

		// Reparent all moved pages to dstWorkspaceID; root resets parent & depth, descendants shift depth.
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		if _, err := tx.ExecContext(ctx, `
			UPDATE page
			SET workspace_id = ?,
				parent_page_id = CASE WHEN id = ? THEN NULL ELSE parent_page_id END,
				depth = CASE WHEN id = ? THEN 0 WHEN kind = 'row' THEN 0 WHEN depth - ? < 0 THEN 0 ELSE depth - ? END,
				order_key = CASE WHEN id = ? THEN ? ELSE order_key END,
				owner_member_id = CASE WHEN owner_member_id IS NOT NULL THEN ? ELSE NULL END,
				version = version + 1,
				acl_epoch = acl_epoch + 1,
				updated_by = ?,
				updated_at = ?
			WHERE workspace_id = ? AND id IN (`+pagePH+`);`,
			append([]any{dstWorkspaceID, pageID, pageID, cur.Depth, cur.Depth, pageID, orderKey, ownerMemberVal, updatedBy, nowStr, srcWorkspaceID}, pageArgs...)...); err != nil {
			return err
		}

		// Disambiguate any share_link slugs on moved pages that already exist in dstWorkspaceID.
		type movedShareSlug struct {
			id   string
			slug string
		}
		var movedShareSlugs []movedShareSlug
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		slRows, err := tx.QueryContext(ctx, `SELECT id, slug FROM share_link WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`,
			append([]any{srcWorkspaceID}, pageArgs...)...)
		if err != nil {
			return err
		}
		for slRows.Next() {
			var row movedShareSlug
			if serr := slRows.Scan(&row.id, &row.slug); serr != nil {
				_ = slRows.Close()
				return serr
			}
			movedShareSlugs = append(movedShareSlugs, row)
		}
		if serr := slRows.Close(); serr != nil {
			return serr
		}
		if err := slRows.Err(); err != nil {
			return err
		}
		for _, ms := range movedShareSlugs {
			var exists int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM share_link WHERE workspace_id = ? AND slug = ?;`, dstWorkspaceID, ms.slug).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				continue
			}
			if err != nil {
				return err
			}
			candidate := ms.slug
			for i := 2; i < 1000; i++ {
				cand := fmt.Sprintf("%s-%d", truncateSlugBase(ms.slug, 50), i)
				var taken int
				cerr := tx.QueryRowContext(ctx, `SELECT 1 FROM share_link WHERE workspace_id IN (?, ?) AND slug = ?;`, srcWorkspaceID, dstWorkspaceID, cand).Scan(&taken)
				if errors.Is(cerr, sql.ErrNoRows) {
					candidate = cand
					break
				}
				if cerr != nil {
					return cerr
				}
			}
			if _, uerr := tx.ExecContext(ctx, `UPDATE share_link SET slug = ? WHERE workspace_id = ? AND id = ?;`, candidate, srcWorkspaceID, ms.id); uerr != nil {
				return uerr
			}
		}

		for _, stmt := range []string{
			`UPDATE page_acl SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE block SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE block_revision SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE thread SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE comment SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE file SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE share_link SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE notification SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE page_link SET workspace_id = ? WHERE workspace_id = ? AND source_page_id IN (` + pagePH + `);`,
			`UPDATE user_page_state SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE row_values SET workspace_id = ? WHERE workspace_id = ? AND row_page_id IN (` + pagePH + `);`,
		} {
			qArgs := append([]any{dstWorkspaceID, srcWorkspaceID}, pageArgs...)
			if _, err := tx.ExecContext(ctx, stmt, qArgs...); err != nil {
				return err
			}
		}

		if len(collIDs) > 0 {
			collPH, collArgs := inClauseArgs(collIDs)
			// #nosec G202 -- collPH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `UPDATE view_config SET workspace_id = ? WHERE workspace_id = ? AND view_id IN (SELECT id FROM view WHERE workspace_id = ? AND collection_id IN (`+collPH+`));`,
				append([]any{dstWorkspaceID, srcWorkspaceID, srcWorkspaceID}, collArgs...)...); err != nil {
				return err
			}
			for _, stmt := range []string{
				`UPDATE collection SET workspace_id = ? WHERE workspace_id = ? AND id IN (` + collPH + `);`,
				`UPDATE property SET workspace_id = ? WHERE workspace_id = ? AND collection_id IN (` + collPH + `);`,
				`UPDATE view SET workspace_id = ? WHERE workspace_id = ? AND collection_id IN (` + collPH + `);`,
			} {
				qArgs := append([]any{dstWorkspaceID, srcWorkspaceID}, collArgs...)
				if _, err := tx.ExecContext(ctx, stmt, qArgs...); err != nil {
					return err
				}
			}
		}

		// Rebuild FTS5 entries under dstWorkspaceID for live moved pages & blocks (SQLite only).
		if !s.isPostgres() {
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO page_fts (page_id, workspace_id, title, body)
				SELECT id, workspace_id, title, ''
				FROM page
				WHERE workspace_id = ? AND id IN (`+pagePH+`) AND deleted_at IS NULL AND archived_at IS NULL;`,
				append([]any{dstWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO block_fts (block_id, page_id, workspace_id, title, body)
				SELECT b.id, b.page_id, b.workspace_id, p.title, b.plain_text
				FROM block b
				JOIN page p ON p.workspace_id = b.workspace_id AND p.id = b.page_id
				WHERE b.workspace_id = ? AND b.page_id IN (`+pagePH+`)
				  AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.archived_at IS NULL;`,
				append([]any{dstWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
		}

		for _, wsID := range []string{srcWorkspaceID, dstWorkspaceID} {
			if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, wsID); err != nil {
				return err
			}
		}

		moved, err = scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, dstWorkspaceID, pageID))
		return err
	})
	return moved, err
}

func inClauseArgs(vals []string) (string, []any) {
	ph := make([]string, len(vals))
	args := make([]any, len(vals))
	for i, v := range vals {
		ph[i] = "?"
		args[i] = v
	}
	return strings.Join(ph, ", "), args
}

func sortedKeys(m map[string]struct{}) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	return keys
}

func uniqueCrossWorkspaceSlugTx(ctx context.Context, tx *sql.Tx, srcWS, dstWS, base string) (string, error) {
	candidate := base
	for i := 2; i < 1000; i++ {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM page WHERE workspace_id IN (?, ?) AND slug = ? AND deleted_at IS NULL LIMIT 1;`, srcWS, dstWS, candidate).Scan(&exists)
		if errors.Is(err, sql.ErrNoRows) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d", truncateSlugBase(base, 50), i)
	}
	return fmt.Sprintf("%s-%s", truncateSlugBase(base, 40), ids.New()[:8]), nil
}

// DeletePageSoft soft-deletes a page, its live subtree, and any collection rows hosted on them,
// removes them from FTS, and bumps workspace tree_version and acl_epoch.
func (s *Store) DeletePageSoft(ctx context.Context, workspaceID, pageID, updatedBy string, now time.Time) error {
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		// Collect subtree page IDs plus all row pages belonging to collections hosted on those pages.
		const targetCTE = `
			WITH RECURSIVE sub(id, lvl) AS (
				SELECT id, 0 FROM page WHERE workspace_id = ? AND id = ?
				UNION ALL
				SELECT p.id, s.lvl + 1 FROM page p JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
				WHERE p.deleted_at IS NULL AND s.lvl < 10
			),
			affected(id) AS (
				SELECT id FROM sub
				UNION
				SELECT r.id FROM page r
				JOIN collection c ON c.id = r.collection_id AND c.workspace_id = r.workspace_id
				WHERE r.workspace_id = ? AND r.kind = 'row' AND r.deleted_at IS NULL
				  AND c.page_id IN (SELECT id FROM sub)
			)`

		if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, targetCTE+`
				DELETE FROM page_fts WHERE workspace_id = ? AND page_id IN (SELECT id FROM affected);`,
				workspaceID, pageID, workspaceID, workspaceID, workspaceID); err != nil {
				return err
			}

			if _, err := tx.ExecContext(ctx, targetCTE+`
				DELETE FROM block_fts WHERE workspace_id = ? AND page_id IN (SELECT id FROM affected);`,
				workspaceID, pageID, workspaceID, workspaceID, workspaceID); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, targetCTE+`
			UPDATE page
			SET deleted_at = ?,
				archived_at = COALESCE(archived_at, ?),
				updated_by = ?,
				updated_at = ?,
				version = version + 1,
				acl_epoch = acl_epoch + 1
			WHERE workspace_id = ? AND id IN (SELECT id FROM affected);`,
			workspaceID, pageID, workspaceID, workspaceID, nowStr, nowStr, updatedBy, nowStr, workspaceID); err != nil {
			return err
		}

		// Soft-delete files attached to trashed pages unless still referenced by a live block on another live page.
		if _, err := tx.ExecContext(ctx, targetCTE+`
			UPDATE file
			SET status = 'deleted', deleted_at = ?
			WHERE workspace_id = ? AND deleted_at IS NULL
			  AND (
			    page_id IN (SELECT id FROM affected)
			    OR id IN (
			      SELECT json_extract(b.props, '$.file_id')
			      FROM block b
			      WHERE b.workspace_id = ? AND b.page_id IN (SELECT id FROM affected)
			        AND b.type IN ('image', 'file')
			        AND json_extract(b.props, '$.file_id') IS NOT NULL
			    )
			  )
			  AND NOT EXISTS (
			    SELECT 1 FROM block lb
			    JOIN page lp ON lp.id = lb.page_id AND lp.workspace_id = lb.workspace_id
			    WHERE lb.workspace_id = file.workspace_id
			      AND lb.deleted_at IS NULL
			      AND lp.deleted_at IS NULL
			      AND lb.type IN ('image', 'file')
			      AND json_extract(lb.props, '$.file_id') = file.id
			  );`,
			workspaceID, pageID, workspaceID, workspaceID, nowStr, workspaceID, workspaceID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			WITH RECURSIVE sub(id, lvl) AS (
				SELECT id, 0 FROM page WHERE workspace_id = ? AND id = ?
				UNION ALL
				SELECT p.id, s.lvl + 1 FROM page p JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
				WHERE s.lvl < 10
			)
			UPDATE collection
			SET deleted_at = COALESCE(deleted_at, ?), updated_at = ?
			WHERE workspace_id = ? AND page_id IN (SELECT id FROM sub);`,
			workspaceID, pageID, workspaceID, nowStr, nowStr, workspaceID); err != nil {
			return err
		}

		_, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		return err
	})
}

// RestorePage restores a soft-deleted page, resolving slug/parent collisions and re-indexing FTS.
func (s *Store) RestorePage(ctx context.Context, workspaceID, pageID, updatedBy string, now time.Time) (Page, error) {
	var restored Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.DeletedAt == nil && cur.ArchivedAt == nil {
			restored = cur
			return nil
		}

		origDeletedAt := ""
		if cur.DeletedAt != nil {
			origDeletedAt = formatTime(*cur.DeletedAt)
		}
		origDepth := cur.Depth

		// Check parent liveness if parent_page_id is set. If detaching to root because the
		// parent is still trashed or missing, preserve any inherited ancestor restriction/ACLs
		// so restoring a child never widens its visibility beyond its trashed parent chain.
		var inheritedRestrictedAncID string
		if cur.ParentPageID != nil && *cur.ParentPageID != "" {
			var parentDeleted sql.NullString
			var parentDepth int
			err := tx.QueryRowContext(ctx, `SELECT deleted_at, depth FROM page WHERE workspace_id = ? AND id = ?;`, workspaceID, *cur.ParentPageID).Scan(&parentDeleted, &parentDepth)
			if errors.Is(err, sql.ErrNoRows) || parentDeleted.Valid {
				if !cur.Restricted {
					var ancID string
					var ancGeneral sql.NullString
					aerr := tx.QueryRowContext(ctx, `
						WITH RECURSIVE anc(id, parent_page_id, restricted, general_role, lvl) AS (
							SELECT id, parent_page_id, restricted, general_role, 1
							FROM page WHERE workspace_id = ? AND id = ?
							UNION ALL
							SELECT p.id, p.parent_page_id, p.restricted, p.general_role, a.lvl + 1
							FROM page p JOIN anc a ON p.id = a.parent_page_id AND p.workspace_id = ?
							WHERE a.lvl < 10
						)
						SELECT id, general_role FROM anc WHERE restricted = ? ORDER BY lvl ASC LIMIT 1;`,
						workspaceID, *cur.ParentPageID, workspaceID, s.boolParam(true)).Scan(&ancID, &ancGeneral)
					if aerr == nil && ancID != "" {
						cur.Restricted = true
						if ancGeneral.Valid && ancGeneral.String != "" {
							v := ancGeneral.String
							cur.GeneralRole = &v
						} else {
							cur.GeneralRole = nil
						}
						inheritedRestrictedAncID = ancID
					} else if aerr != nil && !errors.Is(aerr, sql.ErrNoRows) {
						return aerr
					}
				}
				cur.ParentPageID = nil
				cur.Depth = 0
			} else if err != nil {
				return err
			} else {
				cur.Depth = parentDepth + 1
			}
		}

		slug, err := uniquePageSlugTx(ctx, tx, workspaceID, cur.Slug, cur.ID)
		if err != nil {
			return err
		}
		orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, workspaceID, cur.ParentPageID, nil, cur.ID)
		if err != nil {
			return err
		}

		nowUTC := now.UTC()
		nowStr := formatTime(nowUTC)
		depthDelta := cur.Depth - origDepth
		cur.Slug = slug
		cur.OrderKey = orderKey
		cur.DeletedAt = nil
		cur.ArchivedAt = nil
		cur.Version++
		cur.ACLEpoch++
		cur.UpdatedBy = updatedBy
		cur.UpdatedAt = nowUTC

		if _, err := tx.ExecContext(ctx, `UPDATE page
			SET parent_page_id = ?, depth = ?, slug = ?, order_key = ?, restricted = ?, general_role = ?,
				deleted_at = NULL, archived_at = NULL,
				version = ?, acl_epoch = ?, updated_by = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ?;`,
			nullStringPtr(cur.ParentPageID), cur.Depth, cur.Slug, cur.OrderKey, s.boolParam(cur.Restricted), nullStringPtr(cur.GeneralRole),
			cur.Version, cur.ACLEpoch, cur.UpdatedBy, nowStr, workspaceID, pageID); err != nil {
			return err
		}
		if inheritedRestrictedAncID != "" {
			if err := copyPageACLTx(ctx, tx, workspaceID, inheritedRestrictedAncID, cur.ID, updatedBy, nowStr); err != nil {
				return err
			}
		}

		// Restore soft-deleted descendants and collections/rows cascaded at the same deletion timestamp.
		restoredIDs := []string{cur.ID}
		if origDeletedAt != "" {
			descRows, derr := tx.QueryContext(ctx, `
				WITH RECURSIVE sub(id, lvl) AS (
					SELECT id, 1 FROM page WHERE workspace_id = ? AND parent_page_id = ? AND deleted_at = ?
					UNION ALL
					SELECT p.id, s.lvl + 1 FROM page p JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
					WHERE p.deleted_at = ? AND s.lvl < 10
				)
				SELECT id FROM sub;`, workspaceID, cur.ID, origDeletedAt, workspaceID, origDeletedAt)
			if derr != nil {
				return derr
			}
			for descRows.Next() {
				var did string
				if err := descRows.Scan(&did); err != nil {
					_ = descRows.Close()
					return err
				}
				restoredIDs = append(restoredIDs, did)
			}
			_ = descRows.Close()

			if len(restoredIDs) > 1 {
				for _, did := range restoredIDs[1:] {
					if _, err := tx.ExecContext(ctx, `UPDATE page
						SET depth = MAX(0, depth + ?), deleted_at = NULL, archived_at = NULL,
							version = version + 1, acl_epoch = acl_epoch + 1, updated_by = ?, updated_at = ?
						WHERE workspace_id = ? AND id = ?;`,
						depthDelta, updatedBy, nowStr, workspaceID, did); err != nil {
						return err
					}
				}
			}

			// Restore collections hosted on any restored page and their cascaded row pages.
			for _, hid := range restoredIDs {
				if _, err := tx.ExecContext(ctx, `UPDATE collection SET deleted_at = NULL, updated_at = ? WHERE workspace_id = ? AND page_id = ? AND deleted_at = ?;`,
					nowStr, workspaceID, hid, origDeletedAt); err != nil {
					return err
				}
				rRows, rerr := tx.QueryContext(ctx, `SELECT r.id FROM page r
					JOIN collection c ON c.id = r.collection_id AND c.workspace_id = r.workspace_id
					WHERE r.workspace_id = ? AND c.page_id = ? AND r.kind = 'row' AND r.deleted_at = ?;`,
					workspaceID, hid, origDeletedAt)
				if rerr != nil {
					return rerr
				}
				var rowIDs []string
				for rRows.Next() {
					var rid string
					if err := rRows.Scan(&rid); err != nil {
						_ = rRows.Close()
						return err
					}
					rowIDs = append(rowIDs, rid)
				}
				_ = rRows.Close()
				for _, rid := range rowIDs {
					if _, err := tx.ExecContext(ctx, `UPDATE page
						SET deleted_at = NULL, archived_at = NULL,
							version = version + 1, acl_epoch = acl_epoch + 1, updated_by = ?, updated_at = ?
						WHERE workspace_id = ? AND id = ?;`,
						updatedBy, nowStr, workspaceID, rid); err != nil {
						return err
					}
					restoredIDs = append(restoredIDs, rid)
				}
			}
		}

		// Restore files soft-deleted alongside any restored page at origDeletedAt.
		if origDeletedAt != "" {
			for _, pid := range restoredIDs {
				if _, err := tx.ExecContext(ctx, `UPDATE file SET status = 'ready', deleted_at = NULL
					WHERE workspace_id = ? AND deleted_at = ?
					  AND (
					    page_id = ?
					    OR id IN (
					      SELECT json_extract(b.props, '$.file_id')
					      FROM block b
					      WHERE b.workspace_id = ? AND b.page_id = ? AND b.deleted_at IS NULL
					        AND b.type IN ('image', 'file')
					        AND json_extract(b.props, '$.file_id') IS NOT NULL
					    )
					  );`, workspaceID, origDeletedAt, pid, workspaceID, pid); err != nil {
					return err
				}
			}
		}

		// Rebuild page_fts and block_fts (or Postgres search tsvector) for every restored page from live block plain_text.
		for _, pid := range restoredIDs {
			if err := s.RebuildPageFTSBodyTx(ctx, tx, workspaceID, pid); err != nil {
				return err
			}
			if !s.isPostgres() {
				var pTitle string
				if err := tx.QueryRowContext(ctx, `SELECT title FROM page WHERE workspace_id = ? AND id = ?;`, workspaceID, pid).Scan(&pTitle); err != nil {
					return err
				}
				if _, err := tx.ExecContext(ctx, `DELETE FROM block_fts WHERE page_id = ? AND workspace_id = ?;`, pid, workspaceID); err != nil {
					return err
				}
				bRows, berr := tx.QueryContext(ctx, `SELECT id, plain_text FROM block WHERE page_id = ? AND deleted_at IS NULL AND plain_text != '' ORDER BY order_key ASC;`, pid)
				if berr != nil {
					return berr
				}
				type blkTxt struct {
					id  string
					txt string
				}
				var blks []blkTxt
				for bRows.Next() {
					var bt blkTxt
					if err := bRows.Scan(&bt.id, &bt.txt); err != nil {
						_ = bRows.Close()
						return err
					}
					blks = append(blks, bt)
				}
				_ = bRows.Close()
				for _, bt := range blks {
					if strings.TrimSpace(bt.txt) == "" {
						continue
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO block_fts (block_id, page_id, workspace_id, title, body) VALUES (?, ?, ?, ?, ?);`,
						bt.id, pid, workspaceID, pTitle, bt.txt); err != nil {
						return err
					}
				}
			} else {
				if _, err := tx.ExecContext(ctx, `UPDATE block SET search = to_tsvector('english', coalesce(plain_text, '')) WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`, workspaceID, pid); err != nil {
					return err
				}
			}
		}

		_, err = tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		restored = cur
		return err
	})
	return restored, err
}

// ListPageAncestors returns the page identified by startPageID and its parent chain up to root.
func (s *Store) ListPageAncestors(ctx context.Context, workspaceID, startPageID string) ([]Page, error) {
	var out []Page
	curID := startPageID
	for depth := 0; curID != "" && depth < MaxPageDepth+2; depth++ {
		pg, err := s.GetPageByID(ctx, workspaceID, curID)
		if errors.Is(err, ErrNotFound) {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pg)
		if pg.ParentPageID == nil || *pg.ParentPageID == "" || *pg.ParentPageID == curID {
			break
		}
		curID = *pg.ParentPageID
	}
	return out, nil
}

func listPageAncestorsTx(ctx context.Context, tx *sql.Tx, workspaceID, startPageID string) ([]Page, error) {
	var out []Page
	curID := startPageID
	for depth := 0; curID != "" && depth < MaxPageDepth+2; depth++ {
		pg, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, curID))
		if errors.Is(err, sql.ErrNoRows) {
			break
		}
		if err != nil {
			return nil, err
		}
		out = append(out, pg)
		if pg.ParentPageID == nil || *pg.ParentPageID == "" || *pg.ParentPageID == curID {
			break
		}
		curID = *pg.ParentPageID
	}
	return out, nil
}

func copyPageACLTx(ctx context.Context, tx *sql.Tx, workspaceID, srcPageID, dstPageID, actorID, nowStr string) error {
	rows, err := tx.QueryContext(ctx, `SELECT user_id, role FROM page_acl WHERE workspace_id = ? AND page_id = ?;`, workspaceID, srcPageID)
	if err != nil {
		return err
	}
	type aclRow struct {
		userID string
		role   string
	}
	var grants []aclRow
	for rows.Next() {
		var g aclRow
		if err := rows.Scan(&g.userID, &g.role); err != nil {
			_ = rows.Close()
			return err
		}
		grants = append(grants, g)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, g := range grants {
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_acl (id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT(page_id, user_id) DO NOTHING;`,
			ids.New(), workspaceID, dstPageID, g.userID, g.role, actorID, nowStr, nowStr); err != nil {
			return err
		}
	}
	return nil
}

func uniquePageSlugTx(ctx context.Context, tx *sql.Tx, workspaceID, base, excludePageID string) (string, error) {
	candidate := base
	for i := 2; i < 1000; i++ {
		var existingID string
		err := tx.QueryRowContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND slug = ? AND deleted_at IS NULL LIMIT 1;`, workspaceID, candidate).Scan(&existingID)
		if errors.Is(err, sql.ErrNoRows) || (err == nil && existingID == excludePageID) {
			return candidate, nil
		}
		if err != nil {
			return "", err
		}
		candidate = fmt.Sprintf("%s-%d", truncateSlugBase(base, 54), i)
	}
	return fmt.Sprintf("%s-%s", truncateSlugBase(base, 48), ids.New()[:8]), nil
}

func nextSiblingPageOrderKeyTx(ctx context.Context, tx *sql.Tx, workspaceID string, parentPageID, afterPageID *string, excludeID string) (string, error) {
	var lo, hi string

	buildWhere := func(extraCond string, extraArgs ...any) (string, []any) {
		var conds []string
		var args []any
		conds = append(conds, "workspace_id = ?")
		args = append(args, workspaceID)
		if parentPageID == nil || *parentPageID == "" {
			conds = append(conds, "parent_page_id IS NULL")
		} else {
			conds = append(conds, "parent_page_id = ?")
			args = append(args, *parentPageID)
		}
		conds = append(conds, "deleted_at IS NULL")
		if excludeID != "" {
			conds = append(conds, "id != ?")
			args = append(args, excludeID)
		}
		if extraCond != "" {
			conds = append(conds, extraCond)
			args = append(args, extraArgs...)
		}
		return strings.Join(conds, " AND "), args
	}

	if afterPageID != nil && *afterPageID != "" {
		err := tx.QueryRowContext(ctx, `SELECT order_key FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, *afterPageID).Scan(&lo)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return "", err
		}
		if lo != "" {
			where, args := buildWhere("order_key > ?", lo)
			err = tx.QueryRowContext(ctx, `SELECT order_key FROM page WHERE `+where+` ORDER BY order_key ASC LIMIT 1;`, args...).Scan(&hi)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			return keyBetween(lo, hi), nil
		}
	}

	where, args := buildWhere("")
	if err := tx.QueryRowContext(ctx, `SELECT COALESCE(MAX(order_key), '') FROM page WHERE `+where+`;`, args...).Scan(&lo); err != nil {
		return "", err
	}
	return keyBetween(lo, ""), nil
}

func keyBetween(lo, hi string) string {
	const midIdx = 31 // 'V'
	prefix := make([]byte, 0, len(lo)+4)
	i := 0
	for {
		loIdx := 0
		if i < len(lo) {
			loIdx = strings.IndexByte(base62Alphabet, lo[i])
			if loIdx < 0 {
				loIdx = 0
			}
		}
		hiIdx := len(base62Alphabet)
		if hi != "" && i < len(hi) {
			hiIdx = strings.IndexByte(base62Alphabet, hi[i])
			if hiIdx < 0 {
				hiIdx = len(base62Alphabet)
			}
		}

		if loIdx+1 < hiIdx {
			mid := (loIdx + hiIdx) / 2
			if lo == "" && hi == "" {
				mid = midIdx
			}
			prefix = append(prefix, base62Alphabet[mid])
			return string(prefix)
		}

		if loIdx == hiIdx {
			prefix = append(prefix, base62Alphabet[loIdx])
			i++
			continue
		}

		// Adjacent digits (loIdx + 1 == hiIdx): emit lo digit and recurse with upper bound open.
		prefix = append(prefix, base62Alphabet[loIdx])
		hi = ""
		i++
	}
}

func normalizeSlug(input, fallback string) string {
	var sb strings.Builder
	prevDash := false
	for _, r := range strings.ToLower(strings.TrimSpace(input)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			sb.WriteRune(r)
			prevDash = false
		} else if unicode.IsSpace(r) || r == '-' || r == '_' || r == '/' || r == '.' {
			if sb.Len() > 0 && !prevDash {
				sb.WriteByte('-')
				prevDash = true
			}
		}
		if sb.Len() >= 60 {
			break
		}
	}
	out := strings.Trim(sb.String(), "-")
	if out == "" {
		return fallback
	}
	return out
}

func truncateSlugBase(base string, maxLen int) string {
	if len(base) <= maxLen {
		return base
	}
	return strings.TrimRight(base[:maxLen], "-")
}

func pageColumnsList(alias string) string {
	cols := []string{
		"id", "workspace_id", "parent_page_id", "collection_id",
		"owner_member_id", "general_role", "kind", "title", "icon", "slug", "depth",
		"restricted", "row_number", "order_key", "version", "acl_epoch",
		"created_by", "updated_by", "created_at", "updated_at", "archived_at", "deleted_at",
		"edit_protected", "protect_managers",
	}
	if alias == "" {
		return strings.Join(cols, ", ")
	}
	prefixed := make([]string, len(cols))
	for i, c := range cols {
		prefixed[i] = alias + "." + c
	}
	return strings.Join(prefixed, ", ")
}

var selectPageColumns = `SELECT ` + pageColumnsList("") + ` FROM page`

// ListTrashedPages returns non-row soft-deleted pages in a workspace ordered newest-deleted first.
func (s *Store) ListTrashedPages(ctx context.Context, workspaceID string) ([]Page, error) {
	rows, err := s.reader.QueryContext(ctx,
		selectPageColumns+` WHERE workspace_id = ? AND deleted_at IS NOT NULL AND kind != 'row' ORDER BY deleted_at DESC LIMIT 200;`,
		workspaceID,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var pages []Page
	for rows.Next() {
		p, err := scanPage(rows)
		if err != nil {
			return nil, err
		}
		pages = append(pages, p)
	}
	return pages, rows.Err()
}

func scanPage(row rowScanner) (Page, error) {
	return scanPageWithExtras(row)
}

func scanPageWithExtras(row rowScanner, extras ...any) (Page, error) {
	var p Page
	var parentID, collID, ownerID, genRole, icon sql.NullString
	var archived, deleted SQLNullTime
	var rowNum sql.NullInt64
	var restrictedBool, editProtectedBool, protectManagersBool SQLBool
	var createdAt, updatedAt SQLTime

	dest := make([]any, 0, 24+len(extras))
	dest = append(dest,
		&p.ID, &p.WorkspaceID, &parentID, &collID,
		&ownerID, &genRole, &p.Kind, &p.Title, &icon, &p.Slug, &p.Depth,
		&restrictedBool, &rowNum, &p.OrderKey, &p.Version, &p.ACLEpoch,
		&p.CreatedBy, &p.UpdatedBy, &createdAt, &updatedAt, &archived, &deleted,
		&editProtectedBool, &protectManagersBool,
	)
	dest = append(dest, extras...)

	if err := row.Scan(dest...); err != nil {
		return Page{}, err
	}

	p.Restricted = bool(restrictedBool)
	p.EditProtected = bool(editProtectedBool)
	p.ProtectManagers = bool(protectManagersBool)
	if parentID.Valid {
		v := parentID.String
		p.ParentPageID = &v
	}
	if collID.Valid {
		v := collID.String
		p.CollectionID = &v
	}
	if ownerID.Valid {
		v := ownerID.String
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
	if rowNum.Valid {
		v := int(rowNum.Int64)
		p.RowNumber = &v
	}
	p.CreatedAt = createdAt.Time()
	p.UpdatedAt = updatedAt.Time()
	p.ArchivedAt = archived.Ptr()
	p.DeletedAt = deleted.Ptr()
	return p, nil
}
