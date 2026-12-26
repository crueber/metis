package server

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"image"
	"net/http"
	"path"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/notify"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) buildInboxItemViews(ctx context.Context, wctx workspaceContext, items []notify.InboxItem, selectedID string, members []store.WorkspaceMember, loadExcerpt bool) ([]view.InboxItemView, *view.InboxItemView) {
	now := s.nowFn().UTC()
	memberByID := buildMemberMap(members)

	out := make([]view.InboxItemView, 0, len(items))
	var selected *view.InboxItemView

	for _, it := range items {
		n := it.Notification
		actorName := "System"
		actorColor := "av-l"
		if n.ActorID != nil && *n.ActorID != "" {
			if m, ok := memberByID[strings.ToLower(*n.ActorID)]; ok {
				actorName = m.DisplayName
				actorColor = view.AvatarClass(m.AvatarColor)
			}
		}

		pageID := ptrString(n.PageID)
		pageTitle := ""
		if pt, ok := it.Payload["page_title"].(string); ok && pt != "" {
			pageTitle = pt
		}
		blockID, _ := it.Payload["block_id"].(string)
		desiredRole, _ := it.Payload["desired_role"].(string)
		reqStatus, _ := it.Payload["status"].(string)
		if reqStatus == "" && n.AccessRequestID != nil {
			if ar, err := s.deps.Store.GetAccessRequest(ctx, wctx.ws.ID, *n.AccessRequestID); err == nil {
				reqStatus = ar.Status
				if desiredRole == "" {
					desiredRole = ar.DesiredRole
				}
			}
		}

		breadcrumb := wctx.ws.Name
		pageHref := ""
		canViewTarget := true
		unavailablePreview := ""
		if pageID != "" {
			targetHref := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, pageID)
			if blockID != "" {
				targetHref += "#b-" + blockID
			}
			pg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, pageID)
			canViewLive := false
			if perr == nil {
				livePg := pg
				livePg.DeletedAt = nil
				canViewLive = s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, livePg)
			}
			switch {
			case perr == nil && pg.DeletedAt == nil && canViewLive:
				canViewTarget = true
				if pageTitle == "" {
					pageTitle = fallbackTitle(pg.Title)
				}
				breadcrumb = wctx.ws.Name + " / " + pageTitle
				pageHref = targetHref
			case perr == nil && pg.DeletedAt != nil && canViewLive:
				canViewTarget = false
				pageTitle = "Deleted page"
				breadcrumb = wctx.ws.Name + " / Deleted page"
				unavailablePreview = "This page was moved to trash."
			case errors.Is(perr, store.ErrNotFound):
				canViewTarget = false
				pageTitle = "Deleted page"
				breadcrumb = wctx.ws.Name + " / Deleted page"
				unavailablePreview = "This page is no longer available."
			default:
				canViewTarget = false
				pageTitle = "Restricted page"
				breadcrumb = wctx.ws.Name + " / Restricted page"
				unavailablePreview = "Access to this page is restricted."
				if perr == nil && pg.DeletedAt == nil && !wctx.principal.IsStandalone {
					pageHref = targetHref
				}
			}
		}
		if pageTitle == "" {
			pageTitle = "Workspace Notification"
		}

		headline := actorName + " notified you"
		switch n.Type {
		case "mention":
			headline = actorName + " mentioned you on " + pageTitle
		case "reply", "comment":
			if kind, _ := it.Payload["kind"].(string); kind == "comment" {
				headline = actorName + " commented on " + pageTitle
			} else {
				headline = actorName + " replied on " + pageTitle
			}
		case "access_request":
			headline = actorName + " requested " + desiredRole + " access to " + pageTitle
		case "system":
			headline = "Access updated for " + pageTitle
		}
		snippet := ""
		if canViewTarget {
			snippet, _ = it.Payload["snippet"].(string)
			if snippet == "" {
				if msg, ok := it.Payload["message"].(string); ok {
					snippet = msg
				}
			}
		}

		isSel := selectedID != "" && n.ID == selectedID
		v := view.InboxItemView{
			ID:              n.ID,
			Type:            n.Type,
			Unread:          n.ReadAt == nil,
			IsMention:       n.IsMention,
			ActorName:       actorName,
			ActorInitials:   initialsOf(actorName),
			ActorColor:      actorColor,
			TimeLabel:       formatRelativeTime(now, n.CreatedAt),
			Headline:        headline,
			Snippet:         snippet,
			PageID:          pageID,
			PageTitle:       pageTitle,
			PageHref:        pageHref,
			Breadcrumb:      breadcrumb,
			BlockID:         blockID,
			AccessRequestID: ptrString(n.AccessRequestID),
			DesiredRole:     desiredRole,
			RequestStatus:   reqStatus,
			IsSelected:      isSel,
		}
		if isSel && loadExcerpt && pageID != "" {
			if !canViewTarget {
				v.BlockPreview = unavailablePreview
			} else if ex, exErr := s.notifySvc.LoadBlockExcerpt(ctx, wctx.ws.ID, pageID, blockID); exErr == nil {
				if ex.Orphaned {
					v.BlockPreview = "Original block is no longer available."
				} else if ex.PlainText != "" {
					v.BlockPreview = ex.PlainText
				} else {
					v.BlockPreview = ex.PageTitle
				}
			}
		}
		out = append(out, v)
		if isSel {
			cp := out[len(out)-1]
			selected = &cp
		}
	}
	return out, selected
}

