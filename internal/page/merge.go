package page

import (
	"bytes"
	"context"
	"encoding/json"
	"slices"
	"sort"
	"strings"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/store"
)

const maxSpanLCSMatrix = 250_000

// reconstructBlockAtVersionTx walks backwards from curBlock through persisted
// block_revision rows until targetBlockVersion. It fails closed (returns false)
// if any revision step is missing, non-contiguous, or lacks a valid reverse delta.
func reconstructBlockAtVersionTx(
	ctx context.Context,
	st *store.Store,
	pageID string,
	curBlock store.Block,
	targetBlockVersion int64,
) (store.Block, bool) {
	if st == nil || targetBlockVersion <= 0 || targetBlockVersion > curBlock.Version {
		return store.Block{}, false
	}
	if targetBlockVersion == curBlock.Version {
		return curBlock, true
	}

	revs, err := st.ListRevisionsSince(ctx, pageID, 0)
	if err != nil {
		return store.Block{}, false
	}

	var blockRevs []store.BlockRevision
	for _, r := range revs {
		if r.BlockID == curBlock.ID && r.BlockVersion > targetBlockVersion && r.BlockVersion <= curBlock.Version {
			blockRevs = append(blockRevs, r)
		}
	}
	sort.Slice(blockRevs, func(i, j int) bool {
		return blockRevs[i].BlockVersion > blockRevs[j].BlockVersion
	})

	working := curBlock
	expectedVer := curBlock.Version
	for _, r := range blockRevs {
		if r.BlockVersion != expectedVer {
			return store.Block{}, false
		}
		if r.Before == nil || strings.TrimSpace(*r.Before) == "" {
			return store.Block{}, false
		}
		prev, ok := applyReverseBlockDelta(working, true, *r.Before, working.WorkspaceID, pageID, curBlock.ID)
		if !ok || prev.Version != expectedVer-1 {
			return store.Block{}, false
		}
		working = prev
		expectedVer--
		if expectedVer == targetBlockVersion {
			break
		}
	}

	if working.Version != targetBlockVersion {
		return store.Block{}, false
	}
	return working, true
}

// extractBlockTextSpans extracts the inline text []block.Span from a block's props.
func extractBlockTextSpans(blockType string, rawProps json.RawMessage) ([]block.Span, bool) {
	switch blockType {
	case block.TypeParagraph, block.TypeHeading, block.TypeCallout, block.TypeToggle, block.TypeBlockquote:
		var p struct {
			Text []block.Span `json:"text"`
		}
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, false
		}
		if p.Text == nil {
			return []block.Span{}, true
		}
		return p.Text, true
	case block.TypeTodo:
		var p block.TodoProps
		if err := json.Unmarshal(rawProps, &p); err != nil {
			return nil, false
		}
		if len(p.Items) > 0 {
			if p.Items[0].Text == nil {
				return []block.Span{}, true
			}
			return p.Items[0].Text, true
		}
		if p.Text == nil {
			return []block.Span{}, true
		}
		return p.Text, true
	default:
		return nil, false
	}
}

// MergeProps3Way performs an operational 3-way merge of a top-level props patch
// against baseJSON and curJSON. Every touched key in patch must either be untouched
// between base and cur, identical between cur and patch, or (for "text") cleanly
// mergeable via MergeSpans3Way. Otherwise conflictFields and false are returned.
func MergeProps3Way(baseJSON, curJSON string, patch map[string]any) (merged map[string]any, conflictFields []string, ok bool) {
	baseMap, err := decodePropsObject(baseJSON)
	if err != nil {
		return nil, nil, false
	}
	curMap, err := decodePropsObject(curJSON)
	if err != nil {
		return nil, nil, false
	}
	if patch == nil {
		return nil, nil, false
	}

	merged = make(map[string]any, len(curMap)+len(patch))
	for k, v := range curMap {
		merged[k] = v
	}

	for k, patchVal := range patch {
		if k == "row_versions" {
			continue
		}
		baseVal, inBase := baseMap[k]
		curVal, inCur := curMap[k]

		if k == "props_schema_version" && inCur && jsonAnyEqual(curVal, patchVal) {
			continue
		}

		sameBaseCur := (inBase == inCur) && (!inBase || jsonAnyEqual(baseVal, curVal))
		sameCurPatch := (patchVal == nil && !inCur) || (patchVal != nil && inCur && jsonAnyEqual(curVal, patchVal))

		if sameBaseCur || sameCurPatch {
			if patchVal == nil {
				delete(merged, k)
			} else {
				merged[k] = patchVal
			}
			continue
		}

		if k == "text" && patchVal != nil {
			baseSpans, okB := anyToSpans(baseVal, inBase)
			curSpans, okC := anyToSpans(curVal, inCur)
			mineSpans, okM := anyToSpans(patchVal, true)
			if okB && okC && okM {
				if mergedSpans, okS := MergeSpans3Way(baseSpans, curSpans, mineSpans); okS {
					merged["text"] = mergedSpans
					continue
				}
			}
		}

		conflictFields = append(conflictFields, k)
	}

	if len(conflictFields) > 0 {
		sort.Strings(conflictFields)
		return nil, conflictFields, false
	}
	return merged, nil, true
}

