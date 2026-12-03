package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

const maxConcurrentSessions = 10

const (
	userColumns      = `id, email, password_hash, email_verified_at, display_name, avatar_color, timezone, preferences, is_instance_admin, session_version, last_seen_at, created_at, deactivated_at, oidc_issuer, oidc_subject, oidc_tier`
	userColumnsU     = `u.id, u.email, u.password_hash, u.email_verified_at, u.display_name, u.avatar_color, u.timezone, u.preferences, u.is_instance_admin, u.session_version, u.last_seen_at, u.created_at, u.deactivated_at, u.oidc_issuer, u.oidc_subject, u.oidc_tier`
	workspaceColumns = `id, slug, name, plan, acl_epoch, tree_version, settings, created_at, updated_at, deleted_at, kind, owner_user_id`
)

type User struct {
	ID              string
	Email           string
	PasswordHash    string
	EmailVerifiedAt *time.Time
	DisplayName     string
	AvatarColor     string
	Timezone        string
	Preferences     string
	IsInstanceAdmin bool
	SessionVersion  int
	LastSeenAt      *time.Time
	CreatedAt       time.Time
	DeactivatedAt   *time.Time
	OIDCIssuer      *string
	OIDCSubject     *string
	OIDCTier        string
}

type Session struct {
	ID                string
	UserID            string
	TokenHash         string
	ActiveWorkspaceID *string
	SessionVersion    int
	UserAgent         *string
	IP                *string
	CreatedAt         time.Time
	LastSeenAt        time.Time
	ExpiresAt         time.Time
	RevokedAt         *time.Time
}

type Workspace struct {
	ID          string
	Slug        string
	Name        string
	Plan        string
	ACLEpoch    int
	TreeVersion int
	Settings    string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
	Kind        string
	OwnerUserID *string
}

type Membership struct {
	ID          string
	WorkspaceID string
	UserID      string
	Role        string
	InvitedBy   *string
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

func (s *Store) CreateUser(ctx context.Context, email, passwordHash, displayName string, isInstanceAdmin bool) (User, error) {
	now := time.Now().UTC()
	nowStr := formatTime(now)
	u := User{
		ID:              ids.New(),
		Email:           email,
		PasswordHash:    passwordHash,
		DisplayName:     displayName,
		AvatarColor:     "#5B6068",
		Timezone:        "UTC",
		Preferences:     "{}",
		IsInstanceAdmin: isInstanceAdmin,
		SessionVersion:  1,
		CreatedAt:       now,
		OIDCTier:        "metis_user",
	}
	if isInstanceAdmin {
		u.OIDCTier = "metis_admin"
	}

	query := `INSERT INTO app_user (id, email, password_hash, display_name, avatar_color, timezone, preferences, is_instance_admin, session_version, created_at, oidc_tier)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
	if _, err := s.writer.ExecContext(ctx, query, u.ID, u.Email, nullString(u.PasswordHash), u.DisplayName, u.AvatarColor, u.Timezone, u.Preferences, s.boolParam(isInstanceAdmin), u.SessionVersion, nowStr, u.OIDCTier); err != nil {
		return User{}, err
	}
	return u, nil
}

func (s *Store) GetUserByEmail(ctx context.Context, email string) (User, error) {
	query := `SELECT ` + userColumns + ` FROM app_user WHERE lower(email) = lower(?);`
	return scanUser(s.reader.QueryRowContext(ctx, query, email))
}

func (s *Store) GetUserByID(ctx context.Context, id string) (User, error) {
	query := `SELECT ` + userColumns + ` FROM app_user WHERE id = ?;`
	return scanUser(s.writer.QueryRowContext(ctx, query, id))
}

func (s *Store) ListUsers(ctx context.Context, limit int) ([]User, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT `+userColumns+`
		FROM app_user WHERE deactivated_at IS NULL ORDER BY created_at ASC LIMIT ?;`, limit)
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

func (s *Store) VerifyUserEmail(ctx context.Context, userID string, now time.Time) error {
	res, err := s.writer.ExecContext(ctx, "UPDATE app_user SET email_verified_at = ? WHERE id = ? AND email_verified_at IS NULL;", formatTime(now), userID)
	if err != nil {
		return err
	}
	n, _ := res.RowsAffected()
	if n == 0 {
		// Check if user exists
		var exists int
		if err := s.reader.QueryRowContext(ctx, "SELECT 1 FROM app_user WHERE id = ?;", userID).Scan(&exists); err != nil {
			if errors.Is(err, sql.ErrNoRows) {
				return ErrNotFound
			}
			return err
		}
	}
	return nil
}

func (s *Store) UpdatePasswordHash(ctx context.Context, userID, newHash string) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE app_user SET password_hash = ?, session_version = session_version + 1 WHERE id = ?;", newHash, userID)
	return err
}

