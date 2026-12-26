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
	ErrForbidden   = errors.New("forbidden")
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
	Cover           *string    `json:"cover"`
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
	Cover              *string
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

type PageMetaRevision struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	PageID      string    `json:"page_id"`
	PageVersion int64     `json:"page_version"`
	ActorID     string    `json:"actor_id"`
	BeforeTitle *string   `json:"before_title,omitempty"`
	BeforeIcon  *string   `json:"before_icon,omitempty"`
	BeforeCover *string   `json:"before_cover,omitempty"`
	AfterTitle  *string   `json:"after_title,omitempty"`
	AfterIcon   *string   `json:"after_icon,omitempty"`
	AfterCover  *string   `json:"after_cover,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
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
			Cover:         in.Cover,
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
				kind, title, icon, cover, slug, depth, restricted, general_role, order_key, version, acl_epoch,
				created_by, updated_by, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?);`,
			created.ID, created.WorkspaceID, nullStringPtr(created.ParentPageID),
			nullStringPtr(created.CollectionID), nullStringPtr(created.OwnerMemberID),
			created.Kind, created.Title, nullStringPtr(created.Icon), nullStringPtr(created.Cover), created.Slug, created.Depth,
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
	p, err := scanPage(s.writer.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID))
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
// bumping page.version and workspace.tree_version, recording a page_meta_revision, and updating page_fts.
func (s *Store) RenamePage(ctx context.Context, workspaceID, pageID, newTitle, updatedBy string, now time.Time) (Page, error) {
	return s.RenamePageByActor(ctx, workspaceID, pageID, newTitle, updatedBy, now, "")
}

