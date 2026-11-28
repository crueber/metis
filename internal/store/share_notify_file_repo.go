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
	ID           string
	WorkspaceID  string
	PageID       *string
	Kind         string // page, publish
	Slug         string
	TokenHash    *string
	Role         string // view, comment
	PasswordHash *string
	AllowIndex   bool
	MaxUses      *int
	UseCount     int
	ExpiresAt    *time.Time
	RevokedAt    *time.Time
	CreatedBy    string
	CreatedAt    time.Time
	LastUsedAt   *time.Time
}

type CreateShareLinkInput struct {
	WorkspaceID  string
	PageID       *string
	Kind         string
	Slug         string
	TokenHash    *string
	Role         string
	PasswordHash *string
	AllowIndex   bool
	MaxUses      *int
	ExpiresAt    *time.Time
	CreatedBy    string
	Now          time.Time
}

type WorkspaceInvite struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	Email         string     `json:"email"`
	WorkspaceRole string     `json:"workspace_role"`
	TeamspaceID   *string    `json:"teamspace_id,omitempty"`
	TeamspaceRole *string    `json:"teamspace_role,omitempty"`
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
	TeamspaceID   *string
	TeamspaceRole *string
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
	rows, err := s.reader.QueryContext(ctx, `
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
	g, err := scanPageACL(s.reader.QueryRowContext(ctx, `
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
		for i := 2; i < 1000; i++ {
			var exists int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM share_link WHERE slug = ?;`, slug).Scan(&exists)
			if errors.Is(err, sql.ErrNoRows) {
				break
			}
			if err != nil {
				return err
			}
			slug = fmt.Sprintf("%s-%d", truncateSlugBase(slug, 50), i)
		}

		allowIdx := 0
		if in.AllowIndex {
			allowIdx = 1
		}
		var expVal any
		if in.ExpiresAt != nil {
			expVal = formatTime(*in.ExpiresAt)
		}
		var maxUsesVal any
		if in.MaxUses != nil {
			maxUsesVal = *in.MaxUses
		}

		out = ShareLink{
			ID:           ids.New(),
			WorkspaceID:  in.WorkspaceID,
			PageID:       in.PageID,
			Kind:         in.Kind,
			Slug:         slug,
			TokenHash:    in.TokenHash,
			Role:         in.Role,
			PasswordHash: in.PasswordHash,
			AllowIndex:   in.AllowIndex,
			MaxUses:      in.MaxUses,
			UseCount:     0,
			ExpiresAt:    in.ExpiresAt,
			CreatedBy:    in.CreatedBy,
			CreatedAt:    in.Now.UTC(),
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO share_link (
				id, workspace_id, page_id, kind, slug, token_hash, role, password_hash,
				allow_index, max_uses, use_count, expires_at, created_by, created_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, 0, ?, ?, ?);`,
			out.ID, out.WorkspaceID, nullStringPtr(out.PageID), out.Kind, out.Slug,
			nullStringPtr(out.TokenHash), out.Role, nullStringPtr(out.PasswordHash),
			allowIdx, maxUsesVal, expVal, out.CreatedBy, nowStr); err != nil {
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
	sl, err := scanShareLink(s.reader.QueryRowContext(ctx, selectShareLinkCols+` WHERE token_hash = ?;`, tokenHash))
	if errors.Is(err, sql.ErrNoRows) {
		return ShareLink{}, ErrNotFound
	}
	return sl, err
}

func (s *Store) GetShareLinkByID(ctx context.Context, workspaceID, shareLinkID string) (ShareLink, error) {
	sl, err := scanShareLink(s.reader.QueryRowContext(ctx, selectShareLinkCols+` WHERE workspace_id = ? AND id = ?;`, workspaceID, shareLinkID))
	if errors.Is(err, sql.ErrNoRows) {
		return ShareLink{}, ErrNotFound
	}
	return sl, err
}

func (s *Store) GetPublishedPageBySlug(ctx context.Context, slug string, now time.Time) (ShareLink, Page, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	sl, err := scanShareLink(s.reader.QueryRowContext(ctx, selectShareLinkCols+`
		WHERE kind = 'publish' AND slug = ? AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > ?);`, slug, formatTime(now)))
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

func (s *Store) ListPageShareLinks(ctx context.Context, workspaceID, pageID string) ([]ShareLink, error) {
	rows, err := s.reader.QueryContext(ctx, selectShareLinkCols+` WHERE workspace_id = ? AND page_id = ? AND revoked_at IS NULL ORDER BY created_at DESC;`, workspaceID, pageID)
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

func (s *Store) ReactivatePublishedShareLink(ctx context.Context, workspaceID, pageID string, allowIndex bool, now time.Time) (ShareLink, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	idxInt := 0
	if allowIndex {
		idxInt = 1
	}
	var out ShareLink
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		sl, err := scanShareLink(tx.QueryRowContext(ctx, selectShareLinkCols+`
			WHERE workspace_id = ? AND page_id = ? AND kind = 'publish' AND revoked_at IS NOT NULL
			ORDER BY created_at DESC LIMIT 1;`, workspaceID, pageID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE share_link SET revoked_at = NULL, allow_index = ? WHERE id = ?;`, idxInt, sl.ID); err != nil {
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

func (s *Store) RevokeShareLink(ctx context.Context, workspaceID, linkID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		var pageID sql.NullString
		err := tx.QueryRowContext(ctx, `UPDATE share_link SET revoked_at = ?
			WHERE workspace_id = ? AND id = ? AND revoked_at IS NULL RETURNING page_id;`,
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
	res, err := s.writer.ExecContext(ctx, `
		UPDATE share_link
		SET use_count = use_count + 1, last_used_at = ?
		WHERE id = ? AND revoked_at IS NULL
			AND (expires_at IS NULL OR expires_at > ?)
			AND (max_uses IS NULL OR use_count < max_uses);`,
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
		cur, err := scanPage(tx.QueryRowContext(ctx, selectPageColumns+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID))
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
		restrictedInt := 0
		if cur.Restricted {
			restrictedInt = 1
		}

		if _, err := tx.ExecContext(ctx, `UPDATE page SET general_role = ?, restricted = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			nullStringPtr(cur.GeneralRole), restrictedInt, nowStr, workspaceID, pageID); err != nil {
			return err
		}

		if allowIndex != nil {
			idxInt := 0
			if *allowIndex {
				idxInt = 1
			}
			if _, err := tx.ExecContext(ctx, `UPDATE share_link SET allow_index = ? WHERE workspace_id = ? AND page_id = ? AND kind = 'publish' AND revoked_at IS NULL;`,
				idxInt, workspaceID, pageID); err != nil {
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
		TeamspaceID:   in.TeamspaceID,
		TeamspaceRole: in.TeamspaceRole,
		PageID:        in.PageID,
		PageRole:      in.PageRole,
		TokenHash:     in.TokenHash,
		InvitedBy:     in.InvitedBy,
		ExpiresAt:     in.ExpiresAt.UTC(),
		CreatedAt:     in.Now.UTC(),
	}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO workspace_invite (
			id, workspace_id, email, workspace_role, teamspace_id, teamspace_role,
			page_id, page_role, token_hash, invited_by, expires_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		inv.ID, inv.WorkspaceID, inv.Email, inv.WorkspaceRole, nullStringPtr(inv.TeamspaceID), nullStringPtr(inv.TeamspaceRole),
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
		err = tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND user_id = ? AND teamspace_id IS NULL;`, inv.WorkspaceID, userID).Scan(&existingMemID)
		if errors.Is(err, sql.ErrNoRows) {
			if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at)
				VALUES (?, ?, NULL, ?, ?, ?, ?, ?);`,
				ids.New(), inv.WorkspaceID, userID, inv.WorkspaceRole, inv.InvitedBy, nowStr, nowStr); err != nil {
				return err
			}
		} else if err != nil {
			return err
		}

		// Optional teamspace membership
		if inv.TeamspaceID != nil && *inv.TeamspaceID != "" {
			tsRole := "viewer"
			if inv.TeamspaceRole != nil && *inv.TeamspaceRole != "" {
				tsRole = *inv.TeamspaceRole
			}
			var existingTSMemID string
			err := tx.QueryRowContext(ctx, `SELECT id FROM membership WHERE workspace_id = ? AND teamspace_id = ? AND user_id = ?;`, inv.WorkspaceID, *inv.TeamspaceID, userID).Scan(&existingTSMemID)
			if errors.Is(err, sql.ErrNoRows) {
				if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
					ids.New(), inv.WorkspaceID, *inv.TeamspaceID, userID, tsRole, inv.InvitedBy, nowStr, nowStr); err != nil {
					return err
				}
			} else if err != nil {
				return err
			}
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
		INSERT OR IGNORE INTO app_user (
			id, email, password_hash, display_name, avatar_color, timezone, preferences,
			is_instance_admin, session_version, created_at, deactivated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, 0, 1, ?, ?);`,
		u.ID, u.Email, u.PasswordHash, u.DisplayName, u.AvatarColor, u.Timezone, u.Preferences, nowStr, nowStr)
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

		// Notify workspace owners/admins, teamspace admins for the page's teamspace, and page full-access holders.
		rRows, err := tx.QueryContext(ctx, `
			SELECT DISTINCT uid FROM (
				SELECT user_id AS uid FROM membership WHERE workspace_id = ? AND teamspace_id IS NULL AND role IN ('owner','admin')
				UNION
				SELECT m.user_id AS uid
				FROM membership m
				JOIN page p ON p.workspace_id = m.workspace_id AND p.id = ?
				WHERE m.workspace_id = ? AND p.teamspace_id IS NOT NULL AND m.teamspace_id = p.teamspace_id AND m.role = 'admin'
				UNION
				SELECT user_id AS uid FROM page_acl WHERE workspace_id = ? AND page_id = ? AND role = 'full'
			) WHERE uid != ?;`, workspaceID, pageID, workspaceID, workspaceID, pageID, requesterID)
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
				) VALUES (?, ?, ?, 'access_request', ?, ?, ?, 0, ?, ?);`,
				ids.New(), workspaceID, rid, requesterID, pageID, out.ID, string(payloadBytes), nowStr); err != nil {
				return err
			}
		}
		return nil
	})
	return out, err
}

