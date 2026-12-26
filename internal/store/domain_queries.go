package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
)

// CountActiveJobsByKind returns the number of pending or running jobs of the given kind.
func (s *Store) CountActiveJobsByKind(ctx context.Context, kind string) (int, error) {
	var cnt int
	err := s.writer.QueryRowContext(ctx, `SELECT COUNT(*) FROM job WHERE kind = ? AND status IN ('pending', 'running');`, kind).Scan(&cnt)
	return cnt, err
}

// ListActiveWorkspaceIDs returns the IDs of all non-deleted workspaces.
func (s *Store) ListActiveWorkspaceIDs(ctx context.Context) ([]string, error) {
	rows, err := s.reader.QueryContext(ctx, `SELECT id FROM workspace WHERE deleted_at IS NULL;`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// GetPropertyTx loads a live property inside an existing transaction.
func (s *Store) GetPropertyTx(ctx context.Context, tx *sql.Tx, workspaceID, propertyID string) (Property, error) {
	var p Property
	err := tx.QueryRowContext(ctx,
		`SELECT id, workspace_id, collection_id, name, type, config, position FROM property WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
		workspaceID, propertyID,
	).Scan(&p.ID, &p.WorkspaceID, &p.CollectionID, &p.Name, &p.Type, &p.Config, &p.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return Property{}, ErrNotFound
	}
	return p, err
}

// GetCollectionPropertyTx loads a live property belonging to a specific collection inside a transaction.
func (s *Store) GetCollectionPropertyTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID, propertyID string) (Property, error) {
	var p Property
	err := tx.QueryRowContext(ctx,
		`SELECT id, workspace_id, collection_id, name, type, config, position FROM property WHERE workspace_id = ? AND collection_id = ? AND id = ? AND deleted_at IS NULL;`,
		workspaceID, collectionID, propertyID,
	).Scan(&p.ID, &p.WorkspaceID, &p.CollectionID, &p.Name, &p.Type, &p.Config, &p.Position)
	if errors.Is(err, sql.ErrNoRows) {
		return Property{}, ErrNotFound
	}
	return p, err
}

// UpdatePropertyTypeTx updates a property's type, re-projects all existing row_values sort columns,
// reindexes collection row FTS, and bumps the collection's schema_version in the same transaction.
func (s *Store) UpdatePropertyTypeTx(ctx context.Context, tx *sql.Tx, workspaceID, collectionID, propertyID, newType string, now time.Time) error {
	var propConfig string
	if err := tx.QueryRowContext(ctx,
		`SELECT config FROM property WHERE workspace_id = ? AND collection_id = ? AND id = ? AND deleted_at IS NULL;`,
		workspaceID, collectionID, propertyID,
	).Scan(&propConfig); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}

	nowStr := formatTime(now)
	if _, err := tx.ExecContext(ctx, `UPDATE property SET type = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`, newType, nowStr, workspaceID, propertyID); err != nil {
		return err
	}

	rows, err := tx.QueryContext(ctx, `SELECT row_page_id, value FROM row_values WHERE workspace_id = ? AND property_id = ?;`, workspaceID, propertyID)
	if err != nil {
		return err
	}
	type rowVal struct {
		rowPageID string
		rawVal    string
	}
	var existing []rowVal
	for rows.Next() {
		var rv rowVal
		if serr := rows.Scan(&rv.rowPageID, &rv.rawVal); serr != nil {
			_ = rows.Close()
			return serr
		}
		existing = append(existing, rv)
	}
	if cerr := rows.Close(); cerr != nil {
		return cerr
	}
	if rerr := rows.Err(); rerr != nil {
		return rerr
	}

	for _, rv := range existing {
		st, sn, sts := computeSortProjectionsWithConfig(newType, propConfig, rv.rawVal)
		if _, uerr := tx.ExecContext(ctx,
			`UPDATE row_values SET sort_text = ?, sort_num = ?, sort_ts = ? WHERE workspace_id = ? AND row_page_id = ? AND property_id = ?;`,
			st, sn, sts, workspaceID, rv.rowPageID, propertyID,
		); uerr != nil {
			return uerr
		}
	}

	if _, err := tx.ExecContext(ctx, `UPDATE collection SET schema_version = schema_version + 1, updated_at = ? WHERE workspace_id = ? AND id = ?;`, nowStr, workspaceID, collectionID); err != nil {
		return err
	}
	return s.reindexCollectionRowsFTSTx(ctx, tx, workspaceID, collectionID)
}

// ListRowCellValues returns all stored cell values for a single row page keyed by property_id.
func (s *Store) ListRowCellValues(ctx context.Context, workspaceID, rowPageID string) (map[string]RowCellValue, error) {
	cellsMap := make(map[string]RowCellValue)
	rows, err := s.reader.QueryContext(ctx, `
		SELECT property_id, value, sort_text, sort_num, sort_ts, version, updated_at
		FROM row_values WHERE workspace_id = ? AND row_page_id = ?;`, workspaceID, rowPageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var cv RowCellValue
		var st, sts sql.NullString
		var sn sql.NullFloat64
		var updAt SQLTime
		if err := rows.Scan(&cv.PropertyID, &cv.Value, &st, &sn, &sts, &cv.Version, &updAt); err != nil {
			return nil, err
		}
		if st.Valid {
			v := st.String
			cv.SortText = &v
		}
		if sn.Valid {
			v := sn.Float64
			cv.SortNum = &v
		}
		if sts.Valid {
			v := sts.String
			cv.SortTS = &v
		}
		cv.UpdatedAt = updAt.Time()
		cellsMap[cv.PropertyID] = cv
	}
	return cellsMap, rows.Err()
}

// CountLiveBlocksByPage returns the count of non-deleted blocks on a page.
func (s *Store) CountLiveBlocksByPage(ctx context.Context, pageID string) (int, error) {
	var cnt int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM block WHERE page_id = ? AND deleted_at IS NULL;`, pageID).Scan(&cnt)
	return cnt, err
}

// ListThreadComments returns live comments for a single thread ordered chronologically.
func (s *Store) ListThreadComments(ctx context.Context, workspaceID, threadID string) ([]Comment, error) {
	rows, err := s.reader.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
			c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
		FROM comment c
		JOIN app_user u ON u.id = c.author_id
		WHERE c.workspace_id = ? AND c.thread_id = ? AND c.deleted_at IS NULL
		ORDER BY c.created_at ASC, c.id ASC;`, workspaceID, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Comment
	for rows.Next() {
		cm, err := scanComment(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, cm)
	}
	return out, rows.Err()
}

// GetPageVersion returns the current version of a live page, or 0 if not found.
func (s *Store) GetPageVersion(ctx context.Context, pageID string) int64 {
	var ver int64
	_ = s.reader.QueryRowContext(ctx, `SELECT version FROM page WHERE id = ? AND deleted_at IS NULL;`, pageID).Scan(&ver)
	return ver
}

// GetWorkspaceTreeVersion returns the current tree_version of a live workspace, or 0 if not found.
func (s *Store) GetWorkspaceTreeVersion(ctx context.Context, workspaceID string) int64 {
	var ver int64
	_ = s.reader.QueryRowContext(ctx, `SELECT tree_version FROM workspace WHERE id = ? AND deleted_at IS NULL;`, workspaceID).Scan(&ver)
	return ver
}

// CountUnreadNotificationsForUser returns total unread notifications across workspaces for a user.
func (s *Store) CountUnreadNotificationsForUser(ctx context.Context, userID string) int64 {
	var cnt int64
	_ = s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM notification n
		LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
		WHERE n.user_id = ? AND n.read_at IS NULL
		  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL));`, userID).Scan(&cnt)
	return cnt
}

// IsSessionActive reports whether a session ID belongs to an active, non-deactivated user with matching session_version.
func (s *Store) IsSessionActive(ctx context.Context, sessionID, userID string, now time.Time) bool {
	var valid int
	err := s.writer.QueryRowContext(ctx, `
		SELECT 1
		FROM session s
		JOIN app_user u ON u.id = s.user_id
		WHERE s.id = ? AND s.user_id = ? AND s.revoked_at IS NULL
			AND s.expires_at > ? AND u.deactivated_at IS NULL
			AND s.session_version = u.session_version
		LIMIT 1;`, sessionID, userID, formatTime(now)).Scan(&valid)
	return err == nil && valid == 1
}

// GetPageHeaderTx loads the version, title, archived_at, and deleted_at of a page inside a transaction.
func (s *Store) GetPageHeaderTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID string) (version int64, title string, archived, deleted bool, err error) {
	var archivedAt, deletedAt sql.NullString
	err = tx.QueryRowContext(ctx,
		`SELECT version, title, archived_at, deleted_at FROM page WHERE workspace_id = ? AND id = ?;`,
		workspaceID, pageID,
	).Scan(&version, &title, &archivedAt, &deletedAt)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, "", false, false, ErrNotFound
	}
	return version, title, archivedAt.Valid, deletedAt.Valid, err
}

