package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/netip"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// ErrAuditChainTampered is returned when retention maintenance detects a broken audit hash chain.
var ErrAuditChainTampered = errors.New("audit hash chain verification failed")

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
	PIIDigest   string
	PrevHash    string
	Hash        string
	CreatedAt   time.Time
}

type AuditFilter struct {
	WorkspaceID string
	Action      string
	ActorID     string
	TargetType  string
	Outcome     string
	Since       string
	Until       string
	Cursor      string
	Limit       int
}

type AuditActorFacet struct {
	ActorID     string `json:"actor_id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
}

type AuditFacets struct {
	Actions []string          `json:"actions"`
	Actors  []AuditActorFacet `json:"actors"`
}

type AuditPageResult struct {
	Items      []AuditEvent `json:"items"`
	HasMore    bool         `json:"has_more"`
	NextCursor string       `json:"next_cursor,omitempty"`
}

// SystemAuditWorkspaceID is the canonical scope used for instance-level authentication and security events
// that occur outside a specific workspace (e.g., login failures, signups, password resets).
const SystemAuditWorkspaceID = "system"

const pgAuditChainLockID int64 = 781234901235

// TruncateIP masks IPv4 addresses to /24 and IPv6 addresses to /48 before audit persistence (F7).
// Empty or unparseable values return "".
func TruncateIP(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if pfx, err := netip.ParsePrefix(raw); err == nil {
		raw = pfx.Addr().String()
	}
	addr, err := netip.ParseAddr(raw)
	if err != nil {
		return ""
	}
	addr = addr.Unmap()
	if addr.Is4() {
		p, err := addr.Prefix(24)
		if err != nil {
			return ""
		}
		return p.Masked().String()
	}
	p, err := addr.Prefix(48)
	if err != nil {
		return ""
	}
	return p.Masked().String()
}

// AppendAuditEvent inserts an append-only, hash-chained audit_event row.
// Client IPs are automatically truncated to /24 (IPv4) or /48 (IPv6).
// If tx is nil, it executes inside its own WithTx write transaction.
func (s *Store) AppendAuditEvent(ctx context.Context, tx *sql.Tx, in AuditEventInput) (AuditEvent, error) {
	if in.WorkspaceID == "" {
		in.WorkspaceID = SystemAuditWorkspaceID
	}
	if in.Metadata == "" {
		in.Metadata = "{}"
	} else {
		in.Metadata = canonicalAuditJSON(in.Metadata)
	}
	if in.ActorKind == "" {
		in.ActorKind = "user"
	}
	if in.Outcome == "" {
		in.Outcome = "allow"
	}
	in.IP = TruncateIP(in.IP)

	var evt AuditEvent
	appendFn := func(t *sql.Tx) error {
		if s.isPostgres() {
			if _, err := t.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?);`, pgAuditChainLockID); err != nil {
				return err
			}
		}

		id := ids.New()
		var prevHash sql.NullString
		var prevCreatedAt SQLTime
		var prevID string
		havePrev := false

		err := t.QueryRowContext(ctx, "SELECT hash, created_at, id FROM audit_event ORDER BY created_at DESC, id DESC LIMIT 1;").Scan(&prevHash, &prevCreatedAt, &prevID)
		if errors.Is(err, sql.ErrNoRows) {
			// If all earlier events were checkpoint-pruned, chain onto the latest checkpoint hash.
			var cpHash sql.NullString
			if cerr := t.QueryRowContext(ctx, "SELECT last_pruned_hash FROM audit_checkpoint ORDER BY created_at DESC, id DESC LIMIT 1;").Scan(&cpHash); cerr != nil && !errors.Is(cerr, sql.ErrNoRows) {
				return cerr
			} else if cerr == nil && cpHash.Valid {
				prevHash = cpHash
			}
		} else if err != nil {
			return err
		} else {
			havePrev = true
		}

		now := in.CreatedAt.UTC()
		if in.CreatedAt.IsZero() {
			now = time.Now().UTC()
			if havePrev {
				prevTS := prevCreatedAt.Time()
				prevStr := formatTime(prevTS)
				curStr := formatTime(now)
				if curStr < prevStr || (curStr == prevStr && id <= prevID) {
					now = prevTS.Add(time.Millisecond)
				}
			}
		}
		createdAtStr := formatTime(now)

		piiDigest := computeAuditPIIDigest(in.ActorID, in.TargetID, in.Metadata, in.IP, in.UserAgent)
		hash := computeAuditHashV2(
			prevHash.String, id, createdAtStr, in.WorkspaceID,
			in.ActorKind, in.Action, in.TargetType, in.Outcome, in.RequestID, piiDigest,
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
			PIIDigest:   piiDigest,
			PrevHash:    prevHash.String,
			Hash:        hash,
			CreatedAt:   now,
		}

		query := `INSERT INTO audit_event (id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
		_, err = t.ExecContext(
			ctx, query,
			evt.ID, evt.WorkspaceID, nullString(evt.ActorID), evt.ActorKind,
			evt.Action, evt.TargetType, nullString(evt.TargetID), evt.Outcome,
			nullString(evt.RequestID), evt.Metadata, nullString(evt.IP), nullString(evt.UserAgent),
			evt.PIIDigest, prevHash, evt.Hash, createdAtStr,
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

type auditQueryer interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
	QueryRowContext(ctx context.Context, query string, args ...any) *sql.Row
}

// VerifyAuditChain walks every audit_event in insertion order in O(1) memory and verifies
// the SHA-256 hash chain anchored at any recorded audit_checkpoint.
func (s *Store) VerifyAuditChain(ctx context.Context) (bool, error) {
	return verifyAuditChainQ(ctx, s.reader)
}

func verifyAuditChainQ(ctx context.Context, q auditQueryer) (bool, error) {
	var checkpointHash sql.NullString
	if err := q.QueryRowContext(ctx, `SELECT last_pruned_hash FROM audit_checkpoint ORDER BY created_at DESC, id DESC LIMIT 1;`).Scan(&checkpointHash); err != nil && !errors.Is(err, sql.ErrNoRows) {
		return false, err
	}

	query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at
		FROM audit_event ORDER BY created_at ASC, id ASC;`
	rows, err := q.QueryContext(ctx, query)
	if err != nil {
		return false, err
	}
	defer rows.Close()

	first := true
	expectedPrev := ""
	if checkpointHash.Valid {
		expectedPrev = checkpointHash.String
	}

	for rows.Next() {
		var id, workspaceID, actorKind, action, targetType, outcome, metadata, hash string
		var actorID, targetID, requestID, ip, userAgent, piiDigest, prevHash sql.NullString
		var createdAt SQLTime

		if err := rows.Scan(&id, &workspaceID, &actorID, &actorKind, &action, &targetType, &targetID, &outcome, &requestID, &metadata, &ip, &userAgent, &piiDigest, &prevHash, &hash, &createdAt); err != nil {
			return false, err
		}
		createdAtStr := formatTime(createdAt.Time())

		if first {
			if checkpointHash.Valid {
				if !prevHash.Valid || prevHash.String != expectedPrev {
					return false, nil
				}
			} else if prevHash.Valid {
				return false, nil
			}
			first = false
		} else {
			if !prevHash.Valid || prevHash.String != expectedPrev {
				return false, nil
			}
		}

		var expectedHash string
		if piiDigest.Valid && piiDigest.String != "" {
			if !isMetadataPseudonymized(metadata) {
				wantPII := computeAuditPIIDigest(actorID.String, targetID.String, metadata, ip.String, userAgent.String)
				if wantPII != piiDigest.String {
					// PostgreSQL jsonb normalizes key ordering and whitespace on storage;
					// verify against Go-canonicalized JSON before rejecting.
					canonMeta := canonicalAuditJSON(metadata)
					if canonMeta == metadata || computeAuditPIIDigest(actorID.String, targetID.String, canonMeta, ip.String, userAgent.String) != piiDigest.String {
						return false, nil
					}
				}
			}
			expectedHash = computeAuditHashV2(
				prevHash.String, id, createdAtStr, workspaceID,
				actorKind, action, targetType, outcome, requestID.String, piiDigest.String,
			)
		} else {
			expectedHash = computeAuditHash(
				prevHash.String, id, createdAtStr, workspaceID,
				actorID.String, actorKind, action, targetType, targetID.String,
				outcome, requestID.String, metadata, ip.String, userAgent.String,
			)
			if hash != expectedHash {
				canonMeta := canonicalAuditJSON(metadata)
				if canonMeta != metadata {
					expectedHash = computeAuditHash(
						prevHash.String, id, createdAtStr, workspaceID,
						actorID.String, actorKind, action, targetType, targetID.String,
						outcome, requestID.String, canonMeta, ip.String, userAgent.String,
					)
				}
			}
		}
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

func canonicalAuditJSON(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return "{}"
	}
	var decoded any
	if err := json.Unmarshal([]byte(trimmed), &decoded); err != nil {
		return raw
	}
	canon, err := json.Marshal(decoded)
	if err != nil {
		return raw
	}
	return string(canon)
}

