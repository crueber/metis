package server

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) handleHomeRedirect(w http.ResponseWriter, r *http.Request) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		s.denyUnauthorized(w, r)
		return
	}

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve default workspace.", true)
		return
	}

	var target store.Workspace
	if len(workspaces) == 0 {
		callerUser, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
		if uerr == nil && !acl.CanCreateSharedWorkspace(callerUser.OIDCTier, callerUser.OIDCIssuer != nil && callerUser.IsInstanceAdmin) {
			s.renderErrorPage(w, http.StatusOK, "No Shared Workspaces Yet", "You do not have access to any shared workspaces yet. Ask a workspace owner or manager to grant you access.")
			return
		}
		ws, err := s.deps.Store.CreateWorkspaceWithKind(r.Context(), "personal", "Personal", p.UserID, "private")
		for attempt := 0; errors.Is(err, store.ErrConflict) && attempt < 8; attempt++ {
			uid := strings.ReplaceAll(strings.ToLower(ids.New()), "-", "")
			suffix := uid
			if len(suffix) > 12 {
				suffix = suffix[len(suffix)-12:]
			}
			slug := "personal-" + suffix
			ws, err = s.deps.Store.CreateWorkspaceWithKind(r.Context(), slug, "Personal", p.UserID, "private")
		}
		if err != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to initialize default workspace.", true)
			return
		}
		target = ws
		if p.SessionID != "" {
			_ = s.deps.Store.SetSessionActiveWorkspace(r.Context(), p.SessionID, ws.ID)
		}
	} else {
		if resumePath := s.resolveResumePath(r.Context(), p.UserID, workspaces); resumePath != "" {
			w.Header().Set("Cache-Control", "no-store")
			http.Redirect(w, r, resumePath, http.StatusSeeOther)
			return
		}
		target = workspaces[0]
		if p.WorkspaceID != "" {
			for _, ws := range workspaces {
				if ws.ID == p.WorkspaceID {
					target = ws
					break
				}
			}
		}
	}

	w.Header().Set("Cache-Control", "no-store")
	http.Redirect(w, r, fmt.Sprintf("/w/%s/home", target.Slug), http.StatusSeeOther)
}

func (s *Server) resolveResumePath(ctx context.Context, userID string, workspaces []store.Workspace) string {
	if s == nil || s.deps.Store == nil || userID == "" {
		return ""
	}
	prefs, err := s.deps.Store.GetUserPreferences(ctx, userID)
	if err != nil {
		return ""
	}
	if prefs.LastWorkspaceConnID != "" {
		if ids.IsValid(prefs.LastWorkspaceConnID) && store.IsValidWorkspaceSlugSegment(prefs.LastWorkspaceSlug) {
			if _, rerr := s.deps.Store.GetRemoteConnection(ctx, userID, prefs.LastWorkspaceConnID); rerr == nil {
				return fmt.Sprintf("/r/%s/w/%s/home", prefs.LastWorkspaceConnID, prefs.LastWorkspaceSlug)
			}
		}
		return ""
	}
	if prefs.LastWorkspaceSlug != "" && store.IsValidWorkspaceSlugSegment(prefs.LastWorkspaceSlug) {
		for _, ws := range workspaces {
			if ws.Slug == prefs.LastWorkspaceSlug {
				return fmt.Sprintf("/w/%s/home", ws.Slug)
			}
		}
	}
	return ""
}

func (s *Server) handleWorkspaceHome(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}

	ctx := r.Context()
	if err := s.ensureSidebarWindow(ctx, &wctx, ""); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load pages.", true)
		return
	}
	sidebarPages := wctx.sidebarPages
	_ = s.flushUserPageVisits(ctx, wctx.principal.UserID)
	recentSummaries, err := s.deps.Store.ListRecentPages(ctx, wctx.principal.UserID, wctx.ws.ID, 4)
	if err != nil {
		recentSummaries = nil
	}
	rawFavs, err := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	if err != nil {
		rawFavs = nil
	}
	favSummaries := make([]store.PageSummary, 0, len(rawFavs))
	for _, fp := range rawFavs {
		fullPg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, fp.ID)
		if perr != nil || fullPg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, fullPg) {
			continue
		}
		favSummaries = append(favSummaries, fp)
	}

	now := s.nowFn()
	recentItems := make([]view.RecentPageItem, 0, len(recentSummaries))
	for _, rp := range recentSummaries {
		if fullPg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, rp.ID); perr != nil || fullPg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, fullPg) {
			continue
		}
		container := wctx.ws.Name
		meta := "Opened " + formatRelativeTime(now, rp.UpdatedAt)
		if rp.LastOpenedAt != nil {
			meta = "Opened " + formatRelativeTime(now, *rp.LastOpenedAt)
		}
		recentItems = append(recentItems, view.RecentPageItem{
			ID:            rp.ID,
			Title:         fallbackTitle(rp.Title),
			Slug:          rp.Slug,
			Icon:          ptrString(rp.Icon),
			ContainerName: container,
			MetaLabel:     meta,
			Href:          fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, rp.ID),
		})
	}

	favRows := make([]view.FavoriteRowItem, 0, len(favSummaries))
	for _, fp := range favSummaries {
		favRows = append(favRows, view.FavoriteRowItem{
			ID:    fp.ID,
			Title: fallbackTitle(fp.Title),
			Kind:  "page",
			Icon:  ptrString(fp.Icon),
			Href:  fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, fp.ID),
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Home", IsCurrent: true},
	}

	assignedTasks, err := s.dbViewSvc.ListMyTasks(ctx, wctx.ws.ID, wctx.principal.UserID, 12)
	if err != nil {
		assignedTasks = nil
	}
	homeTasks := make([]view.HomeTaskItem, 0, len(assignedTasks))
	taskTrackerHref := ""
	statusLabels := map[string]map[string]string{}
	for _, t := range assignedTasks {
		rowPg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, t.RowPageID)
		if perr != nil || rowPg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, rowPg) {
			continue
		}
		st := strings.TrimSpace(t.Status)
		if t.CollectionID != "" {
			optMap, loaded := statusLabels[t.CollectionID]
			if !loaded {
				optMap = map[string]string{}
				if props, pErr := s.dbViewSvc.ListProperties(ctx, wctx.ws.ID, t.CollectionID); pErr == nil {
					for _, pr := range props {
						if pr.Type == "status" {
							if cfg, cErr := dbview.ParsePropertyConfig(pr.Config); cErr == nil {
								for _, opt := range cfg.Options {
									optMap[strings.ToLower(opt.ID)] = opt.Label
								}
							}
						}
					}
				}
				statusLabels[t.CollectionID] = optMap
			}
			if lbl, ok := optMap[strings.ToLower(st)]; ok && lbl != "" {
				st = lbl
			}
		}
		switch strings.ToLower(st) {
		case "", "todo", "to_do":
			st = "To Do"
		case "doing", "in_progress":
			st = "In Progress"
		case "done":
			st = "Done"
		}
		due := strings.TrimSpace(t.DueDate)
		if len(due) >= 10 {
			due = due[:10]
		}
		if due == "" {
			due = "—"
		}
		homeTasks = append(homeTasks, view.HomeTaskItem{
			ID:          t.RowPageID,
			Code:        t.RowCode,
			Title:       fallbackTitle(t.Title),
			Status:      st,
			StatusClass: statusClassFor(st),
			DueLabel:    due,
			Href:        fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, t.RowPageID),
		})
		if taskTrackerHref == "" && t.CollectionID != "" {
			if coll, cerr := s.dbViewSvc.GetCollection(ctx, wctx.ws.ID, t.CollectionID); cerr == nil {
				if hostPg, herr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, coll.PageID); herr == nil && hostPg.DeletedAt == nil && s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, hostPg) {
					taskTrackerHref = fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, coll.PageID)
				}
			}
		}
	}
	if taskTrackerHref == "" {
		for _, sp := range sidebarPages {
			if sp.Kind == "collection" && s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, sp) {
				taskTrackerHref = fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, sp.ID)
				break
			}
		}
	}

	pinnedIDs := workspacePinnedPageIDs(wctx.ws.Settings)
	pinnedSet := make(map[string]bool, len(pinnedIDs))
	pinnedPages := make([]view.FavoriteRowItem, 0, len(pinnedIDs))
	for _, pid := range pinnedIDs {
		pinnedSet[pid] = true
		pg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, pid)
		if perr != nil || pg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) {
			continue
		}
		pinnedPages = append(pinnedPages, view.FavoriteRowItem{
			ID:    pg.ID,
			Title: fallbackTitle(pg.Title),
			Kind:  "page",
			Icon:  ptrString(pg.Icon),
			Href:  fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, pg.ID),
		})
	}
	pinCandidates := make([]view.FavoriteRowItem, 0, len(sidebarPages))
	for _, sp := range sidebarPages {
		if sp.Kind == "row" || pinnedSet[sp.ID] {
			continue
		}
		if !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, sp) {
			continue
		}
		pinCandidates = append(pinCandidates, view.FavoriteRowItem{
			ID:    sp.ID,
			Title: fallbackTitle(sp.Title),
			Kind:  "page",
			Href:  fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, sp.ID),
		})
		if len(pinCandidates) >= 25 {
			break
		}
	}

	rawTodos, _ := s.deps.Store.ListWorkspaceTodoBlocks(ctx, wctx.ws.ID, 20)
	checklist := make([]view.HomeChecklistItem, 0, len(rawTodos))
	for _, tb := range rawTodos {
		pg, perr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, tb.PageID)
		if perr != nil || pg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) {
			continue
		}
		var props block.TodoProps
		_ = json.Unmarshal([]byte(tb.Props), &props)
		canToggle := s.canEditPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) && pg.ArchivedAt == nil
		items := props.NormalizedItems()
		for idx, it := range items {
			txt := strings.TrimSpace(block.PlainText(it.Text))
			if txt == "" && len(items) == 1 {
				txt = strings.TrimSpace(tb.PlainText)
			}
			if txt == "" {
				continue
			}
			checklist = append(checklist, view.HomeChecklistItem{
				ID:        tb.BlockID,
				ItemIndex: idx,
				PageID:    tb.PageID,
				PageTitle: fallbackTitle(tb.PageTitle),
				PageHref:  fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, tb.PageID),
				Text:      txt,
				Done:      it.Checked,
				CanToggle: canToggle,
			})
			if len(checklist) >= 10 {
				break
			}
		}
		if len(checklist) >= 10 {
			break
		}
	}

	canManagePins := isWorkspaceAdmin(wctx.mem.Role)
	if !canManagePins {
		pinCandidates = nil
	}

	shell := s.buildShellData(ctx, w, r, wctx, "home", "Home", "", crumbs, nil, sidebarPages, favSummaries)
	shell.RecentPages = recentItems
	data := view.HomeData{
		Shell:           shell,
		Greeting:        greetingForTime(now, wctx.principal.DisplayName),
		DateLabel:       now.Format("Monday, Jan 2, 2006"),
		RecentPages:     recentItems,
		PinnedPages:     pinnedPages,
		PinCandidates:   pinCandidates,
		CanManagePins:   canManagePins,
		Tasks:           homeTasks,
		Checklist:       checklist,
		TaskTrackerHref: taskTrackerHref,
		Favorites:       favRows,
		CalloutLead:     "Workspace ready.",
		CalloutBody:     "Create pages from the sidebar (+) or press ⌘K to jump anywhere.",
	}
	s.renderScreenHTML(w, r, http.StatusOK, "home", data)
}

