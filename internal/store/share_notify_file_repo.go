package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

type PageACL struct {
	ID              string    `json:"id"`
	WorkspaceID     string    `json:"workspace_id"`
	PageID          string    `json:"page_id"`
	UserID          string    `json:"user_id"`
	Role            string    `json:"role"`
	CreatedBy       *string   `json:"created_by,omitempty"`
	UserEmail       string    `json:"email"`
	UserDisplayName string    `json:"display_name"`
	UserAvatarColor string    `json:"avatar_color"`
	CreatedAt       time.Time `json:"created_at"`
	UpdatedAt       time.Time `json:"updated_at"`
}

type ShareLink struct {
	ID              string
	WorkspaceID     string
	PageID          *string
	Kind            string // page, publish
	Slug            string
	TokenHash       *string
	Role            string // view, comment
	PasswordHash    *string
	AllowIndex      bool
	IncludeSubpages bool `json:"include_subpages"`
	CustomSlug      bool `json:"custom_slug"`
	AllowDuplicate  bool `json:"allow_duplicate"`
	MaxUses         *int
	UseCount        int
	ExpiresAt       *time.Time
	RevokedAt       *time.Time
	CreatedBy       string
	CreatedAt       time.Time
	LastUsedAt      *time.Time
}

type PublishedSitemapEntry struct {
	WorkspaceID   string
	WorkspaceSlug string
	PageID        string
	PageTitle     string
	PageUpdatedAt time.Time
	ShareLink     ShareLink
}

type CreateShareLinkInput struct {
	WorkspaceID     string
	PageID          *string
	Kind            string
	Slug            string
	TokenHash       *string
	Role            string
	PasswordHash    *string
	AllowIndex      bool
	IncludeSubpages bool
	CustomSlug      bool
	AllowDuplicate  bool
	MaxUses         *int
	ExpiresAt       *time.Time
	CreatedBy       string
	Now             time.Time
}

type UpdatePublishedShareLinkOptionsInput struct {
	AllowIndex      *bool
	IncludeSubpages *bool
	CustomSlug      *bool
	AllowDuplicate  *bool
	Slug            *string
	Now             time.Time
}

type WorkspaceInvite struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	Email         string     `json:"email"`
	WorkspaceRole string     `json:"workspace_role"`
	PageID        *string    `json:"page_id,omitempty"`
	PageRole      *string    `json:"page_role,omitempty"`
	TokenHash     string     `json:"-"`
	InvitedBy     string     `json:"invited_by"`
	ExpiresAt     time.Time  `json:"expires_at"`
	AcceptedAt    *time.Time `json:"accepted_at,omitempty"`
	RevokedAt     *time.Time `json:"revoked_at,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
}

type CreateWorkspaceInviteInput struct {
	WorkspaceID   string
	Email         string
	WorkspaceRole string
	PageID        *string
	PageRole      *string
	TokenHash     string
	InvitedBy     string
	ExpiresAt     time.Time
	Now           time.Time
}

type AccessRequest struct {
	ID          string
	WorkspaceID string
	PageID      string
	RequesterID string
	DesiredRole string
	Status      string
	DecidedBy   *string
	DecidedAt   *time.Time
	CreatedAt   time.Time
}

type Notification struct {
	ID              string
	WorkspaceID     string
	UserID          string
	Type            string
	ActorID         *string
	PageID          *string
	ThreadID        *string
	CommentID       *string
	AccessRequestID *string
	IsMention       bool
	Payload         string
	ReadAt          *time.Time
	CreatedAt       time.Time
	ExpiresAt       *time.Time
}

type NotificationPageResult struct {
	Items       []Notification
	UnreadCount int
	HasMore     bool
	NextCursor  string
}

type FileRecord struct {
	ID          string
	WorkspaceID string
	PageID      *string
	BlockID     *string
	UploaderID  string
	Name        string
	MIME        string
	SizeBytes   int64
	SHA256      string
	StorageKey  string
	Width       *int
	Height      *int
	Status      string
	CreatedAt   time.Time
	DeletedAt   *time.Time
}

// --- ACL & Epoch ---

func (s *Store) BumpACLEpochTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID string, now time.Time) (int, int, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	var wsEpoch, pageEpoch int

	if err := tx.QueryRowContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ? RETURNING acl_epoch;`,
		nowStr, workspaceID).Scan(&wsEpoch); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return 0, 0, ErrNotFound
		}
		return 0, 0, err
	}
	if pageID != "" {
		if err := tx.QueryRowContext(ctx, `UPDATE page SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE workspace_id = ? AND id = ? RETURNING acl_epoch;`,
			nowStr, workspaceID, pageID).Scan(&pageEpoch); err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, 0, err
		}
	}
	return wsEpoch, pageEpoch, nil
}

func (s *Store) UpsertPageACL(ctx context.Context, workspaceID, pageID, userID, role, actorID string, now time.Time) (PageACL, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out PageACL
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		out, err = upsertPageACLTx(ctx, tx, workspaceID, pageID, userID, role, actorID, now)
		if err != nil {
			return err
		}
		_, _, err = s.BumpACLEpochTx(ctx, tx, workspaceID, pageID, now)
		return err
	})
	return out, err
}

func upsertPageACLTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, userID, role, actorID string, now time.Time) (PageACL, error) {
	nowStr := formatTime(now)
	var existingID string
	err := tx.QueryRowContext(ctx, `SELECT id FROM page_acl WHERE page_id = ? AND user_id = ?;`, pageID, userID).Scan(&existingID)
	if errors.Is(err, sql.ErrNoRows) {
		id := ids.New()
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_acl (id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
			id, workspaceID, pageID, userID, role, nullString(actorID), nowStr, nowStr); err != nil {
			return PageACL{}, err
		}
	} else if err != nil {
		return PageACL{}, err
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE page_acl SET role = ?, updated_at = ? WHERE id = ?;`, role, nowStr, existingID); err != nil {
			return PageACL{}, err
		}
	}

	return scanPageACL(tx.QueryRowContext(ctx, `
		SELECT pa.id, pa.workspace_id, pa.page_id, pa.user_id, pa.role, pa.created_by,
			u.email, u.display_name, u.avatar_color, pa.created_at, pa.updated_at
		FROM page_acl pa
		JOIN app_user u ON u.id = pa.user_id
		WHERE pa.page_id = ? AND pa.user_id = ?;`, pageID, userID))
}

func (s *Store) DeletePageACL(ctx context.Context, workspaceID, pageID, grantID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var userID string
		err := tx.QueryRowContext(ctx, `SELECT user_id FROM page_acl WHERE workspace_id = ? AND page_id = ? AND id = ?;`, workspaceID, pageID, grantID).Scan(&userID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM page_acl WHERE workspace_id = ? AND page_id = ? AND id = ?;`, workspaceID, pageID, grantID); err != nil {
			return err
		}
		if _, _, err := s.BumpACLEpochTx(ctx, tx, workspaceID, pageID, now); err != nil {
			return err
		}
		return nil
	})
}

