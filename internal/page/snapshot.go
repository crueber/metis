package page

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"slices"
	"time"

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
	HasMore          bool          `json:"has_more"`
	Total            int           `json:"total"`
}

// SnapshotBlockWire is the JSON wire representation of a block inside a Snapshot,
// serializing props as a JSON object rather than an escaped string.
type SnapshotBlockWire struct {
	ID            string          `json:"id"`
	WorkspaceID   string          `json:"workspace_id"`
	PageID        string          `json:"page_id"`
	ParentBlockID *string         `json:"parent_block_id,omitempty"`
	Depth         int             `json:"depth"`
	OrderKey      string          `json:"order_key"`
	Type          string          `json:"type"`
	Props         json.RawMessage `json:"props"`
	PlainText     string          `json:"plain_text,omitempty"`
	Version       int64           `json:"version"`
	CreatedBy     string          `json:"created_by,omitempty"`
	UpdatedBy     string          `json:"updated_by,omitempty"`
	CreatedAt     time.Time       `json:"created_at"`
	UpdatedAt     time.Time       `json:"updated_at"`
	DeletedAt     *time.Time      `json:"deleted_at,omitempty"`
}

type snapshotWire struct {
	Page             store.Page          `json:"page"`
	Blocks           []SnapshotBlockWire `json:"blocks"`
	DeletedBlockIDs  []string            `json:"deleted_block_ids,omitempty"`
	Leases           []Lease             `json:"leases"`
	OpenCommentCount int                 `json:"open_comment_count"`
	PageVersion      int64               `json:"page_version"`
	HasMore          bool                `json:"has_more"`
	Total            int                 `json:"total"`
}

func (s Snapshot) MarshalJSON() ([]byte, error) {
	w := snapshotWire{
		Page:             s.Page,
		Blocks:           make([]SnapshotBlockWire, 0, len(s.Blocks)),
		DeletedBlockIDs:  s.DeletedBlockIDs,
		Leases:           s.Leases,
		OpenCommentCount: s.OpenCommentCount,
		PageVersion:      s.PageVersion,
		HasMore:          s.HasMore,
		Total:            s.Total,
	}
	if w.Leases == nil {
		w.Leases = []Lease{}
	}
	for _, b := range s.Blocks {
		rawProps := bytes.TrimSpace([]byte(b.Props))
		if len(rawProps) == 0 || !json.Valid(rawProps) {
			rawProps = []byte("{}")
		}
		w.Blocks = append(w.Blocks, SnapshotBlockWire{
			ID:            b.ID,
			WorkspaceID:   b.WorkspaceID,
			PageID:        b.PageID,
			ParentBlockID: b.ParentBlockID,
			Depth:         b.Depth,
			OrderKey:      b.OrderKey,
			Type:          b.Type,
			Props:         json.RawMessage(rawProps),
			PlainText:     b.PlainText,
			Version:       b.Version,
			CreatedBy:     b.CreatedBy,
			UpdatedBy:     b.UpdatedBy,
			CreatedAt:     b.CreatedAt,
			UpdatedAt:     b.UpdatedAt,
			DeletedAt:     b.DeletedAt,
		})
	}
	return json.Marshal(w)
}

func (s *Snapshot) UnmarshalJSON(data []byte) error {
	var w snapshotWire
	if err := json.Unmarshal(data, &w); err != nil {
		return err
	}
	blocks := make([]store.Block, 0, len(w.Blocks))
	for _, wb := range w.Blocks {
		propsStr := "{}"
		if trimmed := bytes.TrimSpace(wb.Props); len(trimmed) > 0 {
			if trimmed[0] == '"' {
				var unquoted string
				if err := json.Unmarshal(trimmed, &unquoted); err == nil {
					propsStr = unquoted
				} else {
					propsStr = string(trimmed)
				}
			} else {
				propsStr = string(trimmed)
			}
		}
		blocks = append(blocks, store.Block{
			ID:            wb.ID,
			WorkspaceID:   wb.WorkspaceID,
			PageID:        wb.PageID,
			ParentBlockID: wb.ParentBlockID,
			Depth:         wb.Depth,
			OrderKey:      wb.OrderKey,
			Type:          wb.Type,
			Props:         propsStr,
			PlainText:     wb.PlainText,
			Version:       wb.Version,
			CreatedBy:     wb.CreatedBy,
			UpdatedBy:     wb.UpdatedBy,
			CreatedAt:     wb.CreatedAt,
			UpdatedAt:     wb.UpdatedAt,
			DeletedAt:     wb.DeletedAt,
		})
	}
	s.Page = w.Page
	s.Blocks = blocks
	s.DeletedBlockIDs = w.DeletedBlockIDs
	s.Leases = w.Leases
	s.OpenCommentCount = w.OpenCommentCount
	s.PageVersion = w.PageVersion
	s.HasMore = w.HasMore
	s.Total = w.Total
	return nil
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

	var totalLive int
	if err := s.store.Reader().QueryRowContext(ctx,
		`SELECT COUNT(*) FROM block WHERE page_id = ? AND deleted_at IS NULL;`,
		pageID,
	).Scan(&totalLive); err != nil {
		return Snapshot{}, err
	}

	return Snapshot{
		Page:             p,
		Blocks:           blocks,
		DeletedBlockIDs:  deletedIDs,
		Leases:           leases,
		OpenCommentCount: openComments,
		PageVersion:      int64(p.Version),
		HasMore:          false,
		Total:            totalLive,
	}, nil
}