// H6: GET /w/{ws}/inbox
func (s *Server) handleWorkspaceInbox(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	q := r.URL.Query()
	filter := strings.ToLower(strings.TrimSpace(q.Get("filter")))
	if filter == "" {
		filter = "all"
	}
	cursor := strings.TrimSpace(q.Get("cursor"))
	selectedID := strings.TrimSpace(q.Get("item"))

	pageRes, err := s.notifySvc.ListInbox(ctx, wctx.ws.ID, wctx.principal.UserID, filter, cursor, notify.DefaultInboxLimit)
	if err != nil {
		if errors.Is(err, notify.ErrInvalidFilter) || errors.Is(err, notify.ErrInvalidCursor) {
			filter = "all"
			pageRes, err = s.notifySvc.ListInbox(ctx, wctx.ws.ID, wctx.principal.UserID, "all", "", notify.DefaultInboxLimit)
		}
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load inbox.", true)
		return
	}

	_ = s.ensureSidebarWindow(ctx, &wctx, "")
	sidebarPages := wctx.sidebarPages
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	members, _ := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)

	explicitSelection := selectedID != ""
	if selectedID == "" && len(pageRes.Items) > 0 {
		selectedID = pageRes.Items[0].Notification.ID
	}
	items, selected := s.buildInboxItemViews(ctx, wctx, pageRes.Items, selectedID, members, true)
	if selected == nil && explicitSelection {
		if extra, nerr := s.notifySvc.GetNotification(ctx, wctx.ws.ID, wctx.principal.UserID, selectedID); nerr == nil {
			_, selected = s.buildInboxItemViews(ctx, wctx, []notify.InboxItem{extra}, selectedID, members, true)
		}
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Inbox", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "inbox", "Inbox", "", crumbs, nil, sidebarPages, favSummaries)
	shell.IncludeInboxScript = true
	shell.InboxUnreadCount = pageRes.UnreadCount

	s.renderScreenHTML(w, r, http.StatusOK, "inbox", view.InboxData{
		Shell:             shell,
		Filter:            filter,
		UnreadCount:       pageRes.UnreadCount,
		Items:             items,
		Selected:          selected,
		ExplicitSelection: explicitSelection && selected != nil,
		HasMore:           pageRes.HasMore,
		NextCursor:        pageRes.NextCursor,
	})
}

func (s *Server) resolveAPIWorkspace(ctx context.Context, userID, requestedWSID, fallbackWSID string) (store.Workspace, store.Membership, error) {
	return s.resolveSearchWorkspace(ctx, userID, requestedWSID, fallbackWSID)
}

