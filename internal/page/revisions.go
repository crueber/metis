package page

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

// DefaultRevisionSessionGap is the maximum quiet interval between consecutive
// revisions by the same actor before a new logical edit session begins.
const DefaultRevisionSessionGap = 5 * time.Minute

// RevisionSession represents a human-meaningful edit session collapsed from
// consecutive low-level block_revision rows by the same actor within a time gap.
type RevisionSession struct {
	Version          int       `json:"version"`
	ActorID          string    `json:"actor_id"`
	StartPageVersion int64     `json:"start_page_version"`
	EndPageVersion   int64     `json:"end_page_version"`
	StartedAt        time.Time `json:"started_at"`
	EndedAt          time.Time `json:"ended_at"`
	OpCount          int       `json:"op_count"`
	BlockIDs         []string  `json:"block_ids"`
}

// GroupRevisionSessions collapses chronologically ordered block revisions into
// logical edit sessions. Consecutive revisions by the same actor separated by
// at most gap are merged into a single RevisionSession; actor changes or quiet
// gaps exceeding gap start a new logical version.
func GroupRevisionSessions(revs []store.BlockRevision, gap time.Duration) []RevisionSession {
	if len(revs) == 0 {
		return []RevisionSession{}
	}
	if gap <= 0 {
		gap = DefaultRevisionSessionGap
	}

	sessions := make([]RevisionSession, 0, len(revs))
	var seenBlocks map[string]bool

	for _, r := range revs {
		n := len(sessions)
		sameSession := false
		if n > 0 {
			cur := &sessions[n-1]
			if cur.ActorID == r.ActorID {
				delta := r.CreatedAt.Sub(cur.EndedAt)
				if delta >= 0 && delta <= gap {
					sameSession = true
				}
			}
		}

		if !sameSession {
			seenBlocks = map[string]bool{}
			s := RevisionSession{
				Version:          n + 1,
				ActorID:          r.ActorID,
				StartPageVersion: r.PageVersion,
				EndPageVersion:   r.PageVersion,
				StartedAt:        r.CreatedAt,
				EndedAt:          r.CreatedAt,
				OpCount:          1,
			}
			if r.BlockID != "" {
				seenBlocks[r.BlockID] = true
				s.BlockIDs = []string{r.BlockID}
			} else {
				s.BlockIDs = []string{}
			}
			sessions = append(sessions, s)
			continue
		}

		cur := &sessions[n-1]
		if r.PageVersion > cur.EndPageVersion {
			cur.EndPageVersion = r.PageVersion
		}
		if r.CreatedAt.After(cur.EndedAt) {
			cur.EndedAt = r.CreatedAt
		}
		cur.OpCount++
		if r.BlockID != "" && !seenBlocks[r.BlockID] {
			seenBlocks[r.BlockID] = true
			cur.BlockIDs = append(cur.BlockIDs, r.BlockID)
		}
	}

	return sessions
}

// ListRevisionSessions returns the logical edit sessions for a page by grouping
// its append-only block_revision rows by actor and quiet interval.
func (s *Service) ListRevisionSessions(ctx context.Context, wsID, pageID string, gap time.Duration) ([]RevisionSession, error) {
	if s.store == nil {
		return nil, errors.New("store is not configured")
	}
	p, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if p.DeletedAt != nil {
		return nil, ErrPageDeleted
	}
	revs, err := s.store.ListRevisionsSince(ctx, pageID, 0)
	if err != nil {
		return nil, err
	}
	return GroupRevisionSessions(revs, gap), nil
}

// ReconstructBlocksAtVersion reconstructs the live ordered block list of a page
// at targetPageVersion from the append-only block_revision log (06 §8).
func (s *Service) ReconstructBlocksAtVersion(ctx context.Context, wsID, pageID string, targetPageVersion int64) ([]store.Block, error) {
	if s.store == nil {
		return nil, errors.New("store is not configured")
	}
	p, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return nil, ErrNotFound
		}
		return nil, err
	}
	if p.DeletedAt != nil {
		return nil, ErrPageDeleted
	}
	if targetPageVersion < 1 || targetPageVersion > int64(p.Version) {
		return nil, ErrNotFound
	}

	revs, err := s.store.ListRevisionsSince(ctx, pageID, 0)
	if err != nil {
		return nil, err
	}

	latestByBlock := make(map[string]store.BlockRevision)
	for _, r := range revs {
		if r.PageVersion > targetPageVersion {
			continue
		}
		latestByBlock[r.BlockID] = r
	}

	live := make([]store.Block, 0, len(latestByBlock))
	for _, r := range latestByBlock {
		if r.Op == "delete" || r.After == nil || *r.After == "" {
			continue
		}
		var b store.Block
		if err := json.Unmarshal([]byte(*r.After), &b); err != nil {
			continue
		}
		if b.DeletedAt != nil {
			continue
		}
		live = append(live, b)
	}

	return orderBlocksInTreeOrder(live), nil
}

