package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// WatchPage subscribes userID to edit notifications for (workspaceID, pageID).
// Duplicate subscriptions are idempotent.
func (s *Store) WatchPage(ctx context.Context, workspaceID, pageID, userID string, now time.Time) error {
	if workspaceID == "" || pageID == "" || userID == "" {
		return errors.New("store: workspace_id, page_id, and user_id are required")
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	q := s.rebind(`
		INSERT INTO page_watch (workspace_id, page_id, user_id, created_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT (workspace_id, page_id, user_id) DO NOTHING;`)
	_, err := s.writer.ExecContext(ctx, q, workspaceID, pageID, userID, formatTime(now))
	return err
}

// UnwatchPage removes userID's edit notification subscription for (workspaceID, pageID).
func (s *Store) UnwatchPage(ctx context.Context, workspaceID, pageID, userID string) error {
	if workspaceID == "" || pageID == "" || userID == "" {
		return errors.New("store: workspace_id, page_id, and user_id are required")
	}
	q := s.rebind(`DELETE FROM page_watch WHERE workspace_id = ? AND page_id = ? AND user_id = ?;`)
	_, err := s.writer.ExecContext(ctx, q, workspaceID, pageID, userID)
	return err
}

// IsWatchingPage reports whether userID is watching (workspaceID, pageID).
func (s *Store) IsWatchingPage(ctx context.Context, workspaceID, pageID, userID string) (bool, error) {
	if workspaceID == "" || pageID == "" || userID == "" {
		return false, nil
	}
	q := s.rebind(`SELECT 1 FROM page_watch WHERE workspace_id = ? AND page_id = ? AND user_id = ? LIMIT 1;`)
	var one int
	err := s.reader.QueryRowContext(ctx, q, workspaceID, pageID, userID).Scan(&one)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// ListPageWatchers returns all watcher user IDs for (workspaceID, pageID) sorted deterministically.
func (s *Store) ListPageWatchers(ctx context.Context, workspaceID, pageID string) ([]string, error) {
	if workspaceID == "" || pageID == "" {
		return nil, nil
	}
	q := s.rebind(`SELECT user_id FROM page_watch WHERE workspace_id = ? AND page_id = ? ORDER BY user_id ASC;`)
	rows, err := s.reader.QueryContext(ctx, q, workspaceID, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	watchers := make([]string, 0)
	for rows.Next() {
		var uid string
		if err := rows.Scan(&uid); err != nil {
			return nil, err
		}
		watchers = append(watchers, uid)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return watchers, nil
}