func (s *Server) handleWorkspaceHomeTodoTogglePost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	ctx := r.Context()
	blockID := strings.TrimSpace(r.PathValue("blockID"))
	blk, err := s.deps.Store.GetBlockByIDWorkspace(ctx, wctx.ws.ID, blockID)
	if errors.Is(err, store.ErrNotFound) || blk.Type != "todo" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Checklist item not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load checklist item.", true)
		return
	}
	pg, err := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, blk.PageID)
	if err != nil || pg.DeletedAt != nil || pg.ArchivedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if !s.canEditPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this checklist item.", false)
		return
	}
	var props block.TodoProps
	_ = json.Unmarshal([]byte(blk.Props), &props)
	var patchRaw []byte
	if len(props.Items) > 0 {
		idx := 0
		if rawIdx := strings.TrimSpace(r.FormValue("item_index")); rawIdx != "" {
			if parsed, perr := strconv.Atoi(rawIdx); perr == nil && parsed >= 0 && parsed < len(props.Items) {
				idx = parsed
			}
		}
		props.Items[idx].Checked = !props.Items[idx].Checked
		patchRaw, _ = json.Marshal(map[string]any{"items": props.Items})
	} else {
		patchRaw, _ = json.Marshal(map[string]any{"checked": !props.Checked})
	}
	resp, err := s.pageSvc.ApplyBatch(ctx, page.BatchRequest{
		WorkspaceID: wctx.ws.ID,
		PageID:      pg.ID,
		ActorID:     wctx.principal.UserID,
		BaseVersion: int64(pg.Version),
		Ops: []page.Op{{
			OpID:         ids.New(),
			Kind:         "update_props",
			BlockID:      blk.ID,
			BlockVersion: blk.Version,
			Patch:        patchRaw,
		}},
	})
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusConflict, "conflict", "Conflict", "Unable to update checklist item.", false)
		return
	}
	if s.hub != nil {
		s.hub.PublishInv(wctx.ws.ID, "page:"+pg.ID, int64(resp.PageVersion), []string{"blocks"}, "")
	}
	http.Redirect(w, r, fmt.Sprintf("/w/%s/home", wctx.ws.Slug), http.StatusSeeOther)
}

func (s *Server) handleWorkspaceHomePinPost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.recordAudit(r.Context(), r, wctx.principal.UserID, "user", "workspace_pin", "workspace", wctx.ws.ID, "deny", wctx.ws.ID, map[string]any{"reason": "admin_required"})
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace admin permission is required to manage pinned pages.", false)
		return
	}
	ctx := r.Context()
	pageID := strings.TrimSpace(r.FormValue("page_id"))
	action := strings.TrimSpace(r.FormValue("action"))
	next := sanitizeNext(r.FormValue("next"))
	if next == "" {
		next = fmt.Sprintf("/w/%s/home", wctx.ws.Slug)
	}
	if pageID == "" {
		// #nosec G710 -- next is sanitizeNext output or a /w/{slug}/home fallback, same-origin only
		http.Redirect(w, r, next, http.StatusSeeOther)
		return
	}

	cur := workspacePinnedPageIDs(wctx.ws.Settings)
	var updated []string
	if action == "unpin" {
		for _, id := range cur {
			if id != pageID {
				updated = append(updated, id)
			}
		}
	} else {
		pg, err := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, pageID)
		if err != nil || pg.DeletedAt != nil || !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, pg) {
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cannot pin this page.", false)
			return
		}
		updated = append(updated, cur...)
		found := false
		for _, id := range updated {
			if id == pageID {
				found = true
				break
			}
		}
		if !found {
			updated = append(updated, pageID)
		}
	}

	newSettings := updateWorkspacePinnedPageIDs(wctx.ws.Settings, updated)
	if _, err := s.deps.Store.UpdateWorkspace(ctx, wctx.ws.ID, wctx.ws.Name, wctx.ws.Slug, newSettings, s.nowFn().UTC()); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update pinned pages.", true)
		return
	}
	s.recordAudit(ctx, r, wctx.principal.UserID, "user", "workspace_pin_"+action, "page", pageID, "allow", wctx.ws.ID, nil)
	// #nosec G710 -- next is sanitizeNext output or a /w/{slug}/home fallback, same-origin only
	http.Redirect(w, r, next, http.StatusSeeOther)
}

func (s *Server) renderWorkspacePageError(w http.ResponseWriter, r *http.Request, wctx workspaceContext, sidebarPages []store.Page, status int, code, title, detail string, showTrashLink bool) {
	if wantsJSON(r) {
		writeProblem(w, r, status, code, title, detail, false, nil)
		return
	}
	ctx := r.Context()
	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: title, IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "workspace_error", title, "", crumbs, nil, sidebarPages, nil)
	s.renderScreenHTML(w, r, status, "workspace_error", view.WorkspaceErrorData{
		Shell:         shell,
		Status:        status,
		Title:         title,
		Message:       detail,
		ShowTrashLink: showTrashLink,
	})
}

