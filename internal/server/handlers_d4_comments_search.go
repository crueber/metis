package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/search"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) makeCanViewFunc(ctx context.Context, ws store.Workspace, mem store.Membership, prefetched map[string]store.Page) func(pageID string) bool {
	cache := make(map[string]store.Page, len(prefetched))
	for id, p := range prefetched {
		cache[id] = p
	}
	return func(pageID string) bool {
		if pageID == "" {
			return false
		}
		p, ok := cache[pageID]
		if !ok {
			var err error
			p, err = s.deps.Store.GetPageByID(ctx, ws.ID, pageID)
			if err != nil {
				cache[pageID] = store.Page{DeletedAt: &time.Time{}}
				return false
			}
			cache[pageID] = p
		}
		if p.DeletedAt != nil {
			return false
		}
		return s.canViewPageACL(ctx, nil, nil, ws, mem, p)
	}
}

func (s *Server) resolveAccessibleThread(ctx context.Context, userID, threadID string) (store.Workspace, store.Membership, store.Thread, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Thread{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		th, err := s.deps.Store.GetThread(ctx, ws.ID, threadID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Thread{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Thread{}, store.Page{}, err
		}
		pg, err := s.deps.Store.GetPageByID(ctx, ws.ID, th.PageID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Thread{}, store.Page{}, err
		}
		return ws, mem, th, pg, nil
	}
	return store.Workspace{}, store.Membership{}, store.Thread{}, store.Page{}, comment.ErrNotFound
}

func (s *Server) resolveAccessibleComment(ctx context.Context, userID, commentID string) (store.Workspace, store.Membership, store.Comment, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Comment{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		cm, err := s.deps.Store.GetComment(ctx, ws.ID, commentID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Comment{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Comment{}, store.Page{}, err
		}
		pg, err := s.deps.Store.GetPageByID(ctx, ws.ID, cm.PageID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Comment{}, store.Page{}, err
		}
		return ws, mem, cm, pg, nil
	}
	return store.Workspace{}, store.Membership{}, store.Comment{}, store.Page{}, comment.ErrNotFound
}

func (s *Server) resolveSearchWorkspace(ctx context.Context, userID, requestedWSID, fallbackWSID string) (store.Workspace, store.Membership, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, err
	}
	if len(workspaces) == 0 {
		return store.Workspace{}, store.Membership{}, store.ErrNotFound
	}
	target := strings.TrimSpace(requestedWSID)
	if target == "" {
		target = strings.TrimSpace(fallbackWSID)
	}
	var matched store.Workspace
	found := false
	for _, ws := range workspaces {
		if ws.ID == target || ws.Slug == target {
			matched = ws
			found = true
			break
		}
	}
	if !found {
		if target != "" && target == requestedWSID {
			return store.Workspace{}, store.Membership{}, store.ErrNotFound
		}
		matched = workspaces[0]
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(ctx, matched.ID, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, err
	}
	return matched, mem, nil
}

func (s *Server) writeCommentError(w http.ResponseWriter, r *http.Request, err error, fallbackDetail string) {
	switch {
	case errors.Is(err, comment.ErrNotFound) || errors.Is(err, store.ErrNotFound):
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Resource not found.", false, nil)
	case errors.Is(err, comment.ErrForbidden):
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to perform this comment action.", false, nil)
	case errors.Is(err, comment.ErrEmptyComment):
		writeProblem(w, r, http.StatusUnprocessableEntity, "empty_comment", "Validation Failed", "Comment text cannot be empty.", false, []FieldError{{Field: "body", Code: "required"}})
	case errors.Is(err, comment.ErrInvalidComment):
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
	default:
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", fallbackDetail, true, nil)
	}
}

func parseCommentBody(rawBody json.RawMessage, spans []block.Span, rawText string) ([]block.Span, string) {
	if len(spans) > 0 {
		return spans, rawText
	}
	trimmed := strings.TrimSpace(string(rawBody))
	if trimmed != "" && trimmed != "null" {
		if strings.HasPrefix(trimmed, "[") {
			var parsed []block.Span
			if json.Unmarshal([]byte(trimmed), &parsed) == nil {
				return parsed, rawText
			}
		}
		var asStr string
		if json.Unmarshal([]byte(trimmed), &asStr) == nil {
			return nil, asStr
		}
	}
	return nil, rawText
}

func (s *Server) buildRecentPagesForShell(ctx context.Context, wctx workspaceContext, pageByID map[string]store.Page) []view.RecentPageItem {
	canView := s.makeCanViewFunc(ctx, wctx.ws, wctx.mem, pageByID)
	recent, err := s.searchSvc.RecentPages(ctx, wctx.principal.UserID, wctx.ws.ID, 6, canView)
	if err != nil {
		return nil
	}
	now := s.nowFn().UTC()
	out := make([]view.RecentPageItem, 0, len(recent))
	for _, rp := range recent {
		meta := "Opened " + formatRelativeTime(now, rp.UpdatedAt)
		if rp.LastOpenedAt != nil {
			meta = "Opened " + formatRelativeTime(now, *rp.LastOpenedAt)
		}
		out = append(out, view.RecentPageItem{
			ID:            rp.ID,
			Title:         fallbackTitle(rp.Title),
			Slug:          rp.Slug,
			Icon:          ptrString(rp.Icon),
			ContainerName: wctx.ws.Name,
			MetaLabel:     meta,
			Href:          fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, rp.ID),
		})
	}
	return out
}

func toViewCommentReactions(groups []comment.ReactionGroup) []view.CommentReactionView {
	if len(groups) == 0 {
		return nil
	}
	out := make([]view.CommentReactionView, 0, len(groups))
	for _, g := range groups {
		out = append(out, view.CommentReactionView{
			Emoji:   g.Emoji,
			Count:   g.Count,
			Reacted: g.Reacted,
		})
	}
	return out
}

func truncateCommentAnchorQuote(s string, maxRunes int) string {
	if maxRunes <= 1 || s == "" {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func (s *Server) buildPageDrawerData(ctx context.Context, wctx workspaceContext, pg store.Page, activeTab string, pageByID map[string]store.Page) view.DrawerData {
	if activeTab != "backlinks" {
		activeTab = "comments"
	}
	now := s.nowFn().UTC()
	canView := s.makeCanViewFunc(ctx, wctx.ws, wctx.mem, pageByID)

	res, err := s.commentSvc.ListThreadsForUser(ctx, wctx.ws.ID, pg.ID, "", comment.DefaultThreadLimit, wctx.principal.UserID)
	if err != nil {
		return view.DrawerData{
			PageID:        pg.ID,
			WorkspaceSlug: wctx.ws.Slug,
			ActiveTab:     activeTab,
			CanComment:    s.canCommentPageACL(ctx, nil, nil, wctx.ws, wctx.mem, pg),
			Error:         "Unable to load comments.",
		}
	}

	backlinks, blErr := s.commentSvc.ListBacklinks(ctx, wctx.ws.ID, pg.ID, canView)
	if blErr != nil {
		backlinks = nil
	}

	isAdmin := isWorkspaceAdmin(wctx.mem.Role)
	openCount := 0
	threadItems := make([]view.ThreadItem, 0, len(res.Threads))
	for _, th := range res.Threads {
		liveCount := 0
		commentItems := make([]view.CommentItem, 0, len(th.Comments))
		for _, cm := range th.Comments {
			if !cm.IsDeleted {
				liveCount++
			}
			authorName := cm.AuthorName
			if authorName == "" {
				authorName = "Member"
			}
			commentItems = append(commentItems, view.CommentItem{
				ID:             cm.ID,
				AuthorID:       cm.AuthorID,
				AuthorName:     authorName,
				AuthorInitials: initialsOf(authorName),
				AuthorColor:    view.AvatarClass(cm.AuthorColor),
				CreatedLabel:   formatRelativeTime(now, cm.CreatedAt),
				RichHTML:       block.RenderSpansHTML(cm.Spans),
				BodyText:       cm.BodyText,
				IsDeleted:      cm.IsDeleted,
				IsEdited:       cm.EditedAt != nil,
				CanEdit:        !cm.IsDeleted && (cm.AuthorID == wctx.principal.UserID || isAdmin),
				Reactions:      toViewCommentReactions(cm.Reactions),
			})
		}
		if th.Status == comment.StatusOpen {
			openCount += liveCount
		}
		blockID := ""
		if th.BlockID != nil {
			blockID = *th.BlockID
		}
		var anchorQuote string
		var anchorStart, anchorEnd int
		if th.AnchorData != nil {
			anchorQuote = th.AnchorData.Quote
			anchorStart = th.AnchorData.Start
			anchorEnd = th.AnchorData.End
		}
		anchorLabel := th.AnchorLabel
		if blockID == "" && anchorLabel == "" {
			anchorLabel = "Page comment"
		}
		threadItems = append(threadItems, view.ThreadItem{
			ID:           th.ID,
			BlockID:      blockID,
			AnchorLabel:  anchorLabel,
			AnchorQuote:  anchorQuote,
			AnchorStart:  anchorStart,
			AnchorEnd:    anchorEnd,
			Status:       th.Status,
			IsResolved:   th.Status == comment.StatusResolved,
			IsOrphaned:   th.Orphaned,
			CommentCount: liveCount,
			Comments:     commentItems,
		})
	}
	if res.HasMore && res.OpenCommentCount > openCount {
		openCount = res.OpenCommentCount
	}

	blItems := make([]view.BacklinkItem, 0, len(backlinks))
	for _, bl := range backlinks {
		href := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, bl.SourcePageID)
		if bl.BlockID != "" {
			href += "#b-" + bl.BlockID
		}
		blItems = append(blItems, view.BacklinkItem{
			SourcePageID: bl.SourcePageID,
			SourceTitle:  fallbackTitle(bl.SourceTitle),
			PathLabel:    wctx.ws.Name,
			Href:         href,
			SnippetParts: view.ParseMarkedSnippet(bl.Snippet),
		})
	}

	return view.DrawerData{
		PageID:        pg.ID,
		WorkspaceSlug: wctx.ws.Slug,
		ActiveTab:     activeTab,
		OpenCount:     openCount,
		BacklinkCount: len(blItems),
		CanComment:    s.canCommentPageACL(ctx, nil, nil, wctx.ws, wctx.mem, pg),
		Threads:       threadItems,
		Backlinks:     blItems,
		NextCursor:    res.NextCursor,
		HasMore:       res.HasMore,
	}
}

func (s *Server) buildPageDrawerFromBundle(ctx context.Context, wctx workspaceContext, pg store.Page, activeTab string, pageByID map[string]store.Page, bundle store.PageRenderBundle, canComment bool) view.DrawerData {
	if activeTab != "backlinks" {
		activeTab = "comments"
	}
	now := s.nowFn().UTC()
	canView := s.makeCanViewFunc(ctx, wctx.ws, wctx.mem, pageByID)

	liveBlockIDs := make(map[string]bool, len(bundle.Blocks))
	for _, b := range bundle.Blocks {
		liveBlockIDs[b.ID] = true
	}

	commentsByThread := make(map[string][]store.Comment, len(bundle.Threads))
	for _, cm := range bundle.Comments {
		commentsByThread[cm.ThreadID] = append(commentsByThread[cm.ThreadID], cm)
	}

	isAdmin := isWorkspaceAdmin(wctx.mem.Role)
	openCount := 0
	threadItems := make([]view.ThreadItem, 0, len(bundle.Threads))
	for _, th := range bundle.Threads {
		rawComments := commentsByThread[th.ID]
		liveCount := 0
		commentItems := make([]view.CommentItem, 0, len(rawComments))
		for _, cm := range rawComments {
			authorName := cm.AuthorName
			if authorName == "" {
				authorName = "Member"
			}
			var spans []block.Span
			if cm.DeletedAt == nil && strings.TrimSpace(cm.Body) != "" {
				_ = json.Unmarshal([]byte(cm.Body), &spans)
			}
			isDeleted := cm.DeletedAt != nil
			if !isDeleted {
				liveCount++
			}
			bodyText := cm.BodyText
			if isDeleted {
				bodyText = "Comment deleted"
				spans = nil
			}
			var rx []view.CommentReactionView
			if !isDeleted && len(bundle.CommentReactions) > 0 {
				rx = toViewCommentReactions(comment.AggregateReactions(bundle.CommentReactions[cm.ID], wctx.principal.UserID))
			}
			commentItems = append(commentItems, view.CommentItem{
				ID:             cm.ID,
				AuthorID:       cm.AuthorID,
				AuthorName:     authorName,
				AuthorInitials: initialsOf(authorName),
				AuthorColor:    view.AvatarClass(cm.AuthorColor),
				CreatedLabel:   formatRelativeTime(now, cm.CreatedAt),
				RichHTML:       block.RenderSpansHTML(spans),
				BodyText:       bodyText,
				IsDeleted:      isDeleted,
				IsEdited:       cm.EditedAt != nil,
				CanEdit:        !isDeleted && (cm.AuthorID == wctx.principal.UserID || isAdmin),
				Reactions:      rx,
			})
		}
		if th.Status == comment.StatusOpen {
			openCount += liveCount
		}
		blockID := ""
		orphaned := false
		if th.BlockID != nil && *th.BlockID != "" {
			blockID = *th.BlockID
			if !bundle.HasMore && !liveBlockIDs[blockID] {
				orphaned = true
			}
		}
		var anc comment.ThreadAnchor
		if trimmedAnc := strings.TrimSpace(th.Anchor); strings.HasPrefix(trimmedAnc, "{") {
			_ = json.Unmarshal([]byte(trimmedAnc), &anc)
			anc.Quote = strings.TrimSpace(anc.Quote)
		}
		anchorLabel := "Page comment"
		if blockID != "" {
			if orphaned {
				anchorLabel = "anchor removed"
			} else if anc.Quote != "" {
				anchorLabel = fmt.Sprintf("“%s”", truncateCommentAnchorQuote(anc.Quote, comment.MaxAnchorLabelQuoteRunes))
			} else {
				anchorLabel = "block " + blockID
			}
		}
		threadItems = append(threadItems, view.ThreadItem{
			ID:           th.ID,
			BlockID:      blockID,
			AnchorLabel:  anchorLabel,
			AnchorQuote:  anc.Quote,
			AnchorStart:  anc.Start,
			AnchorEnd:    anc.End,
			Status:       th.Status,
			IsResolved:   th.Status == comment.StatusResolved,
			IsOrphaned:   orphaned,
			CommentCount: liveCount,
			Comments:     commentItems,
		})
	}

	blItems := make([]view.BacklinkItem, 0, len(bundle.Backlinks))
	for _, bl := range bundle.Backlinks {
		if !canView(bl.SourcePageID) {
			continue
		}
		href := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, bl.SourcePageID)
		if bl.BlockID != "" {
			href += "#b-" + bl.BlockID
		}
		blItems = append(blItems, view.BacklinkItem{
			SourcePageID: bl.SourcePageID,
			SourceTitle:  fallbackTitle(bl.SourceTitle),
			PathLabel:    wctx.ws.Name,
			Href:         href,
			SnippetParts: view.ParseMarkedSnippet(bl.Snippet),
		})
	}

	return view.DrawerData{
		PageID:        pg.ID,
		WorkspaceSlug: wctx.ws.Slug,
		ActiveTab:     activeTab,
		OpenCount:     openCount,
		BacklinkCount: len(blItems),
		CanComment:    canComment,
		Threads:       threadItems,
		Backlinks:     blItems,
	}
}

func (s *Server) buildRecentPagesFromBundle(ctx context.Context, wctx workspaceContext, pageByID map[string]store.Page, states []store.RecentPageState) []view.RecentPageItem {
	now := s.nowFn().UTC()
	out := make([]view.RecentPageItem, 0, 6)
	for _, st := range states {
		if len(out) >= 6 {
			break
		}
		pg, ok := pageByID[st.PageID]
		if !ok && wctx.sidebarTruncated {
			if loaded, lerr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, st.PageID); lerr == nil {
				pg = loaded
				ok = true
			}
		}
		if !ok || pg.DeletedAt != nil || !s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, pg) {
			continue
		}
		out = append(out, view.RecentPageItem{
			ID:            pg.ID,
			Title:         fallbackTitle(pg.Title),
			Slug:          pg.Slug,
			Icon:          ptrString(pg.Icon),
			ContainerName: wctx.ws.Name,
			MetaLabel:     "Opened " + formatRelativeTime(now, st.LastOpenedAt),
			Href:          fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, pg.ID),
		})
	}
	return out
}

