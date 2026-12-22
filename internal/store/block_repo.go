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

type Block struct {
	ID            string     `json:"id"`
	WorkspaceID   string     `json:"workspace_id"`
	PageID        string     `json:"page_id"`
	ParentBlockID *string    `json:"parent_block_id,omitempty"`
	Depth         int        `json:"depth"`
	OrderKey      string     `json:"order_key"`
	Type          string     `json:"type"`
	Props         string     `json:"props"`
	PlainText     string     `json:"plain_text,omitempty"`
	Version       int64      `json:"version"`
	CreatedBy     string     `json:"created_by,omitempty"`
	UpdatedBy     string     `json:"updated_by,omitempty"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	DeletedAt     *time.Time `json:"deleted_at,omitempty"`
}

type BlockRevision struct {
	ID           string
	WorkspaceID  string
	PageID       string
	BlockID      string
	PageVersion  int64
	BlockVersion int64
	Op           string
	OpID         string
	BatchID      string
	ActorID      string
	Before       *string
	After        *string
	CreatedAt    time.Time
}

type LeaseRow struct {
	ID          string
	WorkspaceID string
	PageID      string
	BlockID     string
	Field       string
	HolderID    string
	ConnID      *string
	ExpiresAt   time.Time
	CreatedAt   time.Time
	UpdatedAt   time.Time
}

type IdempotencyRecord struct {
	WorkspaceID string
	ActorID     string
	Key         string
	RequestHash string
	Status      int
	Response    *string
	ResourceID  *string
	CreatedAt   time.Time
	ExpiresAt   time.Time
}

type MentionNotificationInput struct {
	WorkspaceID     string
	RecipientUserID string
	ActorID         string
	PageID          string
	BlockID         string
	Payload         string
	CreatedAt       time.Time
}

const blockSelectCols = `id, workspace_id, page_id, parent_block_id, depth, order_key, type, props, plain_text, version, created_by, updated_by, created_at, updated_at, deleted_at`

func (s *Store) ListLiveBlocksByPage(ctx context.Context, pageID string) ([]Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ? AND deleted_at IS NULL
		ORDER BY parent_block_id ASC NULLS FIRST, order_key ASC, id ASC;`
	return queryBlocks(ctx, s.reader, query, pageID)
}

func (s *Store) ListLiveBlocksByPageTx(ctx context.Context, tx *sql.Tx, pageID string) ([]Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ? AND deleted_at IS NULL
		ORDER BY parent_block_id ASC NULLS FIRST, order_key ASC, id ASC;`
	return queryBlocks(ctx, tx, query, pageID)
}

// ListLiveBlocksByParentTx returns the live children of one parent in sibling order.
// It uses block_page_idx so order-key and rebalance checks do not load every block on the page.
func (s *Store) ListLiveBlocksByParentTx(ctx context.Context, tx *sql.Tx, pageID string, parentBlockID *string, excludeID string) ([]Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ? AND deleted_at IS NULL`
	args := []any{pageID}
	if parentBlockID == nil || *parentBlockID == "" {
		query += ` AND parent_block_id IS NULL`
	} else {
		query += ` AND parent_block_id = ?`
		args = append(args, *parentBlockID)
	}
	if excludeID != "" {
		query += ` AND id <> ?`
		args = append(args, excludeID)
	}
	query += ` ORDER BY order_key ASC, id ASC;`
	return queryBlocks(ctx, tx, query, args...)
}

// ListAllPageBlocks returns all blocks (live and soft-deleted) for a page in tree order.
func (s *Store) ListAllPageBlocks(ctx context.Context, pageID string) ([]Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ?
		ORDER BY depth ASC, order_key ASC, id ASC;`
	return queryBlocks(ctx, s.reader, query, pageID)
}

func (s *Store) ListLiveBlocksWindow(ctx context.Context, pageID string, limit, offset int) ([]Block, error) {
	if limit <= 0 {
		limit = 200
	}
	if offset < 0 {
		offset = 0
	}
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ? AND deleted_at IS NULL
		ORDER BY depth ASC, parent_block_id ASC NULLS FIRST, order_key ASC, id ASC
		LIMIT ? OFFSET ?;`
	return queryBlocks(ctx, s.reader, query, pageID, limit, offset)
}

func (s *Store) GetBlocksByIDs(ctx context.Context, pageID string, blockIDs []string) ([]Block, error) {
	if len(blockIDs) == 0 {
		return nil, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(blockIDs)), ",")
	args := make([]any, 0, len(blockIDs)+1)
	args = append(args, pageID)
	for _, id := range blockIDs {
		args = append(args, id)
	}
	query := `SELECT ` + blockSelectCols + ` FROM block
		WHERE page_id = ? AND id IN (` + placeholders + `) AND deleted_at IS NULL
		ORDER BY parent_block_id ASC NULLS FIRST, order_key ASC, id ASC;`
	return queryBlocks(ctx, s.reader, query, args...)
}