func (s *Store) ListPageACL(ctx context.Context, workspaceID, pageID string) ([]PageACL, error) {
	rows, err := s.writer.QueryContext(ctx, `
		SELECT pa.id, pa.workspace_id, pa.page_id, pa.user_id, pa.role, pa.created_by,
			u.email, u.display_name, u.avatar_color, pa.created_at, pa.updated_at
		FROM page_acl pa
		JOIN app_user u ON u.id = pa.user_id
		WHERE pa.workspace_id = ? AND pa.page_id = ?
		ORDER BY pa.created_at ASC;`, workspaceID, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var grants []PageACL
	for rows.Next() {
		g, err := scanPageACL(rows)
		if err != nil {
			return nil, err
		}
		grants = append(grants, g)
	}
	return grants, rows.Err()
}

func (s *Store) GetUserPageACL(ctx context.Context, workspaceID, pageID, userID string) (PageACL, error) {
	g, err := scanPageACL(s.writer.QueryRowContext(ctx, `
		SELECT pa.id, pa.workspace_id, pa.page_id, pa.user_id, pa.role, pa.created_by,
			u.email, u.display_name, u.avatar_color, pa.created_at, pa.updated_at
		FROM page_acl pa
		JOIN app_user u ON u.id = pa.user_id
		WHERE pa.workspace_id = ? AND pa.page_id = ? AND pa.user_id = ?;`, workspaceID, pageID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return PageACL{}, ErrNotFound
	}
	return g, err
}

// --- Share links & Publish ---

func (s *Store) CreateShareLink(ctx context.Context, in CreateShareLinkInput) (ShareLink, error) {
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	if in.Role == "" {
		in.Role = "view"
	}
	if in.Kind == "" {
		in.Kind = "page"
	}
	slug := normalizeSlug(in.Slug, "share-"+ids.New()[:8])

	var out ShareLink
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(in.Now)
		baseSlug := slug
		for i := 2; i < 1000; i++ {
			var exists int
			err := tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM share_link WHERE workspace_id = ? AND slug = ?;`), in.WorkspaceID, slug).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			slug = fmt.Sprintf("%s-%d", truncateSlugBase(baseSlug, 50), i)
		}

		allowIdx := s.boolParam(in.AllowIndex)
		includeSub := s.boolParam(in.IncludeSubpages)
		customSlug := s.boolParam(in.CustomSlug)
		allowDup := s.boolParam(in.AllowDuplicate)
		var expVal any
		if in.ExpiresAt != nil {
			expVal = formatTime(*in.ExpiresAt)
		}
		var maxUsesVal any
		if in.MaxUses != nil {
			maxUsesVal = *in.MaxUses
		}

		out = ShareLink{
			ID:              ids.New(),
			WorkspaceID:     in.WorkspaceID,
			PageID:          in.PageID,
			Kind:            in.Kind,
			Slug:            slug,
			TokenHash:       in.TokenHash,
			Role:            in.Role,
			PasswordHash:    in.PasswordHash,
			AllowIndex:      in.AllowIndex,
			IncludeSubpages: in.IncludeSubpages,
			CustomSlug:      in.CustomSlug,
			AllowDuplicate:  in.AllowDuplicate,
			MaxUses:         in.MaxUses,
			UseCount:        0,
			ExpiresAt:       in.ExpiresAt,
			CreatedBy:       in.CreatedBy,
			CreatedAt:       in.Now.UTC(),
		}

		if _, err := tx.ExecContext(ctx, s.rebind(`INSERT INTO share_link (
				id, workspace_id, page_id, kind, slug, token_hash, role, password_hash,
				allow_index, include_subpages, custom_slug, allow_duplicate,
				max_uses, use_count, expires_at, created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?);`),
			out.ID, out.WorkspaceID, nullStringPtr(out.PageID), out.Kind, out.Slug,
			nullStringPtr(out.TokenHash), out.Role, nullStringPtr(out.PasswordHash),
			allowIdx, includeSub, customSlug, allowDup,
			maxUsesVal, expVal, out.CreatedBy, nowStr); err != nil {
			return err
		}

		var pageID string
		if out.PageID != nil {
			pageID = *out.PageID
		}
		_, _, err := s.BumpACLEpochTx(ctx, tx, out.WorkspaceID, pageID, in.Now)
		return err
	})
	return out, err
}

func (s *Store) GetShareLinkByTokenHash(ctx context.Context, tokenHash string) (ShareLink, error) {
	sl, err := scanShareLink(s.writer.QueryRowContext(ctx, s.rebind(selectShareLinkCols+` WHERE token_hash = ?;`), tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return ShareLink{}, ErrNotFound
	}
	return sl, err
}

func (s *Store) GetShareLinkByID(ctx context.Context, workspaceID, shareLinkID string) (ShareLink, error) {
	sl, err := scanShareLink(s.writer.QueryRowContext(ctx, s.rebind(selectShareLinkCols+` WHERE workspace_id = ? AND id = ?;`), workspaceID, shareLinkID))
	if errors.Is(err, sql.ErrNoRows) {
		return ShareLink{}, ErrNotFound
	}
	return sl, err
}

func (s *Store) GetPublishedPageByWorkspaceAndSlug(ctx context.Context, workspaceSlug, slug string, now time.Time) (ShareLink, Page, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sl, err := scanShareLink(s.reader.QueryRowContext(ctx, s.rebind(selectShareLinkColsJoined+`
		JOIN workspace w ON w.id = sl.workspace_id
		WHERE w.slug = ? AND w.deleted_at IS NULL
			AND sl.kind = 'publish' AND sl.slug = ? AND sl.revoked_at IS NULL
			AND (sl.expires_at IS NULL OR sl.expires_at > ?);`), workspaceSlug, slug, formatTime(now)))
	if errors.Is(err, sql.ErrNoRows) {
		return ShareLink{}, Page{}, ErrNotFound
	}
	if err != nil {
		return ShareLink{}, Page{}, err
	}
	if sl.PageID == nil {
		return ShareLink{}, Page{}, ErrNotFound
	}
	p, err := s.GetPageByID(ctx, sl.WorkspaceID, *sl.PageID)
	if err != nil || p.DeletedAt != nil {
		return ShareLink{}, Page{}, ErrNotFound
	}
	return sl, p, nil
}

func (s *Store) GetPublishedPageBySlug(ctx context.Context, slug string, now time.Time) (ShareLink, Page, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := s.reader.QueryContext(ctx, s.rebind(selectShareLinkColsJoined+`
		JOIN workspace w ON w.id = sl.workspace_id
		WHERE w.deleted_at IS NULL AND sl.kind = 'publish' AND sl.slug = ? AND sl.revoked_at IS NULL
			AND (sl.expires_at IS NULL OR sl.expires_at > ?)
		LIMIT 2;`), slug, formatTime(now))
	if err != nil {
		return ShareLink{}, Page{}, err
	}
	defer rows.Close()

	var matches []ShareLink
	for rows.Next() {
		sl, serr := scanShareLink(rows)
		if serr != nil {
			return ShareLink{}, Page{}, serr
		}
		matches = append(matches, sl)
	}
	if err := rows.Err(); err != nil {
		return ShareLink{}, Page{}, err
	}
	if len(matches) != 1 {
		return ShareLink{}, Page{}, ErrNotFound
	}
	sl := matches[0]
	if sl.PageID == nil {
		return ShareLink{}, Page{}, ErrNotFound
	}
	p, err := s.GetPageByID(ctx, sl.WorkspaceID, *sl.PageID)
	if err != nil || p.DeletedAt != nil {
		return ShareLink{}, Page{}, ErrNotFound
	}
	return sl, p, nil
}

func (s *Store) ListPageShareLinks(ctx context.Context, workspaceID, pageID string) ([]ShareLink, error) {
	rows, err := s.reader.QueryContext(ctx, s.rebind(selectShareLinkCols+` WHERE workspace_id = ? AND page_id = ? AND revoked_at IS NULL ORDER BY created_at DESC;`), workspaceID, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var links []ShareLink
	for rows.Next() {
		sl, err := scanShareLink(rows)
		if err != nil {
			return nil, err
		}
		links = append(links, sl)
	}
	return links, rows.Err()
}

// ListIndexablePublishedPages returns all active, non-expired, indexable published pages
// across live workspaces ordered deterministically by workspace slug, publish slug, and link ID.
func (s *Store) ListIndexablePublishedPages(ctx context.Context) ([]PublishedSitemapEntry, error) {
	nowStr := formatTime(time.Now().UTC())
	rows, err := s.reader.QueryContext(ctx, s.rebind(`
		SELECT w.id, w.slug, p.id, p.title, p.updated_at, `+shareLinkColsJoined+`
		FROM share_link sl
		JOIN workspace w ON w.id = sl.workspace_id
		JOIN page p ON p.workspace_id = sl.workspace_id AND p.id = sl.page_id
		WHERE sl.kind = 'publish'
			AND sl.allow_index = ?
			AND sl.revoked_at IS NULL
			AND (sl.expires_at IS NULL OR sl.expires_at > ?)
			AND w.deleted_at IS NULL
			AND p.deleted_at IS NULL
		ORDER BY w.slug ASC, sl.slug ASC, sl.id ASC;`),
		s.boolParam(true), nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var entries []PublishedSitemapEntry
	for rows.Next() {
		var entry PublishedSitemapEntry
		var pageUpdatedAt SQLTime
		var slHelper shareLinkScanDest
		dests := append([]any{&entry.WorkspaceID, &entry.WorkspaceSlug, &entry.PageID, &entry.PageTitle, &pageUpdatedAt}, slHelper.ptrs()...)
		if err := rows.Scan(dests...); err != nil {
			return nil, err
		}
		entry.PageUpdatedAt = pageUpdatedAt.Time()
		entry.ShareLink = slHelper.build()
		entries = append(entries, entry)
	}
	return entries, rows.Err()
}

func (s *Store) ReactivatePublishedShareLink(ctx context.Context, workspaceID, pageID string, allowIndex bool, now time.Time) (ShareLink, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	idxParam := s.boolParam(allowIndex)
	var out ShareLink
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		sl, err := scanShareLink(tx.QueryRowContext(ctx, s.rebind(selectShareLinkCols+`
			WHERE workspace_id = ? AND page_id = ? AND kind = 'publish' AND revoked_at IS NOT NULL
			ORDER BY created_at DESC, id DESC LIMIT 1;`), workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE share_link SET revoked_at = NULL, allow_index = ? WHERE id = ?;`), idxParam, sl.ID); err != nil {
			return err
		}
		if _, _, err := s.BumpACLEpochTx(ctx, tx, workspaceID, pageID, now); err != nil {
			return err
		}
		sl.RevokedAt = nil
		sl.AllowIndex = allowIndex
		out = sl
		return nil
	})
	return out, err
}

