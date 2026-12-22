package store

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strings"
	"time"
)

type PurgeReport struct {
	PagesPurged    int64
	BlocksPurged   int64
	CommentsPurged int64
	FilesPurged    int64
	OrphanedSHA256 []string
}

type AuditPseudonymizationReport struct {
	EventsPseudonymized int64
	UsersScrubbed       int64
}

type purgePageTarget struct {
	id    string
	depth int
}

// PurgeExpiredTrash hard-deletes trashed pages, blocks, and comments older than olderThan
// in strict bottom-up foreign-key order inside a single write transaction.
// Share links and audit_event rows are never cascade-deleted (share links are revoked & unlinked).
func (s *Store) PurgeExpiredTrash(ctx context.Context, olderThan time.Time) (PurgeReport, error) {
	cutoff := formatTime(olderThan)
	var report PurgeReport

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		// 1. Collect expired trashed page IDs plus any row pages belonging to collections hosted by those pages.
		pageRows, err := tx.QueryContext(ctx, `
			SELECT id, depth FROM page
			WHERE deleted_at IS NOT NULL AND deleted_at <= ?
			UNION
			SELECT rp.id, rp.depth FROM page rp
			JOIN collection c ON c.id = rp.collection_id
			JOIN page hp ON hp.id = c.page_id
			WHERE hp.deleted_at IS NOT NULL AND hp.deleted_at <= ?;`, cutoff, cutoff)
		if err != nil {
			return err
		}
		var pageTargets []purgePageTarget
		pageIDSet := make(map[string]struct{})
		for pageRows.Next() {
			var pt purgePageTarget
			if err := pageRows.Scan(&pt.id, &pt.depth); err != nil {
				_ = pageRows.Close()
				return err
			}
			if _, seen := pageIDSet[pt.id]; !seen {
				pageIDSet[pt.id] = struct{}{}
				pageTargets = append(pageTargets, pt)
			}
		}
		if err := pageRows.Close(); err != nil {
			return err
		}
		if err := pageRows.Err(); err != nil {
			return err
		}

		candidateSHAs := make(map[string]struct{})
		if err := s.purgePageTargetsTx(ctx, tx, cutoff, pageTargets, candidateSHAs, &report); err != nil {
			return err
		}

		// 10. Purge expired standalone trashed blocks (on live pages) bottom-up
		bRows, err := tx.QueryContext(ctx, `SELECT id FROM block WHERE deleted_at IS NOT NULL AND deleted_at <= ?;`, cutoff)
		if err != nil {
			return err
		}
		var expiredBlockIDs []string
		for bRows.Next() {
			var bid string
			if err := bRows.Scan(&bid); err != nil {
				_ = bRows.Close()
				return err
			}
			expiredBlockIDs = append(expiredBlockIDs, bid)
		}
		if err := bRows.Close(); err != nil {
			return err
		}
		if len(expiredBlockIDs) > 0 {
			bph := placeholdersFor(len(expiredBlockIDs))
			bArgs := stringsToAny(expiredBlockIDs)
			// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
			if _, err := tx.ExecContext(ctx, `DELETE FROM lease WHERE block_id IN (`+bph+`);`, bArgs...); err != nil {
				return err
			}
			// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
			if _, err := tx.ExecContext(ctx, `DELETE FROM block_revision WHERE block_id IN (`+bph+`);`, bArgs...); err != nil {
				return err
			}
			for d := 4; d >= 0; d-- {
				dArgs := append([]any{d}, bArgs...)
				// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
				res, err := tx.ExecContext(ctx, `DELETE FROM block WHERE depth = ? AND id IN (`+bph+`);`, dArgs...)
				if err != nil {
					return err
				}
				n, _ := res.RowsAffected()
				report.BlocksPurged += n
			}
		}

		// 11. Purge expired soft-deleted comments
		cRes, err := tx.ExecContext(ctx, `DELETE FROM comment WHERE deleted_at IS NOT NULL AND deleted_at <= ?;`, cutoff)
		if err != nil {
			return err
		}
		report.CommentsPurged, _ = cRes.RowsAffected()

		// 12. Purge expired soft-deleted file rows (e.g. from deleted/replaced media blocks)
		if err := collectFileSHAsTx(ctx, tx, candidateSHAs, `SELECT DISTINCT sha256 FROM file WHERE deleted_at IS NOT NULL AND deleted_at <= ?;`, cutoff); err != nil {
			return err
		}
		efRes, err := tx.ExecContext(ctx, `DELETE FROM file WHERE deleted_at IS NOT NULL AND deleted_at <= ?;`, cutoff)
		if err != nil {
			return err
		}
		if n, _ := efRes.RowsAffected(); n > 0 {
			report.FilesPurged += n
		}

		return collectOrphanedSHAsTx(ctx, tx, candidateSHAs, &report)
	})

	return report, err
}