// handleWorkspacePage implements H7 (GET /w/{ws}/p/{pageID}) with <= 6 page-render SQL queries.
func (s *Server) handleWorkspacePage(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}

	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}

	ctx := r.Context()
	if err := s.ensureSidebarWindow(ctx, &wctx, pageID); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load pages.", true)
		return
	}
	// Sidebar pages were loaded in ResolveWorkspaceBundle (or bounded via ensureSidebarWindow).
	sidebarPages := wctx.sidebarPages

	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	ctx = withACLBatchContext(ctx, wctx.aclSnap, pageByID)

	page, foundInSidebar := pageByID[pageID]
	if !foundInSidebar {
		var err error
		// Fallback query only when page is archived, deleted, private to another user, or missing.
		page, err = s.deps.Store.GetPageByID(ctx, wctx.ws.ID, pageID)
		if errors.Is(err, store.ErrNotFound) {
			s.renderWorkspacePageError(w, r, wctx, sidebarPages, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
			return
		}
		if err != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
			return
		}
	}

	if page.DeletedAt != nil {
		s.renderWorkspacePageError(w, r, wctx, sidebarPages, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", true)
		return
	}

	pageDec := s.pageEffectiveDecision(ctx, w, r, wctx.ws, wctx.mem, page)
	if !pageDec.Caps.Has(acl.CapView) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapPageView)})
		shell := s.buildShellData(ctx, w, r, wctx, "access_denied", "Access Denied", page.ID, nil, &view.PageDetail{ID: page.ID, AccessDenied: true}, sidebarPages, nil)
		notice := ""
		alreadyReq := r.URL.Query().Get("requested") == "1"
		if alreadyReq {
			notice = "Access request sent."
		} else if !wctx.principal.IsStandalone {
			if pending, perr := s.deps.Store.HasPendingAccessRequest(ctx, wctx.ws.ID, page.ID, wctx.principal.UserID); perr == nil && pending {
				alreadyReq = true
			}
		}
		isGuestReadOnly := wctx.mem.Role == "guest"
		if !isGuestReadOnly && wctx.aclSnap != nil {
			if wctx.aclSnap.UserOIDCTier == "metis_guest" && !wctx.aclSnap.UserIsInstanceAdmin {
				isGuestReadOnly = true
			}
		} else if !isGuestReadOnly {
			if u, uerr := s.deps.Store.GetUserByID(ctx, wctx.principal.UserID); uerr == nil {
				if u.OIDCTier == "metis_guest" && !(u.OIDCIssuer != nil && u.IsInstanceAdmin) {
					isGuestReadOnly = true
				}
			}
		}
		s.renderScreenHTML(w, r, http.StatusForbidden, "access_denied", view.AccessDeniedData{
			Shell:            shell,
			PageID:           page.ID,
			PageTitle:        "Restricted page",
			CanRequest:       !wctx.principal.IsStandalone,
			AlreadyRequested: alreadyReq,
			IsGuestReadOnly:  isGuestReadOnly,
			DesiredRole:      "view",
			Notice:           notice,
		})
		return
	}

	canSharePage := pageDec.Caps.Has(acl.CapShare)
	now := s.nowFn().UTC()

	// Single batched query: load blocks + total count, favorites/recents, unread count,
	// comments/backlinks, active leases, and share modal data in one SQLite round-trip.
	renderBundle, err := s.deps.Store.LoadPageRenderBundle(ctx, wctx.ws.ID, wctx.principal.UserID, page.ID, initialPageBlockLimit, canSharePage, now)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page blocks.", true)
		return
	}
	rawBlocks := renderBundle.Blocks
	hasMoreBlocks := renderBundle.HasMore
	totalLiveBlocks := renderBundle.TotalBlocks
	unreadCnt := renderBundle.UnreadCount
	wctx.unreadCount = &unreadCnt

	csrfTok := ""
	if wctx.principal.IsStandalone {
		csrfTok, _ = auth.GenerateCSRFToken(s.secretKey, wctx.principal.UserID)
	} else {
		csrfTok = s.ensureCSRFCookie(w, r, wctx.principal.SessionID)
	}

	recentItems := s.buildRecentPagesFromBundle(ctx, wctx, pageByID, renderBundle.RecentStates)
	collectionStates := s.collectPageCollectionETagStates(ctx, wctx.ws.ID, page, rawBlocks)
	isWatching, _ := s.deps.Store.IsWatchingPage(ctx, wctx.ws.ID, page.ID, wctx.principal.UserID)

	isPartial := isPartialRequest(r)
	etag := s.computePageRenderETag(wctx, page, renderBundle, recentItems, collectionStates, csrfTok, r.URL.RawQuery, isPartial, isWatching)
	w.Header().Set("ETag", etag)
	w.Header().Set("Cache-Control", "private, no-cache")
	w.Header().Add("Vary", "Cookie")
	w.Header().Add("Vary", "X-Metis-Partial")
	// Record recent page visit before returning 304 so quick-find recents stay current.
	s.recordPageVisitAsync(wctx.principal.UserID, wctx.ws.ID, page.ID, now)
	if inm := r.Header.Get("If-None-Match"); inm != "" && matchETag(inm, etag) {
		w.WriteHeader(http.StatusNotModified)
		return
	}

	type favPair struct {
		summary store.PageSummary
		favAt   time.Time
	}
	favPairs := make([]favPair, 0, len(renderBundle.FavoriteIDs))
	isFav := false
	for fid, favAt := range renderBundle.FavoriteIDs {
		if fid == page.ID {
			isFav = true
		}
		fp, ok := pageByID[fid]
		if !ok && wctx.sidebarTruncated {
			if loaded, lerr := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, fid); lerr == nil && loaded.DeletedAt == nil && loaded.ArchivedAt == nil {
				fp = loaded
				ok = true
			}
		}
		if ok && s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, fp) {
			favPairs = append(favPairs, favPair{
				summary: store.PageSummary{
					ID:          fp.ID,
					WorkspaceID: fp.WorkspaceID,
					Title:       fp.Title,
					Slug:        fp.Slug,
					Icon:        fp.Icon,
					UpdatedAt:   fp.UpdatedAt,
					FavoritedAt: &favAt,
				},
				favAt: favAt,
			})
		}
	}
	sort.Slice(favPairs, func(i, j int) bool {
		if favPairs[i].favAt.Equal(favPairs[j].favAt) {
			return favPairs[i].summary.ID < favPairs[j].summary.ID
		}
		return favPairs[i].favAt.After(favPairs[j].favAt)
	})
	favSummaries := make([]store.PageSummary, 0, len(favPairs))
	for _, fp := range favPairs {
		favSummaries = append(favSummaries, fp.summary)
	}

	crumbs := buildPageBreadcrumbs(wctx.ws, "", page, pageByID)
	detail := view.PageDetail{
		ID:              page.ID,
		Title:           fallbackTitle(page.Title),
		Slug:            page.Slug,
		Icon:            ptrString(page.Icon),
		Cover:           s.buildPageCoverView(page.Cover, wctx.ws.ID, page.ID, ""),
		Kind:            page.Kind,
		Version:         page.Version,
		SyncState:       "synced",
		UpdatedLabel:    "Updated " + formatRelativeTime(now, page.UpdatedAt),
		IsArchived:      page.ArchivedAt != nil,
		IsFavorited:     isFav,
		IsWatching:      isWatching,
		CanEdit:         pageDec.Caps.Has(acl.CapEditContent) && page.ArchivedAt == nil,
		CanArchive:      pageDec.Caps.Has(acl.CapEditContent),
		CanComment:      pageDec.Caps.Has(acl.CapComment) && page.ArchivedAt == nil,
		CanShare:        canSharePage,
		EditProtected:   page.EditProtected,
		ProtectManagers: page.ProtectManagers,
	}

	viewLeases := make([]view.ActiveLease, 0, len(renderBundle.Leases))
	leaseByBlock := make(map[string]view.ActiveLease, len(renderBundle.Leases))
	for _, l := range renderBundle.Leases {
		holderName := l.HolderName
		if holderName == "" {
			holderName = "Another editor"
		}
		al := view.ActiveLease{
			ID:         l.ID,
			BlockID:    l.BlockID,
			Field:      l.Field,
			HolderID:   l.HolderID,
			HolderName: holderName,
			ExpiresAt:  l.ExpiresAt.UTC().Format(time.RFC3339),
		}
		viewLeases = append(viewLeases, al)
		if l.HolderID != wctx.principal.UserID {
			leaseByBlock[l.BlockID] = al
		}
	}

	blockInputs := make([]view.BlockInput, 0, len(rawBlocks))
	for _, b := range rawBlocks {
		blockInputs = append(blockInputs, view.BlockInput{
			ID:        b.ID,
			ParentID:  ptrString(b.ParentBlockID),
			Depth:     b.Depth,
			Type:      b.Type,
			OrderKey:  b.OrderKey,
			Version:   b.Version,
			Props:     json.RawMessage(b.Props),
			PlainText: b.PlainText,
		})
	}

	editableCanvas := detail.CanEdit && !detail.IsArchived
	blockTree, bootBlocks, blockVersions, err := view.BuildBlockTree(blockInputs, editableCanvas, leaseByBlock)
	if err != nil {
		w.Header().Del("ETag")
		w.Header().Set("Cache-Control", "no-store")
		s.logger.Error("failed to build block tree", "request_id", RequestIDFromContext(ctx), "page_id", page.ID, "error", err)
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to render page blocks.", true)
		return
	}
	view.MarkPluginBlocks(blockTree, s.pluginsByType, editableCanvas)
	view.SetDeferEditable(blockTree)

	q := r.URL.Query()
	qView := strings.TrimSpace(q.Get("view"))
	qFilter := strings.TrimSpace(q.Get("filter"))
	qSort := strings.TrimSpace(q.Get("sort"))
	qDir := strings.TrimSpace(q.Get("dir"))

	includeDBView := s.attachEmbeddedDatabases(ctx, wctx, page.ID, blockTree, qView, qFilter, qSort, qDir, editableCanvas)

	if page.Kind == "row" {
		notice := ""
		if r.URL.Query().Get("saved") == "1" {
			notice = "Saved row properties."
		}
		s.renderRowDetailPage(w, r, wctx, page, detail, crumbs, sidebarPages, favSummaries, blockTree, bootBlocks, blockVersions, viewLeases, hasMoreBlocks, totalLiveBlocks, notice, "")
		return
	}

	drawer := s.buildPageDrawerFromBundle(ctx, wctx, page, "comments", pageByID, renderBundle, detail.CanComment)

	var pageDB *view.DatabaseViewData
	if page.Kind == "collection" {
		if coll, cerr := s.dbViewSvc.GetCollectionByPageID(ctx, wctx.ws.ID, page.ID); cerr == nil {
			hrefPath := fmt.Sprintf("/w/%s/p/%s", wctx.ws.Slug, page.ID)
			if dbData, derr := s.buildDatabaseViewData(ctx, wctx.ws, wctx.mem, hrefPath, coll.ID, qView, qFilter, qSort, qDir, editableCanvas); derr == nil {
				pageDB = &dbData
				includeDBView = true
			}
		}
	}

	shareModal := s.buildShareModalFromPreloaded(ctx, r, wctx, page, detail.CanShare, renderBundle.PageACLs, renderBundle.ShareLinks)
	shell := s.buildShellData(ctx, w, r, wctx, "page", detail.Title, page.ID, crumbs, &detail, sidebarPages, favSummaries)
	shell.IncludeEditorScript = true
	shell.IncludeDBViewScript = includeDBView
	shell.IncludeCommentsScript = true
	shell.PageCommentCount = drawer.OpenCount
	shell.RecentPages = recentItems
	shell.Bootstrap.CanEdit = editableCanvas
	shell.Bootstrap.BlockVersions = blockVersions
	shell.Bootstrap.Blocks = bootBlocks
	shell.Bootstrap.Leases = viewLeases
	shell.Bootstrap.HasMoreBlocks = hasMoreBlocks
	shell.Bootstrap.TotalBlocks = totalLiveBlocks
	shell.Bootstrap.Plugins = s.plugins

	drawer.CSRFToken = shell.CSRFToken
	pageData := view.PageData{
		Shell:         shell,
		Page:          detail,
		BlockTree:     blockTree,
		SlashPlugins:  s.plugins,
		Database:      pageDB,
		Drawer:        &drawer,
		ShareModal:    &shareModal,
		Leases:        viewLeases,
		HasMoreBlocks: hasMoreBlocks,
		TotalBlocks:   totalLiveBlocks,
	}
	var renderErr error
	if isPartial {
		renderErr = s.deps.View.RenderPartial(w, http.StatusOK, "page", pageData)
	} else {
		renderErr = s.deps.View.Render(w, http.StatusOK, "page", pageData)
	}
	if renderErr != nil {
		s.logger.Error("page render error", "request_id", RequestIDFromContext(ctx), "partial", isPartial, "error", renderErr)
	}
}

