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

	"git.packden.us/crueber/metis/internal/ids"
)

type WorkspaceMember struct {
	MembershipID string
	WorkspaceID  string
	UserID       string
	Email        string
	DisplayName  string
	AvatarColor  string
	Role         string
	CreatedAt    time.Time
	UpdatedAt    time.Time
}

// CreateWorkspace atomically creates a workspace, owner membership,
// an initial welcome page, and a default "Task Tracker" collection.
func (s *Store) CreateWorkspace(ctx context.Context, slug, name, ownerUserID string) (Workspace, error) {
	var ws Workspace
	slug = normalizeSlug(slug, "workspace")
	if len(slug) < 2 {
		slug = slug + "-ws"
	}

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		var err error
		ws, err = s.createWorkspaceTx(ctx, tx, slug, name, ownerUserID, now)
		return err
	})
	if err != nil {
		return Workspace{}, err
	}
	return ws, nil
}

func (s *Store) createWorkspaceTx(ctx context.Context, tx *sql.Tx, slug, name, ownerUserID string, now time.Time) (Workspace, error) {
	return s.createWorkspaceWithKindTx(ctx, tx, slug, name, ownerUserID, "private", now)
}

func (s *Store) createWorkspaceWithKindTx(ctx context.Context, tx *sql.Tx, slug, name, ownerUserID, kind string, now time.Time) (Workspace, error) {
	if kind == "" {
		kind = "private"
	}
	nowStr := formatTime(now)
	ownerCopy := ownerUserID
	ws := Workspace{
		ID:          ids.New(),
		Slug:        slug,
		Name:        name,
		Plan:        "standard",
		ACLEpoch:    1,
		TreeVersion: 1,
		Settings:    "{}",
		CreatedAt:   now,
		UpdatedAt:   now,
		Kind:        kind,
		OwnerUserID: &ownerCopy,
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspace (id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at, kind, owner_user_id)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		ws.ID, ws.Slug, ws.Name, ws.Plan, ws.ACLEpoch, ws.TreeVersion, ws.Settings, nowStr, nowStr, ws.Kind, ownerUserID); err != nil {
		if isUniqueViolation(err) {
			return Workspace{}, fmt.Errorf("%w: workspace slug %q already exists", ErrConflict, slug)
		}
		return Workspace{}, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, user_id, role, created_at, updated_at)
		VALUES (?, ?, ?, 'owner', ?, ?);`,
		ids.New(), ws.ID, ownerUserID, nowStr, nowStr); err != nil {
		return Workspace{}, err
	}

	welcomeID := ids.New()
	welcomeTitle := "Welcome to " + name
	if _, err := tx.ExecContext(ctx, `INSERT INTO page (id, workspace_id, kind, title, slug, depth, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, 'doc', ?, 'welcome', 0, 'V', 1, 1, ?, ?, ?, ?);`,
		welcomeID, ws.ID, welcomeTitle, ownerUserID, ownerUserID, nowStr, nowStr); err != nil {
		return Workspace{}, err
	}

	if !s.isPostgres() {
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
			welcomeID, ws.ID, welcomeTitle); err != nil {
			return Workspace{}, err
		}
	} else {
		if _, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A') WHERE id = ?;`, welcomeID); err != nil {
			return Workspace{}, err
		}
	}

	if _, _, err := s.createCollectionTx(ctx, tx, now, CreateCollectionInput{
		WorkspaceID: ws.ID,
		Name:        "Task Tracker",
		RowIDPrefix: "MET",
		CreatedBy:   ownerUserID,
	}); err != nil {
		return Workspace{}, err
	}

	return ws, nil
}