// H8: GET /w/{ws}/p/{pageID}/comments
func (s *Server) handleWorkspacePageComments(w http.ResponseWriter, r *http.Request) {
	s.handleWorkspacePageDrawerFragment(w, r, "comments", "drawer_comments")
}

// H9: GET /w/{ws}/p/{pageID}/backlinks
func (s *Server) handleWorkspacePageBacklinks(w http.ResponseWriter, r *http.Request) {
	s.handleWorkspacePageDrawerFragment(w, r, "backlinks", "drawer_backlinks")
}

func (s *Server) handleWorkspacePageDrawerFragment(w http.ResponseWriter, r *http.Request, activeTab, fragmentName string) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	pg, err := s.deps.Store.GetPageByID(r.Context(), wctx.ws.ID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, wctx.ws, wctx.mem, pg) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}

	_ = s.ensureSidebarWindow(r.Context(), &wctx, "")
	sidebarPages := wctx.sidebarPages
	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	drawer := s.buildPageDrawerData(r.Context(), wctx, pg, activeTab, pageByID)
	if wantsJSON(r) {
		writeJSON(w, http.StatusOK, drawer)
		return
	}
	if err := s.deps.View.RenderFragment(w, http.StatusOK, fragmentName, &drawer); err != nil {
		s.logger.Error("drawer fragment render error", "request_id", RequestIDFromContext(r.Context()), "error", err)
	}
}