func decodePropsObject(raw string) (map[string]any, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return map[string]any{}, nil
	}
	var m map[string]any
	dec := json.NewDecoder(strings.NewReader(trimmed))
	dec.UseNumber()
	if err := dec.Decode(&m); err != nil {
		return nil, err
	}
	if m == nil {
		m = map[string]any{}
	}
	return m, nil
}

func jsonAnyEqual(a, b any) bool {
	ba, erra := json.Marshal(a)
	bb, errb := json.Marshal(b)
	if erra != nil || errb != nil {
		return false
	}
	return bytes.Equal(ba, bb)
}

func anyToSpans(v any, present bool) ([]block.Span, bool) {
	if !present || v == nil {
		return []block.Span{}, true
	}
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, false
	}
	var spans []block.Span
	if err := json.Unmarshal(raw, &spans); err != nil {
		return nil, false
	}
	return spans, true
}

type spanAtom struct {
	t      string
	r      rune
	marks  string
	color  string
	bg     string
	href   string
	entity *block.Span
}

type atomHunk struct {
	start      int
	end        int
	repl       []spanAtom
	fromTheirs bool
}

// MergeSpans3Way performs an operational 3-way merge of rich-text spans using
// minimal edit intervals over styled runes and atomic entities. It preserves
// formatting, links, mentions, and math in untouched portions and fails closed
// (returns nil, false) whenever edit ranges overlap or both sides insert at the
// exact same offset with different content.
func MergeSpans3Way(baseSpans, curSpans, mineSpans []block.Span) ([]block.Span, bool) {
	canonBase, err := block.CanonicalizeSpans(baseSpans)
	if err != nil {
		return nil, false
	}
	canonCur, err := block.CanonicalizeSpans(curSpans)
	if err != nil {
		return nil, false
	}
	canonMine, err := block.CanonicalizeSpans(mineSpans)
	if err != nil {
		return nil, false
	}

	baseAtoms := spansToAtoms(canonBase)
	curAtoms := spansToAtoms(canonCur)
	mineAtoms := spansToAtoms(canonMine)

	if atomsEqual(baseAtoms, mineAtoms) {
		return canonCur, true
	}
	if atomsEqual(baseAtoms, curAtoms) {
		return canonMine, true
	}
	if atomsEqual(curAtoms, mineAtoms) {
		return canonCur, true
	}

	tHunks := diffAtomHunks(baseAtoms, curAtoms, true)
	mHunks := diffAtomHunks(baseAtoms, mineAtoms, false)

	combined := make([]atomHunk, 0, len(tHunks)+len(mHunks))
	combined = append(combined, tHunks...)
	combined = append(combined, mHunks...)
	sort.Slice(combined, func(i, j int) bool {
		if combined[i].start != combined[j].start {
			return combined[i].start < combined[j].start
		}
		if combined[i].end != combined[j].end {
			return combined[i].end < combined[j].end
		}
		return combined[i].fromTheirs && !combined[j].fromTheirs
	})

	resolved := make([]atomHunk, 0, len(combined))
	for _, h := range combined {
		if len(resolved) == 0 {
			resolved = append(resolved, h)
			continue
		}
		prev := resolved[len(resolved)-1]
		if prev.start == h.start && prev.end == h.end && atomsEqual(prev.repl, h.repl) {
			continue
		}
		if prev.start == prev.end && h.start == h.end && prev.start == h.start {
			return nil, false
		}
		if prev.end > h.start {
			return nil, false
		}
		resolved = append(resolved, h)
	}

	mergedAtoms := make([]spanAtom, 0, len(baseAtoms)+16)
	cursor := 0
	for _, h := range resolved {
		if h.start > cursor {
			mergedAtoms = append(mergedAtoms, baseAtoms[cursor:h.start]...)
		}
		mergedAtoms = append(mergedAtoms, h.repl...)
		cursor = h.end
	}
	if cursor < len(baseAtoms) {
		mergedAtoms = append(mergedAtoms, baseAtoms[cursor:]...)
	}

	outSpans := atomsToSpans(mergedAtoms)
	canonOut, err := block.CanonicalizeSpans(outSpans)
	if err != nil {
		return nil, false
	}
	return canonOut, true
}