// GetRowPageCollectionTx returns the collection_id for a live row page inside a transaction.
func (s *Store) GetRowPageCollectionTx(ctx context.Context, tx *sql.Tx, workspaceID, rowPageID string) (string, error) {
	var kind string
	var collID sql.NullString
	err := tx.QueryRowContext(ctx,
		`SELECT kind, collection_id FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
		workspaceID, rowPageID,
	).Scan(&kind, &collID)
	if errors.Is(err, sql.ErrNoRows) || (err == nil && (kind != "row" || !collID.Valid || collID.String == "")) {
		return "", ErrNotFound
	}
	return collID.String, err
}

// UpsertRowCellValueTx atomically checks expected version (when > 0) and upserts a single row cell value,
// optionally syncing title into page and page_fts / Postgres search tsvector, and maintaining row_relation
// links for relation properties.
func (s *Store) UpsertRowCellValueTx(ctx context.Context, tx *sql.Tx, workspaceID, rowPageID, propertyID, normVal string, sortText *string, sortNum *float64, sortTS *string, expectedVersion int64, syncTitle, actorID string, now time.Time) (int64, error) {
	var ptype, pcfg string
	var isRelationProp bool
	var relTargets []string
	var relSyncedPropID string
	if err := tx.QueryRowContext(ctx, s.rebind(`SELECT type, config FROM property WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
		workspaceID, propertyID).Scan(&ptype, &pcfg); err == nil && ptype == "relation" {
		isRelationProp = true
		relTargets = parseRelationTargetIDs(normVal)
		relSyncedPropID = parseRelationConfigSyncedPropID(pcfg)
		if sortText == nil && len(relTargets) > 0 {
			stPtr, rerr := s.resolveRelationSortTextTx(ctx, tx, workspaceID, relTargets)
			if rerr != nil {
				return 0, rerr
			}
			sortText = stPtr
		}
	}

	var st, sn, sts any
	if sortText != nil {
		st = *sortText
	}
	if sortNum != nil {
		sn = *sortNum
	}
	if sortTS != nil {
		sts = *sortTS
	}
	nowStr := formatTime(now)

	var nextVer int64
	if expectedVersion > 0 {
		res, err := tx.ExecContext(ctx, `
			UPDATE row_values
			SET value = ?, sort_text = ?, sort_num = ?, sort_ts = ?, version = version + 1, updated_at = ?
			WHERE workspace_id = ? AND row_page_id = ? AND property_id = ? AND version = ?;`,
			normVal, st, sn, sts, nowStr, workspaceID, rowPageID, propertyID, expectedVersion,
		)
		if err != nil {
			return 0, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if affected == 0 {
			var curVer int64
			err := tx.QueryRowContext(ctx,
				`SELECT version FROM row_values WHERE workspace_id = ? AND row_page_id = ? AND property_id = ?;`,
				workspaceID, rowPageID, propertyID,
			).Scan(&curVer)
			if err != nil && !errors.Is(err, sql.ErrNoRows) {
				return 0, err
			}
			return curVer, ErrConflict
		}
		nextVer = expectedVersion + 1
	} else {
		if err := tx.QueryRowContext(ctx, `
			INSERT INTO row_values (workspace_id, row_page_id, property_id, value, sort_text, sort_num, sort_ts, version, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, 1, ?)
			ON CONFLICT(row_page_id, property_id) DO UPDATE SET
				value = excluded.value,
				sort_text = excluded.sort_text,
				sort_num = excluded.sort_num,
				sort_ts = excluded.sort_ts,
				version = row_values.version + 1,
				updated_at = excluded.updated_at
			RETURNING version;`,
			workspaceID, rowPageID, propertyID, normVal, st, sn, sts, nowStr,
		).Scan(&nextVer); err != nil {
			return 0, err
		}
	}

	if isRelationProp {
		if err := s.SyncRowRelationsTx(ctx, tx, workspaceID, rowPageID, propertyID, relTargets, relSyncedPropID, now); err != nil {
			return 0, err
		}
	}

	rowTitle := strings.TrimSpace(syncTitle)
	if rowTitle != "" {
		if _, err := tx.ExecContext(ctx, `UPDATE page SET title = ?, updated_by = ?, updated_at = ? WHERE workspace_id = ? AND id = ?;`, rowTitle, actorID, nowStr, workspaceID, rowPageID); err != nil {
			return 0, err
		}
	} else {
		_ = tx.QueryRowContext(ctx, `SELECT title FROM page WHERE workspace_id = ? AND id = ?;`, workspaceID, rowPageID).Scan(&rowTitle)
	}
	if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, rowPageID, rowTitle); err != nil {
		return 0, err
	}
	return nextVer, nil
}

