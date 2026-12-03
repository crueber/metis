package server

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) handleSettingsRedirect(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug), http.StatusFound)
}

func (s *Server) handleSettingsAccountGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	s.renderSettingsAccount(w, r, wctx, http.StatusOK, "account", settingsNoticeFromQuery(r), "")
}

func (s *Server) handleSettingsServersGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Hosted Servers", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_servers", "Hosted Servers", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, http.StatusOK, "settings_servers", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "servers",
		CanManageWorkspace: isWorkspaceAdmin(wctx.mem.Role),
		Notice:             settingsNoticeFromQuery(r),
	})
}

func (s *Server) handleSettingsMCPGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	isLocal := wctx.principal.IsStandalone
	accessSummary := "Read & write (respects page edit protection)"
	if !isLocal && (wctx.principal.OIDCTier == "metis_guest" || wctx.mem.Role == "guest") {
		accessSummary = "Read-only (Guest)"
	}

	mcpInfo := &view.MCPInfo{
		IsLocal:       isLocal,
		WorkspaceID:   wctx.ws.ID,
		WorkspaceName: wctx.ws.Name,
		AccessSummary: accessSummary,
		ToolCount:     17,
	}

	if isLocal {
		dataDir := strings.TrimSpace(s.deps.Config.DataDir)
		args, cmdStr := mcpLocalCommand(dataDir)
		cfgJSON, _ := json.MarshalIndent(map[string]any{
			"mcpServers": map[string]any{
				"metis": map[string]any{
					"command": "metis",
					"args":    args,
				},
			},
		}, "", "  ")
		remotes, _ := s.deps.Store.ListRemoteConnections(ctx, wctx.principal.UserID)
		mcpInfo.DataDir = dataDir
		mcpInfo.LocalCommand = cmdStr
		mcpInfo.ClientConfigJSON = string(cfgJSON)
		mcpInfo.ConnectedRemotesCount = len(remotes)
	} else {
		base := s.effectiveBaseURL(r)
		endpoint := base + "/mcp"
		cfgJSON, _ := json.MarshalIndent(map[string]any{
			"mcpServers": map[string]any{
				"metis": map[string]any{
					"url": endpoint,
				},
			},
		}, "", "  ")
		mcpInfo.HostedAvailable = s.mcpHTTP != nil
		mcpInfo.OIDCConfigured = s.oidcProv != nil
		mcpInfo.EndpointURL = endpoint
		mcpInfo.ProtectedResourceURL = base + "/.well-known/oauth-protected-resource"
		mcpInfo.AuthServerMetadataURL = base + "/.well-known/oauth-authorization-server"
		mcpInfo.Scopes = strings.Join(oauthSupportedScopes, " ")
		mcpInfo.ClientConfigJSON = string(cfgJSON)
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "MCP", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_mcp", "MCP", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, http.StatusOK, "settings_mcp", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "mcp",
		CanManageWorkspace: isWorkspaceAdmin(wctx.mem.Role),
		Notice:             settingsNoticeFromQuery(r),
		MCP:                mcpInfo,
	})
}

func mcpLocalCommand(dataDir string) ([]string, string) {
	cleaned := filepath.Clean(strings.TrimSpace(dataDir))
	if cleaned == "" || cleaned == "." {
		return []string{"mcp"}, "metis mcp"
	}
	if cfgBase, err := os.UserConfigDir(); err == nil {
		if cleaned == filepath.Clean(filepath.Join(cfgBase, "Metis")) {
			return []string{"mcp"}, "metis mcp"
		}
	}
	if home, err := os.UserHomeDir(); err == nil {
		if cleaned == filepath.Clean(filepath.Join(home, ".metis")) {
			return []string{"mcp"}, "metis mcp"
		}
	}
	return []string{"mcp", "--data-dir", cleaned}, fmt.Sprintf("metis mcp --data-dir %q", cleaned)
}

func (s *Server) handleSettingsAppearanceGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	s.renderSettingsAccount(w, r, wctx, http.StatusOK, "appearance", settingsNoticeFromQuery(r), "")
}