func isMetadataPseudonymized(raw string) bool {
	if raw == "" || !strings.Contains(raw, "pseudonymized") {
		return false
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return false
	}
	v, ok := m["pseudonymized"]
	if !ok {
		return false
	}
	switch n := v.(type) {
	case float64:
		return n == 1
	case bool:
		return n
	default:
		return false
	}
}

func (s *Store) ListAuditEvents(ctx context.Context, workspaceID string, limit, offset int) ([]AuditEvent, error) {
	if limit <= 0 {
		limit = 50
	}
	var rows *sql.Rows
	var err error
	if workspaceID != "" {
		query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at
			FROM audit_event WHERE workspace_id = ? ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?;`
		rows, err = s.reader.QueryContext(ctx, query, workspaceID, limit, offset)
	} else {
		query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at
			FROM audit_event ORDER BY created_at DESC, id DESC LIMIT ? OFFSET ?;`
		rows, err = s.reader.QueryContext(ctx, query, limit, offset)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var events []AuditEvent
	for rows.Next() {
		evt, err := scanAuditEvent(rows)
		if err != nil {
			return nil, err
		}
		events = append(events, evt)
	}
	return events, rows.Err()
}

// ListAuditEventsFiltered returns cursor-paginated audit events matching filter predicates.
func (s *Store) ListAuditEventsFiltered(ctx context.Context, f AuditFilter) (AuditPageResult, error) {
	limit := f.Limit
	if limit <= 0 {
		limit = 50
	}
	if limit > 200 {
		limit = 200
	}

	var conds []string
	var args []any

	if f.WorkspaceID != "" {
		conds = append(conds, "workspace_id = ?")
		args = append(args, f.WorkspaceID)
	}
	if f.Action != "" {
		conds = append(conds, "action = ?")
		args = append(args, f.Action)
	}
	if f.ActorID != "" {
		conds = append(conds, "actor_id = ?")
		args = append(args, f.ActorID)
	}
	if f.TargetType != "" {
		conds = append(conds, "target_type = ?")
		args = append(args, f.TargetType)
	}
	if f.Outcome != "" {
		conds = append(conds, "outcome = ?")
		args = append(args, f.Outcome)
	}
	if sVal := strings.TrimSpace(f.Since); sVal != "" {
		t, err := parseTime(sVal)
		if err != nil {
			return AuditPageResult{}, fmt.Errorf("invalid since timestamp: %w", err)
		}
		conds = append(conds, "created_at >= ?")
		args = append(args, formatTime(t))
	}
	if uVal := strings.TrimSpace(f.Until); uVal != "" {
		t, err := parseTime(uVal)
		if err != nil {
			return AuditPageResult{}, fmt.Errorf("invalid until timestamp: %w", err)
		}
		conds = append(conds, "created_at <= ?")
		args = append(args, formatTime(t))
	}
	if f.Cursor != "" {
		sortKey, lastID, err := ids.DecodeCursor(f.Cursor)
		if err != nil {
			return AuditPageResult{}, err
		}
		t, err := parseTime(sortKey)
		if err != nil {
			return AuditPageResult{}, fmt.Errorf("invalid cursor timestamp: %w", err)
		}
		tsStr := formatTime(t)
		conds = append(conds, "(created_at < ? OR (created_at = ? AND id < ?))")
		args = append(args, tsStr, tsStr, lastID)
	}

	whereClause := ""
	if len(conds) > 0 {
		whereClause = " WHERE " + strings.Join(conds, " AND ")
	}
	args = append(args, limit+1)

	// #nosec G202 -- predicates are static literals; all filter values are bound via ?
	query := `SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at
		FROM audit_event` + whereClause + ` ORDER BY created_at DESC, id DESC LIMIT ?;`
	rows, err := s.reader.QueryContext(ctx, query, args...)
	if err != nil {
		return AuditPageResult{}, err
	}
	defer rows.Close()

	var items []AuditEvent
	for rows.Next() {
		evt, err := scanAuditEvent(rows)
		if err != nil {
			return AuditPageResult{}, err
		}
		items = append(items, evt)
	}
	if err := rows.Err(); err != nil {
		return AuditPageResult{}, err
	}

	var res AuditPageResult
	if len(items) > limit {
		res.HasMore = true
		items = items[:limit]
		last := items[len(items)-1]
		res.NextCursor = ids.EncodeCursor(formatTime(last.CreatedAt), last.ID)
	}
	res.Items = items
	return res, nil
}

// ListWorkspaceAuditFacets returns distinct actions and actors recorded in audit_event for wsID.
func (s *Store) ListWorkspaceAuditFacets(ctx context.Context, wsID string) (AuditFacets, error) {
	var facets AuditFacets

	aRows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT action
		FROM audit_event
		WHERE workspace_id = ?
		ORDER BY action ASC;`, wsID)
	if err != nil {
		return AuditFacets{}, err
	}
	for aRows.Next() {
		var action string
		if err := aRows.Scan(&action); err != nil {
			_ = aRows.Close()
			return AuditFacets{}, err
		}
		facets.Actions = append(facets.Actions, action)
	}
	if err := aRows.Close(); err != nil {
		return AuditFacets{}, err
	}
	if err := aRows.Err(); err != nil {
		return AuditFacets{}, err
	}

	uRows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT a.actor_id, COALESCE(u.display_name, ''), COALESCE(u.email, '')
		FROM audit_event a
		LEFT JOIN app_user u ON u.id = a.actor_id
		WHERE a.workspace_id = ? AND a.actor_id IS NOT NULL
		ORDER BY COALESCE(u.display_name, '') ASC, a.actor_id ASC;`, wsID)
	if err != nil {
		return AuditFacets{}, err
	}
	defer uRows.Close()
	for uRows.Next() {
		var af AuditActorFacet
		if err := uRows.Scan(&af.ActorID, &af.DisplayName, &af.Email); err != nil {
			return AuditFacets{}, err
		}
		facets.Actors = append(facets.Actors, af)
	}
	return facets, uRows.Err()
}