// BlockWouldCreateCycleTx checks whether moving movingBlockID under targetParentID would introduce a cycle.
func (s *Store) BlockWouldCreateCycleTx(ctx context.Context, tx *sql.Tx, pageID, movingBlockID, targetParentID string) (bool, error) {
	var hit int
	err := tx.QueryRowContext(ctx, `
		WITH RECURSIVE anc(id, parent_block_id, lvl) AS (
			SELECT id, parent_block_id, 0 FROM block WHERE page_id = ? AND id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, b.parent_block_id, a.lvl + 1
			FROM block b
			JOIN anc a ON b.id = a.parent_block_id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND a.lvl < 5
		)
		SELECT 1 FROM anc WHERE id = ? LIMIT 1;`,
		pageID, targetParentID, pageID, movingBlockID,
	).Scan(&hit)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return hit == 1, nil
}

// BlockMaxSubtreeRelativeDepthTx returns the maximum relative depth below rootID.
func (s *Store) BlockMaxSubtreeRelativeDepthTx(ctx context.Context, tx *sql.Tx, pageID, rootID string, rootDepth int) (int, error) {
	var maxDepth int
	err := tx.QueryRowContext(ctx, `
		WITH RECURSIVE sub(id, depth, lvl) AS (
			SELECT id, depth, 0 FROM block WHERE page_id = ? AND id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, b.depth, s.lvl + 1
			FROM block b
			JOIN sub s ON b.parent_block_id = s.id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND s.lvl < 5
		)
		SELECT COALESCE(MAX(depth), ?) FROM sub;`,
		pageID, rootID, pageID, rootDepth,
	).Scan(&maxDepth)
	if err != nil {
		return 0, err
	}
	if maxDepth < rootDepth {
		return 0, nil
	}
	return maxDepth - rootDepth, nil
}