// UpdatePublishedShareLinkOptions updates publish-specific options and optional custom slug on an active published share link.
func (s *Store) UpdatePublishedShareLinkOptions(ctx context.Context, workspaceID, linkID string, in UpdatePublishedShareLinkOptionsInput) (ShareLink, error) {
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var out ShareLink
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanShareLink(tx.QueryRowContext(ctx, s.rebind(selectShareLinkCols+`
			WHERE workspace_id = ? AND id = ? AND kind = 'publish' AND revoked_at IS NULL;`),
			workspaceID, linkID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if in.Slug != nil {
			nextSlug := normalizeSlug(*in.Slug, "")
			if nextSlug == "" {
				return errors.New("publish slug cannot be empty")
			}
			var taken int
			cerr := tx.QueryRowContext(ctx, s.rebind(`SELECT 1 FROM share_link WHERE workspace_id = ? AND slug = ? AND id != ?;`),
				workspaceID, nextSlug, cur.ID).Scan(&taken)
			if cerr == nil {
				return fmt.Errorf("%w: publish slug already in use", ErrConflict)
			}
			if !errors.Is(cerr, sql.ErrNoRows) {
				return cerr
			}
			cur.Slug = nextSlug
		}
		if in.AllowIndex != nil {
			cur.AllowIndex = *in.AllowIndex
		}
		if in.IncludeSubpages != nil {
			cur.IncludeSubpages = *in.IncludeSubpages
		}
		if in.CustomSlug != nil {
			cur.CustomSlug = *in.CustomSlug
		}
		if in.AllowDuplicate != nil {
			cur.AllowDuplicate = *in.AllowDuplicate
		}

		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE share_link
			SET slug = ?, allow_index = ?, include_subpages = ?, custom_slug = ?, allow_duplicate = ?
			WHERE workspace_id = ? AND id = ?;`),
			cur.Slug, s.boolParam(cur.AllowIndex), s.boolParam(cur.IncludeSubpages),
			s.boolParam(cur.CustomSlug), s.boolParam(cur.AllowDuplicate),
			workspaceID, cur.ID); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: publish slug already in use", ErrConflict)
			}
			return err
		}
		var pageID string
		if cur.PageID != nil {
			pageID = *cur.PageID
		}
		if _, _, err := s.BumpACLEpochTx(ctx, tx, workspaceID, pageID, now); err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

func (s *Store) RevokeShareLink(ctx context.Context, workspaceID, linkID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var pageID sql.NullString
		err := tx.QueryRowContext(ctx, s.rebind(`UPDATE share_link SET revoked_at = ?
			WHERE workspace_id = ? AND id = ? AND revoked_at IS NULL RETURNING page_id;`),
			nowStr, workspaceID, linkID).Scan(&pageID)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		_, _, err = s.BumpACLEpochTx(ctx, tx, workspaceID, pageID.String, now)
		return err
	})
}

func (s *Store) IncrementShareLinkUse(ctx context.Context, linkID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	res, err := s.writer.ExecContext(ctx, s.rebind(`
		UPDATE share_link
		SET use_count = use_count + 1, last_used_at = ?
		WHERE id = ? AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > ?)
			AND (max_uses IS NULL OR use_count < max_uses);`),
		nowStr, linkID, nowStr)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrTokenExpired
	}
	return nil
}

func (s *Store) UpdatePageShareSettings(ctx context.Context, workspaceID, pageID string, generalRole *string, clearGeneralRole bool, restricted *bool, allowIndex *bool, now time.Time) (Page, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var updated Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPage(tx.QueryRowContext(ctx, s.rebind(selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`), workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if clearGeneralRole {
			cur.GeneralRole = nil
		} else if generalRole != nil {
			v := *generalRole
			cur.GeneralRole = &v
		}
		if restricted != nil {
			cur.Restricted = *restricted
		}
		if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE page SET general_role = ?, restricted = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`),
			nullStringPtr(cur.GeneralRole), s.boolParam(cur.Restricted), nowStr, workspaceID, pageID); err != nil {
			return err
		}

		if allowIndex != nil {
			if _, err := tx.ExecContext(ctx, s.rebind(`UPDATE share_link SET allow_index = ? WHERE workspace_id = ? AND page_id = ? AND kind = 'publish' AND revoked_at IS NULL;`),
				s.boolParam(*allowIndex), workspaceID, pageID); err != nil {
				return err
			}
		}

		wsEp, pgEp, err := s.BumpACLEpochTx(ctx, tx, workspaceID, pageID, now)
		if err != nil {
			return err
		}
		_ = wsEp
		cur.ACLEpoch = pgEp
		cur.UpdatedAt = now.UTC()
		updated = cur
		return nil
	})
	return updated, err
}

// --- Workspace invites ---

func (s *Store) CreateWorkspaceInvite(ctx context.Context, in CreateWorkspaceInviteInput) (WorkspaceInvite, error) {
	if in.Now.IsZero() {
		in.Now = time.Now().UTC()
	}
	if in.WorkspaceRole == "" {
		in.WorkspaceRole = "member"
	}
	inv := WorkspaceInvite{
		ID:            ids.New(),
		WorkspaceID:   in.WorkspaceID,
		Email:         strings.TrimSpace(in.Email),
		WorkspaceRole: in.WorkspaceRole,
		PageID:        in.PageID,
		PageRole:      in.PageRole,
		TokenHash:     in.TokenHash,
		InvitedBy:     in.InvitedBy,
		ExpiresAt:     in.ExpiresAt.UTC(),
		CreatedAt:     in.Now.UTC(),
	}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO workspace_invite (
			id, workspace_id, email, workspace_role,
			page_id, page_role, token_hash, invited_by, expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		inv.ID, inv.WorkspaceID, inv.Email, inv.WorkspaceRole,
		nullStringPtr(inv.PageID), nullStringPtr(inv.PageRole), inv.TokenHash, inv.InvitedBy, formatTime(inv.ExpiresAt), formatTime(inv.CreatedAt))
	if err != nil {
		return WorkspaceInvite{}, err
	}
	return inv, nil
}

func (s *Store) GetInviteByTokenHash(ctx context.Context, tokenHash string) (WorkspaceInvite, error) {
	inv, err := scanWorkspaceInvite(s.reader.QueryRowContext(ctx, selectInviteCols+` WHERE token_hash = ?;`, tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceInvite{}, ErrNotFound
	}
	return inv, err
}

func (s *Store) AcceptWorkspaceInviteTx(ctx context.Context, tokenHash, userID string, now time.Time) (WorkspaceInvite, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	var accepted WorkspaceInvite

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		inv, err := scanWorkspaceInvite(tx.QueryRowContext(ctx, selectInviteCols+` WHERE token_hash = ?;`, tokenHash))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if inv.RevokedAt != nil || inv.AcceptedAt != nil {
			return ErrTokenUsed
		}
		if now.UTC().After(inv.ExpiresAt) {
			return ErrTokenExpired
		}

		// Ensure workspace membership
		var existingMemID string
		err = tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ?;`, inv.WorkspaceID, userID).Scan(&existingMemID)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, user_id, role, invited_by, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?);`,
				ids.New(), inv.WorkspaceID, userID, inv.WorkspaceRole, inv.InvitedBy, nowStr, nowStr); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}

		// Optional page_acl grant
		var pageID string
		if inv.PageID != nil && *inv.PageID != "" {
			pageID = *inv.PageID
			pRole := "view"
			if inv.PageRole != nil && *inv.PageRole != "" {
				pRole = *inv.PageRole
			}
			if _, err := upsertPageACLTx(ctx, tx, inv.WorkspaceID, pageID, userID, pRole, inv.InvitedBy, now); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE workspace_invite SET accepted_at = ? WHERE id = ?;`, nowStr, inv.ID); err != nil {
			return err
		}

		if _, _, err := s.BumpACLEpochTx(ctx, tx, inv.WorkspaceID, pageID, now); err != nil {
			return err
		}

		t := now.UTC()
		inv.AcceptedAt = &t
		accepted = inv
		return nil
	})
	return accepted, err
}

