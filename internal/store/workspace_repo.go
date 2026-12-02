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

type Teamspace struct {
	ID          string
	WorkspaceID string
	Slug        string
	Name        string
	Color       string
	Icon        *string
	DefaultRole string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	ArchivedAt  *time.Time
	DeletedAt   *time.Time
}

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

// CreateWorkspace atomically creates a workspace, owner membership, default "General" teamspace,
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
		ws, err = createWorkspaceTx(ctx, tx, slug, name, ownerUserID, now)
		return err
	})
	if err != nil {
		return Workspace{}, err
	}
	return ws, nil
}

func createWorkspaceTx(ctx context.Context, tx *sql.Tx, slug, name, ownerUserID string, now time.Time) (Workspace, error) {
	return createWorkspaceWithKindTx(ctx, tx, slug, name, ownerUserID, "private", now)
}

func createWorkspaceWithKindTx(ctx context.Context, tx *sql.Tx, slug, name, ownerUserID, kind string, now time.Time) (Workspace, error) {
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

	if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, created_at, updated_at)
		VALUES (?, ?, NULL, ?, 'owner', ?, ?);`,
		ids.New(), ws.ID, ownerUserID, nowStr, nowStr); err != nil {
		return Workspace{}, err
	}

	tsID := ids.New()
	if _, err := tx.ExecContext(ctx, `INSERT INTO teamspace (id, workspace_id, slug, name, color, default_role, created_at, updated_at)
		VALUES (?, ?, 'general', 'General', '#C25934', 'editor', ?, ?);`,
		tsID, ws.ID, nowStr, nowStr); err != nil {
		return Workspace{}, err
	}

	welcomeID := ids.New()
	welcomeTitle := "Welcome to " + name
	if _, err := tx.ExecContext(ctx, `INSERT INTO page (id, workspace_id, teamspace_id, kind, title, slug, depth, order_key, version, acl_epoch, created_by, updated_by, created_at, updated_at)
		VALUES (?, ?, ?, 'doc', ?, 'welcome', 0, 'V', 1, 1, ?, ?, ?, ?);`,
		welcomeID, ws.ID, tsID, welcomeTitle, ownerUserID, ownerUserID, nowStr, nowStr); err != nil {
		return Workspace{}, err
	}

	if _, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
		welcomeID, ws.ID, welcomeTitle); err != nil {
		return Workspace{}, err
	}

	if _, _, err := createCollectionTx(ctx, tx, now, CreateCollectionInput{
		WorkspaceID: ws.ID,
		TeamspaceID: &tsID,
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
		WHERE m.user_id = ? AND m.teamspace_id IS NULL AND w.deleted_at IS NULL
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
			WHERE m.workspace_id = ? AND m.user_id = session.user_id AND m.teamspace_id IS NULL AND w.deleted_at IS NULL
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
	query := `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
		FROM membership WHERE workspace_id = ? AND user_id = ? AND teamspace_id IS NULL;`
	m, err := scanMembership(s.reader.QueryRowContext(ctx, query, workspaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

// Teamspaces & memberships

func (s *Store) CreateTeamspace(ctx context.Context, workspaceID, slug, name, color, icon, defaultRole string) (Teamspace, error) {
	if strings.TrimSpace(name) == "" {
		return Teamspace{}, errors.New("teamspace name is required")
	}
	if slug == "" {
		slug = normalizeSlug(name, "teamspace")
	} else {
		slug = normalizeSlug(slug, "teamspace")
	}
	if color == "" {
		color = "#C25934"
	}
	if defaultRole == "" {
		defaultRole = "viewer"
	}

	var ts Teamspace
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)
		finalSlug, err := uniqueTeamspaceSlugTx(ctx, tx, workspaceID, slug)
		if err != nil {
			return err
		}

		ts = Teamspace{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			Slug:        finalSlug,
			Name:        strings.TrimSpace(name),
			Color:       color,
			DefaultRole: defaultRole,
			CreatedAt:   now,
			UpdatedAt:   now,
		}
		if icon != "" {
			ic := icon
			ts.Icon = &ic
		}

		if _, err := tx.ExecContext(ctx, `INSERT INTO teamspace (id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			ts.ID, ts.WorkspaceID, ts.Slug, ts.Name, ts.Color, nullStringPtr(ts.Icon), ts.DefaultRole, nowStr, nowStr); err != nil {
			return err
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		return err
	})
	return ts, err
}

