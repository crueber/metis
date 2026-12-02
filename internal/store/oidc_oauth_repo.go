package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// UpsertOIDCUserInput captures claims from a verified OIDC login.
type UpsertOIDCUserInput struct {
	Issuer      string
	Subject     string
	Email       string
	DisplayName string
	Tier        string // metis_admin | metis_user | metis_guest
}

// RemoteConnection stores an authenticated connection to a remote hosted Metis server.
type RemoteConnection struct {
	ID              string
	UserID          string
	Name            string
	ServerURL       string
	ClientID        string
	AccessTokenEnc  []byte
	RefreshTokenEnc []byte
	ExpiresAt       *time.Time
	LastSyncedAt    *time.Time
	CreatedAt       time.Time
	UpdatedAt       time.Time
}

// OAuthClient represents a registered OAuth 2.1 MCP client.
type OAuthClient struct {
	ClientID                string
	ClientName              string
	RedirectURIs            string // JSON array
	GrantTypes              string // JSON array
	TokenEndpointAuthMethod string
	CreatedAt               time.Time
}

// OAuthAuthCode represents a single-use PKCE authorization code.
type OAuthAuthCode struct {
	CodeHash            string
	ClientID            string
	UserID              string
	RedirectURI         string
	Scope               string
	Resource            string
	CodeChallenge       string
	CodeChallengeMethod string
	ExpiresAt           time.Time
	UsedAt              *time.Time
	CreatedAt           time.Time
}

// OAuthToken represents issued OAuth 2.1 access and refresh token hashes.
type OAuthToken struct {
	ID               string
	ClientID         string
	UserID           string
	AccessTokenHash  string
	RefreshTokenHash *string
	Scope            string
	Resource         string
	AccessExpiresAt  time.Time
	RefreshExpiresAt *time.Time
	RevokedAt        *time.Time
	CreatedAt        time.Time
}

// UpsertOIDCUser provisions or updates an app_user record keyed by OIDC (issuer, subject).
func (s *Store) UpsertOIDCUser(ctx context.Context, in UpsertOIDCUserInput) (User, error) {
	issuer := strings.TrimRight(strings.TrimSpace(in.Issuer), "/")
	subject := strings.TrimSpace(in.Subject)
	if issuer == "" || subject == "" {
		return User{}, errors.New("oidc issuer and subject are required")
	}
	tier := normalizeOIDCTier(in.Tier)
	email := strings.TrimSpace(in.Email)
	if email == "" {
		sum := sha256.Sum256([]byte(issuer + "|" + subject))
		email = "oidc-" + hex.EncodeToString(sum[:8]) + "@oidc.local"
	}
	displayName := strings.TrimSpace(in.DisplayName)
	if displayName == "" {
		displayName = email
	}
	adminInt := 0
	if tier == "metis_admin" {
		adminInt = 1
	}

	var out User
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		now := time.Now().UTC()
		nowStr := formatTime(now)

		u, err := scanUser(tx.QueryRowContext(ctx,
			`SELECT `+userColumns+` FROM app_user WHERE oidc_issuer = ? AND oidc_subject = ?;`,
			issuer, subject,
		))
		if errors.Is(err, sql.ErrNoRows) {
			u, err = scanUser(tx.QueryRowContext(ctx,
				`SELECT `+userColumns+` FROM app_user WHERE lower(email) = lower(?);`,
				email,
			))
		}
		if errors.Is(err, sql.ErrNoRows) {
			u = User{
				ID:              ids.New(),
				Email:           email,
				EmailVerifiedAt: &now,
				DisplayName:     displayName,
				AvatarColor:     "#5B6068",
				Timezone:        "UTC",
				Preferences:     "{}",
				IsInstanceAdmin: adminInt == 1,
				SessionVersion:  1,
				LastSeenAt:      &now,
				CreatedAt:       now,
				OIDCIssuer:      &issuer,
				OIDCSubject:     &subject,
				OIDCTier:        tier,
			}
			_, err = tx.ExecContext(ctx, `INSERT INTO app_user (
				id, email, password_hash, email_verified_at, display_name, avatar_color,
				timezone, preferences, is_instance_admin, session_version, last_seen_at,
				created_at, oidc_issuer, oidc_subject, oidc_tier
			) VALUES (?, ?, NULL, ?, ?, ?, ?, ?, ?, 1, ?, ?, ?, ?, ?);`,
				u.ID, u.Email, nowStr, u.DisplayName, u.AvatarColor,
				u.Timezone, u.Preferences, adminInt, nowStr,
				nowStr, issuer, subject, tier,
			)
			if err != nil {
				return err
			}
			out = u
			return nil
		}
		if err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `UPDATE app_user SET
			email = ?,
			display_name = ?,
			is_instance_admin = ?,
			oidc_issuer = ?,
			oidc_subject = ?,
			oidc_tier = ?,
			email_verified_at = COALESCE(email_verified_at, ?),
			last_seen_at = ?
			WHERE id = ?;`,
			email, displayName, adminInt, issuer, subject, tier, nowStr, nowStr, u.ID,
		); err != nil {
			return err
		}
		out, err = scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+` FROM app_user WHERE id = ?;`, u.ID))
		return err
	})
	return out, err
}