// PurgeTrashedPages permanently deletes the specified soft-deleted pages in workspaceID
// (along with their trashed descendant subtrees and hosted collection row pages).
func (s *Store) PurgeTrashedPages(ctx context.Context, workspaceID string, seedPageIDs []string, now time.Time) (PurgeReport, error) {
	var report PurgeReport
	if workspaceID == "" || len(seedPageIDs) == 0 {
		return report, nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)
	seedPH, seedArgs := inClauseArgs(seedPageIDs)

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		qArgs := make([]any, 0, 3+len(seedArgs))
		qArgs = append(qArgs, workspaceID)
		qArgs = append(qArgs, seedArgs...)
		qArgs = append(qArgs, workspaceID, workspaceID)
		// #nosec G202 -- seedPH only expands fixed "?,?" placeholders for parameterized IDs
		pageRows, err := tx.QueryContext(ctx, `
			WITH RECURSIVE sub(id, depth, lvl) AS (
				SELECT id, depth, 0 FROM page
				WHERE workspace_id = ? AND id IN (`+seedPH+`) AND deleted_at IS NOT NULL
				UNION ALL
				SELECT p.id, p.depth, s.lvl + 1 FROM page p
				JOIN sub s ON p.parent_page_id = s.id AND p.workspace_id = ?
				WHERE p.deleted_at IS NOT NULL AND s.lvl < 10
			)
			SELECT id, depth FROM sub
			UNION
			SELECT rp.id, rp.depth FROM page rp
			JOIN collection c ON c.id = rp.collection_id AND c.workspace_id = rp.workspace_id
			WHERE rp.workspace_id = ? AND rp.kind = 'row' AND c.page_id IN (SELECT id FROM sub);`, qArgs...)
		if err != nil {
			return err
		}
		var pageTargets []purgePageTarget
		pageIDSet := make(map[string]struct{})
		for pageRows.Next() {
			var pt purgePageTarget
			if err := pageRows.Scan(&pt.id, &pt.depth); err != nil {
				_ = pageRows.Close()
				return err
			}
			if _, seen := pageIDSet[pt.id]; !seen {
				pageIDSet[pt.id] = struct{}{}
				pageTargets = append(pageTargets, pt)
			}
		}
		if err := pageRows.Close(); err != nil {
			return err
		}
		if err := pageRows.Err(); err != nil {
			return err
		}
		if len(pageTargets) == 0 {
			return nil
		}

		candidateSHAs := make(map[string]struct{})
		if err := s.purgePageTargetsTx(ctx, tx, nowStr, pageTargets, candidateSHAs, &report); err != nil {
			return err
		}
		return collectOrphanedSHAsTx(ctx, tx, candidateSHAs, &report)
	})
	return report, err
}

func collectFileSHAsTx(ctx context.Context, tx *sql.Tx, candidateSHAs map[string]struct{}, query string, qargs ...any) error {
	fRows, ferr := tx.QueryContext(ctx, query, qargs...)
	if ferr != nil {
		return ferr
	}
	defer fRows.Close()
	for fRows.Next() {
		var sha string
		if err := fRows.Scan(&sha); err != nil {
			return err
		}
		if sha != "" {
			candidateSHAs[sha] = struct{}{}
		}
	}
	return fRows.Err()
}

