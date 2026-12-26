package store

import (
	"context"
	"database/sql"
	"errors"
	"strings"
	"time"
	"unicode"

	"git.packden.us/crueber/metis/internal/ids"
)

type Thread struct {
	ID          string
	WorkspaceID string
	PageID      string
	BlockID     *string
	Anchor      string
	Status      string // open, resolved
	ResolvedBy  *string
	ResolvedAt  *time.Time
	CreatedBy   string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	DeletedAt   *time.Time
	Comments    []Comment
}

type Comment struct {
	ID          string
	WorkspaceID string
	ThreadID    string
	PageID      string
	AuthorID    string
	AuthorName  string
	AuthorColor string
	Body        string
	BodyText    string
	ClientOpID  *string
	CreatedAt   time.Time
	EditedAt    *time.Time
	DeletedAt   *time.Time
}

type CommentReaction struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	PageID      string    `json:"page_id"`
	CommentID   string    `json:"comment_id"`
	UserID      string    `json:"user_id"`
	UserName    string    `json:"user_name,omitempty"`
	Emoji       string    `json:"emoji"`
	CreatedAt   time.Time `json:"created_at"`
}

type ThreadPageResult struct {
	Threads    []Thread
	OpenCount  int
	HasMore    bool
	NextCursor string
}

type Backlink struct {
	SourcePageID string
	SourceTitle  string
	SourceSlug   string
	BlockID      string
	Snippet      string
	UpdatedAt    time.Time
}

type SearchQuery struct {
	WorkspaceID   string
	Query         string
	TitleOnly     bool
	AuthorID      string
	Kind          string // "", "page", "collection" / "database", "row"
	Since         *time.Time
	Limit         int
	MaxCandidates int // optional over-fetch cap for post-SQL ACL filtering (<= 500)
}

type SearchHit struct {
	PageID       string
	ParentPageID *string
	BlockID      string
	Title        string
	Slug         string
	Kind         string
	CreatedBy    string
	Snippet      string
	MatchKind    string // "title" or "block"
	Rank         float64
	UpdatedAt    time.Time
}

type SearchResult struct {
	Hits    []SearchHit
	HasMore bool
	TookMS  int64
}

// Threads & Comments

func (s *Store) CreateThread(ctx context.Context, workspaceID, pageID string, blockID *string, anchorJSON, bodyJSON, bodyText, authorID string, clientOpID *string, now time.Time) (Thread, error) {
	if strings.TrimSpace(bodyText) == "" {
		return Thread{}, errors.New("comment body cannot be empty")
	}
	if strings.TrimSpace(anchorJSON) == "" {
		anchorJSON = "{}"
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var out Thread
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		nowStr := formatTime(now)
		th := Thread{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			PageID:      pageID,
			BlockID:     blockID,
			Anchor:      anchorJSON,
			Status:      "open",
			CreatedBy:   authorID,
			CreatedAt:   now.UTC(),
			UpdatedAt:   now.UTC(),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO thread (id, workspace_id, page_id, block_id, anchor, status, created_by, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, 'open', ?, ?, ?);`,
			th.ID, th.WorkspaceID, th.PageID, nullStringPtr(th.BlockID), th.Anchor, th.CreatedBy, nowStr, nowStr); err != nil {
			return err
		}

		cm := Comment{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			ThreadID:    th.ID,
			PageID:      pageID,
			AuthorID:    authorID,
			Body:        bodyJSON,
			BodyText:    bodyText,
			ClientOpID:  clientOpID,
			CreatedAt:   now.UTC(),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO comment (id, workspace_id, thread_id, page_id, author_id, body, body_text, client_op_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			cm.ID, cm.WorkspaceID, cm.ThreadID, cm.PageID, cm.AuthorID, cm.Body, cm.BodyText, nullStringPtr(cm.ClientOpID), nowStr); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT display_name, avatar_color FROM app_user WHERE id = ?;`, authorID).Scan(&cm.AuthorName, &cm.AuthorColor)

		th.Comments = []Comment{cm}
		out = th
		return nil
	})
	return out, err
}