// GetUserByOIDC fetches a user matching the canonical (issuer, subject) pair.
func (s *Store) GetUserByOIDC(ctx context.Context, issuer, subject string) (User, error) {
	issuer = strings.TrimRight(strings.TrimSpace(issuer), "/")
	subject = strings.TrimSpace(subject)
	u, err := scanUser(s.reader.QueryRowContext(ctx,
		`SELECT `+userColumns+` FROM app_user WHERE oidc_issuer = ? AND oidc_subject = ?;`,
		issuer, subject,
	))
	if errors.Is(err, sql.ErrNoRows) {
		return User{}, ErrNotFound
	}
	return u, err
}

// ListOIDCUserDirectory lists active OIDC-provisioned (and non-deactivated) users
// so shared workspace owners/managers can pick members to grant access.
func (s *Store) ListOIDCUserDirectory(ctx context.Context, limit int) ([]User, error) {
	if limit <= 0 || limit > 200 {
		limit = 100
	}
	rows, err := s.reader.QueryContext(ctx, `SELECT `+userColumns+`
		FROM app_user
		WHERE deactivated_at IS NULL
		ORDER BY lower(display_name) ASC, lower(email) ASC LIMIT ?;`, limit)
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

// CreateWorkspaceWithKind creates a workspace typed as private, shared, or local.
func (s *Store) CreateWorkspaceWithKind(ctx context.Context, slug, name, ownerUserID, kind string) (Workspace, error) {
	slug = normalizeSlug(slug, "ws")
	name = strings.TrimSpace(name)
	if name == "" {
		name = "Workspace"
	}
	switch kind {
	case "private", "shared", "local":
	default:
		return Workspace{}, fmt.Errorf("invalid workspace kind %q", kind)
	}
	var ws Workspace
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var err error
		ws, err = createWorkspaceWithKindTx(ctx, tx, slug, name, ownerUserID, kind, time.Now().UTC())
		return err
	})
	return ws, err
}

// SetPageEditProtection updates edit_protected and protect_managers on a page
// and bumps acl_epoch.
func (s *Store) SetPageEditProtection(ctx context.Context, workspaceID, pageID string, editProtected, protectManagers bool, updatedBy string) (Page, error) {
	var updated Page
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(time.Now().UTC())
		ep, pm := boolInt(editProtected), boolInt(protectManagers)
		res, err := tx.ExecContext(ctx, `UPDATE page
			SET edit_protected = ?, protect_managers = ?, acl_epoch = acl_epoch + 1, updated_by = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
			ep, pm, updatedBy, nowStr, workspaceID, pageID,
		)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		updated, err = scanPage(tx.QueryRowContext(ctx,
			selectPageColumns+` WHERE workspace_id = ? AND id = ?;`, workspaceID, pageID,
		))
		return err
	})
	return updated, err
}

// GetWorkspaceMembershipByID fetches a single workspace membership row by ID.
func (s *Store) GetWorkspaceMembershipByID(ctx context.Context, workspaceID, membershipID string) (Membership, error) {
	m, err := scanMembership(s.reader.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
		FROM membership WHERE workspace_id = ? AND id = ? AND teamspace_id IS NULL;`, workspaceID, membershipID))
	if errors.Is(err, sql.ErrNoRows) {
		return Membership{}, ErrNotFound
	}
	return m, err
}

