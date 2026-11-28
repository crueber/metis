package search

import (
	"context"
	"html"
	"strings"
	"time"
	"unicode"

	"git.packden.us/crueber/metis/internal/store"
)

const (
	DefaultLimit = 20
	MaxLimit     = 20
)

// Query represents workspace search parameters corresponding to Quick Find chips and /search filters.
type Query struct {
	WorkspaceID   string
	Q             string
	TitleOnly     bool
	TeamspaceSlug string // "in" filter
	AuthorID      string // "by" filter
	Kind          string // "type" filter: "", "page", "database"/"collection", "row"
	SinceDays     int    // e.g. 30 for "Last 30 Days"
	Since         *time.Time
	Limit         int
	Offset        int
}

// Service wraps FTS5 search with strict per-page ACL filtering, chip filters, and <mark> highlighting.
type Service struct {
	store *store.Store
	Now   func() time.Time
}

// NewService constructs a search Service backed by store.
func NewService(st *store.Store) *Service {
	return &Service{
		store: st,
		Now:   func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

// Search executes FTS5 search across page titles and block bodies, enforces canView(pageID)
// so unviewable/private pages never appear, ensures <mark> highlighting, and returns measured TookMS.
func (s *Service) Search(ctx context.Context, q Query, canView func(pageID string) bool) (store.SearchResult, error) {
	if canView == nil {
		return store.SearchResult{Hits: []store.SearchHit{}}, nil
	}

	limit := q.Limit
	if limit <= 0 || limit > MaxLimit {
		limit = DefaultLimit
	}
	offset := q.Offset
	if offset < 0 {
		offset = 0
	}

	since := q.Since
	if since == nil && q.SinceDays > 0 {
		t := s.nowUTC().Add(-time.Duration(q.SinceDays) * 24 * time.Hour)
		since = &t
	}

	// Over-fetch candidates so private/restricted hits cannot starve viewable results before ACL filtering.
	maxCand := (offset + limit + 1) * 10
	if maxCand < 200 {
		maxCand = 200
	}
	if maxCand > 500 {
		maxCand = 500
	}

	res, err := s.store.SearchWorkspaceFTS(ctx, store.SearchQuery{
		WorkspaceID:   q.WorkspaceID,
		Query:         q.Q,
		TitleOnly:     q.TitleOnly,
		TeamspaceSlug: q.TeamspaceSlug,
		AuthorID:      q.AuthorID,
		Kind:          q.Kind,
		Since:         since,
		Limit:         limit,
		MaxCandidates: maxCand,
	})
	if err != nil {
		return store.SearchResult{}, err
	}

	aclMemo := make(map[string]bool, len(res.Hits))
	filtered := make([]store.SearchHit, 0, limit+1)
	need := offset + limit + 1
	for _, h := range res.Hits {
		allowed, cached := aclMemo[h.PageID]
		if !cached {
			allowed = canView(h.PageID)
			aclMemo[h.PageID] = allowed
		}
		if !allowed {
			continue
		}
		if q.Q != "" {
			if h.Snippet != "" {
				plain := strings.ReplaceAll(strings.ReplaceAll(h.Snippet, "<mark>", ""), "</mark>", "")
				h.Snippet = HighlightQueryTerms(plain, q.Q)
			} else {
				h.Snippet = HighlightQueryTerms(h.Title, q.Q)
			}
		}
		filtered = append(filtered, h)
		if len(filtered) >= need {
			break
		}
	}
	hasMore := len(filtered) > offset+limit
	if offset >= len(filtered) {
		res.Hits = []store.SearchHit{}
		res.HasMore = false
		return res, nil
	}
	end := offset + limit
	if end > len(filtered) {
		end = len(filtered)
	}
	res.Hits = filtered[offset:end]
	res.HasMore = hasMore
	return res, nil
}

// RecentPages returns recently visited viewable pages for Quick Find's empty-query "Recent" group (FR-073).
func (s *Service) RecentPages(ctx context.Context, userID, wsID string, limit int, canView func(pageID string) bool) ([]store.PageSummary, error) {
	if canView == nil {
		return nil, nil
	}
	if limit <= 0 || limit > 20 {
		limit = 6
	}
	items, err := s.store.ListRecentPages(ctx, userID, wsID, limit*2)
	if err != nil {
		return nil, err
	}
	out := make([]store.PageSummary, 0, len(items))
	for _, it := range items {
		if !canView(it.ID) {
			continue
		}
		out = append(out, it)
		if len(out) >= limit {
			break
		}
	}
	return out, nil
}

// ReindexWorkspace rebuilds the FTS5 index for workspaceID.
func (s *Service) ReindexWorkspace(ctx context.Context, wsID string) error {
	return s.store.ReindexWorkspaceSearch(ctx, wsID)
}

// HighlightQueryTerms HTML-escapes text and wraps case-insensitive query term matches in <mark>...</mark>.
func HighlightQueryTerms(text, rawQuery string) string {
	terms := tokenizeTerms(rawQuery)
	if len(terms) == 0 || text == "" {
		return html.EscapeString(text)
	}

	lower := strings.ToLower(text)
	// Build a boolean mask of matched byte ranges (only matching ASCII-aligned or lowercase-equal runes).
	type span struct{ start, end int }
	var matches []span
	for _, term := range terms {
		lt := strings.ToLower(term)
		if lt == "" {
			continue
		}
		idx := 0
		for idx < len(lower) {
			pos := strings.Index(lower[idx:], lt)
			if pos < 0 {
				break
			}
			absStart := idx + pos
			absEnd := absStart + len(lt)
			if absEnd <= len(text) {
				matches = append(matches, span{start: absStart, end: absEnd})
			}
			idx = absEnd
		}
	}
	if len(matches) == 0 {
		return html.EscapeString(text)
	}

	// Merge overlapping spans.
	for i := 1; i < len(matches); i++ {
		for j := i; j > 0 && matches[j].start < matches[j-1].start; j-- {
			matches[j], matches[j-1] = matches[j-1], matches[j]
		}
	}
	merged := make([]span, 0, len(matches))
	for _, m := range matches {
		if len(merged) == 0 || m.start > merged[len(merged)-1].end {
			merged = append(merged, m)
		} else if m.end > merged[len(merged)-1].end {
			merged[len(merged)-1].end = m.end
		}
	}

	var sb strings.Builder
	cur := 0
	for _, m := range merged {
		if m.start > cur {
			sb.WriteString(html.EscapeString(text[cur:m.start]))
		}
		sb.WriteString("<mark>")
		sb.WriteString(html.EscapeString(text[m.start:m.end]))
		sb.WriteString("</mark>")
		cur = m.end
	}
	if cur < len(text) {
		sb.WriteString(html.EscapeString(text[cur:]))
	}
	return sb.String()
}

func tokenizeTerms(raw string) []string {
	parts := strings.FieldsFunc(raw, func(r rune) bool {
		return !unicode.IsLetter(r) && !unicode.IsDigit(r)
	})
	seen := make(map[string]bool, len(parts))
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if p == "" {
			continue
		}
		lp := strings.ToLower(p)
		if !seen[lp] {
			seen[lp] = true
			out = append(out, p)
		}
	}
	return out
}