func spansToAtoms(spans []block.Span) []spanAtom {
	atoms := make([]spanAtom, 0, len(spans)*4)
	for i := range spans {
		s := spans[i]
		switch s.T {
		case block.SpanText, block.SpanCode, block.SpanLink:
			marks := strings.Join(s.M, ",")
			for _, r := range s.V {
				atoms = append(atoms, spanAtom{
					t:     s.T,
					r:     r,
					marks: marks,
					color: s.Color,
					bg:    s.BG,
					href:  s.Href,
				})
			}
		default:
			cp := s
			atoms = append(atoms, spanAtom{
				t:      s.T,
				entity: &cp,
			})
		}
	}
	return atoms
}

func atomsToSpans(atoms []spanAtom) []block.Span {
	if len(atoms) == 0 {
		return []block.Span{}
	}
	out := make([]block.Span, 0, len(atoms))
	var buf strings.Builder
	var active *spanAtom

	flush := func() {
		if active == nil {
			return
		}
		var marks []string
		if active.marks != "" {
			marks = strings.Split(active.marks, ",")
		}
		out = append(out, block.Span{
			T:     active.t,
			V:     buf.String(),
			M:     marks,
			Href:  active.href,
			Color: active.color,
			BG:    active.bg,
		})
		buf.Reset()
		active = nil
	}

	for i := range atoms {
		a := atoms[i]
		if a.entity != nil {
			flush()
			out = append(out, *a.entity)
			continue
		}
		if active != nil && active.t == a.t && active.marks == a.marks && active.color == a.color && active.bg == a.bg && active.href == a.href {
			buf.WriteRune(a.r)
			continue
		}
		flush()
		cp := a
		active = &cp
		buf.WriteRune(a.r)
	}
	flush()
	return out
}

func atomEqual(a, b spanAtom) bool {
	if a.entity != nil || b.entity != nil {
		if a.entity == nil || b.entity == nil {
			return false
		}
		return spansEqual(*a.entity, *b.entity)
	}
	return a.t == b.t && a.r == b.r && a.marks == b.marks && a.color == b.color && a.bg == b.bg && a.href == b.href
}

func spansEqual(a, b block.Span) bool {
	return a.T == b.T &&
		a.V == b.V &&
		slices.Equal(a.M, b.M) &&
		a.ID == b.ID &&
		a.Href == b.Href &&
		a.Color == b.Color &&
		a.BG == b.BG &&
		a.Kind == b.Kind
}

func atomsEqual(a, b []spanAtom) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !atomEqual(a[i], b[i]) {
			return false
		}
	}
	return true
}

func diffAtomHunks(base, target []spanAtom, fromTheirs bool) []atomHunk {
	prefix := 0
	for prefix < len(base) && prefix < len(target) && atomEqual(base[prefix], target[prefix]) {
		prefix++
	}
	suffix := 0
	for suffix < len(base)-prefix && suffix < len(target)-prefix && atomEqual(base[len(base)-1-suffix], target[len(target)-1-suffix]) {
		suffix++
	}

	bEnd := len(base) - suffix
	tEnd := len(target) - suffix
	if prefix == bEnd && prefix == tEnd {
		return nil
	}

	bMid := base[prefix:bEnd]
	tMid := target[prefix:tEnd]
	if len(bMid) == 0 || len(tMid) == 0 || len(bMid)*len(tMid) > maxSpanLCSMatrix {
		return []atomHunk{{
			start:      prefix,
			end:        bEnd,
			repl:       tMid,
			fromTheirs: fromTheirs,
		}}
	}

	m := len(bMid)
	n := len(tMid)
	dp := make([][]int, m+1)
	for i := range dp {
		dp[i] = make([]int, n+1)
	}
	for i := m - 1; i >= 0; i-- {
		for j := n - 1; j >= 0; j-- {
			if atomEqual(bMid[i], tMid[j]) {
				dp[i][j] = dp[i+1][j+1] + 1
			} else if dp[i+1][j] >= dp[i][j+1] {
				dp[i][j] = dp[i+1][j]
			} else {
				dp[i][j] = dp[i][j+1]
			}
		}
	}

	var hunks []atomHunk
	i, j := 0, 0
	inHunk := false
	hStart, tStart := 0, 0
	flushHunk := func(bStop, tStop int) {
		if !inHunk {
			return
		}
		hunks = append(hunks, atomHunk{
			start:      prefix + hStart,
			end:        prefix + bStop,
			repl:       tMid[tStart:tStop],
			fromTheirs: fromTheirs,
		})
		inHunk = false
	}

	for i < m && j < n {
		if atomEqual(bMid[i], tMid[j]) {
			flushHunk(i, j)
			i++
			j++
			continue
		}
		if !inHunk {
			inHunk = true
			hStart = i
			tStart = j
		}
		if dp[i+1][j] >= dp[i][j+1] {
			i++
		} else {
			j++
		}
	}
	if i < m || j < n {
		if !inHunk {
			inHunk = true
			hStart = i
			tStart = j
		}
		flushHunk(m, n)
	} else {
		flushHunk(i, j)
	}
	return hunks
}