// A22: GET /api/v1/notifications
func (s *Server) handleAPINotificationsList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	q := r.URL.Query()
	ws, mem, err := s.resolveAPIWorkspace(r.Context(), p.UserID, q.Get("workspace_id"), p.WorkspaceID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true, nil)
		return
	}

	limit := notify.DefaultInboxLimit
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		if n, perr := strconv.Atoi(rawLim); perr == nil && n > 0 {
			limit = n
		}
	}
	pageRes, err := s.notifySvc.ListInbox(r.Context(), ws.ID, p.UserID, q.Get("filter"), strings.TrimSpace(q.Get("cursor")), limit)
	if err != nil {
		if errors.Is(err, notify.ErrInvalidFilter) || errors.Is(err, notify.ErrInvalidCursor) {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list notifications.", true, nil)
		return
	}

	members, _ := s.deps.Store.ListWorkspaceMembers(r.Context(), ws.ID)
	wctx := workspaceContext{ws: ws, mem: mem, principal: p}
	selectedID := strings.TrimSpace(q.Get("item"))
	items, selected := s.buildInboxItemViews(r.Context(), wctx, pageRes.Items, selectedID, members, selectedID != "")
	if selected == nil && selectedID != "" {
		if extra, nerr := s.notifySvc.GetNotification(r.Context(), ws.ID, p.UserID, selectedID); nerr == nil {
			_, selected = s.buildInboxItemViews(r.Context(), wctx, []notify.InboxItem{extra}, selectedID, members, true)
		}
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"items":       items,
		"selected":    selected,
		"unread":      pageRes.UnreadCount,
		"has_more":    pageRes.HasMore,
		"next_cursor": pageRes.NextCursor,
	})
}

func requestOriginConn(r *http.Request) string {
	if c := strings.TrimSpace(r.Header.Get("X-Metis-Conn-Id")); c != "" {
		return c
	}
	return strings.TrimSpace(r.URL.Query().Get("conn_id"))
}