func (s *Store) GetWorkspaceBySlug(ctx context.Context, slug string) (Workspace, error) {
	query := `SELECT ` + workspaceColumns + ` FROM workspace WHERE slug = ? AND deleted_at IS NULL;`
	ws, err := scanWorkspace(s.reader.QueryRowContext(ctx, query, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	return ws, err
}

func (s *Store) GetWorkspaceByID(ctx context.Context, id string) (Workspace, error) {
	query := `SELECT ` + workspaceColumns + ` FROM workspace WHERE id = ? AND deleted_at IS NULL;`
	ws, err := scanWorkspace(s.reader.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	return ws, err
}

func (s *Store) ListUserWorkspaces(ctx context.Context, userID string) ([]Workspace, error) {
	query := `SELECT w.id, w.slug, w.name, w.plan, w.acl_epoch, w.tree_version, w.settings, w.created_at, w.updated_at, w.deleted_at, w.kind, w.owner_user_id
		FROM workspace w
		JOIN membership m ON m.workspace_id = w.id
		WHERE m.user_id = ? AND w.deleted_at IS NULL
		ORDER BY w.created_at ASC;`
	rows, err := s.reader.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var workspaces []Workspace
	for rows.Next() {
		ws, err := scanWorkspace(rows)
		if err != nil {
			return nil, err
		}
		workspaces = append(workspaces, ws)
	}
	return workspaces, rows.Err()
}

func (s *Store) UpdateWorkspace(ctx context.Context, workspaceID, name, slug, settings string, now time.Time) (Workspace, error) {
	var updated Workspace
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT `+workspaceColumns+`
			FROM workspace WHERE id = ? AND deleted_at IS NULL;`, workspaceID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(name) != "" {
			cur.Name = strings.TrimSpace(name)
		}
		if strings.TrimSpace(slug) != "" {
			cur.Slug = normalizeSlug(slug, cur.Slug)
		}
		if strings.TrimSpace(settings) != "" {
			cur.Settings = settings
		}
		cur.UpdatedAt = now.UTC()

		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET name = ?, slug = ?, settings = ?, updated_at = ? WHERE id = ?;`,
			cur.Name, cur.Slug, cur.Settings, formatTime(cur.UpdatedAt), cur.ID); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: workspace slug already in use", ErrConflict)
			}
			return err
		}
		updated = cur
		return nil
	})
	return updated, err
}