func (s *Store) UpdatePasswordHashInPlace(ctx context.Context, userID, newHash string) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE app_user SET password_hash = ? WHERE id = ?;", newHash, userID)
	return err
}

func (s *Store) BumpSessionVersion(ctx context.Context, userID string) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE app_user SET session_version = session_version + 1 WHERE id = ?;", userID)
	return err
}

// EnsureStandaloneOwner idempotently creates the local Owner user and default workspace
// for zero-port standalone desktop execution.
func (s *Store) EnsureStandaloneOwner(ctx context.Context, email, passwordHash, displayName string) (User, Workspace, error) {
	var user User
	var ws Workspace

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)

		row := tx.QueryRowContext(ctx, `SELECT `+userColumns+`
			FROM app_user WHERE lower(email) = lower(?);`, email)
		u, err := scanUser(row)
		if errors.Is(err, sql.ErrNoRows) {
			u = User{
				ID:              ids.New(),
				Email:           email,
				PasswordHash:    passwordHash,
				EmailVerifiedAt: &now,
				DisplayName:     displayName,
				AvatarColor:     "#5B6068",
				Timezone:        "UTC",
				Preferences:     "{}",
				IsInstanceAdmin: true,
				SessionVersion:  1,
				CreatedAt:       now,
				OIDCTier:        "metis_admin",
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO app_user (id, email, password_hash, email_verified_at, display_name, avatar_color, timezone, preferences, is_instance_admin, session_version, created_at, oidc_tier)
				VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 1, ?, ?);`,
				u.ID, u.Email, nullString(u.PasswordHash), nowStr, u.DisplayName, u.AvatarColor, u.Timezone, u.Preferences, s.boolParam(true), nowStr, u.OIDCTier)
			if err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		user = u

		// Ensure at least one workspace exists for this owner
		wsRow := tx.QueryRowContext(ctx, `SELECT w.id, w.slug, w.name, w.plan, w.acl_epoch, w.tree_version, w.settings, w.created_at, w.updated_at, w.deleted_at, w.kind, w.owner_user_id
			FROM workspace w
			JOIN membership m ON m.workspace_id = w.id
			WHERE m.user_id = ? AND w.deleted_at IS NULL
			ORDER BY w.created_at ASC LIMIT 1;`, user.ID)
		existingWS, err := scanWorkspace(wsRow)
		if errors.Is(err, sql.ErrNoRows) {
			existingWS, err = s.createWorkspaceWithKindTx(ctx, tx, "local", "Personal", user.ID, "local", now)
			if err != nil {
				return err
			}
		} else if err != nil {
			return err
		}
		ws = existingWS
		return nil
	})
	if err != nil {
		return User{}, Workspace{}, err
	}
	return user, ws, nil
}

// CreateSession inserts a new session and enforces the max 10 concurrent sessions cap per user.
func (s *Store) CreateSession(ctx context.Context, userID, tokenHash string, activeWorkspaceID *string, sessionVersion int, userAgent, ip *string, now, expiresAt time.Time) (Session, error) {
	var sess Session
	nowUTC := now.UTC()
	expUTC := expiresAt.UTC()
	nowStr := formatTime(nowUTC)
	expStr := formatTime(expUTC)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Enforce max 10 concurrent sessions: revoke oldest active sessions beyond 9.
		_, err := tx.ExecContext(ctx, `UPDATE session SET revoked_at = ?
			WHERE id IN (
				SELECT id FROM session
				WHERE user_id = ? AND revoked_at IS NULL
				ORDER BY last_seen_at DESC, created_at DESC
				LIMIT 1000000 OFFSET ?
			);`, nowStr, userID, maxConcurrentSessions-1)
		if err != nil {
			return err
		}

		sess = Session{
			ID:                ids.New(),
			UserID:            userID,
			TokenHash:         tokenHash,
			ActiveWorkspaceID: activeWorkspaceID,
			SessionVersion:    sessionVersion,
			UserAgent:         userAgent,
			IP:                ip,
			CreatedAt:         nowUTC,
			LastSeenAt:        nowUTC,
			ExpiresAt:         expUTC,
		}

		query := `INSERT INTO session (id, user_id, token_hash, active_workspace_id, session_version, user_agent, ip, created_at, last_seen_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
		_, err = tx.ExecContext(ctx, query, sess.ID, sess.UserID, sess.TokenHash, nullStringPtr(sess.ActiveWorkspaceID), sess.SessionVersion, nullStringPtr(sess.UserAgent), nullStringPtr(sess.IP), nowStr, nowStr, expStr)
		return err
	})
	if err != nil {
		return Session{}, err
	}
	return sess, nil
}