// A23: PATCH /api/v1/notifications/{notificationID}
func (s *Server) handleAPINotificationPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	notifID := strings.TrimSpace(r.PathValue("notificationID"))
	ws, _, err := s.resolveAPIWorkspace(r.Context(), p.UserID, r.URL.Query().Get("workspace_id"), p.WorkspaceID)
	if err != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Read bool `json:"read"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	updated, err := s.notifySvc.SetRead(r.Context(), ws.ID, p.UserID, notifID, body.Read)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Notification not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update notification.", true, nil)
		return
	}
	unread, _ := s.notifySvc.UnreadCount(r.Context(), ws.ID, p.UserID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "inbox:"+p.UserID, int64(unread), []string{"inbox"}, requestOriginConn(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"notification": updated,
		"unread":       unread,
	})
}

// A24: POST /api/v1/notifications/read-all
func (s *Server) handleAPINotificationsReadAll(w http.ResponseWriter, r *http.Request) {
	isJSON := strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json")
	if !isJSON {
		if !s.parseLimitedForm(w, r) {
			return
		}
	}
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	ws, _, err := s.resolveAPIWorkspace(r.Context(), p.UserID, r.URL.Query().Get("workspace_id"), p.WorkspaceID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false)
		return
	}

	filter := strings.TrimSpace(r.URL.Query().Get("filter"))
	if isJSON {
		raw, ok := s.readLimitedJSON(w, r)
		if !ok {
			return
		}
		if len(raw) > 0 {
			var body struct {
				Filter string `json:"filter"`
			}
			if json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.Filter) != "" {
				filter = strings.TrimSpace(body.Filter)
			}
		}
	} else if fv := strings.TrimSpace(r.FormValue("filter")); fv != "" {
		filter = fv
	}
	if filter == "" {
		filter = "all"
	}

	n, err := s.notifySvc.MarkAllReadFiltered(r.Context(), ws.ID, p.UserID, filter)
	if errors.Is(err, notify.ErrInvalidFilter) {
		s.writeErrorResponse(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to mark notifications read.", true)
		return
	}
	unread, _ := s.notifySvc.UnreadCount(r.Context(), ws.ID, p.UserID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "inbox:"+p.UserID, int64(unread), []string{"inbox"}, requestOriginConn(r))
	}
	if !isJSON && !wantsJSON(r) {
		// #nosec G710 -- target is a same-origin /w/{slug}/inbox path; filter is validated before redirect
		http.Redirect(w, r, fmt.Sprintf("/w/%s/inbox?filter=%s", ws.Slug, filter), http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"marked_read": n,
		"unread":      unread,
		"filter":      filter,
	})
}

// A25: POST /api/v1/access-requests/{requestID}/decide
func (s *Server) handleAPIAccessRequestDecide(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	reqID := strings.TrimSpace(r.PathValue("requestID"))

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspaces.", true, nil)
		return
	}
	var ws store.Workspace
	var mem store.Membership
	var ar store.AccessRequest
	found := false
	for _, cand := range workspaces {
		row, rerr := s.deps.Store.GetAccessRequest(r.Context(), cand.ID, reqID)
		if errors.Is(rerr, store.ErrNotFound) {
			continue
		}
		if rerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load access request.", true, nil)
			return
		}
		m, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), cand.ID, p.UserID)
		if merr != nil {
			continue
		}
		ws, mem, ar, found = cand, m, row, true
		break
	}
	if !found {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Access request not found.", false, nil)
		return
	}

	pg, err := s.deps.Store.GetPageByID(r.Context(), ws.ID, ar.PageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target page not found.", false, nil)
		return
	}

	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, pg, acl.CapShare)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Access request not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access holders or workspace admins can decide access requests.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Decision    string `json:"decision"`
		Approve     *bool  `json:"approve"`
		GrantedRole string `json:"granted_role"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	approve := false
	switch strings.ToLower(strings.TrimSpace(body.Decision)) {
	case "approve", "approved":
		approve = true
	case "decline", "declined":
		approve = false
	default:
		if body.Approve != nil {
			approve = *body.Approve
		} else {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "decision must be approve or decline.", false, nil)
			return
		}
	}

	role := strings.TrimSpace(body.GrantedRole)
	if approve && role == "" {
		role = ar.DesiredRole
	}
	if approve {
		okGrant, reason := acl.CanGrant(acl.GrantorInfo{
			IsWorkspaceMember: true,
			WorkspaceRole:     acl.Role(mem.Role),
			EffectivePageCaps: dec.Caps,
		}, acl.ScopePage, acl.Role(role))
		if !okGrant {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cannot grant requested role ("+reason+").", false, nil)
			return
		}
	}

	decided, err := s.notifySvc.DecideAccessRequest(r.Context(), ws.ID, ar.ID, p.UserID, approve, role)
	if err != nil {
		if errors.Is(err, notify.ErrInvalidDesiredRole) {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
			return
		}
		if errors.Is(err, store.ErrConflict) {
			writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", "Access request was already decided.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to decide access request.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "access_request_decide", "page", pg.ID, "allow", ws.ID, map[string]any{"request_id": ar.ID, "approve": approve, "role": role})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "inbox:"+ar.RequesterID, s.nowFn().UTC().UnixMilli(), []string{"inbox"}, "")
	}
	unread, _ := s.notifySvc.UnreadCount(r.Context(), ws.ID, p.UserID)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "inbox:"+p.UserID, int64(unread), []string{"inbox"}, requestOriginConn(r))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"access_request": decided,
		"grant": map[string]any{
			"role": role,
		},
		"unread": unread,
	})
}