func (s *Store) DeleteWorkspaceSoft(ctx context.Context, workspaceID string, now time.Time) error {
	nowStr := formatTime(now)
	res, err := s.writer.ExecContext(ctx, `UPDATE workspace SET deleted_at = ?, updated_at = ?, acl_epoch = acl_epoch + 1 WHERE id = ? AND deleted_at IS NULL;`,
		nowStr, nowStr, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) SetSessionActiveWorkspace(ctx context.Context, sessionID, workspaceID string) error {
	res, err := s.writer.ExecContext(ctx, `UPDATE session SET active_workspace_id = ?
		WHERE id = ? AND revoked_at IS NULL AND EXISTS (
			SELECT 1 FROM membership m
			JOIN workspace w ON w.id = m.workspace_id
			WHERE m.workspace_id = ? AND m.user_id = session.user_id AND w.deleted_at IS NULL
		);`, workspaceID, sessionID, workspaceID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) GetWorkspaceMembership(ctx context.Context, workspaceID, userID string) (Membership, error) {
	query := `SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
		FROM membership WHERE workspace_id = ? AND user_id = ?;`
	m, err := scanMembership(s.writer.QueryRowContext(ctx, query, workspaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

func (s *Store) ListWorkspaceMembers(ctx context.Context, workspaceID string) ([]WorkspaceMember, error) {
	query := `SELECT m.id, m.workspace_id, m.user_id, u.email, u.display_name, u.avatar_color, m.role, m.created_at, m.updated_at
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND u.deactivated_at IS NULL
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'member' THEN 2 ELSE 3 END, lower(u.display_name) ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []WorkspaceMember
	for rows.Next() {
		var wm WorkspaceMember
		var createdAt, updatedAt SQLTime
		if err := rows.Scan(&wm.MembershipID, &wm.WorkspaceID, &wm.UserID, &wm.Email, &wm.DisplayName, &wm.AvatarColor, &wm.Role, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		wm.CreatedAt = createdAt.Time()
		wm.UpdatedAt = updatedAt.Time()
		members = append(members, wm)
	}
	return members, rows.Err()
}

// UpdateMembershipRole updates a workspace membership role, refusing to demote the sole workspace owner
// or create a second workspace owner (use TransferWorkspaceOwnership for ownership transfer).
func (s *Store) UpdateMembershipRole(ctx context.Context, workspaceID, membershipID, newRole string, now time.Time) (Membership, error) {
	var updated Membership
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if newRole == "owner" && cur.Role != "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount >= 1 {
				return fmt.Errorf("%w: workspace already has an owner; use ownership transfer", ErrConflict)
			}
		}

		if cur.Role == "owner" && newRole != "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return fmt.Errorf("%w: cannot demote sole workspace owner", ErrConflict)
			}
		}

		if _, err := tx.ExecContext(ctx, `UPDATE membership SET role = ?, updated_at = ? WHERE id = ?;`, newRole, nowStr, cur.ID); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: workspace already has an owner", ErrConflict)
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_user SET session_version = session_version + 1 WHERE id = ?;`, cur.UserID); err != nil {
			return err
		}

		cur.Role = newRole
		cur.UpdatedAt = nowUTC
		updated = cur
		return nil
	})
	return updated, err
}

// TransferWorkspaceOwnership atomically demotes fromUserID from owner to admin and promotes toUserID to owner.
func (s *Store) TransferWorkspaceOwnership(ctx context.Context, workspaceID, fromUserID, toUserID string, now time.Time) error {
	if fromUserID == "" || toUserID == "" || fromUserID == toUserID {
		return fmt.Errorf("%w: invalid ownership transfer target", ErrConflict)
	}
	nowStr := formatTime(now.UTC())
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		fromMem, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND user_id = ?;`, workspaceID, fromUserID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if fromMem.Role != "owner" {
			return fmt.Errorf("%w: caller is not the workspace owner", ErrConflict)
		}

		toMem, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND user_id = ?;`, workspaceID, toUserID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if toMem.Role == "guest" {
			return fmt.Errorf("%w: cannot transfer workspace ownership to a guest", ErrConflict)
		}

		// Demote current owner first so the unique single-owner partial index is never violated.
		if _, err := tx.ExecContext(ctx, `UPDATE membership SET role = 'admin', updated_at = ? WHERE id = ?;`, nowStr, fromMem.ID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE membership SET role = 'owner', updated_at = ? WHERE id = ?;`, nowStr, toMem.ID); err != nil {
			if isUniqueViolation(err) {
				return fmt.Errorf("%w: workspace already has an owner", ErrConflict)
			}
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}
		return nil
	})
}

// UserWorkspaceACLSnapshot holds all per-user ACL inputs for a workspace loaded in a single SQL round-trip.
type UserWorkspaceACLSnapshot struct {
	WorkspaceID         string
	UserID              string
	UserDisabled        bool
	UserIsInstanceAdmin bool
	UserOIDCTier        string
	PageGrants          map[string]string
}

// WorkspaceBundle holds everything resolveWorkspace and per-request ACL batching need in 1 SQL query.
type WorkspaceBundle struct {
	Workspace        Workspace
	Workspaces       []Workspace
	WorkspaceRoles   map[string]string
	Membership       Membership
	Prefs            UserPreferences
	DisplayName      string
	EmailVerified    bool
	SidebarPages     []Page
	SidebarTruncated bool
	ACLSnapshot      UserWorkspaceACLSnapshot
}

// ResolveWorkspaceBundle loads workspaces, active membership, user preferences/status,
// live sidebar pages (bounded at DefaultSidebarInlineLimit), and page_acl grants in 1 SQL query.
func (s *Store) ResolveWorkspaceBundle(ctx context.Context, userID, wsSlug string) (WorkspaceBundle, error) {
	if s.isPostgres() {
		return s.resolveWorkspaceBundlePostgres(ctx, userID, wsSlug)
	}

	const q = `
		WITH target_ws AS (
			SELECT w.id, m.id AS mem_id FROM workspace w
			JOIN membership m ON m.workspace_id = w.id AND m.user_id = ?
			WHERE w.slug = ? AND w.deleted_at IS NULL
			LIMIT 1
		)
		SELECT 'ws' AS kind,
			json_object(
				'id', w.id, 'slug', w.slug, 'name', w.name, 'plan', w.plan,
				'kind', w.kind, 'owner_user_id', w.owner_user_id,
				'acl_epoch', w.acl_epoch, 'tree_version', w.tree_version, 'settings', w.settings,
				'created_at', w.created_at, 'updated_at', w.updated_at,
				'mem_id', m.id, 'mem_role', m.role, 'mem_invited_by', m.invited_by,
				'mem_created_at', m.created_at, 'mem_updated_at', m.updated_at
			) AS payload
		FROM workspace w
		JOIN membership m ON m.workspace_id = w.id AND m.user_id = ?
		WHERE w.deleted_at IS NULL
		UNION ALL
		SELECT 'user',
			json_object(
				'display_name', u.display_name,
				'email_verified', CASE WHEN u.email_verified_at IS NOT NULL THEN 1 ELSE 0 END,
				'disabled', CASE WHEN u.deactivated_at IS NOT NULL THEN 1 ELSE 0 END,
				'is_instance_admin', CASE WHEN u.is_instance_admin = 1 AND u.oidc_issuer IS NOT NULL AND u.oidc_tier = 'metis_admin' THEN 1 ELSE 0 END,
				'oidc_tier', u.oidc_tier,
				'prefs', u.preferences
			)
		FROM app_user u
		WHERE u.id = ?
		UNION ALL
		SELECT 'page_acl',
			json_object('page_id', pa.page_id, 'role', pa.role)
		FROM page_acl pa
		WHERE pa.workspace_id = (SELECT id FROM target_ws) AND pa.user_id = ?
		UNION ALL
		SELECT 'page', payload FROM (
			SELECT json_object(
				'id', p.id, 'workspace_id', p.workspace_id,
				'parent_page_id', p.parent_page_id, 'collection_id', p.collection_id,
				'owner_member_id', p.owner_member_id, 'general_role', p.general_role,
				'kind', p.kind, 'title', p.title, 'icon', p.icon, 'cover', p.cover, 'slug', p.slug,
				'depth', p.depth, 'restricted', p.restricted, 'edit_protected', p.edit_protected, 'protect_managers', p.protect_managers, 'row_number', p.row_number,
				'order_key', p.order_key, 'version', p.version, 'acl_epoch', p.acl_epoch,
				'created_by', p.created_by, 'updated_by', p.updated_by,
				'created_at', p.created_at, 'updated_at', p.updated_at
			) AS payload
			FROM page p
			WHERE p.workspace_id = (SELECT id FROM target_ws)
			  AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row'
			  AND (p.owner_member_id IS NULL OR p.owner_member_id = (SELECT mem_id FROM target_ws))
			ORDER BY p.depth ASC, p.parent_page_id ASC, p.order_key ASC, p.id ASC
			LIMIT ?
		);`

	rows, err := s.reader.QueryContext(ctx, q, userID, wsSlug, userID, userID, userID, DefaultSidebarInlineLimit+1)
	if err != nil {
		return WorkspaceBundle{}, err
	}
	defer rows.Close()

	bundle := WorkspaceBundle{
		WorkspaceRoles: make(map[string]string),
		Prefs: UserPreferences{
			Theme:             "light",
			Density:           "compact",
			CollapsedSections: map[string]bool{},
		},
		ACLSnapshot: UserWorkspaceACLSnapshot{
			UserID:     userID,
			PageGrants: make(map[string]string),
		},
	}

	foundWS := false
	for rows.Next() {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return WorkspaceBundle{}, err
		}
		switch kind {
		case "ws":
			var rec struct {
				ID           string  `json:"id"`
				Slug         string  `json:"slug"`
				Name         string  `json:"name"`
				Plan         string  `json:"plan"`
				Kind         string  `json:"kind"`
				OwnerUserID  *string `json:"owner_user_id"`
				ACLEpoch     int     `json:"acl_epoch"`
				TreeVersion  int     `json:"tree_version"`
				Settings     string  `json:"settings"`
				CreatedAt    string  `json:"created_at"`
				UpdatedAt    string  `json:"updated_at"`
				MemID        string  `json:"mem_id"`
				MemRole      string  `json:"mem_role"`
				MemInvitedBy *string `json:"mem_invited_by"`
				MemCreatedAt string  `json:"mem_created_at"`
				MemUpdatedAt string  `json:"mem_updated_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return WorkspaceBundle{}, err
			}
			ws := Workspace{
				ID:          rec.ID,
				Slug:        rec.Slug,
				Name:        rec.Name,
				Plan:        rec.Plan,
				Kind:        rec.Kind,
				OwnerUserID: rec.OwnerUserID,
				ACLEpoch:    rec.ACLEpoch,
				TreeVersion: rec.TreeVersion,
				Settings:    rec.Settings,
			}
			if t, perr := parseTime(rec.CreatedAt); perr == nil {
				ws.CreatedAt = t
			}
			if t, perr := parseTime(rec.UpdatedAt); perr == nil {
				ws.UpdatedAt = t
			}
			bundle.Workspaces = append(bundle.Workspaces, ws)
			bundle.WorkspaceRoles[ws.ID] = rec.MemRole
			if ws.Slug == wsSlug {
				foundWS = true
				bundle.Workspace = ws
				bundle.ACLSnapshot.WorkspaceID = ws.ID
				mem := Membership{
					ID:          rec.MemID,
					WorkspaceID: ws.ID,
					UserID:      userID,
					Role:        rec.MemRole,
					InvitedBy:   rec.MemInvitedBy,
				}
				if t, perr := parseTime(rec.MemCreatedAt); perr == nil {
					mem.CreatedAt = t
				}
				if t, perr := parseTime(rec.MemUpdatedAt); perr == nil {
					mem.UpdatedAt = t
				}
				bundle.Membership = mem
			}
		case "user":
			var rec struct {
				DisplayName     string `json:"display_name"`
				EmailVerified   int    `json:"email_verified"`
				Disabled        int    `json:"disabled"`
				IsInstanceAdmin int    `json:"is_instance_admin"`
				OIDCTier        string `json:"oidc_tier"`
				Prefs           string `json:"prefs"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				bundle.DisplayName = rec.DisplayName
				bundle.EmailVerified = rec.EmailVerified == 1
				bundle.ACLSnapshot.UserDisabled = rec.Disabled == 1
				bundle.ACLSnapshot.UserIsInstanceAdmin = rec.IsInstanceAdmin == 1
				bundle.ACLSnapshot.UserOIDCTier = rec.OIDCTier
				bundle.Prefs = decodePreferences(rec.Prefs)
			}
		case "page_acl":
			var rec struct {
				PageID string `json:"page_id"`
				Role   string `json:"role"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil && rec.PageID != "" {
				bundle.ACLSnapshot.PageGrants[rec.PageID] = rec.Role
			}
		case "page":
			var rec struct {
				ID              string  `json:"id"`
				WorkspaceID     string  `json:"workspace_id"`
				ParentPageID    *string `json:"parent_page_id"`
				CollectionID    *string `json:"collection_id"`
				OwnerMemberID   *string `json:"owner_member_id"`
				GeneralRole     *string `json:"general_role"`
				Kind            string  `json:"kind"`
				Title           string  `json:"title"`
				Icon            *string `json:"icon"`
				Cover           *string `json:"cover"`
				Slug            string  `json:"slug"`
				Depth           int     `json:"depth"`
				Restricted      int     `json:"restricted"`
				EditProtected   int     `json:"edit_protected"`
				ProtectManagers int     `json:"protect_managers"`
				RowNumber       *int    `json:"row_number"`
				OrderKey        string  `json:"order_key"`
				Version         int     `json:"version"`
				ACLEpoch        int     `json:"acl_epoch"`
				CreatedBy       string  `json:"created_by"`
				UpdatedBy       string  `json:"updated_by"`
				CreatedAt       string  `json:"created_at"`
				UpdatedAt       string  `json:"updated_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				pg := Page{
					ID:              rec.ID,
					WorkspaceID:     rec.WorkspaceID,
					ParentPageID:    rec.ParentPageID,
					CollectionID:    rec.CollectionID,
					OwnerMemberID:   rec.OwnerMemberID,
					GeneralRole:     rec.GeneralRole,
					Kind:            rec.Kind,
					Title:           rec.Title,
					Icon:            rec.Icon,
					Cover:           rec.Cover,
					Slug:            rec.Slug,
					Depth:           rec.Depth,
					Restricted:      rec.Restricted == 1,
					EditProtected:   rec.EditProtected == 1,
					ProtectManagers: rec.ProtectManagers == 1,
					RowNumber:       rec.RowNumber,
					OrderKey:        rec.OrderKey,
					Version:         rec.Version,
					ACLEpoch:        rec.ACLEpoch,
					CreatedBy:       rec.CreatedBy,
					UpdatedBy:       rec.UpdatedBy,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					pg.CreatedAt = t
				}
				if t, perr := parseTime(rec.UpdatedAt); perr == nil {
					pg.UpdatedAt = t
				}
				bundle.SidebarPages = append(bundle.SidebarPages, pg)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return WorkspaceBundle{}, err
	}
	if !foundWS {
		return WorkspaceBundle{}, ErrNotFound
	}
	finalizeWorkspaceBundle(&bundle)
	return bundle, nil
}

func finalizeWorkspaceBundle(bundle *WorkspaceBundle) {
	if len(bundle.SidebarPages) > DefaultSidebarInlineLimit {
		bundle.SidebarTruncated = true
		bundle.SidebarPages = bundle.SidebarPages[:DefaultSidebarInlineLimit]
	}
	sort.Slice(bundle.SidebarPages, func(i, j int) bool {
		a, b := bundle.SidebarPages[i], bundle.SidebarPages[j]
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
	sort.Slice(bundle.Workspaces, func(i, j int) bool {
		if bundle.Workspaces[i].CreatedAt.Equal(bundle.Workspaces[j].CreatedAt) {
			return bundle.Workspaces[i].ID < bundle.Workspaces[j].ID
		}
		return bundle.Workspaces[i].CreatedAt.Before(bundle.Workspaces[j].CreatedAt)
	})
}

func (s *Store) resolveWorkspaceBundlePostgres(ctx context.Context, userID, wsSlug string) (WorkspaceBundle, error) {
	bundle := WorkspaceBundle{
		WorkspaceRoles: make(map[string]string),
		Prefs: UserPreferences{
			Theme:             "light",
			Density:           "compact",
			CollapsedSections: map[string]bool{},
		},
		ACLSnapshot: UserWorkspaceACLSnapshot{
			UserID:     userID,
			PageGrants: make(map[string]string),
		},
	}

	wsRows, err := s.reader.QueryContext(ctx, `
		SELECT w.id, w.slug, w.name, w.plan, w.kind, w.owner_user_id,
			w.acl_epoch, w.tree_version, w.settings::text, w.created_at, w.updated_at,
			m.id, m.role, m.invited_by, m.created_at, m.updated_at
		FROM workspace w
		JOIN membership m ON m.workspace_id = w.id AND m.user_id = ?
		WHERE w.deleted_at IS NULL
		ORDER BY w.created_at ASC, w.id ASC;`, userID)
	if err != nil {
		return WorkspaceBundle{}, err
	}
	defer wsRows.Close()

	foundWS := false
	for wsRows.Next() {
		var ws Workspace
		var ownerUserID, invitedBy sql.NullString
		var wsCreated, wsUpdated, memCreated, memUpdated SQLTime
		var memID, memRole string
		if err := wsRows.Scan(
			&ws.ID, &ws.Slug, &ws.Name, &ws.Plan, &ws.Kind, &ownerUserID,
			&ws.ACLEpoch, &ws.TreeVersion, &ws.Settings, &wsCreated, &wsUpdated,
			&memID, &memRole, &invitedBy, &memCreated, &memUpdated,
		); err != nil {
			return WorkspaceBundle{}, err
		}
		if ownerUserID.Valid {
			v := ownerUserID.String
			ws.OwnerUserID = &v
		}
		ws.CreatedAt = wsCreated.Time()
		ws.UpdatedAt = wsUpdated.Time()
		bundle.Workspaces = append(bundle.Workspaces, ws)
		bundle.WorkspaceRoles[ws.ID] = memRole

		if ws.Slug == wsSlug {
			foundWS = true
			bundle.Workspace = ws
			bundle.ACLSnapshot.WorkspaceID = ws.ID
			mem := Membership{
				ID:          memID,
				WorkspaceID: ws.ID,
				UserID:      userID,
				Role:        memRole,
				CreatedAt:   memCreated.Time(),
				UpdatedAt:   memUpdated.Time(),
			}
			if invitedBy.Valid {
				v := invitedBy.String
				mem.InvitedBy = &v
			}
			bundle.Membership = mem
		}
	}
	if err := wsRows.Err(); err != nil {
		return WorkspaceBundle{}, err
	}
	if !foundWS {
		return WorkspaceBundle{}, ErrNotFound
	}

	var (
		displayName     string
		emailVerified   SQLBool
		disabled        SQLBool
		isInstanceAdmin SQLBool
		oidcTier        string
		prefsRaw        string
	)
	uErr := s.reader.QueryRowContext(ctx, `
		SELECT u.display_name,
			(u.email_verified_at IS NOT NULL),
			(u.deactivated_at IS NOT NULL),
			(u.is_instance_admin AND u.oidc_issuer IS NOT NULL AND u.oidc_tier = 'metis_admin'),
			u.oidc_tier,
			u.preferences::text
		FROM app_user u
		WHERE u.id = ?;`, userID).Scan(
		&displayName, &emailVerified, &disabled, &isInstanceAdmin, &oidcTier, &prefsRaw,
	)
	if uErr == nil {
		bundle.DisplayName = displayName
		bundle.EmailVerified = bool(emailVerified)
		bundle.ACLSnapshot.UserDisabled = bool(disabled)
		bundle.ACLSnapshot.UserIsInstanceAdmin = bool(isInstanceAdmin)
		bundle.ACLSnapshot.UserOIDCTier = oidcTier
		bundle.Prefs = decodePreferences(prefsRaw)
	} else if !errors.Is(uErr, sql.ErrNoRows) {
		return WorkspaceBundle{}, uErr
	}

	aclRows, err := s.reader.QueryContext(ctx, `
		SELECT pa.page_id, pa.role
		FROM page_acl pa
		WHERE pa.workspace_id = ? AND pa.user_id = ?;`,
		bundle.Workspace.ID, userID)
	if err != nil {
		return WorkspaceBundle{}, err
	}
	defer aclRows.Close()
	for aclRows.Next() {
		var pageID, role string
		if err := aclRows.Scan(&pageID, &role); err != nil {
			return WorkspaceBundle{}, err
		}
		if pageID != "" {
			bundle.ACLSnapshot.PageGrants[pageID] = role
		}
	}
	if err := aclRows.Err(); err != nil {
		return WorkspaceBundle{}, err
	}

	pageRows, err := s.reader.QueryContext(ctx, `
		SELECT p.id, p.workspace_id, p.parent_page_id, p.collection_id,
			p.owner_member_id, p.general_role, p.kind, p.title, p.icon, p.cover, p.slug,
			p.depth, p.restricted, p.edit_protected, p.protect_managers, p.row_number,
			p.order_key, p.version, p.acl_epoch, p.created_by, p.updated_by,
			p.created_at, p.updated_at
		FROM page p
		WHERE p.workspace_id = ?
			AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind <> 'row'
			AND (p.owner_member_id IS NULL OR p.owner_member_id = ?)
		ORDER BY p.depth ASC, p.parent_page_id ASC NULLS FIRST, p.order_key ASC, p.id ASC
		LIMIT ?;`,
		bundle.Workspace.ID, bundle.Membership.ID, DefaultSidebarInlineLimit+1)
	if err != nil {
		return WorkspaceBundle{}, err
	}
	defer pageRows.Close()

	for pageRows.Next() {
		var pg Page
		var parentPageID, collectionID, ownerMemberID, generalRole, icon, cover sql.NullString
		var rowNum sql.NullInt64
		var restricted, editProtected, protectManagers SQLBool
		var createdAt, updatedAt SQLTime
		if err := pageRows.Scan(
			&pg.ID, &pg.WorkspaceID, &parentPageID, &collectionID,
			&ownerMemberID, &generalRole, &pg.Kind, &pg.Title, &icon, &cover, &pg.Slug,
			&pg.Depth, &restricted, &editProtected, &protectManagers, &rowNum,
			&pg.OrderKey, &pg.Version, &pg.ACLEpoch, &pg.CreatedBy, &pg.UpdatedBy,
			&createdAt, &updatedAt,
		); err != nil {
			return WorkspaceBundle{}, err
		}
		if parentPageID.Valid {
			v := parentPageID.String
			pg.ParentPageID = &v
		}
		if collectionID.Valid {
			v := collectionID.String
			pg.CollectionID = &v
		}
		if ownerMemberID.Valid {
			v := ownerMemberID.String
			pg.OwnerMemberID = &v
		}
		if generalRole.Valid {
			v := generalRole.String
			pg.GeneralRole = &v
		}
		if icon.Valid {
			v := icon.String
			pg.Icon = &v
		}
		if cover.Valid {
			v := cover.String
			pg.Cover = &v
		}
		if rowNum.Valid {
			v := int(rowNum.Int64)
			pg.RowNumber = &v
		}
		pg.Restricted = bool(restricted)
		pg.EditProtected = bool(editProtected)
		pg.ProtectManagers = bool(protectManagers)
		pg.CreatedAt = createdAt.Time()
		pg.UpdatedAt = updatedAt.Time()
		bundle.SidebarPages = append(bundle.SidebarPages, pg)
	}
	if err := pageRows.Err(); err != nil {
		return WorkspaceBundle{}, err
	}

	finalizeWorkspaceBundle(&bundle)
	return bundle, nil
}

// RemoveMembership removes a workspace membership, refusing to remove the sole workspace owner.
func (s *Store) RemoveMembership(ctx context.Context, workspaceID, membershipID string, now time.Time) error {
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if cur.Role == "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return fmt.Errorf("%w: cannot remove sole workspace owner", ErrConflict)
			}
		}

		if _, err := tx.ExecContext(ctx, `DELETE FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_user SET session_version = session_version + 1 WHERE id = ?;`, cur.UserID); err != nil {
			return err
		}
		return nil
	})
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") ||
		strings.Contains(msg, "SQLITE_CONSTRAINT_UNIQUE") ||
		strings.Contains(msg, "SQLSTATE 23505") ||
		strings.Contains(msg, "duplicate key value violates unique constraint")
}

func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "FOREIGN KEY constraint failed") ||
		strings.Contains(msg, "SQLITE_CONSTRAINT_FOREIGNKEY") ||
		strings.Contains(msg, "SQLSTATE 23503") ||
		strings.Contains(msg, "violates foreign key constraint")
}