// A9: GET /api/v1/pages/{pageID}/threads
func (s *Server) handleAPIPageThreadsList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load page.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	limit := comment.DefaultThreadLimit
	if rawLim := strings.TrimSpace(r.URL.Query().Get("limit")); rawLim != "" {
		if n, perr := strconv.Atoi(rawLim); perr == nil && n > 0 {
			limit = n
		}
	}
	cursor := strings.TrimSpace(r.URL.Query().Get("cursor"))
	res, err := s.commentSvc.ListThreadsForUser(r.Context(), ws.ID, pg.ID, cursor, limit, p.UserID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to list threads.")
		return
	}
	res.CurrentUserID = p.UserID
	res.IsAdmin = isWorkspaceAdmin(mem.Role)
	normalizeThreadListColors(&res)

	writeJSON(w, http.StatusOK, res)
}

func normalizeThreadColors(th *comment.ThreadView) {
	if th == nil {
		return
	}
	for i := range th.Comments {
		th.Comments[i].AuthorColor = view.AvatarClass(th.Comments[i].AuthorColor)
	}
}

func normalizeThreadListColors(res *comment.ThreadListResult) {
	if res == nil {
		return
	}
	for i := range res.Threads {
		normalizeThreadColors(&res.Threads[i])
	}
}

// A10: POST /api/v1/pages/{pageID}/threads
func (s *Server) handleAPIPageThreadCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load page.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Thread not found.", false, nil)
		return
	}
	if !s.canCommentPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageComment)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Commenting requires comment access or higher.", false, nil)
		return
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyComment, ws.ID+":"+p.UserID); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		BlockID    *string         `json:"block_id"`
		Anchor     json.RawMessage `json:"anchor"`
		Body       json.RawMessage `json:"body"`
		Spans      []block.Span    `json:"spans"`
		Text       string          `json:"text"`
		BodyText   string          `json:"body_text"`
		ClientOpID *string         `json:"client_op_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}

	rawText := body.Text
	if rawText == "" {
		rawText = body.BodyText
	}
	spans, parsedText := parseCommentBody(body.Body, body.Spans, rawText)
	anchorJSON := "{}"
	if trimmedAnchor := strings.TrimSpace(string(body.Anchor)); trimmedAnchor != "" && trimmedAnchor != "null" {
		var sStr string
		if json.Unmarshal(body.Anchor, &sStr) == nil {
			if strings.TrimSpace(sStr) != "" {
				anchorJSON = sStr
			}
		} else {
			anchorJSON = trimmedAnchor
		}
	}

	if body.BlockID != nil && strings.TrimSpace(*body.BlockID) != "" {
		bid := strings.TrimSpace(*body.BlockID)
		blk, berr := s.deps.Store.GetBlockByIDWorkspace(r.Context(), ws.ID, bid)
		if berr != nil || blk.PageID != pg.ID {
			writeProblem(w, r, http.StatusUnprocessableEntity, "invalid_anchor", "Validation Failed", "Anchor block does not exist on this page.", false, []FieldError{{Field: "block_id", Code: "not_found"}})
			return
		}
		body.BlockID = &bid
	}

	th, err := s.commentSvc.CreateThread(r.Context(), comment.CreateThreadInput{
		WorkspaceID: ws.ID,
		PageID:      pg.ID,
		BlockID:     body.BlockID,
		AnchorJSON:  anchorJSON,
		Spans:       spans,
		RawText:     parsedText,
		AuthorID:    p.UserID,
		ClientOpID:  body.ClientOpID,
	})
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to create thread.")
		return
	}

	normalizeThreadColors(&th)
	var firstComment *comment.CommentView
	if len(th.Comments) > 0 {
		firstComment = &th.Comments[0]
	}
	s.invalidatePageRender(pg.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "thread_create", "page", pg.ID, "allow", ws.ID, map[string]any{"thread_id": th.ID})
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
		s.publishCommentInboxInvs(r.Context(), ws.ID, pg.ID, "", p.UserID, pg.CreatedBy, spans, false)
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"thread":  th,
		"comment": firstComment,
	})
}

// A11: POST /api/v1/threads/{threadID}/comments
func (s *Server) handleAPIThreadCommentCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	threadID := strings.TrimSpace(r.PathValue("threadID"))
	ws, mem, th, pg, err := s.resolveAccessibleThread(r.Context(), p.UserID, threadID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load thread.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Thread not found.", false, nil)
		return
	}
	if !s.canCommentPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageComment)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Commenting requires comment access or higher.", false, nil)
		return
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyComment, ws.ID+":"+p.UserID); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Body       json.RawMessage `json:"body"`
		Spans      []block.Span    `json:"spans"`
		Text       string          `json:"text"`
		BodyText   string          `json:"body_text"`
		ClientOpID *string         `json:"client_op_id"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}

	rawText := body.Text
	if rawText == "" {
		rawText = body.BodyText
	}
	spans, parsedText := parseCommentBody(body.Body, body.Spans, rawText)
	cm, replayed, err := s.commentSvc.Reply(r.Context(), comment.ReplyInput{
		WorkspaceID: ws.ID,
		ThreadID:    th.ID,
		PageID:      pg.ID,
		AuthorID:    p.UserID,
		Spans:       spans,
		RawText:     parsedText,
		ClientOpID:  body.ClientOpID,
	})
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to post comment.")
		return
	}

	status := http.StatusCreated
	if replayed {
		w.Header().Set("Idempotent-Replayed", "true")
		status = http.StatusOK
	} else {
		s.invalidatePageRender(pg.ID)
		s.recordAudit(r.Context(), r, p.UserID, "user", "comment_create", "thread", th.ID, "allow", ws.ID, map[string]any{"comment_id": cm.ID})
		if s.hub != nil {
			s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
			s.publishCommentInboxInvs(r.Context(), ws.ID, pg.ID, th.ID, p.UserID, pg.CreatedBy, spans, true)
		}
	}
	cm.AuthorColor = view.AvatarClass(cm.AuthorColor)
	writeJSON(w, status, map[string]any{
		"comment":  cm,
		"replayed": replayed,
	})
}