// UpsertWorkspaceMembership creates or updates a user's shared/workspace membership role
// ('admin'/'manager', 'member'/'user', or 'guest'). Refuses to overwrite an existing 'owner'.
func (s *Store) UpsertWorkspaceMembership(ctx context.Context, workspaceID, userID, role, invitedBy string, now time.Time) (Membership, error) {
	switch role {
	case "admin", "member", "guest":
	default:
		return Membership{}, fmt.Errorf("invalid assignable workspace role %q", role)
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now.UTC())
	var out Membership
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanMembership(tx.QueryRowContext(ctx, `SELECT id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at
			FROM membership WHERE workspace_id = ? AND user_id = ? AND teamspace_id IS NULL;`, workspaceID, userID))
		if errors.Is(err, sql.ErrNoRows) {
			var invPtr *string
			if strings.TrimSpace(invitedBy) != "" {
				v := strings.TrimSpace(invitedBy)
				invPtr = &v
			}
			out = Membership{
				ID:          ids.New(),
				WorkspaceID: workspaceID,
				UserID:      userID,
				Role:        role,
				InvitedBy:   invPtr,
				CreatedAt:   now.UTC(),
				UpdatedAt:   now.UTC(),
			}
			if _, err := tx.ExecContext(ctx, `INSERT INTO membership (id, workspace_id, teamspace_id, user_id, role, invited_by, created_at, updated_at)
				VALUES (?, ?, NULL, ?, ?, ?, ?, ?);`,
				out.ID, out.WorkspaceID, out.UserID, out.Role, invPtr, nowStr, nowStr); err != nil {
				return err
			}
		} else if err != nil {
			return err
		} else {
			if cur.Role == "owner" {
				return fmt.Errorf("%w: workspace owner role cannot be overwritten", ErrConflict)
			}
			if _, err := tx.ExecContext(ctx, `UPDATE membership SET role = ?, updated_at = ? WHERE id = ?;`, role, nowStr, cur.ID); err != nil {
				return err
			}
			out = cur
			out.Role = role
			out.UpdatedAt = now.UTC()
		}
		_, err = tx.ExecContext(ctx, `UPDATE workspace SET acl_epoch = acl_epoch + 1, updated_at = ? WHERE id = ?;`, nowStr, workspaceID)
		return err
	})
	return out, err
}

// CreateRemoteConnection persists a federated remote Metis server connection.
func (s *Store) CreateRemoteConnection(ctx context.Context, rc RemoteConnection) (RemoteConnection, error) {
	if strings.TrimSpace(rc.UserID) == "" || strings.TrimSpace(rc.ServerURL) == "" {
		return RemoteConnection{}, errors.New("user_id and server_url are required")
	}
	now := time.Now().UTC()
	nowStr := formatTime(now)
	if rc.ID == "" {
		rc.ID = ids.New()
	}
	rc.ServerURL = strings.TrimRight(strings.TrimSpace(rc.ServerURL), "/")
	if strings.TrimSpace(rc.Name) == "" {
		rc.Name = rc.ServerURL
	}
	rc.CreatedAt = now
	rc.UpdatedAt = now
	_, err := s.writer.ExecContext(ctx, `INSERT INTO remote_connection (
		id, user_id, name, server_url, client_id, access_token_enc, refresh_token_enc,
		expires_at, last_synced_at, created_at, updated_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`,
		rc.ID, rc.UserID, rc.Name, rc.ServerURL, rc.ClientID, rc.AccessTokenEnc,
		rc.RefreshTokenEnc, formatNullTime(rc.ExpiresAt), formatNullTime(rc.LastSyncedAt), nowStr, nowStr,
	)
	if err != nil {
		return RemoteConnection{}, err
	}
	return rc, nil
}