func (s *Store) ListThreadsByPage(ctx context.Context, workspaceID, pageID string, afterCreatedAt *time.Time, afterID string, limit int) (ThreadPageResult, error) {
	if limit <= 0 || limit > 200 {
		limit = 50
	}

	openCount, err := s.CountOpenThreadsByPage(ctx, workspaceID, pageID)
	if err != nil {
		return ThreadPageResult{}, err
	}

	var rows *sql.Rows
	if afterCreatedAt != nil {
		afterStr := formatTime(*afterCreatedAt)
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, workspace_id, page_id, block_id, anchor, status, resolved_by, resolved_at, created_by, created_at, updated_at, deleted_at
			FROM thread
			WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL
			AND (created_at > ? OR (created_at = ? AND id > ?))
			ORDER BY created_at ASC, id ASC
			LIMIT ?;`, workspaceID, pageID, afterStr, afterStr, afterID, limit+1)
	} else {
		rows, err = s.reader.QueryContext(ctx, `
			SELECT id, workspace_id, page_id, block_id, anchor, status, resolved_by, resolved_at, created_by, created_at, updated_at, deleted_at
			FROM thread
			WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL
			ORDER BY created_at ASC, id ASC
			LIMIT ?;`, workspaceID, pageID, limit+1)
	}
	if err != nil {
		return ThreadPageResult{}, err
	}
	defer rows.Close()

	var threads []Thread
	for rows.Next() {
		th, err := scanThread(rows)
		if err != nil {
			return ThreadPageResult{}, err
		}
		threads = append(threads, th)
	}
	if err := rows.Err(); err != nil {
		return ThreadPageResult{}, err
	}

	hasMore := len(threads) > limit
	if hasMore {
		threads = threads[:limit]
	}

	if len(threads) == 0 {
		return ThreadPageResult{OpenCount: openCount}, nil
	}

	threadIDs := make([]string, len(threads))
	threadByID := make(map[string]*Thread, len(threads))
	for i := range threads {
		threadIDs[i] = threads[i].ID
		threadByID[threads[i].ID] = &threads[i]
	}

	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(threadIDs)), ",")
	args := make([]any, 0, len(threadIDs)+1)
	args = append(args, workspaceID)
	for _, id := range threadIDs {
		args = append(args, id)
	}

	// #nosec G202 -- IN placeholders derive from slice length; every ID is bound via ?
	cRows, err := s.reader.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
			c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
		FROM comment c
		JOIN app_user u ON u.id = c.author_id
		WHERE c.workspace_id = ? AND c.thread_id IN (`+placeholders+`)
		ORDER BY c.created_at ASC, c.id ASC;`, args...)
	if err != nil {
		return ThreadPageResult{}, err
	}
	defer cRows.Close()

	for cRows.Next() {
		cm, err := scanComment(cRows)
		if err != nil {
			return ThreadPageResult{}, err
		}
		if cm.DeletedAt != nil {
			cm.Body = `[]`
			cm.BodyText = "[deleted]"
		}
		if th, ok := threadByID[cm.ThreadID]; ok {
			th.Comments = append(th.Comments, cm)
		}
	}
	if err := cRows.Err(); err != nil {
		return ThreadPageResult{}, err
	}

	var nextCursor string
	if hasMore {
		last := threads[len(threads)-1]
		nextCursor = ids.EncodeCursor(formatTime(last.CreatedAt), last.ID)
	}

	return ThreadPageResult{
		Threads:    threads,
		OpenCount:  openCount,
		HasMore:    hasMore,
		NextCursor: nextCursor,
	}, nil
}

func (s *Store) GetThread(ctx context.Context, workspaceID, threadID string) (Thread, error) {
	th, err := scanThread(s.reader.QueryRowContext(ctx, `
		SELECT id, workspace_id, page_id, block_id, anchor, status, resolved_by, resolved_at, created_by, created_at, updated_at, deleted_at
		FROM thread WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, workspaceID, threadID))
	if errors.Is(err, sql.ErrNoRows) {
		return Thread{}, ErrNotFound
	}
	return th, err
}

func (s *Store) SetThreadStatus(ctx context.Context, workspaceID, threadID, status, actorID string, now time.Time) (Thread, error) {
	if status != "open" && status != "resolved" {
		return Thread{}, errors.New("invalid thread status")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var updated Thread
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var resolvedBy, resolvedAt any
		if status == "resolved" {
			resolvedBy = actorID
			resolvedAt = nowStr
		}
		res, err := tx.ExecContext(ctx, `
			UPDATE thread SET status = ?, resolved_by = ?, resolved_at = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`,
			status, resolvedBy, resolvedAt, nowStr, workspaceID, threadID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		updated, err = scanThread(tx.QueryRowContext(ctx, `
			SELECT id, workspace_id, page_id, block_id, anchor, status, resolved_by, resolved_at, created_by, created_at, updated_at, deleted_at
			FROM thread WHERE workspace_id = ? AND id = ?;`, workspaceID, threadID))
		return err
	})
	return updated, err
}

// CreateComment inserts a comment into a thread, returning existing row (replayed=true) on duplicate (thread_id, client_op_id).
func (s *Store) CreateComment(ctx context.Context, workspaceID, threadID, pageID, authorID, bodyJSON, bodyText string, clientOpID *string, now time.Time) (Comment, bool, error) {
	if strings.TrimSpace(bodyText) == "" {
		return Comment{}, false, errors.New("comment body cannot be empty")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}

	var out Comment
	replayed := false
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if clientOpID != nil && *clientOpID != "" {
			existing, err := scanComment(tx.QueryRowContext(ctx, `
				SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
					c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
				FROM comment c
				JOIN app_user u ON u.id = c.author_id
				WHERE c.thread_id = ? AND c.client_op_id = ?;`, threadID, *clientOpID))
			if err == nil {
				out = existing
				replayed = true
				return nil
			}
			if !errors.Is(err, sql.ErrNoRows) {
				return err
			}
		}

		var exists int
		if err := tx.QueryRowContext(ctx, `SELECT 1 FROM thread WHERE workspace_id = ? AND id = ? AND page_id = ? AND deleted_at IS NULL;`, workspaceID, threadID, pageID).Scan(&exists); errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		} else if err != nil {
			return err
		}

		nowStr := formatTime(now)
		cm := Comment{
			ID:          ids.New(),
			WorkspaceID: workspaceID,
			ThreadID:    threadID,
			PageID:      pageID,
			AuthorID:    authorID,
			Body:        bodyJSON,
			BodyText:    bodyText,
			ClientOpID:  clientOpID,
			CreatedAt:   now.UTC(),
		}
		if _, err := tx.ExecContext(ctx, `INSERT INTO comment (id, workspace_id, thread_id, page_id, author_id, body, body_text, client_op_id, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?);`,
			cm.ID, cm.WorkspaceID, cm.ThreadID, cm.PageID, cm.AuthorID, cm.Body, cm.BodyText, nullStringPtr(cm.ClientOpID), nowStr); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE thread SET updated_at = ? WHERE id = ?;`, nowStr, threadID); err != nil {
			return err
		}
		_ = tx.QueryRowContext(ctx, `SELECT display_name, avatar_color FROM app_user WHERE id = ?;`, authorID).Scan(&cm.AuthorName, &cm.AuthorColor)
		out = cm
		return nil
	})
	return out, replayed, err
}