// RenamePageByActor updates the title and cosmetic slug and records a page_meta_revision attributed to actorID.
func (s *Store) RenamePageByActor(ctx context.Context, workspaceID, pageID, newTitle, updatedBy string, now time.Time, actorID string) (Page, error) {
	cleanTitle := strings.TrimSpace(newTitle)
	if cleanTitle == "" {
		cleanTitle = "Untitled"
	}
	if actorID == "" {
		actorID = updatedBy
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
		if nowUTC.IsZero() {
			nowUTC = time.Now().UTC()
		}
		nowStr := formatTime(nowUTC)
		oldTitle := cur.Title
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

		afterTitle := cur.Title
		if _, err := s.InsertPageMetaRevisionTx(ctx, tx, PageMetaRevision{
			WorkspaceID: workspaceID,
			PageID:      pageID,
			PageVersion: int64(cur.Version),
			ActorID:     actorID,
			BeforeTitle: &oldTitle,
			AfterTitle:  &afterTitle,
			CreatedAt:   nowUTC,
		}); err != nil {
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

		if cur.Kind == "row" {
			if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, pageID, cur.Title); err != nil {
				return err
			}
		} else if !s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `UPDATE page_fts SET title = ? WHERE page_id = ? AND workspace_id = ?;`, cur.Title, pageID, workspaceID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `
				UPDATE page
				SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A')
				WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID); err != nil {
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
	return s.UpdatePageIconByActor(ctx, workspaceID, pageID, icon, updatedBy, now, "")
}

// UpdatePageIconByActor updates a live page's icon and records a page_meta_revision attributed to actorID.
func (s *Store) UpdatePageIconByActor(ctx context.Context, workspaceID, pageID string, icon *string, updatedBy string, now time.Time, actorID string) (Page, error) {
	return s.updatePageAppearanceCol(ctx, workspaceID, pageID, "icon", icon, updatedBy, now, actorID)
}

// UpdatePageCover updates a live page's optional JSON cover configuration and bumps page/tree versions.
func (s *Store) UpdatePageCover(ctx context.Context, workspaceID, pageID string, cover *string, updatedBy string, now time.Time) (Page, error) {
	return s.UpdatePageCoverByActor(ctx, workspaceID, pageID, cover, updatedBy, now, "")
}

// UpdatePageCoverByActor updates a live page's cover and records a page_meta_revision attributed to actorID.
func (s *Store) UpdatePageCoverByActor(ctx context.Context, workspaceID, pageID string, cover *string, updatedBy string, now time.Time, actorID string) (Page, error) {
	return s.updatePageAppearanceCol(ctx, workspaceID, pageID, "cover", cover, updatedBy, now, actorID)
}

func (s *Store) updatePageAppearanceCol(ctx context.Context, workspaceID, pageID, field string, val *string, updatedBy string, now time.Time, actorID string) (Page, error) {
	if actorID == "" {
		actorID = updatedBy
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
		cur.Version++
		cur.UpdatedBy = updatedBy
		cur.UpdatedAt = now.UTC()
		if cur.UpdatedAt.IsZero() {
			cur.UpdatedAt = time.Now().UTC()
		}
		nowStr := formatTime(cur.UpdatedAt)

		rev := PageMetaRevision{
			WorkspaceID: workspaceID,
			PageID:      pageID,
			PageVersion: int64(cur.Version),
			ActorID:     actorID,
			CreatedAt:   cur.UpdatedAt,
		}
		var q string
		switch field {
		case "icon":
			rev.BeforeIcon = cur.Icon
			rev.AfterIcon = val
			cur.Icon = val
			q = `UPDATE page SET icon = ?, version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`
		case "cover":
			rev.BeforeCover = cur.Cover
			rev.AfterCover = val
			cur.Cover = val
			q = `UPDATE page SET cover = ?, version = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`
		default:
			return errors.New("unsupported appearance field")
		}
		if _, err := tx.ExecContext(ctx, q, nullStringPtr(val), cur.Version, cur.UpdatedBy, nowStr, workspaceID, pageID); err != nil {
			return err
		}
		if _, err := s.InsertPageMetaRevisionTx(ctx, tx, rev); err != nil {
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

// InsertPageMetaRevisionTx inserts a page_meta_revision row inside tx.
func (s *Store) InsertPageMetaRevisionTx(ctx context.Context, tx *sql.Tx, rev PageMetaRevision) (PageMetaRevision, error) {
	if rev.ID == "" {
		rev.ID = ids.New()
	}
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	} else {
		rev.CreatedAt = rev.CreatedAt.UTC()
	}
	_, err := tx.ExecContext(ctx, `
		INSERT INTO page_meta_revision (
			id, workspace_id, page_id, page_version, actor_id,
			before_title, before_icon, before_cover,
			after_title, after_icon, after_cover, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		rev.ID, rev.WorkspaceID, rev.PageID, rev.PageVersion, nullString(rev.ActorID),
		nullableTextPtr(rev.BeforeTitle), nullableTextPtr(rev.BeforeIcon), nullableTextPtr(rev.BeforeCover),
		nullableTextPtr(rev.AfterTitle), nullableTextPtr(rev.AfterIcon), nullableTextPtr(rev.AfterCover),
		formatTime(rev.CreatedAt),
	)
	if err != nil {
		return PageMetaRevision{}, err
	}
	return rev, nil
}

// ListPageMetaRevisions returns all metadata revisions for pageID ordered ascending by page_version.
func (s *Store) ListPageMetaRevisions(ctx context.Context, pageID string) ([]PageMetaRevision, error) {
	return s.ListPageMetaRevisionsSince(ctx, pageID, 0)
}

// ListPageMetaRevisionsSince returns metadata revisions for pageID with page_version > minPageVersion.
func (s *Store) ListPageMetaRevisionsSince(ctx context.Context, pageID string, minPageVersion int64) ([]PageMetaRevision, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT id, workspace_id, page_id, page_version, actor_id,
			before_title, before_icon, before_cover,
			after_title, after_icon, after_cover, created_at
		FROM page_meta_revision
		WHERE page_id = ? AND page_version > ?
		ORDER BY page_version ASC, created_at ASC, id ASC;`, pageID, minPageVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PageMetaRevision
	for rows.Next() {
		r, err := scanPageMetaRevision(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func scanPageMetaRevision(row rowScanner) (PageMetaRevision, error) {
	var r PageMetaRevision
	var actorID, beforeTitle, beforeIcon, beforeCover, afterTitle, afterIcon, afterCover sql.NullString
	var createdAt SQLTime
	if err := row.Scan(
		&r.ID, &r.WorkspaceID, &r.PageID, &r.PageVersion, &actorID,
		&beforeTitle, &beforeIcon, &beforeCover,
		&afterTitle, &afterIcon, &afterCover, &createdAt,
	); err != nil {
		return PageMetaRevision{}, err
	}
	r.ActorID = actorID.String
	if beforeTitle.Valid {
		v := beforeTitle.String
		r.BeforeTitle = &v
	}
	if beforeIcon.Valid {
		v := beforeIcon.String
		r.BeforeIcon = &v
	}
	if beforeCover.Valid {
		v := beforeCover.String
		r.BeforeCover = &v
	}
	if afterTitle.Valid {
		v := afterTitle.String
		r.AfterTitle = &v
	}
	if afterIcon.Valid {
		v := afterIcon.String
		r.AfterIcon = &v
	}
	if afterCover.Valid {
		v := afterCover.String
		r.AfterCover = &v
	}
	r.CreatedAt = createdAt.Time()
	return r, nil
}

func nullableTextPtr(s *string) any {
	if s == nil {
		return nil
	}
	return *s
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
	ChildCounts map[string]int
	HasMore     bool
	NextOffset  int
}

// SidebarWindow holds a bounded sidebar tree window containing top-level roots plus
// the active page's ancestor chain and immediate siblings.
type SidebarWindow struct {
	Pages              []Page
	HasChildren        map[string]bool
	ChildCounts        map[string]int
	HasMoreByParent    map[string]bool
	NextOffsetByParent map[string]int
	HasMoreRoots       bool
	NextRootsOffset    int
}

// ListSidebarChildPages lists a bounded page of live, non-archived child pages (or root pages
// when parentPageID is nil/empty) visible to viewerUserID, plus whether each returned page has children.
func (s *Store) ListSidebarChildPages(ctx context.Context, workspaceID, viewerUserID string, parentPageID *string, limit, offset int) (SidebarPageList, error) {
	return s.ListSidebarChildPagesACL(ctx, workspaceID, viewerUserID, parentPageID, "", limit, offset, nil)
}

func (s *Store) viewerIsWorkspaceAdmin(ctx context.Context, workspaceID, viewerUserID string) (isMember bool, isAdmin bool, err error) {
	var mRole, oidcTier string
	var oidcIssuer sql.NullString
	var isInstAdmin SQLBool
	var deactivated SQLNullTime
	err = s.writer.QueryRowContext(ctx, `
		SELECT m.role, u.oidc_issuer, u.oidc_tier, u.is_instance_admin, u.deactivated_at
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.user_id = ?;`, workspaceID, viewerUserID).
		Scan(&mRole, &oidcIssuer, &oidcTier, &isInstAdmin, &deactivated)
	if errors.Is(err, sql.ErrNoRows) {
		return false, false, nil
	}
	if err != nil {
		return false, false, err
	}
	if deactivated.Valid {
		return false, false, nil
	}
	instAdmin := oidcIssuer.Valid && oidcIssuer.String != "" && oidcTier == "metis_admin" && bool(isInstAdmin)
	return true, instAdmin || mRole == "owner" || mRole == "admin", nil
}

func (s *Store) sidebarVisibilityPred(alias string, isAdmin bool, workspaceID, viewerUserID string) (string, []any) {
	if isAdmin {
		pred := ` AND (
			` + alias + `.owner_member_id IS NULL
			OR ` + alias + `.owner_member_id IN (SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?)
			OR ` + alias + `.id IN (SELECT page_id FROM page_acl WHERE workspace_id = ? AND user_id = ? AND role != 'none')
		)`
		args := []any{workspaceID, viewerUserID, workspaceID, viewerUserID}
		return pred, args
	}
	pred := ` AND (
		(` + alias + `.owner_member_id IS NULL AND ` + alias + `.restricted = ?)
		OR ` + alias + `.owner_member_id IN (SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?)
		OR ` + alias + `.id IN (SELECT page_id FROM page_acl WHERE workspace_id = ? AND user_id = ? AND role != 'none')
	)
	AND ` + alias + `.id NOT IN (SELECT page_id FROM page_acl WHERE workspace_id = ? AND user_id = ? AND role = 'none')`
	args := []any{s.boolParam(false), workspaceID, viewerUserID, workspaceID, viewerUserID, workspaceID, viewerUserID}
	return pred, args
}

// ListSidebarChildPagesACL lists a bounded page of live, non-archived child pages (or root pages)
// filtered by ACL visibility before applying offset/limit and computing exact has_children.
func (s *Store) ListSidebarChildPagesACL(
	ctx context.Context,
	workspaceID, viewerUserID string,
	parentPageID *string,
	kindFilter string,
	limit, offset int,
	canView func(Page) bool,
) (SidebarPageList, error) {
	if limit <= 0 {
		limit = DefaultSidebarWindowPerParent
	}
	if limit > DefaultSidebarInlineLimit {
		limit = DefaultSidebarInlineLimit
	}
	if offset < 0 {
		offset = 0
	}

	isMember, isAdmin, err := s.viewerIsWorkspaceAdmin(ctx, workspaceID, viewerUserID)
	if err != nil {
		return SidebarPageList{}, err
	}
	out := SidebarPageList{
		HasChildren: make(map[string]bool),
		ChildCounts: make(map[string]int),
	}
	if !isMember {
		return out, nil
	}

	parentCond := `p.parent_page_id IS NULL`
	baseArgs := []any{workspaceID}
	if parentPageID != nil && *parentPageID != "" {
		parentCond = `p.parent_page_id = ?`
		baseArgs = append(baseArgs, *parentPageID)
	}
	kindCond := ""
	if kindFilter != "" {
		kindCond = ` AND p.kind = ?`
		baseArgs = append(baseArgs, kindFilter)
	}
	visPred, visArgs := s.sidebarVisibilityPred("p", isAdmin, workspaceID, viewerUserID)
	baseArgs = append(baseArgs, visArgs...)

	chunkSize := limit * 2
	if chunkSize < 32 {
		chunkSize = 32
	}
	if chunkSize > DefaultSidebarInlineLimit {
		chunkSize = DefaultSidebarInlineLimit
	}

	// #nosec G202 -- static column list and parameterized predicates only
	chunkQuery := `SELECT ` + pageColumnsList("p") + `
		FROM page p
		WHERE p.workspace_id = ?
		  AND ` + parentCond + `
		  AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row'` + kindCond + visPred + `
		ORDER BY p.order_key ASC, p.id ASC
		LIMIT ? OFFSET ?;`

	visibleSeen := 0
	sqlOffset := 0
	for {
		args := append(append([]any(nil), baseArgs...), chunkSize, sqlOffset)
		rows, err := s.reader.QueryContext(ctx, chunkQuery, args...)
		if err != nil {
			return SidebarPageList{}, err
		}
		scanned := 0
		for rows.Next() {
			scanned++
			p, serr := scanPage(rows)
			if serr != nil {
				_ = rows.Close()
				return SidebarPageList{}, serr
			}
			if canView != nil && !canView(p) {
				continue
			}
			if visibleSeen < offset {
				visibleSeen++
				continue
			}
			if len(out.Pages) < limit {
				out.Pages = append(out.Pages, p)
				visibleSeen++
			} else {
				out.HasMore = true
				out.NextOffset = offset + limit
				break
			}
		}
		if rerr := rows.Err(); rerr != nil {
			_ = rows.Close()
			return SidebarPageList{}, rerr
		}
		_ = rows.Close()
		if out.HasMore || scanned < chunkSize {
			break
		}
		sqlOffset += scanned
	}

	if err := s.populateHasChildren(ctx, workspaceID, viewerUserID, isAdmin, out.Pages, out.HasChildren, out.ChildCounts, canView); err != nil {
		return SidebarPageList{}, err
	}
	return out, nil
}

// ListWorkspacePagesPaginated lists a bounded ACL-filtered slice of live, non-archived workspace pages.
func (s *Store) ListWorkspacePagesPaginated(
	ctx context.Context,
	workspaceID, viewerUserID, kindFilter string,
	limit, offset int,
	needHasChildren bool,
	canView func(Page) bool,
) (SidebarPageList, error) {
	if limit <= 0 {
		limit = DefaultSidebarWindowPerParent
	}
	if limit > DefaultSidebarInlineLimit {
		limit = DefaultSidebarInlineLimit
	}
	if offset < 0 {
		offset = 0
	}

	isMember, isAdmin, err := s.viewerIsWorkspaceAdmin(ctx, workspaceID, viewerUserID)
	if err != nil {
		return SidebarPageList{}, err
	}
	out := SidebarPageList{
		HasChildren: make(map[string]bool),
		ChildCounts: make(map[string]int),
	}
	if !isMember {
		return out, nil
	}

	baseArgs := []any{workspaceID}
	kindCond := ""
	if kindFilter != "" {
		kindCond = ` AND p.kind = ?`
		baseArgs = append(baseArgs, kindFilter)
	}
	visPred, visArgs := s.sidebarVisibilityPred("p", isAdmin, workspaceID, viewerUserID)
	baseArgs = append(baseArgs, visArgs...)

	orderClause := `p.depth ASC, p.parent_page_id ASC, p.order_key ASC, p.id ASC`
	if s.isPostgres() {
		orderClause = `p.depth ASC, p.parent_page_id ASC NULLS FIRST, p.order_key ASC, p.id ASC`
	}

	chunkSize := limit * 2
	if chunkSize < 64 {
		chunkSize = 64
	}
	if chunkSize > DefaultSidebarInlineLimit {
		chunkSize = DefaultSidebarInlineLimit
	}

	// #nosec G202 -- static column list, static dialect order clause, and parameterized predicates only
	chunkQuery := `SELECT ` + pageColumnsList("p") + `
		FROM page p
		WHERE p.workspace_id = ?
		  AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row'` + kindCond + visPred + `
		ORDER BY ` + orderClause + `
		LIMIT ? OFFSET ?;`

	visibleSeen := 0
	sqlOffset := 0
	for {
		args := append(append([]any(nil), baseArgs...), chunkSize, sqlOffset)
		rows, err := s.reader.QueryContext(ctx, chunkQuery, args...)
		if err != nil {
			return SidebarPageList{}, err
		}
		scanned := 0
		for rows.Next() {
			scanned++
			p, serr := scanPage(rows)
			if serr != nil {
				_ = rows.Close()
				return SidebarPageList{}, serr
			}
			if canView != nil && !canView(p) {
				continue
			}
			if visibleSeen < offset {
				visibleSeen++
				continue
			}
			if len(out.Pages) < limit {
				out.Pages = append(out.Pages, p)
				visibleSeen++
			} else {
				out.HasMore = true
				out.NextOffset = offset + limit
				break
			}
		}
		if rerr := rows.Err(); rerr != nil {
			_ = rows.Close()
			return SidebarPageList{}, rerr
		}
		_ = rows.Close()
		if out.HasMore || scanned < chunkSize {
			break
		}
		sqlOffset += scanned
	}

	if needHasChildren {
		if err := s.populateHasChildren(ctx, workspaceID, viewerUserID, isAdmin, out.Pages, out.HasChildren, out.ChildCounts, canView); err != nil {
			return SidebarPageList{}, err
		}
	}
	return out, nil
}

func (s *Store) populateHasChildren(
	ctx context.Context,
	workspaceID, viewerUserID string,
	isAdmin bool,
	pages []Page,
	hasChildren map[string]bool,
	childCounts map[string]int,
	canView func(Page) bool,
) error {
	if len(pages) == 0 {
		return nil
	}
	parentIDs := make([]string, 0, len(pages))
	for _, p := range pages {
		parentIDs = append(parentIDs, p.ID)
	}
	inPH, inArgs := inClauseArgs(parentIDs)
	visPred, visArgs := s.sidebarVisibilityPred("c", isAdmin, workspaceID, viewerUserID)
	args := make([]any, 0, 1+len(inArgs)+len(visArgs))
	args = append(args, workspaceID)
	args = append(args, inArgs...)
	args = append(args, visArgs...)

	// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
	q := `SELECT ` + pageColumnsList("c") + `
		FROM page c
		WHERE c.workspace_id = ?
		  AND c.parent_page_id IN (` + inPH + `)
		  AND c.deleted_at IS NULL AND c.archived_at IS NULL AND c.kind != 'row'` + visPred + `
		ORDER BY c.parent_page_id ASC, c.order_key ASC, c.id ASC;`
	rows, err := s.reader.QueryContext(ctx, q, args...)
	if err != nil {
		return err
	}
	defer rows.Close()

	for rows.Next() {
		child, err := scanPage(rows)
		if err != nil {
			return err
		}
		if child.ParentPageID == nil || *child.ParentPageID == "" {
			continue
		}
		if canView == nil || canView(child) {
			pid := *child.ParentPageID
			hasChildren[pid] = true
			if childCounts != nil {
				childCounts[pid]++
			}
		}
	}
	return rows.Err()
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
		HasChildren:        make(map[string]bool, len(roots.HasChildren)),
		ChildCounts:        make(map[string]int, len(roots.ChildCounts)),
		HasMoreByParent:    make(map[string]bool),
		NextOffsetByParent: make(map[string]int),
		HasMoreRoots:       roots.HasMore,
		NextRootsOffset:    roots.NextOffset,
	}
	for k, v := range roots.HasChildren {
		if v {
			win.HasChildren[k] = true
		}
	}
	for k, v := range roots.ChildCounts {
		if v > 0 {
			win.ChildCounts[k] = v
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
		var checkedAdmin, isMember, isAdmin bool
		maxAutoWindow := perParentLimit * 5
		for idx, anc := range chain {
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
			targetChildID := ""
			if idx+1 < len(chain) {
				targetChildID = chain[idx+1].ID
			}
			var children SidebarPageList
			loadedCount := 0
			for off := 0; ; {
				var lerr error
				children, lerr = s.ListSidebarChildPages(ctx, workspaceID, viewerUserID, &anc.ID, perParentLimit, off)
				if lerr != nil {
					return SidebarWindow{}, lerr
				}
				if len(children.Pages) > 0 {
					win.HasChildren[anc.ID] = true
				}
				for _, cp := range children.Pages {
					addPage(cp)
				}
				loadedCount += len(children.Pages)
				for k, v := range children.HasChildren {
					if v {
						win.HasChildren[k] = true
					}
				}
				for k, v := range children.ChildCounts {
					if v > 0 {
						win.ChildCounts[k] = v
					}
				}
				if !children.HasMore || targetChildID == "" || seen[targetChildID] || children.NextOffset <= off || children.NextOffset >= maxAutoWindow {
					break
				}
				off = children.NextOffset
			}
			if children.HasMore {
				win.HasMoreByParent[anc.ID] = true
				win.NextOffsetByParent[anc.ID] = children.NextOffset
			}
			if !children.HasMore && win.ChildCounts[anc.ID] < loadedCount {
				win.ChildCounts[anc.ID] = loadedCount
			} else if children.HasMore && win.ChildCounts[anc.ID] == 0 {
				if !checkedAdmin {
					checkedAdmin = true
					isMember, isAdmin, _ = s.viewerIsWorkspaceAdmin(ctx, workspaceID, viewerUserID)
				}
				if isMember {
					_ = s.populateHasChildren(ctx, workspaceID, viewerUserID, isAdmin, []Page{anc}, win.HasChildren, win.ChildCounts, nil)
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

	rows, err := s.writer.QueryContext(ctx, query, workspaceID, pageID, workspaceID, workspaceID)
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

// ValidateMovePageToWorkspace checks whether updatedBy is authorized to move pageID and its
// entire descendant subtree from srcWorkspaceID to dstWorkspaceID without mutating state.
func (s *Store) ValidateMovePageToWorkspace(ctx context.Context, srcWorkspaceID, dstWorkspaceID, pageID, updatedBy string) error {
	if srcWorkspaceID == "" || dstWorkspaceID == "" || pageID == "" || updatedBy == "" {
		return fmt.Errorf("%w: workspace and page IDs are required", ErrInvalidMove)
	}
	if srcWorkspaceID == dstWorkspaceID {
		return fmt.Errorf("%w: source and destination workspaces are identical", ErrInvalidMove)
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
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
		pageSet, _, _, _, err := collectMoveSubtreeTx(ctx, tx, srcWorkspaceID, pageID)
		if err != nil {
			return err
		}
		return s.checkMoveSubtreeACLTx(ctx, tx, srcWorkspaceID, dstWorkspaceID, dstKind, cur, updatedBy, pageSet)
	})
}

// HasSharedEmbeddedCollection reports whether moving pageID out of srcWorkspaceID touches
// an embedded database collection whose host page lives outside pageID's parent-child subtree
// and is still referenced by unmoved pages or unmoved child pages in srcWorkspaceID.
func (s *Store) HasSharedEmbeddedCollection(ctx context.Context, srcWorkspaceID, pageID string) (bool, error) {
	if srcWorkspaceID == "" || pageID == "" {
		return false, nil
	}
	var hasShared bool
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		_, _, _, sharedColls, err := collectMoveSubtreeTx(ctx, tx, srcWorkspaceID, pageID)
		if err != nil {
			return err
		}
		hasShared = len(sharedColls) > 0
		return nil
	})
	return hasShared, err
}

func collectMoveSubtreeTx(ctx context.Context, tx *sql.Tx, srcWorkspaceID, pageID string) (map[string]struct{}, map[string]struct{}, map[string]string, []string, error) {
	pageSet := map[string]struct{}{pageID: {}}
	collSet := map[string]struct{}{}
	pulledHostParent := map[string]string{}
	sharedSet := map[string]struct{}{}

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

	isCollReferencedOutside := func(outsideBlocks []struct {
		collID    string
		ownerColl string
	}, cid, hostPageID string) (bool, error) {
		for _, ob := range outsideBlocks {
			if ob.collID == cid && ob.ownerColl != cid {
				return true, nil
			}
		}
		childRows, err := tx.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND parent_page_id = ? AND deleted_at IS NULL AND kind != 'row';`, srcWorkspaceID, hostPageID)
		if err != nil {
			return false, err
		}
		defer childRows.Close()
		for childRows.Next() {
			var childID string
			if err := childRows.Scan(&childID); err != nil {
				return false, err
			}
			if _, ok := pageSet[childID]; !ok {
				return true, nil
			}
		}
		return false, childRows.Err()
	}

	for {
		beforePages, beforeColls, beforeShared := len(pageSet), len(collSet), len(sharedSet)
		if err := expandParents(); err != nil {
			return nil, nil, nil, nil, err
		}
		inPH, inArgs := inClauseArgs(sortedKeys(pageSet))
		args := append([]any{srcWorkspaceID}, inArgs...)
		// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
		cRows, err := tx.QueryContext(ctx, `SELECT id FROM collection WHERE workspace_id = ? AND page_id IN (`+inPH+`);`, args...)
		if err != nil {
			return nil, nil, nil, nil, err
		}
		for cRows.Next() {
			var cid string
			if err := cRows.Scan(&cid); err != nil {
				_ = cRows.Close()
				return nil, nil, nil, nil, err
			}
			collSet[cid] = struct{}{}
		}
		_ = cRows.Close()
		if err := cRows.Err(); err != nil {
			return nil, nil, nil, nil, err
		}

		// Also inspect live database blocks on moved pages for embedded collections hosted elsewhere in srcWorkspaceID.
		// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
		bRows, berr := tx.QueryContext(ctx, `
			SELECT b.page_id, b.props
			FROM block b
			JOIN page p ON p.workspace_id = b.workspace_id AND p.id = b.page_id AND p.deleted_at IS NULL
			WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND b.type = 'database' AND b.page_id IN (`+inPH+`)
			ORDER BY b.page_id, b.order_key, b.id;`, args...)
		if berr != nil {
			return nil, nil, nil, nil, berr
		}
		embedderByColl := make(map[string]string)
		var candidateColls []string
		for bRows.Next() {
			var embedPageID, rawProps string
			if serr := bRows.Scan(&embedPageID, &rawProps); serr != nil {
				_ = bRows.Close()
				return nil, nil, nil, nil, serr
			}
			cid := extractEmbeddedDatabaseCollectionID(rawProps)
			if cid == "" {
				continue
			}
			if _, ok := collSet[cid]; ok {
				continue
			}
			if _, ok := sharedSet[cid]; ok {
				continue
			}
			if _, queued := embedderByColl[cid]; !queued {
				embedderByColl[cid] = embedPageID
				candidateColls = append(candidateColls, cid)
			}
		}
		_ = bRows.Close()
		if err := bRows.Err(); err != nil {
			return nil, nil, nil, nil, err
		}

		if len(candidateColls) > 0 {
			sort.Strings(candidateColls)
			ccPH, ccArgs := inClauseArgs(candidateColls)
			ecArgs := append([]any{srcWorkspaceID}, ccArgs...)
			// #nosec G202 -- ccPH only expands fixed "?,?" placeholders for parameterized IDs
			ecRows, eerr := tx.QueryContext(ctx, `
				SELECT c.id, c.page_id
				FROM collection c
				JOIN page p ON p.workspace_id = c.workspace_id AND p.id = c.page_id AND p.deleted_at IS NULL
				WHERE c.workspace_id = ? AND c.deleted_at IS NULL AND c.id IN (`+ccPH+`);`, ecArgs...)
			if eerr != nil {
				return nil, nil, nil, nil, eerr
			}
			type hostCand struct {
				cid    string
				hostID string
			}
			var candidates []hostCand
			var needOutsideCheck bool
			for ecRows.Next() {
				var item hostCand
				if serr := ecRows.Scan(&item.cid, &item.hostID); serr != nil {
					_ = ecRows.Close()
					return nil, nil, nil, nil, serr
				}
				if _, ok := pageSet[item.hostID]; !ok {
					needOutsideCheck = true
				}
				candidates = append(candidates, item)
			}
			_ = ecRows.Close()
			if err := ecRows.Err(); err != nil {
				return nil, nil, nil, nil, err
			}

			var outsideBlocks []struct {
				collID    string
				ownerColl string
			}
			if needOutsideCheck {
				// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
				oRows, oerr := tx.QueryContext(ctx, `
					SELECT b.props, COALESCE(p.collection_id, '')
					FROM block b
					JOIN page p ON p.workspace_id = b.workspace_id AND p.id = b.page_id AND p.deleted_at IS NULL
					WHERE b.workspace_id = ? AND b.deleted_at IS NULL AND b.type = 'database' AND b.page_id NOT IN (`+inPH+`);`, args...)
				if oerr != nil {
					return nil, nil, nil, nil, oerr
				}
				for oRows.Next() {
					var rawProps, ownerColl string
					if serr := oRows.Scan(&rawProps, &ownerColl); serr != nil {
						_ = oRows.Close()
						return nil, nil, nil, nil, serr
					}
					if ocid := extractEmbeddedDatabaseCollectionID(rawProps); ocid != "" {
						outsideBlocks = append(outsideBlocks, struct {
							collID    string
							ownerColl string
						}{collID: ocid, ownerColl: ownerColl})
					}
				}
				_ = oRows.Close()
				if err := oRows.Err(); err != nil {
					return nil, nil, nil, nil, err
				}
			}

			for _, item := range candidates {
				if _, inSet := pageSet[item.hostID]; inSet {
					collSet[item.cid] = struct{}{}
					continue
				}
				shared, serr := isCollReferencedOutside(outsideBlocks, item.cid, item.hostID)
				if serr != nil {
					return nil, nil, nil, nil, serr
				}
				if shared {
					sharedSet[item.cid] = struct{}{}
					continue
				}
				collSet[item.cid] = struct{}{}
				pageSet[item.hostID] = struct{}{}
				if embPID := embedderByColl[item.cid]; embPID != "" {
					pulledHostParent[item.hostID] = embPID
				}
			}
		}

		if len(collSet) > 0 {
			cPH, cArgs := inClauseArgs(sortedKeys(collSet))
			rpArgs := append([]any{srcWorkspaceID}, cArgs...)
			// #nosec G202 -- cPH only expands fixed "?,?" placeholders for parameterized IDs
			rpRows, err := tx.QueryContext(ctx, `SELECT id FROM page WHERE workspace_id = ? AND collection_id IN (`+cPH+`);`, rpArgs...)
			if err != nil {
				return nil, nil, nil, nil, err
			}
			for rpRows.Next() {
				var pid string
				if err := rpRows.Scan(&pid); err != nil {
					_ = rpRows.Close()
					return nil, nil, nil, nil, err
				}
				pageSet[pid] = struct{}{}
			}
			_ = rpRows.Close()
			if err := rpRows.Err(); err != nil {
				return nil, nil, nil, nil, err
			}
		}
		if len(pageSet) == beforePages && len(collSet) == beforeColls && len(sharedSet) == beforeShared {
			break
		}
	}
	return pageSet, collSet, pulledHostParent, sortedKeys(sharedSet), nil
}

