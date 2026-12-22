package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type RemoteOutboxItem struct {
	DeviceSeq        int64      `json:"device_seq"`
	UserID           string     `json:"user_id"`
	ConnID           string     `json:"conn_id"`
	BatchID          string     `json:"batch_id"`
	PageID           string     `json:"page_id"`
	PageTitle        string     `json:"page_title"`
	Method           string     `json:"method"`
	Path             string     `json:"path"`
	BaseVersion      int64      `json:"base_version"`
	Body             string     `json:"body"`
	State            string     `json:"state"`
	Attempts         int        `json:"attempts"`
	LastError        string     `json:"last_error,omitempty"`
	ConflictSnapshot string     `json:"conflict_snapshot,omitempty"`
	NextRetryAt      *time.Time `json:"next_retry_at,omitempty"`
	CreatedAt        time.Time  `json:"created_at"`
	UpdatedAt        time.Time  `json:"updated_at"`
}

type RemoteOutboxCounts struct {
	Pending  int `json:"pending"`
	Sending  int `json:"sending"`
	Conflict int `json:"conflict"`
	Dead     int `json:"dead"`
}

type EnqueueOutboxInput struct {
	UserID      string
	ConnID      string
	BatchID     string
	PageID      string
	PageTitle   string
	Method      string
	Path        string
	BaseVersion int64
	Body        string
	Now         time.Time
}

func (s *Store) outboxSelectCols() string {
	bodyCol := "body"
	if s.isPostgres() {
		bodyCol = "body::text"
	}
	return "device_seq, user_id, conn_id, batch_id, page_id, page_title, method, path, base_version, " + bodyCol + ", state, attempts, last_error, conflict_snapshot, next_retry_at, created_at, updated_at"
}

func scanRemoteOutboxItem(row rowScanner) (RemoteOutboxItem, error) {
	var item RemoteOutboxItem
	var conflictSnap sql.NullString
	var nextRetryAt SQLNullTime
	var createdAt, updatedAt SQLTime
	if err := row.Scan(
		&item.DeviceSeq, &item.UserID, &item.ConnID, &item.BatchID, &item.PageID, &item.PageTitle,
		&item.Method, &item.Path, &item.BaseVersion, &item.Body, &item.State, &item.Attempts,
		&item.LastError, &conflictSnap, &nextRetryAt, &createdAt, &updatedAt,
	); err != nil {
		return RemoteOutboxItem{}, err
	}
	item.ConflictSnapshot = conflictSnap.String
	item.NextRetryAt = nextRetryAt.Ptr()
	item.CreatedAt = createdAt.Time()
	item.UpdatedAt = updatedAt.Time()
	return item, nil
}

// EnqueueRemoteOutbox durably enqueues a federated write batch, deduplicating on (conn_id, batch_id)
// and coalescing consecutive pending update_text-only batches on the same (conn_id, page_id).
func (s *Store) EnqueueRemoteOutbox(ctx context.Context, in EnqueueOutboxInput) (RemoteOutboxItem, error) {
	if strings.TrimSpace(in.UserID) == "" || strings.TrimSpace(in.ConnID) == "" || strings.TrimSpace(in.BatchID) == "" || strings.TrimSpace(in.Path) == "" {
		return RemoteOutboxItem{}, errors.New("user_id, conn_id, batch_id, and path are required")
	}
	method := strings.ToUpper(strings.TrimSpace(in.Method))
	if method == "" {
		method = "POST"
	}
	body := strings.TrimSpace(in.Body)
	if body == "" {
		body = "{}"
	}
	if !json.Valid([]byte(body)) {
		return RemoteOutboxItem{}, errors.New("outbox body must be valid JSON")
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	cols := s.outboxSelectCols()

	var out RemoteOutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// 1. Idempotency check on (conn_id, batch_id).
		// #nosec G202 -- cols is a constant column list
		existing, err := scanRemoteOutboxItem(tx.QueryRowContext(ctx,
			`SELECT `+cols+` FROM remote_outbox WHERE conn_id = ? AND batch_id = ?;`,
			in.ConnID, in.BatchID,
		))
		if err == nil {
			out = existing
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		// 2. Coalesce consecutive pending update_text-only page ops batches on the same (conn_id, page_id).
		if inOps, ok := parseUpdateTextOnlyBatch(method, in.Path, in.PageID, body); ok {
			// #nosec G202 -- cols is a constant column list
			latest, lerr := scanRemoteOutboxItem(tx.QueryRowContext(ctx,
				`SELECT `+cols+` FROM remote_outbox WHERE conn_id = ? AND page_id = ? ORDER BY device_seq DESC LIMIT 1;`,
				in.ConnID, in.PageID,
			))
			if lerr == nil && latest.State == "pending" && latest.Attempts == 0 {
				if latestOps, lok := parseUpdateTextOnlyBatch(latest.Method, latest.Path, latest.PageID, latest.Body); lok {
					mergedBody, merr := coalesceUpdateTextBatches(latestOps, inOps)
					if merr != nil {
						return merr
					}
					// #nosec G202 -- cols is a constant column list
					updated, uerr := scanRemoteOutboxItem(tx.QueryRowContext(ctx, `
						UPDATE remote_outbox
						SET body = ?,
							page_title = CASE WHEN ? != '' THEN ? ELSE page_title END,
							updated_at = ?
						WHERE device_seq = ?
						RETURNING `+cols+`;`,
						mergedBody, in.PageTitle, in.PageTitle, nowStr, latest.DeviceSeq,
					))
					if uerr != nil {
						return uerr
					}
					out = updated
					return nil
				}
			} else if lerr != nil && !errors.Is(lerr, sql.ErrNoRows) {
				return lerr
			}
		}

		// 3. Insert new outbox row.
		// #nosec G202 -- cols is a constant column list
		inserted, ierr := scanRemoteOutboxItem(tx.QueryRowContext(ctx, `
			INSERT INTO remote_outbox (
				user_id, conn_id, batch_id, page_id, page_title, method, path, base_version, body, state, attempts, last_error, created_at, updated_at
			) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, 'pending', 0, '', ?, ?)
			RETURNING `+cols+`;`,
			in.UserID, in.ConnID, in.BatchID, in.PageID, in.PageTitle, method, in.Path, in.BaseVersion, body, nowStr, nowStr,
		))
		if ierr != nil {
			return ierr
		}
		out = inserted
		return nil
	})
	return out, err
}