func scanAuditEvent(row rowScanner) (AuditEvent, error) {
	var evt AuditEvent
	var actorID, targetID, reqID, ip, ua, piiDigest, prevHash sql.NullString
	var createdAt SQLTime
	if err := row.Scan(&evt.ID, &evt.WorkspaceID, &actorID, &evt.ActorKind, &evt.Action, &evt.TargetType, &targetID, &evt.Outcome, &reqID, &evt.Metadata, &ip, &ua, &piiDigest, &prevHash, &evt.Hash, &createdAt); err != nil {
		return AuditEvent{}, err
	}
	evt.ActorID = actorID.String
	evt.TargetID = targetID.String
	evt.RequestID = reqID.String
	evt.IP = ip.String
	evt.UserAgent = ua.String
	evt.PIIDigest = piiDigest.String
	evt.PrevHash = prevHash.String
	evt.CreatedAt = createdAt.Time()
	return evt, nil
}

// AuditChainHead returns the total audit event count and latest hash head for daily digest verification.
func (s *Store) AuditChainHead(ctx context.Context) (int64, string, error) {
	var count int64
	if err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event;`).Scan(&count); err != nil {
		return 0, "", err
	}
	var head sql.NullString
	err := s.reader.QueryRowContext(ctx, `SELECT hash FROM audit_event ORDER BY created_at DESC, id DESC LIMIT 1;`).Scan(&head)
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

// PruneAndPseudonymizeAuditEvents verifies chain integrity fail-closed, records an immutable
// audit_checkpoint before pruning rows older than pruneBefore, and scrubs PII (actor_id, ip,
// user_agent, sensitive target_id and metadata keys) on rows older than pseudonymizeBefore
// WITHOUT dropping append-only triggers or rewriting any existing row hashes (F7/F8).
func (s *Store) PruneAndPseudonymizeAuditEvents(ctx context.Context, pseudonymizeBefore, pruneBefore time.Time) (AuditRetentionResult, error) {
	var res AuditRetentionResult
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if s.isPostgres() {
			if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(?);`, pgAuditChainLockID); err != nil {
				return err
			}
		}
		// Fail closed: never launder tampering during maintenance.
		ok, err := verifyAuditChainQ(ctx, tx)
		if err != nil {
			return err
		}
		if !ok {
			return ErrAuditChainTampered
		}

		// 1) Checkpoint-anchored pruning of rows older than pruneBefore (never rewrites kept hashes).
		if !pruneBefore.IsZero() {
			pruneStr := formatTime(pruneBefore.UTC())
			var pruneCount int64
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event WHERE created_at < ?;`, pruneStr).Scan(&pruneCount); err != nil {
				return err
			}
			if pruneCount > 0 {
				var lastPrunedID, lastPrunedHash string
				if err := tx.QueryRowContext(ctx, `SELECT id, hash FROM audit_event WHERE created_at < ? ORDER BY created_at DESC, id DESC LIMIT 1;`, pruneStr).Scan(&lastPrunedID, &lastPrunedHash); err != nil {
					return err
				}
				var firstKeptID, firstKeptPrev sql.NullString
				if err := tx.QueryRowContext(ctx, `SELECT id, prev_hash FROM audit_event WHERE created_at >= ? ORDER BY created_at ASC, id ASC LIMIT 1;`, pruneStr).Scan(&firstKeptID, &firstKeptPrev); err != nil && !errors.Is(err, sql.ErrNoRows) {
					return err
				}
				if _, err := tx.ExecContext(ctx, `
					INSERT INTO audit_checkpoint (id, pruned_before, pruned_count, last_pruned_id, last_pruned_hash, first_kept_id, first_kept_prev_hash, created_at)
					VALUES (?, ?, ?, ?, ?, ?, ?, ?);`,
					ids.New(), pruneStr, pruneCount, lastPrunedID, lastPrunedHash, firstKeptID, firstKeptPrev, formatTime(time.Now().UTC()),
				); err != nil {
					return err
				}
				delRes, err := tx.ExecContext(ctx, `DELETE FROM audit_event WHERE created_at < ?;`, pruneStr)
				if err != nil {
					return err
				}
				if n, _ := delRes.RowsAffected(); n > 0 {
					res.Pruned = n
				}
			}
		}

		// 2) Pseudonymize PII on rows older than pseudonymizeBefore (keeping hash, prev_hash, pii_digest intact).
		if !pseudonymizeBefore.IsZero() {
			pseudoStr := formatTime(pseudonymizeBefore.UTC())
			pseudoSQL := `
				UPDATE audit_event
				SET actor_id = NULL,
					ip = NULL,
					user_agent = NULL,
					target_id = CASE
						WHEN target_type IN ('user', 'invite', 'email', 'member', 'membership') OR target_id LIKE '%@%'
						THEN 'redacted'
						ELSE target_id
					END,
					metadata = CASE
						WHEN json_valid(metadata) THEN json_set(
							json_remove(metadata, '$.email', '$.invite_email', '$.invited_email', '$.target_email', '$.actor_email', '$.ip', '$.user_agent', '$.name', '$.display_name'),
							'$.pseudonymized', 1
						)
						ELSE '{"pseudonymized":1}'
					END
				WHERE created_at < ?
				  AND pii_digest IS NOT NULL
				  AND (
					actor_id IS NOT NULL
					OR ip IS NOT NULL
					OR user_agent IS NOT NULL
					OR COALESCE(json_extract(metadata, '$.pseudonymized'), 0) != 1
				  );`
			if s.isPostgres() {
				pseudoSQL = `
				UPDATE audit_event
				SET actor_id = NULL,
					ip = NULL,
					user_agent = NULL,
					target_id = CASE
						WHEN target_type IN ('user', 'invite', 'email', 'member', 'membership') OR target_id LIKE '%@%'
						THEN 'redacted'
						ELSE target_id
					END,
					metadata = (
						CASE
							WHEN jsonb_typeof(metadata) = 'object' THEN metadata - ARRAY['email', 'invite_email', 'invited_email', 'target_email', 'actor_email', 'ip', 'user_agent', 'name', 'display_name']
							ELSE '{}'::jsonb
						END
					) || '{"pseudonymized":1}'::jsonb
				WHERE created_at < ?
				  AND pii_digest IS NOT NULL
				  AND (
					actor_id IS NOT NULL
					OR ip IS NOT NULL
					OR user_agent IS NOT NULL
					OR NOT (metadata @> '{"pseudonymized":1}'::jsonb)
				  );`
			}
			updRes, err := tx.ExecContext(ctx, pseudoSQL, pseudoStr)
			if err != nil {
				return err
			}
			if n, _ := updRes.RowsAffected(); n > 0 {
				res.Pseudonymized = n
			}
		}
		return nil
	})
	return res, err
}

func computeAuditPIIDigest(actorID, targetID, metadata, ip, userAgent string) string {
	payload := fmt.Sprintf("%s|%s|%s|%s|%s", actorID, targetID, metadata, ip, userAgent)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
}

func computeAuditHashV2(prevHash, id, createdAtStr, workspaceID, actorKind, action, targetType, outcome, requestID, piiDigest string) string {
	payload := fmt.Sprintf(
		"v2|%s|%s|%s|%s|%s|%s|%s|%s|%s|%s",
		prevHash, id, createdAtStr, workspaceID,
		actorKind, action, targetType, outcome, requestID, piiDigest,
	)
	return fmt.Sprintf("%x", sha256.Sum256([]byte(payload)))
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
