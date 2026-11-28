package page

import (
	"context"
	"errors"
	"time"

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
