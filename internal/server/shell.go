package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

type workspaceContext struct {
	ws                        store.Workspace
	workspaces                []store.Workspace
	wsRoles                   map[string]string
	mem                       store.Membership
	prefs                     store.UserPreferences
	principal                 auth.Principal
	sidebarPages              []store.Page
	sidebarTruncated          bool
	sidebarHasChildren        map[string]bool
	sidebarChildCounts        map[string]int
	sidebarHasMoreByParent    map[string]bool
	sidebarNextOffsetByParent map[string]int
	sidebarHasMoreRoots       bool
	sidebarNextRootsOffset    int
	aclSnap                   *store.UserWorkspaceACLSnapshot
	emailVerified             bool
	unreadCount               *int
}

type preloadedWSBundleKey struct{}

func withPreloadedWorkspaceBundle(ctx context.Context, slug string, bundle store.WorkspaceBundle) context.Context {
	return context.WithValue(ctx, preloadedWSBundleKey{}, struct {
		slug   string
		bundle store.WorkspaceBundle
	}{slug: slug, bundle: bundle})
}

func preloadedWorkspaceBundle(ctx context.Context, slug string) (store.WorkspaceBundle, bool) {
	v, ok := ctx.Value(preloadedWSBundleKey{}).(struct {
		slug   string
		bundle store.WorkspaceBundle
	})
	if !ok || v.slug != slug {
		return store.WorkspaceBundle{}, false
	}
	return v.bundle, true
}

func (s *Server) resolveWorkspace(w http.ResponseWriter, r *http.Request) (workspaceContext, bool) {
	p, ok := auth.PrincipalFromContext(r.Context())
	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		s.denyUnauthorized(w, r)
		return workspaceContext{}, false
	}

	wsSlug := strings.TrimSpace(r.PathValue("ws"))
	if wsSlug == "" {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false)
		return workspaceContext{}, false
	}

	bundle, cached := preloadedWorkspaceBundle(r.Context(), wsSlug)
	if !cached {
		var err error
		bundle, err = s.deps.Store.ResolveWorkspaceBundle(r.Context(), p.UserID, wsSlug)
		if errors.Is(err, store.ErrNotFound) {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false)
			return workspaceContext{}, false
		}
		if err != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true)
			return workspaceContext{}, false
		}
	}

	if p.IsStandalone && bundle.DisplayName != "" {
		p.DisplayName = bundle.DisplayName
	}

	p.WorkspaceID = bundle.Workspace.ID
	p.WorkspaceRole = bundle.Membership.Role
	p.IsWorkspaceMember = true
	snap := bundle.ACLSnapshot

	if r.Method == http.MethodGet &&
		strings.HasPrefix(r.URL.Path, "/w/") &&
		strings.HasSuffix(r.URL.Path, "/home") &&
		r.Header.Get("X-Metis-Fragment") == "" &&
		(bundle.Prefs.LastWorkspaceConnID != "" || bundle.Prefs.LastWorkspaceSlug != bundle.Workspace.Slug) {
		s.recordLastWorkspace(r.Context(), p.UserID, "", bundle.Workspace.Slug)
	}

	return workspaceContext{
		ws:               bundle.Workspace,
		workspaces:       bundle.Workspaces,
		wsRoles:          bundle.WorkspaceRoles,
		mem:              bundle.Membership,
		prefs:            bundle.Prefs,
		principal:        p,
		sidebarPages:     bundle.SidebarPages,
		sidebarTruncated: bundle.SidebarTruncated,
		aclSnap:          &snap,
		emailVerified:    bundle.EmailVerified,
	}, true
}

// ensureSidebarWindow replaces the inline sidebar list with a bounded window of root pages
// plus the active page's ancestor chain when the workspace exceeds DefaultSidebarInlineLimit.
func (s *Server) ensureSidebarWindow(ctx context.Context, wctx *workspaceContext, activePageID string) error {
	if wctx == nil || !wctx.sidebarTruncated {
		return nil
	}
	win, err := s.deps.Store.ListSidebarWindow(ctx, wctx.ws.ID, wctx.principal.UserID, activePageID, store.DefaultSidebarWindowPerParent)
	if err != nil {
		return err
	}
	wctx.sidebarPages = win.Pages
	wctx.sidebarHasChildren = win.HasChildren
	wctx.sidebarChildCounts = win.ChildCounts
	wctx.sidebarHasMoreByParent = win.HasMoreByParent
	wctx.sidebarNextOffsetByParent = win.NextOffsetByParent
	wctx.sidebarHasMoreRoots = win.HasMoreRoots
	wctx.sidebarNextRootsOffset = win.NextRootsOffset
	return nil
}