func (s *Store) GetAccessRequest(ctx context.Context, workspaceID, requestID string) (AccessRequest, error) {
	ar, err := scanAccessRequest(s.reader.QueryRowContext(ctx, `
		SELECT id, workspace_id, page_id, requester_id, desired_role, status, decided_by, decided_at, created_at
		FROM access_request WHERE workspace_id = ? AND id = ?;`, workspaceID, requestID))
	if errors.Is(err, sql.ErrNoRows) {
		return AccessRequest{}, ErrNotFound
	}
	return ar, err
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
			) VALUES (?, ?, ?, 'system', ?, ?, ?, 0, ?, ?);`,
			ids.New(), workspaceID, cur.RequesterID, deciderID, cur.PageID, cur.ID, string(payloadBytes), nowStr); err != nil {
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
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM notification WHERE workspace_id = ? AND user_id = ? AND read_at IS NULL;`,
		workspaceID, userID).Scan(&unreadCount); err != nil {
		return NotificationPageResult{}, err
	}

	var filterClause string
	switch filter {
	case "unread":
		filterClause = ` AND read_at IS NULL`
	case "mentions":
		filterClause = ` AND (type = 'mention' OR is_mention = 1)`
	default:
		filterClause = ``
	}

	var rows *sql.Rows
	var err error
	if afterCreatedAt != nil {
		afterStr := formatTime(*afterCreatedAt)
		rows, err = s.reader.QueryContext(ctx, selectNotificationCols+`
			WHERE workspace_id = ? AND user_id = ?`+filterClause+`
			AND (created_at < ? OR (created_at = ? AND id < ?))
			ORDER BY created_at DESC, id DESC LIMIT ?;`,
			workspaceID, userID, afterStr, afterStr, afterID, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, selectNotificationCols+`
			WHERE workspace_id = ? AND user_id = ?`+filterClause+`
			ORDER BY created_at DESC, id DESC LIMIT ?;`,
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
	var query string
	switch strings.ToLower(strings.TrimSpace(filter)) {
	case "mentions":
		query = `UPDATE notification SET read_at = ? WHERE workspace_id = ? AND user_id = ? AND read_at IS NULL AND (type = 'mention' OR is_mention = 1);`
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
	if rec.ID == "" {
		rec.ID = ids.New()
	}
	if rec.Status == "" {
		rec.Status = "pending"
	}
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = time.Now().UTC()
	}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO file (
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

func (s *Store) GetFileByID(ctx context.Context, workspaceID, fileID string) (FileRecord, error) {
	var row *sql.Row
	if workspaceID != "" {
		row = s.reader.QueryRowContext(ctx, selectFileCols+` WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, fileID)
	} else {
		row = s.reader.QueryRowContext(ctx, selectFileCols+` WHERE id = ? AND deleted_at IS NULL;`, fileID)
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
	err := s.reader.QueryRowContext(ctx, `SELECT COALESCE(SUM(size_bytes), 0) FROM file WHERE workspace_id = ? AND deleted_at IS NULL AND status != 'deleted';`, workspaceID).Scan(&total)
	return total, err
}

func (s *Store) ListOrphanedBlobsForGC(ctx context.Context, deletedBefore time.Time) ([]FileRecord, error) {
	rows, err := s.reader.QueryContext(ctx, selectFileCols+`
		WHERE deleted_at IS NOT NULL AND deleted_at <= ?
		AND NOT EXISTS (
			SELECT 1 FROM file f2 WHERE f2.sha256 = file.sha256 AND f2.deleted_at IS NULL AND f2.status != 'deleted'
		)
		ORDER BY deleted_at ASC;`, formatTime(deletedBefore))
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

// CountBlobReferences returns the number of file rows (live or soft-deleted) referencing sha256.
func (s *Store) CountBlobReferences(ctx context.Context, sha256 string) (int, error) {
	var cnt int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE sha256 = ?;`, sha256).Scan(&cnt)
	return cnt, err
}

// --- Scanners ---

const selectShareLinkCols = `SELECT id, workspace_id, page_id, kind, slug, token_hash, role, password_hash, allow_index, max_uses, use_count, expires_at, revoked_at, created_by, created_at, last_used_at FROM share_link`
const selectInviteCols = `SELECT id, workspace_id, email, workspace_role, teamspace_id, teamspace_role, page_id, page_role, token_hash, invited_by, expires_at, accepted_at, revoked_at, created_at FROM workspace_invite`
const selectNotificationCols = `SELECT id, workspace_id, user_id, type, actor_id, page_id, thread_id, comment_id, access_request_id, is_mention, payload, read_at, created_at, expires_at FROM notification`
const selectFileCols = `SELECT id, workspace_id, page_id, block_id, uploader_id, name, mime, size_bytes, sha256, storage_key, width, height, status, created_at, deleted_at FROM file`

func scanPageACL(row rowScanner) (PageACL, error) {
	var g PageACL
	var createdBy sql.NullString
	var createdStr, updatedStr string
	if err := row.Scan(&g.ID, &g.WorkspaceID, &g.PageID, &g.UserID, &g.Role, &createdBy, &g.UserEmail, &g.UserDisplayName, &g.UserAvatarColor, &createdStr, &updatedStr); err != nil {
		return PageACL{}, err
	}
	if createdBy.Valid {
		v := createdBy.String
		g.CreatedBy = &v
	}
	if t, err := parseTime(createdStr); err == nil {
		g.CreatedAt = t
	}
	if t, err := parseTime(updatedStr); err == nil {
		g.UpdatedAt = t
	}
	return g, nil
}

func scanShareLink(row rowScanner) (ShareLink, error) {
	var sl ShareLink
	var pageID, tokenHash, passHash, expStr, revStr, lastUsedStr sql.NullString
	var maxUses sql.NullInt64
	var allowIdx int
	var createdStr string
	if err := row.Scan(&sl.ID, &sl.WorkspaceID, &pageID, &sl.Kind, &sl.Slug, &tokenHash, &sl.Role, &passHash, &allowIdx, &maxUses, &sl.UseCount, &expStr, &revStr, &sl.CreatedBy, &createdStr, &lastUsedStr); err != nil {
		return ShareLink{}, err
	}
	sl.AllowIndex = allowIdx == 1
	if pageID.Valid {
		v := pageID.String
		sl.PageID = &v
	}
	if tokenHash.Valid {
		v := tokenHash.String
		sl.TokenHash = &v
	}
	if passHash.Valid {
		v := passHash.String
		sl.PasswordHash = &v
	}
	if maxUses.Valid {
		v := int(maxUses.Int64)
		sl.MaxUses = &v
	}
	if expStr.Valid {
		if t, err := parseTime(expStr.String); err == nil {
			sl.ExpiresAt = &t
		}
	}
	if revStr.Valid {
		if t, err := parseTime(revStr.String); err == nil {
			sl.RevokedAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		sl.CreatedAt = t
	}
	if lastUsedStr.Valid {
		if t, err := parseTime(lastUsedStr.String); err == nil {
			sl.LastUsedAt = &t
		}
	}
	return sl, nil
}

func scanWorkspaceInvite(row rowScanner) (WorkspaceInvite, error) {
	var inv WorkspaceInvite
	var tsID, tsRole, pageID, pageRole, accStr, revStr sql.NullString
	var expStr, createdStr string
	if err := row.Scan(&inv.ID, &inv.WorkspaceID, &inv.Email, &inv.WorkspaceRole, &tsID, &tsRole, &pageID, &pageRole, &inv.TokenHash, &inv.InvitedBy, &expStr, &accStr, &revStr, &createdStr); err != nil {
		return WorkspaceInvite{}, err
	}
	if tsID.Valid {
		v := tsID.String
		inv.TeamspaceID = &v
	}
	if tsRole.Valid {
		v := tsRole.String
		inv.TeamspaceRole = &v
	}
	if pageID.Valid {
		v := pageID.String
		inv.PageID = &v
	}
	if pageRole.Valid {
		v := pageRole.String
		inv.PageRole = &v
	}
	if t, err := parseTime(expStr); err == nil {
		inv.ExpiresAt = t
	}
	if accStr.Valid {
		if t, err := parseTime(accStr.String); err == nil {
			inv.AcceptedAt = &t
		}
	}
	if revStr.Valid {
		if t, err := parseTime(revStr.String); err == nil {
			inv.RevokedAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		inv.CreatedAt = t
	}
	return inv, nil
}

func scanAccessRequest(row rowScanner) (AccessRequest, error) {
	var ar AccessRequest
	var decBy, decAt sql.NullString
	var createdStr string
	if err := row.Scan(&ar.ID, &ar.WorkspaceID, &ar.PageID, &ar.RequesterID, &ar.DesiredRole, &ar.Status, &decBy, &decAt, &createdStr); err != nil {
		return AccessRequest{}, err
	}
	if decBy.Valid {
		v := decBy.String
		ar.DecidedBy = &v
	}
	if decAt.Valid {
		if t, err := parseTime(decAt.String); err == nil {
			ar.DecidedAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		ar.CreatedAt = t
	}
	return ar, nil
}

func scanNotification(row rowScanner) (Notification, error) {
	var n Notification
	var actorID, pageID, threadID, commentID, arID, readStr, expStr sql.NullString
	var isMention int
	var createdStr string
	if err := row.Scan(&n.ID, &n.WorkspaceID, &n.UserID, &n.Type, &actorID, &pageID, &threadID, &commentID, &arID, &isMention, &n.Payload, &readStr, &createdStr, &expStr); err != nil {
		return Notification{}, err
	}
	n.IsMention = isMention == 1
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
	if readStr.Valid {
		if t, err := parseTime(readStr.String); err == nil {
			n.ReadAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		n.CreatedAt = t
	}
	if expStr.Valid {
		if t, err := parseTime(expStr.String); err == nil {
			n.ExpiresAt = &t
		}
	}
	return n, nil
}

func scanFileRecord(row rowScanner) (FileRecord, error) {
	var f FileRecord
	var pageID, blockID, delStr sql.NullString
	var width, height sql.NullInt64
	var createdStr string
	if err := row.Scan(&f.ID, &f.WorkspaceID, &pageID, &blockID, &f.UploaderID, &f.Name, &f.MIME, &f.SizeBytes, &f.SHA256, &f.StorageKey, &width, &height, &f.Status, &createdStr, &delStr); err != nil {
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
	if t, err := parseTime(createdStr); err == nil {
		f.CreatedAt = t
	}
	if delStr.Valid {
		if t, err := parseTime(delStr.String); err == nil {
			f.DeletedAt = &t
		}
	}
	return f, nil
}

func nullIntPtr(v *int) any {
	if v == nil {
		return nil
	}
	return *v
}