func (s *Server) renderSettingsAccount(w http.ResponseWriter, r *http.Request, wctx workspaceContext, status int, section, notice, errMsg string) {
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	user, err := s.deps.Store.GetUserByID(ctx, wctx.principal.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load account.", true)
		return
	}

	sessions, _ := s.deps.Store.ListUserSessions(ctx, wctx.principal.UserID)
	now := s.nowFn().UTC()
	sessionItems := make([]view.SessionItem, 0, len(sessions))
	for _, sess := range sessions {
		ua := "Browser session"
		if sess.UserAgent != nil && strings.TrimSpace(*sess.UserAgent) != "" {
			ua = *sess.UserAgent
		}
		sessionItems = append(sessionItems, view.SessionItem{
			ID:              sess.ID,
			DeviceLabel:     ua,
			MaskedIP:        maskSessionIP(sess.IP),
			LastActiveLabel: formatRelativeTime(now, sess.LastSeenAt),
			IsCurrent:       sess.ID == wctx.principal.SessionID,
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Account", IsCurrent: true},
	}

	shell := s.buildShellData(ctx, w, r, wctx, "settings_account", "Account Settings", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	shell.User.Timezone = user.Timezone
	shell.User.EmailVerified = user.EmailVerifiedAt != nil

	s.renderHTML(w, status, "settings_account", view.SettingsData{
		Shell:              shell,
		ActiveSection:      section,
		CanManageWorkspace: isWorkspaceAdmin(wctx.mem.Role),
		Notice:             notice,
		Error:              errMsg,
		DisplayName:        user.DisplayName,
		Email:              user.Email,
		EmailVerified:      user.EmailVerifiedAt != nil,
		Timezone:           user.Timezone,
		Timezones:          standardTimezones(user.Timezone),
		Theme:              wctx.prefs.Theme,
		Density:            wctx.prefs.Density,
		Width:              wctx.prefs.Width,
		TightDensityFlag:   true,
		Sessions:           sessionItems,
	})
}

func (s *Server) handleSettingsAccountPost(w http.ResponseWriter, r *http.Request) {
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
	action := strings.TrimSpace(r.FormValue("action"))
	switch action {
	case "profile":
		displayName := strings.TrimSpace(r.FormValue("display_name"))
		timezone := strings.TrimSpace(r.FormValue("timezone"))
		if displayName == "" {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "account", "", "Display name is required.")
			return
		}
		if _, err := s.deps.Store.UpdateUserProfile(ctx, wctx.principal.UserID, displayName, timezone, ""); err != nil {
			s.renderSettingsAccount(w, r, wctx, http.StatusInternalServerError, "account", "", "Unable to update profile.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "profile_update", "user", wctx.principal.UserID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/account?notice=profile_saved", wctx.ws.Slug), http.StatusSeeOther)

	case "password":
		curPass := r.FormValue("current_password")
		newPass := r.FormValue("new_password")
		confirmPass := r.FormValue("confirm_password")
		if newPass != confirmPass {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "account", "", "New passwords do not match.")
			return
		}
		user, err := s.deps.Store.GetUserByID(ctx, wctx.principal.UserID)
		if err != nil {
			s.renderSettingsAccount(w, r, wctx, http.StatusInternalServerError, "account", "", "Unable to verify password.")
			return
		}
		matched, _, err := auth.VerifyPassword(ctx, curPass, user.PasswordHash)
		if err != nil || !matched {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "account", "", "Current password is incorrect.")
			return
		}
		newHash, err := auth.HashPassword(ctx, newPass)
		if err != nil {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "account", "", err.Error())
			return
		}
		if err := s.deps.Store.UpdatePasswordHash(ctx, user.ID, newHash); err != nil {
			s.renderSettingsAccount(w, r, wctx, http.StatusInternalServerError, "account", "", "Unable to update password.")
			return
		}
		now := s.nowFn().UTC()
		_ = s.deps.Store.RevokeAllUserSessions(ctx, user.ID, now)
		updatedUser, err := s.deps.Store.GetUserByID(ctx, user.ID)
		if err == nil && !wctx.principal.IsStandalone {
			wsID := wctx.ws.ID
			if rawTok, sess, sessErr := s.deps.Auth.CreateSession(ctx, updatedUser, &wsID, r.UserAgent(), s.clientIP(r)); sessErr == nil {
				_ = s.deps.Auth.SetSessionCookies(w, r, rawTok, sess.ID)
			}
		}
		s.recordAudit(ctx, r, user.ID, "user", "password_change", "user", user.ID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/account?notice=password_saved", wctx.ws.Slug), http.StatusSeeOther)

	case "signout_all":
		now := s.nowFn().UTC()
		_ = s.deps.Store.BumpSessionVersion(ctx, wctx.principal.UserID)
		_ = s.deps.Store.RevokeAllUserSessions(ctx, wctx.principal.UserID, now)
		s.deps.Auth.ClearSessionCookies(w, r)
		w.Header().Set("Clear-Site-Data", `"cache", "cookies", "storage"`)
		w.Header().Set("Cache-Control", "no-store")
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "signout_all", "user", wctx.principal.UserID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, "/login", http.StatusSeeOther)

	default:
		s.renderSettingsAccount(w, r, wctx, http.StatusBadRequest, "account", "", "Unknown account action.")
	}
}