func (s *Store) GetBlockTx(ctx context.Context, tx *sql.Tx, pageID, blockID string) (Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block WHERE page_id = ? AND id = ?;`
	b, err := scanBlock(tx.QueryRowContext(ctx, query, pageID, blockID))
	if errors.Is(err, sql.ErrNoRows) {
		return Block{}, ErrNotFound
	}
	return b, err
}

func (s *Store) GetBlockByIDWorkspace(ctx context.Context, workspaceID, blockID string) (Block, error) {
	query := `SELECT ` + blockSelectCols + ` FROM block WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`
	b, err := scanBlock(s.reader.QueryRowContext(ctx, query, workspaceID, blockID))
	if errors.Is(err, sql.ErrNoRows) {
		return Block{}, ErrNotFound
	}
	return b, err
}

type TodoBlockSummary struct {
	BlockID   string
	PageID    string
	PageTitle string
	Props     string
	PlainText string
	Version   int64
}

func (s *Store) ListWorkspaceTodoBlocks(ctx context.Context, workspaceID string, limit int) ([]TodoBlockSummary, error) {
	if limit <= 0 || limit > 100 {
		limit = 20
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT b.id, b.page_id, p.title, b.props, b.plain_text, b.version
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = ? AND b.type = 'todo' AND b.deleted_at IS NULL
			AND p.deleted_at IS NULL AND p.archived_at IS NULL
		ORDER BY b.updated_at DESC, b.id DESC
		LIMIT ?;`, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []TodoBlockSummary
	for rows.Next() {
		var item TodoBlockSummary
		if err := rows.Scan(&item.BlockID, &item.PageID, &item.PageTitle, &item.Props, &item.PlainText, &item.Version); err != nil {
			return nil, err
		}
		out = append(out, item)
	}
	return out, rows.Err()
}

func (s *Store) InsertBlockTx(ctx context.Context, tx *sql.Tx, b Block) (Block, error) {
	if b.ID == "" {
		b.ID = ids.New()
	}
	if b.Props == "" {
		b.Props = "{}"
	}
	if b.Version <= 0 {
		b.Version = 1
	}
	now := time.Now().UTC()
	if b.CreatedAt.IsZero() {
		b.CreatedAt = now
	} else {
		b.CreatedAt = b.CreatedAt.UTC()
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = b.CreatedAt
	} else {
		b.UpdatedAt = b.UpdatedAt.UTC()
	}

	query := `INSERT INTO block (
			id, workspace_id, page_id, parent_block_id, depth, order_key,
			type, props, plain_text, version, created_by, updated_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
	if _, err := tx.ExecContext(
		ctx, query,
		b.ID, b.WorkspaceID, b.PageID, nullStringPtr(b.ParentBlockID), b.Depth, b.OrderKey,
		b.Type, b.Props, b.PlainText, b.Version, b.CreatedBy, b.UpdatedBy,
		formatTime(b.CreatedAt), formatTime(b.UpdatedAt),
	); err != nil {
		if isUniqueViolation(err) {
			return Block{}, fmt.Errorf("%w: duplicate sibling order_key or id", ErrConflict)
		}
		return Block{}, err
	}
	return b, nil
}

func (s *Store) UpdateBlockTx(ctx context.Context, tx *sql.Tx, b Block) (Block, error) {
	if b.Props == "" {
		b.Props = "{}"
	}
	if b.UpdatedAt.IsZero() {
		b.UpdatedAt = time.Now().UTC()
	} else {
		b.UpdatedAt = b.UpdatedAt.UTC()
	}
	query := `UPDATE block
		SET parent_block_id = ?, depth = ?, order_key = ?, type = ?, props = ?, plain_text = ?,
			version = ?, updated_by = ?, updated_at = ?
		WHERE page_id = ? AND id = ? AND deleted_at IS NULL;`
	res, err := tx.ExecContext(
		ctx, query,
		nullStringPtr(b.ParentBlockID), b.Depth, b.OrderKey, b.Type, b.Props, b.PlainText,
		b.Version, b.UpdatedBy, formatTime(b.UpdatedAt),
		b.PageID, b.ID,
	)
	if err != nil {
		if isUniqueViolation(err) {
			return Block{}, fmt.Errorf("%w: duplicate sibling order_key", ErrConflict)
		}
		return Block{}, err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return Block{}, ErrNotFound
	}
	return b, nil
}

func (s *Store) SoftDeleteBlockSubtreeTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, blockID, actorID string, now time.Time) ([]string, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE sub(id, lvl) AS (
			SELECT id, 0 FROM block WHERE workspace_id = ? AND page_id = ? AND id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, s.lvl + 1 FROM block b
			JOIN sub s ON b.parent_block_id = s.id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND s.lvl < 5
		)
		SELECT id FROM sub;`, workspaceID, pageID, blockID, pageID)
	if err != nil {
		return nil, err
	}
	var idsToDelete []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, err
		}
		idsToDelete = append(idsToDelete, id)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	if len(idsToDelete) == 0 {
		return nil, ErrNotFound
	}

	if _, err := tx.ExecContext(ctx, `
		WITH RECURSIVE sub(id, lvl) AS (
			SELECT id, 0 FROM block WHERE workspace_id = ? AND page_id = ? AND id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, s.lvl + 1 FROM block b
			JOIN sub s ON b.parent_block_id = s.id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND s.lvl < 5
		)
		UPDATE block
		SET deleted_at = ?, updated_by = ?, updated_at = ?, version = version + 1
		WHERE page_id = ? AND id IN (SELECT id FROM sub);`,
		workspaceID, pageID, blockID, pageID, nowStr, actorID, nowStr, pageID); err != nil {
		return nil, err
	}

	return idsToDelete, nil
}

func (s *Store) RestoreBlockSubtreeTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, blockID, actorID string, now time.Time) ([]Block, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	root, err := s.GetBlockTx(ctx, tx, pageID, blockID)
	if err != nil {
		return nil, err
	}
	if root.WorkspaceID != workspaceID {
		return nil, ErrNotFound
	}
	if root.DeletedAt == nil {
		return []Block{root}, nil
	}

	// Ensure parent is live if parent_block_id is set
	if root.ParentBlockID != nil && *root.ParentBlockID != "" {
		parent, err := s.GetBlockTx(ctx, tx, pageID, *root.ParentBlockID)
		if err != nil || parent.DeletedAt != nil {
			return nil, fmt.Errorf("%w: parent block is deleted or missing", ErrInvalidMove)
		}
	}

	deletedAtMin := formatTime(*root.DeletedAt)
	if _, err := tx.ExecContext(ctx, `
		WITH RECURSIVE sub(id, lvl) AS (
			SELECT id, 0 FROM block WHERE workspace_id = ? AND page_id = ? AND id = ? AND deleted_at IS NOT NULL
			UNION ALL
			SELECT b.id, s.lvl + 1 FROM block b
			JOIN sub s ON b.parent_block_id = s.id AND b.page_id = ?
			WHERE b.deleted_at IS NOT NULL AND b.deleted_at >= ? AND s.lvl < 5
		)
		UPDATE block
		SET deleted_at = NULL, updated_by = ?, updated_at = ?, version = version + 1
		WHERE page_id = ? AND id IN (SELECT id FROM sub);`,
		workspaceID, pageID, blockID, pageID, deletedAtMin, actorID, nowStr, pageID); err != nil {
		if isUniqueViolation(err) {
			return nil, fmt.Errorf("%w: sibling order_key conflict on restore", ErrConflict)
		}
		return nil, err
	}

	rows, err := tx.QueryContext(ctx, `
		WITH RECURSIVE sub(id, lvl) AS (
			SELECT id, 0 FROM block WHERE workspace_id = ? AND page_id = ? AND id = ? AND deleted_at IS NULL
			UNION ALL
			SELECT b.id, s.lvl + 1 FROM block b
			JOIN sub s ON b.parent_block_id = s.id AND b.page_id = ?
			WHERE b.deleted_at IS NULL AND s.lvl < 5
		)
		SELECT `+blockSelectCols+` FROM block WHERE page_id = ? AND id IN (SELECT id FROM sub)
		ORDER BY depth ASC, order_key ASC, id ASC;`,
		workspaceID, pageID, blockID, pageID, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var restored []Block
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		restored = append(restored, b)
	}
	return restored, rows.Err()
}

func (s *Store) UpdateSiblingOrderKeysTx(ctx context.Context, tx *sql.Tx, pageID string, updates map[string]string, now time.Time) error {
	if len(updates) == 0 {
		return nil
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	// Two-phase update avoids transient UNIQUE(page_id, parent, order_key) collisions while swapping/rebalancing.
	for id := range updates {
		tempKey := "~tmp~" + id
		if _, err := tx.ExecContext(ctx, `UPDATE block SET order_key = ? WHERE page_id = ? AND id = ? AND deleted_at IS NULL;`, tempKey, pageID, id); err != nil {
			return err
		}
	}
	for id, key := range updates {
		if _, err := tx.ExecContext(ctx, `UPDATE block SET order_key = ?, updated_at = ? WHERE page_id = ? AND id = ? AND deleted_at IS NULL;`, key, nowStr, pageID, id); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) CountLiveBlocks(ctx context.Context, pageID string) (int, error) {
	var count int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM block WHERE page_id = ? AND deleted_at IS NULL;`, pageID).Scan(&count)
	return count, err
}

func (s *Store) CountLiveBlocksTx(ctx context.Context, tx *sql.Tx, pageID string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block WHERE page_id = ? AND deleted_at IS NULL;`, pageID).Scan(&count)
	return count, err
}

func (s *Store) CountLiveChildrenTx(ctx context.Context, tx *sql.Tx, pageID string, parentBlockID *string) (int, error) {
	var count int
	var err error
	if parentBlockID == nil || *parentBlockID == "" {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block WHERE page_id = ? AND parent_block_id IS NULL AND deleted_at IS NULL;`, pageID).Scan(&count)
	} else {
		err = tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block WHERE page_id = ? AND parent_block_id = ? AND deleted_at IS NULL;`, pageID, *parentBlockID).Scan(&count)
	}
	return count, err
}