func (s *Server) buildShellData(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	wctx workspaceContext,
	screen, title, activePageID string,
	crumbs []view.Breadcrumb,
	pageDetail *view.PageDetail,
	sidebarPages []store.Page,
	favoriteSummaries []store.PageSummary,
) view.ShellData {
	csrfTok := ""
	if wctx.principal.IsStandalone {
		csrfTok, _ = auth.GenerateCSRFToken(s.secretKey, wctx.principal.UserID)
	} else {
		csrfTok = s.ensureCSRFCookie(w, r, wctx.principal.SessionID)
	}

	theme := wctx.prefs.Theme
	if !store.IsValidTheme(theme) {
		theme = "system"
	}
	resolvedTheme := theme
	themeTone := store.ThemeTone(theme)
	density := wctx.prefs.Density
	if !store.IsValidDensity(density) {
		density = "compact"
	}
	width := wctx.prefs.Width
	if width != "fluid" {
		width = "fixed"
	}

	collapsed := view.SidebarCollapseState{
		Favorites: wctx.prefs.CollapsedSections["favorites"],
		Private:   wctx.prefs.CollapsedSections["private"],
	}

	wsSummaries := make([]view.WorkspaceSummary, 0, len(wctx.workspaces))
	var activeWSSummary view.WorkspaceSummary
	for _, ws := range wctx.workspaces {
		role := wctx.wsRoles[ws.ID]
		if ws.ID == wctx.ws.ID && role == "" {
			role = wctx.mem.Role
		}
		summary := view.WorkspaceSummary{
			ID:       ws.ID,
			Slug:     ws.Slug,
			Name:     ws.Name,
			Plan:     ws.Plan,
			Kind:     ws.Kind,
			Initials: initialsOf(ws.Name),
			Role:     role,
			CanWrite: role == "owner" || role == "admin" || role == "member",
			IsActive: ws.ID == wctx.ws.ID,
		}
		wsSummaries = append(wsSummaries, summary)
		if summary.IsActive {
			activeWSSummary = summary
		}
	}

	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	evalCtx := ctx
	if aclBatchFromContext(evalCtx) == nil && wctx.aclSnap != nil {
		evalCtx = withACLBatchContext(evalCtx, wctx.aclSnap, pageByID)
	}

	favSet := make(map[string]bool, len(favoriteSummaries))
	favNav := make([]view.NavPage, 0, len(favoriteSummaries))
	for _, f := range favoriteSummaries {
		fp, ok := pageByID[f.ID]
		if !ok {
			if loaded, lerr := s.deps.Store.GetPageByID(evalCtx, wctx.ws.ID, f.ID); lerr == nil {
				fp = loaded
				ok = true
			}
		}
		if !ok || fp.DeletedAt != nil || fp.ArchivedAt != nil || !s.canViewPageACL(evalCtx, nil, nil, wctx.ws, wctx.mem, fp) {
			continue
		}
		favSet[f.ID] = true
		favNav = append(favNav, view.NavPage{
			ID:          f.ID,
			Title:       fallbackTitle(f.Title),
			Slug:        f.Slug,
			Icon:        ptrString(f.Icon),
			IsFavorited: true,
			IsActive:    f.ID == activePageID,
		})
	}

	visibleSidebar := make([]store.Page, 0, len(sidebarPages))
	for _, sp := range sidebarPages {
		if s.canViewPageACL(evalCtx, nil, nil, wctx.ws, wctx.mem, sp) {
			visibleSidebar = append(visibleSidebar, sp)
		}
	}
	unreadCount := 0
	if wctx.unreadCount != nil {
		unreadCount = *wctx.unreadCount
	} else if s.notifySvc != nil {
		if cnt, uerr := s.notifySvc.UnreadCount(ctx, wctx.ws.ID, wctx.principal.UserID); uerr == nil {
			unreadCount = cnt
		}
	}

	pageVersion := 0
	showPageControls := false
	isPageFavorited := false
	isPageWatching := false
	isPageArchived := false
	canShare := false
	canEdit := false
	canArchive := false
	pageEditProtected := false
	pageProtectManagers := false
	if pageDetail != nil && !pageDetail.AccessDenied {
		showPageControls = true
		pageVersion = pageDetail.Version
		isPageFavorited = pageDetail.IsFavorited
		isPageWatching = pageDetail.IsWatching
		isPageArchived = pageDetail.IsArchived
		canShare = pageDetail.CanShare
		canEdit = pageDetail.CanEdit
		canArchive = pageDetail.CanArchive
		pageEditProtected = pageDetail.EditProtected
		pageProtectManagers = pageDetail.ProtectManagers
	}
	canToggleProtection := acl.CanTogglePageProtection(acl.Role(wctx.mem.Role))
	canToggleProtectManagers := acl.CanToggleProtectManagers(acl.Role(wctx.mem.Role))

	userSummary := view.UserSummary{
		ID:            wctx.principal.UserID,
		Email:         wctx.principal.Email,
		EmailVerified: wctx.emailVerified || wctx.principal.IsStandalone,
		DisplayName:   wctx.principal.DisplayName,
		FirstName:     firstNameOf(wctx.principal.DisplayName),
		Initials:      initialsOf(wctx.principal.DisplayName),
		AvatarColor:   "av-l",
		Timezone:      "UTC",
		Role:          wctx.principal.Role,
		IsStandalone:  wctx.principal.IsStandalone,
	}

	newPageParentPageID := ""
	pageParentID := ""
	if activePageID != "" {
		if sp, ok := pageByID[activePageID]; ok {
			if sp.Kind != "row" && sp.Depth < store.MaxPageDepth {
				newPageParentPageID = sp.ID
			}
			if sp.Kind != "row" && sp.ParentPageID != nil && *sp.ParentPageID != "" {
				pageParentID = *sp.ParentPageID
			}
		}
	}

	pinnedIDs := workspacePinnedPageIDs(wctx.ws.Settings)
	isPagePinned := false
	if activePageID != "" {
		for _, pid := range pinnedIDs {
			if pid == activePageID {
				isPagePinned = true
				break
			}
		}
	}

	canCreatePages := wctx.mem.Role == "owner" || wctx.mem.Role == "admin" || wctx.mem.Role == "member"
	canPin := isWorkspaceAdmin(wctx.mem.Role)
	var watchedIDs []string
	if s != nil && s.deps.Store != nil && wctx.ws.ID != "" && wctx.principal.UserID != "" {
		watchedIDs, _ = s.deps.Store.ListUserWatchedPageIDs(ctx, wctx.ws.ID, wctx.principal.UserID)
	}

	pageTree := buildWorkspacePageTree(visibleSidebar, favSet, activePageID, wctx.sidebarHasChildren, wctx.sidebarChildCounts, wctx.sidebarHasMoreByParent, wctx.sidebarNextOffsetByParent)
	softNavAncestors := extractActiveNavBranches(pageTree, activePageID)

	return view.ShellData{
		Title:                    title,
		Screen:                   screen,
		Theme:                    theme,
		ResolvedTheme:            resolvedTheme,
		ThemeTone:                themeTone,
		Density:                  density,
		Width:                    width,
		TightDensityFlag:         true,
		CSRFToken:                csrfTok,
		Workspace:                activeWSSummary,
		Workspaces:               wsSummaries,
		User:                     userSummary,
		InboxUnreadCount:         unreadCount,
		ActivePageID:             activePageID,
		NewPageParentPageID:      newPageParentPageID,
		Breadcrumbs:              crumbs,
		Favorites:                favNav,
		Pages:                    pageTree,
		SoftNavAncestors:         softNavAncestors,
		SidebarWindowed:          wctx.sidebarTruncated,
		HasMorePages:             wctx.sidebarHasMoreRoots,
		NextPagesOffset:          wctx.sidebarNextRootsOffset,
		SidebarCollapsed:         collapsed,
		ShowPageControls:         showPageControls,
		IsPageFavorited:          isPageFavorited,
		IsPageWatching:           isPageWatching,
		IsPageArchived:           isPageArchived,
		IsPagePinned:             isPagePinned,
		PageID:                   activePageID,
		CanShare:                 canShare,
		CanEdit:                  canEdit,
		CanArchive:               canArchive,
		CanToggleProtection:      canToggleProtection,
		CanToggleProtectManagers: canToggleProtectManagers,
		PageEditProtected:        pageEditProtected,
		PageProtectManagers:      pageProtectManagers,
		Bootstrap: view.BootstrapData{
			WorkspaceID:        wctx.ws.ID,
			WorkspaceSlug:      wctx.ws.Slug,
			UserID:             wctx.principal.UserID,
			Screen:             screen,
			PageID:             activePageID,
			ActiveParentPageID: newPageParentPageID,
			PageParentID:       pageParentID,
			PageVersion:        pageVersion,
			Theme:              theme,
			Density:            density,
			Width:              width,
			SidebarCollapsed:   collapsed,
			IsStandalone:       wctx.principal.IsStandalone,
			CanCreatePages:     canCreatePages,
			CanPin:             canPin,
			PinnedPageIDs:      pinnedIDs,
			WatchedPageIDs:     watchedIDs,
		},
	}
}

