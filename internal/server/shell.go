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
	ws            store.Workspace
	workspaces    []store.Workspace
	mem           store.Membership
	prefs         store.UserPreferences
	principal     auth.Principal
	teamspaces    []store.Teamspace
	sidebarPages  []store.Page
	aclSnap       *store.UserWorkspaceACLSnapshot
	emailVerified bool
	unreadCount   *int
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

	return workspaceContext{
		ws:            bundle.Workspace,
		workspaces:    bundle.Workspaces,
		mem:           bundle.Membership,
		prefs:         bundle.Prefs,
		principal:     p,
		teamspaces:    bundle.Teamspaces,
		sidebarPages:  bundle.SidebarPages,
		aclSnap:       &snap,
		emailVerified: bundle.EmailVerified,
	}, true
}

func (s *Server) buildShellData(
	ctx context.Context,
	w http.ResponseWriter,
	r *http.Request,
	wctx workspaceContext,
	screen, title, activePageID string,
	crumbs []view.Breadcrumb,
	pageDetail *view.PageDetail,
	teamspaces []store.Teamspace,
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
	if theme != "light" && theme != "dark" && theme != "system" {
		theme = "system"
	}
	resolvedTheme := theme
	density := wctx.prefs.Density
	if density != "tight" {
		density = "compact"
	}
	width := wctx.prefs.Width
	if width != "fluid" {
		width = "fixed"
	}

	collapsed := view.SidebarCollapseState{
		Favorites:  wctx.prefs.CollapsedSections["favorites"],
		Teamspaces: wctx.prefs.CollapsedSections["teamspaces"],
		Private:    wctx.prefs.CollapsedSections["private"],
	}

	wsSummaries := make([]view.WorkspaceSummary, 0, len(wctx.workspaces))
	var activeWSSummary view.WorkspaceSummary
	for _, ws := range wctx.workspaces {
		role := ""
		if ws.ID == wctx.ws.ID {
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
			IsActive: ws.ID == wctx.ws.ID,
		}
		wsSummaries = append(wsSummaries, summary)
		if summary.IsActive {
			activeWSSummary = summary
		}
	}

	favSet := make(map[string]bool, len(favoriteSummaries))
	favNav := make([]view.NavPage, 0, len(favoriteSummaries))
	for _, f := range favoriteSummaries {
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

	pageByID := make(map[string]store.Page, len(sidebarPages))
	for _, sp := range sidebarPages {
		pageByID[sp.ID] = sp
	}
	evalCtx := ctx
	if aclBatchFromContext(evalCtx) == nil && wctx.aclSnap != nil {
		evalCtx = withACLBatchContext(evalCtx, wctx.aclSnap, pageByID)
	}

	visibleSidebar := make([]store.Page, 0, len(sidebarPages))
	for _, sp := range sidebarPages {
		if s.canViewPageACL(evalCtx, nil, nil, wctx.ws, wctx.mem, sp) {
			visibleSidebar = append(visibleSidebar, sp)
		}
	}
	navTeamspaces, privateNav := buildSidebarTrees(teamspaces, visibleSidebar, favSet, activePageID)
	if len(wctx.prefs.FavoriteTeamspaces) > 0 {
		favTS := make(map[string]bool, len(wctx.prefs.FavoriteTeamspaces))
		for _, id := range wctx.prefs.FavoriteTeamspaces {
			favTS[id] = true
		}
		for i := range navTeamspaces {
			navTeamspaces[i].IsFavorited = favTS[navTeamspaces[i].ID]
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
	canShare := false
	canEdit := false
	pageEditProtected := false
	pageProtectManagers := false
	if pageDetail != nil && !pageDetail.AccessDenied {
		showPageControls = true
		pageVersion = pageDetail.Version
		isPageFavorited = pageDetail.IsFavorited
		canShare = pageDetail.CanShare
		canEdit = pageDetail.CanEdit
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

	qfTeamspace := ""
	qfTeamspaceSlug := ""
	qfTeamspaceActive := false
	newPageTeamspaceID := ""
	newPageParentPageID := ""
	if activePageID != "" {
		if sp, ok := pageByID[activePageID]; ok {
			if sp.TeamspaceID != nil && *sp.TeamspaceID != "" {
				newPageTeamspaceID = *sp.TeamspaceID
				for _, ts := range teamspaces {
					if ts.ID == *sp.TeamspaceID {
						qfTeamspace = ts.Name
						qfTeamspaceSlug = ts.Slug
						qfTeamspaceActive = true
						break
					}
				}
			}
			if sp.Kind != "row" && sp.Depth < store.MaxPageDepth {
				newPageParentPageID = sp.ID
			}
		} else if pageDetail != nil && pageDetail.TeamspaceID != "" {
			newPageTeamspaceID = pageDetail.TeamspaceID
		}
	}
	if qfTeamspace == "" && len(teamspaces) > 0 {
		qfTeamspace = teamspaces[0].Name
		qfTeamspaceSlug = teamspaces[0].Slug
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

	return view.ShellData{
		Title:                    title,
		Screen:                   screen,
		Theme:                    theme,
		ResolvedTheme:            resolvedTheme,
		Density:                  density,
		Width:                    width,
		TightDensityFlag:         true,
		CSRFToken:                csrfTok,
		Workspace:                activeWSSummary,
		Workspaces:               wsSummaries,
		User:                     userSummary,
		InboxUnreadCount:         unreadCount,
		ActivePageID:             activePageID,
		NewPageTeamspaceID:       newPageTeamspaceID,
		NewPageParentPageID:      newPageParentPageID,
		QuickFindTeamspace:       qfTeamspace,
		QuickFindTeamspaceSlug:   qfTeamspaceSlug,
		QuickFindTeamspaceActive: qfTeamspaceActive,
		Breadcrumbs:              crumbs,
		Favorites:                favNav,
		Pages:                    buildWorkspacePageTree(visibleSidebar, favSet, activePageID),
		Teamspaces:               navTeamspaces,
		PrivatePages:             privateNav,
		SidebarCollapsed:         collapsed,
		ShowPageControls:         showPageControls,
		IsPageFavorited:          isPageFavorited,
		IsPagePinned:             isPagePinned,
		PageID:                   activePageID,
		CanShare:                 canShare,
		CanEdit:                  canEdit,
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
			ActiveTeamspaceID:  newPageTeamspaceID,
			ActiveParentPageID: newPageParentPageID,
			PageVersion:        pageVersion,
			Theme:              theme,
			Density:            density,
			Width:              width,
			SidebarCollapsed:   collapsed,
			IsStandalone:       wctx.principal.IsStandalone,
			CanCreatePages:     canCreatePages,
			CanPin:             canPin,
			PinnedPageIDs:      pinnedIDs,
		},
	}
}

func buildSidebarTrees(teamspaces []store.Teamspace, pages []store.Page, favSet map[string]bool, activePageID string) ([]view.NavTeamspace, []view.NavPage) {
	tsByID := make(map[string]store.Teamspace, len(teamspaces))
	for _, ts := range teamspaces {
		tsByID[ts.ID] = ts
	}

	byParent := make(map[string][]store.Page)
	var rootTeamspacePages = make(map[string][]store.Page)
	var rootPrivatePages []store.Page

	pageExists := make(map[string]bool, len(pages))
	for _, p := range pages {
		pageExists[p.ID] = true
	}

	for _, p := range pages {
		if p.ParentPageID != nil && *p.ParentPageID != "" && pageExists[*p.ParentPageID] {
			byParent[*p.ParentPageID] = append(byParent[*p.ParentPageID], p)
			continue
		}
		if p.OwnerMemberID != nil && *p.OwnerMemberID != "" {
			rootPrivatePages = append(rootPrivatePages, p)
			continue
		}
		if p.TeamspaceID != nil && *p.TeamspaceID != "" {
			rootTeamspacePages[*p.TeamspaceID] = append(rootTeamspacePages[*p.TeamspaceID], p)
		}
	}

	var buildBranch func(p store.Page, tsSlug string) view.NavPage
	buildBranch = func(p store.Page, tsSlug string) view.NavPage {
		np := view.NavPage{
			ID:            p.ID,
			Title:         fallbackTitle(p.Title),
			Slug:          p.Slug,
			Icon:          ptrString(p.Icon),
			TeamspaceID:   ptrString(p.TeamspaceID),
			TeamspaceSlug: tsSlug,
			ParentPageID:  ptrString(p.ParentPageID),
			IsFavorited:   favSet[p.ID],
			IsActive:      p.ID == activePageID,
		}
		for _, child := range byParent[p.ID] {
			np.Children = append(np.Children, buildBranch(child, tsSlug))
		}
		return np
	}

	navTS := make([]view.NavTeamspace, 0, len(teamspaces))
	for _, ts := range teamspaces {
		if ts.ArchivedAt != nil {
			continue
		}
		nts := view.NavTeamspace{
			ID:    ts.ID,
			Name:  ts.Name,
			Slug:  ts.Slug,
			Color: ts.Color,
			Icon:  ptrString(ts.Icon),
		}
		for _, p := range rootTeamspacePages[ts.ID] {
			branch := buildBranch(p, ts.Slug)
			if branchContainsActive(branch) {
				nts.IsActive = true
			}
			nts.Pages = append(nts.Pages, branch)
		}
		navTS = append(navTS, nts)
	}

	navPriv := make([]view.NavPage, 0, len(rootPrivatePages))
	for _, p := range rootPrivatePages {
		navPriv = append(navPriv, buildBranch(p, ""))
	}
	return navTS, navPriv
}

func buildWorkspacePageTree(pages []store.Page, favSet map[string]bool, activePageID string) []view.NavPage {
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
		return np
	}
	out := make([]view.NavPage, 0, len(roots))
	for _, r := range roots {
		out = append(out, buildBranch(r))
	}
	return out
}

func branchContainsActive(np view.NavPage) bool {
	if np.IsActive {
		return true
	}
	for _, c := range np.Children {
		if branchContainsActive(c) {
			return true
		}
	}
	return false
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