func (s *Server) handleSettingsAppearancePost(w http.ResponseWriter, r *http.Request) {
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

	patch := map[string]any{}
	theme := strings.TrimSpace(r.FormValue("theme"))
	switch theme {
	case "light", "dark", "system":
		patch["theme"] = theme
	case "":
	default:
		s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "appearance", "", "Invalid theme selection.")
		return
	}

	density := strings.TrimSpace(r.FormValue("density"))
	if density != "" {
		if density != "compact" && density != "tight" {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "appearance", "", "Invalid density selection.")
			return
		}
		patch["density"] = density
	}
	width := strings.TrimSpace(r.FormValue("width"))
	if width != "" {
		if width != "fixed" && width != "fluid" {
			s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "appearance", "", "Invalid editor width selection.")
			return
		}
		patch["width"] = width
	}

	if _, err := s.deps.Store.PatchUserPreferences(r.Context(), wctx.principal.UserID, patch); err != nil {
		s.renderSettingsAccount(w, r, wctx, http.StatusUnprocessableEntity, "appearance", "", "Unable to update appearance.")
		return
	}
	http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/account?notice=appearance_saved", wctx.ws.Slug), http.StatusSeeOther)
}

func (s *Server) handleSettingsMembersGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.renderSettingsMembersForbidden(w, r, wctx)
		return
	}
	s.renderSettingsMembers(w, r, wctx, http.StatusOK, settingsNoticeFromQuery(r), "")
}

func (s *Server) renderSettingsMembersForbidden(w http.ResponseWriter, r *http.Request, wctx workspaceContext) {
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Members", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_members", "Members", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, http.StatusForbidden, "settings_members", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "members",
		CanManageWorkspace: false,
		Forbidden:          true,
	})
}

func (s *Server) renderSettingsMembers(w http.ResponseWriter, r *http.Request, wctx workspaceContext, status int, notice, errMsg string) {
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	rawMembers, err := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load members.", true)
		return
	}

	ownerCount := 0
	for _, m := range rawMembers {
		if m.Role == "owner" {
			ownerCount++
		}
	}

	members := make([]view.MemberItem, 0, len(rawMembers))
	for _, m := range rawMembers {
		members = append(members, view.MemberItem{
			MembershipID: m.MembershipID,
			UserID:       m.UserID,
			DisplayName:  m.DisplayName,
			Email:        m.Email,
			Initials:     initialsOf(m.DisplayName),
			AvatarColor:  m.AvatarColor,
			Role:         m.Role,
			JoinedLabel:  m.CreatedAt.Format("Jan 2, 2006"),
			IsSelf:       m.UserID == wctx.principal.UserID,
			IsSoleOwner:  m.Role == "owner" && ownerCount <= 1,
		})
	}

	rawInvites, _ := s.deps.Store.ListPendingWorkspaceInvites(ctx, wctx.ws.ID, s.nowFn().UTC())
	invites := make([]view.InviteItem, 0, len(rawInvites))
	for _, inv := range rawInvites {
		invites = append(invites, view.InviteItem{
			ID:           inv.ID,
			Email:        inv.Email,
			Role:         inv.WorkspaceRole,
			ExpiresLabel: inv.ExpiresAt.Format("Jan 2, 2006"),
			Status:       "Pending",
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Members", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_members", "Members", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, status, "settings_members", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "members",
		CanManageWorkspace: true,
		IsOwner:            wctx.mem.Role == "owner",
		Members:            members,
		Invites:            invites,
		Notice:             notice,
		Error:              errMsg,
	})
}