// A31: POST /api/v1/files
func (s *Server) handleAPIFileUpload(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	if s.blobSvc == nil {
		writeProblem(w, r, http.StatusServiceUnavailable, "unavailable", "Service Unavailable", "Blob storage is not configured.", true, nil)
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	rateKey := p.SessionID
	if rateKey == "" {
		rateKey = p.UserID
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyUploads, rateKey); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	r.Body = http.MaxBytesReader(w, r.Body, blob.DefaultMaxFileBytes+256*1024)
	defer func() {
		if r.MultipartForm != nil {
			_ = r.MultipartForm.RemoveAll()
		}
	}()
	// #nosec G120 -- body is capped by the http.MaxBytesReader assignment immediately above
	if err := r.ParseMultipartForm(4 << 20); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", "Uploaded file exceeds 25 MiB limit.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid multipart upload.", false, nil)
		return
	}

	pageID := strings.TrimSpace(r.FormValue("page_id"))
	blockIDStr := strings.TrimSpace(r.FormValue("block_id"))
	if pageID == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "page_id is required.", false, []FieldError{{Field: "page_id", Code: "required"}})
		return
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve page.", true, nil)
		return
	}
	if !s.canEditPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Edit permission is required to upload files.", false, nil)
		return
	}

	fh, header, err := r.FormFile("file")
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "file field is required.", false, []FieldError{{Field: "file", Code: "required"}})
		return
	}
	defer fh.Close()

	declaredMIME := strings.TrimSpace(r.FormValue("mime"))
	if declaredMIME == "" {
		declaredMIME = header.Header.Get("Content-Type")
	}
	if strings.EqualFold(strings.TrimSpace(declaredMIME), "application/octet-stream") {
		declaredMIME = ""
	}

	var blockID *string
	if blockIDStr != "" {
		blockID = &blockIDStr
	}

	rec, err := s.blobSvc.Upload(r.Context(), blob.UploadInput{
		WorkspaceID:  ws.ID,
		PageID:       &pg.ID,
		BlockID:      blockID,
		UploaderID:   p.UserID,
		Filename:     header.Filename,
		DeclaredMIME: declaredMIME,
		Body:         fh,
	})
	if err != nil {
		status := blob.HTTPErrorStatus(err)
		if status == http.StatusInternalServerError {
			writeProblem(w, r, status, "internal", "Internal Server Error", "Unable to store uploaded file.", true, nil)
			return
		}
		writeProblem(w, r, status, "upload_rejected", "Upload Rejected", err.Error(), false, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "file_upload", "file", rec.ID, "allow", ws.ID, map[string]any{"page_id": pg.ID, "mime": rec.MIME, "size": rec.SizeBytes})
	writeJSON(w, http.StatusCreated, map[string]any{
		"file": map[string]any{
			"id":         rec.ID,
			"name":       rec.Name,
			"mime":       rec.MIME,
			"size_bytes": rec.SizeBytes,
			"width":      rec.Width,
			"height":     rec.Height,
			"url":        "/f/" + rec.ID,
		},
	})
}