func (s *Store) CountPageRevisionsTx(ctx context.Context, tx *sql.Tx, pageID string) (int, error) {
	var count int
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*) FROM block_revision WHERE page_id = ?;`, pageID).Scan(&count)
	return count, err
}

func (s *Store) BumpPageVersionTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, actorID string, expectedVersion *int64, now time.Time) (int64, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	if expectedVersion != nil {
		res, err := tx.ExecContext(ctx, `
			UPDATE page
			SET version = version + 1, updated_by = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL AND version = ?;`,
			actorID, nowStr, workspaceID, pageID, *expectedVersion,
		)
		if err != nil {
			return 0, err
		}
		affected, err := res.RowsAffected()
		if err != nil {
			return 0, err
		}
		if affected == 1 {
			return *expectedVersion + 1, nil
		}

		var currentVersion int64
		err = tx.QueryRowContext(ctx, `SELECT version FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID).Scan(&currentVersion)
		if errors.Is(err, sql.ErrNoRows) {
			return 0, ErrNotFound
		}
		if err != nil {
			return 0, err
		}
		return currentVersion, fmt.Errorf("%w: expected page version %d, got %d", ErrConflict, *expectedVersion, currentVersion)
	}

	var newVersion int64
	err := tx.QueryRowContext(ctx, `
		UPDATE page
		SET version = version + 1, updated_by = ?, updated_at = ?
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL
		RETURNING version;`,
		actorID, nowStr, workspaceID, pageID,
	).Scan(&newVersion)
	if errors.Is(err, sql.ErrNoRows) {
		return 0, ErrNotFound
	}
	if err != nil {
		return 0, err
	}
	return newVersion, nil
}

func (s *Store) FindBlockRevisionByOpIDTx(ctx context.Context, tx *sql.Tx, pageID, opID string) (BlockRevision, error) {
	if pageID == "" || opID == "" {
		return BlockRevision{}, ErrNotFound
	}
	var r BlockRevision
	var opIDNull, before, after sql.NullString
	var createdAt SQLTime
	err := tx.QueryRowContext(ctx, `SELECT id, workspace_id, page_id, block_id, page_version, block_version, op, op_id, batch_id, actor_id, before, after, created_at
		FROM block_revision
		WHERE page_id = ? AND op_id = ?
		ORDER BY id ASC LIMIT 1;`, pageID, opID).Scan(
		&r.ID, &r.WorkspaceID, &r.PageID, &r.BlockID, &r.PageVersion, &r.BlockVersion,
		&r.Op, &opIDNull, &r.BatchID, &r.ActorID, &before, &after, &createdAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return BlockRevision{}, ErrNotFound
	}
	if err != nil {
		return BlockRevision{}, err
	}
	r.OpID = opIDNull.String
	if before.Valid {
		v := before.String
		r.Before = &v
	}
	if after.Valid {
		v := after.String
		r.After = &v
	}
	r.CreatedAt = createdAt.Time()
	return r, nil
}

func (s *Store) FindSplitCreatedBlockByOpIDTx(ctx context.Context, tx *sql.Tx, pageID, opID, sourceBlockID string) string {
	if pageID == "" || opID == "" {
		return ""
	}
	var createdID string
	if sourceBlockID == "" {
		_ = tx.QueryRowContext(ctx, `SELECT block_id FROM block_revision WHERE page_id = ? AND op_id = ? ORDER BY id DESC LIMIT 1;`,
			pageID, opID).Scan(&createdID)
	} else {
		_ = tx.QueryRowContext(ctx, `SELECT block_id FROM block_revision WHERE page_id = ? AND op_id = ? AND block_id != ? ORDER BY id DESC LIMIT 1;`,
			pageID, opID, sourceBlockID).Scan(&createdID)
	}
	return createdID
}