func (s *Server) handleSettingsMembersPost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.renderSettingsMembersForbidden(w, r, wctx)
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	ctx := r.Context()
	action := strings.TrimSpace(r.FormValue("action"))
	now := s.nowFn().UTC()

	switch action {
	case "change_role":
		membershipID := strings.TrimSpace(r.FormValue("membership_id"))
		newRole := strings.TrimSpace(r.FormValue("role"))
		if newRole != "owner" && newRole != "admin" && newRole != "member" && newRole != "guest" {
			s.renderSettingsMembers(w, r, wctx, http.StatusUnprocessableEntity, "", "Invalid role.")
			return
		}
		if newRole == "owner" && wctx.mem.Role != "owner" {
			s.renderSettingsMembers(w, r, wctx, http.StatusForbidden, "", "Only an Owner can assign the Owner role.")
			return
		}
		if wctx.mem.Role != "owner" && s.isTargetMembershipOwner(ctx, wctx.ws.ID, membershipID) {
			s.renderSettingsMembers(w, r, wctx, http.StatusForbidden, "", "Only an Owner can modify an Owner membership.")
			return
		}
		if _, err := s.deps.Store.UpdateMembershipRole(ctx, wctx.ws.ID, membershipID, newRole, now); err != nil {
			if errors.Is(err, store.ErrConflict) {
				s.renderSettingsMembers(w, r, wctx, http.StatusConflict, "", "Cannot demote the sole workspace Owner.")
				return
			}
			s.renderSettingsMembers(w, r, wctx, http.StatusNotFound, "", "Membership not found.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "member_role_change", "membership", membershipID, "allow", wctx.ws.ID, map[string]any{"role": newRole})
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/members?notice=member_updated", wctx.ws.Slug), http.StatusSeeOther)

	case "remove":
		membershipID := strings.TrimSpace(r.FormValue("membership_id"))
		if wctx.mem.Role != "owner" && s.isTargetMembershipOwner(ctx, wctx.ws.ID, membershipID) {
			s.renderSettingsMembers(w, r, wctx, http.StatusForbidden, "", "Only an Owner can remove an Owner.")
			return
		}
		if err := s.deps.Store.RemoveMembership(ctx, wctx.ws.ID, membershipID, now); err != nil {
			if errors.Is(err, store.ErrConflict) {
				s.renderSettingsMembers(w, r, wctx, http.StatusConflict, "", "Cannot remove the sole workspace Owner.")
				return
			}
			s.renderSettingsMembers(w, r, wctx, http.StatusNotFound, "", "Membership not found.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "member_remove", "membership", membershipID, "allow", wctx.ws.ID, nil)
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/members?notice=member_removed", wctx.ws.Slug), http.StatusSeeOther)

	case "invite":
		if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyInvite, wctx.ws.ID); !allowed {
			s.writeRateLimited(w, r, retryAfter, "error", nil)
			return
		}
		email := strings.TrimSpace(strings.ToLower(r.FormValue("email")))
		if !isValidEmailBasic(email) {
			s.renderSettingsMembers(w, r, wctx, http.StatusUnprocessableEntity, "", "Please provide a valid email address.")
			return
		}
		if _, _, err := s.createWorkspaceInviteAndNotify(ctx, r, wctx.ws, wctx.mem.Role, wctx.principal.UserID, wctx.principal.DisplayName, email, r.FormValue("role"), nil, nil); err != nil {
			if errors.Is(err, errInviteRoleForbidden) {
				s.renderSettingsMembers(w, r, wctx, http.StatusForbidden, "", "You do not have permission to assign that role.")
				return
			}
			s.renderSettingsMembers(w, r, wctx, http.StatusInternalServerError, "", "Unable to send invitation.")
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/members?notice=invite_sent", wctx.ws.Slug), http.StatusSeeOther)

	case "revoke_invite":
		inviteID := strings.TrimSpace(r.FormValue("invite_id"))
		if err := s.deps.Store.RevokeWorkspaceInvite(ctx, wctx.ws.ID, inviteID, now); err != nil {
			s.renderSettingsMembers(w, r, wctx, http.StatusNotFound, "", "Invitation not found.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "invite_revoke", "workspace_invite", inviteID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/members?notice=invite_revoked", wctx.ws.Slug), http.StatusSeeOther)

	case "resend_invite":
		if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyInvite, wctx.ws.ID); !allowed {
			s.writeRateLimited(w, r, retryAfter, "error", nil)
			return
		}
		inviteID := strings.TrimSpace(r.FormValue("invite_id"))
		inv, err := s.deps.Store.GetWorkspaceInviteByID(ctx, wctx.ws.ID, inviteID)
		if err != nil || inv.AcceptedAt != nil || inv.RevokedAt != nil {
			s.renderSettingsMembers(w, r, wctx, http.StatusNotFound, "", "Pending invitation not found.")
			return
		}
		_ = s.deps.Store.RevokeWorkspaceInvite(ctx, wctx.ws.ID, inv.ID, now)
		if _, _, err := s.createWorkspaceInviteAndNotify(ctx, r, wctx.ws, wctx.mem.Role, wctx.principal.UserID, wctx.principal.DisplayName, inv.Email, inv.WorkspaceRole, inv.TeamspaceID, inv.TeamspaceRole); err != nil {
			s.renderSettingsMembers(w, r, wctx, http.StatusInternalServerError, "", "Unable to resend invitation.")
			return
		}
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/members?notice=invite_resent", wctx.ws.Slug), http.StatusSeeOther)

	default:
		s.renderSettingsMembers(w, r, wctx, http.StatusBadRequest, "", "Unknown action.")
	}
}

func (s *Server) handleSettingsWorkspaceGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.renderSettingsWorkspaceForbidden(w, r, wctx)
		return
	}
	s.renderSettingsWorkspace(w, r, wctx, http.StatusOK, settingsNoticeFromQuery(r), "")
}

func (s *Server) renderSettingsWorkspaceForbidden(w http.ResponseWriter, r *http.Request, wctx workspaceContext) {
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Workspace", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_workspace", "Workspace Settings", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, http.StatusForbidden, "settings_workspace", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "workspace",
		CanManageWorkspace: false,
		Forbidden:          true,
	})
}