// A12: PATCH /api/v1/threads/{threadID}
func (s *Server) handleAPIThreadPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	threadID := strings.TrimSpace(r.PathValue("threadID"))
	ws, mem, th, pg, err := s.resolveAccessibleThread(r.Context(), p.UserID, threadID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load thread.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Thread not found.", false, nil)
		return
	}
	if !s.canCommentPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageComment)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Resolving threads requires comment access or higher.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Status string `json:"status"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	updated, err := s.commentSvc.SetThreadStatus(r.Context(), ws.ID, th.ID, strings.TrimSpace(body.Status), p.UserID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to update thread status.")
		return
	}

	s.invalidatePageRender(pg.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "thread_status_update", "thread", th.ID, "allow", ws.ID, map[string]any{"status": updated.Status})
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
	}
	normalizeThreadColors(&updated)
	writeJSON(w, http.StatusOK, map[string]any{
		"thread": updated,
	})
}

// A13: PATCH /api/v1/comments/{commentID}
func (s *Server) handleAPICommentPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	commentID := strings.TrimSpace(r.PathValue("commentID"))
	ws, mem, cm, pg, err := s.resolveAccessibleComment(r.Context(), p.UserID, commentID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load comment.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Comment not found.", false, nil)
		return
	}
	if !s.canCommentPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to modify comments on this page.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Action   string          `json:"action"`
		Delete   bool            `json:"delete"`
		Body     json.RawMessage `json:"body"`
		Spans    []block.Span    `json:"spans"`
		Text     string          `json:"text"`
		BodyText string          `json:"body_text"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	isAdmin := isWorkspaceAdmin(mem.Role)
	if body.Delete || strings.EqualFold(strings.TrimSpace(body.Action), "delete") {
		if err := s.commentSvc.DeleteComment(r.Context(), ws.ID, cm.ID, p.UserID, isAdmin); err != nil {
			s.writeCommentError(w, r, err, "Unable to delete comment.")
			return
		}
		s.invalidatePageRender(pg.ID)
		s.recordAudit(r.Context(), r, p.UserID, "user", "comment_delete", "comment", cm.ID, "allow", ws.ID, nil)
		if s.hub != nil {
			s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
		}
		writeJSON(w, http.StatusOK, map[string]any{
			"comment": map[string]any{
				"id":         cm.ID,
				"is_deleted": true,
				"body_text":  "deleted",
			},
		})
		return
	}

	rawText := body.Text
	if rawText == "" {
		rawText = body.BodyText
	}
	spans, parsedText := parseCommentBody(body.Body, body.Spans, rawText)
	updated, err := s.commentSvc.EditComment(r.Context(), comment.EditCommentInput{
		WorkspaceID: ws.ID,
		CommentID:   cm.ID,
		ActorID:     p.UserID,
		IsAdmin:     isAdmin,
		Spans:       spans,
		RawText:     parsedText,
	})
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to edit comment.")
		return
	}

	s.invalidatePageRender(pg.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "comment_edit", "comment", cm.ID, "allow", ws.ID, nil)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
	}
	updated.AuthorColor = view.AvatarClass(updated.AuthorColor)
	writeJSON(w, http.StatusOK, map[string]any{
		"comment": updated,
	})
}