// A32: GET /api/v1/files/{fileID} and GET /f/{fileID}
func (s *Server) handleAPIFileServe(w http.ResponseWriter, r *http.Request) {
	if s.blobSvc == nil {
		s.writeErrorResponse(w, r, http.StatusServiceUnavailable, "unavailable", "Service Unavailable", "Blob storage is not configured.", true)
		return
	}
	fileID := strings.TrimSpace(r.PathValue("fileID"))
	if fileID == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File not found.", false)
		return
	}

	// BE-22 / RUN-04: Signed short-lived share/public media token on /f/{fileID}?st=...
	if stTok := strings.TrimSpace(r.URL.Query().Get("st")); stTok != "" && strings.HasPrefix(r.URL.Path, "/f/") {
		claims, ok := s.verifyShareMediaToken(stTok, s.nowFn().UTC())
		if !ok || claims.FileID != fileID {
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Invalid or expired media token.", false)
			return
		}
		sl, slErr := s.deps.Store.GetShareLinkByID(r.Context(), claims.WorkspaceID, claims.ShareLinkID)
		if slErr != nil {
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Share link unavailable.", false)
			return
		}
		pg, pgErr := s.deps.Store.GetPageByID(r.Context(), claims.WorkspaceID, claims.PageID)
		if pgErr != nil || pg.DeletedAt != nil {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
			return
		}
		if sl.PageID == nil || *sl.PageID == "" {
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Share access revoked or expired.", false)
			return
		}
		if claims.PageID == *sl.PageID {
			if !s.evalShareLinkDecision(r.Context(), sl, pg).Allowed {
				s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Share access revoked or expired.", false)
				return
			}
		} else {
			if sl.Kind != "publish" || !sl.IncludeSubpages || !s.isPageInPublishedSubtree(r.Context(), sl, claims.PageID) {
				s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Share access revoked or expired.", false)
				return
			}
		}
		rec, ferr := s.deps.Store.GetFileByID(r.Context(), claims.WorkspaceID, fileID)
		if ferr != nil || rec.DeletedAt != nil || rec.Status != "ready" {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File not found.", false)
			return
		}
		if rec.PageID == nil || *rec.PageID != claims.PageID {
			if !s.pageLiveBlocksReferenceFile(r.Context(), claims.PageID, fileID) {
				s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "File does not belong to shared page.", false)
				return
			}
		}
		s.serveFileVariant(w, r, claims.WorkspaceID, rec.ID, false)
		return
	}

	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.effectiveBaseURL(r)+`/.well-known/oauth-protected-resource"`)
		writeProblem(w, r, http.StatusUnauthorized, "unauthorized", "Unauthorized", "Authentication required to access this file.", false, nil)
		return
	}

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve file.", true)
		return
	}

	var matchedWS store.Workspace
	var rec store.FileRecord
	found := false
	for _, ws := range workspaces {
		cand, ferr := s.deps.Store.GetFileByID(r.Context(), ws.ID, fileID)
		if errors.Is(ferr, store.ErrNotFound) {
			continue
		}
		if ferr != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load file.", true)
			return
		}
		matchedWS, rec, found = ws, cand, true
		break
	}
	if !found || rec.DeletedAt != nil || rec.Status != "ready" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File not found.", false)
		return
	}

	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), matchedWS.ID, p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File not found.", false)
		return
	}
	if rec.PageID != nil && *rec.PageID != "" {
		pg, perr := s.deps.Store.GetPageByID(r.Context(), matchedWS.ID, *rec.PageID)
		if errors.Is(perr, store.ErrNotFound) || pg.DeletedAt != nil {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File page not found.", false)
			return
		}
		if perr != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify file permissions.", true)
			return
		}
		if !s.canViewPageACL(r.Context(), w, r, matchedWS, mem, pg) {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File not found.", false)
			return
		}
	}

	s.serveFileVariant(w, r, matchedWS.ID, rec.ID, true)
}