func (s *Server) renderSettingsWorkspace(w http.ResponseWriter, r *http.Request, wctx workspaceContext, status int, notice, errMsg string) {
	ctx := r.Context()
	teamspaces, _ := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	rawMembers, _ := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)

	ownerCount := 0
	var candidates []view.MemberItem
	for _, m := range rawMembers {
		if m.Role == "owner" {
			ownerCount++
		} else {
			candidates = append(candidates, view.MemberItem{
				MembershipID: m.MembershipID,
				UserID:       m.UserID,
				DisplayName:  m.DisplayName,
				Email:        m.Email,
				Role:         m.Role,
			})
		}
	}

	wsTZ := workspaceTimezoneFromSettings(wctx.ws.Settings)
	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Workspace", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_workspace", "Workspace Settings", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	s.renderHTML(w, status, "settings_workspace", view.SettingsData{
		Shell:                   shell,
		ActiveSection:           "workspace",
		CanManageWorkspace:      true,
		WorkspaceName:           wctx.ws.Name,
		WorkspaceSlug:           wctx.ws.Slug,
		WorkspaceTimezone:       wsTZ,
		Timezones:               standardTimezones(wsTZ),
		IsOwner:                 wctx.mem.Role == "owner",
		IsSoleOwner:             wctx.mem.Role == "owner" && ownerCount <= 1,
		OwnerTransferCandidates: candidates,
		Notice:                  notice,
		Error:                   errMsg,
	})
}