func uniqueTeamspaceSlugTx(ctx context.Context, tx *sql.Tx, workspaceID, base string) (string, error) {
	candidate := base
	for i := 2; i < 1000; i++ {
		var exists int
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM teamspace WHERE workspace_id = ? AND slug = ?;`, workspaceID, candidate).Scan(&exists)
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

func (s *Store) ListTeamspaces(ctx context.Context, workspaceID string, includeArchived bool) ([]Teamspace, error) {
	var query string
	if includeArchived {
		query = `SELECT id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at, archived_at, deleted_at
			FROM teamspace WHERE workspace_id = ? AND deleted_at IS NULL ORDER BY created_at ASC, name ASC;`
	} else {
		query = `SELECT id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at, archived_at, deleted_at
			FROM teamspace WHERE workspace_id = ? AND deleted_at IS NULL AND archived_at IS NULL ORDER BY created_at ASC, name ASC;`
	}
	rows, err := s.reader.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []Teamspace
	for rows.Next() {
		ts, err := scanTeamspace(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, ts)
	}
	return out, rows.Err()
}

func (s *Store) GetTeamspaceBySlug(ctx context.Context, workspaceID, slug string) (Teamspace, error) {
	query := `SELECT id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at, archived_at, deleted_at
		FROM teamspace WHERE workspace_id = ? AND slug = ? AND deleted_at IS NULL;`
	ts, err := scanTeamspace(s.reader.QueryRowContext(ctx, query, workspaceID, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Teamspace{}, ErrNotFound
	}
	return ts, err
}

func (s *Store) GetTeamspaceByID(ctx context.Context, workspaceID, teamspaceID string) (Teamspace, error) {
	query := `SELECT id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at, archived_at, deleted_at
		FROM teamspace WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`
	ts, err := scanTeamspace(s.reader.QueryRowContext(ctx, query, workspaceID, teamspaceID))
	if errors.Is(err, sql.ErrNoRows) {
		return Teamspace{}, ErrNotFound
	}
	return ts, err
}

func (s *Store) UpdateTeamspace(ctx context.Context, workspaceID, teamspaceID, name, color, icon, defaultRole string, now time.Time) (Teamspace, error) {
	var updated Teamspace
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanTeamspace(tx.QueryRowContext(ctx, `SELECT id, workspace_id, slug, name, color, icon, default_role, created_at, updated_at, archived_at, deleted_at
			FROM teamspace WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, teamspaceID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		roleChanged := false
		if strings.TrimSpace(name) != "" {
			cur.Name = strings.TrimSpace(name)
		}
		if strings.TrimSpace(color) != "" {
			cur.Color = strings.TrimSpace(color)
		}
		if icon != "" {
			ic := icon
			cur.Icon = &ic
		}
		if defaultRole != "" && defaultRole != cur.DefaultRole {
			cur.DefaultRole = defaultRole
			roleChanged = true
		}
		cur.UpdatedAt = now.UTC()
		nowStr := formatTime(cur.UpdatedAt)

		if _, err := tx.ExecContext(ctx, `UPDATE teamspace SET name = ?, color = ?, icon = ?, default_role = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`,
			cur.Name, cur.Color, nullStringPtr(cur.Icon), cur.DefaultRole, nowStr, workspaceID, teamspaceID); err != nil {
			return err
		}
		if roleChanged {
			if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
				return err
			}
		}
		updated = cur
		return nil
	})
	return updated, err
}