func (s *Store) GetSessionByTokenHash(ctx context.Context, tokenHash string) (Session, error) {
	query := `SELECT id, user_id, token_hash, active_workspace_id, session_version, user_agent, ip, created_at, last_seen_at, expires_at, revoked_at
		FROM session WHERE token_hash = ?;`
	return scanSession(s.writer.QueryRowContext(ctx, query, tokenHash))
}

func (s *Store) GetSessionAndUserByTokenHash(ctx context.Context, tokenHash string) (Session, User, error) {
	query := `SELECT
			s.id, s.user_id, s.token_hash, s.active_workspace_id, s.session_version, s.user_agent, s.ip, s.created_at, s.last_seen_at, s.expires_at, s.revoked_at,
			` + userColumnsU + `
		FROM session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.token_hash = ?;`
	row := s.writer.QueryRowContext(ctx, query, tokenHash)

	var sess Session
	var u User
	var sessActiveWS, sessUA, sessIP sql.NullString
	var sessCreated, sessLastSeen, sessExpires SQLTime
	var sessRevoked, uVerifiedAt, uLastSeen, uDeactivated SQLNullTime
	var uPassHash, uOIDCIssuer, uOIDCSubject sql.NullString
	var uCreated SQLTime
	var uAdmin SQLBool

	err := row.Scan(
		&sess.ID, &sess.UserID, &sess.TokenHash, &sessActiveWS, &sess.SessionVersion, &sessUA, &sessIP, &sessCreated, &sessLastSeen, &sessExpires, &sessRevoked,
		&u.ID, &u.Email, &uPassHash, &uVerifiedAt, &u.DisplayName, &u.AvatarColor, &u.Timezone, &u.Preferences, &uAdmin, &u.SessionVersion, &uLastSeen, &uCreated, &uDeactivated, &uOIDCIssuer, &uOIDCSubject, &u.OIDCTier,
	)
	if err != nil {
		return Session{}, User{}, err
	}

	if sessActiveWS.Valid {
		v := sessActiveWS.String
		sess.ActiveWorkspaceID = &v
	}
	if sessUA.Valid {
		v := sessUA.String
		sess.UserAgent = &v
	}
	if sessIP.Valid {
		v := sessIP.String
		sess.IP = &v
	}
	sess.RevokedAt = sessRevoked.Ptr()
	sess.CreatedAt = sessCreated.Time()
	sess.LastSeenAt = sessLastSeen.Time()
	sess.ExpiresAt = sessExpires.Time()

	u.PasswordHash = uPassHash.String
	u.IsInstanceAdmin = bool(uAdmin)
	if uOIDCIssuer.Valid {
		v := uOIDCIssuer.String
		u.OIDCIssuer = &v
	}
	if uOIDCSubject.Valid {
		v := uOIDCSubject.String
		u.OIDCSubject = &v
	}
	u.EmailVerifiedAt = uVerifiedAt.Ptr()
	u.LastSeenAt = uLastSeen.Ptr()
	u.CreatedAt = uCreated.Time()
	u.DeactivatedAt = uDeactivated.Ptr()

	return sess, u, nil
}

func (s *Store) TouchSession(ctx context.Context, sessionID string, now time.Time) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE session SET last_seen_at = ? WHERE id = ? AND revoked_at IS NULL;", formatTime(now), sessionID)
	return err
}

func (s *Store) RevokeSession(ctx context.Context, sessionID string, now time.Time) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE session SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;", formatTime(now), sessionID)
	return err
}

func (s *Store) RevokeAllUserSessions(ctx context.Context, userID string, now time.Time) error {
	_, err := s.writer.ExecContext(ctx, "UPDATE session SET revoked_at = ? WHERE user_id = ? AND revoked_at IS NULL;", formatTime(now), userID)
	return err
}