func (s *Store) GetComment(ctx context.Context, workspaceID, commentID string) (Comment, error) {
	cm, err := scanComment(s.reader.QueryRowContext(ctx, `
		SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
			c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
		FROM comment c
		JOIN app_user u ON u.id = c.author_id
		WHERE c.workspace_id = ? AND c.id = ?;`, workspaceID, commentID))
	if errors.Is(err, sql.ErrNoRows) {
		return Comment{}, ErrNotFound
	}
	return cm, err
}

func (s *Store) EditComment(ctx context.Context, workspaceID, commentID, bodyJSON, bodyText string, now time.Time) (Comment, error) {
	if strings.TrimSpace(bodyText) == "" {
		return Comment{}, errors.New("comment body cannot be empty")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var updated Comment
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		res, err := tx.ExecContext(ctx, `UPDATE comment SET body = ?, body_text = ?, edited_at = ?
			WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, bodyJSON, bodyText, nowStr, workspaceID, commentID)
		if err != nil {
			return err
		}
		if n, _ := res.RowsAffected(); n == 0 {
			return ErrNotFound
		}
		updated, err = scanComment(tx.QueryRowContext(ctx, `
			SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id, u.display_name, u.avatar_color,
				c.body, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
			FROM comment c
			JOIN app_user u ON u.id = c.author_id
			WHERE c.workspace_id = ? AND c.id = ?;`, workspaceID, commentID))
		return err
	})
	return updated, err
}

func (s *Store) SoftDeleteComment(ctx context.Context, workspaceID, commentID string, now time.Time) error {
	if now.IsZero() {
		now = time.Now().UTC()
	}
	res, err := s.writer.ExecContext(ctx, `UPDATE comment SET deleted_at = ?, body = '[]', body_text = '[deleted]'
		WHERE workspace_id = ? AND id = ? AND deleted_at IS NULL;`, formatTime(now), workspaceID, commentID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

func (s *Store) CountOpenThreadsByPage(ctx context.Context, workspaceID, pageID string) (int, error) {
	var count int
	err := s.reader.QueryRowContext(ctx, `SELECT COUNT(*) FROM thread WHERE workspace_id = ? AND page_id = ? AND status = 'open' AND deleted_at IS NULL;`,
		workspaceID, pageID).Scan(&count)
	return count, err
}

func (s *Store) CountOpenCommentsByPage(ctx context.Context, workspaceID, pageID string) (int, error) {
	var count int
	err := s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM comment c
		JOIN thread t ON t.id = c.thread_id AND t.workspace_id = c.workspace_id
		WHERE c.workspace_id = ? AND c.page_id = ?
			AND c.deleted_at IS NULL
			AND t.deleted_at IS NULL
			AND t.status = 'open';`,
		workspaceID, pageID).Scan(&count)
	return count, err
}

// AddCommentReaction idempotently adds a reaction from userID with emoji on commentID.
func (s *Store) AddCommentReaction(ctx context.Context, wsID, pageID, commentID, userID, emoji string) (CommentReaction, error) {
	emoji = strings.TrimSpace(emoji)
	if wsID == "" || pageID == "" || commentID == "" || userID == "" || emoji == "" {
		return CommentReaction{}, errors.New("workspace_id, page_id, comment_id, user_id, and emoji are required")
	}
	nowStr := formatTime(time.Now().UTC())
	var out CommentReaction
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO comment_reaction (id, workspace_id, page_id, comment_id, user_id, emoji, created_at)
			VALUES (?, ?, ?, ?, ?, ?, ?)
			ON CONFLICT (comment_id, user_id, emoji) DO NOTHING;`,
			ids.New(), wsID, pageID, commentID, userID, emoji, nowStr); err != nil {
			return err
		}
		var err error
		out, err = scanCommentReaction(tx.QueryRowContext(ctx, `
			SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
			FROM comment_reaction cr
			LEFT JOIN app_user u ON u.id = cr.user_id
			WHERE cr.comment_id = ? AND cr.user_id = ? AND cr.emoji = ?;`,
			commentID, userID, emoji))
		return err
	})
	return out, err
}

// RemoveCommentReaction removes a user's emoji reaction from commentID (idempotent).
func (s *Store) RemoveCommentReaction(ctx context.Context, commentID, userID, emoji string) error {
	emoji = strings.TrimSpace(emoji)
	if commentID == "" || userID == "" || emoji == "" {
		return errors.New("comment_id, user_id, and emoji are required")
	}
	_, err := s.writer.ExecContext(ctx, `
		DELETE FROM comment_reaction
		WHERE comment_id = ? AND user_id = ? AND emoji = ?;`,
		commentID, userID, emoji)
	return err
}

// ListCommentReactionsByCommentIDs batch-loads reactions for the given comment IDs keyed by comment_id.
func (s *Store) ListCommentReactionsByCommentIDs(ctx context.Context, commentIDs []string) (map[string][]CommentReaction, error) {
	out := make(map[string][]CommentReaction)
	if len(commentIDs) == 0 {
		return out, nil
	}
	seen := make(map[string]bool, len(commentIDs))
	uniqueIDs := make([]string, 0, len(commentIDs))
	for _, id := range commentIDs {
		if id != "" && !seen[id] {
			seen[id] = true
			uniqueIDs = append(uniqueIDs, id)
		}
	}
	if len(uniqueIDs) == 0 {
		return out, nil
	}

	const chunkSize = 500
	for start := 0; start < len(uniqueIDs); start += chunkSize {
		end := start + chunkSize
		if end > len(uniqueIDs) {
			end = len(uniqueIDs)
		}
		chunk := uniqueIDs[start:end]
		inPH, args := inClauseArgs(chunk)
		// #nosec G202 -- inPH only expands fixed "?,?" placeholders for parameterized IDs
		rows, err := s.reader.QueryContext(ctx, `
			SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
			FROM comment_reaction cr
			LEFT JOIN app_user u ON u.id = cr.user_id
			WHERE cr.comment_id IN (`+inPH+`)
			ORDER BY cr.created_at ASC, cr.id ASC;`, args...)
		if err != nil {
			return nil, err
		}
		for rows.Next() {
			r, err := scanCommentReaction(rows)
			if err != nil {
				_ = rows.Close()
				return nil, err
			}
			out[r.CommentID] = append(out[r.CommentID], r)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		if err := rows.Close(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// ListCommentReactionsByPage loads all comment reactions for pageID keyed by comment_id.
func (s *Store) ListCommentReactionsByPage(ctx context.Context, pageID string) (map[string][]CommentReaction, error) {
	out := make(map[string][]CommentReaction)
	if pageID == "" {
		return out, nil
	}
	rows, err := s.reader.QueryContext(ctx, `
		SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
		FROM comment_reaction cr
		LEFT JOIN app_user u ON u.id = cr.user_id
		WHERE cr.page_id = ?
		ORDER BY cr.created_at ASC, cr.id ASC;`, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		r, err := scanCommentReaction(rows)
		if err != nil {
			return nil, err
		}
		out[r.CommentID] = append(out[r.CommentID], r)
	}
	return out, rows.Err()
}

func scanCommentReaction(row rowScanner) (CommentReaction, error) {
	var r CommentReaction
	var createdAt SQLTime
	if err := row.Scan(&r.ID, &r.WorkspaceID, &r.PageID, &r.CommentID, &r.UserID, &r.UserName, &r.Emoji, &createdAt); err != nil {
		return CommentReaction{}, err
	}
	r.CreatedAt = createdAt.Time()
	return r, nil
}

// Backlinks

func (s *Store) ListBacklinks(ctx context.Context, workspaceID, targetPageID string) ([]Backlink, error) {
	query := `
		SELECT p.id, p.title, p.slug, COALESCE(pl.block_id, ''), COALESCE(b.plain_text, ''), p.updated_at
		FROM page_link pl
		JOIN page p ON p.id = pl.source_page_id AND p.workspace_id = pl.workspace_id
		LEFT JOIN block b ON b.id = pl.block_id AND b.page_id = p.id AND b.deleted_at IS NULL
		WHERE pl.workspace_id = ? AND pl.target_page_id = ?
			AND p.deleted_at IS NULL AND p.archived_at IS NULL
		GROUP BY p.id
		ORDER BY p.updated_at DESC, p.id ASC;`
	if s.isPostgres() {
		query = `
			SELECT sub.id, sub.title, sub.slug, sub.block_id, sub.plain_text, sub.updated_at
			FROM (
				SELECT DISTINCT ON (p.id)
					p.id, p.title, p.slug,
					COALESCE(pl.block_id::text, '') AS block_id,
					COALESCE(b.plain_text, '') AS plain_text,
					p.updated_at
				FROM page_link pl
				JOIN page p ON p.id = pl.source_page_id AND p.workspace_id = pl.workspace_id
				LEFT JOIN block b ON b.id = pl.block_id AND b.page_id = p.id AND b.deleted_at IS NULL
				WHERE pl.workspace_id = ? AND pl.target_page_id = ?
					AND p.deleted_at IS NULL AND p.archived_at IS NULL
				ORDER BY p.id ASC, pl.created_at DESC, pl.id ASC
			) sub
			ORDER BY sub.updated_at DESC, sub.id ASC;`
	}
	rows, err := s.reader.QueryContext(ctx, query, workspaceID, targetPageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var backlinks []Backlink
	for rows.Next() {
		var bl Backlink
		var updatedAt SQLTime
		if err := rows.Scan(&bl.SourcePageID, &bl.SourceTitle, &bl.SourceSlug, &bl.BlockID, &bl.Snippet, &updatedAt); err != nil {
			return nil, err
		}
		if len(bl.Snippet) > 140 {
			bl.Snippet = bl.Snippet[:140] + "…"
		}
		bl.UpdatedAt = updatedAt.Time()
		backlinks = append(backlinks, bl)
	}
	return backlinks, rows.Err()
}

// Search (FTS5 / PostgreSQL tsvector)

// SearchWorkspaceFTS runs two ranked full-text queries (titles + block body),
// merges and deduplicates by page_id, and returns top hits with <mark> snippets and timing.
func (s *Store) SearchWorkspaceFTS(ctx context.Context, q SearchQuery) (SearchResult, error) {
	start := time.Now()
	limit := q.Limit
	if limit <= 0 || limit > 20 {
		limit = 20
	}
	maxCand := q.MaxCandidates
	if maxCand <= 0 {
		maxCand = limit
	}
	if maxCand > 500 {
		maxCand = 500
	}
	normKind := strings.ToLower(strings.TrimSpace(q.Kind))
	switch normKind {
	case "database":
		normKind = "collection"
	case "page":
		normKind = "doc"
	}
	q.Kind = normKind

	var sinceStr string
	if q.Since != nil {
		sinceStr = formatTime(*q.Since)
	}

	if s.isPostgres() {
		return s.searchWorkspacePostgres(ctx, q, sinceStr, maxCand, start)
	}

	pageCol := "title body"
	if q.TitleOnly {
		pageCol = "title"
	}
	titleExpr := buildFTSQuery(q.Query, pageCol)
	blockExpr := buildFTSQuery(q.Query, "")
	if blockExpr == "" {
		return SearchResult{TookMS: time.Since(start).Milliseconds()}, nil
	}

	// Query 1: page_fts (titles + row_values body for kind='row')
	titleHits, err := s.queryPageFTS(ctx, q, titleExpr, sinceStr, maxCand)
	if err != nil {
		return SearchResult{}, err
	}

	// Query 2: block_fts (body)
	var blockHits []SearchHit
	if !q.TitleOnly {
		blockHits, err = s.queryBlockFTS(ctx, q, blockExpr, sinceStr, maxCand)
		if err != nil {
			return SearchResult{}, err
		}
	}

	// Merge and dedupe by page_id (title hits take precedence on tie, best bm25 rank preserved)
	merged := make([]SearchHit, 0, len(titleHits)+len(blockHits))
	seen := make(map[string]int)

	for _, h := range titleHits {
		h.Rank -= 1.0 // boost title matches slightly over body-only matches
		seen[h.PageID] = len(merged)
		merged = append(merged, h)
	}
	for _, h := range blockHits {
		if idx, ok := seen[h.PageID]; ok {
			if merged[idx].Snippet == "" {
				merged[idx].Snippet = h.Snippet
				merged[idx].BlockID = h.BlockID
			}
			continue
		}
		seen[h.PageID] = len(merged)
		merged = append(merged, h)
	}

	// Sort ascending by bm25 rank (more negative = stronger FTS5 match), then updated_at DESC
	for i := 1; i < len(merged); i++ {
		for j := i; j > 0; j-- {
			if merged[j].Rank < merged[j-1].Rank || (merged[j].Rank == merged[j-1].Rank && merged[j].UpdatedAt.After(merged[j-1].UpdatedAt)) {
				merged[j], merged[j-1] = merged[j-1], merged[j]
			} else {
				break
			}
		}
	}

	if len(merged) > maxCand {
		merged = merged[:maxCand]
	}

	return SearchResult{
		Hits:   merged,
		TookMS: time.Since(start).Milliseconds(),
	}, nil
}

func (s *Store) searchWorkspacePostgres(ctx context.Context, q SearchQuery, sinceStr string, maxCand int, start time.Time) (SearchResult, error) {
	rawQuery := strings.TrimSpace(q.Query)
	if rawQuery == "" {
		return SearchResult{TookMS: time.Since(start).Milliseconds()}, nil
	}

	titleHits, err := s.queryPageFTSPostgres(ctx, q, rawQuery, sinceStr, maxCand)
	if err != nil {
		return SearchResult{}, err
	}

	var blockHits []SearchHit
	if !q.TitleOnly {
		blockHits, err = s.queryBlockFTSPostgres(ctx, q, rawQuery, sinceStr, maxCand)
		if err != nil {
			return SearchResult{}, err
		}
	}

	merged := make([]SearchHit, 0, len(titleHits)+len(blockHits))
	seen := make(map[string]int)
	for _, h := range titleHits {
		h.Rank += 1.0 // boost title matches slightly over body-only matches
		seen[h.PageID] = len(merged)
		merged = append(merged, h)
	}
	for _, h := range blockHits {
		if idx, ok := seen[h.PageID]; ok {
			if merged[idx].Snippet == "" {
				merged[idx].Snippet = h.Snippet
				merged[idx].BlockID = h.BlockID
			}
			continue
		}
		seen[h.PageID] = len(merged)
		merged = append(merged, h)
	}

	// Sort descending by ts_rank (larger = stronger PostgreSQL tsvector match), then updated_at DESC
	for i := 1; i < len(merged); i++ {
		for j := i; j > 0; j-- {
			if merged[j].Rank > merged[j-1].Rank || (merged[j].Rank == merged[j-1].Rank && merged[j].UpdatedAt.After(merged[j-1].UpdatedAt)) {
				merged[j], merged[j-1] = merged[j-1], merged[j]
			} else {
				break
			}
		}
	}

	if len(merged) > maxCand {
		merged = merged[:maxCand]
	}
	return SearchResult{
		Hits:   merged,
		TookMS: time.Since(start).Milliseconds(),
	}, nil
}

func (s *Store) queryPageFTSPostgres(ctx context.Context, q SearchQuery, rawQuery, sinceStr string, limit int) ([]SearchHit, error) {
	matchExpr := "p.search @@ q.tsq"
	if q.TitleOnly {
		matchExpr = "to_tsvector('english', coalesce(p.title, '')) @@ q.tsq"
	}
	query := `
		WITH q AS (
			SELECT websearch_to_tsquery('english', ?) AS tsq
		)
		SELECT p.id, p.parent_page_id, p.title, p.slug, p.kind,
			p.created_by,
			ts_headline('english', p.title, q.tsq, 'StartSel=<mark>, StopSel=</mark>, MaxFragments=1, MaxWords=18') AS snip,
			ts_rank(p.search, q.tsq) AS rnk,
			p.updated_at
		FROM page p, q
		WHERE p.workspace_id = ?
			AND p.deleted_at IS NULL AND p.archived_at IS NULL
			AND ` + matchExpr + `
			AND (? = '' OR p.created_by::text = ?)
			AND (? = '' OR p.kind = ?)
			AND (? = '' OR p.updated_at >= NULLIF(?, '')::timestamptz)
		ORDER BY rnk DESC, p.updated_at DESC
		LIMIT ?;`

	rows, err := s.reader.QueryContext(ctx, query,
		rawQuery, q.WorkspaceID,
		q.AuthorID, q.AuthorID,
		q.Kind, q.Kind,
		sinceStr, sinceStr,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var parentID sql.NullString
		var updatedAt SQLTime
		if err := rows.Scan(&h.PageID, &parentID, &h.Title, &h.Slug, &h.Kind, &h.CreatedBy, &h.Snippet, &h.Rank, &updatedAt); err != nil {
			return nil, err
		}
		if parentID.Valid {
			v := parentID.String
			h.ParentPageID = &v
		}
		h.MatchKind = "title"
		h.UpdatedAt = updatedAt.Time()
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) queryBlockFTSPostgres(ctx context.Context, q SearchQuery, rawQuery, sinceStr string, limit int) ([]SearchHit, error) {
	const query = `
		WITH q AS (
			SELECT websearch_to_tsquery('english', ?) AS tsq
		)
		SELECT p.id, p.parent_page_id, b.id, p.title, p.slug, p.kind,
			b.created_by,
			ts_headline('english', b.plain_text, q.tsq, 'StartSel=<mark>, StopSel=</mark>, MaxFragments=1, MaxWords=18') AS snip,
			ts_rank(b.search, q.tsq) AS rnk,
			p.updated_at
		FROM block b
		JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		CROSS JOIN q
		WHERE b.workspace_id = ?
			AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.archived_at IS NULL
			AND b.search @@ q.tsq
			AND (? = '' OR b.created_by::text = ? OR p.created_by::text = ?)
			AND (? = '' OR p.kind = ?)
			AND (? = '' OR p.updated_at >= NULLIF(?, '')::timestamptz)
		ORDER BY rnk DESC, p.updated_at DESC
		LIMIT ?;`

	rows, err := s.reader.QueryContext(ctx, query,
		rawQuery, q.WorkspaceID,
		q.AuthorID, q.AuthorID, q.AuthorID,
		q.Kind, q.Kind,
		sinceStr, sinceStr,
		limit,
	)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var parentID sql.NullString
		var updatedAt SQLTime
		if err := rows.Scan(&h.PageID, &parentID, &h.BlockID, &h.Title, &h.Slug, &h.Kind, &h.CreatedBy, &h.Snippet, &h.Rank, &updatedAt); err != nil {
			return nil, err
		}
		if parentID.Valid {
			v := parentID.String
			h.ParentPageID = &v
		}
		h.MatchKind = "block"
		h.UpdatedAt = updatedAt.Time()
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) queryPageFTS(ctx context.Context, q SearchQuery, ftsExpr, sinceStr string, limit int) ([]SearchHit, error) {
	ftsLimit := limit * 4
	if ftsLimit < 200 {
		ftsLimit = 200
	}
	if q.AuthorID != "" || q.Kind != "" || sinceStr != "" {
		ftsLimit = 2000
	}

	query := `
		WITH fts AS MATERIALIZED (
			SELECT page_id, workspace_id,
				snippet(page_fts, 2, '<mark>', '</mark>', '…', 18) AS title_snip,
				snippet(page_fts, 3, '<mark>', '</mark>', '…', 18) AS body_snip,
				bm25(page_fts) AS rnk
			FROM page_fts
			WHERE page_fts MATCH ? AND page_fts.workspace_id = ?
			ORDER BY rnk ASC
			LIMIT ?
		)
		SELECT p.id, p.parent_page_id, p.title, p.slug, p.kind,
			p.created_by, fts.title_snip, fts.body_snip, fts.rnk, p.updated_at
		FROM fts
		CROSS JOIN page p ON p.id = fts.page_id AND p.workspace_id = fts.workspace_id
		WHERE p.deleted_at IS NULL AND p.archived_at IS NULL
			AND (? = '' OR p.created_by = ?)
			AND (? = '' OR p.kind = ?)
			AND (? = '' OR p.updated_at >= ?)
		ORDER BY fts.rnk ASC
		LIMIT ?;`

	rows, err := s.reader.QueryContext(ctx, query,
		ftsExpr, q.WorkspaceID, ftsLimit,
		q.AuthorID, q.AuthorID,
		q.Kind, q.Kind,
		sinceStr, sinceStr,
		limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var hits []SearchHit
	for rows.Next() {
		var h SearchHit
		var parentID sql.NullString
		var titleSnip, bodySnip, updatedStr string
		if err := rows.Scan(&h.PageID, &parentID, &h.Title, &h.Slug, &h.Kind, &h.CreatedBy, &titleSnip, &bodySnip, &h.Rank, &updatedStr); err != nil {
			return nil, err
		}
		if parentID.Valid {
			v := parentID.String
			h.ParentPageID = &v
		}
		if !q.TitleOnly && !strings.Contains(titleSnip, "<mark>") && strings.Contains(bodySnip, "<mark>") {
			h.Snippet = bodySnip
			h.MatchKind = "block"
		} else {
			h.Snippet = titleSnip
			h.MatchKind = "title"
		}
		if t, err := parseTime(updatedStr); err == nil {
			h.UpdatedAt = t
		}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

func (s *Store) queryBlockFTS(ctx context.Context, q SearchQuery, ftsExpr, sinceStr string, limit int) ([]SearchHit, error) {
	ftsLimit := limit * 4
	if ftsLimit < 250 {
		ftsLimit = 250
	}
	if q.AuthorID != "" || q.Kind != "" || sinceStr != "" {
		ftsLimit = 2000
	}

	const query = `
		WITH fts AS MATERIALIZED (
			SELECT rowid AS rid,
				snippet(block_fts, 0, '<mark>', '</mark>', '…', 18) AS snip,
				bm25(block_fts) AS rnk
			FROM block_fts
			WHERE block_fts MATCH ?
			ORDER BY rnk ASC
			LIMIT ?
		)
		SELECT p.id, p.parent_page_id, b.id, p.title, p.slug, p.kind,
			b.created_by, fts.snip, fts.rnk, p.updated_at
		FROM fts
		CROSS JOIN block b NOT INDEXED ON b.rowid = fts.rid
		CROSS JOIN page p ON p.id = b.page_id AND p.workspace_id = b.workspace_id
		WHERE b.workspace_id = ?
			AND b.deleted_at IS NULL AND p.deleted_at IS NULL AND p.archived_at IS NULL
			AND (? = '' OR b.created_by = ? OR p.created_by = ?)
			AND (? = '' OR p.kind = ?)
			AND (? = '' OR p.updated_at >= ?)
		ORDER BY fts.rnk ASC
		LIMIT ?;`

	const maxFTSLimit = 64000
	for {
		rows, err := s.reader.QueryContext(ctx, query,
			ftsExpr, ftsLimit, q.WorkspaceID,
			q.AuthorID, q.AuthorID, q.AuthorID,
			q.Kind, q.Kind,
			sinceStr, sinceStr,
			limit)
		if err != nil {
			return nil, err
		}

		var hits []SearchHit
		for rows.Next() {
			var h SearchHit
			var parentID sql.NullString
			var updatedStr string
			if err := rows.Scan(&h.PageID, &parentID, &h.BlockID, &h.Title, &h.Slug, &h.Kind, &h.CreatedBy, &h.Snippet, &h.Rank, &updatedStr); err != nil {
				_ = rows.Close()
				return nil, err
			}
			if parentID.Valid {
				v := parentID.String
				h.ParentPageID = &v
			}
			h.MatchKind = "block"
			if t, err := parseTime(updatedStr); err == nil {
				h.UpdatedAt = t
			}
			hits = append(hits, h)
		}
		if err := rows.Err(); err != nil {
			_ = rows.Close()
			return nil, err
		}
		_ = rows.Close()

		// Prevent multi-workspace / filtered queries from starving when the global FTS top-K is saturated.
		if len(hits) < limit && ftsLimit < maxFTSLimit {
			var hasMore int
			if err := s.reader.QueryRowContext(ctx, `SELECT 1 FROM block_fts WHERE block_fts MATCH ? LIMIT 1 OFFSET ?;`, ftsExpr, ftsLimit-1).Scan(&hasMore); err == nil {
				ftsLimit *= 8
				if ftsLimit > maxFTSLimit {
					ftsLimit = maxFTSLimit
				}
				continue
			}
		}
		return hits, nil
	}
}

// ReindexWorkspaceSearch rebuilds page_fts and block_fts (or PostgreSQL tsvector columns)
// for all live non-archived pages/blocks in workspaceID.
func (s *Store) ReindexWorkspaceSearch(ctx context.Context, workspaceID string) error {
	reindexRows := func(tx *sql.Tx) error {
		rRows, err := tx.QueryContext(ctx, `
			SELECT id, title FROM page
			WHERE workspace_id = ? AND kind = 'row' AND deleted_at IS NULL AND archived_at IS NULL;`, workspaceID)
		if err != nil {
			return err
		}
		type rowItem struct{ id, title string }
		var items []rowItem
		for rRows.Next() {
			var it rowItem
			if serr := rRows.Scan(&it.id, &it.title); serr != nil {
				_ = rRows.Close()
				return serr
			}
			items = append(items, it)
		}
		if cerr := rRows.Close(); cerr != nil {
			return cerr
		}
		if err := rRows.Err(); err != nil {
			return err
		}
		for _, it := range items {
			if err := s.upsertRowPageFTSTx(ctx, tx, workspaceID, it.id, it.title); err != nil {
				return err
			}
		}
		return nil
	}

	if s.isPostgres() {
		return s.WithTx(ctx, func(tx *sql.Tx) error {
			if _, err := tx.ExecContext(ctx, `
				UPDATE block
				SET search = to_tsvector('english', coalesce(plain_text, ''))
				WHERE workspace_id = ? AND deleted_at IS NULL;`, workspaceID); err != nil {
				return err
			}
			if _, err := tx.ExecContext(ctx, `
				UPDATE page p
				SET search = setweight(to_tsvector('english', coalesce(p.title, '')), 'A')
				WHERE p.workspace_id = ? AND p.deleted_at IS NULL AND p.archived_at IS NULL;`, workspaceID); err != nil {
				return err
			}
			return reindexRows(tx)
		})
	}

	return s.WithTx(ctx, func(tx *sql.Tx) error {
		if _, err := tx.ExecContext(ctx, `INSERT INTO block_fts(block_fts) VALUES('delete-all');`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `
			INSERT INTO block_fts(rowid, plain_text)
			SELECT rowid, plain_text
			FROM block
			WHERE deleted_at IS NULL AND plain_text <> '';`); err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `DELETE FROM page_fts WHERE workspace_id = ?;`, workspaceID); err != nil {
			return err
		}

		if _, err := tx.ExecContext(ctx, `
			INSERT INTO page_fts (page_id, workspace_id, title, body)
			SELECT p.id, p.workspace_id, p.title, ''
			FROM page p
			WHERE p.workspace_id = ? AND p.deleted_at IS NULL AND p.archived_at IS NULL AND p.kind != 'row';`, workspaceID); err != nil {
			return err
		}
		return reindexRows(tx)
	})
}

// buildFTSQuery tokenizes raw user input into safe FTS5 prefix terms so arbitrary
// punctuation never triggers FTS5 syntax errors. If col is non-empty, scopes terms to that column
// (or space-separated list of columns such as "title body").
func buildFTSQuery(raw, col string) string {
	tokens := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	if len(tokens) == 0 {
		return ""
	}
	cols := strings.Fields(col)
	terms := make([]string, 0, len(tokens))
	for _, tok := range tokens {
		if tok == "" {
			continue
		}
		safe := strings.ReplaceAll(tok, `"`, "")
		term := `"` + safe + `"`
		if len([]rune(safe)) >= 2 {
			term += `*`
		}
		if len(cols) == 1 {
			term = cols[0] + `:` + term
		} else if len(cols) > 1 {
			orParts := make([]string, 0, len(cols))
			for _, c := range cols {
				orParts = append(orParts, c+`:`+term)
			}
			term = `(` + strings.Join(orParts, ` OR `) + `)`
		}
		terms = append(terms, term)
		if len(terms) >= 12 {
			break
		}
	}
	return strings.Join(terms, " AND ")
}