func buildWorkspacePageTree(
	pages []store.Page,
	favSet map[string]bool,
	activePageID string,
	hasChildren map[string]bool,
	childCounts map[string]int,
	hasMoreByParent map[string]bool,
	nextOffsetByParent map[string]int,
) []view.NavPage {
	byParent := make(map[string][]store.Page)
	pageExists := make(map[string]bool, len(pages))
	for _, p := range pages {
		pageExists[p.ID] = true
	}
	var roots []store.Page
	for _, p := range pages {
		if p.ParentPageID != nil && *p.ParentPageID != "" && pageExists[*p.ParentPageID] {
			byParent[*p.ParentPageID] = append(byParent[*p.ParentPageID], p)
			continue
		}
		roots = append(roots, p)
	}
	var buildBranch func(p store.Page) view.NavPage
	buildBranch = func(p store.Page) view.NavPage {
		np := view.NavPage{
			ID:           p.ID,
			Title:        fallbackTitle(p.Title),
			Slug:         p.Slug,
			Icon:         ptrString(p.Icon),
			ParentPageID: ptrString(p.ParentPageID),
			IsFavorited:  favSet[p.ID],
			IsActive:     p.ID == activePageID,
		}
		for _, child := range byParent[p.ID] {
			np.Children = append(np.Children, buildBranch(child))
		}
		np.ChildCount = childCounts[p.ID]
		if len(np.Children) > np.ChildCount {
			np.ChildCount = len(np.Children)
		}
		np.HasChildren = np.ChildCount > 0 || hasChildren[p.ID]
		np.HasMoreChildren = hasMoreByParent[p.ID]
		np.NextChildrenOffset = nextOffsetByParent[p.ID]
		return np
	}
	out := make([]view.NavPage, 0, len(roots))
	for _, r := range roots {
		out = append(out, buildBranch(r))
	}
	return out
}