func buildPageBreadcrumbs(ws store.Workspace, containerName string, target store.Page, pageByID map[string]store.Page) []view.Breadcrumb {
	crumbs := []view.Breadcrumb{
		{Label: ws.Name, Href: fmt.Sprintf("/w/%s/home", ws.Slug)},
	}
	if containerName != "" {
		crumbs = append(crumbs, view.Breadcrumb{
			Label: containerName,
			Href:  fmt.Sprintf("/w/%s/home", ws.Slug),
		})
	}

	var chain []store.Page
	cur := target
	visited := map[string]bool{cur.ID: true}
	for i := 0; i < 10; i++ {
		chain = append(chain, cur)
		if cur.ParentPageID == nil || *cur.ParentPageID == "" {
			break
		}
		parent, ok := pageByID[*cur.ParentPageID]
		if !ok || visited[parent.ID] {
			break
		}
		visited[parent.ID] = true
		cur = parent
	}

	for i := len(chain) - 1; i >= 0; i-- {
		p := chain[i]
		isCur := i == 0
		href := fmt.Sprintf("/w/%s/p/%s", ws.Slug, p.ID)
		if isCur {
			href = ""
		}
		crumbs = append(crumbs, view.Breadcrumb{
			Label:     fallbackTitle(p.Title),
			Href:      href,
			IsCurrent: isCur,
		})
	}
	return crumbs
}

func (s *Server) handleLegacyPageRedirect(w http.ResponseWriter, r *http.Request) {
	slug := strings.TrimSpace(r.PathValue("slug"))
	if slug == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}

	res, err := s.deps.Store.GetPageBySlugOrAlias(r.Context(), "", slug, s.nowFn().UTC())
	if errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve page link.", true)
		return
	}

	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		// Unauthenticated callers can still resolve published pages via legacy /p/{slug} (BE-33).
		if links, lerr := s.deps.Store.ListPageShareLinks(r.Context(), res.Page.WorkspaceID, res.Page.ID); lerr == nil {
			for _, l := range links {
				if l.Kind == "publish" && l.RevokedAt == nil && (l.ExpiresAt == nil || l.ExpiresAt.After(s.nowFn().UTC())) {
					http.Redirect(w, r, "/pub/"+l.Slug, http.StatusMovedPermanently)
					return
				}
			}
		}
		s.denyUnauthorized(w, r)
		return
	}

	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), res.Page.WorkspaceID, p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}

	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), res.Page.WorkspaceID)
	if err != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, res.Page) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}

	http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s", ws.Slug, res.Page.ID), http.StatusMovedPermanently)
}

func (s *Server) handleAPIWorkspaceList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list workspaces.", true, nil)
		return
	}
	type wsItem struct {
		ID       string `json:"id"`
		Slug     string `json:"slug"`
		Name     string `json:"name"`
		Plan     string `json:"plan"`
		Kind     string `json:"kind"`
		CanWrite bool   `json:"can_write"`
	}
	out := make([]wsItem, 0, len(workspaces))
	for _, ws := range workspaces {
		canWrite := false
		if mem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID); merr == nil {
			canWrite = s.canCreatePageInContainer(r.Context(), w, r, ws, mem, nil)
		}
		out = append(out, wsItem{
			ID:       ws.ID,
			Slug:     ws.Slug,
			Name:     ws.Name,
			Plan:     ws.Plan,
			Kind:     ws.Kind,
			CanWrite: canWrite,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"workspaces": out})
}

func (s *Server) handleAPIPagesList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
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

	_, hasParentFilter := q["parent_id"]
	limitStr := strings.TrimSpace(q.Get("limit"))
	offsetStr := strings.TrimSpace(q.Get("offset"))
	hasPagination := hasParentFilter || limitStr != "" || offsetStr != ""

	limit := store.DefaultSidebarWindowPerParent
	if limitStr != "" {
		if parsed, perr := strconv.Atoi(limitStr); perr == nil && parsed > 0 {
			limit = parsed
		}
	}
	if limit > store.DefaultSidebarInlineLimit {
		limit = store.DefaultSidebarInlineLimit
	}
	offset := 0
	if offsetStr != "" {
		if parsed, perr := strconv.Atoi(offsetStr); perr == nil && parsed > 0 {
			offset = parsed
		}
	}

	kindFilter := strings.ToLower(strings.TrimSpace(q.Get("kind")))
	type pageOut struct {
		ID           string    `json:"id"`
		Title        string    `json:"title"`
		Slug         string    `json:"slug"`
		Kind         string    `json:"kind"`
		Icon         string    `json:"icon,omitempty"`
		ParentPageID *string   `json:"parent_page_id,omitempty"`
		Depth        int       `json:"depth"`
		Version      int       `json:"version"`
		UpdatedAt    time.Time `json:"updated_at"`
		HasChildren  bool      `json:"has_children,omitempty"`
		ChildCount   int       `json:"child_count,omitempty"`
	}

	var pages []store.Page
	var hasChildren map[string]bool
	var childCounts map[string]int
	hasMore := false
	nextOffset := 0

	aclCtx := r.Context()
	if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(aclCtx, p.UserID, ws.Slug); berr == nil {
		pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
		for _, sp := range bundle.SidebarPages {
			pageByID[sp.ID] = sp
		}
		snap := bundle.ACLSnapshot
		aclCtx = withACLBatchContext(aclCtx, &snap, pageByID)
	}
	canViewFn := func(pg store.Page) bool {
		return s.canViewPageACL(aclCtx, nil, nil, ws, mem, pg)
	}

	if hasParentFilter {
		rawParent := strings.TrimSpace(q.Get("parent_id"))
		var parentPtr *string
		if rawParent != "" && rawParent != "root" {
			parentPg, perr := s.deps.Store.GetPageByID(aclCtx, ws.ID, rawParent)
			if errors.Is(perr, store.ErrNotFound) || parentPg.DeletedAt != nil || !s.canViewPageACL(aclCtx, nil, nil, ws, mem, parentPg) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
				return
			}
			if perr != nil {
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve parent page.", true, nil)
				return
			}
			parentPtr = &rawParent
		}
		res, lerr := s.deps.Store.ListSidebarChildPagesACL(aclCtx, ws.ID, p.UserID, parentPtr, kindFilter, limit, offset, canViewFn)
		if lerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list pages.", true, nil)
			return
		}
		pages = res.Pages
		hasChildren = res.HasChildren
		childCounts = res.ChildCounts
		hasMore = res.HasMore
		nextOffset = res.NextOffset
	} else {
		effLimit := store.DefaultSidebarInlineLimit
		if hasPagination {
			effLimit = limit
		}
		res, lerr := s.deps.Store.ListWorkspacePagesPaginated(aclCtx, ws.ID, p.UserID, kindFilter, effLimit, offset, hasPagination, canViewFn)
		if lerr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list pages.", true, nil)
			return
		}
		pages = res.Pages
		hasChildren = res.HasChildren
		childCounts = res.ChildCounts
		hasMore = res.HasMore
		nextOffset = res.NextOffset
		if !hasPagination {
			childCounts = make(map[string]int)
			hasChildren = make(map[string]bool)
			for _, pg := range pages {
				if pg.ParentPageID != nil && *pg.ParentPageID != "" {
					pid := *pg.ParentPageID
					childCounts[pid]++
					hasChildren[pid] = true
				}
			}
		}
	}

	out := make([]pageOut, 0, len(pages))
	for _, pg := range pages {
		out = append(out, pageOut{
			ID:           pg.ID,
			Title:        fallbackTitle(pg.Title),
			Slug:         pg.Slug,
			Kind:         pg.Kind,
			Icon:         ptrString(pg.Icon),
			ParentPageID: pg.ParentPageID,
			Depth:        pg.Depth,
			Version:      pg.Version,
			UpdatedAt:    pg.UpdatedAt,
			HasChildren:  hasChildren[pg.ID] || childCounts[pg.ID] > 0,
			ChildCount:   childCounts[pg.ID],
		})
	}
	resp := map[string]any{
		"workspace": map[string]any{"id": ws.ID, "slug": ws.Slug, "name": ws.Name},
		"pages":     out,
	}
	if hasPagination {
		resp["has_more"] = hasMore
		resp["next_offset"] = nextOffset
	}
	writeJSON(w, http.StatusOK, resp)
}