// GET /api/v1/pages/{pageID}/mentionables
func (s *Server) handleAPIPageMentionables(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load page.")
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	members, err := s.deps.Store.ListWorkspaceMembers(r.Context(), ws.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list workspace members.", true, nil)
		return
	}

	needle := strings.ToLower(strings.TrimSpace(r.URL.Query().Get("q")))
	type mentionableUser struct {
		ID       string `json:"id"`
		Name     string `json:"name"`
		Initials string `json:"initials"`
		Color    string `json:"color"`
	}
	users := make([]mentionableUser, 0, len(members))
	for _, m := range members {
		name := strings.TrimSpace(m.DisplayName)
		if name == "" {
			name = "Member"
		}
		if needle != "" && !strings.Contains(strings.ToLower(name), needle) {
			continue
		}
		users = append(users, mentionableUser{
			ID:       m.UserID,
			Name:     name,
			Initials: initialsOf(name),
			Color:    view.AvatarClass(m.AvatarColor),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"users": users,
	})
}

// POST /api/v1/comments/{commentID}/reactions
func (s *Server) handleAPICommentReactionAdd(w http.ResponseWriter, r *http.Request) {
	s.handleAPICommentReactionUpdate(w, r, true)
}

// DELETE /api/v1/comments/{commentID}/reactions
func (s *Server) handleAPICommentReactionRemove(w http.ResponseWriter, r *http.Request) {
	s.handleAPICommentReactionUpdate(w, r, false)
}

func (s *Server) handleAPICommentReactionUpdate(w http.ResponseWriter, r *http.Request, add bool) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	commentID := strings.TrimSpace(r.PathValue("commentID"))
	ws, mem, cm, pg, err := s.resolveAccessibleComment(r.Context(), p.UserID, commentID)
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to load comment.")
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Resource not found.", false, nil)
		return
	}
	if pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if !s.canCommentPageACL(r.Context(), w, r, ws, mem, pg) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageComment)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Reacting to comments requires comment access or higher.", false, nil)
		return
	}

	var emoji string
	if !add {
		emoji = strings.TrimSpace(r.URL.Query().Get("emoji"))
	}
	if emoji == "" && (add || r.ContentLength != 0) {
		raw, ok := s.readLimitedJSON(w, r)
		if !ok {
			return
		}
		if len(raw) > 0 {
			var body struct {
				Emoji string `json:"emoji"`
			}
			if err := json.Unmarshal(raw, &body); err != nil {
				writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
				return
			}
			emoji = strings.TrimSpace(body.Emoji)
		}
	}

	var reactions []comment.ReactionGroup
	if add {
		reactions, err = s.commentSvc.AddReaction(r.Context(), ws.ID, pg.ID, cm.ID, p.UserID, emoji)
	} else {
		reactions, err = s.commentSvc.RemoveReaction(r.Context(), ws.ID, pg.ID, cm.ID, p.UserID, emoji)
	}
	if err != nil {
		s.writeCommentError(w, r, err, "Unable to update reaction.")
		return
	}
	if reactions == nil {
		reactions = []comment.ReactionGroup{}
	}

	s.invalidatePageRender(pg.ID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+pg.ID, int64(pg.Version), []string{"comments"}, "")
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"comment_id": cm.ID,
		"reactions":  reactions,
	})
}

