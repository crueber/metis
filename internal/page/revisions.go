package page

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"sort"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/block"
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

// PageMetaSnapshot holds the versioned metadata fields of a page.
type PageMetaSnapshot struct {
	Title string `json:"title"`
	Icon  string `json:"icon"`
	Cover string `json:"cover"`
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

func nonEmptyPtr(s string) *string {
	if s == "" {
		return nil
	}
	return &s
}

type timelineRevisionEvent struct {
	pageVersion int64
	actorID     string
	blockID     string
	createdAt   time.Time
}

// ListRevisionSessions returns the logical edit sessions for a page ordered
// newest-first by grouping both block_revision and page_meta_revision rows by
// actor and quiet interval, with Version set to each session's latest page_version.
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
	metaRevs, err := s.store.ListPageMetaRevisions(ctx, pageID)
	if err != nil {
		return nil, err
	}
	if len(revs) == 0 && len(metaRevs) == 0 {
		return []RevisionSession{}, nil
	}
	if gap <= 0 {
		gap = DefaultRevisionSessionGap
	}

	events := make([]timelineRevisionEvent, 0, len(revs)+len(metaRevs))
	for _, r := range revs {
		events = append(events, timelineRevisionEvent{
			pageVersion: r.PageVersion,
			actorID:     r.ActorID,
			blockID:     r.BlockID,
			createdAt:   r.CreatedAt,
		})
	}
	for _, mr := range metaRevs {
		events = append(events, timelineRevisionEvent{
			pageVersion: mr.PageVersion,
			actorID:     mr.ActorID,
			createdAt:   mr.CreatedAt,
		})
	}

	sort.SliceStable(events, func(i, j int) bool {
		if events[i].pageVersion != events[j].pageVersion {
			return events[i].pageVersion < events[j].pageVersion
		}
		if !events[i].createdAt.Equal(events[j].createdAt) {
			return events[i].createdAt.Before(events[j].createdAt)
		}
		return events[i].blockID < events[j].blockID
	})

	sessions := make([]RevisionSession, 0, len(events))
	var seenBlocks map[string]bool

	for _, ev := range events {
		n := len(sessions)
		sameSession := false
		if n > 0 {
			cur := &sessions[n-1]
			if cur.ActorID == ev.actorID {
				delta := ev.createdAt.Sub(cur.EndedAt)
				if delta >= 0 && delta <= gap {
					sameSession = true
				}
			}
		}

		if !sameSession {
			seenBlocks = map[string]bool{}
			s := RevisionSession{
				Version:          int(ev.pageVersion),
				ActorID:          ev.actorID,
				StartPageVersion: ev.pageVersion,
				EndPageVersion:   ev.pageVersion,
				StartedAt:        ev.createdAt,
				EndedAt:          ev.createdAt,
				OpCount:          1,
			}
			if ev.blockID != "" {
				seenBlocks[ev.blockID] = true
				s.BlockIDs = []string{ev.blockID}
			} else {
				s.BlockIDs = []string{}
			}
			sessions = append(sessions, s)
			continue
		}

		cur := &sessions[n-1]
		if ev.pageVersion > cur.EndPageVersion {
			cur.EndPageVersion = ev.pageVersion
			cur.Version = int(ev.pageVersion)
		}
		if ev.createdAt.After(cur.EndedAt) {
			cur.EndedAt = ev.createdAt
		}
		cur.OpCount++
		if ev.blockID != "" && !seenBlocks[ev.blockID] {
			seenBlocks[ev.blockID] = true
			cur.BlockIDs = append(cur.BlockIDs, ev.blockID)
		}
	}

	// Return newest-first.
	for i, j := 0, len(sessions)-1; i < j; i, j = i+1, j-1 {
		sessions[i], sessions[j] = sessions[j], sessions[i]
	}
	return sessions, nil
}