func (s *Store) ListPendingWorkspaceInvites(ctx context.Context, workspaceID string, now time.Time) ([]WorkspaceInvite, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	rows, err := s.reader.QueryContext(ctx, selectInviteCols+`
		WHERE workspace_id = ? AND accepted_at IS NULL AND revoked_at IS NULL AND expires_at > ?
		ORDER BY created_at DESC;`, workspaceID, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var invites []WorkspaceInvite
	for rows.Next() {
		inv, err := scanWorkspaceInvite(rows)
		if err != nil {
			return nil, err
		}
		invites = append(invites, inv)
	}
	return invites, rows.Err()
}

func (s *Store) GetWorkspaceInviteByID(ctx context.Context, workspaceID, inviteID string) (WorkspaceInvite, error) {
	inv, err := scanWorkspaceInvite(s.reader.QueryRowContext(ctx, selectInviteCols+`
		WHERE workspace_id = ? AND id = ?;`, workspaceID, inviteID))
	if errors.Is(err, sql.ErrNoRows) {
		return WorkspaceInvite{}, ErrNotFound
	}
	return inv, err
}

func (s *Store) RevokeWorkspaceInvite(ctx context.Context, workspaceID, inviteID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.writer.ExecContext(ctx, `
		UPDATE workspace_invite
		SET revoked_at = ?
		WHERE workspace_id = ? AND id = ? AND accepted_at IS NULL AND revoked_at IS NULL;`,
		formatTime(now), workspaceID, inviteID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// EnsureShareVisitorUser returns a dedicated, deactivated system user identity
// used to attribute anonymous share-link comments without impersonating link creators or logged-in users.
func (s *Store) EnsureShareVisitorUser(ctx context.Context) (User, error) {
	const visitorEmail = "share-visitor@metis.local"
	if u, err := s.GetUserByEmail(ctx, visitorEmail); err == nil {
		return u, nil
	}
	now := time.Now().UTC()
	nowStr := formatTime(now)
	u := User{
		ID:            ids.New(),
		Email:         visitorEmail,
		PasswordHash:  "!disabled",
		DisplayName:   "Share visitor",
		AvatarColor:   "av-l",
		Timezone:      "UTC",
		Preferences:   "{}",
		CreatedAt:     now,
		DeactivatedAt: &now,
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO app_user (
			id, email, password_hash, display_name, avatar_color, timezone, preferences,
			is_instance_admin, session_version, created_at, deactivated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?)
		ON CONFLICT DO NOTHING;`,
		u.ID, u.Email, u.PasswordHash, u.DisplayName, u.AvatarColor, u.Timezone, u.Preferences, s.boolParam(false), nowStr, nowStr)
	if err != nil {
		return User{}, err
	}
	return s.GetUserByEmail(ctx, visitorEmail)
}

// --- Access requests & Notifications ---

func (s *Store) CreateAccessRequest(ctx context.Context, workspaceID, pageID, requesterID, desiredRole string, now time.Time) (AccessRequest, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	var out AccessRequest

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		out = AccessRequest{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			PageID:      pageID,
			RequesterID: requesterID,
			DesiredRole: desiredRole,
			Status:      "pending",
			CreatedAt:   now.UTC(),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO access_request (id, workspace_id, page_id, requester_id, desired_role, status, created_at)
			VALUES (?, ?, ?, ?, ?, 'pending', ?);`,
			out.ID, out.WorkspaceID, out.PageID, out.RequesterID, out.DesiredRole, nowStr); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: pending access request already exists", ErrConflict)
			}
			return err
		}

		// Notify workspace owners/admins and page full-access holders.
		rRows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT uid FROM (
				SELECT user_id AS uid FROM membership WHERE workspace_id = ? AND role IN ('owner','admin')
				UNION
				SELECT user_id AS uid FROM page_acl WHERE workspace_id = ? AND page_id = ? AND role = 'full'
			) AS ar_recipients WHERE uid != ?;`, workspaceID, workspaceID, pageID, requesterID)
		if err != nil {
			return err
		}
		var recipients []string
		for rRows.Next() {
			var uid string
			if err := rRows.Scan(&uid); err != nil {
				_ = rRows.Close()
				return err
			}
			recipients = append(recipients, uid)
		}
		if err := rRows.Close(); err != nil {
			return err
		}

		payloadBytes, _ := json.Marshal(map[string]string{
			"desired_role": desiredRole,
			"page_id":      pageID,
		})
		for _, rid := range recipients {
			if _, err := tx.ExecContext(ctx, `INSERT INTO notification (
					id, workspace_id, user_id, type, actor_id, page_id, access_request_id, is_mention, payload, created_at
				) VALUES (?, ?, ?, 'access_request', ?, ?, ?, ?, ?, ?);`,
				ids.New(), workspaceID, rid, requesterID, pageID, out.ID, s.boolParam(false), string(payloadBytes), nowStr); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (s *Store) GetAccessRequest(ctx context.Context, workspaceID, requestID string) (AccessRequest, error) {
	ar, err := scanAccessRequest(s.reader.QueryRowContext(ctx, s.rebind(`
		SELECT id, workspace_id, page_id, requester_id, desired_role, status, decided_by, decided_at, created_at
		FROM access_request WHERE workspace_id = ? AND id = ?;`), workspaceID, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return AccessRequest{}, ErrNotFound
	}
	return ar, err
}

func (s *Store) HasPendingAccessRequest(ctx context.Context, workspaceID, pageID, requesterID string) (bool, error) {
	var exists int
	err := s.reader.QueryRowContext(ctx, s.rebind(`
		SELECT 1 FROM access_request
		WHERE workspace_id = ? AND page_id = ? AND requester_id = ? AND status = 'pending'
		LIMIT 1;`), workspaceID, pageID, requesterID).Scan(&exists)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) DecideAccessRequestTx(ctx context.Context, workspaceID, requestID, deciderID string, approve bool, grantedRole string, now time.Time) (AccessRequest, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	var decided AccessRequest

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanAccessRequest(tx.QueryRowContext(ctx, `
			SELECT id, workspace_id, page_id, requester_id, desired_role, status, decided_by, decided_at, created_at
			FROM access_request WHERE workspace_id = ? AND id = ?;`, workspaceID, requestID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if cur.Status != "pending" {
			return fmt.Errorf("%w: access request already %s", ErrConflict, cur.Status)
		}

		newStatus := "declined"
		if approve {
			newStatus = "approved"
			roleToGrant := grantedRole
			if roleToGrant == "" {
				roleToGrant = cur.DesiredRole
			}
			if _, err := upsertPageACLTx(ctx, tx, workspaceID, cur.PageID, cur.RequesterID, roleToGrant, deciderID, now); err != nil {
				return err
			}
			if _, _, err := s.BumpACLEpochTx(ctx, tx, workspaceID, cur.PageID, now); err != nil {
				return err
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE access_request SET status = ?, decided_by = ?, decided_at = ? WHERE id = ?;`,
			newStatus, deciderID, nowStr, cur.ID); err != nil {
			return err
		}

		// Mark request notifications read for decider/admins
		if _, err := tx.ExecContext(ctx, `UPDATE notification SET read_at = COALESCE(read_at, ?) WHERE workspace_id = ? AND access_request_id = ?;`,
			nowStr, workspaceID, cur.ID); err != nil {
			return err
		}

		// Notify requester of decision
		payloadBytes, _ := json.Marshal(map[string]string{
			"decision":          newStatus,
			"access_request_id": cur.ID,
			"page_id":           cur.PageID,
		})
		if _, err := tx.ExecContext(ctx, `INSERT INTO notification (
				id, workspace_id, user_id, type, actor_id, page_id, access_request_id, is_mention, payload, created_at
			) VALUES (?, ?, ?, 'system', ?, ?, ?, ?, ?, ?);`,
			ids.New(), workspaceID, cur.RequesterID, deciderID, cur.PageID, cur.ID, s.boolParam(false), string(payloadBytes), nowStr); err != nil {
			return err
		}

		cur.Status = newStatus
		cur.DecidedBy = &deciderID
		t := now.UTC()
		cur.DecidedAt = &t
		decided = cur
		return nil
	})
	return decided, err
}