// orderBlocksInTreeOrder returns blocks in deterministic document reading order
// (pre-order DFS sorted by order_key then ID within each parent).
func orderBlocksInTreeOrder(blocks []store.Block) []store.Block {
	if len(blocks) <= 1 {
		return blocks
	}
	byID := make(map[string]store.Block, len(blocks))
	children := make(map[string][]store.Block)
	for _, b := range blocks {
		byID[b.ID] = b
	}
	for _, b := range blocks {
		parentKey := ""
		if b.ParentBlockID != nil && *b.ParentBlockID != "" {
			if _, ok := byID[*b.ParentBlockID]; ok {
				parentKey = *b.ParentBlockID
			}
		}
		children[parentKey] = append(children[parentKey], b)
	}
	for k := range children {
		list := children[k]
		sort.Slice(list, func(i, j int) bool {
			if list[i].OrderKey != list[j].OrderKey {
				return list[i].OrderKey < list[j].OrderKey
			}
			return list[i].ID < list[j].ID
		})
		children[k] = list
	}

	out := make([]store.Block, 0, len(blocks))
	visited := make(map[string]bool, len(blocks))
	var walk func(parentID string)
	walk = func(parentID string) {
		for _, b := range children[parentID] {
			if visited[b.ID] {
				continue
			}
			visited[b.ID] = true
			out = append(out, b)
			walk(b.ID)
		}
	}
	walk("")
	// Append any disconnected blocks deterministically if a cycle existed.
	if len(out) < len(blocks) {
		sort.Slice(blocks, func(i, j int) bool {
			if blocks[i].OrderKey != blocks[j].OrderKey {
				return blocks[i].OrderKey < blocks[j].OrderKey
			}
			return blocks[i].ID < blocks[j].ID
		})
		for _, b := range blocks {
			if !visited[b.ID] {
				out = append(out, b)
			}
		}
	}
	return out
}