// ShiftBlockDescendantsDepthTx shifts the depth of all live descendants of rootID by delta.
func (s *Store) ShiftBlockDescendantsDepthTx(ctx context.Context, tx *sql.Tx, pageID, rootID string, delta int, actorID string, now time.Time) error {
	_, err := tx.ExecContext(ctx, `
		WITH RECURSIVE desc_ids(id, lvl) AS (
			SELECT id, 0 FROM block WHERE page_id = ? AND parent_block_id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, d.lvl + 1
			FROM block b
			JOIN desc_ids d ON b.parent_block_id = d.id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND d.lvl < 5
		)
		UPDATE block
		SET depth = depth + ?, updated_by = ?, updated_at = ?
		WHERE page_id = ? AND id IN (SELECT id FROM desc_ids);`,
		pageID, rootID, pageID, delta, actorID, formatTime(now), pageID,
	)
	return err
}

// SoftDeleteUnreferencedFileTx marks a file deleted if no live core or plugin block references it.
func (s *Store) SoftDeleteUnreferencedFileTx(ctx context.Context, tx *sql.Tx, workspaceID, fileID string, now time.Time) error {
	if fileID == "" {
		return nil
	}
	var liveRefs int
	var err error
	if s.Dialect() == DialectPostgres {
		err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = $1
		  AND b.deleted_at IS NULL
		  AND p.deleted_at IS NULL
		  AND (
		    b.props->>'file_id' = $2
		    OR b.props->>'_preview_file_id' = $2
		    OR EXISTS (
		      SELECT 1
		      FROM jsonb_array_elements_text(
		        CASE
		          WHEN jsonb_typeof(b.props->'_file_ids') = 'array' THEN b.props->'_file_ids'
		          ELSE '[]'::jsonb
		        END
		      ) AS fid(val)
		      WHERE fid.val = $2
		    )
		  );`,
			workspaceID, fileID).Scan(&liveRefs)
	} else {
		err = tx.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = ?
		  AND b.deleted_at IS NULL
		  AND p.deleted_at IS NULL
		  AND (
		    json_extract(b.props, '$.file_id') = ?
		    OR json_extract(b.props, '$._preview_file_id') = ?
		    OR EXISTS (
		      SELECT 1
		      FROM json_each(
		        CASE
		          WHEN json_type(b.props, '$._file_ids') = 'array' THEN json_extract(b.props, '$._file_ids')
		          ELSE '[]'
		        END
		      ) je
		      WHERE je.value = ?
		    )
		  );`,
			workspaceID, fileID, fileID, fileID).Scan(&liveRefs)
	}
	if err != nil {
		return err
	}
	if liveRefs == 0 {
		_, err = tx.ExecContext(ctx, s.rebind(`UPDATE file SET status = 'deleted', deleted_at = ? WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`),
			formatTime(now), workspaceID, fileID)
		return err
	}
	return nil
}