// ListRemoteOutbox returns queued outbox items for userID (optionally filtered by connID) in FIFO device_seq order.
func (s *Store) ListRemoteOutbox(ctx context.Context, userID, connID string) ([]RemoteOutboxItem, error) {
	cols := s.outboxSelectCols()
	var rows *sql.Rows
	var err error
	if connID != "" {
		// #nosec G202 -- cols is a constant column list
		rows, err = s.reader.QueryContext(ctx,
			`SELECT `+cols+` FROM remote_outbox WHERE user_id = ? AND conn_id = ? ORDER BY device_seq ASC;`,
			userID, connID,
		)
	} else {
		// #nosec G202 -- cols is a constant column list
		rows, err = s.reader.QueryContext(ctx,
			`SELECT `+cols+` FROM remote_outbox WHERE user_id = ? ORDER BY device_seq ASC;`,
			userID,
		)
	}
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []RemoteOutboxItem
	for rows.Next() {
		item, err := scanRemoteOutboxItem(rows)
		if err != nil {
			return nil, err
		}
		items = append(items, item)
	}
	return items, rows.Err()
}

// CountRemoteOutboxStates returns counts grouped by outbox state for userID (and optional connID).
func (s *Store) CountRemoteOutboxStates(ctx context.Context, userID, connID string) (RemoteOutboxCounts, error) {
	var rows *sql.Rows
	var err error
	if connID != "" {
		rows, err = s.reader.QueryContext(ctx,
			`SELECT state, COUNT(*) FROM remote_outbox WHERE user_id = ? AND conn_id = ? GROUP BY state;`,
			userID, connID,
		)
	} else {
		rows, err = s.reader.QueryContext(ctx,
			`SELECT state, COUNT(*) FROM remote_outbox WHERE user_id = ? GROUP BY state;`,
			userID,
		)
	}
	if err != nil {
		return RemoteOutboxCounts{}, err
	}
	defer rows.Close()

	var counts RemoteOutboxCounts
	for rows.Next() {
		var st string
		var cnt int
		if err := rows.Scan(&st, &cnt); err != nil {
			return RemoteOutboxCounts{}, err
		}
		switch st {
		case "pending":
			counts.Pending = cnt
		case "sending":
			counts.Sending = cnt
		case "conflict":
			counts.Conflict = cnt
		case "dead":
			counts.Dead = cnt
		}
	}
	return counts, rows.Err()
}