func (s *Server) publishCommentInboxInvs(ctx context.Context, wsID, pageID, threadID, actorID, pageCreatorID string, spans []block.Span, includeParticipants bool) {
	if s == nil || s.hub == nil || s.deps.Store == nil {
		return
	}
	sent := map[string]bool{actorID: true}
	canView := make(map[string]bool)
	checkView := func(uid string) bool {
		if uid == "" {
			return false
		}
		if v, ok := canView[uid]; ok {
			return v
		}
		v := s.canUserViewPage(ctx, wsID, pageID, uid)
		canView[uid] = v
		return v
	}
	ver := s.nowFn().UTC().UnixMilli()
	emit := func(uid string) {
		if uid == "" || sent[uid] {
			return
		}
		sent[uid] = true
		if !checkView(uid) {
			return
		}
		s.hub.PublishInv(wsID, "inbox:"+uid, ver, []string{"inbox"}, "")
	}
	for _, uid := range block.ExtractMentions(spans) {
		emit(uid)
	}
	emit(pageCreatorID)
	if includeParticipants && threadID != "" {
		if participants, err := s.deps.Store.ListThreadParticipantIDs(ctx, wsID, threadID); err == nil {
			for _, uid := range participants {
				emit(uid)
			}
		}
	}
	if watchers, err := s.deps.Store.ListPageWatchers(ctx, wsID, pageID); err == nil {
		var deniedWatchers []string
		for _, uid := range watchers {
			if uid == "" || uid == actorID {
				continue
			}
			if !checkView(uid) {
				deniedWatchers = append(deniedWatchers, uid)
				continue
			}
			emit(uid)
		}
		if len(deniedWatchers) > 0 {
			_ = s.deps.Store.DeletePageWatches(ctx, wsID, pageID, deniedWatchers)
		}
	}
}

func parseSinceParam(raw string) (int, *time.Time) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return 0, nil
	}
	if strings.HasSuffix(strings.ToLower(raw), "d") {
		if days, err := strconv.Atoi(strings.TrimSuffix(strings.ToLower(raw), "d")); err == nil && days > 0 {
			return days, nil
		}
	}
	if t, err := time.Parse(time.RFC3339, raw); err == nil {
		u := t.UTC()
		return 0, &u
	}
	return 0, nil
}