func (s *Store) checkMoveSubtreeACLTx(
	ctx context.Context,
	tx *sql.Tx,
	srcWorkspaceID, dstWorkspaceID, dstKind string,
	root Page,
	updatedBy string,
	pageSet map[string]struct{},
) error {
	var srcMemID, srcRole string
	if err := tx.QueryRowContext(ctx, `SELECT id, role FROM membership WHERE workspace_id = ? AND user_id = ?;`, srcWorkspaceID, updatedBy).Scan(&srcMemID, &srcRole); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}

	var oidcIssuer sql.NullString
	var oidcTier string
	var isInstAdmin SQLBool
	var deactivated SQLNullTime
	if err := tx.QueryRowContext(ctx, `SELECT oidc_issuer, oidc_tier, is_instance_admin, deactivated_at FROM app_user WHERE id = ?;`, updatedBy).
		Scan(&oidcIssuer, &oidcTier, &isInstAdmin, &deactivated); errors.Is(err, sql.ErrNoRows) {
		return ErrForbidden
	} else if err != nil {
		return err
	}
	if deactivated.Valid {
		return fmt.Errorf("%w: user is disabled", ErrForbidden)
	}
	isInstanceAdmin := oidcIssuer.Valid && oidcIssuer.String != "" && oidcTier == "metis_admin" && bool(isInstAdmin)
	if !isInstanceAdmin && (oidcTier == "metis_guest" || srcRole == "guest") {
		return fmt.Errorf("%w: guests cannot move pages across workspaces", ErrForbidden)
	}
	var dstRole string
	if err := tx.QueryRowContext(ctx, `SELECT role FROM membership WHERE workspace_id = ? AND user_id = ?;`, dstWorkspaceID, updatedBy).Scan(&dstRole); errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	} else if err != nil {
		return err
	}
	if !isInstanceAdmin && dstRole == "guest" {
		return fmt.Errorf("%w: guests cannot move pages into destination workspace", ErrForbidden)
	}
	if isInstanceAdmin || srcRole == "owner" || srcRole == "admin" {
		return nil
	}

	// Non-admin caller: verify visibility, edit, and share-safe rights across EVERY page in pageSet.
	if !root.Restricted && root.ParentPageID != nil && *root.ParentPageID != "" {
		ancs, aerr := listPageAncestorsTx(ctx, tx, srcWorkspaceID, *root.ParentPageID)
		if aerr != nil {
			return aerr
		}
		for _, anc := range ancs {
			if !anc.Restricted {
				continue
			}
			var ancRole string
			gErr := tx.QueryRowContext(ctx, `SELECT role FROM page_acl WHERE workspace_id = ? AND page_id = ? AND user_id = ?;`, srcWorkspaceID, anc.ID, updatedBy).Scan(&ancRole)
			if errors.Is(gErr, sql.ErrNoRows) {
				if anc.OwnerMemberID == nil || *anc.OwnerMemberID != srcMemID {
					return fmt.Errorf("%w: missing full access on restricted ancestor", ErrForbidden)
				}
			} else if gErr != nil {
				return gErr
			} else if ancRole != "full" {
				return fmt.Errorf("%w: missing full access on restricted ancestor", ErrForbidden)
			}
		}
	}

	dstMembers := make(map[string]bool)
	dmRows, err := tx.QueryContext(ctx, `SELECT user_id FROM membership WHERE workspace_id = ?;`, dstWorkspaceID)
	if err != nil {
		return err
	}
	for dmRows.Next() {
		var uid string
		if serr := dmRows.Scan(&uid); serr != nil {
			_ = dmRows.Close()
			return serr
		}
		dstMembers[uid] = true
	}
	if serr := dmRows.Close(); serr != nil {
		return serr
	}
	if err := dmRows.Err(); err != nil {
		return err
	}

	pageIDs := sortedKeys(pageSet)
	pagePH, pageArgs := inClauseArgs(pageIDs)

	type subPageACLInfo struct {
		id            string
		ownerMemberID *string
		restricted    bool
		editProtected bool
	}
	pages := make([]subPageACLInfo, 0, len(pageIDs))
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	pRows, err := tx.QueryContext(ctx, `SELECT id, owner_member_id, restricted, edit_protected FROM page WHERE workspace_id = ? AND id IN (`+pagePH+`);`,
		append([]any{srcWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	for pRows.Next() {
		var info subPageACLInfo
		var ownerID sql.NullString
		var restr, editProt SQLBool
		if serr := pRows.Scan(&info.id, &ownerID, &restr, &editProt); serr != nil {
			_ = pRows.Close()
			return serr
		}
		if ownerID.Valid && ownerID.String != "" {
			v := ownerID.String
			info.ownerMemberID = &v
		}
		info.restricted = bool(restr)
		info.editProtected = bool(editProt)
		pages = append(pages, info)
	}
	if serr := pRows.Close(); serr != nil {
		return serr
	}
	if err := pRows.Err(); err != nil {
		return err
	}

	grantsByPage := make(map[string]map[string]string, len(pageIDs))
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	aclRows, err := tx.QueryContext(ctx, `SELECT page_id, user_id, role FROM page_acl WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`,
		append([]any{srcWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	for aclRows.Next() {
		var pid, uid, role string
		if serr := aclRows.Scan(&pid, &uid, &role); serr != nil {
			_ = aclRows.Close()
			return serr
		}
		m := grantsByPage[pid]
		if m == nil {
			m = make(map[string]string)
			grantsByPage[pid] = m
		}
		m[uid] = role
	}
	if serr := aclRows.Close(); serr != nil {
		return serr
	}
	if err := aclRows.Err(); err != nil {
		return err
	}

	for _, pg := range pages {
		grants := grantsByPage[pg.id]
		callerRole := grants[updatedBy]
		if pg.editProtected {
			return fmt.Errorf("%w: cannot move edit-protected page across workspaces", ErrForbidden)
		}
		isOwnPrivate := pg.ownerMemberID != nil && *pg.ownerMemberID == srcMemID
		if pg.ownerMemberID != nil && *pg.ownerMemberID != "" && !isOwnPrivate && callerRole != "full" {
			return fmt.Errorf("%w: cannot move another user's private page", ErrForbidden)
		}
		if pg.id == root.ID {
			if callerRole != "" && callerRole != "full" {
				return fmt.Errorf("%w: moving page across workspaces requires full access", ErrForbidden)
			}
			if pg.restricted && !isOwnPrivate && callerRole != "full" {
				return fmt.Errorf("%w: moving restricted page requires full access", ErrForbidden)
			}
			if !pg.restricted && !isOwnPrivate && callerRole != "full" {
				return fmt.Errorf("%w: moving shared page across workspaces requires full access or admin role", ErrForbidden)
			}
			continue
		}

		// Any descendant page or collection row (live or soft-deleted):
		if pg.restricted {
			return fmt.Errorf("%w: cannot move subtree containing restricted descendant page", ErrForbidden)
		}
		if callerRole != "" && callerRole != "full" {
			return fmt.Errorf("%w: insufficient permission on descendant page", ErrForbidden)
		}
		if len(grants) > 0 {
			if callerRole != "full" {
				return fmt.Errorf("%w: descendant page has explicit ACL grants without mover full access", ErrForbidden)
			}
			for uid, role := range grants {
				if role != "full" {
					return fmt.Errorf("%w: descendant page carries narrower ACL grant", ErrForbidden)
				}
				if dstKind != "shared" && uid != updatedBy {
					return fmt.Errorf("%w: descendant page ACL grant would be stripped in private destination", ErrForbidden)
				}
				if dstKind == "shared" && !dstMembers[uid] {
					return fmt.Errorf("%w: descendant page ACL grant user is not in destination workspace", ErrForbidden)
				}
			}
		}
	}
	return nil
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
		} else {
			if _, err := tx.ExecContext(ctx, `SET CONSTRAINTS ALL DEFERRED;`); err != nil {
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

		var srcSlug string
		if err := tx.QueryRowContext(ctx, `SELECT slug FROM workspace WHERE id = ? AND deleted_at IS NULL;`, srcWorkspaceID).Scan(&srcSlug); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		var dstKind, dstSlug string
		if err := tx.QueryRowContext(ctx, `SELECT kind, slug FROM workspace WHERE id = ? AND deleted_at IS NULL;`, dstWorkspaceID).Scan(&dstKind, &dstSlug); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		var dstMemID, dstRole string
		if err := tx.QueryRowContext(ctx, `SELECT id, role FROM membership WHERE workspace_id = ? AND user_id = ?;`, dstWorkspaceID, updatedBy).Scan(&dstMemID, &dstRole); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		// Collect full subtree of pages and hosted/exclusively-embedded collections (fixed point).
		pageSet, collSet, pulledHostParent, _, err := collectMoveSubtreeTx(ctx, tx, srcWorkspaceID, pageID)
		if err != nil {
			return err
		}
		if err := s.checkMoveSubtreeACLTx(ctx, tx, srcWorkspaceID, dstWorkspaceID, dstKind, cur, updatedBy, pageSet); err != nil {
			return err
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
			`DELETE FROM page_watch WHERE workspace_id = ? AND page_id IN (` + pagePH + `) AND user_id NOT IN (SELECT user_id FROM membership WHERE workspace_id = ?);`,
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
		// Sever cross-workspace row_relation links where one endpoint stays in srcWorkspaceID.
		// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
		if _, err := tx.ExecContext(ctx, `DELETE FROM row_relation WHERE workspace_id = ? AND ((source_row_page_id IN (`+pagePH+`) AND target_row_page_id NOT IN (`+pagePH+`)) OR (source_row_page_id NOT IN (`+pagePH+`) AND target_row_page_id IN (`+pagePH+`)));`,
			append(append(append(append([]any{srcWorkspaceID}, pageArgs...), pageArgs...), pageArgs...), pageArgs...)...); err != nil {
			return err
		}

		// Delete old page_fts entries before mutating workspace_id (SQLite only; block_fts joins block.workspace_id directly).
		if !s.isPostgres() {
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`, append([]any{srcWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
		}

		// Reparent all moved pages to dstWorkspaceID; root and pulled-in collection hosts reset parent & depth.
		resetIDs := []string{pageID}
		for hid := range pulledHostParent {
			if hid != pageID {
				resetIDs = append(resetIDs, hid)
			}
		}
		sort.Strings(resetIDs)
		resetPH, resetArgs := inClauseArgs(resetIDs)

		ownerExpr := `CASE WHEN owner_member_id IS NOT NULL THEN ? ELSE NULL END`
		if s.isPostgres() {
			ownerExpr = `CASE WHEN owner_member_id IS NOT NULL THEN CAST(? AS uuid) ELSE NULL END`
		}
		updArgs := make([]any, 0, 12+len(resetArgs)*2+len(pageArgs))
		updArgs = append(updArgs, dstWorkspaceID)
		updArgs = append(updArgs, resetArgs...)
		updArgs = append(updArgs, resetArgs...)
		updArgs = append(updArgs, cur.Depth, cur.Depth, pageID, orderKey, ownerMemberVal, updatedBy, nowStr, srcWorkspaceID)
		updArgs = append(updArgs, pageArgs...)
		// #nosec G202 -- resetPH and pagePH only expand fixed "?,?" placeholders for parameterized IDs
		if _, err := tx.ExecContext(ctx, `
			UPDATE page
			SET workspace_id = ?,
				parent_page_id = CASE WHEN id IN (`+resetPH+`) THEN NULL ELSE parent_page_id END,
				depth = CASE WHEN id IN (`+resetPH+`) THEN 0 WHEN kind = 'row' THEN 0 WHEN depth - ? < 0 THEN 0 ELSE depth - ? END,
				order_key = CASE WHEN id = ? THEN ? ELSE order_key END,
				owner_member_id = `+ownerExpr+`,
				version = version + 1,
				acl_epoch = acl_epoch + 1,
				updated_by = ?,
				updated_at = ?
			WHERE workspace_id = ? AND id IN (`+pagePH+`);`,
			updArgs...); err != nil {
			return err
		}

		// Nest pulled-in embedded collection host pages under their embedding moved page in dstWorkspaceID.
		pulledHostIDs := make([]string, 0, len(pulledHostParent))
		for hid := range pulledHostParent {
			pulledHostIDs = append(pulledHostIDs, hid)
		}
		sort.Strings(pulledHostIDs)
		for _, hostID := range pulledHostIDs {
			embID := pulledHostParent[hostID]
			if embID == "" {
				embID = pageID
			}
			var embDepth int
			var embKind string
			if qerr := tx.QueryRowContext(ctx, `SELECT depth, kind FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, dstWorkspaceID, embID).Scan(&embDepth, &embKind); qerr != nil || embKind == "row" {
				embID = pageID
				embDepth = 0
			}
			if embID != hostID && embDepth+1 <= MaxPageDepth {
				if _, uerr := tx.ExecContext(ctx, `UPDATE page SET parent_page_id = ?, depth = ? WHERE workspace_id = ? AND id = ?;`, embID, embDepth+1, dstWorkspaceID, hostID); uerr != nil {
					return uerr
				}
			}
		}

		// Rewrite internal span/prop page links on moved blocks to target dstSlug cleanly.
		if err := rewriteMovedBlockLinksTx(ctx, tx, srcWorkspaceID, srcSlug, dstSlug, pageSet, pagePH, pageArgs, nowStr); err != nil {
			return err
		}

		// Preserve /pub/{oldWS}/{oldSlug} aliases, disambiguate slug collisions in dstWorkspaceID,
		// and transfer link creator ownership if the original creator is not a destination member.
		if err := s.migrateMovedShareLinksTx(ctx, tx, srcWorkspaceID, dstWorkspaceID, dstRole, updatedBy, pagePH, pageArgs, nowUTC); err != nil {
			return err
		}

		for _, stmt := range []string{
			`UPDATE page_acl SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE block SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE block_revision SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE page_meta_revision SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE thread SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE comment SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE comment_reaction SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE file SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE share_link SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE notification SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE page_link SET workspace_id = ? WHERE workspace_id = ? AND source_page_id IN (` + pagePH + `);`,
			`UPDATE user_page_state SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE page_watch SET workspace_id = ? WHERE workspace_id = ? AND page_id IN (` + pagePH + `);`,
			`UPDATE row_values SET workspace_id = ? WHERE workspace_id = ? AND row_page_id IN (` + pagePH + `);`,
			`UPDATE row_relation SET workspace_id = ? WHERE workspace_id = ? AND source_row_page_id IN (` + pagePH + `);`,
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
				`UPDATE collection_template SET workspace_id = ? WHERE workspace_id = ? AND collection_id IN (` + collPH + `);`,
			} {
				qArgs := append([]any{dstWorkspaceID, srcWorkspaceID}, collArgs...)
				if _, err := tx.ExecContext(ctx, stmt, qArgs...); err != nil {
					return err
				}
			}
		}

		// Prune watches for any destination member who no longer has canView access on the moved page.
		if err := pruneUnauthorizedMovedWatchesTx(ctx, tx, dstWorkspaceID, dstKind, pageIDs, collIDs); err != nil {
			return err
		}

		// Rebuild page_fts entries under dstWorkspaceID for live moved pages (SQLite only; block_fts joins block.workspace_id).
		if !s.isPostgres() {
			// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
			if _, err := tx.ExecContext(ctx, `
				INSERT INTO page_fts (page_id, workspace_id, title, body)
				SELECT id, workspace_id, title, ''
				FROM page
				WHERE workspace_id = ? AND id IN (`+pagePH+`) AND deleted_at IS NULL AND archived_at IS NULL AND kind != 'row';`,
				append([]any{dstWorkspaceID}, pageArgs...)...); err != nil {
				return err
			}
		}
		for _, cid := range collIDs {
			if err := s.reindexCollectionRowsFTSTx(ctx, tx, dstWorkspaceID, cid); err != nil {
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
		softDelFileSQL := targetCTE + `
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
			  );`
		if s.isPostgres() {
			softDelFileSQL = targetCTE + `
			UPDATE file
			SET status = 'deleted', deleted_at = ?
			WHERE workspace_id = ? AND deleted_at IS NULL
			  AND (
			    page_id IN (SELECT id FROM affected)
			    OR id::text IN (
			      SELECT b.props->>'file_id'
			      FROM block b
			      WHERE b.workspace_id = ? AND b.page_id IN (SELECT id FROM affected)
			        AND b.type IN ('image', 'file')
			        AND NULLIF(b.props->>'file_id', '') IS NOT NULL
			    )
			  )
			  AND NOT EXISTS (
			    SELECT 1 FROM block lb
			    JOIN page lp ON lp.id = lb.page_id AND lp.workspace_id = lb.workspace_id
			    WHERE lb.workspace_id = file.workspace_id
			      AND lb.deleted_at IS NULL
			      AND lp.deleted_at IS NULL
			      AND lb.type IN ('image', 'file')
			      AND lb.props->>'file_id' = file.id::text
			  );`
		}
		if _, err := tx.ExecContext(ctx, softDelFileSQL,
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
			var parentDeleted SQLNullTime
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
				depthClampExpr := `MAX(0, depth + ?)`
				if s.isPostgres() {
					depthClampExpr = `GREATEST(0, depth + ?)`
				}
				for _, did := range restoredIDs[1:] {
					// #nosec G202 -- depthClampExpr is a constant dialect-selected SQL expression
					if _, err := tx.ExecContext(ctx, `UPDATE page
						SET depth = `+depthClampExpr+`, deleted_at = NULL, archived_at = NULL,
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
			restoreFileSQL := `UPDATE file SET status = 'ready', deleted_at = NULL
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
				  );`
			if s.isPostgres() {
				restoreFileSQL = `UPDATE file SET status = 'ready', deleted_at = NULL
				WHERE workspace_id = ? AND deleted_at = ?
				  AND (
				    page_id = ?
				    OR id::text IN (
				      SELECT b.props->>'file_id'
				      FROM block b
				      WHERE b.workspace_id = ? AND b.page_id = ? AND b.deleted_at IS NULL
				        AND b.type IN ('image', 'file')
				        AND NULLIF(b.props->>'file_id', '') IS NOT NULL
				    )
				  );`
			}
			for _, pid := range restoredIDs {
				if _, err := tx.ExecContext(ctx, restoreFileSQL, workspaceID, origDeletedAt, pid, workspaceID, pid); err != nil {
					return err
				}
			}
		}

		// Rebuild page_fts (or Postgres search tsvector) for every restored page.
		// SQLite block_fts entries stay linked via block.rowid and reappear once page.deleted_at is cleared.
		for _, pid := range restoredIDs {
			if err := s.RebuildPageFTSBodyTx(ctx, tx, workspaceID, pid); err != nil {
				return err
			}
			if s.isPostgres() {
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
	// Load the candidate family once. Probing one suffix at a time is O(n^2)
	// queries when many pages share a title (for example a bulk-created tree).
	suffixBase := truncateSlugBase(base, 54)
	rows, err := tx.QueryContext(ctx, `SELECT id, slug FROM page
		WHERE workspace_id = ? AND deleted_at IS NULL AND (slug = ? OR slug LIKE ?);`,
		workspaceID, base, suffixBase+"-%")
	if err != nil {
		return "", err
	}
	used := make(map[string]bool)
	for rows.Next() {
		var id, slug string
		if err := rows.Scan(&id, &slug); err != nil {
			_ = rows.Close()
			return "", err
		}
		if excludePageID != "" && id == excludePageID {
			continue
		}
		used[slug] = true
	}
	if err := rows.Close(); err != nil {
		return "", err
	}
	if err := rows.Err(); err != nil {
		return "", err
	}
	if !used[base] {
		return base, nil
	}
	for i := 2; i < 1000; i++ {
		candidate := fmt.Sprintf("%s-%d", suffixBase, i)
		if !used[candidate] {
			return candidate, nil
		}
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

	if afterPageID != nil {
		if *afterPageID == "" {
			where, args := buildWhere("")
			err := tx.QueryRowContext(ctx, `SELECT order_key FROM page WHERE `+where+` ORDER BY order_key ASC LIMIT 1;`, args...).Scan(&hi)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return "", err
			}
			return keyBetween("", hi), nil
		}
		parentCond := "parent_page_id IS NULL"
		parentArgs := []any{workspaceID, *afterPageID}
		if parentPageID != nil && *parentPageID != "" {
			parentCond = "parent_page_id = ?"
			parentArgs = append(parentArgs, *parentPageID)
		}
		err := tx.QueryRowContext(ctx, `SELECT order_key FROM page WHERE workspace_id = ? AND id = ? AND `+parentCond+` AND deleted_at IS NULL;`, parentArgs...).Scan(&lo)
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
		"owner_member_id", "general_role", "kind", "title", "icon", "cover", "slug", "depth",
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

// ListArchivedPages returns live non-row archived pages in a workspace ordered newest-archived first.
func (s *Store) ListArchivedPages(ctx context.Context, workspaceID string) ([]Page, error) {
	rows, err := s.reader.QueryContext(ctx,
		selectPageColumns+` WHERE workspace_id = ? AND deleted_at IS NULL AND archived_at IS NOT NULL AND kind != 'row' ORDER BY archived_at DESC LIMIT 200;`,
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
	var parentID, collID, ownerID, genRole, icon, cover sql.NullString
	var archived, deleted SQLNullTime
	var rowNum sql.NullInt64
	var restrictedBool, editProtectedBool, protectManagersBool SQLBool
	var createdAt, updatedAt SQLTime

	dest := make([]any, 0, 25+len(extras))
	dest = append(dest,
		&p.ID, &p.WorkspaceID, &parentID, &collID,
		&ownerID, &genRole, &p.Kind, &p.Title, &icon, &cover, &p.Slug, &p.Depth,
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
	if cover.Valid {
		v := cover.String
		p.Cover = &v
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

// DuplicatePageInput configures atomic duplication of a doc or collection page.
type DuplicatePageInput struct {
	WorkspaceID        string
	SourcePageID       string
	ParentPageID       *string
	OwnerMemberID      *string
	Title              string
	Icon               *string
	Cover              *string
	Restricted         bool
	GeneralRole        *string
	CopyACLFromPageIDs []string
	ActorID            string
	Now                time.Time
	CanViewRow         func(Page) bool
}

// DuplicatePage atomically duplicates a page (doc or collection with properties, views,
// visible rows, row values, and blocks) inside a single transaction.
func (s *Store) DuplicatePage(ctx context.Context, in DuplicatePageInput) (Page, error) {
	if in.WorkspaceID == "" || in.SourcePageID == "" || in.ActorID == "" {
		return Page{}, errors.New("workspace_id, source_page_id, and actor_id are required")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var allowedRowIDs map[string]bool
	if in.CanViewRow != nil {
		srcPre, perr := s.GetPageByID(ctx, in.WorkspaceID, in.SourcePageID)
		if perr != nil {
			return Page{}, perr
		}
		if srcPre.DeletedAt != nil {
			return Page{}, ErrNotFound
		}
		if srcPre.Kind == "collection" {
			var preCollID string
			cerr := s.writer.QueryRowContext(ctx, `SELECT id FROM collection WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`,
				in.WorkspaceID, srcPre.ID).Scan(&preCollID)
			if cerr == nil && preCollID != "" {
				rRows, qerr := s.writer.QueryContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND collection_id = ? AND kind = 'row' AND deleted_at IS NULL;`,
					in.WorkspaceID, preCollID)
				if qerr != nil {
					return Page{}, qerr
				}
				allowedRowIDs = make(map[string]bool)
				var preRows []Page
				for rRows.Next() {
					rp, serr := scanPage(rRows)
					if serr != nil {
						_ = rRows.Close()
						return Page{}, serr
					}
					preRows = append(preRows, rp)
				}
				if serr := rRows.Close(); serr != nil {
					return Page{}, serr
				}
				if err := rRows.Err(); err != nil {
					return Page{}, err
				}
				for _, rp := range preRows {
					if in.CanViewRow(rp) {
						allowedRowIDs[rp.ID] = true
					}
				}
			}
		}
	}

	var created Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		src, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, in.WorkspaceID, in.SourcePageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if src.Kind == "row" {
			return fmt.Errorf("%w: row pages cannot be duplicated as standalone pages", ErrInvalidMove)
		}

		depth := 0
		if in.ParentPageID != nil && *in.ParentPageID != "" {
			parent, perr := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, in.WorkspaceID, *in.ParentPageID))
			if errors.Is(perr, sql.ErrNoRows) {
				return fmt.Errorf("%w: parent page not found", ErrNotFound)
			}
			if perr != nil {
				return perr
			}
			depth = parent.Depth + 1
			if depth > MaxPageDepth {
				return ErrMaxDepth
			}
		}

		title := strings.TrimSpace(in.Title)
		if title == "" {
			title = "Untitled (Copy)"
		}
		baseSlug := normalizeSlug(title, "untitled")
		slug, err := uniquePageSlugTx(ctx, tx, in.WorkspaceID, baseSlug, "")
		if err != nil {
			return err
		}
		orderKey, err := nextSiblingPageOrderKeyTx(ctx, tx, in.WorkspaceID, in.ParentPageID, nil, "")
		if err != nil {
			return err
		}

		dupCover := in.Cover
		if dupCover == nil && src.Cover != nil {
			if pc, ok := ParsePageCover(*src.Cover); ok && pc.Kind != "image" {
				cCopy := *src.Cover
				dupCover = &cCopy
			}
		}

		created = Page{
			ID:            ids.New(),
			WorkspaceID:   in.WorkspaceID,
			ParentPageID:  in.ParentPageID,
			OwnerMemberID: in.OwnerMemberID,
			GeneralRole:   in.GeneralRole,
			Kind:          src.Kind,
			Title:         title,
			Icon:          in.Icon,
			Cover:         dupCover,
			Slug:          slug,
			Depth:         depth,
			Restricted:    in.Restricted,
			OrderKey:      orderKey,
			Version:       1,
			ACLEpoch:      1,
			CreatedBy:     in.ActorID,
			UpdatedBy:     in.ActorID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO page (
				id, workspace_id, parent_page_id, collection_id, owner_member_id,
				kind, title, icon, cover, slug, depth, restricted, general_role, order_key, version, acl_epoch,
				created_by, updated_by, created_at, updated_at
			) VALUES (?, ?, ?, NULL, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, 1, ?, ?, ?, ?);`,
			created.ID, created.WorkspaceID, nullStringPtr(created.ParentPageID), nullStringPtr(created.OwnerMemberID),
			created.Kind, created.Title, nullStringPtr(created.Icon), nullStringPtr(created.Cover), created.Slug, created.Depth,
			s.boolParam(created.Restricted), nullStringPtr(created.GeneralRole),
			created.OrderKey, created.CreatedBy, created.UpdatedBy, nowStr, nowStr); err != nil {
			return err
		}

		for _, srcACLPageID := range in.CopyACLFromPageIDs {
			if srcACLPageID == "" {
				continue
			}
			if err := copyPageACLTx(ctx, tx, created.WorkspaceID, srcACLPageID, created.ID, in.ActorID, nowStr); err != nil {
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

		var oldCollID, newCollID string
		var propMap map[string]string
		var viewMap map[string]string
		if src.Kind == "collection" {
			var schemaVer int
			var rowPrefix string
			err := tx.QueryRowContext(ctx, `SELECT id, schema_version, row_id_prefix FROM collection WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`,
				in.WorkspaceID, src.ID).Scan(&oldCollID, &schemaVer, &rowPrefix)
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			if err != nil {
				return err
			}
			newCollID = ids.New()
			if _, err := tx.ExecContext(ctx, `INSERT INTO collection (id, workspace_id, page_id, name, schema_version, row_id_prefix, row_seq, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, 0, ?, ?);`,
				newCollID, in.WorkspaceID, created.ID, created.Title, schemaVer, rowPrefix, nowStr, nowStr); err != nil {
				return err
			}

			propRows, err := tx.QueryContext(ctx, `SELECT id, name, type, config, position FROM property WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL ORDER BY position ASC, id ASC;`,
				in.WorkspaceID, oldCollID)
			if err != nil {
				return err
			}
			type srcProp struct {
				id, name, typ, cfg, pos string
			}
			var props []srcProp
			for propRows.Next() {
				var sp srcProp
				if serr := propRows.Scan(&sp.id, &sp.name, &sp.typ, &sp.cfg, &sp.pos); serr != nil {
					_ = propRows.Close()
					return serr
				}
				props = append(props, sp)
			}
			if serr := propRows.Close(); serr != nil {
				return serr
			}
			if err := propRows.Err(); err != nil {
				return err
			}

			propMap = make(map[string]string, len(props))
			propTypeByOldID := make(map[string]string, len(props))
			for _, sp := range props {
				propMap[sp.id] = ids.New()
				propTypeByOldID[sp.id] = sp.typ
			}
			selfCollMap := map[string]string{oldCollID: newCollID}
			for _, sp := range props {
				npID := propMap[sp.id]
				remappedCfg := remapPropertyConfigJSON(sp.cfg, selfCollMap, propMap)
				if _, err := tx.ExecContext(ctx, `INSERT INTO property (id, workspace_id, collection_id, name, type, config, position, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
					npID, in.WorkspaceID, newCollID, sp.name, sp.typ, remappedCfg, sp.pos, nowStr, nowStr); err != nil {
					return err
				}
			}

			viewRows, err := tx.QueryContext(ctx, selectViewJoinConfig+` WHERE v.workspace_id = ? AND v.collection_id = ? AND v.deleted_at IS NULL ORDER BY v.position ASC, v.id ASC;`,
				in.WorkspaceID, oldCollID)
			if err != nil {
				return err
			}
			var srcViews []View
			for viewRows.Next() {
				sv, serr := scanView(viewRows)
				if serr != nil {
					_ = viewRows.Close()
					return serr
				}
				srcViews = append(srcViews, sv)
			}
			if serr := viewRows.Close(); serr != nil {
				return serr
			}
			if err := viewRows.Err(); err != nil {
				return err
			}

			viewMap = make(map[string]string, len(srcViews))
			for _, sv := range srcViews {
				nvID := ids.New()
				viewMap[sv.ID] = nvID
				if _, err := tx.ExecContext(ctx, `INSERT INTO view (id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
					nvID, in.WorkspaceID, newCollID, sv.Name, sv.Slug, sv.Kind, sv.Position, in.ActorID, nowStr, nowStr); err != nil {
					return err
				}
				var remappedGroup *string
				if sv.GroupByPropertyID != nil {
					if mp, ok := propMap[*sv.GroupByPropertyID]; ok {
						remappedGroup = &mp
					}
				}
				var remappedCover *string
				if sv.CoverPropertyID != nil {
					if mp, ok := propMap[*sv.CoverPropertyID]; ok {
						remappedCover = &mp
					}
				}
				remappedVis := remapJSONIDList(sv.VisiblePropertyIDs, propMap)
				remappedFilters := remapPropertyRefsInJSON(sv.Filters, propMap)
				remappedSorts := remapPropertyRefsInJSON(sv.Sorts, propMap)
				remappedAggs := remapPropertyRefsInJSON(sv.Aggregations, propMap)
				if strings.TrimSpace(remappedAggs) == "" {
					remappedAggs = "{}"
				}
				remappedOpts := remapPropertyRefsInJSON(sv.ViewOptions, propMap)
				if strings.TrimSpace(remappedOpts) == "" {
					remappedOpts = "{}"
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO view_config (view_id, workspace_id, filters, sorts, group_by_property_id, visible_property_ids, cover_property_id, aggregations, view_options, row_height, version, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?);`,
					nvID, in.WorkspaceID, remappedFilters, remappedSorts, nullStringPtr(remappedGroup), remappedVis, nullStringPtr(remappedCover), remappedAggs, remappedOpts, sv.RowHeight, nowStr); err != nil {
					return err
				}
			}

			// Duplicate collection templates.
			tplRows, err := tx.QueryContext(ctx, s.rebind(selectCollectionTemplateCols+` WHERE workspace_id = ? AND collection_id = ? AND deleted_at IS NULL ORDER BY position ASC, id ASC;`),
				in.WorkspaceID, oldCollID)
			if err != nil {
				return err
			}
			var srcTemplates []CollectionTemplate
			for tplRows.Next() {
				ct, serr := scanCollectionTemplate(tplRows)
				if serr != nil {
					_ = tplRows.Close()
					return serr
				}
				srcTemplates = append(srcTemplates, ct)
			}
			if serr := tplRows.Close(); serr != nil {
				return serr
			}
			if err := tplRows.Err(); err != nil {
				return err
			}
			for _, ct := range srcTemplates {
				newDefVals := remapPropertyRefsInJSON(ct.DefaultValues, propMap)
				if strings.TrimSpace(newDefVals) == "" {
					newDefVals = "{}"
				}
				if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO collection_template (
						id, workspace_id, collection_id, name, icon, default_values, blocks_json, is_default, position, created_by, created_at, updated_at
					) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`),
					ids.New(), in.WorkspaceID, newCollID, ct.Name, ct.Icon, newDefVals, ct.BlocksJSON,
					s.boolParam(ct.IsDefault), ct.Position, in.ActorID, nowStr, nowStr); err != nil {
					return err
				}
			}

			// Duplicate live visible collection rows and their cell values + blocks.
			rRows, err := tx.QueryContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND collection_id = ? AND kind = 'row' AND deleted_at IS NULL ORDER BY COALESCE(row_number, 0) ASC, id ASC;`,
				in.WorkspaceID, oldCollID)
			if err != nil {
				return err
			}
			var srcRows []Page
			for rRows.Next() {
				rp, serr := scanPage(rRows)
				if serr != nil {
					_ = rRows.Close()
					return serr
				}
				srcRows = append(srcRows, rp)
			}
			if serr := rRows.Close(); serr != nil {
				return serr
			}
			if err := rRows.Err(); err != nil {
				return err
			}

			rowIDMap := make(map[string]string, len(srcRows))
			for _, sr := range srcRows {
				if allowedRowIDs != nil && !allowedRowIDs[sr.ID] {
					continue
				}
				rowIDMap[sr.ID] = ids.New()
			}

			rowSeq := 0
			for _, sr := range srcRows {
				newRowID, ok := rowIDMap[sr.ID]
				if !ok {
					continue
				}
				rowSeq++
				rowSlugBase := strings.ToLower(fmt.Sprintf("%s-%03d", rowPrefix, rowSeq))
				rowSlug, serr := uniquePageSlugTx(ctx, tx, in.WorkspaceID, rowSlugBase, "")
				if serr != nil {
					return serr
				}
				rowOwner := created.OwnerMemberID
				if sr.OwnerMemberID != nil {
					rowOwner = sr.OwnerMemberID
				}
				if _, err := tx.ExecContext(ctx, `INSERT INTO page (
						id, workspace_id, collection_id, owner_member_id, general_role,
						kind, title, icon, slug, depth, restricted, row_number, order_key, version, acl_epoch,
						created_by, updated_by, created_at, updated_at, edit_protected, protect_managers
					) VALUES (?, ?, ?, ?, ?, 'row', ?, ?, ?, 0, ?, ?, ?, 1, 1, ?, ?, ?, ?, ?, ?);`,
					newRowID, in.WorkspaceID, newCollID, nullStringPtr(rowOwner), nullStringPtr(sr.GeneralRole),
					sr.Title, nullStringPtr(sr.Icon), rowSlug, s.boolParam(sr.Restricted), rowSeq, sr.OrderKey,
					in.ActorID, in.ActorID, nowStr, nowStr, s.boolParam(sr.EditProtected), s.boolParam(sr.ProtectManagers)); err != nil {
					return err
				}
				if err := copyPageACLTx(ctx, tx, in.WorkspaceID, sr.ID, newRowID, in.ActorID, nowStr); err != nil {
					return err
				}
				if !s.isPostgres() {
					if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
						newRowID, in.WorkspaceID, sr.Title); err != nil {
						return err
					}
				} else {
					if _, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A') WHERE id = ?;`, newRowID); err != nil {
						return err
					}
				}
				if err := s.duplicatePageBlocksTx(ctx, tx, in.WorkspaceID, sr.ID, newRowID, sr.Title, in.ActorID, now, "", "", nil); err != nil {
					return err
				}
			}

			// Pass 2: now that all duplicated row pages exist, copy row_values, row_relation, and rebuild FTS.
			for _, sr := range srcRows {
				newRowID, ok := rowIDMap[sr.ID]
				if !ok {
					continue
				}
				rvRows, err := tx.QueryContext(ctx, `SELECT property_id, value, sort_text, sort_num, sort_ts FROM row_values WHERE workspace_id = ? AND row_page_id = ?;`,
					in.WorkspaceID, sr.ID)
				if err != nil {
					return err
				}
				type rvRec struct {
					propID, value string
					st, sts       sql.NullString
					sn            sql.NullFloat64
				}
				var rvs []rvRec
				for rvRows.Next() {
					var r rvRec
					if serr := rvRows.Scan(&r.propID, &r.value, &r.st, &r.sn, &r.sts); serr != nil {
						_ = rvRows.Close()
						return serr
					}
					rvs = append(rvs, r)
				}
				if serr := rvRows.Close(); serr != nil {
					return serr
				}
				if err := rvRows.Err(); err != nil {
					return err
				}
				for _, rv := range rvs {
					mappedPropID, ok := propMap[rv.propID]
					if !ok {
						continue
					}
					valStr := rv.value
					var stPtr, stsPtr *string
					if rv.st.Valid {
						v := rv.st.String
						stPtr = &v
					}
					if rv.sts.Valid {
						v := rv.sts.String
						stsPtr = &v
					}
					var snPtr *float64
					if rv.sn.Valid {
						v := rv.sn.Float64
						snPtr = &v
					}
					if propTypeByOldID[rv.propID] == "relation" {
						remappedVal, remappedIDs := remapRelationCellValueJSON(valStr, rowIDMap, false)
						valStr = remappedVal
						stPtr, err = s.resolveRelationSortTextTx(ctx, tx, in.WorkspaceID, remappedIDs)
						if err != nil {
							return err
						}
					}
					if _, err := tx.ExecContext(ctx, `INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at)
						VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?);`,
						in.WorkspaceID, newRowID, mappedPropID, valStr, nullStringPtr(stPtr), snPtr, nullStringPtr(stsPtr), nowStr); err != nil {
						return err
					}
				}

				rrRows, err := tx.QueryContext(ctx, s.rebind(`
					SELECT property_id, target_row_page_id, position
					FROM row_relation
					WHERE workspace_id = ? AND source_row_page_id = ?
					ORDER BY position ASC, target_row_page_id ASC;`), in.WorkspaceID, sr.ID)
				if err != nil {
					return err
				}
				type rrRec struct {
					propID, targetID string
					pos              int
				}
				var rrs []rrRec
				for rrRows.Next() {
					var r rrRec
					if serr := rrRows.Scan(&r.propID, &r.targetID, &r.pos); serr != nil {
						_ = rrRows.Close()
						return serr
					}
					rrs = append(rrs, r)
				}
				if serr := rrRows.Close(); serr != nil {
					return serr
				}
				if err := rrRows.Err(); err != nil {
					return err
				}
				for _, rr := range rrs {
					mappedPropID, ok := propMap[rr.propID]
					if !ok {
						continue
					}
					targetID := rr.targetID
					if mappedTgt, mok := rowIDMap[targetID]; mok {
						targetID = mappedTgt
					}
					if _, err := tx.ExecContext(ctx, s.rebind(`
						INSERT INTO row_relation (workspace_id, source_row_page_id, property_id, target_row_page_id, position, created_at)
						VALUES (?, ?, ?, ?, ?, ?)
						ON CONFLICT (source_row_page_id, property_id, target_row_page_id) DO NOTHING;`),
						in.WorkspaceID, newRowID, mappedPropID, targetID, rr.pos, nowStr); err != nil {
						return err
					}
				}

				if err := s.RebuildPageFTSBodyTx(ctx, tx, in.WorkspaceID, newRowID); err != nil {
					return err
				}
			}

			if _, err := tx.ExecContext(ctx, `UPDATE collection SET row_seq = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
				rowSeq, nowStr, in.WorkspaceID, newCollID); err != nil {
				return err
			}
		}

		if err := s.duplicatePageBlocksTx(ctx, tx, in.WorkspaceID, src.ID, created.ID, created.Title, in.ActorID, now, oldCollID, newCollID, viewMap); err != nil {
			return err
		}
		if err := s.RebuildPageFTSBodyTx(ctx, tx, in.WorkspaceID, created.ID); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, in.WorkspaceID)
		return err
	})
	return created, err
}

func (s *Store) duplicatePageBlocksTx(
	ctx context.Context,
	tx *sql.Tx,
	workspaceID, srcPageID, dstPageID, dstTitle, actorID string,
	now time.Time,
	oldCollID, newCollID string,
	viewMap map[string]string,
) error {
	srcBlocks, err := s.ListLiveBlocksByPageTx(ctx, tx, srcPageID)
	if err != nil {
		return err
	}
	if len(srcBlocks) == 0 {
		return nil
	}
	if _, err := s.BumpPageVersionTx(ctx, tx, workspaceID, dstPageID, actorID, nil, now); err != nil {
		return err
	}
	batchID := ids.New()
	idMap := make(map[string]string, len(srcBlocks))
	for _, b := range srcBlocks {
		idMap[b.ID] = ids.New()
	}
	for _, b := range srcBlocks {
		var newParent *string
		if b.ParentBlockID != nil {
			if mapped, ok := idMap[*b.ParentBlockID]; ok {
				v := mapped
				newParent = &v
			}
		}
		props := b.Props
		if b.Type == "database" && oldCollID != "" && newCollID != "" {
			props = rewriteDatabaseBlockProps(props, oldCollID, newCollID, viewMap)
		}
		nb := Block{
			ID:            idMap[b.ID],
			WorkspaceID:   workspaceID,
			PageID:        dstPageID,
			ParentBlockID: newParent,
			Depth:         b.Depth,
			OrderKey:      b.OrderKey,
			Type:          b.Type,
			Props:         props,
			PlainText:     b.PlainText,
			Version:       1,
			CreatedBy:     actorID,
			UpdatedBy:     actorID,
			CreatedAt:     now,
			UpdatedAt:     now,
		}
		inserted, err := s.InsertBlockTx(ctx, tx, nb)
		if err != nil {
			return err
		}
		if _, err := s.AppendBlockRevisionTx(ctx, tx, BlockRevision{
			WorkspaceID:  workspaceID,
			PageID:       dstPageID,
			BlockID:      inserted.ID,
			PageVersion:  2,
			BlockVersion: 1,
			Op:           "insert",
			OpID:         ids.New(),
			BatchID:      batchID,
			ActorID:      actorID,
			CreatedAt:    now,
		}); err != nil {
			return err
		}
		if err := s.UpsertBlockFTSTx(ctx, tx, workspaceID, dstPageID, inserted.ID, dstTitle, inserted.PlainText); err != nil {
			return err
		}
	}
	return nil
}

func remapJSONIDList(raw string, idMap map[string]string) string {
	if strings.TrimSpace(raw) == "" || len(idMap) == 0 {
		return raw
	}
	var items []string
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return raw
	}
	out := make([]string, 0, len(items))
	for _, it := range items {
		if m, ok := idMap[it]; ok {
			out = append(out, m)
		} else {
			out = append(out, it)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(b)
}

func remapPropertyConfigJSON(raw string, collMap, propMap map[string]string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || (len(collMap) == 0 && len(propMap) == 0) {
		return raw
	}
	var val any
	if err := json.Unmarshal([]byte(trimmed), &val); err != nil {
		return raw
	}
	changed := false
	var walk func(k string, v any) any
	walk = func(k string, v any) any {
		switch node := v.(type) {
		case map[string]any:
			for mk, mv := range node {
				node[mk] = walk(mk, mv)
			}
			return node
		case []any:
			for i, item := range node {
				node[i] = walk("", item)
			}
			return node
		case string:
			switch k {
			case "target_collection_id", "collection_id":
				if m, ok := collMap[node]; ok && m != "" && m != node {
					changed = true
					return m
				}
			case "synced_property_id", "relation_property_id", "target_property_id", "rollup_property_id", "property_id":
				if m, ok := propMap[node]; ok && m != "" && m != node {
					changed = true
					return m
				}
			}
			return node
		default:
			return v
		}
	}
	out := walk("", val)
	if !changed {
		return raw
	}
	b, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(b)
}

func remapPropertyRefsInJSON(raw string, propMap map[string]string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(propMap) == 0 {
		return raw
	}
	var val any
	if err := json.Unmarshal([]byte(trimmed), &val); err != nil {
		return raw
	}
	changed := false
	var walk func(k string, v any) any
	walk = func(k string, v any) any {
		switch node := v.(type) {
		case map[string]any:
			remapped := make(map[string]any, len(node))
			for mk, mv := range node {
				newKey := mk
				if mappedKey, ok := propMap[mk]; ok && mappedKey != "" && mappedKey != mk {
					newKey = mappedKey
					changed = true
				}
				remapped[newKey] = walk(mk, mv)
			}
			return remapped
		case []any:
			isPropIDList := k == "visible_property_ids" || k == "property_ids"
			for i, item := range node {
				if isPropIDList {
					if s, ok := item.(string); ok {
						if mapped, found := propMap[s]; found && mapped != "" && mapped != s {
							node[i] = mapped
							changed = true
							continue
						}
					}
				}
				node[i] = walk("", item)
			}
			return node
		case string:
			if k == "property_id" || strings.HasSuffix(k, "_property_id") {
				if mapped, found := propMap[node]; found && mapped != "" && mapped != node {
					changed = true
					return mapped
				}
			}
			return node
		default:
			return v
		}
	}
	out := walk("", val)
	if !changed {
		return raw
	}
	b, err := json.Marshal(out)
	if err != nil {
		return raw
	}
	return string(b)
}

func remapRelationCellValueJSON(raw string, pageMap map[string]string, dropUnmapped bool) (string, []string) {
	idsList := parseRelationTargetIDs(raw)
	if len(idsList) == 0 {
		return "[]", nil
	}
	seen := make(map[string]bool, len(idsList))
	out := make([]string, 0, len(idsList))
	for _, id := range idsList {
		mapped := id
		if m, ok := pageMap[id]; ok && m != "" {
			mapped = m
		} else if dropUnmapped {
			continue
		}
		if !seen[mapped] {
			seen[mapped] = true
			out = append(out, mapped)
		}
	}
	b, err := json.Marshal(out)
	if err != nil {
		return "[]", out
	}
	return string(b), out
}

func remapFilesCellValueJSON(raw string, fileIDMap map[string]string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || len(fileIDMap) == 0 {
		return raw
	}
	var items []map[string]any
	if err := json.Unmarshal([]byte(trimmed), &items); err != nil {
		return raw
	}
	changed := false
	for i := range items {
		if fid, ok := items[i]["file_id"].(string); ok && fid != "" {
			if mapped, exists := fileIDMap[fid]; exists && mapped != "" && mapped != fid {
				items[i]["file_id"] = mapped
				changed = true
			}
		}
	}
	if !changed {
		return raw
	}
	b, err := json.Marshal(items)
	if err != nil {
		return raw
	}
	return string(b)
}

func rewriteDatabaseBlockProps(rawProps, oldCollID, newCollID string, viewMap map[string]string) string {
	var m map[string]any
	if err := json.Unmarshal([]byte(rawProps), &m); err != nil {
		return rawProps
	}
	cid, _ := m["collection_id"].(string)
	if cid != oldCollID {
		return rawProps
	}
	m["collection_id"] = newCollID
	if vid, ok := m["view_id"].(string); ok && vid != "" {
		if nv, found := viewMap[vid]; found {
			m["view_id"] = nv
		}
	}
	b, err := json.Marshal(m)
	if err != nil {
		return rawProps
	}
	return string(b)
}

// GetCollectionETagState returns a durable DB-backed fingerprint covering collection schema,
// views, row pages, and row_values so ETags invalidate cleanly across restarts and replicas.
func (s *Store) GetCollectionETagState(ctx context.Context, workspaceID, collectionID string) (string, error) {
	if workspaceID == "" || collectionID == "" {
		return "", nil
	}
	var schemaVer, rowSeq int
	var collUpdated SQLTime
	var collDeleted SQLNullTime
	err := s.writer.QueryRowContext(ctx, `SELECT schema_version, row_seq, updated_at, deleted_at FROM collection WHERE workspace_id = ? AND id = ?;`,
		workspaceID, collectionID).Scan(&schemaVer, &rowSeq, &collUpdated, &collDeleted)
	if errors.Is(err, sql.ErrNoRows) {
		return "missing", nil
	}
	if err != nil {
		return "", err
	}

	var propCount int
	var propMaxUpd, propMaxDel SQLNullTime
	if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*), MAX(updated_at), MAX(deleted_at) FROM property WHERE workspace_id = ? AND collection_id = ?;`,
		workspaceID, collectionID).Scan(&propCount, &propMaxUpd, &propMaxDel); err != nil {
		return "", err
	}

	var viewCount, viewCfgVerSum int
	var viewMaxUpd, vcMaxUpd SQLNullTime
	if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(vc.version), 0), MAX(v.updated_at), MAX(vc.updated_at)
		FROM view v LEFT JOIN view_config vc ON vc.view_id = v.id
		WHERE v.workspace_id = ? AND v.collection_id = ? AND v.deleted_at IS NULL;`,
		workspaceID, collectionID).Scan(&viewCount, &viewCfgVerSum, &viewMaxUpd, &vcMaxUpd); err != nil {
		return "", err
	}

	var rowCount, rowVerSum, rowEpochSum int
	var rowMaxUpd, rowMaxDel SQLNullTime
	if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(version), 0), COALESCE(SUM(acl_epoch), 0), MAX(updated_at), MAX(deleted_at)
		FROM page WHERE workspace_id = ? AND collection_id = ? AND kind = 'row';`,
		workspaceID, collectionID).Scan(&rowCount, &rowVerSum, &rowEpochSum, &rowMaxUpd, &rowMaxDel); err != nil {
		return "", err
	}

	var cellCount, cellVerSum int
	var cellMaxUpd SQLNullTime
	if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*), COALESCE(SUM(rv.version), 0), MAX(rv.updated_at)
		FROM row_values rv
		JOIN page p ON p.id = rv.row_page_id AND p.workspace_id = rv.workspace_id
		WHERE rv.workspace_id = ? AND p.collection_id = ?;`,
		workspaceID, collectionID).Scan(&cellCount, &cellVerSum, &cellMaxUpd); err != nil {
		return "", err
	}

	var tplCount int
	var tplMaxUpd, tplMaxDel SQLNullTime
	if err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*), MAX(updated_at), MAX(deleted_at)
		FROM collection_template WHERE workspace_id = ? AND collection_id = ?;`,
		workspaceID, collectionID).Scan(&tplCount, &tplMaxUpd, &tplMaxDel); err != nil {
		return "", err
	}

	ns := func(t SQLNullTime) int64 {
		if !t.Valid {
			return 0
		}
		return t.Time.UTC().UnixNano()
	}
	return fmt.Sprintf("c=%d:%d:%d:%d|p=%d:%d:%d|v=%d:%d:%d:%d|r=%d:%d:%d:%d:%d|rv=%d:%d:%d|t=%d:%d:%d",
		schemaVer, rowSeq, collUpdated.Time().UTC().UnixNano(), ns(collDeleted),
		propCount, ns(propMaxUpd), ns(propMaxDel),
		viewCount, viewCfgVerSum, ns(viewMaxUpd), ns(vcMaxUpd),
		rowCount, rowVerSum, rowEpochSum, ns(rowMaxUpd), ns(rowMaxDel),
		cellCount, cellVerSum, ns(cellMaxUpd),
		tplCount, ns(tplMaxUpd), ns(tplMaxDel),
	), nil
}