func (s *Server) handleAPIPageCreate(w http.ResponseWriter, r *http.Request) {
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
	var body struct {
		WorkspaceID  string  `json:"workspace_id"`
		ParentPageID *string `json:"parent_page_id"`
		Kind         string  `json:"kind"`
		Title        string  `json:"title"`
		Template     string  `json:"template"`
		TemplateID   string  `json:"template_id"`
		RowIDPrefix  string  `json:"row_id_prefix"`
		Icon         *string `json:"icon"`
		AfterPageID  *string `json:"after_page_id"`
	}

	if isJSON {
		raw, ok := s.readLimitedJSON(w, r)
		if !ok {
			return
		}
		if len(raw) > 0 {
			if err := json.Unmarshal(raw, &body); err != nil {
				writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
				return
			}
		}
	} else {
		body.WorkspaceID = strings.TrimSpace(r.FormValue("workspace_id"))
		body.Kind = strings.TrimSpace(r.FormValue("kind"))
		body.Title = strings.TrimSpace(r.FormValue("title"))
		body.Template = strings.TrimSpace(r.FormValue("template"))
		body.TemplateID = strings.TrimSpace(r.FormValue("template_id"))
		if pp := strings.TrimSpace(r.FormValue("parent_page_id")); pp != "" {
			body.ParentPageID = &pp
		}
	}

	wsID := strings.TrimSpace(body.WorkspaceID)
	if wsID == "" {
		wsID = p.WorkspaceID
	}
	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve workspace.", true)
		return
	}
	var targetWS store.Workspace
	found := false
	for _, ws := range workspaces {
		if ws.ID == wsID || (wsID == "" && !found) {
			targetWS = ws
			found = true
			if ws.ID == wsID {
				break
			}
		}
	}
	if !found {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false)
		return
	}

	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), targetWS.ID, p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Not a workspace member.", false)
		return
	}
	if !s.canCreatePageInContainer(r.Context(), w, r, targetWS, mem, body.ParentPageID) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to create pages here.", false)
		return
	}

	if len([]rune(strings.TrimSpace(body.Title))) > 255 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Title must be 255 characters or fewer.", false, []FieldError{{Field: "title", Code: "max_length"}})
		return
	}
	if validatedIcon, okIcon := validatePageIconInput(body.Icon); !okIcon {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Icon must be 16 characters (64 bytes) or fewer.", false, []FieldError{{Field: "icon", Code: "too_long"}})
		return
	} else if body.Icon != nil {
		body.Icon = validatedIcon
	}
	if body.Kind == "collection" {
		if strings.TrimSpace(body.Title) == "" && strings.EqualFold(strings.TrimSpace(body.Template), "tasks") {
			body.Title = "Task Tracker"
		}
		coll, page, cerr := s.dbViewSvc.CreateCollection(r.Context(), store.CreateCollectionInput{
			WorkspaceID:  targetWS.ID,
			ParentPageID: body.ParentPageID,
			Name:         body.Title,
			RowIDPrefix:  body.RowIDPrefix,
			Template:     body.Template,
			CreatedBy:    p.UserID,
		})
		if cerr != nil {
			s.writeDBViewError(w, r, cerr, "Unable to create collection.")
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "collection_create", "page", page.ID, "allow", targetWS.ID, map[string]any{"collection_id": coll.ID})
		s.publishTreeInv(r.Context(), targetWS.ID)

		acceptJSON := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
		if !isJSON && !acceptJSON {
			http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s", targetWS.Slug, page.ID), http.StatusSeeOther)
			return
		}
		s.writeCollectionCreatedResponse(r.Context(), w, targetWS, coll, page)
		return
	}

	var customTpl *store.PageTemplate
	var pageCover *string
	if tplID := strings.TrimSpace(body.TemplateID); tplID != "" {
		tpl, terr := s.deps.Store.GetPageTemplateByID(r.Context(), targetWS.ID, tplID)
		if errors.Is(terr, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
			return
		}
		if terr != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load template.", true)
			return
		}
		customTpl = &tpl
		if strings.TrimSpace(body.Title) == "" && strings.TrimSpace(tpl.Name) != "" {
			body.Title = tpl.Name
		}
		if body.Icon == nil && tpl.Icon != nil && strings.TrimSpace(*tpl.Icon) != "" {
			ic := strings.TrimSpace(*tpl.Icon)
			body.Icon = &ic
		}
		if tpl.Cover != nil && strings.TrimSpace(*tpl.Cover) != "" {
			if pc, ok := store.ParsePageCover(*tpl.Cover); ok && pc.Kind != "image" {
				cCopy := *tpl.Cover
				pageCover = &cCopy
			} else if ok && pc.Kind == "image" {
				// Template is scoped to targetWS.ID, so image cover in same workspace is valid.
				cCopy := *tpl.Cover
				pageCover = &cCopy
			}
		}
	}

	tplKey := strings.ToLower(strings.TrimSpace(body.Template))
	tplSpec := docTemplateSpec(tplKey)
	if customTpl == nil {
		if strings.TrimSpace(body.Title) == "" && tplSpec.title != "" {
			body.Title = tplSpec.title
		}
		if body.Icon == nil && tplSpec.icon != "" {
			ic := tplSpec.icon
			body.Icon = &ic
		}
	}

	createdPage, err := s.deps.Store.CreatePage(r.Context(), store.CreatePageInput{
		WorkspaceID:  targetWS.ID,
		ParentPageID: body.ParentPageID,
		Kind:         body.Kind,
		Title:        body.Title,
		Icon:         body.Icon,
		Cover:        pageCover,
		AfterPageID:  body.AfterPageID,
		CreatedBy:    p.UserID,
	})
	if err != nil {
		switch {
		case errors.Is(err, store.ErrMaxDepth):
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "parent_page_id", Code: "max_depth"}})
		case errors.Is(err, store.ErrInvalidMove):
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "parent_page_id", Code: "conflict"}})
		case errors.Is(err, store.ErrNotFound):
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Parent page or container not found.", false, nil)
		default:
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create page.", true)
		}
		return
	}

	if customTpl != nil {
		if newVer, terr := s.instantiatePageTemplate(r.Context(), targetWS.ID, createdPage.ID, p.UserID, int64(createdPage.Version), *customTpl); terr == nil {
			createdPage.Version = int(newVer)
		}
	} else if len(tplSpec.ops) > 0 && s.pageSvc != nil {
		if resp, berr := s.pageSvc.ApplyBatch(r.Context(), page.BatchRequest{
			WorkspaceID: targetWS.ID,
			PageID:      createdPage.ID,
			ActorID:     p.UserID,
			BaseVersion: int64(createdPage.Version),
			Ops:         tplSpec.ops,
		}); berr == nil {
			createdPage.Version = int(resp.PageVersion)
		}
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_create", "page", createdPage.ID, "allow", targetWS.ID, nil)
	s.publishTreeInv(r.Context(), targetWS.ID)

	acceptJSON := strings.Contains(strings.ToLower(r.Header.Get("Accept")), "application/json")
	if !isJSON && !acceptJSON {
		http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s", targetWS.Slug, createdPage.ID), http.StatusSeeOther)
		return
	}

	writeJSON(w, http.StatusCreated, map[string]any{
		"page": map[string]any{
			"id":      createdPage.ID,
			"version": createdPage.Version,
			"slug":    createdPage.Slug,
			"title":   createdPage.Title,
		},
	})
}

type docTemplate struct {
	title string
	icon  string
	ops   []page.Op
}

