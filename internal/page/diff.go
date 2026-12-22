package page

import (
	"context"
	"errors"
	"strings"
	"unicode"

	"git.packden.us/crueber/metis/internal/store"
)

const maxDiffTokens = 400

// MetaFieldDiff describes a single page metadata field change between two versions.
type MetaFieldDiff struct {
	Field   string `json:"field"`
	Before  string `json:"before"`
	After   string `json:"after"`
	Changed bool   `json:"changed"`
}

// WordDiffSegment represents a contiguous word/whitespace segment in a block diff.
type WordDiffSegment struct {
	Kind string `json:"kind"` // "eq", "add", "del"
	Text string `json:"text"`
}

// BlockDiffItem describes a block's state between two page versions.
type BlockDiffItem struct {
	ID         string            `json:"id"`
	Type       string            `json:"type"`
	Kind       string            `json:"kind"` // "unchanged", "added", "removed", "modified"
	Depth      int               `json:"depth"`
	BeforeText string            `json:"before_text,omitempty"`
	AfterText  string            `json:"after_text,omitempty"`
	Segments   []WordDiffSegment `json:"segments,omitempty"`
}

// DiffSummary aggregates counts of block and metadata changes in a PageVersionDiff.
type DiffSummary struct {
	Added       int `json:"added"`
	Removed     int `json:"removed"`
	Modified    int `json:"modified"`
	Unchanged   int `json:"unchanged"`
	MetaChanged int `json:"meta_changed"`
}

// PageVersionDiff is the structured visual diff between two page versions.
type PageVersionDiff struct {
	BaseVersion   int64           `json:"base_version"`
	TargetVersion int64           `json:"target_version"`
	MetaDiff      []MetaFieldDiff `json:"meta_diff"`
	Blocks        []BlockDiffItem `json:"blocks"`
	Summary       DiffSummary     `json:"summary"`
}

// DiffPageVersions computes a structured metadata and block-level word diff between
// baseVersion and targetVersion for a page.
func (s *Service) DiffPageVersions(ctx context.Context, wsID, pageID string, baseVersion, targetVersion int64) (PageVersionDiff, error) {
	if s.store == nil {
		return PageVersionDiff{}, errors.New("store is not configured")
	}
	baseMeta, err := s.ReconstructPageMetaAtVersion(ctx, wsID, pageID, baseVersion)
	if err != nil {
		return PageVersionDiff{}, err
	}
	targetMeta, err := s.ReconstructPageMetaAtVersion(ctx, wsID, pageID, targetVersion)
	if err != nil {
		return PageVersionDiff{}, err
	}
	baseBlocks, err := s.ReconstructBlocksAtVersion(ctx, wsID, pageID, baseVersion)
	if err != nil {
		return PageVersionDiff{}, err
	}
	targetBlocks, err := s.ReconstructBlocksAtVersion(ctx, wsID, pageID, targetVersion)
	if err != nil {
		return PageVersionDiff{}, err
	}

	metaDiff := []MetaFieldDiff{
		{Field: "title", Before: baseMeta.Title, After: targetMeta.Title, Changed: baseMeta.Title != targetMeta.Title},
		{Field: "icon", Before: baseMeta.Icon, After: targetMeta.Icon, Changed: baseMeta.Icon != targetMeta.Icon},
		{Field: "cover", Before: baseMeta.Cover, After: targetMeta.Cover, Changed: baseMeta.Cover != targetMeta.Cover},
	}

	var summary DiffSummary
	for _, mf := range metaDiff {
		if mf.Changed {
			summary.MetaChanged++
		}
	}

	baseByID := make(map[string]store.Block, len(baseBlocks))
	for _, b := range baseBlocks {
		baseByID[b.ID] = b
	}
	targetByID := make(map[string]store.Block, len(targetBlocks))
	for _, b := range targetBlocks {
		targetByID[b.ID] = b
	}

	items := make([]BlockDiffItem, 0, len(targetBlocks)+len(baseBlocks))
	emittedBase := make(map[string]bool, len(baseBlocks))
	bi := 0

	emitRemovedBefore := func() {
		for bi < len(baseBlocks) {
			bb := baseBlocks[bi]
			if _, inTarget := targetByID[bb.ID]; inTarget {
				break
			}
			bi++
			if emittedBase[bb.ID] {
				continue
			}
			emittedBase[bb.ID] = true
			var segs []WordDiffSegment
			if bb.PlainText != "" {
				segs = []WordDiffSegment{{Kind: "del", Text: bb.PlainText}}
			}
			items = append(items, BlockDiffItem{
				ID:         bb.ID,
				Type:       bb.Type,
				Kind:       "removed",
				Depth:      bb.Depth,
				BeforeText: bb.PlainText,
				Segments:   segs,
			})
			summary.Removed++
		}
	}

	for _, tb := range targetBlocks {
		emitRemovedBefore()
		bb, existed := baseByID[tb.ID]
		if !existed {
			var segs []WordDiffSegment
			if tb.PlainText != "" {
				segs = []WordDiffSegment{{Kind: "add", Text: tb.PlainText}}
			}
			items = append(items, BlockDiffItem{
				ID:        tb.ID,
				Type:      tb.Type,
				Kind:      "added",
				Depth:     tb.Depth,
				AfterText: tb.PlainText,
				Segments:  segs,
			})
			summary.Added++
			continue
		}

		emittedBase[tb.ID] = true
		if bi < len(baseBlocks) && baseBlocks[bi].ID == tb.ID {
			bi++
		}

		if bb.Type == tb.Type && bb.Depth == tb.Depth && bb.Props == tb.Props && bb.PlainText == tb.PlainText {
			items = append(items, BlockDiffItem{
				ID:         tb.ID,
				Type:       tb.Type,
				Kind:       "unchanged",
				Depth:      tb.Depth,
				BeforeText: bb.PlainText,
				AfterText:  tb.PlainText,
			})
			summary.Unchanged++
			continue
		}

		items = append(items, BlockDiffItem{
			ID:         tb.ID,
			Type:       tb.Type,
			Kind:       "modified",
			Depth:      tb.Depth,
			BeforeText: bb.PlainText,
			AfterText:  tb.PlainText,
			Segments:   diffWordTokens(bb.PlainText, tb.PlainText),
		})
		summary.Modified++
	}

	for bi < len(baseBlocks) {
		bb := baseBlocks[bi]
		bi++
		if _, inTarget := targetByID[bb.ID]; inTarget || emittedBase[bb.ID] {
			continue
		}
		emittedBase[bb.ID] = true
		var segs []WordDiffSegment
		if bb.PlainText != "" {
			segs = []WordDiffSegment{{Kind: "del", Text: bb.PlainText}}
		}
		items = append(items, BlockDiffItem{
			ID:         bb.ID,
			Type:       bb.Type,
			Kind:       "removed",
			Depth:      bb.Depth,
			BeforeText: bb.PlainText,
			Segments:   segs,
		})
		summary.Removed++
	}

	return PageVersionDiff{
		BaseVersion:   baseVersion,
		TargetVersion: targetVersion,
		MetaDiff:      metaDiff,
		Blocks:        items,
		Summary:       summary,
	}, nil
}