func buildSearchHitPath(wsName string, h store.SearchHit, pageByID map[string]store.Page) string {
	root := wsName
	if root == "" {
		root = "Workspace"
	}
	var ancestors []string
	visited := map[string]bool{h.PageID: true}
	curParent := h.ParentPageID
	for i := 0; i < 8 && curParent != nil && *curParent != ""; i++ {
		pid := *curParent
		if visited[pid] {
			break
		}
		visited[pid] = true
		p, ok := pageByID[pid]
		if !ok {
			break
		}
		ancestors = append(ancestors, fallbackTitle(p.Title))
		curParent = p.ParentPageID
	}
	if len(ancestors) == 0 {
		return root
	}
	parts := make([]string, 0, len(ancestors)+1)
	parts = append(parts, root)
	for i := len(ancestors) - 1; i >= 0; i-- {
		parts = append(parts, ancestors[i])
	}
	return strings.Join(parts, " / ")
}

func resolveAuthorFilterID(rawBy string, members []store.WorkspaceMember) string {
	rawBy = strings.TrimSpace(rawBy)
	if rawBy == "" {
		return ""
	}
	needle := strings.ToLower(rawBy)
	for _, m := range members {
		if m.UserID == rawBy || strings.EqualFold(m.Email, rawBy) || strings.EqualFold(m.DisplayName, rawBy) {
			return m.UserID
		}
	}
	for _, m := range members {
		if strings.Contains(strings.ToLower(m.DisplayName), needle) {
			return m.UserID
		}
	}
	return rawBy
}