func (s *Server) handleSettingsWorkspacePost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.renderSettingsWorkspaceForbidden(w, r, wctx)
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	ctx := r.Context()
	action := strings.TrimSpace(r.FormValue("action"))
	now := s.nowFn().UTC()

	switch action {
	case "update":
		name := strings.TrimSpace(r.FormValue("name"))
		slug := strings.TrimSpace(r.FormValue("slug"))
		tz := strings.TrimSpace(r.FormValue("timezone"))
		newSettings := updateWorkspaceSettingsTimezone(wctx.ws.Settings, tz)
		updated, err := s.deps.Store.UpdateWorkspace(ctx, wctx.ws.ID, name, slug, newSettings, now)
		if err != nil {
			if errors.Is(err, store.ErrConflict) {
				s.renderSettingsWorkspace(w, r, wctx, http.StatusConflict, "", "That workspace slug is already in use.")
				return
			}
			s.renderSettingsWorkspace(w, r, wctx, http.StatusInternalServerError, "", "Unable to update workspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "workspace_update", "workspace", updated.ID, "allow", updated.ID, nil)
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/workspace?notice=workspace_saved", updated.Slug), http.StatusSeeOther)

	case "leave":
		if err := s.deps.Store.RemoveMembership(ctx, wctx.ws.ID, wctx.mem.ID, now); err != nil {
			if errors.Is(err, store.ErrConflict) {
				s.renderSettingsWorkspace(w, r, wctx, http.StatusConflict, "", "The sole Owner cannot leave the workspace.")
				return
			}
			s.renderSettingsWorkspace(w, r, wctx, http.StatusInternalServerError, "", "Unable to leave workspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "workspace_leave", "workspace", wctx.ws.ID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, "/", http.StatusSeeOther)

	case "transfer_ownership":
		if wctx.mem.Role != "owner" {
			s.renderSettingsWorkspace(w, r, wctx, http.StatusForbidden, "", "Only the workspace Owner can transfer ownership.")
			return
		}
		newOwnerUserID := strings.TrimSpace(r.FormValue("new_owner_id"))
		if err := s.deps.Store.TransferWorkspaceOwnership(ctx, wctx.ws.ID, wctx.principal.UserID, newOwnerUserID, now); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				s.renderSettingsWorkspace(w, r, wctx, http.StatusNotFound, "", "Target member not found.")
				return
			}
			if errors.Is(err, store.ErrConflict) {
				s.renderSettingsWorkspace(w, r, wctx, http.StatusConflict, "", err.Error())
				return
			}
			s.renderSettingsWorkspace(w, r, wctx, http.StatusInternalServerError, "", "Unable to transfer ownership.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "ownership_transfer", "workspace", wctx.ws.ID, "allow", wctx.ws.ID, map[string]any{"new_owner_id": newOwnerUserID})
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/workspace?notice=ownership_transferred", wctx.ws.Slug), http.StatusSeeOther)

	case "delete":
		if wctx.mem.Role != "owner" {
			s.renderSettingsWorkspace(w, r, wctx, http.StatusForbidden, "", "Only the workspace Owner can delete the workspace.")
			return
		}
		confirmSlug := strings.TrimSpace(r.FormValue("confirm_slug"))
		if confirmSlug != wctx.ws.Slug {
			s.renderSettingsWorkspace(w, r, wctx, http.StatusUnprocessableEntity, "", "Confirmation slug did not match.")
			return
		}
		if err := s.deps.Store.DeleteWorkspaceSoft(ctx, wctx.ws.ID, now); err != nil {
			s.renderSettingsWorkspace(w, r, wctx, http.StatusInternalServerError, "", "Unable to delete workspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "workspace_delete", "workspace", wctx.ws.ID, "allow", wctx.ws.ID, nil)
		http.Redirect(w, r, "/", http.StatusSeeOther)

	default:
		s.renderSettingsWorkspace(w, r, wctx, http.StatusBadRequest, "", "Unknown action.")
	}
}

func (s *Server) handleSettingsTeamspacesGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	s.renderSettingsTeamspaces(w, r, wctx, http.StatusOK, nil, settingsNoticeFromQuery(r), "")
}

func (s *Server) handleSettingsTeamspaceDetailGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	tsID := strings.TrimSpace(r.PathValue("teamspaceID"))
	ts, err := s.deps.Store.GetTeamspaceByID(r.Context(), wctx.ws.ID, tsID)
	if errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Teamspace not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load teamspace.", true)
		return
	}
	s.renderSettingsTeamspaces(w, r, wctx, http.StatusOK, &ts, settingsNoticeFromQuery(r), "")
}

func (s *Server) isTeamspaceAdmin(ctx context.Context, workspaceID, teamspaceID, userID string) bool {
	if teamspaceID == "" || userID == "" {
		return false
	}
	members, err := s.deps.Store.ListTeamspaceMembers(ctx, workspaceID, teamspaceID)
	if err != nil {
		return false
	}
	for _, m := range members {
		if m.UserID == userID && m.Role == "admin" {
			return true
		}
	}
	return false
}

func (s *Server) renderSettingsTeamspaces(w http.ResponseWriter, r *http.Request, wctx workspaceContext, status int, selected *store.Teamspace, notice, errMsg string) {
	ctx := r.Context()
	allTS, err := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, true)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load teamspaces.", true)
		return
	}
	sidebarPages, _ := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	memberCounts, _ := s.deps.Store.CountTeamspaceMembers(ctx, wctx.ws.ID)

	pageCounts := make(map[string]int)
	for _, sp := range sidebarPages {
		if sp.TeamspaceID != nil {
			pageCounts[*sp.TeamspaceID]++
		}
	}

	tsItems := make([]view.TeamspaceItem, 0, len(allTS))
	for _, ts := range allTS {
		tsItems = append(tsItems, view.TeamspaceItem{
			ID:            ts.ID,
			Name:          ts.Name,
			Slug:          ts.Slug,
			Color:         ts.Color,
			DefaultAccess: dbRoleToTeamspaceAccess(ts.DefaultRole),
			MemberCount:   memberCounts[ts.ID],
			PageCount:     pageCounts[ts.ID],
			IsArchived:    ts.ArchivedAt != nil,
		})
	}

	canManageTS := isWorkspaceAdmin(wctx.mem.Role)
	var detail *view.TeamspaceDetail
	var wsMembers []view.MemberItem
	if selected != nil {
		if !canManageTS {
			canManageTS = s.isTeamspaceAdmin(ctx, wctx.ws.ID, selected.ID, wctx.principal.UserID)
		}
		tsMembers, _ := s.deps.Store.ListTeamspaceMembers(ctx, wctx.ws.ID, selected.ID)
		memberItems := make([]view.TeamspaceMemberItem, 0, len(tsMembers))
		for _, m := range tsMembers {
			memberItems = append(memberItems, view.TeamspaceMemberItem{
				MembershipID: m.MembershipID,
				UserID:       m.UserID,
				DisplayName:  m.DisplayName,
				Email:        m.Email,
				Role:         m.Role,
			})
		}
		detail = &view.TeamspaceDetail{
			ID:            selected.ID,
			Name:          selected.Name,
			Slug:          selected.Slug,
			Color:         selected.Color,
			DefaultAccess: dbRoleToTeamspaceAccess(selected.DefaultRole),
			IsArchived:    selected.ArchivedAt != nil,
			Members:       memberItems,
		}
		if canManageTS {
			if rawMems, merr := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID); merr == nil {
				for _, m := range rawMems {
					wsMembers = append(wsMembers, view.MemberItem{
						MembershipID: m.MembershipID,
						UserID:       m.UserID,
						DisplayName:  m.DisplayName,
						Email:        m.Email,
						Role:         m.Role,
					})
				}
			}
		}
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Teamspaces", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_teamspaces", "Teamspaces", "", crumbs, nil, allTS, sidebarPages, favSummaries)
	s.renderHTML(w, status, "settings_teamspaces", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "teamspaces",
		CanManageWorkspace: isWorkspaceAdmin(wctx.mem.Role),
		CanManageTeamspace: canManageTS,
		Members:            wsMembers,
		Teamspaces:         tsItems,
		SelectedTeamspace:  detail,
		Notice:             notice,
		Error:              errMsg,
	})
}

func (s *Server) handleSettingsTeamspacesPost(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only workspace Owners and Admins can create teamspaces.", false)
		return
	}
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}

	name := strings.TrimSpace(r.FormValue("name"))
	color := strings.TrimSpace(r.FormValue("color"))
	defaultRole := teamspaceAccessToDBRole(r.FormValue("default_access"))
	if name == "" {
		s.renderSettingsTeamspaces(w, r, wctx, http.StatusUnprocessableEntity, nil, "", "Teamspace name is required.")
		return
	}

	ts, err := s.deps.Store.CreateTeamspace(r.Context(), wctx.ws.ID, "", name, color, "", defaultRole)
	if err != nil {
		s.renderSettingsTeamspaces(w, r, wctx, http.StatusInternalServerError, nil, "", "Unable to create teamspace.")
		return
	}
	s.recordAudit(r.Context(), r, wctx.principal.UserID, "user", "teamspace_create", "teamspace", ts.ID, "allow", wctx.ws.ID, nil)
	http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces?notice=teamspace_created", wctx.ws.Slug), http.StatusSeeOther)
}