func docTemplateSpec(name string) docTemplate {
	mk := func(typ string, props map[string]any) page.Op {
		raw, _ := json.Marshal(props)
		return page.Op{OpID: ids.New(), Kind: "insert", ClientBlockID: ids.New(), Type: typ, Props: raw}
	}
	txt := func(v string) []map[string]any {
		if v == "" {
			return []map[string]any{}
		}
		return []map[string]any{{"t": "text", "v": v}}
	}
	switch name {
	case "meeting":
		return docTemplate{
			title: "Meeting Notes",
			icon:  "📝",
			ops: []page.Op{
				mk("callout", map[string]any{"icon": "note", "tone": "neutral", "text": txt("Date, attendees, and meeting goal.")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Agenda")}),
				mk("paragraph", map[string]any{"text": txt("")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Decisions & Notes")}),
				mk("paragraph", map[string]any{"text": txt("")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Action Items")}),
				mk("todo", map[string]any{"checked": false, "text": txt("Follow up on next steps")}),
			},
		}
	case "brief":
		return docTemplate{
			title: "Project Brief",
			icon:  "📐",
			ops: []page.Op{
				mk("callout", map[string]any{"icon": "info", "tone": "info", "text": txt("One-sentence summary of what we are building and why.")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Goals & Success Criteria")}),
				mk("paragraph", map[string]any{"text": txt("")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Scope & Non-Goals")}),
				mk("paragraph", map[string]any{"text": txt("")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Milestones")}),
				mk("todo", map[string]any{"checked": false, "text": txt("Define milestones and owners")}),
			},
		}
	case "daily":
		return docTemplate{
			title: "Daily Note — " + time.Now().Format("2006-01-02"),
			icon:  "📅",
			ops: []page.Op{
				mk("heading", map[string]any{"level": 2, "text": txt("Top Priorities")}),
				mk("todo", map[string]any{"checked": false, "text": txt("")}),
				mk("heading", map[string]any{"level": 2, "text": txt("Notes & Scratchpad")}),
				mk("paragraph", map[string]any{"text": txt("")}),
			},
		}
	default:
		return docTemplate{}
	}
}

func (s *Server) handleAPIPagePatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	if pageID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Title                 *string         `json:"title"`
		Icon                  *string         `json:"icon"`
		Cover                 json.RawMessage `json:"cover"`
		HasCover              bool
		ParentPageID          *string `json:"parent_page_id"`
		HasParent             bool
		WorkspaceID           *string `json:"workspace_id"`
		AfterPageID           *string `json:"after_page_id"`
		Archived              *bool   `json:"archived"`
		ConfirmRestrictedMove bool    `json:"confirm_restricted_move"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
		var rawMap map[string]json.RawMessage
		if json.Unmarshal(raw, &rawMap) == nil {
			_, body.HasParent = rawMap["parent_page_id"]
			_, body.HasCover = rawMap["cover"]
		}
	}

	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if page.DeletedAt != nil {
		checkPg := page
		checkPg.DeletedAt = nil
		checkPg.ArchivedAt = nil
		if !s.canViewPageACL(r.Context(), w, r, ws, mem, checkPg) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
			return
		}
		if !s.canEditPageACL(r.Context(), w, r, ws, mem, checkPg) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this page.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was moved to trash.", false, nil)
		return
	}
	if page.ArchivedAt != nil {
		checkPg := page
		checkPg.ArchivedAt = nil
		if !s.canViewPageACL(r.Context(), w, r, ws, mem, checkPg) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
			return
		}
		if body.Archived != nil && !*body.Archived {
			if !s.canEditPageACL(r.Context(), w, r, ws, mem, checkPg) {
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this page.", false, nil)
				return
			}
		} else {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "This page is archived and read-only.", false, nil)
			return
		}
	} else if !s.canViewPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	} else if !s.canEditPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to edit this page.", false, nil)
		return
	}

	now := s.nowFn().UTC()
	if body.Archived != nil && !*body.Archived && page.ArchivedAt != nil {
		page, err = s.deps.Store.SetPageArchived(r.Context(), ws.ID, page.ID, false, p.UserID, now)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to unarchive page.", true, nil)
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "page_unarchive", "page", page.ID, "allow", ws.ID, nil)
	}
	if body.Title != nil {
		if len([]rune(strings.TrimSpace(*body.Title))) > 255 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Title must be 255 characters or fewer.", false, []FieldError{{Field: "title", Code: "max_length"}})
			return
		}
	}

	targetWSID := ""
	if body.WorkspaceID != nil {
		targetWSID = strings.TrimSpace(*body.WorkspaceID)
	}
	movingWorkspace := targetWSID != "" && targetWSID != ws.ID

	var targetWS store.Workspace
	var targetParent *string
	var parentChanging bool
	var shouldMove bool

	if movingWorkspace {
		if body.ParentPageID != nil && strings.TrimSpace(*body.ParentPageID) != "" {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "parent_page_id cannot be specified when moving a page to another workspace.", false, []FieldError{{Field: "parent_page_id", Code: "conflict"}})
			return
		}
		if !s.canSharePageACL(r.Context(), w, r, ws, mem, page) {
			s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "missing_share_cap"})
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Moving a page to another workspace requires share permission.", false, nil)
			return
		}
		var werr error
		targetWS, werr = s.deps.Store.GetWorkspaceByID(r.Context(), targetWSID)
		if errors.Is(werr, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target workspace not found.", false, nil)
			return
		}
		if werr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load target workspace.", true, nil)
			return
		}
		targetMem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), targetWS.ID, p.UserID)
		if errors.Is(merr, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target workspace not found.", false, nil)
			return
		}
		if merr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify target workspace access.", true, nil)
			return
		}
		if !s.canCreatePageInContainer(r.Context(), w, r, targetWS, targetMem, nil) {
			s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "target_workspace_denied", "target_workspace_id": targetWS.ID})
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move pages into the target workspace.", false, nil)
			return
		}
		if !s.checkLeaveRestrictedAncestor(r.Context(), w, r, ws, mem, page, p.UserID, nil, body.ConfirmRestrictedMove) {
			return
		}
		if verr := s.deps.Store.ValidateMovePageToWorkspace(r.Context(), ws.ID, targetWS.ID, page.ID, p.UserID); verr != nil {
			switch {
			case errors.Is(verr, store.ErrForbidden):
				s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "descendant_acl_denied", "target_workspace_id": targetWS.ID})
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move restricted or shared descendant pages into another workspace.", false, nil)
			case errors.Is(verr, store.ErrInvalidMove):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", verr.Error(), false, []FieldError{{Field: "workspace_id", Code: "invalid_move"}})
			case errors.Is(verr, store.ErrNotFound):
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page or target workspace not found.", false, nil)
			default:
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to validate page move.", true, nil)
			}
			return
		}
	} else {
		targetParent = page.ParentPageID
		if body.HasParent {
			targetParent = body.ParentPageID
		}

		parentChanging = body.HasParent && ptrString(targetParent) != ptrString(page.ParentPageID)
		if parentChanging {
			shouldMove = true
			if !s.canSharePageACL(r.Context(), w, r, ws, mem, page) {
				s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "missing_share_cap"})
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Changing a page's parent requires share permission.", false, nil)
				return
			}
			if targetParent != nil && *targetParent != "" {
				parentPg, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, *targetParent)
				if errors.Is(perr, store.ErrNotFound) || (perr == nil && parentPg.DeletedAt != nil) {
					writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target parent page not found.", false, nil)
					return
				}
				if perr != nil {
					writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load target parent page.", true, nil)
					return
				}
				if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, targetParent) {
					s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "target_parent_denied", "target_parent_id": *targetParent})
					writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move this page under the target parent.", false, nil)
					return
				}
			} else if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, nil) {
				s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "target_container_denied"})
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move this page to workspace root.", false, nil)
				return
			}
			// F11: Moving a page out of a restricted ancestor requires workspace admin or explicit confirmation;
			// store.MovePage atomically propagates the ancestor's restriction and page_acl grants.
			if !s.checkLeaveRestrictedAncestor(r.Context(), w, r, ws, mem, page, p.UserID, targetParent, body.ConfirmRestrictedMove) {
				return
			}
		} else if body.AfterPageID != nil {
			siblingsRes, serr := s.deps.Store.ListSidebarChildPages(r.Context(), ws.ID, p.UserID, page.ParentPageID, store.DefaultSidebarInlineLimit, 0)
			if serr != nil {
				shouldMove = true
			} else {
				wantAfter := strings.TrimSpace(*body.AfterPageID)
				curPrev := ""
				found := false
				for idx, sib := range siblingsRes.Pages {
					if sib.ID == page.ID {
						found = true
						if idx > 0 {
							curPrev = siblingsRes.Pages[idx-1].ID
						}
						shouldMove = (wantAfter != curPrev)
						break
					}
				}
				if !found && len(siblingsRes.Pages) == store.DefaultSidebarInlineLimit {
					shouldMove = true
				}
			}
		}
	}

	if movingWorkspace {
		fromWSID := ws.ID
		page, err = s.deps.Store.MovePageToWorkspace(r.Context(), fromWSID, targetWS.ID, page.ID, p.UserID, now)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrForbidden):
				s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "deny", fromWSID, map[string]any{"reason": "descendant_acl_denied", "target_workspace_id": targetWS.ID})
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to move restricted or shared descendant pages into another workspace.", false, nil)
			case errors.Is(err, store.ErrInvalidMove):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "workspace_id", Code: "invalid_move"}})
			case errors.Is(err, store.ErrNotFound):
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page or target workspace not found.", false, nil)
			default:
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to move page to target workspace.", true, nil)
			}
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "allow", fromWSID, map[string]any{
			"from_workspace_id": fromWSID,
			"to_workspace_id":   targetWS.ID,
		})
		s.publishPageACLChanged(r.Context(), fromWSID, page.ID)
		s.publishTreeInv(r.Context(), fromWSID)
		ws = targetWS
		s.publishPageACLChanged(r.Context(), ws.ID, page.ID)
	} else if shouldMove {
		fromParent := ptrString(page.ParentPageID)
		wasRestricted := page.Restricted
		page, err = s.deps.Store.MovePage(r.Context(), ws.ID, page.ID, targetParent, body.AfterPageID, p.UserID, now)
		if err != nil {
			switch {
			case errors.Is(err, store.ErrMaxDepth):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "parent_page_id", Code: "max_depth"}})
			case errors.Is(err, store.ErrInvalidMove):
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "parent_page_id", Code: "invalid_move"}})
			case errors.Is(err, store.ErrNotFound):
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target parent page not found.", false, nil)
			default:
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to move page.", true, nil)
			}
			return
		}
		if !wasRestricted && page.Restricted {
			s.publishPageACLChanged(r.Context(), ws.ID, page.ID)
		}
		if parentChanging {
			s.recordAudit(r.Context(), r, p.UserID, "user", "page_move", "page", page.ID, "allow", ws.ID, map[string]any{
				"from_parent_id": fromParent,
				"to_parent_id":   ptrString(page.ParentPageID),
			})
			s.publishPageACLChanged(r.Context(), ws.ID, page.ID)
		}
	}

	if body.Title != nil {
		page, err = s.deps.Store.RenamePageByActor(r.Context(), ws.ID, page.ID, *body.Title, p.UserID, now, p.UserID)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to rename page.", true, nil)
			return
		}
	}
	if body.Icon != nil {
		validatedIcon, okIcon := validatePageIconInput(body.Icon)
		if !okIcon {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Icon must be 16 characters (64 bytes) or fewer.", false, []FieldError{{Field: "icon", Code: "too_long"}})
			return
		}
		page, err = s.deps.Store.UpdatePageIconByActor(r.Context(), ws.ID, page.ID, validatedIcon, p.UserID, now, p.UserID)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update page icon.", true, nil)
			return
		}
	}
	if body.HasCover {
		nextCover, okCover := s.parseAndValidateCoverPatch(r.Context(), w, r, ws.ID, page.ID, body.Cover)
		if !okCover {
			return
		}
		page, err = s.deps.Store.UpdatePageCoverByActor(r.Context(), ws.ID, page.ID, nextCover, p.UserID, now, p.UserID)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update page cover.", true, nil)
			return
		}
	}

	if body.Archived != nil && *body.Archived && page.ArchivedAt == nil {
		page, err = s.deps.Store.SetPageArchived(r.Context(), ws.ID, page.ID, true, p.UserID, now)
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to archive page.", true, nil)
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "page_archive", "page", page.ID, "allow", ws.ID, nil)
	}

	s.invalidatePageRender(page.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_update", "page", page.ID, "allow", ws.ID, nil)
	if s.hub != nil {
		s.hub.PublishInv(ws.ID, "page:"+page.ID, int64(page.Version), []string{"meta"}, "")
	}
	s.publishTreeInv(r.Context(), ws.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id":   ws.ID,
		"workspace_slug": ws.Slug,
		"page": map[string]any{
			"id":       page.ID,
			"version":  page.Version,
			"title":    page.Title,
			"slug":     page.Slug,
			"cover":    page.Cover,
			"archived": page.ArchivedAt != nil,
		},
	})
}

func validatePageIconInput(raw *string) (*string, bool) {
	if raw == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*raw)
	if len(trimmed) > 64 || utf8.RuneCountInString(trimmed) > 16 {
		return nil, false
	}
	return &trimmed, true
}

func (s *Server) buildPageCoverView(raw *string, wsID, pageID, shareLinkID string) view.PageCoverView {
	if raw == nil {
		return view.PageCoverView{}
	}
	pc, ok := store.ParsePageCover(*raw)
	if !ok {
		return view.PageCoverView{}
	}
	focalStep := ((pc.FocalY + 2) / 5) * 5
	if focalStep < 0 {
		focalStep = 0
	} else if focalStep > 100 {
		focalStep = 100
	}
	out := view.PageCoverView{
		HasCover: true,
		Kind:     pc.Kind,
		Value:    pc.Value,
		FileID:   pc.FileID,
		FocalY:   focalStep,
		IsLight:  pc.IsLight(),
	}
	if pc.Kind == "image" && pc.FileID != "" {
		imgURL := "/f/" + url.PathEscape(pc.FileID) + "?size=preview"
		if shareLinkID != "" && wsID != "" && pageID != "" {
			if tok, err := s.signShareMediaToken(shareMediaTokenClaims{
				WorkspaceID: wsID,
				PageID:      pageID,
				ShareLinkID: shareLinkID,
				FileID:      pc.FileID,
				ExpiresAt:   s.nowFn().UTC().Add(shareMediaTokenTTL),
			}); err == nil {
				imgURL += "&st=" + url.QueryEscape(tok)
			}
		}
		out.ImageURL = imgURL
	}
	return out
}

func (s *Server) parseAndValidateCoverPatch(ctx context.Context, w http.ResponseWriter, r *http.Request, wsID, pageID string, raw json.RawMessage) (*string, bool) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == `""` || trimmed == "{}" {
		return nil, true
	}
	var payload struct {
		Kind   string `json:"kind"`
		Value  string `json:"value"`
		FileID string `json:"file_id"`
		FocalY *int   `json:"focal_y"`
	}
	if err := json.Unmarshal(raw, &payload); err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid cover payload.", false, []FieldError{{Field: "cover", Code: "invalid"}})
		return nil, false
	}
	focalY := 50
	if payload.FocalY != nil {
		focalY = *payload.FocalY
	}
	normStr, norm, err := store.NormalizePageCover(store.PageCover{
		Kind:   payload.Kind,
		Value:  payload.Value,
		FileID: payload.FileID,
		FocalY: focalY,
	})
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Unsupported cover configuration.", false, []FieldError{{Field: "cover", Code: "invalid"}})
		return nil, false
	}
	if norm.Kind == "image" {
		rec, ferr := s.deps.Store.GetFileByID(ctx, wsID, norm.FileID)
		if ferr != nil || rec.DeletedAt != nil || rec.Status != "ready" || rec.PageID == nil || *rec.PageID != pageID || !strings.HasPrefix(rec.MIME, "image/") {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Cover image must be a ready image file uploaded to this page.", false, []FieldError{{Field: "cover", Code: "invalid_file"}})
			return nil, false
		}
	}
	return &normStr, true
}

func (s *Server) checkLeaveRestrictedAncestor(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	ws store.Workspace,
	mem store.Membership,
	page store.Page,
	userID string,
	targetParent *string,
	confirmRestrictedMove bool,
) bool {
	if page.Restricted || page.ParentPageID == nil || *page.ParentPageID == "" {
		return true
	}
	oldAnc, aerr := s.deps.Store.ListPageAncestors(ctx, ws.ID, *page.ParentPageID)
	if aerr != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to inspect ancestor permissions.", true, nil)
		return false
	}
	restrictedAncID := ""
	for _, anc := range oldAnc {
		if anc.Restricted {
			restrictedAncID = anc.ID
			break
		}
	}
	if restrictedAncID == "" {
		return true
	}
	if targetParent != nil && *targetParent != "" {
		if *targetParent == restrictedAncID {
			return true
		}
		if newAnc, nerr := s.deps.Store.ListPageAncestors(ctx, ws.ID, *targetParent); nerr == nil {
			for _, anc := range newAnc {
				if anc.ID == restrictedAncID {
					return true
				}
			}
		}
	}
	if !isWorkspaceAdmin(mem.Role) && !confirmRestrictedMove {
		s.recordAudit(ctx, r, userID, "user", "page_move", "page", page.ID, "deny", ws.ID, map[string]any{"reason": "leaving_restricted_ancestor", "restricted_ancestor_id": restrictedAncID})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Moving a page out of a restricted ancestor requires workspace admin permission or explicit confirmation.", false, nil)
		return false
	}
	return true
}

func (s *Server) handleAPIPageDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if page.DeletedAt != nil {
		checkPg := page
		checkPg.DeletedAt = nil
		checkPg.ArchivedAt = nil
		if !s.canViewPageACL(r.Context(), w, r, ws, mem, checkPg) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
			return
		}
		if !s.canDeletePageACL(r.Context(), w, r, ws, mem, checkPg) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to delete this page.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusGone, "page_deleted", "Page Deleted", "This page was already moved to trash.", false, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canDeletePageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to delete this page.", false, nil)
		return
	}

	if err := s.deps.Store.DeletePageSoft(r.Context(), ws.ID, page.ID, p.UserID, s.nowFn().UTC()); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to delete page.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_delete", "page", page.ID, "allow", ws.ID, nil)
	s.publishTreeInv(r.Context(), ws.ID)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIPageRestore(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	checkPg := page
	checkPg.DeletedAt = nil
	checkPg.ArchivedAt = nil
	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, checkPg, acl.CapDelete)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to restore this page.", false, nil)
		return
	}

	restored, err := s.deps.Store.RestorePage(r.Context(), ws.ID, page.ID, p.UserID, s.nowFn().UTC())
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to restore page.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_restore", "page", restored.ID, "allow", ws.ID, nil)
	s.publishTreeInv(r.Context(), ws.ID)
	s.publishPageACLChanged(r.Context(), ws.ID, restored.ID)
	writeJSON(w, http.StatusOK, map[string]any{
		"page": map[string]any{
			"id":      restored.ID,
			"version": restored.Version,
			"title":   restored.Title,
			"slug":    restored.Slug,
		},
	})
}

func (s *Server) handleAPIWorkspaceCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyWorkspaceCreate, p.UserID); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name string `json:"name"`
		Slug string `json:"slug"`
		Kind string `json:"kind"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	callerUser, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if uerr != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify permissions.", true, nil)
		return
	}
	if !acl.CanCreateSharedWorkspace(callerUser.OIDCTier, callerUser.OIDCIssuer != nil && callerUser.IsInstanceAdmin) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Guests cannot create workspaces.", false, nil)
		return
	}
	kind := strings.TrimSpace(body.Kind)
	if kind == "" {
		kind = "private"
	}
	if kind != "private" && kind != "shared" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Workspace kind must be private or shared.", false, []FieldError{{Field: "kind", Code: "invalid"}})
		return
	}
	if p.IsStandalone && kind == "shared" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Shared workspaces can only be created on a hosted Metis server.", false, []FieldError{{Field: "kind", Code: "unsupported_local"}})
		return
	}
	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Workspace name is required.", false, []FieldError{{Field: "name", Code: "required"}})
		return
	}
	slug := strings.TrimSpace(body.Slug)
	if slug == "" {
		slug = name
	}

	ws, err := s.deps.Store.CreateWorkspaceWithKind(r.Context(), slug, name, p.UserID, kind)
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", "Workspace slug already exists.", false, []FieldError{{Field: "slug", Code: "taken"}})
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create workspace.", true, nil)
		return
	}
	if p.SessionID != "" {
		_ = s.deps.Store.SetSessionActiveWorkspace(r.Context(), p.SessionID, ws.ID)
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_create", "workspace", ws.ID, "allow", ws.ID, map[string]any{"kind": ws.Kind})
	writeJSON(w, http.StatusCreated, map[string]any{
		"workspace": map[string]any{
			"id":   ws.ID,
			"slug": ws.Slug,
			"name": ws.Name,
			"kind": ws.Kind,
		},
	})
}

func (s *Server) handleAPISessionWorkspace(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		WorkspaceID string `json:"workspace_id"`
		Slug        string `json:"slug"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	wsID := strings.TrimSpace(body.WorkspaceID)
	if wsID == "" && strings.TrimSpace(body.Slug) != "" {
		if ws, err := s.deps.Store.GetWorkspaceBySlug(r.Context(), strings.TrimSpace(body.Slug)); err == nil {
			wsID = ws.ID
		}
	}
	if wsID == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "workspace_id is required.", false, []FieldError{{Field: "workspace_id", Code: "required"}})
		return
	}

	if _, err := s.deps.Store.GetWorkspaceMembership(r.Context(), wsID, p.UserID); err != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}

	if p.SessionID != "" {
		if err := s.deps.Store.SetSessionActiveWorkspace(r.Context(), p.SessionID, wsID); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
				return
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to switch workspace.", true, nil)
			return
		}
	}

	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIPreferencesPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}

	var incoming map[string]any
	if err := json.Unmarshal(raw, &incoming); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	patch := make(map[string]any)
	for k, v := range incoming {
		switch k {
		case "theme":
			str, ok := v.(string)
			if !ok {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid theme.", false, []FieldError{{Field: "theme", Code: "invalid"}})
				return
			}
			if store.IsValidTheme(str) {
				patch["theme"] = str
			} else {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid theme.", false, []FieldError{{Field: "theme", Code: "invalid"}})
				return
			}
		case "density":
			str, ok := v.(string)
			if !ok || !store.IsValidDensity(str) {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid density.", false, []FieldError{{Field: "density", Code: "invalid"}})
				return
			}
			patch["density"] = str
		case "width":
			str, ok := v.(string)
			if !ok || (str != "fixed" && str != "fluid") {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid width.", false, []FieldError{{Field: "width", Code: "invalid"}})
				return
			}
			patch["width"] = str
		case "sidebar_collapsed", "collapsed_sections":
			patch["collapsed_sections"] = v
		}
	}

	prefs, err := s.deps.Store.PatchUserPreferences(r.Context(), p.UserID, patch)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"prefs": map[string]any{
			"theme":              prefs.Theme,
			"density":            prefs.Density,
			"width":              prefs.Width,
			"collapsed_sections": prefs.CollapsedSections,
			"sidebar_collapsed":  prefs.CollapsedSections,
		},
	})
}

func (s *Server) handleAPIPageStatePatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Favorited *bool `json:"favorited"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	ws, mem, page, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || !s.canViewPageACL(r.Context(), w, r, ws, mem, page) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	var favAt any
	if body.Favorited != nil {
		t, err := s.deps.Store.SetPageFavorite(r.Context(), p.UserID, ws.ID, page.ID, *body.Favorited, s.nowFn().UTC())
		if err != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update favorite state.", true, nil)
			return
		}
		favAt = t
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"page": map[string]any{
			"id":           page.ID,
			"favorited_at": favAt,
		},
	})
}

func (s *Server) collectPageCollectionETagStates(ctx context.Context, workspaceID string, page store.Page, blocks []store.Block) []string {
	collIDSet := make(map[string]bool)
	var extraStates []string
	if page.Kind == "collection" && s.dbViewSvc != nil {
		if coll, err := s.dbViewSvc.GetCollectionByPageID(ctx, workspaceID, page.ID); err == nil && coll.ID != "" {
			collIDSet[coll.ID] = true
		}
	}
	if page.Kind == "row" && page.CollectionID != nil && *page.CollectionID != "" {
		collIDSet[*page.CollectionID] = true
		if s.dbViewSvc != nil {
			if coll, err := s.dbViewSvc.GetCollection(ctx, workspaceID, *page.CollectionID); err == nil && coll.PageID != "" {
				if hostPg, perr := s.deps.Store.GetPageByID(ctx, workspaceID, coll.PageID); perr == nil {
					extraStates = append(extraStates, fmt.Sprintf("host:%s:%d:%d:%s", hostPg.ID, hostPg.ACLEpoch, hostPg.UpdatedAt.UTC().UnixNano(), hostPg.Title))
				}
			}
		}
	}
	for _, b := range blocks {
		if b.Type != "database" || b.Props == "" {
			continue
		}
		var props struct {
			CollectionID string `json:"collection_id"`
		}
		if json.Unmarshal([]byte(b.Props), &props) == nil && props.CollectionID != "" {
			collIDSet[props.CollectionID] = true
		}
	}
	if len(collIDSet) == 0 && len(extraStates) == 0 {
		return nil
	}
	collIDs := make([]string, 0, len(collIDSet))
	for cid := range collIDSet {
		collIDs = append(collIDs, cid)
	}
	sort.Strings(collIDs)
	out := make([]string, 0, len(collIDs)+len(extraStates))
	for _, cid := range collIDs {
		st, err := s.deps.Store.GetCollectionETagState(ctx, workspaceID, cid)
		if err != nil {
			out = append(out, cid+":err")
		} else {
			out = append(out, cid+":"+st)
		}
	}
	sort.Strings(extraStates)
	out = append(out, extraStates...)
	return out
}

func (s *Server) computePageRenderETag(
	wctx workspaceContext,
	page store.Page,
	bundle store.PageRenderBundle,
	recentItems []view.RecentPageItem,
	collectionStates []string,
	csrfTok string,
	rawQuery string,
	isPartial bool,
	isWatching bool,
) string {
	h := sha256.New()
	writePart := func(v string) {
		_, _ = fmt.Fprintf(h, "%d:%s|", len(v), v)
	}
	writeInt := func(v int64) {
		_, _ = fmt.Fprintf(h, "%d|", v)
	}
	writeBool := func(b bool) {
		if b {
			_, _ = h.Write([]byte("1|"))
		} else {
			_, _ = h.Write([]byte("0|"))
		}
	}

	writePart(s.build)
	writePart(rawQuery)
	writeBool(isPartial)
	writeBool(isWatching)

	writePart(page.ID)
	writePart(page.Kind)
	writePart(page.Title)
	writePart(page.Slug)
	writePart(ptrString(page.Icon))
	writePart(ptrString(page.ParentPageID))
	writePart(ptrString(page.CollectionID))
	writeInt(int64(page.Version))
	writeInt(int64(page.ACLEpoch))
	writeInt(page.UpdatedAt.UTC().UnixNano())
	writeBool(page.EditProtected)
	writeBool(page.ProtectManagers)
	writeBool(page.ArchivedAt != nil)
	writeBool(page.Restricted)
	writePart(ptrString(page.GeneralRole))

	writePart(wctx.ws.ID)
	writePart(wctx.ws.Slug)
	writePart(wctx.ws.Name)
	writePart(wctx.ws.Plan)
	writePart(wctx.ws.Kind)
	writeInt(int64(wctx.ws.ACLEpoch))
	writePart(wctx.ws.Settings)

	writePart(wctx.mem.ID)
	writePart(wctx.mem.Role)

	writePart(wctx.principal.UserID)
	writePart(wctx.principal.SessionID)
	writePart(wctx.principal.DisplayName)
	if csrfTok != "" {
		csrfHash := sha256.Sum256([]byte(csrfTok))
		writePart(fmt.Sprintf("%x", csrfHash[:]))
	}
	writePart(wctx.prefs.Theme)
	writePart(wctx.prefs.Density)
	writePart(wctx.prefs.Width)
	prefKeys := make([]string, 0, len(wctx.prefs.CollapsedSections))
	for k := range wctx.prefs.CollapsedSections {
		prefKeys = append(prefKeys, k)
	}
	sort.Strings(prefKeys)
	for _, k := range prefKeys {
		writePart(k)
		writeBool(wctx.prefs.CollapsedSections[k])
	}

	for _, ws := range wctx.workspaces {
		writePart(ws.ID)
		writePart(ws.Slug)
		writePart(ws.Name)
		writePart(ws.Kind)
	}

	writeBool(wctx.sidebarHasMoreRoots)
	writeInt(int64(wctx.sidebarNextRootsOffset))
	writeInt(int64(len(wctx.sidebarPages)))
	for _, sp := range wctx.sidebarPages {
		writePart(sp.ID)
		writePart(ptrString(sp.ParentPageID))
		writePart(sp.Title)
		writePart(ptrString(sp.Icon))
		writePart(sp.OrderKey)
		writeBool(wctx.sidebarHasChildren[sp.ID])
		writeInt(int64(wctx.sidebarChildCounts[sp.ID]))
		writeBool(wctx.sidebarHasMoreByParent[sp.ID])
		writeInt(int64(wctx.sidebarNextOffsetByParent[sp.ID]))
	}

	writeInt(int64(bundle.TotalBlocks))
	var maxBlockVer int64
	for _, b := range bundle.Blocks {
		if b.Version > maxBlockVer {
			maxBlockVer = b.Version
		}
		writePart(b.ID)
		writePart(b.Type)
		writeInt(b.Version)
		writeInt(b.UpdatedAt.UTC().UnixNano())
		writeBool(b.DeletedAt != nil)
	}
	writeInt(maxBlockVer)

	writeInt(int64(len(bundle.Threads)))
	for _, th := range bundle.Threads {
		writePart(th.ID)
		writePart(th.Status)
		writeInt(th.UpdatedAt.UTC().UnixNano())
		writeBool(th.DeletedAt != nil)
	}

	writeInt(int64(len(bundle.Comments)))
	for _, cm := range bundle.Comments {
		writePart(cm.ID)
		if cm.EditedAt != nil {
			writeInt(cm.EditedAt.UTC().UnixNano())
		} else {
			writeInt(cm.CreatedAt.UTC().UnixNano())
		}
		if cm.DeletedAt != nil {
			writeInt(cm.DeletedAt.UTC().UnixNano())
		} else {
			writeInt(0)
		}
	}
	if len(bundle.CommentReactions) > 0 {
		rxCommentIDs := make([]string, 0, len(bundle.CommentReactions))
		for cid := range bundle.CommentReactions {
			rxCommentIDs = append(rxCommentIDs, cid)
		}
		sort.Strings(rxCommentIDs)
		for _, cid := range rxCommentIDs {
			writePart(cid)
			for _, rx := range bundle.CommentReactions[cid] {
				writePart(rx.ID)
				writePart(rx.Emoji)
				writePart(rx.UserID)
			}
		}
	}

	writeInt(int64(len(bundle.Backlinks)))
	for _, bl := range bundle.Backlinks {
		writePart(bl.SourcePageID)
		writePart(bl.BlockID)
		writeInt(bl.UpdatedAt.UTC().UnixNano())
	}

	writeInt(int64(len(bundle.PageACLs)))
	for _, pa := range bundle.PageACLs {
		writePart(pa.UserID)
		writePart(pa.Role)
		writeInt(pa.UpdatedAt.UTC().UnixNano())
	}

	writeInt(int64(bundle.UnreadCount))

	for _, cs := range collectionStates {
		writePart(cs)
	}

	writeInt(int64(len(recentItems)))
	for _, rp := range recentItems {
		writePart(rp.ID)
		writePart(rp.Title)
		writePart(rp.Icon)
	}

	favIDs := make([]string, 0, len(bundle.FavoriteIDs))
	for fid := range bundle.FavoriteIDs {
		favIDs = append(favIDs, fid)
	}
	sort.Strings(favIDs)
	for _, fid := range favIDs {
		writePart(fid)
	}

	for _, l := range bundle.Leases {
		writePart(l.ID)
		writePart(l.BlockID)
		writePart(l.HolderID)
	}

	for _, sl := range bundle.ShareLinks {
		writePart(sl.ID)
		writePart(sl.Kind)
		writePart(sl.Slug)
		writeBool(sl.AllowIndex)
		writeBool(sl.RevokedAt != nil)
	}

	sum := h.Sum(nil)
	return fmt.Sprintf(`"p%d-%x"`, page.Version, sum[:8])
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