func (s *Store) RotateSession(ctx context.Context, oldSessionID, newTokenHash string, now, expiresAt time.Time) (Session, error) {
	var newSess Session
	nowUTC := now.UTC()
	expUTC := expiresAt.UTC()
	nowStr := formatTime(nowUTC)
	expStr := formatTime(expUTC)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		oldSess, err := scanSession(tx.QueryRowContext(ctx, `SELECT id, user_id, token_hash, active_workspace_id, session_version, user_agent, ip, created_at, last_seen_at, expires_at, revoked_at
			FROM session WHERE id = ?;`, oldSessionID))
		if err != nil {
			return err
		}
		if oldSess.RevokedAt != nil {
			return ErrTokenUsed
		}

		if _, err := tx.ExecContext(ctx, "UPDATE session SET revoked_at = ? WHERE id = ?;", nowStr, oldSessionID); err != nil {
			return err
		}

		newSess = Session{
			ID:                ids.New(),
			UserID:            oldSess.UserID,
			TokenHash:         newTokenHash,
			ActiveWorkspaceID: oldSess.ActiveWorkspaceID,
			SessionVersion:    oldSess.SessionVersion,
			UserAgent:         oldSess.UserAgent,
			IP:                oldSess.IP,
			CreatedAt:         nowUTC,
			LastSeenAt:        nowUTC,
			ExpiresAt:         expUTC,
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO session (id, user_id, token_hash, active_workspace_id, session_version, user_agent, ip, created_at, last_seen_at, expires_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			newSess.ID, newSess.UserID, newSess.TokenHash, nullStringPtr(newSess.ActiveWorkspaceID), newSess.SessionVersion, nullStringPtr(newSess.UserAgent), nullStringPtr(newSess.IP), nowStr, nowStr, expStr)
		return err
	})
	if err != nil {
		return Session{}, err
	}
	return newSess, nil
}

func (s *Store) ListUserSessions(ctx context.Context, userID string) ([]Session, error) {
	query := `SELECT id, user_id, token_hash, active_workspace_id, session_version, user_agent, ip, created_at, last_seen_at, expires_at, revoked_at
		FROM session WHERE user_id = ? AND revoked_at IS NULL ORDER BY last_seen_at DESC;`
	rows, err := s.reader.QueryContext(ctx, query, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var sessions []Session
	for rows.Next() {
		sess, err := scanSession(rows)
		if err != nil {
			return nil, err
		}
		sessions = append(sessions, sess)
	}
	return sessions, rows.Err()
}

func (s *Store) PruneSessions(ctx context.Context, now, idleBefore time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM session WHERE expires_at <= ? OR last_seen_at <= ? OR revoked_at IS NOT NULL;`, formatTime(now), formatTime(idleBefore))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// Verification & Reset tokens (single-use with injectable clock).

func (s *Store) CreateVerificationToken(ctx context.Context, userID, tokenHash string, now, expiresAt time.Time) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO email_verification_token (id, user_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?);`,
		ids.New(), userID, tokenHash, formatTime(expiresAt), formatTime(now))
	return err
}

func (s *Store) ConsumeVerificationToken(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var userID string
	nowStr := formatTime(now)
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var expAt SQLTime
		var usedAt SQLNullTime
		err := tx.QueryRowContext(ctx, `SELECT user_id, expires_at, used_at FROM email_verification_token WHERE token_hash = ?;`, tokenHash).Scan(&userID, &expAt, &usedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if usedAt.Valid {
			return ErrTokenUsed
		}
		if now.UTC().After(expAt.Time()) {
			return ErrTokenExpired
		}
		_, err = tx.ExecContext(ctx, `UPDATE email_verification_token SET used_at = ? WHERE token_hash = ?;`, nowStr, tokenHash)
		return err
	})
	if err != nil {
		return "", err
	}
	return userID, nil
}

func (s *Store) CreateResetToken(ctx context.Context, userID, tokenHash string, now, expiresAt time.Time) error {
	_, err := s.writer.ExecContext(ctx,
		`INSERT INTO password_reset_token (id, user_id, token_hash, expires_at, created_at) VALUES (?, ?, ?, ?, ?);`,
		ids.New(), userID, tokenHash, formatTime(expiresAt), formatTime(now))
	return err
}