func (s *Store) ListNotifications(ctx context.Context, workspaceID, userID, filter string, afterCreatedAt *time.Time, afterID string, limit int) (NotificationPageResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	var unreadCount int
	if err := s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM notification n
		LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
		WHERE n.workspace_id = ? AND n.user_id = ? AND n.read_at IS NULL
		  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL));`,
		workspaceID, userID).Scan(&unreadCount); err != nil {
		return NotificationPageResult{}, err
	}

	mentionFilter := `1`
	if s.isPostgres() {
		mentionFilter = `TRUE`
	}
	var filterClause string
	switch filter {
	case "unread":
		filterClause = ` AND n.read_at IS NULL`
	case "mentions":
		filterClause = ` AND (n.type = 'mention' OR n.is_mention = ` + mentionFilter + `)`
	default:
		filterClause = ``
	}

	var rows *sql.Rows
	var err error
	if afterCreatedAt != nil {
		afterStr := formatTime(*afterCreatedAt)
		rows, err = s.reader.QueryContext(ctx, selectNotificationColsJoined+`
			LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
			WHERE n.workspace_id = ? AND n.user_id = ?
			  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL))`+filterClause+`
			AND (n.created_at < ? OR (n.created_at = ? AND n.id < ?))
			ORDER BY n.created_at DESC, n.id DESC LIMIT ?;`,
			workspaceID, userID, afterStr, afterStr, afterID, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, selectNotificationColsJoined+`
			LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
			WHERE n.workspace_id = ? AND n.user_id = ?
			  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL))`+filterClause+`
			ORDER BY n.created_at DESC, n.id DESC LIMIT ?;`,
			workspaceID, userID, limit+1)
	}
	if err != nil {
		return NotificationPageResult{}, err
	}
	defer rows.Close()

	var items []Notification
	for rows.Next() {
		n, err := scanNotification(rows)
		if err != nil {
			return NotificationPageResult{}, err
		}
		items = append(items, n)
	}
	if err := rows.Err(); err != nil {
		return NotificationPageResult{}, err
	}

	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}

	var nextCursor string
	if hasMore {
		last := items[len(items)-1]
		nextCursor = ids.EncodeCursor(formatTime(last.CreatedAt), last.ID)
	}

	return NotificationPageResult{
		Items:       items,
		UnreadCount: unreadCount,
		HasMore:     hasMore,
		NextCursor:  nextCursor,
	}, nil
}

func (s *Store) GetNotificationByID(ctx context.Context, workspaceID, userID, notificationID string) (Notification, error) {
	n, err := scanNotification(s.reader.QueryRowContext(ctx, selectNotificationCols+`
		WHERE workspace_id = ? AND user_id = ? AND id = ?;`, workspaceID, userID, notificationID))
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, ErrNotFound
	}
	return n, err
}

func (s *Store) SetNotificationRead(ctx context.Context, workspaceID, userID, notificationID string, read bool, now time.Time) (Notification, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	var readVal any
	if read {
		readVal = formatTime(now)
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE notification SET read_at = ? WHERE workspace_id = ? AND user_id = ? AND id = ?;`,
		readVal, workspaceID, userID, notificationID)
	if err != nil {
		return Notification{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Notification{}, ErrNotFound
	}
	n, err := scanNotification(s.reader.QueryRowContext(ctx, selectNotificationCols+` WHERE workspace_id = ? AND user_id = ? AND id = ?;`,
		workspaceID, userID, notificationID))
	if errors.Is(err, sql.ErrNoRows) {
		return Notification{}, ErrNotFound
	}
	return n, err
}