// ReconstructPageMetaAtVersion reconstructs the page's Title, Icon, and Cover at
// targetPageVersion by walking page_meta_revision rows backwards from current pg.
func (s *Service) ReconstructPageMetaAtVersion(ctx context.Context, wsID, pageID string, targetPageVersion int64) (PageMetaSnapshot, error) {
	if s.store == nil {
		return PageMetaSnapshot{}, errors.New("store is not configured")
	}
	p, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		if errors.Is(err, store.ErrNotFound) {
			return PageMetaSnapshot{}, ErrNotFound
		}
		return PageMetaSnapshot{}, err
	}
	if p.DeletedAt != nil {
		return PageMetaSnapshot{}, ErrPageDeleted
	}
	if targetPageVersion < 1 || targetPageVersion > int64(p.Version) {
		return PageMetaSnapshot{}, ErrNotFound
	}

	snap := PageMetaSnapshot{
		Title: p.Title,
		Icon:  derefStr(p.Icon),
		Cover: derefStr(p.Cover),
	}
	if targetPageVersion == int64(p.Version) {
		return snap, nil
	}

	revs, err := s.store.ListPageMetaRevisionsSince(ctx, pageID, targetPageVersion)
	if err != nil {
		return PageMetaSnapshot{}, err
	}
	for i := len(revs) - 1; i >= 0; i-- {
		r := revs[i]
		if r.BeforeTitle != nil || r.AfterTitle != nil {
			snap.Title = derefStr(r.BeforeTitle)
		}
		if r.BeforeIcon != nil || r.AfterIcon != nil {
			snap.Icon = derefStr(r.BeforeIcon)
		}
		if r.BeforeCover != nil || r.AfterCover != nil {
			snap.Cover = derefStr(r.BeforeCover)
		}
	}
	return snap, nil
}

func timePtrEqual(a, b *time.Time) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return a.Equal(*b)
}

func jsonRawValuesEqual(a, b json.RawMessage) bool {
	ta := bytes.TrimSpace(a)
	tb := bytes.TrimSpace(b)
	if bytes.Equal(ta, tb) {
		return true
	}
	var va, vb any
	if err := json.Unmarshal(ta, &va); err != nil {
		return false
	}
	if err := json.Unmarshal(tb, &vb); err != nil {
		return false
	}
	ca, err := json.Marshal(va)
	if err != nil {
		return false
	}
	cb, err := json.Marshal(vb)
	if err != nil {
		return false
	}
	return bytes.Equal(ca, cb)
}

func reversePropsPatch(prevProps, nextProps string) (map[string]json.RawMessage, []string, bool) {
	var prevMap, nextMap map[string]json.RawMessage
	if err := json.Unmarshal([]byte(prevProps), &prevMap); err != nil || prevMap == nil {
		return nil, nil, false
	}
	if err := json.Unmarshal([]byte(nextProps), &nextMap); err != nil || nextMap == nil {
		return nil, nil, false
	}
	patch := make(map[string]json.RawMessage)
	for k, pv := range prevMap {
		if nv, ok := nextMap[k]; !ok || !jsonRawValuesEqual(pv, nv) {
			patch[k] = pv
		}
	}
	var del []string
	for k := range nextMap {
		if _, ok := prevMap[k]; !ok {
			del = append(del, k)
		}
	}
	sort.Strings(del)
	if len(patch) == 0 && len(del) == 0 {
		return nil, nil, false
	}
	return patch, del, true
}

// reverseBlockDelta encodes a compact backwards differential JSON object ("_rd": 1)
// containing only mutable fields that changed from prev to next so applying it
// to next restores prev cleanly.
func reverseBlockDelta(prev, next store.Block) *string {
	delta := map[string]any{
		"_rd": 1,
	}
	if !ptrEqual(prev.ParentBlockID, next.ParentBlockID) {
		if prev.ParentBlockID == nil {
			delta["parent_block_id"] = nil
		} else {
			delta["parent_block_id"] = *prev.ParentBlockID
		}
	}
	if prev.Depth != next.Depth {
		delta["depth"] = prev.Depth
	}
	if prev.OrderKey != next.OrderKey {
		delta["order_key"] = prev.OrderKey
	}
	if prev.Type != next.Type {
		delta["type"] = prev.Type
	}
	hasPropsDelta := false
	if prev.Props != next.Props {
		hasPropsDelta = true
		usedPatch := false
		if prev.Type == next.Type {
			if patch, del, ok := reversePropsPatch(prev.Props, next.Props); ok {
				patchCand := make(map[string]any, 2)
				if len(patch) > 0 {
					patchCand["props_patch"] = patch
				}
				if len(del) > 0 {
					patchCand["props_del"] = del
				}
				patchRaw, perr := json.Marshal(patchCand)
				fullRaw, ferr := json.Marshal(map[string]string{"props": prev.Props})
				if perr == nil && ferr == nil && len(patchRaw) < len(fullRaw) {
					for k, v := range patchCand {
						delta[k] = v
					}
					usedPatch = true
				}
			}
		}
		if !usedPatch {
			delta["props"] = prev.Props
		}
		// Omit plain_text when props is included and block.Validate derives the exact same PlainText.
		if _, derivedPT, err := block.Validate(prev.Type, []byte(prev.Props)); err != nil || derivedPT != prev.PlainText {
			delta["plain_text"] = prev.PlainText
		}
	}
	if !hasPropsDelta && prev.PlainText != next.PlainText {
		delta["plain_text"] = prev.PlainText
	}
	if !timePtrEqual(prev.DeletedAt, next.DeletedAt) {
		if prev.DeletedAt == nil {
			delta["deleted_at"] = nil
		} else {
			delta["deleted_at"] = prev.DeletedAt.UTC()
		}
	}
	if prev.Version != next.Version {
		delta["version"] = prev.Version
	}
	raw, err := json.Marshal(delta)
	if err != nil {
		return nil
	}
	s := string(raw)
	return &s
}