func diffWordTokens(before, after string) []WordDiffSegment {
	if before == after {
		if before == "" {
			return nil
		}
		return []WordDiffSegment{{Kind: "eq", Text: before}}
	}

	bt := tokenizeWordWhitespace(before)
	at := tokenizeWordWhitespace(after)
	if len(bt) > maxDiffTokens || len(at) > maxDiffTokens {
		var segs []WordDiffSegment
		if before != "" {
			segs = append(segs, WordDiffSegment{Kind: "del", Text: before})
		}
		if after != "" {
			segs = append(segs, WordDiffSegment{Kind: "add", Text: after})
		}
		return segs
	}

	m := len(bt)
	n := len(at)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if bt[i] == at[j] {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var segs []WordDiffSegment
	push := func(kind, text string) {
		if text == "" {
			return
		}
		if n := len(segs); n > 0 && segs[n-1].Kind == kind {
			segs[n-1].Text += text
			return
		}
		segs = append(segs, WordDiffSegment{Kind: kind, Text: text})
	}

	i, j := 0, 0
	for i < m && j < n {
		if bt[i] == at[j] {
			push("eq", bt[i])
			i++
			j++
		} else if dp[i+1][j] >= dp[i][j+1] {
			push("del", bt[i])
			i++
		} else {
			push("add", at[j])
			j++
		}
	}
	for i < m {
		push("del", bt[i])
		i++
	}
	for j < n {
		push("add", at[j])
		j++
	}
	return segs
}

func tokenizeWordWhitespace(s string) []string {
	if s == "" {
		return nil
	}
	var tokens []string
	var sb strings.Builder
	inSpace := false
	first := true
	for _, r := range s {
		sp := unicode.IsSpace(r)
		if first {
			inSpace = sp
			first = false
			sb.WriteRune(r)
			continue
		}
		if sp != inSpace {
			tokens = append(tokens, sb.String())
			sb.Reset()
			inSpace = sp
		}
		sb.WriteRune(r)
	}
	if sb.Len() > 0 {
		tokens = append(tokens, sb.String())
	}
	return tokens
}