func (s *Store) ListAccessRequestRecipientIDs(ctx context.Context, workspaceID, requestID string) ([]string, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT DISTINCT user_id FROM notification WHERE workspace_id = ? AND access_request_id = ? AND type = 'access_request';`,
		workspaceID, requestID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

func (s *Store) MarkAllNotificationsRead(ctx context.Context, workspaceID, userID string, now time.Time) (int64, error) {
	return s.MarkAllNotificationsReadFiltered(ctx, workspaceID, userID, "all", now)
}

func (s *Store) MarkAllNotificationsReadFiltered(ctx context.Context, workspaceID, userID, filter string, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	mentionVal := `1`
	if s.isPostgres() {
		mentionVal = `TRUE`
	}
	var query string
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "mentions":
		query = `UPDATE notification SET read_at = ? WHERE workspace_id = ? AND user_id = ? AND read_at IS NULL AND (type = 'mention' OR is_mention = ` + mentionVal + `);`
	default:
		query = `UPDATE notification SET read_at = ? WHERE workspace_id = ? AND user_id = ? AND read_at IS NULL;`
	}
	res, err := s.writer.ExecContext(ctx, query, formatTime(now), workspaceID, userID)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// --- Files / Blobs ---

func (s *Store) CreateFileRecord(ctx context.Context, rec FileRecord) (FileRecord, error) {
	return createFileRecordExec(ctx, s.writer, rec)
}

// CreateFileRecordTx inserts rec inside an existing writer transaction.
func (s *Store) CreateFileRecordTx(ctx context.Context, tx *sql.Tx, rec FileRecord) (FileRecord, error) {
	return createFileRecordExec(ctx, tx, rec)
}

type sqlExecer interface {
	ExecContext(ctx context.Context, query string, args ...any) (sql.Result, error)
}

func createFileRecordExec(ctx context.Context, execer sqlExecer, rec FileRecord) (FileRecord, error) {
	if rec.ID == "" {
		rec.ID = ids.New()
	}
	if rec.Status == "" {
		rec.Status = "pending"
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := execer.ExecContext(ctx, `INSERT INTO file (
			id, workspace_id, page_id, block_id, uploader_id, name, mime, size_bytes, sha256, storage_key, width, height, status, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		rec.ID, rec.WorkspaceID, nullStringPtr(rec.PageID), nullStringPtr(rec.BlockID),
		rec.UploaderID, rec.Name, rec.MIME, rec.SizeBytes, rec.SHA256, rec.StorageKey,
		nullIntPtr(rec.Width), nullIntPtr(rec.Height), rec.Status, formatTime(rec.CreatedAt))
	if err != nil {
		return FileRecord{}, err
	}
	return rec, nil
}

// WithBlobSHALock runs fn inside a serialized writer transaction, acquiring a PostgreSQL
// transaction-scoped advisory lock on sha256 when running on PostgreSQL so concurrent
// uploads and blob GC/purge operations for the same content digest cannot interleave.
func (s *Store) WithBlobSHALock(ctx context.Context, sha256 string, fn func(*sql.Tx) error) error {
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if s.isPostgres() && sha256 != "" {
			if _, err := tx.ExecContext(ctx, s.rebind(`SELECT pg_advisory_xact_lock(hashtext(?));`), strings.ToLower(strings.TrimSpace(sha256))); err != nil {
				return err
			}
		}
		return fn(tx)
	})
}

func (s *Store) GetFileByID(ctx context.Context, workspaceID, fileID string) (FileRecord, error) {
	var row *sql.Row
	if workspaceID != "" {
		row = s.writer.QueryRowContext(ctx, selectFileCols+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, fileID)
	} else {
		row = s.writer.QueryRowContext(ctx, selectFileCols+` WHERE id = ? AND deleted_at IS NULL;`, fileID)
	}
	rec, err := scanFileRecord(row)
	if errors.Is(err, sql.ErrNoRows) {
		return FileRecord{}, ErrNotFound
	}
	return rec, err
}