func collectOrphanedSHAsTx(ctx context.Context, tx *sql.Tx, candidateSHAs map[string]struct{}, report *PurgeReport) error {
	for sha := range candidateSHAs {
		var rem int
		if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM file WHERE sha256 = ?;`, sha).Scan(&rem); err != nil {
			return err
		}
		if rem == 0 {
			report.OrphanedSHA256 = append(report.OrphanedSHA256, sha)
		}
	}
	return nil
}

func (s *Store) purgePageTargetsTx(ctx context.Context, tx *sql.Tx, cutoff string, pageTargets []purgePageTarget, candidateSHAs map[string]struct{}, report *PurgeReport) error {
	if len(pageTargets) == 0 {
		return nil
	}
	pageIDs := make([]string, 0, len(pageTargets))
	for _, pt := range pageTargets {
		pageIDs = append(pageIDs, pt.id)
	}
	ph := placeholdersFor(len(pageIDs))
	args := stringsToAny(pageIDs)

	collectFileSQL := `
		SELECT DISTINCT sha256 FROM file
		WHERE page_id IN (` + ph + `)
		   OR id IN (
		     SELECT json_extract(b.props, '$.file_id')
		     FROM block b
		     WHERE b.page_id IN (` + ph + `) AND b.type IN ('image', 'file')
		       AND json_extract(b.props, '$.file_id') IS NOT NULL
		   );`
	// #nosec G202 -- static placeholders built from a count; values are bound args
	deleteFileSQL := `
		DELETE FROM file
		WHERE page_id IN (` + ph + `)
		   OR (
		     id IN (
		       SELECT json_extract(b.props, '$.file_id')
		       FROM block b
		       WHERE b.page_id IN (` + ph + `) AND b.type IN ('image', 'file')
		         AND json_extract(b.props, '$.file_id') IS NOT NULL
		     )
		     AND NOT EXISTS (
		       SELECT 1 FROM block lb
		       JOIN page lp ON lp.id = lb.page_id AND lp.workspace_id = lb.workspace_id
		       WHERE lb.workspace_id = file.workspace_id
		         AND lb.deleted_at IS NULL AND lp.deleted_at IS NULL
		         AND lb.page_id NOT IN (` + ph + `)
		         AND lb.type IN ('image', 'file')
		         AND json_extract(lb.props, '$.file_id') = file.id
		     )
		   );`
	if s.isPostgres() {
		collectFileSQL = `
		SELECT DISTINCT sha256 FROM file
		WHERE page_id IN (` + ph + `)
		   OR id::text IN (
		     SELECT b.props->>'file_id'
		     FROM block b
		     WHERE b.page_id IN (` + ph + `) AND b.type IN ('image', 'file')
		       AND NULLIF(b.props->>'file_id', '') IS NOT NULL
		   );`
		deleteFileSQL = `
		DELETE FROM file
		WHERE page_id IN (` + ph + `)
		   OR (
		     id::text IN (
		       SELECT b.props->>'file_id'
		       FROM block b
		       WHERE b.page_id IN (` + ph + `) AND b.type IN ('image', 'file')
		         AND NULLIF(b.props->>'file_id', '') IS NOT NULL
		     )
		     AND NOT EXISTS (
		       SELECT 1 FROM block lb
		       JOIN page lp ON lp.id = lb.page_id AND lp.workspace_id = lb.workspace_id
		       WHERE lb.workspace_id = file.workspace_id
		         AND lb.deleted_at IS NULL AND lp.deleted_at IS NULL
		         AND lb.page_id NOT IN (` + ph + `)
		         AND lb.type IN ('image', 'file')
		         AND lb.props->>'file_id' = file.id::text
		     )
		   );`
	}
	if err := collectFileSHAsTx(ctx, tx, candidateSHAs, collectFileSQL, append(append([]any{}, args...), args...)...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	fRes, err := tx.ExecContext(ctx, deleteFileSQL, append(append(append([]any{}, args...), args...), args...)...)
	if err != nil {
		return err
	}
	if n, _ := fRes.RowsAffected(); n > 0 {
		report.FilesPurged += n
	}

	// Leases, revisions, comments & threads
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM lease WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM block_revision WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM comment WHERE page_id IN (`+ph+`) OR thread_id IN (SELECT id FROM thread WHERE page_id IN (`+ph+`));`, append(append([]any{}, args...), args...)...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM thread WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// Row values
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM row_values WHERE row_page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// Page ACLs, links, aliases, user state, watches, access requests, notifications
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_acl WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_link WHERE source_page_id IN (`+ph+`) OR target_page_id IN (`+ph+`);`, append(append([]any{}, args...), args...)...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_slug_alias WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM user_page_state WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_watch WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM access_request WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM notification WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}
	// Revoke share links pointing to purged pages (never delete share_link rows)
	revokeArgs := append([]any{cutoff}, args...)
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `UPDATE share_link SET revoked_at = COALESCE(revoked_at, ?), page_id = NULL WHERE page_id IN (`+ph+`);`, revokeArgs...); err != nil {
		return err
	}
	if !s.isPostgres() {
		// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
		if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE page_id IN (`+ph+`);`, args...); err != nil {
			return err
		}
	}

	// Blocks bottom-up by depth 4 -> 0
	for d := 4; d >= 0; d-- {
		dArgs := append([]any{d}, args...)
		// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
		res, err := tx.ExecContext(ctx, `DELETE FROM block WHERE depth = ? AND page_id IN (`+ph+`);`, dArgs...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		report.BlocksPurged += n
	}

	// Collections, properties, views hosted by purged pages: null page.collection_id first
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `UPDATE page SET collection_id = NULL WHERE collection_id IN (SELECT id FROM collection WHERE page_id IN (`+ph+`));`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM view_config WHERE view_id IN (SELECT v.id FROM view v JOIN collection c ON c.id = v.collection_id WHERE c.page_id IN (`+ph+`));`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM view WHERE collection_id IN (SELECT id FROM collection WHERE page_id IN (`+ph+`));`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM property WHERE collection_id IN (SELECT id FROM collection WHERE page_id IN (`+ph+`));`, args...); err != nil {
		return err
	}
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	if _, err := tx.ExecContext(ctx, `DELETE FROM collection WHERE page_id IN (`+ph+`);`, args...); err != nil {
		return err
	}

	// Host & row pages bottom-up by depth 9 -> 0
	for d := MaxPageDepth; d >= 0; d-- {
		dArgs := append([]any{d}, args...)
		// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
		res, err := tx.ExecContext(ctx, `DELETE FROM page WHERE depth = ? AND id IN (`+ph+`);`, dArgs...)
		if err != nil {
			return err
		}
		n, _ := res.RowsAffected()
		report.PagesPurged += n
	}
	return nil
}

// PruneOldRevisions deletes block_revision rows older than olderThan while preserving
// the newest revision for every block.
func (s *Store) PruneOldRevisions(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `
		DELETE FROM block_revision
		WHERE created_at < ?
		AND id NOT IN (
			SELECT id FROM (
				SELECT id, ROW_NUMBER() OVER (PARTITION BY block_id ORDER BY block_version DESC, id DESC) AS rn
				FROM block_revision
			) AS latest WHERE rn = 1
		);`, formatTime(olderThan))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) PruneExpiredSessions(ctx context.Context, now, idleBefore time.Time) (int64, error) {
	return s.PruneSessions(ctx, now, idleBefore)
}

func (s *Store) PruneExpiredIdempotencyKeys(ctx context.Context, now time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM idempotency_key WHERE expires_at <= ?;`, formatTime(now))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