// ListRemoteConnections returns all configured remote connections owned by userID.
func (s *Store) ListRemoteConnections(ctx context.Context, userID string) ([]RemoteConnection, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id, user_id, name, server_url, client_id,
		access_token_enc, refresh_token_enc, expires_at, last_synced_at, created_at, updated_at
		FROM remote_connection WHERE user_id = ? ORDER BY created_at ASC;`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []RemoteConnection
	for rows.Next() {
		rc, err := scanRemoteConnection(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, rc)
	}
	return out, rows.Err()
}

// GetRemoteConnection fetches a single remote connection scoped strictly to userID.
func (s *Store) GetRemoteConnection(ctx context.Context, userID, connID string) (RemoteConnection, error) {
	rc, err := scanRemoteConnection(s.reader.QueryRowContext(ctx, `SELECT id, user_id, name, server_url, client_id,
		access_token_enc, refresh_token_enc, expires_at, last_synced_at, created_at, updated_at
		FROM remote_connection WHERE user_id = ? AND id = ?;`, userID, connID))
	if errors.Is(err, sql.ErrNoRows) {
		return RemoteConnection{}, ErrNotFound
	}
	return rc, err
}

// UpdateRemoteConnectionTokens replaces encrypted OAuth tokens and expiry for a connection.
func (s *Store) UpdateRemoteConnectionTokens(ctx context.Context, userID, connID string, accessEnc, refreshEnc []byte, expiresAt *time.Time) error {
	nowStr := formatTime(time.Now().UTC())
	res, err := s.writer.ExecContext(ctx, `UPDATE remote_connection
		SET access_token_enc = ?, refresh_token_enc = ?, expires_at = ?, last_synced_at = ?, updated_at = ?
		WHERE user_id = ? AND id = ?;`,
		accessEnc, refreshEnc, formatNullTime(expiresAt), nowStr, nowStr, userID, connID,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// DeleteRemoteConnection removes a federated server connection owned by userID.
func (s *Store) DeleteRemoteConnection(ctx context.Context, userID, connID string) error {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM remote_connection WHERE user_id = ? AND id = ?;`, userID, connID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// CreateOAuthClient inserts a dynamically or pre-registered OAuth 2.1 client.
func (s *Store) CreateOAuthClient(ctx context.Context, c OAuthClient) (OAuthClient, error) {
	if strings.TrimSpace(c.ClientID) == "" {
		c.ClientID = "mcp_" + ids.New()
	}
	if strings.TrimSpace(c.RedirectURIs) == "" {
		c.RedirectURIs = "[]"
	}
	if strings.TrimSpace(c.GrantTypes) == "" {
		c.GrantTypes = `["authorization_code","refresh_token"]`
	}
	if strings.TrimSpace(c.TokenEndpointAuthMethod) == "" {
		c.TokenEndpointAuthMethod = "none"
	}
	c.CreatedAt = time.Now().UTC()
	_, err := s.writer.ExecContext(ctx, `INSERT INTO oauth_client (
		client_id, client_name, redirect_uris, grant_types, token_endpoint_auth_method, created_at
	) VALUES (?, ?, ?, ?, ?, ?);`,
		c.ClientID, c.ClientName, c.RedirectURIs, c.GrantTypes, c.TokenEndpointAuthMethod, formatTime(c.CreatedAt),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return OAuthClient{}, ErrConflict
		}
		return OAuthClient{}, err
	}
	return c, nil
}

// GetOAuthClient retrieves an OAuth 2.1 client by client_id.
func (s *Store) GetOAuthClient(ctx context.Context, clientID string) (OAuthClient, error) {
	var c OAuthClient
	var createdStr string
	err := s.reader.QueryRowContext(ctx, `SELECT client_id, client_name, redirect_uris, grant_types, token_endpoint_auth_method, created_at
		FROM oauth_client WHERE client_id = ?;`, clientID).
		Scan(&c.ClientID, &c.ClientName, &c.RedirectURIs, &c.GrantTypes, &c.TokenEndpointAuthMethod, &createdStr)
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthClient{}, ErrNotFound
	}
	if err != nil {
		return OAuthClient{}, err
	}
	if t, err := parseTime(createdStr); err == nil {
		c.CreatedAt = t
	}
	return c, nil
}