func (s *Server) serveFileVariant(w http.ResponseWriter, r *http.Request, workspaceID, fileID string, allowInlinePDF bool) {
	size := strings.TrimSpace(r.URL.Query().Get("size"))
	accelHeader := strings.TrimSpace(s.deps.Config.BlobAccelHeader)
	accelPrefix := strings.TrimSpace(s.deps.Config.BlobAccelPrefix)

	if accelHeader != "" && accelPrefix != "" && s.blobSvc.Store() != nil {
		if s3b, ok := s.blobSvc.Store().Backend().(*blob.S3Backend); ok {
			s.serveS3AccelVariant(w, r, s3b, workspaceID, fileID, size, allowInlinePDF, accelHeader, accelPrefix)
			return
		}
	}

	rec, rc, modTime, servedMIME, etag, err := s.blobSvc.OpenVariant(r.Context(), workspaceID, fileID, size)
	if err != nil {
		s.writeErrorResponse(w, r, blob.HTTPErrorStatus(err), "not_found", "Not Found", "File blob unavailable.", false)
		return
	}
	defer rc.Close()

	blob.ServingHeaders(w, servedMIME, rec.Name, etag)
	applyInlinePDFHeaders(w, r, servedMIME, allowInlinePDF)

	if accelHeader != "" && accelPrefix != "" {
		if !modTime.IsZero() {
			w.Header().Set("Last-Modified", modTime.UTC().Format(http.TimeFormat))
		}
		if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
			etagMatchesIfNoneMatch(r.Header.Get("If-None-Match"), w.Header().Get("ETag")) {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		objectKey := rec.StorageKey
		if normSize, _, isVariant := blob.NormalizeVariantSize(size); isVariant && etag == blob.VariantETag(rec.SHA256, normSize) {
			objectKey = blob.VariantStorageKey(normSize, rec.SHA256)
		}
		if objectKey == "" {
			objectKey = blob.StorageKey(rec.SHA256)
		}
		cleanKey, ok := cleanAccelObjectKey(objectKey)
		if !ok {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Invalid blob storage key.", true)
			return
		}
		accelTarget := strings.TrimRight(accelPrefix, "/") + "/" + cleanKey
		if strings.ContainsAny(accelTarget, "\r\n\x00") {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Invalid blob accel target.", true)
			return
		}
		w.Header().Set(accelHeader, accelTarget)
		w.WriteHeader(http.StatusOK)
		return
	}

	http.ServeContent(w, r, rec.Name, modTime, rc)
}

func (s *Server) serveS3AccelVariant(w http.ResponseWriter, r *http.Request, s3b *blob.S3Backend, workspaceID, fileID, size string, allowInlinePDF bool, accelHeader, accelPrefix string) {
	ctx := r.Context()
	rec, err := s.deps.Store.GetFileByID(ctx, workspaceID, fileID)
	if err != nil || rec.Status != "ready" || rec.DeletedAt != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "File blob unavailable.", false)
		return
	}

	origKey := rec.StorageKey
	if origKey == "" {
		origKey = blob.StorageKey(rec.SHA256)
	}

	var (
		objectKey  string
		servedMIME string
		etag       string
		objInfo    blob.ObjectInfo
	)

	normSize, maxEdge, isVariant := blob.NormalizeVariantSize(size)
	variantKey := ""
	if isVariant && blob.IsResizableImageMIME(rec.MIME) {
		variantKey = blob.VariantStorageKey(normSize, rec.SHA256)
	}

	if variantKey == "" {
		info, serr := s3b.Stat(ctx, origKey)
		if serr != nil {
			s.writeErrorResponse(w, r, blob.HTTPErrorStatus(serr), "not_found", "Not Found", "File blob unavailable.", false)
			return
		}
		objectKey = origKey
		servedMIME = rec.MIME
		etag = blob.VariantETag(rec.SHA256, "")
		objInfo = info
	} else {
		info, ct, serr := s3b.StatWithContentType(ctx, variantKey)
		if serr == nil {
			objectKey = variantKey
			servedMIME = rec.MIME
			if blob.IsResizableImageMIME(ct) {
				servedMIME = ct
			}
			etag = blob.VariantETag(rec.SHA256, normSize)
			objInfo = info
		} else if !errors.Is(serr, blob.ErrBlobNotFound) {
			s.writeErrorResponse(w, r, blob.HTTPErrorStatus(serr), "not_found", "Not Found", "File blob unavailable.", false)
			return
		} else if rec.Width != nil && rec.Height != nil && *rec.Width > 0 && *rec.Height > 0 && *rec.Width <= maxEdge && *rec.Height <= maxEdge {
			info, oserr := s3b.Stat(ctx, origKey)
			if oserr != nil {
				s.writeErrorResponse(w, r, blob.HTTPErrorStatus(oserr), "not_found", "Not Found", "File blob unavailable.", false)
				return
			}
			objectKey = origKey
			servedMIME = rec.MIME
			etag = blob.VariantETag(rec.SHA256, "")
			objInfo = info
		} else {
			origRC, origInfo, oerr := s.blobSvc.Store().OpenStream(ctx, rec.SHA256)
			if oerr != nil {
				s.writeErrorResponse(w, r, blob.HTTPErrorStatus(oerr), "not_found", "Not Found", "File blob unavailable.", false)
				return
			}
			variantBytes, variantMIME, genErr := blob.GenerateImageVariant(origRC, rec.MIME, maxEdge)
			_ = origRC.Close()
			if genErr != nil {
				if errors.Is(genErr, blob.ErrVariantNotNeeded) || errors.Is(genErr, image.ErrFormat) || errors.Is(genErr, blob.ErrUnsupportedMediaType) {
					objectKey = origKey
					servedMIME = rec.MIME
					etag = blob.VariantETag(rec.SHA256, "")
					objInfo = origInfo
				} else {
					s.writeErrorResponse(w, r, blob.HTTPErrorStatus(genErr), "not_found", "Not Found", "File blob unavailable.", false)
					return
				}
			} else {
				putSize, perr := s3b.PutWithContentType(ctx, variantKey, bytes.NewReader(variantBytes), variantMIME)
				if perr != nil {
					s.writeErrorResponse(w, r, blob.HTTPErrorStatus(perr), "internal", "Internal Server Error", "Unable to store image variant.", true)
					return
				}
				objectKey = variantKey
				servedMIME = variantMIME
				etag = blob.VariantETag(rec.SHA256, normSize)
				objInfo = blob.ObjectInfo{Size: putSize, ModTime: s.nowFn().UTC()}
			}
		}
	}

	blob.ServingHeaders(w, servedMIME, rec.Name, etag)
	applyInlinePDFHeaders(w, r, servedMIME, allowInlinePDF)
	if !objInfo.ModTime.IsZero() {
		w.Header().Set("Last-Modified", objInfo.ModTime.UTC().Format(http.TimeFormat))
	}
	if (r.Method == http.MethodGet || r.Method == http.MethodHead) &&
		etagMatchesIfNoneMatch(r.Header.Get("If-None-Match"), w.Header().Get("ETag")) {
		w.WriteHeader(http.StatusNotModified)
		return
	}
	if r.Method == http.MethodHead {
		if objInfo.Size >= 0 {
			w.Header().Set("Content-Length", strconv.FormatInt(objInfo.Size, 10))
		}
		w.WriteHeader(http.StatusOK)
		return
	}

	cleanKey, ok := cleanAccelObjectKey(objectKey)
	if !ok {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Invalid blob storage key.", true)
		return
	}
	presignedURL, err := s3b.PresignGet(cleanKey, 60*time.Second)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to sign blob offload URL.", true)
		return
	}
	accelTarget := strings.TrimRight(accelPrefix, "/") + presignedURL.EscapedPath()
	if presignedURL.RawQuery != "" {
		accelTarget += "?" + presignedURL.RawQuery
	}
	if strings.ContainsAny(accelTarget, "\r\n\x00") {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Invalid blob accel target.", true)
		return
	}
	w.Header().Set(accelHeader, accelTarget)
	w.WriteHeader(http.StatusOK)
}