// applyReverseBlockDelta reverts cur to its prior state using rawBefore,
// supporting both compact "_rd": 1 reverse deltas and legacy full store.Block JSON.
func applyReverseBlockDelta(cur store.Block, hasCur bool, rawBefore string, wsID, pageID, blockID string) (store.Block, bool) {
	trimmed := strings.TrimSpace(rawBefore)
	if trimmed == "" {
		return store.Block{}, false
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(trimmed), &m); err != nil {
		return store.Block{}, false
	}
	if _, isDelta := m["_rd"]; isDelta {
		if !hasCur {
			cur = store.Block{
				ID:          blockID,
				WorkspaceID: wsID,
				PageID:      pageID,
			}
		}
		if raw, ok := m["parent_block_id"]; ok {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				cur.ParentBlockID = nil
			} else {
				var pid string
				if err := json.Unmarshal(raw, &pid); err == nil {
					cur.ParentBlockID = &pid
				}
			}
		}
		if raw, ok := m["depth"]; ok {
			var d int
			if err := json.Unmarshal(raw, &d); err == nil {
				cur.Depth = d
			}
		}
		if raw, ok := m["order_key"]; ok {
			var okStr string
			if err := json.Unmarshal(raw, &okStr); err == nil {
				cur.OrderKey = okStr
			}
		}
		if raw, ok := m["type"]; ok {
			var typ string
			if err := json.Unmarshal(raw, &typ); err == nil {
				cur.Type = typ
			}
		}
		propsApplied := false
		propsPatched := false
		if raw, ok := m["props"]; ok {
			var props string
			if err := json.Unmarshal(raw, &props); err == nil {
				cur.Props = props
				propsApplied = true
			}
		} else {
			_, hasPatch := m["props_patch"]
			_, hasDel := m["props_del"]
			if hasPatch || hasDel {
				propsMap := make(map[string]json.RawMessage)
				if strings.TrimSpace(cur.Props) != "" {
					_ = json.Unmarshal([]byte(cur.Props), &propsMap)
					if propsMap == nil {
						propsMap = make(map[string]json.RawMessage)
					}
				}
				if rawDel, ok := m["props_del"]; ok {
					var delKeys []string
					if err := json.Unmarshal(rawDel, &delKeys); err == nil {
						for _, k := range delKeys {
							delete(propsMap, k)
						}
					}
				}
				if rawPatch, ok := m["props_patch"]; ok {
					var patchMap map[string]json.RawMessage
					if err := json.Unmarshal(rawPatch, &patchMap); err == nil {
						for k, v := range patchMap {
							propsMap[k] = v
						}
					}
				}
				if rawMerged, err := json.Marshal(propsMap); err == nil {
					cur.Props = string(rawMerged)
					propsApplied = true
					propsPatched = true
				}
			}
		}
		if propsApplied {
			if norm, pt, err := block.Validate(cur.Type, []byte(cur.Props)); err == nil {
				if propsPatched {
					cur.Props = string(norm)
				}
				if _, hasPT := m["plain_text"]; !hasPT {
					cur.PlainText = pt
				}
			}
		}
		if raw, ok := m["plain_text"]; ok {
			var pt string
			if err := json.Unmarshal(raw, &pt); err == nil {
				cur.PlainText = pt
			}
		}
		if raw, ok := m["deleted_at"]; ok {
			if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
				cur.DeletedAt = nil
			} else {
				var dt time.Time
				if err := json.Unmarshal(raw, &dt); err == nil {
					cur.DeletedAt = &dt
				}
			}
		}
		if raw, ok := m["version"]; ok {
			var ver int64
			if err := json.Unmarshal(raw, &ver); err == nil {
				cur.Version = ver
			}
		}
		return cur, true
	}

	var prev store.Block
	if err := json.Unmarshal([]byte(trimmed), &prev); err != nil {
		return store.Block{}, false
	}
	if prev.ID == "" {
		return store.Block{}, false
	}
	return prev, true
}

