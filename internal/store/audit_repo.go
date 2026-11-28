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
	CreatedAt   time.Time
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
		now := in.CreatedAt.UTC()
		if in.CreatedAt.IsZero() {
			now = time.Now().UTC()
		}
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

// AuditRetentionResult summarizes pseudonymized and pruned audit_event rows.
type AuditRetentionResult struct {
	Pseudonymized int64
	Pruned        int64
}

// PruneAndPseudonymizeAuditEvents redacts PII (actor_id, ip, user_agent) on audit events older than
// pseudonymizeBefore and deletes events older than pruneBefore, then re-seals the remaining hash chain
// inside a single atomic transaction while keeping the append-only triggers enforced outside maintenance.
func (s *Store) PruneAndPseudonymizeAuditEvents(ctx context.Context, pseudonymizeBefore, pruneBefore time.Time) (AuditRetentionResult, error) {
	var res AuditRetentionResult
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// Check quickly whether any rows qualify before touching append-only triggers.
		var toPrune, toPseudo int64
		if !pruneBefore.IsZero() {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event WHERE created_at < ?;`, formatTime(pruneBefore.UTC())).Scan(&toPrune); err != nil {
				return err
			}
		}
		if !pseudonymizeBefore.IsZero() {
			if err := tx.QueryRowContext(ctx, `
				SELECT COUNT(*) FROM audit_event
				WHERE created_at < ? AND (ip IS NOT NULL OR user_agent IS NOT NULL OR (actor_id IS NOT NULL AND actor_id NOT LIKE 'anon:%'));`,
				formatTime(pseudonymizeBefore.UTC())).Scan(&toPseudo); err != nil {
				return err
			}
		}
		if toPrune == 0 && toPseudo == 0 {
			return nil
		}

		// Transactionally suspend append-only triggers for authorized retention maintenance;
		// SQLite rolls back DDL on error, and triggers are unconditionally restored before commit.
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS audit_event_no_update;`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DROP TRIGGER IF EXISTS audit_event_no_delete;`); err != nil {
			return err
		}
		// Clear prev_hash links before pruning/re-sealing so self-referencing FK never blocks deletion.
		if _, err := tx.ExecContext(ctx, `UPDATE audit_event SET prev_hash = NULL;`); err != nil {
			return err
		}

		if !pruneBefore.IsZero() {
			delRes, err := tx.ExecContext(ctx, `DELETE FROM audit_event WHERE created_at < ?;`, formatTime(pruneBefore.UTC()))
			if err != nil {
				return err
			}
			if n, _ := delRes.RowsAffected(); n > 0 {
				res.Pruned = n
			}
		}
		if !pseudonymizeBefore.IsZero() {
			updRes, err := tx.ExecContext(ctx, `
				UPDATE audit_event
				SET actor_id = NULL,
					ip = NULL,
					user_agent = NULL,
					metadata = CASE WHEN json_valid(metadata) THEN json_set(metadata, '$.pseudonymized', 1) ELSE '{"pseudonymized":1}' END
				WHERE created_at < ? AND (actor_id IS NOT NULL OR ip IS NOT NULL OR user_agent IS NOT NULL);`,
				formatTime(pseudonymizeBefore.UTC()))
			if err != nil {
				return err
			}
			if n, _ := updRes.RowsAffected(); n > 0 {
				res.Pseudonymized = n
			}
		}

		// Re-seal the SHA-256 hash chain over remaining rows in insertion order so VerifyAuditChain passes.
		rows, err := tx.QueryContext(ctx, `
			SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, created_at
			FROM audit_event ORDER BY rowid ASC;`)
		if err != nil {
			return err
		}
		type chainRow struct {
			id, wsID, actorID, actorKind, action, targetType, targetID, outcome, reqID, metadata, ip, ua, createdAt string
		}
		var all []chainRow
		for rows.Next() {
			var r chainRow
			var aID, tID, reqID, ip, ua sql.NullString
			if err := rows.Scan(&r.id, &r.wsID, &aID, &r.actorKind, &r.action, &r.targetType, &tID, &r.outcome, &reqID, &r.metadata, &ip, &ua, &r.createdAt); err != nil {
				_ = rows.Close()
				return err
			}
			r.actorID, r.targetID, r.reqID, r.ip, r.ua = aID.String, tID.String, reqID.String, ip.String, ua.String
			all = append(all, r)
		}
		if err := rows.Close(); err != nil {
			return err
		}
		prev := ""
		for i, r := range all {
			h := computeAuditHash(prev, r.id, r.createdAt, r.wsID, r.actorID, r.actorKind, r.action, r.targetType, r.targetID, r.outcome, r.reqID, r.metadata, r.ip, r.ua)
			var prevArg any
			if i > 0 {
				prevArg = prev
			}
			if _, err := tx.ExecContext(ctx, `UPDATE audit_event SET prev_hash = ?, hash = ? WHERE id = ?;`, prevArg, h, r.id); err != nil {
				return err
			}
			prev = h
		}

		// Unconditionally restore append-only triggers before commit.
		if _, err := tx.ExecContext(ctx, `
			CREATE TRIGGER audit_event_no_update BEFORE UPDATE ON audit_event BEGIN
				SELECT RAISE(ABORT, 'audit_event is append-only');
			END;`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			CREATE TRIGGER audit_event_no_delete BEFORE DELETE ON audit_event BEGIN
				SELECT RAISE(ABORT, 'audit_event is append-only');
			END;`); err != nil {
			return err
		}
		return nil
	})
	return res, err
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