// ListAllPageBlocksTx returns all blocks (live and soft-deleted) for a page in tree order inside a transaction.
func (s *Store) ListAllPageBlocksTx(ctx context.Context, tx *sql.Tx, pageID string) ([]Block, error) {
	return queryBlocks(ctx, tx, `SELECT `+blockSelectCols+` FROM block WHERE page_id = ? ORDER BY depth ASC, order_key ASC, id ASC;`, pageID)
}

// SoftDeleteBlockVersionedTx marks a block deleted with an incremented version inside a transaction.
func (s *Store) SoftDeleteBlockVersionedTx(ctx context.Context, tx *sql.Tx, pageID, blockID string, version int64, actorID string, now time.Time) error {
	nowStr := formatTime(now)
	_, err := tx.ExecContext(ctx,
		`UPDATE block SET deleted_at = ?, version = ?, updated_by = ?, updated_at = ? WHERE page_id = ? AND id = ?;`,
		nowStr, version, actorID, nowStr, pageID, blockID,
	)
	return err
}

// SetBlockScratchOrderKeyTx assigns a temporary collision-free order_key during history restore.
func (s *Store) SetBlockScratchOrderKeyTx(ctx context.Context, tx *sql.Tx, pageID, blockID string) error {
	_, err := tx.ExecContext(ctx, `UPDATE block SET order_key = ? WHERE page_id = ? AND id = ?;`, fmt.Sprintf("~r~%s", blockID), pageID, blockID)
	return err
}

// RestoreBlockStateTx restores a block's parent, depth, order_key, type, props, plain_text, and version inside a transaction.
func (s *Store) RestoreBlockStateTx(ctx context.Context, tx *sql.Tx, b Block, actorID string, now time.Time) error {
	var parentVal any
	if b.ParentBlockID != nil && *b.ParentBlockID != "" {
		parentVal = *b.ParentBlockID
	}
	_, err := tx.ExecContext(ctx, `
		UPDATE block
		SET parent_block_id = ?, depth = ?, order_key = ?, type = ?, props = ?, plain_text = ?,
		    version = ?, updated_by = ?, updated_at = ?, deleted_at = NULL
		WHERE page_id = ? AND id = ?;`,
		parentVal, b.Depth, b.OrderKey, b.Type, b.Props, b.PlainText,
		b.Version, actorID, formatTime(now), b.PageID, b.ID,
	)
	return err
}