func (s *Store) ArchiveTeamspace(ctx context.Context, workspaceID, teamspaceID string, archived bool, now time.Time) error {
	nowStr := formatTime(now)
	var archivedVal any
	if archived {
		archivedVal = nowStr
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE teamspace SET archived_at = ?, updated_at = ? WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
			archivedVal, nowStr, workspaceID, teamspaceID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspace SET tree_version = tree_version + 1, acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		return err
	})
}

func (s *Store) GetTeamspaceMembership(ctx context.Context, workspaceID, teamspaceID, userID string) (Membership, error) {
	m, err := scanMembership(s.reader.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
		FROM membership WHERE workspace_id = ? AND teamspace_id = ? AND user_id = ?;`, workspaceID, teamspaceID, userID))
	if errors.Is(err, sql.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

func (s *Store) UpsertTeamspaceMembership(ctx context.Context, workspaceID, teamspaceID, userID, role string, invitedBy *string, now time.Time) (Membership, error) {
	var m Membership
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		existing, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND teamspace_id = ? AND user_id = ?;`, workspaceID, teamspaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			tsID := teamspaceID
			m = Membership{
				ID:          ids.New(),
				WorkspaceID: workspaceID,
				TeamspaceID: &tsID,
				UserID:      userID,
				Role:        role,
				InvitedBy:   invitedBy,
				CreatedAt:   nowUTC,
				UpdatedAt:   nowUTC,
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
				m.ID, m.WorkspaceID, teamspaceID, m.UserID, m.Role, nullStringPtr(m.InvitedBy), nowStr, nowStr); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			existing.Role = role
			existing.UpdatedAt = nowUTC
			if _, err := tx.ExecContext(ctx, `UPDATE membership SET role = ?, updated_at = ? WHERE id = ?;`, role, nowStr, existing.ID); err != nil {
				return err
			}
			m = existing
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		return err
	})
	return m, err
}

func (s *Store) ListWorkspaceMembers(ctx context.Context, workspaceID string) ([]WorkspaceMember, error) {
	query := `SELECT m.id, m.workspace_id, m.user_id, u.email, u.display_name, u.avatar_color, m.role, m.created_at, m.updated_at
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.teamspace_id IS NULL AND u.deactivated_at IS NULL
		ORDER BY CASE m.role WHEN 'owner' THEN 0 WHEN 'admin' THEN 1 WHEN 'member' THEN 2 ELSE 3 END, lower(u.display_name) ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []WorkspaceMember
	for rows.Next() {
		var wm WorkspaceMember
		var createdStr, updatedStr string
		if err := rows.Scan(&wm.MembershipID, &wm.WorkspaceID, &wm.UserID, &wm.Email, &wm.DisplayName, &wm.AvatarColor, &wm.Role, &createdStr, &updatedStr); err != nil {
			return nil, err
		}
		if t, err := parseTime(createdStr); err == nil {
			wm.CreatedAt = t
		}
		if t, err := parseTime(updatedStr); err == nil {
			wm.UpdatedAt = t
		}
		members = append(members, wm)
	}
	return members, rows.Err()
}

func (s *Store) ListTeamspaceMembers(ctx context.Context, workspaceID, teamspaceID string) ([]WorkspaceMember, error) {
	query := `SELECT m.id, m.workspace_id, m.user_id, u.email, u.display_name, u.avatar_color, m.role, m.created_at, m.updated_at
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.teamspace_id = ? AND u.deactivated_at IS NULL
		ORDER BY CASE m.role WHEN 'admin' THEN 0 WHEN 'editor' THEN 1 WHEN 'commenter' THEN 2 ELSE 3 END, lower(u.display_name) ASC;`
	rows, err := s.reader.QueryContext(ctx, query, workspaceID, teamspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var members []WorkspaceMember
	for rows.Next() {
		var wm WorkspaceMember
		var createdStr, updatedStr string
		if err := rows.Scan(&wm.MembershipID, &wm.WorkspaceID, &wm.UserID, &wm.Email, &wm.DisplayName, &wm.AvatarColor, &wm.Role, &createdStr, &updatedStr); err != nil {
			return nil, err
		}
		if t, err := parseTime(createdStr); err == nil {
			wm.CreatedAt = t
		}
		if t, err := parseTime(updatedStr); err == nil {
			wm.UpdatedAt = t
		}
		members = append(members, wm)
	}
	return members, rows.Err()
}

// UpdateMembershipRole updates a workspace or teamspace membership role, refusing to demote the sole workspace owner
// or create a second workspace owner (use TransferWorkspaceOwnership for ownership transfer).
func (s *Store) UpdateMembershipRole(ctx context.Context, workspaceID, membershipID, newRole string, now time.Time) (Membership, error) {
	var updated Membership
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if cur.TeamspaceID == nil && newRole == "owner" && cur.Role != "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND teamspace_id IS NULL AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount >= 1 {
				return fmt.Errorf("%w: workspace already has an owner; use ownership transfer", ErrConflict)
			}
		}

		if cur.TeamspaceID == nil && cur.Role == "owner" && newRole != "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND teamspace_id IS NULL AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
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
		fromMem, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND user_id = ? AND teamspace_id IS NULL;`, workspaceID, fromUserID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if fromMem.Role != "owner" {
			return fmt.Errorf("%w: caller is not the workspace owner", ErrConflict)
		}

		toMem, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND user_id = ? AND teamspace_id IS NULL;`, workspaceID, toUserID))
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

// CountTeamspaceMembers returns active member counts keyed by teamspace_id for a workspace.
func (s *Store) CountTeamspaceMembers(ctx context.Context, workspaceID string) (map[string]int, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT m.teamspace_id, COUNT(*)
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE m.workspace_id = ? AND m.teamspace_id IS NOT NULL AND u.deactivated_at IS NULL
		GROUP BY m.teamspace_id;`, workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string]int)
	for rows.Next() {
		var tsID string
		var cnt int
		if err := rows.Scan(&tsID, &cnt); err != nil {
			return nil, err
		}
		out[tsID] = cnt
	}
	return out, rows.Err()
}

