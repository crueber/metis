package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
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
	nowStr := formatTime(now)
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
	}
	if _, err := tx.ExecContext(ctx, `INSERT INTO workspace (id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		ws.ID, ws.Slug, ws.Name, ws.Plan, ws.ACLEpoch, ws.TreeVersion, ws.Settings, nowStr, nowStr); err != nil {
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
	query := `SELECT id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at, deleted_at
		FROM workspace WHERE slug = ? AND deleted_at IS NULL;`
	ws, err := scanWorkspace(s.reader.QueryRowContext(ctx, query, slug))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	return ws, err
}

func (s *Store) GetWorkspaceByID(ctx context.Context, id string) (Workspace, error) {
	query := `SELECT id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at, deleted_at
		FROM workspace WHERE id = ? AND deleted_at IS NULL;`
	ws, err := scanWorkspace(s.reader.QueryRowContext(ctx, query, id))
	if errors.Is(err, sql.ErrNoRows) {
		return Workspace{}, ErrNotFound
	}
	return ws, err
}

func (s *Store) ListUserWorkspaces(ctx context.Context, userID string) ([]Workspace, error) {
	query := `SELECT w.id, w.slug, w.name, w.plan, w.acl_epoch, w.tree_version, w.settings, w.created_at, w.updated_at, w.deleted_at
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
		cur, err := scanWorkspace(tx.QueryRowContext(ctx, `SELECT id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at, deleted_at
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

// UpdateMembershipRole updates a workspace or teamspace membership role, refusing to demote the sole workspace owner.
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
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID); err != nil {
			return err
		}

		cur.Role = newRole
		cur.UpdatedAt = nowUTC
		updated = cur
		return nil
	})
	return updated, err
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