// CreateOAuthAuthCode stores a hashed PKCE authorization code.
func (s *Store) CreateOAuthAuthCode(ctx context.Context, c OAuthAuthCode) error {
	if c.CodeHash == "" || c.ClientID == "" || c.UserID == "" {
		return errors.New("code_hash, client_id, and user_id are required")
	}
	if c.CodeChallengeMethod == "" {
		c.CodeChallengeMethod = "S256"
	}
	if c.CreatedAt.IsZero() {
		c.CreatedAt = time.Now().UTC()
	}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO oauth_auth_code (
		code_hash, client_id, user_id, redirect_uri, scope, resource,
		code_challenge, code_challenge_method, expires_at, used_at, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?);`,
		c.CodeHash, c.ClientID, c.UserID, c.RedirectURI, c.Scope, c.Resource,
		c.CodeChallenge, c.CodeChallengeMethod, formatTime(c.ExpiresAt), formatTime(c.CreatedAt),
	)
	return err
}

// ConsumeOAuthAuthCode atomically validates and marks a single-use authorization code consumed.
func (s *Store) ConsumeOAuthAuthCode(ctx context.Context, codeHash string, now time.Time) (OAuthAuthCode, error) {
	var out OAuthAuthCode
	nowStr := formatTime(now.UTC())
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var expStr, createdStr string
		var usedStr sql.NullString
		err := tx.QueryRowContext(ctx, `SELECT code_hash, client_id, user_id, redirect_uri, scope, resource,
			code_challenge, code_challenge_method, expires_at, used_at, created_at
			FROM oauth_auth_code WHERE code_hash = ?;`, codeHash).
			Scan(&out.CodeHash, &out.ClientID, &out.UserID, &out.RedirectURI, &out.Scope, &out.Resource,
				&out.CodeChallenge, &out.CodeChallengeMethod, &expStr, &usedStr, &createdStr)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if usedStr.Valid {
			return ErrConflict
		}
		if exp, err := parseTime(expStr); err == nil {
			out.ExpiresAt = exp
			if !exp.After(now.UTC()) {
				return ErrNotFound
			}
		}
		if created, err := parseTime(createdStr); err == nil {
			out.CreatedAt = created
		}
		if _, err := tx.ExecContext(ctx, `UPDATE oauth_auth_code SET used_at = ? WHERE code_hash = ? AND used_at IS NULL;`, nowStr, codeHash); err != nil {
			return err
		}
		usedAt := now.UTC()
		out.UsedAt = &usedAt
		return nil
	})
	return out, err
}

// CreateOAuthToken persists hashed access/refresh tokens for an OAuth 2.1 session.
func (s *Store) CreateOAuthToken(ctx context.Context, tok OAuthToken) error {
	if tok.ID == "" {
		tok.ID = ids.New()
	}
	if tok.CreatedAt.IsZero() {
		tok.CreatedAt = time.Now().UTC()
	}
	_, err := s.writer.ExecContext(ctx, `INSERT INTO oauth_token (
		id, client_id, user_id, access_token_hash, refresh_token_hash, scope, resource,
		access_expires_at, refresh_expires_at, revoked_at, created_at
	) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?);`,
		tok.ID, tok.ClientID, tok.UserID, tok.AccessTokenHash, tok.RefreshTokenHash,
		tok.Scope, tok.Resource, formatTime(tok.AccessExpiresAt), formatNullTime(tok.RefreshExpiresAt), formatTime(tok.CreatedAt),
	)
	return err
}

// GetOAuthTokenByAccessHash resolves an active (unrevoked, unexpired) access token.
func (s *Store) GetOAuthTokenByAccessHash(ctx context.Context, accessHash string, now time.Time) (OAuthToken, error) {
	tok, err := scanOAuthToken(s.reader.QueryRowContext(ctx, `SELECT id, client_id, user_id, access_token_hash, refresh_token_hash,
		scope, resource, access_expires_at, refresh_expires_at, revoked_at, created_at
		FROM oauth_token WHERE access_token_hash = ?;`, accessHash))
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthToken{}, ErrNotFound
	}
	if err != nil {
		return OAuthToken{}, err
	}
	if tok.RevokedAt != nil || !tok.AccessExpiresAt.After(now.UTC()) {
		return OAuthToken{}, ErrNotFound
	}
	return tok, nil
}

// GetOAuthTokenByRefreshHash resolves an active (unrevoked, unexpired) refresh token.
func (s *Store) GetOAuthTokenByRefreshHash(ctx context.Context, refreshHash string, now time.Time) (OAuthToken, error) {
	tok, err := scanOAuthToken(s.reader.QueryRowContext(ctx, `SELECT id, client_id, user_id, access_token_hash, refresh_token_hash,
		scope, resource, access_expires_at, refresh_expires_at, revoked_at, created_at
		FROM oauth_token WHERE refresh_token_hash = ?;`, refreshHash))
	if errors.Is(err, sql.ErrNoRows) {
		return OAuthToken{}, ErrNotFound
	}
	if err != nil {
		return OAuthToken{}, err
	}
	if tok.RevokedAt != nil {
		return OAuthToken{}, ErrNotFound
	}
	if tok.RefreshExpiresAt != nil && !tok.RefreshExpiresAt.After(now.UTC()) {
		return OAuthToken{}, ErrNotFound
	}
	return tok, nil
}

// RotateOAuthToken atomically revokes an old token record and stores its replacement.
func (s *Store) RotateOAuthToken(ctx context.Context, oldID string, next OAuthToken, now time.Time) error {
	nowStr := formatTime(now.UTC())
	if next.ID == "" {
		next.ID = ids.New()
	}
	if next.CreatedAt.IsZero() {
		next.CreatedAt = now.UTC()
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE oauth_token SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;`, nowStr, oldID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		_, err = tx.ExecContext(ctx, `INSERT INTO oauth_token (
			id, client_id, user_id, access_token_hash, refresh_token_hash, scope, resource,
			access_expires_at, refresh_expires_at, revoked_at, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?);`,
			next.ID, next.ClientID, next.UserID, next.AccessTokenHash, next.RefreshTokenHash,
			next.Scope, next.Resource, formatTime(next.AccessExpiresAt), formatNullTime(next.RefreshExpiresAt), formatTime(next.CreatedAt),
		)
		return err
	})
}