// ListSharedWorkspacePeers lists active users who share at least one live 'shared' workspace with userID.
func (s *Store) ListSharedWorkspacePeers(ctx context.Context, userID string, limit int) ([]User, error) {
	if limit <= 0 || limit > 200 {
		limit = 200
	}
	rows, err := s.writer.QueryContext(ctx, `SELECT `+userColumnsU+`
		FROM app_user u
		WHERE u.deactivated_at IS NULL
		  AND u.id IN (
			SELECT m2.user_id
			FROM membership m1
			JOIN workspace w ON w.id = m1.workspace_id
			JOIN membership m2 ON m2.workspace_id = m1.workspace_id
			WHERE m1.user_id = ? AND w.kind = 'shared' AND w.deleted_at IS NULL
		  )
		ORDER BY lower(u.display_name) ASC, lower(u.email) ASC
		LIMIT ?;`, userID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []User
	for rows.Next() {
		u, err := scanUser(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, u)
	}
	return out, rows.Err()
}

func rewriteMovedBlockLinksTx(
	ctx context.Context,
	tx *sql.Tx,
	srcWorkspaceID, srcSlug, dstSlug string,
	pageSet map[string]struct{},
	pagePH string,
	pageArgs []any,
	nowStr string,
) error {
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	rows, err := tx.QueryContext(ctx, `SELECT id, props FROM block WHERE workspace_id = ? AND page_id IN (`+pagePH+`) AND deleted_at IS NULL;`,
		append([]any{srcWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	type blkUpdate struct {
		id    string
		props string
	}
	maps := PropsRewriteMaps{
		SrcWorkspaceSlug: srcSlug,
		DstWorkspaceSlug: dstSlug,
		MovedPageSet:     pageSet,
	}
	var updates []blkUpdate
	for rows.Next() {
		var id, props string
		if serr := rows.Scan(&id, &props); serr != nil {
			_ = rows.Close()
			return serr
		}
		if rw, changed := RewritePropsLinksAndIDs(props, maps); changed {
			updates = append(updates, blkUpdate{id: id, props: rw})
		}
	}
	if serr := rows.Close(); serr != nil {
		return serr
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, u := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE block SET props = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			u.props, nowStr, srcWorkspaceID, u.id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) migrateMovedShareLinksTx(
	ctx context.Context,
	tx *sql.Tx,
	srcWorkspaceID, dstWorkspaceID, dstRole, updatedBy string,
	pagePH string,
	pageArgs []any,
	nowUTC time.Time,
) error {
	type movedShareRow struct {
		id        string
		pageID    *string
		kind      string
		slug      string
		createdBy string
		revoked   bool
	}
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	slRows, err := tx.QueryContext(ctx, `
		SELECT id, page_id, kind, slug, created_by, CASE WHEN revoked_at IS NOT NULL THEN 1 ELSE 0 END
		FROM share_link
		WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`,
		append([]any{srcWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	var movedShareSlugs []movedShareRow
	for slRows.Next() {
		var row movedShareRow
		var pid sql.NullString
		var revInt int
		if serr := slRows.Scan(&row.id, &pid, &row.kind, &row.slug, &row.createdBy, &revInt); serr != nil {
			_ = slRows.Close()
			return serr
		}
		if pid.Valid && pid.String != "" {
			v := pid.String
			row.pageID = &v
		}
		row.revoked = revInt == 1
		movedShareSlugs = append(movedShareSlugs, row)
	}
	if serr := slRows.Close(); serr != nil {
		return serr
	}
	if err := slRows.Err(); err != nil {
		return err
	}
	if len(movedShareSlugs) == 0 {
		return nil
	}

	var moverTier string
	var moverDeactivated SQLNullTime
	_ = tx.QueryRowContext(ctx, `SELECT oidc_tier, deactivated_at FROM app_user WHERE id = ?;`, updatedBy).Scan(&moverTier, &moverDeactivated)
	moverCanOwn := !moverDeactivated.Valid && dstRole != "guest" && moverTier != "metis_guest"

	nowStr := formatTime(nowUTC)
	expStr := formatTime(nowUTC.Add(slugAliasDuration))

	for _, ms := range movedShareSlugs {
		origSlug := ms.slug
		finalSlug := ms.slug

		// Resolve creator membership attenuation when an active destination member moves a published/shared page
		// whose original link creator is active but not a member of dstWorkspaceID.
		if !ms.revoked && ms.pageID != nil && moverCanOwn && ms.createdBy != updatedBy {
			var cDeactivated SQLNullTime
			cErr := tx.QueryRowContext(ctx, `SELECT deactivated_at FROM app_user WHERE id = ?;`, ms.createdBy).Scan(&cDeactivated)
			if cErr == nil && !cDeactivated.Valid {
				var dstCreatorMem string
				mErr := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, dstWorkspaceID, ms.createdBy).Scan(&dstCreatorMem)
				if errors.Is(mErr, sql.ErrNoRows) {
					if _, uerr := tx.ExecContext(ctx, `UPDATE share_link SET created_by = ? WHERE workspace_id = ? AND id = ?;`,
						updatedBy, srcWorkspaceID, ms.id); uerr != nil {
						return uerr
					}
				} else if mErr != nil {
					return mErr
				}
			}
		}

		// Disambiguate colliding share_link slugs in dstWorkspaceID deterministically.
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM share_link WHERE workspace_id = ? AND slug = ?;`, dstWorkspaceID, ms.slug).Scan(&exists)
		if err == nil {
			candidate := ""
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
			if candidate == "" {
				candidate = fmt.Sprintf("%s-%s", truncateSlugBase(ms.slug, 44), ids.New()[:8])
			}
			finalSlug = candidate
			if _, uerr := tx.ExecContext(ctx, `UPDATE share_link SET slug = ? WHERE workspace_id = ? AND id = ?;`, finalSlug, srcWorkspaceID, ms.id); uerr != nil {
				return uerr
			}
		} else if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// Record forwarding alias so already-distributed /pub/{oldWS}/{origSlug} URLs keep resolving.
		if ms.kind == "publish" && !ms.revoked && ms.pageID != nil && origSlug != "" {
			if _, aerr := tx.ExecContext(ctx, `
				INSERT INTO publish_slug_alias (id, old_workspace_id, old_slug, share_link_id, created_at, expires_at)
				VALUES (?, ?, ?, ?, ?, ?)
				ON CONFLICT (old_workspace_id, old_slug) DO UPDATE SET
					share_link_id = excluded.share_link_id,
					expires_at = excluded.expires_at;`,
				ids.New(), srcWorkspaceID, origSlug, ms.id, nowStr, expStr); aerr != nil {
				return aerr
			}
			// Remove any stale reverse alias on (dstWorkspaceID, finalSlug) to prevent redirect loops.
			if _, derr := tx.ExecContext(ctx, `DELETE FROM publish_slug_alias WHERE old_workspace_id = ? AND old_slug = ?;`,
				dstWorkspaceID, finalSlug); derr != nil {
				return derr
			}
		}
	}
	return nil
}

func pruneUnauthorizedMovedWatchesTx(
	ctx context.Context,
	tx *sql.Tx,
	dstWorkspaceID, dstKind string,
	pageIDs, collIDs []string,
) error {
	if len(pageIDs) == 0 {
		return nil
	}
	pagePH, pageArgs := inClauseArgs(pageIDs)
	type watchPair struct {
		pageID string
		userID string
	}
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	wRows, err := tx.QueryContext(ctx, `SELECT page_id, user_id FROM page_watch WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`,
		append([]any{dstWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	var watches []watchPair
	watcherUsers := make(map[string]struct{})
	for wRows.Next() {
		var wp watchPair
		if serr := wRows.Scan(&wp.pageID, &wp.userID); serr != nil {
			_ = wRows.Close()
			return serr
		}
		watches = append(watches, wp)
		watcherUsers[wp.userID] = struct{}{}
	}
	if serr := wRows.Close(); serr != nil {
		return serr
	}
	if err := wRows.Err(); err != nil {
		return err
	}
	if len(watches) == 0 {
		return nil
	}

	type watcherMember struct {
		memID           string
		role            string
		isGuest         bool
		isInstanceAdmin bool
		deactivated     bool
	}
	userIDs := sortedKeys(watcherUsers)
	userPH, userArgs := inClauseArgs(userIDs)
	membersByUser := make(map[string]watcherMember, len(userIDs))
	// #nosec G202 -- userPH only expands fixed "?,?" placeholders for parameterized IDs
	mRows, err := tx.QueryContext(ctx, `
		SELECT m.user_id, m.id, m.role, u.oidc_issuer, u.oidc_tier, u.is_instance_admin, u.deactivated_at
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.user_id IN (`+userPH+`);`,
		append([]any{dstWorkspaceID}, userArgs...)...)
	if err != nil {
		return err
	}
	for mRows.Next() {
		var uid, mid, role, oidcTier string
		var oidcIssuer sql.NullString
		var isInstAdmin SQLBool
		var deactivated SQLNullTime
		if serr := mRows.Scan(&uid, &mid, &role, &oidcIssuer, &oidcTier, &isInstAdmin, &deactivated); serr != nil {
			_ = mRows.Close()
			return serr
		}
		isInst := oidcIssuer.Valid && oidcIssuer.String != "" && oidcTier == "metis_admin" && bool(isInstAdmin)
		membersByUser[uid] = watcherMember{
			memID:           mid,
			role:            role,
			isGuest:         !isInst && (role == "guest" || oidcTier == "metis_guest"),
			isInstanceAdmin: isInst,
			deactivated:     deactivated.Valid,
		}
	}
	if serr := mRows.Close(); serr != nil {
		return serr
	}
	if err := mRows.Err(); err != nil {
		return err
	}

	type movedPageInfo struct {
		id            string
		parentPageID  string
		collectionID  string
		ownerMemberID string
		restricted    bool
	}
	pagesByID := make(map[string]movedPageInfo, len(pageIDs))
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	pRows, err := tx.QueryContext(ctx, `SELECT id, parent_page_id, collection_id, owner_member_id, restricted FROM page WHERE workspace_id = ? AND id IN (`+pagePH+`);`,
		append([]any{dstWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	for pRows.Next() {
		var info movedPageInfo
		var parentID, collID, ownerID sql.NullString
		var restr SQLBool
		if serr := pRows.Scan(&info.id, &parentID, &collID, &ownerID, &restr); serr != nil {
			_ = pRows.Close()
			return serr
		}
		if parentID.Valid {
			info.parentPageID = parentID.String
		}
		if collID.Valid {
			info.collectionID = collID.String
		}
		if ownerID.Valid {
			info.ownerMemberID = ownerID.String
		}
		info.restricted = bool(restr)
		pagesByID[info.id] = info
	}
	if serr := pRows.Close(); serr != nil {
		return serr
	}
	if err := pRows.Err(); err != nil {
		return err
	}

	collHostByID := make(map[string]string, len(collIDs))
	if len(collIDs) > 0 {
		collPH, collArgs := inClauseArgs(collIDs)
		// #nosec G202 -- collPH only expands fixed "?,?" placeholders for parameterized IDs
		cRows, err := tx.QueryContext(ctx, `SELECT id, page_id FROM collection WHERE workspace_id = ? AND id IN (`+collPH+`);`,
			append([]any{dstWorkspaceID}, collArgs...)...)
		if err != nil {
			return err
		}
		for cRows.Next() {
			var cid, pid string
			if serr := cRows.Scan(&cid, &pid); serr != nil {
				_ = cRows.Close()
				return serr
			}
			collHostByID[cid] = pid
		}
		if serr := cRows.Close(); serr != nil {
			return serr
		}
		if err := cRows.Err(); err != nil {
			return err
		}
	}

	aclByPageUser := make(map[string]string) // pageID + ":" + userID -> role
	// #nosec G202 -- pagePH only expands fixed "?,?" placeholders for parameterized IDs
	aRows, err := tx.QueryContext(ctx, `SELECT page_id, user_id, role FROM page_acl WHERE workspace_id = ? AND page_id IN (`+pagePH+`);`,
		append([]any{dstWorkspaceID}, pageArgs...)...)
	if err != nil {
		return err
	}
	for aRows.Next() {
		var pid, uid, role string
		if serr := aRows.Scan(&pid, &uid, &role); serr != nil {
			_ = aRows.Close()
			return serr
		}
		aclByPageUser[pid+":"+uid] = role
	}
	if serr := aRows.Close(); serr != nil {
		return serr
	}
	if err := aRows.Err(); err != nil {
		return err
	}

	canViewMoved := func(pageID, userID string) bool {
		wm, ok := membersByUser[userID]
		if !ok || wm.deactivated {
			return false
		}
		if wm.isInstanceAdmin || wm.role == "owner" || wm.role == "admin" {
			return true
		}
		pg, ok := pagesByID[pageID]
		if !ok {
			return false
		}
		var hostPage *movedPageInfo
		if pg.collectionID != "" {
			if hostID, hok := collHostByID[pg.collectionID]; hok {
				if hp, pok := pagesByID[hostID]; pok {
					hostPage = &hp
				}
			}
		}
		if dstKind != "shared" && wm.isGuest {
			return false
		}
		directRole := aclByPageUser[pg.id+":"+userID]
		if directRole == "none" {
			return false
		}
		var collRole string
		if hostPage != nil {
			collRole = aclByPageUser[hostPage.id+":"+userID]
			if directRole == "" && collRole == "none" {
				return false
			}
		}

		isOwnPrivate := (pg.ownerMemberID != "" && pg.ownerMemberID == wm.memID) ||
			(hostPage != nil && hostPage.ownerMemberID != "" && hostPage.ownerMemberID == wm.memID)
		isWorkspacePage := pg.ownerMemberID == "" && (hostPage == nil || hostPage.ownerMemberID == "")
		if !isOwnPrivate && !isWorkspacePage && directRole == "" && collRole == "" {
			return false
		}

		// Verify restriction across page, its ancestors in the moved subtree, and collection host chain.
		visited := make(map[string]bool)
		checkChain := func(start movedPageInfo) bool {
			cur := start
			for i := 0; i < 12; i++ {
				if visited[cur.id] {
					break
				}
				visited[cur.id] = true
				if cur.restricted {
					r := aclByPageUser[cur.id+":"+userID]
					if r == "none" {
						return false
					}
					if r == "" && cur.ownerMemberID != wm.memID {
						return false
					}
				}
				if cur.parentPageID == "" {
					break
				}
				parent, pok := pagesByID[cur.parentPageID]
				if !pok {
					break
				}
				cur = parent
			}
			return true
		}
		if !checkChain(pg) {
			return false
		}
		if hostPage != nil && !checkChain(*hostPage) {
			return false
		}
		return true
	}

	for _, wp := range watches {
		if !canViewMoved(wp.pageID, wp.userID) {
			if _, err := tx.ExecContext(ctx, `DELETE FROM page_watch WHERE workspace_id = ? AND page_id = ? AND user_id = ?;`,
				dstWorkspaceID, wp.pageID, wp.userID); err != nil {
				return err
			}
		}
	}
	return nil
}

// PublishSlugAliasResolution holds a cross-workspace /pub/{oldWS}/{oldSlug} forwarding target.
type PublishSlugAliasResolution struct {
	Link             ShareLink
	Page             Page
	NewWorkspaceSlug string
}

// GetPublishedPageAliasByWorkspaceAndSlug resolves an active publish_slug_alias created when
// a published page moved out of oldWorkspaceSlug into another workspace.
func (s *Store) GetPublishedPageAliasByWorkspaceAndSlug(ctx context.Context, oldWorkspaceSlug, oldSlug string, now time.Time) (PublishSlugAliasResolution, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	sl, err := scanShareLink(s.reader.QueryRowContext(ctx, selectShareLinkColsJoined+`
		JOIN publish_slug_alias psa ON psa.share_link_id = sl.id
		JOIN workspace w_old ON w_old.id = psa.old_workspace_id
		JOIN workspace w_new ON w_new.id = sl.workspace_id
		WHERE w_old.slug = ? AND w_old.deleted_at IS NULL
			AND psa.old_slug = ? AND psa.expires_at > ?
			AND sl.kind = 'publish' AND sl.revoked_at IS NULL
			AND (sl.expires_at IS NULL OR sl.expires_at > ?)
			AND w_new.deleted_at IS NULL
		LIMIT 1;`, oldWorkspaceSlug, oldSlug, nowStr, nowStr))
	if errors.Is(err, sql.ErrNoRows) {
		return PublishSlugAliasResolution{}, ErrNotFound
	}
	if err != nil {
		return PublishSlugAliasResolution{}, err
	}
	if sl.PageID == nil {
		return PublishSlugAliasResolution{}, ErrNotFound
	}
	pg, err := s.GetPageByID(ctx, sl.WorkspaceID, *sl.PageID)
	if err != nil || pg.DeletedAt != nil {
		return PublishSlugAliasResolution{}, ErrNotFound
	}
	ws, err := s.GetWorkspaceByID(ctx, sl.WorkspaceID)
	if err != nil || ws.DeletedAt != nil {
		return PublishSlugAliasResolution{}, ErrNotFound
	}
	return PublishSlugAliasResolution{
		Link:             sl,
		Page:             pg,
		NewWorkspaceSlug: ws.Slug,
	}, nil
}

// SetPageArchived sets or clears archived_at on a live page and updates FTS/tree_version accordingly.
func (s *Store) SetPageArchived(ctx context.Context, workspaceID, pageID string, archived bool, updatedBy string, now time.Time) (Page, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now.UTC())
	var out Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var archVal any
		if archived {
			archVal = nowStr
		}
		res, err := tx.ExecContext(ctx, `UPDATE page SET archived_at = ?, updated_by = ?, updated_at = ?, version = version + 1 WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
			archVal, updatedBy, nowStr, workspaceID, pageID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		if !s.isPostgres() {
			if archived {
				if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE workspace_id = ? AND page_id = ?;`, workspaceID, pageID); err != nil {
					return err
				}
			} else {
				if err := s.RebuildPageFTSBodyTx(ctx, tx, workspaceID, pageID); err != nil {
					return err
				}
			}
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}
		out, err = scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID))
		return err
	})
	return out, err
}