func extractActiveNavBranches(pages []view.NavPage, activePageID string) []view.NavPage {
	if activePageID == "" || len(pages) == 0 {
		return nil
	}
	var containsActive func(np view.NavPage) bool
	containsActive = func(np view.NavPage) bool {
		if np.ID == activePageID {
			return true
		}
		for _, ch := range np.Children {
			if containsActive(ch) {
				return true
			}
		}
		return false
	}
	var out []view.NavPage
	for _, p := range pages {
		if containsActive(p) {
			out = append(out, p)
		}
	}
	return out
}

func (s *Server) recordLastWorkspace(ctx context.Context, userID, connID, slug string) {
	if s == nil || s.deps.Store == nil || userID == "" || slug == "" {
		return
	}
	_ = s.deps.Store.SetLastWorkspace(ctx, userID, connID, slug)
}

func isWorkspaceAdmin(role string) bool {
	return role == "owner" || role == "admin"
}

func (s *Server) resolveAccessiblePage(ctx context.Context, userID, pageID string) (store.Workspace, store.Membership, store.Page, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Page{}, err
	}
	for _, ws := range workspaces {
		page, err := s.deps.Store.GetPageByID(ctx, ws.ID, pageID)
		if errors.Is(err, store.ErrNotFound) {
			continue
		}
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Page{}, err
		}
		mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
		if err != nil {
			return store.Workspace{}, store.Membership{}, store.Page{}, err
		}
		return ws, mem, page, nil
	}
	return store.Workspace{}, store.Membership{}, store.Page{}, store.ErrNotFound
}

func (s *Server) canUserViewPage(ctx context.Context, workspaceID, pageID, userID string) bool {
	if s == nil || s.deps.Store == nil || workspaceID == "" || pageID == "" || userID == "" {
		return false
	}
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, workspaceID)
	if err != nil || ws.DeletedAt != nil {
		return false
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(ctx, workspaceID, userID)
	if err != nil {
		return false
	}
	pg, err := s.deps.Store.GetPageByID(ctx, workspaceID, pageID)
	if err != nil || pg.DeletedAt != nil {
		return false
	}
	return s.canViewPageACL(ctx, nil, nil, ws, mem, pg)
}