func (s *Store) AppendBlockRevisionTx(ctx context.Context, tx *sql.Tx, rev BlockRevision) (BlockRevision, error) {
	if rev.ID == "" {
		rev.ID = ids.New()
	}
	if rev.CreatedAt.IsZero() {
		rev.CreatedAt = time.Now().UTC()
	} else {
		rev.CreatedAt = rev.CreatedAt.UTC()
	}
	query := `INSERT INTO block_revision (
			id, workspace_id, page_id, block_id, page_version, block_version,
			op, op_id, batch_id, actor_id, before, after, created_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`
	_, err := tx.ExecContext(
		ctx, query,
		rev.ID, rev.WorkspaceID, rev.PageID, rev.BlockID, rev.PageVersion, rev.BlockVersion,
		rev.Op, nullString(rev.OpID), rev.BatchID, rev.ActorID,
		nullStringPtr(rev.Before), nullStringPtr(rev.After), formatTime(rev.CreatedAt),
	)
	if err != nil {
		if isUniqueViolation(err) {
			return BlockRevision{}, fmt.Errorf("%w: duplicate block revision (%s, v%d)", ErrConflict, rev.BlockID, rev.BlockVersion)
		}
		return BlockRevision{}, err
	}
	return rev, nil
}

func (s *Store) ListRevisionsSince(ctx context.Context, pageID string, sincePageVersion int64) ([]BlockRevision, error) {
	query := `SELECT id, workspace_id, page_id, block_id, page_version, block_version, op, op_id, batch_id, actor_id, before, after, created_at
		FROM block_revision
		WHERE page_id = ? AND page_version > ?
		ORDER BY page_version ASC, block_version ASC, id ASC;`
	rows, err := s.reader.QueryContext(ctx, query, pageID, sincePageVersion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var revs []BlockRevision
	for rows.Next() {
		var r BlockRevision
		var opID, before, after sql.NullString
		var createdAt SQLTime
		if err := rows.Scan(&r.ID, &r.WorkspaceID, &r.PageID, &r.BlockID, &r.PageVersion, &r.BlockVersion, &r.Op, &opID, &r.BatchID, &r.ActorID, &before, &after, &createdAt); err != nil {
			return nil, err
		}
		r.OpID = opID.String
		if before.Valid {
			v := before.String
			r.Before = &v
		}
		if after.Valid {
			v := after.String
			r.After = &v
		}
		r.CreatedAt = createdAt.Time()
		revs = append(revs, r)
	}
	return revs, rows.Err()
}

func (s *Store) UpsertBlockFTSTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, blockID, pageTitle, plainText string) error {
	if s.isPostgres() {
		_, err := tx.ExecContext(ctx, `UPDATE block SET search = to_tsvector('english', coalesce(plain_text, '')) WHERE id = ?;`, blockID)
		return err
	}
	// SQLite external-content block_fts is maintained automatically by triggers on block.
	return nil
}

func (s *Store) DeleteBlockFTSTx(ctx context.Context, tx *sql.Tx, blockID string) error {
	// SQLite external-content block_fts is maintained automatically by triggers on block.
	return nil
}

func (s *Store) UpsertPageFTSTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID, title, body string) error {
	if s.isPostgres() {
		_, err := tx.ExecContext(ctx, `UPDATE page SET search = setweight(to_tsvector('english', coalesce(?, '')), 'A') WHERE workspace_id = ? AND id = ?;`,
			title, workspaceID, pageID)
		return err
	}
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE page_id = ?;`, pageID); err != nil {
		return err
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO page_fts (page_id, workspace_id, title, body) VALUES (?, ?, ?, '');`,
		pageID, workspaceID, title)
	return err
}

