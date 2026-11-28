package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

type AuditEventInput struct {
	WorkspaceID string
	ActorID     string
	ActorKind   string // 'user', 'system', 'share_link', 'anonymous'
	Action      string
	TargetType  string
	TargetID    string
	Outcome     string // 'allow', 'deny', 'error'
	RequestID   string
	Metadata    string
	IP          string
	UserAgent   string
}

type AuditEvent struct {
	ID          string
	WorkspaceID string
	ActorID     string
	ActorKind   string
	Action      string
	TargetType  string
	TargetID    string
	Outcome     string
	RequestID   string
	Metadata    string
	IP          string
	UserAgent   string
	PrevHash    string
	Hash        string
	CreatedAt   time.Time
}

// SystemAuditWorkspaceID is the canonical scope used for instance-level authentication and security events
// that occur outside a specific workspace (e.g., login failures, signups, password resets).
const SystemAuditWorkspaceID = "system"

// AppendAuditEvent inserts an append-only, hash-chained audit_event row.
// If tx is nil, it executes inside its own WithTx write transaction.
func (s *Store) AppendAuditEvent(ctx context.Context, tx *sql.Tx, in AuditEventInput) (AuditEvent, error) {
	if in.WorkspaceID == "" {
		in.WorkspaceID = SystemAuditWorkspaceID
	}
	if in.Metadata == "" {
		in.Metadata = "{}"
	}
	if in.ActorKind == "" {
		in.ActorKind = "user"
	}
	if in.Outcome == "" {
		in.Outcome = "allow"
	}

	var evt AuditEvent
	appendFn := func(t *sql.Tx) error {
		now := time.Now().UTC()
		createdAtStr := formatTime(now)
		id := ids.New()

		var prevHash sql.NullString
		err := t.QueryRowContext(ctx, "SELECT hash FROM audit_event ORDER BY rowid DESC LIMIT 1;").Scan(&prevHash)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		hash := computeAuditHash(
			prevHash.String, id, createdAtStr, in.WorkspaceID,
			in.ActorID, in.ActorKind, in.Action, in.TargetType, in.TargetID,
			in.Outcome, in.RequestID, in.Metadata, in.IP, in.UserAgent,
		)

		evt = AuditEvent{
			ID:          id,
			WorkspaceID: in.WorkspaceID,
			ActorID:     in.ActorID,
			ActorKind:   in.ActorKind,
			Action:      in.Action,
			TargetType:  in.TargetType,
			TargetID:    in.TargetID,
			Outcome:     in.Outcome,
			RequestID:   in.RequestID,
			Metadata:    in.Metadata,
			IP:          in.IP,
			UserAgent:   in.UserAgent,
			PrevHash:    prevHash.String,
			Hash:        hash,
			CreatedAt:   now,
		}

		query := `INSERT INTO audit_event (id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, prev_hash, hash, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
		_, err = t.ExecContext(
			ctx, query,
			evt.ID, evt.WorkspaceID, nullString(evt.ActorID), evt.ActorKind,
			evt.Action, evt.TargetType, nullString(evt.TargetID), evt.Outcome,
			nullString(evt.RequestID), evt.Metadata, nullString(evt.IP), nullString(evt.UserAgent),
			prevHash, evt.Hash, createdAtStr,
		)
		return err
	}

	if tx != nil {
		if err := appendFn(tx); err != nil {
			return AuditEvent{}, err
		}
		return evt, nil
	}
	if err := s.WithTx(ctx, appendFn); err != nil {
		return AuditEvent{}, err
	}
	return evt, nil
}

// VerifyAuditChain walks every audit_event in insertion order and verifies the SHA-256 hash chain.
func (s *Store) VerifyAuditChain(ctx context.Context) (bool, error) {
	query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, prev_hash, hash, created_at
		FROM audit_event ORDER BY rowid ASC;`
	rows, err := s.reader.QueryContext(ctx, query)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	first := true
	expectedPrev := ""

	for rows.Next() {
		var id, workspaceID, actorKind, action, targetType, outcome, metadata, hash, createdAtStr string
		var actorID, targetID, requestID, ip, userAgent, prevHash sql.NullString

		if err := rows.Scan(&id, &workspaceID, &actorID, &actorKind, &action, &targetType, &targetID, &outcome, &requestID, &metadata, &ip, &userAgent, &prevHash, &hash, &createdAtStr); err != nil {
			return false, err
		}

		if first {
			if prevHash.Valid {
				return false, nil
			}
			first = false
		} else {
			if !prevHash.Valid || prevHash.String != expectedPrev {
				return false, nil
			}
		}

		expectedHash := computeAuditHash(
			prevHash.String, id, createdAtStr, workspaceID,
			actorID.String, actorKind, action, targetType, targetID.String,
			outcome, requestID.String, metadata, ip.String, userAgent.String,
		)
		if hash != expectedHash {
			return false, nil
		}

		expectedPrev = hash
	}

	if err := rows.Err(); err != nil {
		return false, err
	}
	return true, nil
}

func (s *Store) ListAuditEvents(ctx context.Context, workspaceID string, limit, offset int) ([]AuditEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if workspaceID != "" {
		query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, prev_hash, hash, created_at
			FROM audit_event WHERE workspace_id = ? ORDER BY rowid DESC LIMIT ? OFFSET ?;`
		rows, err = s.reader.QueryContext(ctx, query, workspaceID, limit, offset)
	} else {
		query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, prev_hash, hash, created_at
			FROM audit_event ORDER BY rowid DESC LIMIT ? OFFSET ?;`
		rows, err = s.reader.QueryContext(ctx, query, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []AuditEvent
	for rows.Next() {
		var evt AuditEvent
		var actorID, targetID, reqID, ip, ua, prevHash sql.NullString
		var createdAtStr string
		if err := rows.Scan(&evt.ID, &evt.WorkspaceID, &actorID, &evt.ActorKind, &evt.Action, &evt.TargetType, &targetID, &evt.Outcome, &reqID, &evt.Metadata, &ip, &ua, &prevHash, &evt.Hash, &createdAtStr); err != nil {
			return nil, err
		}
		evt.ActorID = actorID.String
		evt.TargetID = targetID.String
		evt.RequestID = reqID.String
		evt.IP = ip.String
		evt.UserAgent = ua.String
		evt.PrevHash = prevHash.String
		if t, err := parseTime(createdAtStr); err == nil {
			evt.CreatedAt = t
		}
		events = append(events, evt)
	}
	return events, rows.Err()
}

// AuditChainHead returns the total audit event count and latest hash head for daily digest verification.
func (s *Store) AuditChainHead(ctx context.Context) (int64, string, error) {
	var count int64
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event;`).Scan(&count); err != nil {
		return 0, "", err
	}
	var head sql.NullString
	err := s.reader.QueryRowContext(ctx, `SELECT hash FROM audit_event ORDER BY rowid DESC LIMIT 1;`).Scan(&head)
	if errors.Is(err, sql.ErrNoRows) {
		return count, "", nil
	}
	if err != nil {
		return 0, "", err
	}
	return count, head.String, nil
}

// PruneExpiredTokens removes expired email verification tokens, password reset tokens, and expired invites.
func (s *Store) PruneExpiredTokens(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	var total int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		for _, q := range []string{
			`DELETE FROM email_verification_token WHERE expires_at <= ? OR used_at IS NOT NULL;`,
			`DELETE FROM password_reset_token WHERE expires_at <= ? OR used_at IS NOT NULL;`,
			`DELETE FROM workspace_invite WHERE expires_at <= ? AND accepted_at IS NULL;`,
		} {
			res, err := tx.ExecContext(ctx, q, nowStr)
			if err != nil {
				return err
			}
			if n, _ := res.RowsAffected(); n > 0 {
				total += n
			}
		}
		return nil
	})
	return total, err
}

func computeAuditHash(prevHash, id, createdAtStr, workspaceID, actorID, actorKind, action, targetType, targetID, outcome, requestID, metadata, ip, userAgent string) string {
	payload := fmt.Sprintf(
		"%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		prevHash, id, createdAtStr, workspaceID,
		actorID, actorKind, action, targetType, targetID,
		outcome, requestID, metadata, ip, userAgent,
	)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
}