// ListDueOutboxConns returns distinct connection IDs with at least one claimable due pending batch.
func (s *Store) ListDueOutboxConns(ctx context.Context, now time.Time) ([]string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT o.conn_id
		FROM remote_outbox o
		WHERE o.state = 'pending'
		  AND (o.next_retry_at IS NULL OR o.next_retry_at <= ?)
		  AND NOT EXISTS (
			SELECT 1 FROM remote_outbox b
			WHERE b.conn_id = o.conn_id
			  AND b.page_id = o.page_id
			  AND (
				b.state IN ('sending', 'conflict', 'dead')
				OR (b.state = 'pending' AND b.device_seq < o.device_seq)
			  )
		  )
		ORDER BY o.conn_id ASC;`, nowStr)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var conns []string
	for rows.Next() {
		var cid string
		if err := rows.Scan(&cid); err != nil {
			return nil, err
		}
		conns = append(conns, cid)
	}
	return conns, rows.Err()
}

// ClaimNextOutboxBatch atomically claims the oldest due pending batch for connID whose page_id
// has no existing 'sending' or 'conflict' row, setting state='sending' and incrementing attempts.
func (s *Store) ClaimNextOutboxBatch(ctx context.Context, connID string, now time.Time) (RemoteOutboxItem, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	cols := s.outboxSelectCols()
	skipLocked := ""
	if s.isPostgres() {
		skipLocked = "\n\t\t\t\tFOR UPDATE SKIP LOCKED"
	}

	var claimed RemoteOutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// #nosec G202 -- cols and skipLocked are static dialect-selected fragments
		q := `
			UPDATE remote_outbox
			SET state = 'sending',
				attempts = attempts + 1,
				updated_at = ?
			WHERE device_seq = (
				SELECT o.device_seq
				FROM remote_outbox o
				WHERE o.conn_id = ?
				  AND o.state = 'pending'
				  AND (o.next_retry_at IS NULL OR o.next_retry_at <= ?)
				  AND NOT EXISTS (
					SELECT 1 FROM remote_outbox b
					WHERE b.conn_id = o.conn_id
					  AND b.page_id = o.page_id
					  AND (
						b.state IN ('sending', 'conflict', 'dead')
						OR (b.state = 'pending' AND b.device_seq < o.device_seq)
					  )
				  )
				ORDER BY o.device_seq ASC
				LIMIT 1` + skipLocked + `
			)
			RETURNING ` + cols + `;`
		item, err := scanRemoteOutboxItem(tx.QueryRowContext(ctx, q, nowStr, connID, nowStr))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		claimed = item
		return nil
	})
	return claimed, err
}

// MarkOutboxAcked deletes an acknowledged outbox batch by device_seq.
func (s *Store) MarkOutboxAcked(ctx context.Context, deviceSeq int64) error {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM remote_outbox WHERE device_seq = ?;`, deviceSeq)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkOutboxConflict marks an outbox batch as 'conflict' and records the error and remote snapshot JSON.
func (s *Store) MarkOutboxConflict(ctx context.Context, deviceSeq int64, errMsg, snapshotJSON string) error {
	nowStr := formatTime(time.Now().UTC())
	res, err := s.writer.ExecContext(ctx, `
		UPDATE remote_outbox
		SET state = 'conflict',
			last_error = ?,
			conflict_snapshot = ?,
			next_retry_at = NULL,
			updated_at = ?
		WHERE device_seq = ?;`,
		errMsg, nullString(snapshotJSON), nowStr, deviceSeq,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkOutboxRetry transitions a failed batch back to 'pending' with nextRetryAt, or 'dead' once attempts >= maxAttempts.
func (s *Store) MarkOutboxRetry(ctx context.Context, deviceSeq int64, errMsg string, nextRetryAt time.Time, maxAttempts int) error {
	if maxAttempts <= 0 {
		maxAttempts = 6
	}
	if nextRetryAt.IsZero() {
		nextRetryAt = time.Now().UTC()
	}
	nowStr := formatTime(time.Now().UTC())
	nextStr := formatTime(nextRetryAt)
	res, err := s.writer.ExecContext(ctx, `
		UPDATE remote_outbox
		SET state = CASE WHEN attempts >= ? THEN 'dead' ELSE 'pending' END,
			last_error = ?,
			next_retry_at = CASE WHEN attempts >= ? THEN NULL ELSE ? END,
			updated_at = ?
		WHERE device_seq = ?;`,
		maxAttempts, errMsg, maxAttempts, nextStr, nowStr, deviceSeq,
	)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// ResetOutboxItemForRetry resets a conflicted or dead outbox item owned by userID back to 'pending'.
func (s *Store) ResetOutboxItemForRetry(ctx context.Context, userID string, deviceSeq int64, newBody string, newBaseVersion int64) (RemoteOutboxItem, error) {
	trimmedBody := strings.TrimSpace(newBody)
	if trimmedBody != "" && !json.Valid([]byte(trimmedBody)) {
		return RemoteOutboxItem{}, errors.New("new outbox body must be valid JSON")
	}
	nowStr := formatTime(time.Now().UTC())
	cols := s.outboxSelectCols()

	var out RemoteOutboxItem
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// #nosec G202 -- cols is a constant column list
		item, err := scanRemoteOutboxItem(tx.QueryRowContext(ctx, `
			UPDATE remote_outbox
			SET state = 'pending',
				attempts = 0,
				last_error = '',
				conflict_snapshot = NULL,
				next_retry_at = NULL,
				body = CASE WHEN ? != '' THEN ? ELSE body END,
				base_version = CASE WHEN ? > 0 THEN ? ELSE base_version END,
				updated_at = ?
			WHERE user_id = ? AND device_seq = ?
			RETURNING `+cols+`;`,
			trimmedBody, trimmedBody, newBaseVersion, newBaseVersion, nowStr, userID, deviceSeq,
		))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		out = item
		return nil
	})
	return out, err
}

// DiscardOutboxItem deletes a queued/conflicted/dead outbox item owned by userID.
func (s *Store) DiscardOutboxItem(ctx context.Context, userID string, deviceSeq int64) error {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM remote_outbox WHERE user_id = ? AND device_seq = ?;`, userID, deviceSeq)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

type parsedOutboxOpsBatch struct {
	envelope map[string]any
	ops      []map[string]any
}

func parseUpdateTextOnlyBatch(method, path, pageID, rawBody string) (parsedOutboxOpsBatch, bool) {
	if strings.ToUpper(strings.TrimSpace(method)) != "POST" || strings.TrimSpace(pageID) == "" {
		return parsedOutboxOpsBatch{}, false
	}
	cleanPath := strings.SplitN(strings.TrimSpace(path), "?", 2)[0]
	if !strings.HasSuffix(cleanPath, "/ops") {
		return parsedOutboxOpsBatch{}, false
	}
	var env map[string]any
	if err := json.Unmarshal([]byte(rawBody), &env); err != nil {
		return parsedOutboxOpsBatch{}, false
	}
	rawOps, ok := env["ops"].([]any)
	if !ok || len(rawOps) == 0 {
		return parsedOutboxOpsBatch{}, false
	}
	ops := make([]map[string]any, 0, len(rawOps))
	for _, item := range rawOps {
		opMap, ok := item.(map[string]any)
		if !ok {
			return parsedOutboxOpsBatch{}, false
		}
		kind, _ := opMap["kind"].(string)
		if kind == "" {
			kind, _ = opMap["op"].(string)
		}
		if kind != "update_text" {
			return parsedOutboxOpsBatch{}, false
		}
		if outboxOpBlockID(opMap) == "" {
			return parsedOutboxOpsBatch{}, false
		}
		ops = append(ops, opMap)
	}
	return parsedOutboxOpsBatch{envelope: env, ops: ops}, true
}

func outboxOpBlockID(op map[string]any) string {
	if bid, _ := op["block_id"].(string); bid != "" {
		return bid
	}
	if cbid, _ := op["client_block_id"].(string); cbid != "" {
		return cbid
	}
	return ""
}

func outboxOpField(op map[string]any) string {
	if f, _ := op["field"].(string); f != "" {
		return f
	}
	return "text"
}

func coalesceUpdateTextBatches(base, incoming parsedOutboxOpsBatch) (string, error) {
	merged := make([]map[string]any, len(base.ops))
	indexByKey := make(map[string]int, len(base.ops))
	for i, op := range base.ops {
		merged[i] = op
		key := outboxOpBlockID(op) + "\x00" + outboxOpField(op)
		indexByKey[key] = i
	}
	for _, inc := range incoming.ops {
		key := outboxOpBlockID(inc) + "\x00" + outboxOpField(inc)
		if idx, exists := indexByKey[key]; exists {
			prev := merged[idx]
			if prevVer, ok := prev["block_version"]; ok {
				if vFloat, ok := prevVer.(float64); ok && vFloat > 0 {
					inc["block_version"] = prevVer
				}
			}
			merged[idx] = inc
		} else {
			indexByKey[key] = len(merged)
			merged = append(merged, inc)
		}
	}
	base.envelope["ops"] = merged
	b, err := json.Marshal(base.envelope)
	if err != nil {
		return "", fmt.Errorf("marshal coalesced outbox batch: %w", err)
	}
	return string(b), nil
}