func workspaceTimezoneFromSettings(settings string) string {
	if strings.TrimSpace(settings) == "" {
		return "UTC"
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(settings), &m); err != nil {
		return "UTC"
	}
	if tz, ok := m["timezone"].(string); ok && tz != "" {
		return tz
	}
	return "UTC"
}

func updateWorkspaceSettingsTimezone(existingSettings, tz string) string {
	m := make(map[string]any)
	if strings.TrimSpace(existingSettings) != "" {
		_ = json.Unmarshal([]byte(existingSettings), &m)
	}
	if strings.TrimSpace(tz) != "" {
		m["timezone"] = strings.TrimSpace(tz)
	}
	b, err := json.Marshal(m)
	if err != nil {
		return existingSettings
	}
	return string(b)
}

func workspacePinnedPageIDs(settings string) []string {
	if strings.TrimSpace(settings) == "" {
		return nil
	}
	var m struct {
		PinnedPageIDs []string `json:"pinned_page_ids"`
	}
	if err := json.Unmarshal([]byte(settings), &m); err != nil {
		return nil
	}
	out := make([]string, 0, len(m.PinnedPageIDs))
	seen := make(map[string]bool, len(m.PinnedPageIDs))
	for _, id := range m.PinnedPageIDs {
		id = strings.TrimSpace(id)
		if id != "" && !seen[id] {
			seen[id] = true
			out = append(out, id)
		}
	}
	return out
}

func updateWorkspacePinnedPageIDs(existingSettings string, ids []string) string {
	m := make(map[string]any)
	if strings.TrimSpace(existingSettings) != "" {
		_ = json.Unmarshal([]byte(existingSettings), &m)
	}
	m["pinned_page_ids"] = ids
	b, err := json.Marshal(m)
	if err != nil {
		return existingSettings
	}
	return string(b)
}

func fallbackTitle(t string) string {
	if strings.TrimSpace(t) == "" {
		return "Untitled"
	}
	return t
}

func ptrString(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

func firstNameOf(name string) string {
	trimmed := strings.TrimSpace(name)
	if trimmed == "" {
		return "there"
	}
	if idx := strings.IndexByte(trimmed, ' '); idx > 0 {
		return trimmed[:idx]
	}
	return trimmed
}

func initialsOf(name string) string {
	fields := strings.Fields(strings.TrimSpace(name))
	if len(fields) == 0 {
		return "M"
	}
	if len(fields) == 1 {
		r := []rune(fields[0])
		return strings.ToUpper(string(r[0]))
	}
	r1 := []rune(fields[0])
	r2 := []rune(fields[len(fields)-1])
	return strings.ToUpper(string(r1[0]) + string(r2[0]))
}

func greetingForTime(now time.Time, displayName string) string {
	first := firstNameOf(displayName)
	h := now.Hour()
	switch {
	case h < 12:
		return "Good morning, " + first
	case h < 17:
		return "Good afternoon, " + first
	default:
		return "Good evening, " + first
	}
}

func formatRelativeTime(now, target time.Time) string {
	if target.IsZero() {
		return "Just now"
	}
	d := now.Sub(target)
	switch {
	case d < time.Minute:
		return "Just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 48*time.Hour:
		return "Yesterday"
	default:
		return target.Format("Jan 2")
	}
}

func maskSessionIP(ip *string) string {
	if ip == nil || strings.TrimSpace(*ip) == "" {
		return "—"
	}
	masked := audit.TruncateIP(*ip)
	if masked == "" {
		return "—"
	}
	return masked
}

func standardTimezones(current string) []view.TimezoneOption {
	base := []view.TimezoneOption{
		{Value: "UTC", Label: "UTC"},
		{Value: "America/New_York", Label: "America/New_York"},
		{Value: "America/Chicago", Label: "America/Chicago"},
		{Value: "America/Denver", Label: "America/Denver"},
		{Value: "America/Los_Angeles", Label: "America/Los_Angeles"},
		{Value: "Europe/London", Label: "Europe/London"},
		{Value: "Europe/Berlin", Label: "Europe/Berlin"},
		{Value: "Asia/Tokyo", Label: "Asia/Tokyo"},
	}
	if current == "" {
		return base
	}
	for _, opt := range base {
		if opt.Value == current {
			return base
		}
	}
	return append([]view.TimezoneOption{{Value: current, Label: current}}, base...)
}
