package page

import (
	"context"
	"errors"
	"slices"

	"git.packden.us/crueber/metis/internal/store"
)

// Snapshot represents the current state or delta of a page's blocks, active leases, and comment count.
type Snapshot struct {
	Page             store.Page    `json:"page"`
	Blocks           []store.Block `json:"blocks"`
	DeletedBlockIDs  []string      `json:"deleted_block_ids,omitempty"`
	Leases           []Lease       `json:"leases"`
	OpenCommentCount int           `json:"open_comment_count"`
	PageVersion      int64         `json:"page_version"`
}

// GetSnapshot returns the page metadata, ordered blocks (full, delta since sinceVersion,
// or filtered by blockIDs), active text leases, and open comment thread count.
func (s *Service) GetSnapshot(ctx context.Context, wsID, pageID string, sinceVersion int64, blockIDs []string) (Snapshot, error) {
	if s.store == nil {
		return Snapshot{}, errors.New("store is not configured")
	}

	p, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return Snapshot{}, ErrNotFound
		}
		return Snapshot{}, err
	}
	if p.DeletedAt != nil {
		return Snapshot{}, ErrPageDeleted
	}

	var blocks []store.Block
	var deletedIDs []string

	switch {
	case len(blockIDs) > 0:
		blocks, err = s.store.GetBlocksByIDs(ctx, pageID, blockIDs)
		if err != nil {
			return Snapshot{}, err
		}

	case sinceVersion > 0 && sinceVersion <= int64(p.Version):
		if sinceVersion == int64(p.Version) {
			blocks = []store.Block{}
		} else {
			revs, rerr := s.store.ListRevisionsSince(ctx, pageID, sinceVersion)
			if rerr != nil {
				return Snapshot{}, rerr
			}
			touched := make(map[string]bool)
			var queryIDs []string
			for _, r := range revs {
				if !touched[r.BlockID] {
					touched[r.BlockID] = true
					queryIDs = append(queryIDs, r.BlockID)
				}
			}
			if len(queryIDs) > 0 {
				blocks, err = s.store.GetBlocksByIDs(ctx, pageID, queryIDs)
				if err != nil {
					return Snapshot{}, err
				}
				liveSet := make(map[string]bool, len(blocks))
				for _, b := range blocks {
					liveSet[b.ID] = true
				}
				for _, id := range queryIDs {
					if !liveSet[id] && !slices.Contains(deletedIDs, id) {
						deletedIDs = append(deletedIDs, id)
					}
				}
			}
		}

	default:
		blocks, err = s.store.ListLiveBlocksByPage(ctx, pageID)
		if err != nil {
			return Snapshot{}, err
		}
	}

	if blocks == nil {
		blocks = []store.Block{}
	}

	leases := s.leases.ListActive(ctx, pageID)
	if leases == nil {
		leases = []Lease{}
	}

	var openComments int
	if err := s.store.Reader().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM thread WHERE workspace_id = ? AND page_id = ? AND status = 'open' AND deleted_at IS NULL;`,
		wsID, pageID,
	).Scan(&openComments); err != nil {
		return Snapshot{}, err
	}

	return Snapshot{
		Page:             p,
		Blocks:           blocks,
		DeletedBlockIDs:  deletedIDs,
		Leases:           leases,
		OpenCommentCount: openComments,
		PageVersion:      int64(p.Version),
	}, nil
}