func applyInlinePDFHeaders(w http.ResponseWriter, r *http.Request, servedMIME string, allowInlinePDF bool) {
	if allowInlinePDF && r.URL.Query().Get("inline") == "1" && strings.EqualFold(strings.TrimSpace(servedMIME), "application/pdf") {
		if cd := w.Header().Get("Content-Disposition"); strings.HasPrefix(cd, "attachment") {
			w.Header().Set("Content-Disposition", "inline"+strings.TrimPrefix(cd, "attachment"))
		}
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'self'")
	}
}

func cleanAccelObjectKey(key string) (string, bool) {
	if key == "" || strings.HasPrefix(key, "/") || strings.ContainsAny(key, "\\\r\n\x00") {
		return "", false
	}
	for _, seg := range strings.Split(key, "/") {
		if seg == "" || seg == "." || seg == ".." {
			return "", false
		}
	}
	cleaned := path.Clean(key)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "/") || strings.HasPrefix(cleaned, "../") {
		return "", false
	}
	return cleaned, true
}

func etagMatchesIfNoneMatch(headerVal, currentETag string) bool {
	if strings.TrimSpace(headerVal) == "" || currentETag == "" {
		return false
	}
	for _, part := range strings.Split(headerVal, ",") {
		cand := strings.TrimSpace(part)
		if cand == "*" {
			return true
		}
		cand = strings.TrimPrefix(cand, "W/")
		cand = strings.TrimSpace(cand)
		if cand == currentETag {
			return true
		}
	}
	return false
}

func (s *Server) pageLiveBlocksReferenceFile(ctx context.Context, pageID, fileID string) bool {
	if pageID == "" || fileID == "" {
		return false
	}
	blocks, err := s.deps.Store.ListLiveBlocksByPage(ctx, pageID)
	if err != nil {
		return false
	}
	for _, b := range blocks {
		for _, fid := range block.ExtractFileIDs(b.Type, json.RawMessage(b.Props)) {
			if fid == fileID {
				return true
			}
		}
	}
	return false
}