// RestoreToVersion non-destructively restores a page's block tree to the exact
// reconstructed state at targetPageVersion by committing a new forward page
// version and appending block_revision rows for every changed block.
func (s *Service) RestoreToVersion(ctx context.Context, wsID, pageID string, targetPageVersion int64, actorID string) (int64, error) {
	if s.store == nil {
		return 0, errors.New("store is not configured")
	}
	targetBlocks, err := s.ReconstructBlocksAtVersion(ctx, wsID, pageID, targetPageVersion)
	if err != nil {
		return 0, err
	}
	pg, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return 0, ErrNotFound
		}
		return 0, err
	}
	if pg.DeletedAt != nil {
		return 0, ErrPageDeleted
	}

	targetMap := make(map[string]store.Block, len(targetBlocks))
	for _, b := range targetBlocks {
		targetMap[b.ID] = b
	}

	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	nowStr := now.Format(time.RFC3339Nano)
	batchID := ids.New()
	var newPageVersion int64

	err = s.store.WithTx(ctx, func(tx *sql.Tx) error {
		curBlocks, err := listAllPageBlocksTx(ctx, tx, pageID)
		if err != nil {
			return err
		}
		curMap := make(map[string]store.Block, len(curBlocks))
		for _, b := range curBlocks {
			curMap[b.ID] = b
		}

		newPageVersion, err = s.store.BumpPageVersionTx(ctx, tx, wsID, pageID, actorID, nil, now)
		if err != nil {
			return err
		}

		// Pass 1: Soft-delete live blocks that did not exist at targetPageVersion.
		for _, cur := range curBlocks {
			if cur.DeletedAt != nil {
				continue
			}
			if _, keep := targetMap[cur.ID]; keep {
				continue
			}
			next := cur
			next.Version = cur.Version + 1
			next.UpdatedBy = actorID
			next.UpdatedAt = now
			next.DeletedAt = &now

			if _, err := tx.ExecContext(ctx,
				`UPDATE block SET deleted_at = ?, version = ?, updated_by = ?, updated_at = ? WHERE page_id = ? AND id = ?;`,
				nowStr, next.Version, actorID, nowStr, pageID, cur.ID,
			); err != nil {
				return err
			}
			if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
				WorkspaceID:  wsID,
				PageID:       pageID,
				BlockID:      cur.ID,
				PageVersion:  newPageVersion,
				BlockVersion: next.Version,
				Op:           "delete",
				OpID:         ids.New(),
				BatchID:      batchID,
				ActorID:      actorID,
				Before:       blockJSON(cur),
				After:        blockJSON(next),
				CreatedAt:    now,
			}); err != nil {
				return err
			}
			if err := s.store.DeleteBlockFTSTx(ctx, tx, cur.ID); err != nil {
				return err
			}
		}

		// Pass 2: Assign scratch order_keys to live blocks whose restored state differs,
		// preventing transient unique index collisions on (page_id, parent_block_id, order_key).
		toUpdate := make([]store.Block, 0, len(targetBlocks))
		for _, tb := range targetBlocks {
			cur, exists := curMap[tb.ID]
			if exists && cur.DeletedAt == nil &&
				ptrEqual(cur.ParentBlockID, tb.ParentBlockID) &&
				cur.Depth == tb.Depth &&
				cur.OrderKey == tb.OrderKey &&
				cur.Type == tb.Type &&
				cur.Props == tb.Props &&
				cur.PlainText == tb.PlainText {
				continue
			}
			toUpdate = append(toUpdate, tb)
			if exists && cur.DeletedAt == nil {
				if _, err := tx.ExecContext(ctx,
					`UPDATE block SET order_key = ? WHERE page_id = ? AND id = ?;`,
					fmt.Sprintf("~r~%s", cur.ID), pageID, cur.ID,
				); err != nil {
					return err
				}
			}
		}

		// Pass 3: Apply restored blocks in tree order (parents before children for FK safety).
		for _, tb := range toUpdate {
			cur, exists := curMap[tb.ID]
			if exists {
				next := tb
				next.WorkspaceID = wsID
				next.PageID = pageID
				next.Version = cur.Version + 1
				next.UpdatedBy = actorID
				next.UpdatedAt = now
				next.DeletedAt = nil

				var parentVal any
				if next.ParentBlockID != nil && *next.ParentBlockID != "" {
					parentVal = *next.ParentBlockID
				}
				if _, err := tx.ExecContext(ctx,
					`UPDATE block
					 SET parent_block_id = ?, depth = ?, order_key = ?, type = ?, props = ?, plain_text = ?,
					     version = ?, updated_by = ?, updated_at = ?, deleted_at = NULL
					 WHERE page_id = ? AND id = ?;`,
					parentVal, next.Depth, next.OrderKey, next.Type, next.Props, next.PlainText,
					next.Version, actorID, nowStr, pageID, next.ID,
				); err != nil {
					return err
				}
				if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
					WorkspaceID:  wsID,
					PageID:       pageID,
					BlockID:      next.ID,
					PageVersion:  newPageVersion,
					BlockVersion: next.Version,
					Op:           "restore",
					OpID:         ids.New(),
					BatchID:      batchID,
					ActorID:      actorID,
					Before:       blockJSON(cur),
					After:        blockJSON(next),
					CreatedAt:    now,
				}); err != nil {
					return err
				}
				if err := s.store.UpsertBlockFTSTx(ctx, tx, wsID, pageID, next.ID, pg.Title, next.PlainText); err != nil {
					return err
				}
			} else {
				next := tb
				next.WorkspaceID = wsID
				next.PageID = pageID
				next.Version = 1
				next.CreatedBy = actorID
				next.UpdatedBy = actorID
				next.CreatedAt = now
				next.UpdatedAt = now
				next.DeletedAt = nil
				inserted, err := s.store.InsertBlockTx(ctx, tx, next)
				if err != nil {
					return err
				}
				if _, err := s.store.AppendBlockRevisionTx(ctx, tx, store.BlockRevision{
					WorkspaceID:  wsID,
					PageID:       pageID,
					BlockID:      inserted.ID,
					PageVersion:  newPageVersion,
					BlockVersion: inserted.Version,
					Op:           "insert",
					OpID:         ids.New(),
					BatchID:      batchID,
					ActorID:      actorID,
					Before:       nil,
					After:        blockJSON(inserted),
					CreatedAt:    now,
				}); err != nil {
					return err
				}
				if err := s.store.UpsertBlockFTSTx(ctx, tx, wsID, pageID, inserted.ID, pg.Title, inserted.PlainText); err != nil {
					return err
				}
			}
		}

		if err := s.store.RebuildPageFTSBodyTx(ctx, tx, wsID, pageID); err != nil {
			return err
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return newPageVersion, nil
}

func listAllPageBlocksTx(ctx context.Context, tx *sql.Tx, pageID string) ([]store.Block, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT id, workspace_id, page_id, parent_block_id, depth, order_key,
		       type, props, plain_text, version, created_by, updated_by, created_at, updated_at, deleted_at
		FROM block
		WHERE page_id = ?
		ORDER BY depth ASC, order_key ASC, id ASC;`, pageID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var blocks []store.Block
	for rows.Next() {
		var b store.Block
		var parentID, deletedStr sql.NullString
		var createdStr, updatedStr string
		if err := rows.Scan(
			&b.ID, &b.WorkspaceID, &b.PageID, &parentID, &b.Depth, &b.OrderKey,
			&b.Type, &b.Props, &b.PlainText, &b.Version, &b.CreatedBy, &b.UpdatedBy,
			&createdStr, &updatedStr, &deletedStr,
		); err != nil {
			return nil, err
		}
		if parentID.Valid {
			v := parentID.String
			b.ParentBlockID = &v
		}
		if t, err := time.Parse(time.RFC3339Nano, createdStr); err == nil {
			b.CreatedAt = t
		}
		if t, err := time.Parse(time.RFC3339Nano, updatedStr); err == nil {
			b.UpdatedAt = t
		}
		if deletedStr.Valid && deletedStr.String != "" {
			if t, err := time.Parse(time.RFC3339Nano, deletedStr.String); err == nil {
				b.DeletedAt = &t
			}
		}
		blocks = append(blocks, b)
	}
	return blocks, rows.Err()
}