func (s *Server) handleSettingsTeamspaceDetailPost(w http.ResponseWriter, r *http.Request) {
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
	tsID := strings.TrimSpace(r.PathValue("teamspaceID"))
	ts, err := s.deps.Store.GetTeamspaceByID(ctx, wctx.ws.ID, tsID)
	if errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Teamspace not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load teamspace.", true)
		return
	}

	if !isWorkspaceAdmin(wctx.mem.Role) && !s.isTeamspaceAdmin(ctx, wctx.ws.ID, ts.ID, wctx.principal.UserID) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only workspace Owners, Admins, or teamspace Admins can modify this teamspace.", false)
		return
	}

	action := strings.TrimSpace(r.FormValue("action"))
	now := s.nowFn().UTC()
	switch action {
	case "update":
		name := strings.TrimSpace(r.FormValue("name"))
		color := strings.TrimSpace(r.FormValue("color"))
		defaultRole := teamspaceAccessToDBRole(r.FormValue("default_access"))
		if _, err := s.deps.Store.UpdateTeamspace(ctx, wctx.ws.ID, ts.ID, name, color, "", defaultRole, now); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusInternalServerError, &ts, "", "Unable to update teamspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "teamspace_update", "teamspace", ts.ID, "allow", wctx.ws.ID, nil)
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces/%s?notice=teamspace_updated", wctx.ws.Slug, ts.ID), http.StatusSeeOther)

	case "archive":
		if err := s.deps.Store.ArchiveTeamspace(ctx, wctx.ws.ID, ts.ID, true, now); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusInternalServerError, &ts, "", "Unable to archive teamspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "teamspace_archive", "teamspace", ts.ID, "allow", wctx.ws.ID, nil)
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces?notice=teamspace_archived", wctx.ws.Slug), http.StatusSeeOther)

	case "unarchive":
		if err := s.deps.Store.ArchiveTeamspace(ctx, wctx.ws.ID, ts.ID, false, now); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusInternalServerError, &ts, "", "Unable to restore teamspace.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "teamspace_unarchive", "teamspace", ts.ID, "allow", wctx.ws.ID, nil)
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces/%s?notice=teamspace_unarchived", wctx.ws.Slug, ts.ID), http.StatusSeeOther)

	case "add_member", "update_member_role":
		userID := strings.TrimSpace(r.FormValue("user_id"))
		role := strings.TrimSpace(r.FormValue("role"))
		switch role {
		case "admin", "editor", "commenter", "viewer":
		default:
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusUnprocessableEntity, &ts, "", "Invalid teamspace role.")
			return
		}
		if _, err := s.deps.Store.GetWorkspaceMembership(ctx, wctx.ws.ID, userID); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusNotFound, &ts, "", "Workspace member not found.")
			return
		}
		actorID := wctx.principal.UserID
		if _, err := s.deps.Store.UpsertTeamspaceMembership(ctx, wctx.ws.ID, ts.ID, userID, role, &actorID, now); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusUnprocessableEntity, &ts, "", "Unable to update teamspace member.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "teamspace_member_update", "teamspace", ts.ID, "allow", wctx.ws.ID, map[string]any{"user_id": userID, "role": role})
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces/%s?notice=teamspace_updated", wctx.ws.Slug, ts.ID), http.StatusSeeOther)

	case "remove_member":
		memID := strings.TrimSpace(r.FormValue("membership_id"))
		if err := s.deps.Store.RemoveMembership(ctx, wctx.ws.ID, memID, now); err != nil {
			s.renderSettingsTeamspaces(w, r, wctx, http.StatusNotFound, &ts, "", "Teamspace membership not found.")
			return
		}
		s.recordAudit(ctx, r, wctx.principal.UserID, "user", "teamspace_member_remove", "teamspace", ts.ID, "allow", wctx.ws.ID, map[string]any{"membership_id": memID})
		s.publishPageACLChanged(ctx, wctx.ws.ID, "")
		http.Redirect(w, r, fmt.Sprintf("/w/%s/settings/teamspaces/%s?notice=teamspace_updated", wctx.ws.Slug, ts.ID), http.StatusSeeOther)

	default:
		s.renderSettingsTeamspaces(w, r, wctx, http.StatusBadRequest, &ts, "", "Unknown action.")
	}
}