func (s *Store) RebuildPageFTSBodyTx(ctx context.Context, tx *sql.Tx, workspaceID, pageID string) error {
	var title, kind string
	if err := tx.QueryRowContext(ctx, `SELECT title, kind FROM page WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, pageID).Scan(&title, &kind); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return nil
		}
		return err
	}
	if kind == "row" {
		return s.upsertRowPageFTSTx(ctx, tx, workspaceID, pageID, title)
	}
	return s.UpsertPageFTSTx(ctx, tx, workspaceID, pageID, title, "")
}

func (s *Store) ReplaceBlockPageLinksTx(ctx context.Context, tx *sql.Tx, workspaceID, sourcePageID, blockID string, targetPageIDs []string) error {
	if _, err := tx.ExecContext(ctx, `DELETE FROM page_link WHERE workspace_id = ? AND source_page_id = ? AND block_id = ?;`, workspaceID, sourcePageID, blockID); err != nil {
		return err
	}
	if len(targetPageIDs) == 0 {
		return nil
	}
	nowStr := formatTime(time.Now().UTC())
	seen := make(map[string]struct{}, len(targetPageIDs))
	for _, targetID := range targetPageIDs {
		if targetID == "" {
			continue
		}
		if _, dup := seen[targetID]; dup {
			continue
		}
		seen[targetID] = struct{}{}
		if _, err := tx.ExecContext(ctx, `INSERT INTO page_link (id, workspace_id, source_page_id, target_page_id, block_id, created_at) VALUES (?, ?, ?, ?, ?, ?);`,
			ids.New(), workspaceID, sourcePageID, targetID, blockID, nowStr); err != nil {
			return err
		}
	}
	return nil
}

func (s *Store) GetIdempotencyKeyTx(ctx context.Context, tx *sql.Tx, workspaceID, actorID, key string, now time.Time) (IdempotencyRecord, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	query := `SELECT workspace_id, actor_id, key, request_hash, status, response, resource_id, created_at, expires_at
		FROM idempotency_key
		WHERE workspace_id = ? AND actor_id = ? AND key = ? AND expires_at > ?;`
	var rec IdempotencyRecord
	var resp, resID sql.NullString
	var createdAt, expAt SQLTime
	err := tx.QueryRowContext(ctx, query, workspaceID, actorID, key, formatTime(now)).Scan(
		&rec.WorkspaceID, &rec.ActorID, &rec.Key, &rec.RequestHash, &rec.Status, &resp, &resID, &createdAt, &expAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return IdempotencyRecord{}, ErrNotFound
	}
	if err != nil {
		return IdempotencyRecord{}, err
	}
	if resp.Valid {
		v := resp.String
		rec.Response = &v
	}
	if resID.Valid {
		v := resID.String
		rec.ResourceID = &v
	}
	rec.CreatedAt = createdAt.Time()
	rec.ExpiresAt = expAt.Time()
	return rec, nil
}

func (s *Store) PutIdempotencyKeyTx(ctx context.Context, tx *sql.Tx, rec IdempotencyRecord) error {
	now := time.Now().UTC()
	if rec.CreatedAt.IsZero() {
		rec.CreatedAt = now
	}
	if rec.ExpiresAt.IsZero() {
		rec.ExpiresAt = rec.CreatedAt.Add(24 * time.Hour)
	}
	query := `INSERT INTO idempotency_key (workspace_id, actor_id, key, request_hash, status, response, resource_id, created_at, expires_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(workspace_id, actor_id, key) DO UPDATE SET
			request_hash = excluded.request_hash,
			status = excluded.status,
			response = excluded.response,
			resource_id = excluded.resource_id,
			expires_at = excluded.expires_at;`
	_, err := tx.ExecContext(ctx, query,
		rec.WorkspaceID, rec.ActorID, rec.Key, rec.RequestHash, rec.Status,
		nullStringPtr(rec.Response), nullStringPtr(rec.ResourceID),
		formatTime(rec.CreatedAt), formatTime(rec.ExpiresAt),
	)
	return err
}

func (s *Store) UpsertLease(ctx context.Context, lease LeaseRow) error {
	return s.UpsertLeaseWithCutoff(ctx, lease, time.Time{})
}

func (s *Store) UpsertLeaseWithCutoff(ctx context.Context, lease LeaseRow, takeoverCutoff time.Time) error {
	if lease.ID == "" {
		lease.ID = ids.New()
	}
	if lease.Field == "" {
		lease.Field = "text"
	}
	now := time.Now().UTC()
	if lease.CreatedAt.IsZero() {
		lease.CreatedAt = now
	} else {
		lease.CreatedAt = lease.CreatedAt.UTC()
	}
	if lease.UpdatedAt.IsZero() {
		lease.UpdatedAt = now
	} else {
		lease.UpdatedAt = lease.UpdatedAt.UTC()
	}
	if takeoverCutoff.IsZero() {
		takeoverCutoff = lease.UpdatedAt
	} else {
		takeoverCutoff = takeoverCutoff.UTC()
	}
	connVal := ""
	if lease.ConnID != nil {
		connVal = *lease.ConnID
	}
	query := `INSERT INTO lease (id, workspace_id, page_id, block_id, field, holder_id, conn_id, expires_at, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT(page_id, block_id, field) DO UPDATE SET
			id = excluded.id,
			holder_id = excluded.holder_id,
			conn_id = excluded.conn_id,
			expires_at = excluded.expires_at,
			updated_at = excluded.updated_at
		WHERE lease.expires_at <= ?
		   OR (lease.holder_id = ? AND COALESCE(lease.conn_id, '') = ?);`
	res, err := s.writer.ExecContext(ctx, query,
		lease.ID, lease.WorkspaceID, lease.PageID, lease.BlockID, lease.Field, lease.HolderID,
		nullStringPtr(lease.ConnID), formatTime(lease.ExpiresAt),
		formatTime(lease.CreatedAt), formatTime(lease.UpdatedAt),
		formatTime(takeoverCutoff), lease.HolderID, connVal,
	)
	if err != nil {
		if isForeignKeyViolation(err) {
			return fmt.Errorf("%w: block %q does not exist", ErrNotFound, lease.BlockID)
		}
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return fmt.Errorf("%w: lease held by another holder", ErrConflict)
	}
	return nil
}

func (s *Store) DeleteLease(ctx context.Context, pageID, blockID, field, holderID string) error {
	if field == "" {
		field = "text"
	}
	_, err := s.writer.ExecContext(ctx, `DELETE FROM lease WHERE page_id = ? AND block_id = ? AND field = ? AND holder_id = ?;`,
		pageID, blockID, field, holderID)
	return err
}

func (s *Store) DeleteLeaseExact(ctx context.Context, pageID, blockID, field, holderID, connID, leaseID string) error {
	if field == "" {
		field = "text"
	}
	var err error
	switch {
	case leaseID != "":
		_, err = s.writer.ExecContext(ctx, `DELETE FROM lease WHERE page_id = ? AND block_id = ? AND field = ? AND id = ? AND holder_id = ?;`,
			pageID, blockID, field, leaseID, holderID)
	case connID != "":
		_, err = s.writer.ExecContext(ctx, `DELETE FROM lease WHERE page_id = ? AND block_id = ? AND field = ? AND holder_id = ? AND COALESCE(conn_id, '') = ?;`,
			pageID, blockID, field, holderID, connID)
	default:
		_, err = s.writer.ExecContext(ctx, `DELETE FROM lease WHERE page_id = ? AND block_id = ? AND field = ? AND holder_id = ? AND COALESCE(conn_id, '') = '';`,
			pageID, blockID, field, holderID)
	}
	return err
}

// DeleteExpiredLease deletes a lease row only if its ID still matches and it has expired on the writer.
func (s *Store) DeleteExpiredLease(ctx context.Context, pageID, blockID, field, leaseID string, now time.Time) error {
	if field == "" {
		field = "text"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	_, err := s.writer.ExecContext(ctx, `DELETE FROM lease WHERE page_id = ? AND block_id = ? AND field = ? AND id = ? AND expires_at <= ?;`,
		pageID, blockID, field, leaseID, formatTime(now))
	return err
}

// GetLease fetches the current lease row for (pageID, blockID, field) from the authoritative pool.
func (s *Store) GetLease(ctx context.Context, pageID, blockID, field string) (LeaseRow, error) {
	if field == "" {
		field = "text"
	}
	query := `SELECT id, workspace_id, page_id, block_id, field, holder_id, conn_id, expires_at, created_at, updated_at
		FROM lease WHERE page_id = ? AND block_id = ? AND field = ?;`
	var l LeaseRow
	var connID sql.NullString
	var expAt, createdAt, updatedAt SQLTime
	err := s.authzDB().QueryRowContext(ctx, query, pageID, blockID, field).Scan(
		&l.ID, &l.WorkspaceID, &l.PageID, &l.BlockID, &l.Field, &l.HolderID, &connID, &expAt, &createdAt, &updatedAt,
	)
	if errors.Is(err, sql.ErrNoRows) {
		return LeaseRow{}, ErrNotFound
	}
	if err != nil {
		return LeaseRow{}, err
	}
	if connID.Valid {
		v := connID.String
		l.ConnID = &v
	}
	l.ExpiresAt = expAt.Time()
	l.CreatedAt = createdAt.Time()
	l.UpdatedAt = updatedAt.Time()
	return l, nil
}

func (s *Store) ListActiveLeases(ctx context.Context, pageID string, now time.Time) ([]LeaseRow, error) {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	query := `SELECT id, workspace_id, page_id, block_id, field, holder_id, conn_id, expires_at, created_at, updated_at
		FROM lease WHERE page_id = ? AND expires_at > ? ORDER BY created_at ASC;`
	rows, err := s.authzDB().QueryContext(ctx, query, pageID, formatTime(now))
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var leases []LeaseRow
	for rows.Next() {
		var l LeaseRow
		var connID sql.NullString
		var expAt, createdAt, updatedAt SQLTime
		if err := rows.Scan(&l.ID, &l.WorkspaceID, &l.PageID, &l.BlockID, &l.Field, &l.HolderID, &connID, &expAt, &createdAt, &updatedAt); err != nil {
			return nil, err
		}
		if connID.Valid {
			v := connID.String
			l.ConnID = &v
		}
		l.ExpiresAt = expAt.Time()
		l.CreatedAt = createdAt.Time()
		l.UpdatedAt = updatedAt.Time()
		leases = append(leases, l)
	}
	return leases, rows.Err()
}

// InsertMentionNotification inserts an idempotent mention notification for a user on a page/block.
func (s *Store) InsertMentionNotification(ctx context.Context, in MentionNotificationInput) (bool, error) {
	if in.WorkspaceID == "" || in.RecipientUserID == "" {
		return false, errors.New("workspace_id and recipient_user_id are required")
	}
	if in.RecipientUserID == in.ActorID {
		return false, nil
	}
	if in.Payload == "" {
		in.Payload = "{}"
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}

	inserted := false
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var exists int
		qArgs := []any{in.WorkspaceID, in.RecipientUserID}
		actorCond := "actor_id IS NULL"
		if in.ActorID != "" {
			actorCond = "actor_id = ?"
			qArgs = append(qArgs, in.ActorID)
		}
		pageCond := "page_id IS NULL"
		if in.PageID != "" {
			pageCond = "page_id = ?"
			qArgs = append(qArgs, in.PageID)
		}
		qArgs = append(qArgs, in.Payload)
		err := tx.QueryRowContext(ctx, `SELECT 1 FROM notification
			WHERE workspace_id = ? AND user_id = ? AND type = 'mention'
				AND `+actorCond+` AND `+pageCond+`
				AND payload = ? AND read_at IS NULL
			LIMIT 1;`, qArgs...).Scan(&exists)
		if err == nil {
			return nil
		}
		if !errors.Is(err, sql.ErrNoRows) {
			return err
		}

		_, err = tx.ExecContext(ctx, `INSERT INTO notification (
				id, workspace_id, user_id, type, actor_id, page_id, is_mention, payload, created_at
			) VALUES (?, ?, ?, 'mention', ?, ?, ?, ?, ?);`,
			ids.New(), in.WorkspaceID, in.RecipientUserID, nullString(in.ActorID), nullString(in.PageID), s.boolParam(true), in.Payload, formatTime(in.CreatedAt))
		if err != nil {
			return err
		}
		inserted = true
		return nil
	})
	return inserted, err
}

type ReplyNotificationInput struct {
	WorkspaceID     string
	RecipientUserID string
	ActorID         string
	PageID          string
	ThreadID        string
	CommentID       string
	Payload         string
	CreatedAt       time.Time
}

func (s *Store) InsertReplyNotification(ctx context.Context, in ReplyNotificationInput) (bool, error) {
	if in.RecipientUserID == "" || in.RecipientUserID == in.ActorID {
		return false, nil
	}
	if in.Payload == "" {
		in.Payload = "{}"
	}
	if in.CreatedAt.IsZero() {
		in.CreatedAt = time.Now().UTC()
	}
	inserted := false
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if in.CommentID != "" {
			var exists int
			err := tx.QueryRowContext(ctx, `SELECT 1 FROM notification
				WHERE workspace_id = ? AND user_id = ? AND type = 'reply' AND comment_id = ?
				LIMIT 1;`, in.WorkspaceID, in.RecipientUserID, in.CommentID).Scan(&exists)
			if err == nil {
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}
		_, err := tx.ExecContext(ctx, `INSERT INTO notification (
				id, workspace_id, user_id, type, actor_id, page_id, thread_id, comment_id, is_mention, payload, created_at
			) VALUES (?, ?, ?, 'reply', ?, ?, ?, ?, ?, ?, ?);`,
			ids.New(), in.WorkspaceID, in.RecipientUserID, nullString(in.ActorID), nullString(in.PageID),
			nullString(in.ThreadID), nullString(in.CommentID), s.boolParam(false), in.Payload, formatTime(in.CreatedAt))
		if err != nil {
			return err
		}
		inserted = true
		return nil
	})
	return inserted, err
}

func (s *Store) ListThreadParticipantIDs(ctx context.Context, workspaceID, threadID string) ([]string, error) {
	uidFilter := `uid IS NOT NULL AND uid != ''`
	if s.isPostgres() {
		uidFilter = `uid IS NOT NULL`
	}
	// #nosec G202 -- uidFilter is a constant dialect-selected SQL predicate; all values bound via ?
	rows, err := s.reader.QueryContext(ctx, `
		SELECT DISTINCT uid FROM (
			SELECT created_by AS uid FROM thread WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL
			UNION
			SELECT author_id AS uid FROM comment WHERE workspace_id = ? AND thread_id = ? AND deleted_at IS NULL
		) AS tp WHERE `+uidFilter+`;`, workspaceID, threadID, workspaceID, threadID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		out = append(out, uid)
	}
	return out, rows.Err()
}

type blockQuerier interface {
	QueryContext(ctx context.Context, query string, args ...any) (*sql.Rows, error)
}

func queryBlocks(ctx context.Context, q blockQuerier, query string, args ...any) ([]Block, error) {
	rows, err := q.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var blocks []Block
	for rows.Next() {
		b, err := scanBlock(rows)
		if err != nil {
			return nil, err
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}

func scanBlock(row rowScanner) (Block, error) {
	var b Block
	var parentID sql.NullString
	var deleted SQLNullTime
	var createdAt, updatedAt SQLTime

	if err := row.Scan(
		&b.ID, &b.WorkspaceID, &b.PageID, &parentID, &b.Depth, &b.OrderKey,
		&b.Type, &b.Props, &b.PlainText, &b.Version, &b.CreatedBy, &b.UpdatedBy,
		&createdAt, &updatedAt, &deleted,
	); err != nil {
		return Block{}, err
	}
	if parentID.Valid {
		v := parentID.String
		b.ParentBlockID = &v
	}
	b.CreatedAt = createdAt.Time()
	b.UpdatedAt = updatedAt.Time()
	b.DeletedAt = deleted.Ptr()
	return b, nil
}