func (s *Store) ConsumeResetToken(ctx context.Context, tokenHash string, now time.Time) (string, error) {
	var userID string
	nowStr := formatTime(now)
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var expAt SQLTime
		var usedAt SQLNullTime
		err := tx.QueryRowContext(ctx, `SELECT user_id, expires_at, used_at FROM password_reset_token WHERE token_hash = ?;`, tokenHash).Scan(&userID, &expAt, &usedAt)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if usedAt.Valid {
			return ErrTokenUsed
		}
		if now.UTC().After(expAt.Time()) {
			return ErrTokenExpired
		}
		_, err = tx.ExecContext(ctx, `UPDATE password_reset_token SET used_at = ? WHERE token_hash = ?;`, nowStr, tokenHash)
		return err
	})
	if err != nil {
		return "", err
	}
	return userID, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanUser(row rowScanner) (User, error) {
	var u User
	var passHash, oidcIssuer, oidcSubject sql.NullString
	var verifiedAt, lastSeen, deactivated SQLNullTime
	var createdAt SQLTime
	var isAdmin SQLBool

	if err := row.Scan(
		&u.ID, &u.Email, &passHash, &verifiedAt, &u.DisplayName, &u.AvatarColor,
		&u.Timezone, &u.Preferences, &isAdmin, &u.SessionVersion, &lastSeen,
		&createdAt, &deactivated, &oidcIssuer, &oidcSubject, &u.OIDCTier,
	); err != nil {
		return User{}, err
	}
	u.PasswordHash = passHash.String
	u.IsInstanceAdmin = bool(isAdmin)
	if oidcIssuer.Valid {
		v := oidcIssuer.String
		u.OIDCIssuer = &v
	}
	if oidcSubject.Valid {
		v := oidcSubject.String
		u.OIDCSubject = &v
	}
	u.EmailVerifiedAt = verifiedAt.Ptr()
	u.LastSeenAt = lastSeen.Ptr()
	u.CreatedAt = createdAt.Time()
	u.DeactivatedAt = deactivated.Ptr()
	return u, nil
}

func scanSession(row rowScanner) (Session, error) {
	var sess Session
	var activeWS, ua, ip sql.NullString
	var createdAt, lastSeen, expiresAt SQLTime
	var revoked SQLNullTime

	if err := row.Scan(&sess.ID, &sess.UserID, &sess.TokenHash, &activeWS, &sess.SessionVersion, &ua, &ip, &createdAt, &lastSeen, &expiresAt, &revoked); err != nil {
		return Session{}, err
	}
	if activeWS.Valid {
		v := activeWS.String
		sess.ActiveWorkspaceID = &v
	}
	if ua.Valid {
		v := ua.String
		sess.UserAgent = &v
	}
	if ip.Valid {
		v := ip.String
		sess.IP = &v
	}
	sess.CreatedAt = createdAt.Time()
	sess.LastSeenAt = lastSeen.Time()
	sess.ExpiresAt = expiresAt.Time()
	sess.RevokedAt = revoked.Ptr()
	return sess, nil
}

func scanWorkspace(row rowScanner) (Workspace, error) {
	var ws Workspace
	var createdAt, updatedAt SQLTime
	var deleted SQLNullTime
	var ownerUserID sql.NullString

	if err := row.Scan(&ws.ID, &ws.Slug, &ws.Name, &ws.Plan, &ws.ACLEpoch, &ws.TreeVersion, &ws.Settings, &createdAt, &updatedAt, &deleted, &ws.Kind, &ownerUserID); err != nil {
		return Workspace{}, err
	}
	if ownerUserID.Valid {
		v := ownerUserID.String
		ws.OwnerUserID = &v
	}
	ws.CreatedAt = createdAt.Time()
	ws.UpdatedAt = updatedAt.Time()
	ws.DeletedAt = deleted.Ptr()
	return ws, nil
}

func scanMembership(row rowScanner) (Membership, error) {
	var m Membership
	var invBy sql.NullString
	var createdAt, updatedAt SQLTime

	if err := row.Scan(&m.ID, &m.WorkspaceID, &m.UserID, &m.Role, &invBy, &createdAt, &updatedAt); err != nil {
		return Membership{}, err
	}
	if invBy.Valid {
		v := invBy.String
		m.InvitedBy = &v
	}
	m.CreatedAt = createdAt.Time()
	m.UpdatedAt = updatedAt.Time()
	return m, nil
}