func (s *Server) handleAPIMembershipPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	membershipID := strings.TrimSpace(r.PathValue("membershipID"))

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Role *string `json:"role"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	ws, callerMem, err := s.resolveMembershipTargetWorkspace(r.Context(), p.UserID, p.WorkspaceID, membershipID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Membership not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve membership.", true, nil)
		return
	}
	if !isWorkspaceAdmin(callerMem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only workspace Owners and Admins can manage members.", false, nil)
		return
	}

	now := s.nowFn().UTC()
	if s.isTargetMembershipOwner(r.Context(), ws.ID, membershipID) {
		if body.Role == nil {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace owner can never be removed.", false, nil)
			return
		}
		if callerMem.Role != "owner" {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only an Owner can modify an Owner membership.", false, nil)
			return
		}
	}
	if body.Role == nil {
		if err := s.deps.Store.RemoveMembership(r.Context(), ws.ID, membershipID, now); err != nil {
			if errors.Is(err, store.ErrConflict) {
				writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", err.Error(), false, nil)
				return
			}
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Membership not found.", false, nil)
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "member_remove", "membership", membershipID, "allow", ws.ID, nil)
		s.publishPageACLChanged(r.Context(), ws.ID, "")
		w.WriteHeader(http.StatusNoContent)
		return
	}

	normRole, validRole := acl.NormalizeWorkspaceRole(*body.Role)
	if !validRole {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid role.", false, []FieldError{{Field: "role", Code: "invalid"}})
		return
	}
	newRole := string(normRole)
	if newRole == "owner" && callerMem.Role != "owner" {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only an Owner can assign the Owner role.", false, nil)
		return
	}

	updated, err := s.deps.Store.UpdateMembershipRole(r.Context(), ws.ID, membershipID, newRole, now)
	if err != nil {
		switch {
		case errors.Is(err, store.ErrConflict):
			writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", err.Error(), false, nil)
		case errors.Is(err, store.ErrNotFound):
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Membership not found.", false, nil)
		default:
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update membership.", true, nil)
		}
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "member_role_change", "membership", updated.ID, "allow", ws.ID, map[string]any{"role": updated.Role})
	s.publishPageACLChanged(r.Context(), ws.ID, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"membership": map[string]any{
			"id":   updated.ID,
			"role": updated.Role,
		},
	})
}

func (s *Server) resolveMembershipTargetWorkspace(ctx context.Context, callerUserID, activeWSID, membershipID string) (store.Workspace, store.Membership, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, callerUserID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, err
	}
	// Check active workspace first, then any other workspace the caller belongs to.
	ordered := make([]store.Workspace, 0, len(workspaces))
	for _, ws := range workspaces {
		if ws.ID == activeWSID {
			ordered = append([]store.Workspace{ws}, ordered...)
		} else {
			ordered = append(ordered, ws)
		}
	}
	for _, ws := range ordered {
		members, err := s.deps.Store.ListWorkspaceMembers(ctx, ws.ID)
		if err != nil {
			continue
		}
		for _, m := range members {
			if m.MembershipID == membershipID {
				callerMem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, callerUserID)
				if err != nil {
					return store.Workspace{}, store.Membership{}, err
				}
				return ws, callerMem, nil
			}
		}
	}
	return store.Workspace{}, store.Membership{}, store.ErrNotFound
}

func (s *Server) isTargetMembershipOwner(ctx context.Context, wsID, membershipID string) bool {
	members, err := s.deps.Store.ListWorkspaceMembers(ctx, wsID)
	if err != nil {
		return false
	}
	for _, m := range members {
		if m.MembershipID == membershipID {
			return m.Role == "owner"
		}
	}
	return false
}

func teamspaceAccessToDBRole(access string) string {
	switch strings.ToLower(strings.TrimSpace(access)) {
	case "edit", "editor":
		return "editor"
	case "comment", "commenter":
		return "commenter"
	default:
		return "viewer"
	}
}

func dbRoleToTeamspaceAccess(role string) string {
	switch strings.ToLower(strings.TrimSpace(role)) {
	case "editor":
		return "edit"
	case "commenter":
		return "comment"
	default:
		return "view"
	}
}

func settingsNoticeFromQuery(r *http.Request) string {
	switch r.URL.Query().Get("notice") {
	case "profile_saved":
		return "Profile updated."
	case "password_saved":
		return "Password changed."
	case "appearance_saved":
		return "Appearance preferences saved."
	case "member_updated":
		return "Member role updated."
	case "member_removed":
		return "Member removed."
	case "invite_sent":
		return "Invitation sent."
	case "invite_revoked":
		return "Invitation revoked."
	case "invite_resent":
		return "Invitation resent."
	case "workspace_saved":
		return "Workspace settings saved."
	case "ownership_transferred":
		return "Workspace ownership transferred."
	case "teamspace_created":
		return "Teamspace created."
	case "teamspace_updated":
		return "Teamspace updated."
	case "teamspace_archived":
		return "Teamspace archived."
	case "teamspace_unarchived":
		return "Teamspace restored."
	default:
		return ""
	}
}