// H11: GET /w/{ws}/search
func (s *Server) handleWorkspaceSearch(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	q := r.URL.Query()
	queryText := strings.TrimSpace(q.Get("q"))
	titleOnly := q.Get("title_only") == "1" || q.Get("title_only") == "true" || strings.EqualFold(strings.TrimSpace(q.Get("scope")), "title")
	authorRaw := strings.TrimSpace(q.Get("by"))
	typeFilter := strings.ToLower(strings.TrimSpace(q.Get("type")))
	sinceStr := strings.TrimSpace(q.Get("since"))
	sinceDays, sinceTime := parseSinceParam(sinceStr)
	offset := 0
	if rawOff := strings.TrimSpace(q.Get("offset")); rawOff != "" {
		if n, perr := strconv.Atoi(rawOff); perr == nil && n > 0 {
			offset = n
		}
	}

	_ = s.ensureSidebarWindow(ctx, &wctx, "")
	sidebarPages := wctx.sidebarPages
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	wsMembers, _ := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)
	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	canView := s.makeCanViewFunc(ctx, wctx.ws, wctx.mem, pageByID)
	recentItems := s.buildRecentPagesForShell(ctx, wctx, pageByID)

	authorID := resolveAuthorFilterID(authorRaw, wsMembers)
	authorItems := make([]view.MemberItem, 0, len(wsMembers))
	for _, m := range wsMembers {
		authorItems = append(authorItems, view.MemberItem{
			UserID:      m.UserID,
			DisplayName: m.DisplayName,
			Email:       m.Email,
		})
	}

	var results []view.SearchResultItem
	var tookMS int64
	var hasMore bool
	var searchErr string

	if queryText != "" {
		res, err := s.searchSvc.Search(ctx, search.Query{
			WorkspaceID: wctx.ws.ID,
			Q:           queryText,
			TitleOnly:   titleOnly,
			AuthorID:    authorID,
			Kind:        typeFilter,
			SinceDays:   sinceDays,
			Since:       sinceTime,
			Limit:       search.DefaultLimit,
			Offset:      offset,
		}, canView)
		if err != nil {
			searchErr = "Search failed. Please refine your query."
		} else {
			tookMS = res.TookMS
			hasMore = res.HasMore
			results = make([]view.SearchResultItem, 0, len(res.Hits))
			for _, h := range res.Hits {
				href := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, h.PageID)
				if h.BlockID != "" {
					href += "#b-" + h.BlockID
				}
				results = append(results, view.SearchResultItem{
					PageID:       h.PageID,
					BlockID:      h.BlockID,
					Title:        fallbackTitle(h.Title),
					PathLabel:    buildSearchHitPath(wctx.ws.Name, h, pageByID),
					Href:         href,
					SnippetParts: view.ParseMarkedSnippet(h.Snippet),
					UpdatedLabel: formatRelativeTime(s.nowFn().UTC(), h.UpdatedAt),
				})
			}
		}
	}

	buildSearchPageHref := func(nextOff int) string {
		vals := url.Values{}
		vals.Set("q", queryText)
		if titleOnly {
			vals.Set("title_only", "1")
		}
		if authorID != "" {
			vals.Set("by", authorID)
		}
		if typeFilter != "" {
			vals.Set("type", typeFilter)
		}
		if sinceStr != "" {
			vals.Set("since", sinceStr)
		}
		if nextOff > 0 {
			vals.Set("offset", strconv.Itoa(nextOff))
		}
		return fmt.Sprintf("/w/%s/search?%s", wctx.ws.Slug, vals.Encode())
	}
	var prevHref, nextHref string
	if offset > 0 {
		prevOff := offset - search.DefaultLimit
		if prevOff < 0 {
			prevOff = 0
		}
		prevHref = buildSearchPageHref(prevOff)
	}
	if hasMore {
		nextHref = buildSearchPageHref(offset + search.DefaultLimit)
	}

	recentResults := make([]view.SearchResultItem, 0, len(recentItems))
	for _, rp := range recentItems {
		recentResults = append(recentResults, view.SearchResultItem{
			PageID:    rp.ID,
			Title:     rp.Title,
			PathLabel: rp.ContainerName,
			Href:      rp.Href,
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Search", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "search", "Search", "", crumbs, nil, sidebarPages, favSummaries)
	shell.RecentPages = recentItems

	s.renderHTML(w, http.StatusOK, "search", view.SearchData{
		Shell:     shell,
		Query:     queryText,
		TitleOnly: titleOnly,
		Author:    authorID,
		Type:      typeFilter,
		Since:     sinceStr,
		Authors:   authorItems,
		Offset:    offset,
		HasMore:   hasMore,
		PrevHref:  prevHref,
		NextHref:  nextHref,
		Results:   results,
		Recent:    recentResults,
		TookMS:    tookMS,
		Error:     searchErr,
	})
}

// A21: GET /api/v1/search?q=&scope=&in=&by=&type=&since=&limit=&offset=
func (s *Server) handleAPISearch(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())

	rateKey := p.SessionID
	if rateKey == "" {
		rateKey = p.UserID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicySearch, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	q := r.URL.Query()
	ws, mem, err := s.resolveSearchWorkspace(r.Context(), p.UserID, q.Get("workspace_id"), p.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
		return
	}

	queryText := strings.TrimSpace(q.Get("q"))
	titleOnly := q.Get("title_only") == "1" || q.Get("title_only") == "true" || strings.EqualFold(strings.TrimSpace(q.Get("scope")), "title")
	limit := search.DefaultLimit
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		if n, perr := strconv.Atoi(rawLim); perr == nil && n > 0 {
			limit = n
		}
	}
	offset := 0
	if rawOff := strings.TrimSpace(q.Get("offset")); rawOff != "" {
		if n, perr := strconv.Atoi(rawOff); perr == nil && n > 0 {
			offset = n
		}
	}
	typeFilter := strings.ToLower(strings.TrimSpace(q.Get("type")))
	if typeFilter == "person" {
		s.servePersonSearch(w, r, ws.ID, queryText, limit)
		return
	}
	if typeFilter == "block" {
		typeFilter = "doc"
	}

	// Pre-populate bounded sidebar window to resolve paths and reduce lookups during ACL evaluation.
	sidebarWin, _ := s.deps.Store.ListSidebarWindow(r.Context(), ws.ID, p.UserID, "", store.DefaultSidebarWindowPerParent)
	sidebarPages := sidebarWin.Pages
	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	authorID := strings.TrimSpace(q.Get("by"))
	if authorID != "" {
		if wsMembers, merr := s.deps.Store.ListWorkspaceMembers(r.Context(), ws.ID); merr == nil {
			authorID = resolveAuthorFilterID(authorID, wsMembers)
		}
	}

	sinceDays, sinceTime := parseSinceParam(q.Get("since"))
	canView := s.makeCanViewFunc(r.Context(), ws, mem, pageByID)

	res, err := s.searchSvc.Search(r.Context(), search.Query{
		WorkspaceID: ws.ID,
		Q:           queryText,
		TitleOnly:   titleOnly,
		AuthorID:    authorID,
		Kind:        typeFilter,
		SinceDays:   sinceDays,
		Since:       sinceTime,
		Limit:       limit,
		Offset:      offset,
	}, canView)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Search query failed.", true, nil)
		return
	}

	type searchHitOut struct {
		PageID    string         `json:"page_id"`
		BlockID   string         `json:"block_id,omitempty"`
		Title     string         `json:"title"`
		Kind      string         `json:"kind,omitempty"`
		Path      string         `json:"path"`
		Snippet   string         `json:"snippet"`
		MatchKind string         `json:"match_kind"`
		Href      string         `json:"href"`
		Page      map[string]any `json:"page"`
		Block     map[string]any `json:"block,omitempty"`
	}

	out := make([]searchHitOut, 0, len(res.Hits))
	for _, h := range res.Hits {
		href := fmt.Sprintf("/w/%s/p/%s", ws.Slug, h.PageID)
		if h.BlockID != "" {
			href += "#b-" + h.BlockID
		}
		var blk map[string]any
		if h.BlockID != "" {
			blk = map[string]any{"id": h.BlockID}
		}
		out = append(out, searchHitOut{
			PageID:    h.PageID,
			BlockID:   h.BlockID,
			Title:     fallbackTitle(h.Title),
			Kind:      h.Kind,
			Path:      buildSearchHitPath(ws.Name, h, pageByID),
			Snippet:   h.Snippet,
			MatchKind: h.MatchKind,
			Href:      href,
			Page: map[string]any{
				"id":    h.PageID,
				"title": fallbackTitle(h.Title),
				"slug":  h.Slug,
				"kind":  h.Kind,
			},
			Block: blk,
		})
	}

	nextOffset := 0
	if res.HasMore {
		nextOffset = offset + len(out)
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results":     out,
		"has_more":    res.HasMore,
		"next_offset": nextOffset,
		"took_ms":     res.TookMS,
	})
}

func (s *Server) servePersonSearch(w http.ResponseWriter, r *http.Request, wsID, queryText string, limit int) {
	members, err := s.deps.Store.ListWorkspaceMembers(r.Context(), wsID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list workspace members.", true, nil)
		return
	}
	needle := strings.ToLower(strings.TrimSpace(queryText))
	type personHitOut struct {
		UserID      string `json:"user_id"`
		ID          string `json:"id"`
		Name        string `json:"name"`
		Title       string `json:"title"`
		AvatarColor string `json:"avatar_color"`
	}
	out := make([]personHitOut, 0, len(members))
	for _, m := range members {
		if needle != "" && !strings.Contains(strings.ToLower(m.DisplayName), needle) {
			continue
		}
		out = append(out, personHitOut{
			UserID:      m.UserID,
			ID:          m.UserID,
			Name:        m.DisplayName,
			Title:       m.DisplayName,
			AvatarColor: view.AvatarClass(m.AvatarColor),
		})
		if limit > 0 && len(out) >= limit {
			break
		}
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"results": out,
	})
}