func scanThread(row rowScanner) (Thread, error) {
	var th Thread
	var blockID, resolvedBy sql.NullString
	var resolvedAt, deleted SQLNullTime
	var createdAt, updatedAt SQLTime
	if err := row.Scan(&th.ID, &th.WorkspaceID, &th.PageID, &blockID, &th.Anchor, &th.Status, &resolvedBy, &resolvedAt, &th.CreatedBy, &createdAt, &updatedAt, &deleted); err != nil {
		return Thread{}, err
	}
	if blockID.Valid {
		v := blockID.String
		th.BlockID = &v
	}
	if resolvedBy.Valid {
		v := resolvedBy.String
		th.ResolvedBy = &v
	}
	th.ResolvedAt = resolvedAt.Ptr()
	th.CreatedAt = createdAt.Time()
	th.UpdatedAt = updatedAt.Time()
	th.DeletedAt = deleted.Ptr()
	return th, nil
}

func scanComment(row rowScanner) (Comment, error) {
	var cm Comment
	var clientOpID sql.NullString
	var edited, deleted SQLNullTime
	var createdAt SQLTime
	if err := row.Scan(&cm.ID, &cm.WorkspaceID, &cm.ThreadID, &cm.PageID, &cm.AuthorID, &cm.AuthorName, &cm.AuthorColor, &cm.Body, &cm.BodyText, &clientOpID, &createdAt, &edited, &deleted); err != nil {
		return Comment{}, err
	}
	if clientOpID.Valid {
		v := clientOpID.String
		cm.ClientOpID = &v
	}
	cm.CreatedAt = createdAt.Time()
	cm.EditedAt = edited.Ptr()
	cm.DeletedAt = deleted.Ptr()
	return cm, nil
}