// UserWorkspaceACLSnapshot holds all per-user ACL inputs for a workspace loaded in a single SQL round-trip.
type UserWorkspaceACLSnapshot struct {
	WorkspaceID         string
	UserID              string
	UserDisabled        bool
	UserIsInstanceAdmin bool
	UserOIDCTier        string
	TeamspacesByID      map[string]Teamspace
	TeamspaceRoles      map[string]string
	PageGrants          map[string]string
}

// WorkspaceBundle holds everything resolveWorkspace and per-request ACL batching need in 1 SQL query.
type WorkspaceBundle struct {
	Workspace     Workspace
	Workspaces    []Workspace
	Membership    Membership
	Prefs         UserPreferences
	DisplayName   string
	EmailVerified bool
	Teamspaces    []Teamspace
	SidebarPages  []Page
	ACLSnapshot   UserWorkspaceACLSnapshot
}

// ResolveWorkspaceBundle loads workspaces, active membership, user preferences/status,
// workspace teamspaces, live sidebar pages, and the user's teamspace roles + page_acl grants in 1 SQL query.
func (s *Store) ResolveWorkspaceBundle(ctx context.Context, userID, wsSlug string) (WorkspaceBundle, error) {
	const q = `
		WITH target_ws AS (
			SELECT w.id, m.id AS mem_id FROM workspace w
			JOIN membership m ON m.workspace_id = w.id AND m.teamspace_id IS NULL AND m.user_id = ?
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
		JOIN membership m ON m.workspace_id = w.id AND m.teamspace_id IS NULL AND m.user_id = ?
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
		SELECT 'ts',
			json_object(
				'id', t.id, 'workspace_id', t.workspace_id, 'slug', t.slug, 'name', t.name,
				'color', t.color, 'icon', t.icon, 'default_role', t.default_role,
				'created_at', t.created_at, 'updated_at', t.updated_at,
				'archived_at', t.archived_at, 'deleted_at', t.deleted_at
			)
		FROM teamspace t
		WHERE t.workspace_id = (SELECT id FROM target_ws) AND t.deleted_at IS NULL
		UNION ALL
		SELECT 'ts_mem',
			json_object('ts_id', m.teamspace_id, 'role', m.role)
		FROM membership m
		WHERE m.workspace_id = (SELECT id FROM target_ws) AND m.user_id = ? AND m.teamspace_id IS NOT NULL
		UNION ALL
		SELECT 'page_acl',
			json_object('page_id', pa.page_id, 'role', pa.role)
		FROM page_acl pa
		WHERE pa.workspace_id = (SELECT id FROM target_ws) AND pa.user_id = ?
		UNION ALL
		SELECT 'page',
			json_object(
				'id', p.id, 'workspace_id', p.workspace_id, 'teamspace_id', p.teamspace_id,
				'parent_page_id', p.parent_page_id, 'collection_id', p.collection_id,
				'owner_member_id', p.owner_member_id, 'general_role', p.general_role,
				'kind', p.kind, 'title', p.title, 'icon', p.icon, 'slug', p.slug,
				'depth', p.depth, 'restricted', p.restricted, 'edit_protected', p.edit_protected, 'protect_managers', p.protect_managers, 'row_number', p.row_number,
				'order_key', p.order_key, 'version', p.version, 'acl_epoch', p.acl_epoch,
				'created_by', p.created_by, 'updated_by', p.updated_by,
				'created_at', p.created_at, 'updated_at', p.updated_at
			)
		FROM page p
		WHERE p.workspace_id = (SELECT id FROM target_ws)
		  AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row'
		  AND (p.owner_member_id IS NULL OR p.owner_member_id = (SELECT mem_id FROM target_ws));`

	rows, err := s.reader.QueryContext(ctx, q, userID, wsSlug, userID, userID, userID, userID)
	if err != nil {
		return WorkspaceBundle{}, err
	}
	defer rows.Close()

	bundle := WorkspaceBundle{
		Prefs: UserPreferences{
			Theme:             "light",
			Density:           "compact",
			CollapsedSections: map[string]bool{},
		},
		ACLSnapshot: UserWorkspaceACLSnapshot{
			UserID:         userID,
			TeamspacesByID: make(map[string]Teamspace),
			TeamspaceRoles: make(map[string]string),
			PageGrants:     make(map[string]string),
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
		case "ts":
			var rec struct {
				ID          string  `json:"id"`
				WorkspaceID string  `json:"workspace_id"`
				Slug        string  `json:"slug"`
				Name        string  `json:"name"`
				Color       string  `json:"color"`
				Icon        *string `json:"icon"`
				DefaultRole string  `json:"default_role"`
				CreatedAt   string  `json:"created_at"`
				UpdatedAt   string  `json:"updated_at"`
				ArchivedAt  *string `json:"archived_at"`
				DeletedAt   *string `json:"deleted_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				ts := Teamspace{
					ID:          rec.ID,
					WorkspaceID: rec.WorkspaceID,
					Slug:        rec.Slug,
					Name:        rec.Name,
					Color:       rec.Color,
					Icon:        rec.Icon,
					DefaultRole: rec.DefaultRole,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					ts.CreatedAt = t
				}
				if t, perr := parseTime(rec.UpdatedAt); perr == nil {
					ts.UpdatedAt = t
				}
				if rec.ArchivedAt != nil {
					if t, perr := parseTime(*rec.ArchivedAt); perr == nil {
						ts.ArchivedAt = &t
					}
				}
				if rec.DeletedAt != nil {
					if t, perr := parseTime(*rec.DeletedAt); perr == nil {
						ts.DeletedAt = &t
					}
				}
				bundle.ACLSnapshot.TeamspacesByID[ts.ID] = ts
				if ts.ArchivedAt == nil {
					bundle.Teamspaces = append(bundle.Teamspaces, ts)
				}
			}
		case "ts_mem":
			var rec struct {
				TSID string `json:"ts_id"`
				Role string `json:"role"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil && rec.TSID != "" {
				bundle.ACLSnapshot.TeamspaceRoles[rec.TSID] = rec.Role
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
				TeamspaceID     *string `json:"teamspace_id"`
				ParentPageID    *string `json:"parent_page_id"`
				CollectionID    *string `json:"collection_id"`
				OwnerMemberID   *string `json:"owner_member_id"`
				GeneralRole     *string `json:"general_role"`
				Kind            string  `json:"kind"`
				Title           string  `json:"title"`
				Icon            *string `json:"icon"`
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
					TeamspaceID:     rec.TeamspaceID,
					ParentPageID:    rec.ParentPageID,
					CollectionID:    rec.CollectionID,
					OwnerMemberID:   rec.OwnerMemberID,
					GeneralRole:     rec.GeneralRole,
					Kind:            rec.Kind,
					Title:           rec.Title,
					Icon:            rec.Icon,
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
	sort.Slice(bundle.Teamspaces, func(i, j int) bool {
		if bundle.Teamspaces[i].CreatedAt.Equal(bundle.Teamspaces[j].CreatedAt) {
			return bundle.Teamspaces[i].ID < bundle.Teamspaces[j].ID
		}
		return bundle.Teamspaces[i].CreatedAt.Before(bundle.Teamspaces[j].CreatedAt)
	})
	return bundle, nil
}

// RemoveMembership removes a workspace or teamspace membership, refusing to remove the sole workspace owner.
func (s *Store) RemoveMembership(ctx context.Context, workspaceID, membershipID string, now time.Time) error {
	nowStr := formatTime(now)
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		if cur.TeamspaceID == nil && cur.Role == "owner" {
			var ownerCount int
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM membership WHERE workspace_id = ? AND teamspace_id IS NULL AND role = 'owner';`, workspaceID).Scan(&ownerCount); err != nil {
				return err
			}
			if ownerCount <= 1 {
				return fmt.Errorf("%w: cannot remove sole workspace owner", ErrConflict)
			}
			// Removing from workspace also removes teamspace memberships in this workspace.
			if _, err := tx.ExecContext(ctx, `DELETE FROM membership WHERE workspace_id = ? AND user_id = ?;`, workspaceID, cur.UserID); err != nil {
				return err
			}
		} else {
			if _, err := tx.ExecContext(ctx, `DELETE FROM membership WHERE workspace_id = ? AND id = ?;`, workspaceID, membershipID); err != nil {
				return err
			}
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

func scanTeamspace(row rowScanner) (Teamspace, error) {
	var ts Teamspace
	var icon, archived, deleted sql.NullString
	var createdStr, updatedStr string

	if err := row.Scan(&ts.ID, &ts.WorkspaceID, &ts.Slug, &ts.Name, &ts.Color, &icon, &ts.DefaultRole, &createdStr, &updatedStr, &archived, &deleted); err != nil {
		return Teamspace{}, err
	}
	if icon.Valid {
		v := icon.String
		ts.Icon = &v
	}
	if t, err := parseTime(createdStr); err == nil {
		ts.CreatedAt = t
	}
	if t, err := parseTime(updatedStr); err == nil {
		ts.UpdatedAt = t
	}
	if archived.Valid {
		if t, err := parseTime(archived.String); err == nil {
			ts.ArchivedAt = &t
		}
	}
	if deleted.Valid {
		if t, err := parseTime(deleted.String); err == nil {
			ts.DeletedAt = &t
		}
	}
	return ts, nil
}

func isUniqueViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "UNIQUE constraint failed") || strings.Contains(msg, "SQLITE_CONSTRAINT_UNIQUE")
}

func isForeignKeyViolation(err error) bool {
	if err == nil {
		return false
	}
	msg := err.Error()
	return strings.Contains(msg, "FOREIGN KEY constraint failed") || strings.Contains(msg, "SQLITE_CONSTRAINT_FOREIGNKEY")
}