// RevokeOAuthToken marks an OAuth token revoked.
func (s *Store) RevokeOAuthToken(ctx context.Context, tokenID string, now time.Time) error {
	res, err := s.writer.ExecContext(ctx, `UPDATE oauth_token SET revoked_at = ? WHERE id = ? AND revoked_at IS NULL;`,
		formatTime(now.UTC()), tokenID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func scanRemoteConnection(row rowScanner) (RemoteConnection, error) {
	var rc RemoteConnection
	var expStr, syncStr sql.NullString
	var createdStr, updatedStr string
	if err := row.Scan(
		&rc.ID, &rc.UserID, &rc.Name, &rc.ServerURL, &rc.ClientID,
		&rc.AccessTokenEnc, &rc.RefreshTokenEnc, &expStr, &syncStr, &createdStr, &updatedStr,
	); err != nil {
		return RemoteConnection{}, err
	}
	if expStr.Valid {
		if t, err := parseTime(expStr.String); err == nil {
			rc.ExpiresAt = &t
		}
	}
	if syncStr.Valid {
		if t, err := parseTime(syncStr.String); err == nil {
			rc.LastSyncedAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		rc.CreatedAt = t
	}
	if t, err := parseTime(updatedStr); err == nil {
		rc.UpdatedAt = t
	}
	return rc, nil
}

func scanOAuthToken(row rowScanner) (OAuthToken, error) {
	var tok OAuthToken
	var refreshHash, refreshExpStr, revokedStr sql.NullString
	var accessExpStr, createdStr string
	if err := row.Scan(
		&tok.ID, &tok.ClientID, &tok.UserID, &tok.AccessTokenHash, &refreshHash,
		&tok.Scope, &tok.Resource, &accessExpStr, &refreshExpStr, &revokedStr, &createdStr,
	); err != nil {
		return OAuthToken{}, err
	}
	if refreshHash.Valid {
		v := refreshHash.String
		tok.RefreshTokenHash = &v
	}
	if t, err := parseTime(accessExpStr); err == nil {
		tok.AccessExpiresAt = t
	}
	if refreshExpStr.Valid {
		if t, err := parseTime(refreshExpStr.String); err == nil {
			tok.RefreshExpiresAt = &t
		}
	}
	if revokedStr.Valid {
		if t, err := parseTime(revokedStr.String); err == nil {
			tok.RevokedAt = &t
		}
	}
	if t, err := parseTime(createdStr); err == nil {
		tok.CreatedAt = t
	}
	return tok, nil
}

func normalizeOIDCTier(tier string) string {
	switch strings.TrimSpace(tier) {
	case "metis_admin", "metis_user", "metis_guest":
		return strings.TrimSpace(tier)
	default:
		return "metis_user"
	}
}

func boolInt(b bool) int {
	if b {
		return 1
	}
	return 0
}

func formatNullTime(t *time.Time) any {
	if t == nil {
		return nil
	}
	return formatTime(t.UTC())
}