func (s *Store) PruneOldJobs(ctx context.Context, olderThan time.Time) (int64, error) {
	return s.PruneJobs(ctx, olderThan)
}

func (s *Store) PruneOldNotifications(ctx context.Context, olderThan time.Time) (int64, error) {
	res, err := s.writer.ExecContext(ctx, `DELETE FROM notification WHERE created_at < ?;`, formatTime(olderThan))
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PruneExpiredOAuthAndAliasesAndLeases removes expired/used OAuth auth codes, expired/revoked OAuth tokens
// past a 7-day grace window, expired page/publish slug aliases, and expired SQL lease rows.
func (s *Store) PruneExpiredOAuthAndAliasesAndLeases(ctx context.Context, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowUTC := now.UTC()
	nowStr := formatTime(nowUTC)
	oauthTokenCutoffStr := formatTime(nowUTC.Add(-7 * 24 * time.Hour))
	leaseCutoffStr := formatTime(nowUTC.Add(-1 * time.Minute))

	var total int64
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		stmts := []struct {
			query string
			args  []any
		}{
			{
				query: `DELETE FROM oauth_auth_code WHERE expires_at <= ? OR used_at IS NOT NULL;`,
				args:  []any{nowStr},
			},
			{
				query: `DELETE FROM oauth_token WHERE (revoked_at IS NOT NULL AND revoked_at <= ?) OR (access_expires_at <= ? AND (refresh_expires_at IS NULL OR refresh_expires_at <= ?));`,
				args:  []any{oauthTokenCutoffStr, oauthTokenCutoffStr, oauthTokenCutoffStr},
			},
			{
				query: `DELETE FROM page_slug_alias WHERE expires_at IS NOT NULL AND expires_at <= ?;`,
				args:  []any{nowStr},
			},
			{
				query: `DELETE FROM publish_slug_alias WHERE expires_at IS NOT NULL AND expires_at <= ?;`,
				args:  []any{nowStr},
			},
			{
				query: `DELETE FROM lease WHERE expires_at <= ?;`,
				args:  []any{leaseCutoffStr},
			},
		}
		for _, st := range stmts {
			res, err := tx.ExecContext(ctx, st.query, st.args...)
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

func (s *Store) HardDeleteFileRecords(ctx context.Context, fileIDs []string) (int64, error) {
	if len(fileIDs) == 0 {
		return 0, nil
	}
	ph := placeholdersFor(len(fileIDs))
	// #nosec G202 -- IN placeholders are generated from slice length; all values bound via ?
	res, err := s.writer.ExecContext(ctx, `DELETE FROM file WHERE id IN (`+ph+`) AND deleted_at IS NOT NULL;`, stringsToAny(fileIDs)...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// PseudonymizeOldAuditActors scrubs PII on deactivated users older than olderThan and counts
// audit events older than olderThan that are pseudonymized on read (preserving the immutable
// append-only audit_event triggers and SHA-256 hash chain).
func (s *Store) PseudonymizeOldAuditActors(ctx context.Context, workspaceID string, olderThan time.Time) (AuditPseudonymizationReport, error) {
	cutoff := formatTime(olderThan)
	var report AuditPseudonymizationReport

	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var count int64
		if workspaceID != "" {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event WHERE workspace_id = ? AND created_at < ? AND actor_id IS NOT NULL;`, workspaceID, cutoff).Scan(&count); err != nil {
				return err
			}
		} else {
			if err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM audit_event WHERE created_at < ? AND actor_id IS NOT NULL;`, cutoff).Scan(&count); err != nil {
				return err
			}
		}
		report.EventsPseudonymized = count

		// Scrub PII on deactivated app_user records past retention without mutating audit_event.
		res, err := tx.ExecContext(ctx, `
			UPDATE app_user
			SET email = 'deleted-user-' || id || '@redacted.invalid',
				display_name = 'Deleted user',
				password_hash = NULL,
				preferences = '{}'
			WHERE deactivated_at IS NOT NULL AND deactivated_at <= ?
				AND email NOT LIKE 'deleted-user-%@redacted.invalid';`, cutoff)
		if err != nil {
			return err
		}
		report.UsersScrubbed, _ = res.RowsAffected()
		return nil
	})
	return report, err
}

// ListAuditEventsPseudonymized reads audit_event rows while pseudonymizing actor identifiers
// and stripping IP/UserAgent for events older than olderThan (per ADR-021 / 08 §5.8),
// leaving the underlying hash-chained audit_event table immutable.
func (s *Store) ListAuditEventsPseudonymized(ctx context.Context, workspaceID string, olderThan time.Time, limit, offset int) ([]AuditEvent, error) {
	events, err := s.ListAuditEvents(ctx, workspaceID, limit, offset)
	if err != nil {
		return nil, err
	}
	cutoffUTC := olderThan.UTC()
	for i := range events {
		if !events[i].CreatedAt.After(cutoffUTC) {
			if events[i].ActorID != "" {
				events[i].ActorID = PseudonymizeActorID(events[i].ActorID)
			}
			events[i].IP = ""
			events[i].UserAgent = ""
		}
	}
	return events, nil
}

// PseudonymizeActorID deterministically maps an actor ID to deleted-user:<12-hex-sha256>.
func PseudonymizeActorID(actorID string) string {
	sum := sha256.Sum256([]byte(actorID))
	return fmt.Sprintf("deleted-user:%x", sum[:6])
}

func placeholdersFor(n int) string {
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

func stringsToAny(vals []string) []any {
	out := make([]any, len(vals))
	for i, v := range vals {
		out[i] = v
	}
	return out
}