func (s *Store) MarkFileReady(ctx context.Context, workspaceID, fileID string, width, height *int) (FileRecord, error) {
	res, err := s.writer.ExecContext(ctx, `UPDATE file SET status = 'ready', width = COALESCE(?, width), height = COALESCE(?, height)
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
		nullIntPtr(width), nullIntPtr(height), workspaceID, fileID)
	if err != nil {
		return FileRecord{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return FileRecord{}, ErrNotFound
	}
	return s.GetFileByID(ctx, workspaceID, fileID)
}

func (s *Store) SoftDeleteFile(ctx context.Context, workspaceID, fileID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE file SET status = 'deleted', deleted_at = ?
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, formatTime(now), workspaceID, fileID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) WorkspaceBlobUsageBytes(ctx context.Context, workspaceID string) (int64, error) {
	var total int64
	err := s.writer.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM file WHERE workspace_id = ? AND deleted_at IS NULL AND status != 'deleted';`, workspaceID).Scan(&total)
	return total, err
}

func (s *Store) ListOrphanedBlobsForGC(ctx context.Context, deletedBefore time.Time) ([]FileRecord, error) {
	cutoff := formatTime(deletedBefore)
	// Always query the writer DB so GC never relies on stale read-replica state.
	rows, err := s.writer.QueryContext(ctx, selectFileCols+`
		WHERE deleted_at IS NOT NULL AND deleted_at <= ?
		AND NOT EXISTS (
			SELECT 1 FROM file f2
			WHERE f2.sha256 = file.sha256
			AND (f2.deleted_at IS NULL OR f2.deleted_at > ? OR f2.status != 'deleted')
		)
		ORDER BY deleted_at ASC;`, cutoff, cutoff)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var orphans []FileRecord
	for rows.Next() {
		rec, err := scanFileRecord(rows)
		if err != nil {
			return nil, err
		}
		orphans = append(orphans, rec)
	}
	return orphans, rows.Err()
}

// HardDeleteExpiredFiles removes soft-deleted file rows older than deletedBefore.
func (s *Store) HardDeleteExpiredFiles(ctx context.Context, deletedBefore time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM file WHERE deleted_at IS NOT NULL AND deleted_at <= ?;`, formatTime(deletedBefore))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// HardDeleteExpiredFilesWithLiveRef removes expired metadata rows whose sha256 still has
// at least one live or non-expired reference keeping the physical blob alive.
func (s *Store) HardDeleteExpiredFilesWithLiveRef(ctx context.Context, deletedBefore time.Time) (int64, error) {
	cutoff := formatTime(deletedBefore)
	res, err := s.writer.ExecContext(ctx, `
		DELETE FROM file
		WHERE deleted_at IS NOT NULL AND deleted_at <= ?
		AND EXISTS (
			SELECT 1 FROM file f2
			WHERE f2.sha256 = file.sha256
			AND (f2.deleted_at IS NULL OR f2.deleted_at > ? OR f2.status != 'deleted')
		);`, cutoff, cutoff)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// GCOrphanedBlobBySHA atomically re-verifies on the writer transaction (under a per-SHA
// advisory lock on PostgreSQL) that no live or non-expired row references sha256, removes
// expired rows for sha256, and invokes deletePhysical before committing. If deletePhysical
// returns an error, the transaction rolls back so metadata is preserved for retry.
func (s *Store) GCOrphanedBlobBySHA(ctx context.Context, sha256 string, deletedBefore time.Time, deletePhysical func() error) (bool, error) {
	if sha256 == "" {
		return false, nil
	}
	cutoff := formatTime(deletedBefore)
	deleted := false
	err := s.WithBlobSHALock(ctx, sha256, func(tx *sql.Tx) error {
		var activeOrRecent int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM file
			WHERE sha256 = ?
			AND (deleted_at IS NULL OR deleted_at > ? OR status != 'deleted');`, sha256, cutoff).Scan(&activeOrRecent); err != nil {
			return err
		}
		if activeOrRecent > 0 {
			return nil
		}

		var expired int
		if err := tx.QueryRowContext(ctx, `
			SELECT COUNT(*) FROM file
			WHERE sha256 = ? AND deleted_at IS NOT NULL AND deleted_at <= ?;`, sha256, cutoff).Scan(&expired); err != nil {
			return err
		}
		if expired == 0 {
			return nil
		}

		if _, err := tx.ExecContext(ctx, `
			DELETE FROM file WHERE sha256 = ? AND deleted_at IS NOT NULL AND deleted_at <= ?;`, sha256, cutoff); err != nil {
			return err
		}

		var remaining int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE sha256 = ?;`, sha256).Scan(&remaining); err != nil {
			return err
		}
		if remaining > 0 {
			return nil
		}

		if deletePhysical != nil {
			if err := deletePhysical(); err != nil {
				return err
			}
		}
		deleted = true
		return nil
	})
	return deleted, err
}

// CountBlobReferences returns the number of file rows (live or soft-deleted) referencing sha256,
// always querying the writer DB rather than a read replica.
func (s *Store) CountBlobReferences(ctx context.Context, sha256 string) (int, error) {
	var cnt int
	err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE sha256 = ?;`, sha256).Scan(&cnt)
	return cnt, err
}