// ReconstructBlocksAtVersion reconstructs the live ordered block list of a page
// at targetPageVersion by walking backwards from current page blocks using
// compact block_revision reverse deltas (and legacy full-JSON before snapshots).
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

	curBlocks, err := s.store.ListAllPageBlocks(ctx, pageID)
	if err != nil {
		return nil, err
	}

	working := make(map[string]store.Block, len(curBlocks))
	for _, b := range curBlocks {
		working[b.ID] = b
	}

	if targetPageVersion < int64(p.Version) {
		revs, err := s.store.ListRevisionsSince(ctx, pageID, targetPageVersion)
		if err != nil {
			return nil, err
		}
		if len(curBlocks) == 0 && len(revs) == 0 {
			return []store.Block{}, nil
		}
		for i := len(revs) - 1; i >= 0; i-- {
			r := revs[i]
			if r.Before == nil || strings.TrimSpace(*r.Before) == "" {
				if r.Op == "insert" || r.Op == "split" {
					delete(working, r.BlockID)
				} else if r.Op == "restore" {
					if cur, ok := working[r.BlockID]; ok {
						dt := r.CreatedAt
						cur.DeletedAt = &dt
						working[r.BlockID] = cur
					}
				}
				continue
			}
			cur, hasCur := working[r.BlockID]
			if prev, ok := applyReverseBlockDelta(cur, hasCur, *r.Before, wsID, pageID, r.BlockID); ok {
				working[r.BlockID] = prev
			}
		}
	}

	live := make([]store.Block, 0, len(working))
	for _, b := range working {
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
	targetMeta, err := s.ReconstructPageMetaAtVersion(ctx, wsID, pageID, targetPageVersion)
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

	titleChanged := targetMeta.Title != pg.Title
	iconChanged := targetMeta.Icon != derefStr(pg.Icon)
	coverChanged := targetMeta.Cover != derefStr(pg.Cover)
	metaChanged := titleChanged || iconChanged || coverChanged

	targetMap := make(map[string]store.Block, len(targetBlocks))
	for _, b := range targetBlocks {
		targetMap[b.ID] = b
	}

	now := time.Now().UTC()
	if s.Now != nil {
		now = s.Now().UTC()
	}
	batchID := ids.New()
	newPageVersion := int64(pg.Version)

	err = s.store.WithTx(ctx, func(tx *sql.Tx) error {
		curBlocks, err := s.store.ListAllPageBlocksTx(ctx, tx, pageID)
		if err != nil {
			return err
		}
		curMap := make(map[string]store.Block, len(curBlocks))
		for _, b := range curBlocks {
			curMap[b.ID] = b
		}

		toDelete := make([]store.Block, 0)
		for _, cur := range curBlocks {
			if cur.DeletedAt != nil {
				continue
			}
			if _, keep := targetMap[cur.ID]; keep {
				continue
			}
			toDelete = append(toDelete, cur)
		}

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
		}

		if len(toDelete) == 0 && len(toUpdate) == 0 && metaChanged {
			return nil
		}

		newPageVersion, err = s.store.BumpPageVersionTx(ctx, tx, wsID, pageID, actorID, nil, now)
		if err != nil {
			return err
		}

		// Pass 1: Soft-delete live blocks that did not exist at targetPageVersion.
		for _, cur := range toDelete {
			next := cur
			next.Version = cur.Version + 1
			next.UpdatedBy = actorID
			next.UpdatedAt = now
			next.DeletedAt = &now

			if err := s.store.SoftDeleteBlockVersionedTx(ctx, tx, pageID, cur.ID, next.Version, actorID, now); err != nil {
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
				Before:       reverseBlockDelta(cur, next),
				After:        nil,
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
		for _, tb := range toUpdate {
			cur, exists := curMap[tb.ID]
			if exists && cur.DeletedAt == nil {
				if err := s.store.SetBlockScratchOrderKeyTx(ctx, tx, pageID, cur.ID); err != nil {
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

				if err := s.store.RestoreBlockStateTx(ctx, tx, next, actorID, now); err != nil {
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
					Before:       reverseBlockDelta(cur, next),
					After:        nil,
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
					After:        nil,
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

	if titleChanged {
		updatedPg, err := s.store.RenamePageByActor(ctx, wsID, pageID, targetMeta.Title, actorID, now, actorID)
		if err != nil {
			return 0, err
		}
		newPageVersion = int64(updatedPg.Version)
	}
	if iconChanged {
		updatedPg, err := s.store.UpdatePageIconByActor(ctx, wsID, pageID, nonEmptyPtr(targetMeta.Icon), actorID, now, actorID)
		if err != nil {
			return 0, err
		}
		newPageVersion = int64(updatedPg.Version)
	}
	if coverChanged {
		updatedPg, err := s.store.UpdatePageCoverByActor(ctx, wsID, pageID, nonEmptyPtr(targetMeta.Cover), actorID, now, actorID)
		if err != nil {
			return 0, err
		}
		newPageVersion = int64(updatedPg.Version)
	}
	return newPageVersion, nil
}