// CountBlobReferencesTx returns the number of file rows referencing sha256 within tx.
func (s *Store) CountBlobReferencesTx(ctx context.Context, tx *sql.Tx, sha256 string) (int, error) {
	var cnt int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE sha256 = ?;`, sha256).Scan(&cnt)
	return cnt, err
}

// --- Scanners ---

const shareLinkColNames = `id, workspace_id, page_id, kind, slug, token_hash, role, password_hash, allow_index, include_subpages, custom_slug, allow_duplicate, max_uses, use_count, expires_at, revoked_at, created_by, created_at, last_used_at`
const shareLinkColsJoined = `sl.id, sl.workspace_id, sl.page_id, sl.kind, sl.slug, sl.token_hash, sl.role, sl.password_hash, sl.allow_index, sl.include_subpages, sl.custom_slug, sl.allow_duplicate, sl.max_uses, sl.use_count, sl.expires_at, sl.revoked_at, sl.created_by, sl.created_at, sl.last_used_at`
const selectShareLinkCols = `SELECT ` + shareLinkColNames + ` FROM share_link`
const selectShareLinkColsJoined = `SELECT ` + shareLinkColsJoined + ` FROM share_link sl`
const selectInviteCols = `SELECT id, workspace_id, email, workspace_role, page_id, page_role, token_hash, invited_by, expires_at, accepted_at, revoked_at, created_at FROM workspace_invite`
const selectNotificationCols = `SELECT id, workspace_id, user_id, type, actor_id, page_id, thread_id, comment_id, access_request_id, is_mention, payload, read_at, created_at, expires_at FROM notification`
const selectNotificationColsJoined = `SELECT n.id, n.workspace_id, n.user_id, n.type, n.actor_id, n.page_id, n.thread_id, n.comment_id, n.access_request_id, n.is_mention, n.payload, n.read_at, n.created_at, n.expires_at FROM notification n`
const selectFileCols = `SELECT id, workspace_id, page_id, block_id, uploader_id, name, mime, size_bytes, sha256, storage_key, width, height, status, created_at, deleted_at FROM file`

func scanPageACL(row rowScanner) (PageACL, error) {
	var g PageACL
	var createdBy sql.NullString
	var createdAt, updatedAt SQLTime
	if err := row.Scan(&g.ID, &g.WorkspaceID, &g.PageID, &g.UserID, &g.Role, &createdBy, &g.UserEmail, &g.UserDisplayName, &g.UserAvatarColor, &createdAt, &updatedAt); err != nil {
		return PageACL{}, err
	}
	if createdBy.Valid {
		v := createdBy.String
		g.CreatedBy = &v
	}
	g.CreatedAt = createdAt.Time()
	g.UpdatedAt = updatedAt.Time()
	return g, nil
}

type shareLinkScanDest struct {
	sl              ShareLink
	pageID          sql.NullString
	tokenHash       sql.NullString
	passHash        sql.NullString
	expAt           SQLNullTime
	revAt           SQLNullTime
	lastUsedAt      SQLNullTime
	maxUses         sql.NullInt64
	allowIdx        SQLBool
	includeSubpages SQLBool
	customSlug      SQLBool
	allowDuplicate  SQLBool
	createdAt       SQLTime
}

func (d *shareLinkScanDest) ptrs() []any {
	return []any{
		&d.sl.ID, &d.sl.WorkspaceID, &d.pageID, &d.sl.Kind, &d.sl.Slug,
		&d.tokenHash, &d.sl.Role, &d.passHash,
		&d.allowIdx, &d.includeSubpages, &d.customSlug, &d.allowDuplicate,
		&d.maxUses, &d.sl.UseCount, &d.expAt, &d.revAt,
		&d.sl.CreatedBy, &d.createdAt, &d.lastUsedAt,
	}
}

func (d *shareLinkScanDest) build() ShareLink {
	sl := d.sl
	sl.AllowIndex = bool(d.allowIdx)
	sl.IncludeSubpages = bool(d.includeSubpages)
	sl.CustomSlug = bool(d.customSlug)
	sl.AllowDuplicate = bool(d.allowDuplicate)
	if d.pageID.Valid {
		v := d.pageID.String
		sl.PageID = &v
	}
	if d.tokenHash.Valid {
		v := d.tokenHash.String
		sl.TokenHash = &v
	}
	if d.passHash.Valid {
		v := d.passHash.String
		sl.PasswordHash = &v
	}
	if d.maxUses.Valid {
		v := int(d.maxUses.Int64)
		sl.MaxUses = &v
	}
	sl.ExpiresAt = d.expAt.Ptr()
	sl.RevokedAt = d.revAt.Ptr()
	sl.CreatedAt = d.createdAt.Time()
	sl.LastUsedAt = d.lastUsedAt.Ptr()
	return sl
}

func scanShareLink(row rowScanner) (ShareLink, error) {
	var d shareLinkScanDest
	if err := row.Scan(d.ptrs()...); err != nil {
		return ShareLink{}, err
	}
	return d.build(), nil
}

func scanWorkspaceInvite(row rowScanner) (WorkspaceInvite, error) {
	var inv WorkspaceInvite
	var pageID, pageRole sql.NullString
	var accAt, revAt SQLNullTime
	var expAt, createdAt SQLTime
	if err := row.Scan(&inv.ID, &inv.WorkspaceID, &inv.Email, &inv.WorkspaceRole, &pageID, &pageRole, &inv.TokenHash, &inv.InvitedBy, &expAt, &accAt, &revAt, &createdAt); err != nil {
		return WorkspaceInvite{}, err
	}
	if pageID.Valid {
		v := pageID.String
		inv.PageID = &v
	}
	if pageRole.Valid {
		v := pageRole.String
		inv.PageRole = &v
	}
	inv.ExpiresAt = expAt.Time()
	inv.AcceptedAt = accAt.Ptr()
	inv.RevokedAt = revAt.Ptr()
	inv.CreatedAt = createdAt.Time()
	return inv, nil
}

func scanAccessRequest(row rowScanner) (AccessRequest, error) {
	var ar AccessRequest
	var decBy sql.NullString
	var decAt SQLNullTime
	var createdAt SQLTime
	if err := row.Scan(&ar.ID, &ar.WorkspaceID, &ar.PageID, &ar.RequesterID, &ar.DesiredRole, &ar.Status, &decBy, &decAt, &createdAt); err != nil {
		return AccessRequest{}, err
	}
	if decBy.Valid {
		v := decBy.String
		ar.DecidedBy = &v
	}
	ar.DecidedAt = decAt.Ptr()
	ar.CreatedAt = createdAt.Time()
	return ar, nil
}

func scanNotification(row rowScanner) (Notification, error) {
	var n Notification
	var actorID, pageID, threadID, commentID, arID sql.NullString
	var readAt, expAt SQLNullTime
	var isMention SQLBool
	var createdAt SQLTime
	if err := row.Scan(&n.ID, &n.WorkspaceID, &n.UserID, &n.Type, &actorID, &pageID, &threadID, &commentID, &arID, &isMention, &n.Payload, &readAt, &createdAt, &expAt); err != nil {
		return Notification{}, err
	}
	n.IsMention = bool(isMention)
	if actorID.Valid {
		v := actorID.String
		n.ActorID = &v
	}
	if pageID.Valid {
		v := pageID.String
		n.PageID = &v
	}
	if threadID.Valid {
		v := threadID.String
		n.ThreadID = &v
	}
	if commentID.Valid {
		v := commentID.String
		n.CommentID = &v
	}
	if arID.Valid {
		v := arID.String
		n.AccessRequestID = &v
	}
	n.ReadAt = readAt.Ptr()
	n.CreatedAt = createdAt.Time()
	n.ExpiresAt = expAt.Ptr()
	return n, nil
}

func scanFileRecord(row rowScanner) (FileRecord, error) {
	var f FileRecord
	var pageID, blockID sql.NullString
	var delAt SQLNullTime
	var width, height sql.NullInt64
	var createdAt SQLTime
	if err := row.Scan(&f.ID, &f.WorkspaceID, &pageID, &blockID, &f.UploaderID, &f.Name, &f.MIME, &f.SizeBytes, &f.SHA256, &f.StorageKey, &width, &height, &f.Status, &createdAt, &delAt); err != nil {
		return FileRecord{}, err
	}
	if pageID.Valid {
		v := pageID.String
		f.PageID = &v
	}
	if blockID.Valid {
		v := blockID.String
		f.BlockID = &v
	}
	if width.Valid {
		v := int(width.Int64)
		f.Width = &v
	}
	if height.Valid {
		v := int(height.Int64)
		f.Height = &v
	}
	f.CreatedAt = createdAt.Time()
	f.DeletedAt = delAt.Ptr()
	return f, nil
}

func nullIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
