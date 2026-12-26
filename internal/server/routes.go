package server

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/pprof"
	"net/url"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/realtime"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

type routeCapability string

const (
	CapPublic         routeCapability = "public"
	CapSession        routeCapability = "session"
	CapMember         routeCapability = "member"
	CapPageView       routeCapability = "page:view"
	CapPageComment    routeCapability = "page:comment"
	CapPageEdit       routeCapability = "page:edit"
	CapPageFull       routeCapability = "page:full"
	CapWorkspaceAdmin routeCapability = "workspace:admin"
	CapShareLink      routeCapability = "share_link"
)

var validCapabilities = map[routeCapability]bool{
	CapPublic:         true,
	CapSession:        true,
	CapMember:         true,
	CapPageView:       true,
	CapPageComment:    true,
	CapPageEdit:       true,
	CapPageFull:       true,
	CapWorkspaceAdmin: true,
	CapShareLink:      true,
}

type registeredRoute struct {
	pattern string
	cap     routeCapability
}

// handle enforces deny-by-default route registration (08 §4.1).
// Every route must declare a valid routeCapability; empty or unknown capabilities fail startup.
func (s *Server) handle(pattern string, cap routeCapability, h http.Handler) error {
	if strings.TrimSpace(pattern) == "" {
		return fmt.Errorf("route registration failed: empty route pattern")
	}
	if !validCapabilities[cap] {
		return fmt.Errorf("route %q registered without valid capability (%q): fail-closed startup guard", pattern, cap)
	}
	if h == nil {
		return fmt.Errorf("route %q registered with nil handler", pattern)
	}

	isPublic := (cap == CapPublic || cap == CapShareLink) && !isPublicFormRoute(pattern)
	wrapped := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		setRouteLabel(r.Context(), pattern)
		view.WriteSecurityHeaders(w, isPublic, s.deps.Config.Dev)

		nextReq, allowed := s.authorizeCapability(w, r, pattern, cap)
		if !allowed {
			return
		}
		if !s.enforceAPIBodyLimits(w, nextReq, pattern, cap) {
			return
		}
		h.ServeHTTP(w, nextReq)
	})

	s.mux.Handle(pattern, wrapped)
	s.routes = append(s.routes, registeredRoute{pattern: pattern, cap: cap})
	return nil
}

// enforceAPIBodyLimits enforces uniform CSRF (403), Content-Type (415), and payload-size (413)
// checks across all mutating /api/v1/ routes before handler dispatch.
func (s *Server) enforceAPIBodyLimits(w http.ResponseWriter, r *http.Request, pattern string, cap routeCapability) bool {
	if !strings.HasPrefix(r.URL.Path, "/api/v1/") {
		return true
	}
	if r.Method != http.MethodPost && r.Method != http.MethodPatch {
		return true
	}
	ct := strings.ToLower(strings.TrimSpace(r.Header.Get("Content-Type")))
	isFormCapableAPI := pattern == "POST /api/v1/pages" || pattern == "POST /api/v1/pages/{pageID}/access-requests"
	isFormSubmission := isFormCapableAPI && strings.HasPrefix(ct, "application/x-www-form-urlencoded")
	if isFormSubmission {
		if !s.parseLimitedForm(w, r) {
			return false
		}
	}
	if cap != CapPublic && cap != CapShareLink {
		if !s.requireCSRF(w, r) {
			return false
		}
	}
	if isFormSubmission {
		return true
	}
	if pattern == "POST /api/v1/files" || pattern == "POST /api/v1/workspaces/{workspaceID}/import" || pattern == "POST /api/v1/workspaces/{workspaceID}/import/notion" || pattern == "POST /api/v1/workspaces/{workspaceID}/import/markdown" || pattern == "POST /api/v1/workspaces/{workspaceID}/pages/import" {
		if ct != "" && !strings.HasPrefix(ct, "multipart/form-data") {
			writeProblem(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Unsupported Media Type", "Content-Type must be multipart/form-data.", false, nil)
			return false
		}
		limit := int64(blob.DefaultMaxFileBytes + 256*1024)
		msg := "Uploaded file exceeds 25 MiB limit."
		if pattern == "POST /api/v1/workspaces/{workspaceID}/import" || pattern == "POST /api/v1/workspaces/{workspaceID}/import/notion" || pattern == "POST /api/v1/workspaces/{workspaceID}/import/markdown" {
			limit = maxImportArchiveBytes + 256*1024
			msg = "Uploaded workspace archive exceeds 50 MiB limit."
		} else if pattern == "POST /api/v1/workspaces/{workspaceID}/pages/import" {
			limit = maxSubtreeBundleBytes + (1 << 20)
			msg = "Uploaded page bundle exceeds 250 MiB limit."
		}
		if r.ContentLength > limit {
			writeProblem(w, r, http.StatusRequestEntityTooLarge, "file_too_large", "Payload Too Large", msg, false, nil)
			return false
		}
		return true
	}
	if ct != "" && r.ContentLength != 0 {
		if !strings.HasPrefix(ct, "application/json") && !strings.HasPrefix(ct, "application/problem+json") {
			writeProblem(w, r, http.StatusUnsupportedMediaType, "unsupported_media_type", "Unsupported Media Type", "Content-Type must be application/json.", false, nil)
			return false
		}
	}
	bodyLimit := int64(maxJSONBodyBytes)
	bodyLimitMsg := "Request body exceeds 256 KB limit."
	if r.URL.Path == "/api/v1/collections/import-csv" {
		bodyLimit = 3 << 20
		bodyLimitMsg = "Request body exceeds 3 MiB limit."
	}
	if r.ContentLength > bodyLimit {
		writeProblem(w, r, http.StatusRequestEntityTooLarge, "payload_too_large", "Payload Too Large", bodyLimitMsg, false, nil)
		return false
	}
	return true
}

func (s *Server) handleFunc(pattern string, cap routeCapability, fn http.HandlerFunc) error {
	if fn == nil {
		return s.handle(pattern, cap, nil)
	}
	return s.handle(pattern, cap, fn)
}

func (s *Server) authorizeCapability(w http.ResponseWriter, r *http.Request, pattern string, cap routeCapability) (*http.Request, bool) {
	if cap == CapPublic {
		return r, true
	}

	p, ok := auth.PrincipalFromContext(r.Context())
	if cap == CapShareLink {
		// Secret /s/{token} routes authenticate via the URL share token in the handler.
		if (ok && (p.Kind == auth.PrincipalShareLink || p.Kind == auth.PrincipalUser)) || strings.TrimSpace(r.PathValue("token")) != "" {
			return r, true
		}
		s.denyUnauthorized(w, r)
		return r, false
	}

	if !ok || p.Kind != auth.PrincipalUser || p.UserID == "" {
		s.denyUnauthorized(w, r)
		return r, false
	}

	// Enforce workspace-scoped membership/admin capability in middleware when {ws} is present
	// so new workspace routes cannot bypass baseline membership/admin checks (ARCH-01).
	// Reuse the single ResolveWorkspaceBundle query via request context so handlers do zero duplicate queries.
	var resolvedWS store.Workspace
	var resolvedMem store.Membership
	hasResolvedWS := false
	if wsSlug := strings.TrimSpace(r.PathValue("ws")); wsSlug != "" &&
		(cap == CapMember || cap == CapWorkspaceAdmin || cap == CapPageView || cap == CapPageComment || cap == CapPageEdit || cap == CapPageFull) {
		bundle, err := s.deps.Store.ResolveWorkspaceBundle(r.Context(), p.UserID, wsSlug)
		if errors.Is(err, store.ErrNotFound) {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false)
			return r, false
		}
		if err != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true)
			return r, false
		}
		r = r.WithContext(withPreloadedWorkspaceBundle(r.Context(), wsSlug, bundle))
		resolvedWS = bundle.Workspace
		resolvedMem = bundle.Membership
		hasResolvedWS = true
		if cap == CapWorkspaceAdmin && !isWorkspaceAdmin(resolvedMem.Role) {
			s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(cap)})
			if wantsJSON(r) {
				writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace admin access required.", false, nil)
				return r, false
			}
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You don't have access to workspace settings.", false)
			return r, false
		}
	}

	// Enforce workspace-scoped admin capability for {workspaceID} API routes.
	if wsID := strings.TrimSpace(r.PathValue("workspaceID")); wsID != "" && cap == CapWorkspaceAdmin {
		mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), wsID, p.UserID)
		if err != nil || !isWorkspaceAdmin(mem.Role) {
			s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(cap)})
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace admin access required.", false)
			return r, false
		}
	}

	// Enforce page-scoped capabilities in middleware when {pageID} is present (ARCH-01).
	// GET /w/{ws}/p/{pageID} still delegates after workspace-membership verification so
	// handleWorkspacePage can render the interactive access_denied.html (403) template.
	if pageID := strings.TrimSpace(r.PathValue("pageID")); pageID != "" &&
		(cap == CapPageView || cap == CapPageComment || cap == CapPageEdit || cap == CapPageFull) &&
		pattern != "GET /w/{ws}/p/{pageID}" {
		// Validate CSRF before touching page existence on mutating requests so forged requests fail 403 first.
		if r.Method == http.MethodPost || r.Method == http.MethodPatch || r.Method == http.MethodDelete || r.Method == http.MethodPut {
			if !s.requireCSRF(w, r) {
				return r, false
			}
		}
		var (
			ws  store.Workspace
			mem store.Membership
			pg  store.Page
			err error
		)
		if hasResolvedWS {
			ws, mem = resolvedWS, resolvedMem
			pg, err = s.deps.Store.GetPageByID(r.Context(), ws.ID, pageID)
		} else {
			ws, mem, pg, err = s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
		}
		if errors.Is(err, store.ErrNotFound) {
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
			return r, false
		}
		if err != nil {
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to authorize page access.", true)
			return r, false
		}
		evalPg := pg
		if pg.DeletedAt != nil && (pattern == "POST /api/v1/pages/{pageID}/restore" ||
			pattern == "POST /w/{ws}/trash/{pageID}/restore" ||
			pattern == "POST /w/{ws}/trash/{pageID}/purge" ||
			pattern == "DELETE /api/v1/trash/{pageID}" ||
			pattern == "PATCH /api/v1/pages/{pageID}" ||
			pattern == "DELETE /api/v1/pages/{pageID}" ||
			pattern == "GET /api/v1/pages/{pageID}/watch" ||
			pattern == "PUT /api/v1/pages/{pageID}/watch" ||
			pattern == "DELETE /api/v1/pages/{pageID}/watch") {
			evalPg.DeletedAt = nil
			evalPg.ArchivedAt = nil
		}
		if pg.ArchivedAt != nil && pg.DeletedAt == nil && (pattern == "PATCH /api/v1/pages/{pageID}" ||
			pattern == "POST /w/{ws}/trash/{pageID}/unarchive" ||
			pattern == "DELETE /api/v1/pages/{pageID}") {
			evalPg.ArchivedAt = nil
		}
		var reqAction acl.Capability
		switch {
		case pattern == "DELETE /api/v1/pages/{pageID}" || pattern == "DELETE /api/v1/trash/{pageID}" || pattern == "POST /w/{ws}/trash/{pageID}/purge":
			reqAction = acl.CapDelete
		case cap == CapPageFull:
			reqAction = acl.CapShare
		case cap == CapPageEdit:
			reqAction = acl.CapEditContent
		case cap == CapPageComment:
			reqAction = acl.CapComment
		default:
			reqAction = acl.CapView
		}
		dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, evalPg, reqAction)
		if !dec.Caps.Has(acl.CapView) {
			s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(cap)})
			s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
			return r, false
		}
		if !dec.Allowed {
			s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(cap)})
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to perform this action on this page.", false)
			return r, false
		}
	}

	return r, true
}

func (s *Server) denyUnauthorized(w http.ResponseWriter, r *http.Request) {
	s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": "session"})
	if wantsJSON(r) || strings.HasPrefix(r.URL.Path, "/api/v1/") || strings.HasPrefix(r.URL.Path, "/f/") || strings.HasPrefix(r.URL.Path, "/mcp") {
		w.Header().Set("WWW-Authenticate", `Bearer resource_metadata="`+s.effectiveBaseURL(r)+`/.well-known/oauth-protected-resource"`)
		writeProblem(w, r, http.StatusUnauthorized, "unauthorized", "Unauthorized", "Authentication required.", false, nil)
		return
	}
	target := "/login"
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		if next := sanitizeNext(r.URL.RequestURI()); next != "" && next != "/" {
			target = "/login?next=" + url.QueryEscape(next)
		}
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

func isPublicFormRoute(pattern string) bool {
	switch pattern {
	case "GET /login",
		"GET /invites/{token}", "POST /invites/{token}",
		"GET /oauth/authorize":
		return true
	default:
		return false
	}
}

func (s *Server) verifyRegisteredRoutes() error {
	if len(s.routes) == 0 {
		return fmt.Errorf("no routes registered")
	}
	for _, rt := range s.routes {
		if !validCapabilities[rt.cap] {
			return fmt.Errorf("route %q has invalid capability %q", rt.pattern, rt.cap)
		}
	}
	return nil
}

func (s *Server) registerRoutes() error {
	if s.deps.Hub != nil && s.hub != nil {
		var allowedOrigins []string
		if s.deps.Config.BaseURL != "" {
			allowedOrigins = []string{s.deps.Config.BaseURL}
		}
		s.hub.AttachServerDefaults(realtime.HubOptions{
			Tickets:         realtime.NewTicketManager(s.secretKey, s.nowFn),
			AllowedOrigins:  allowedOrigins,
			AuthorizeTopic:  s.authorizeRealtimeTopic,
			ValidateSession: s.validateRealtimeSession,
			TopicVersion:    s.realtimeTopicVersion,
			LookupUser: func(ctx context.Context, userID string) realtime.UserRef {
				u, err := s.deps.Store.GetUserByID(ctx, userID)
				if err != nil {
					return realtime.UserRef{ID: userID}
				}
				return realtime.UserRef{ID: u.ID, Name: u.DisplayName, Color: u.AvatarColor}
			},
			Now:     s.nowFn,
			Metrics: s.metrics,
		})
	}
	registrations := []struct {
		pattern string
		cap     routeCapability
		fn      http.HandlerFunc
	}{
		{"GET /static/", CapPublic, s.handleStatic},
		{"GET /plugins/", CapSession, s.handlePluginAsset},
		{"GET /favicon.ico", CapPublic, s.handleFavicon},
		{"GET /healthz", CapPublic, s.handleHealthz},
		{"GET /readyz", CapPublic, s.handleReadyz},

		{"GET /{$}", CapSession, s.handleHomeRedirect},
		{"GET /w/{ws}/home", CapMember, s.handleWorkspaceHome},
		{"POST /w/{ws}/home/todo/{blockID}", CapMember, s.handleWorkspaceHomeTodoTogglePost},
		{"POST /w/{ws}/home/pin", CapWorkspaceAdmin, s.handleWorkspaceHomePinPost},
		{"GET /w/{ws}/inbox", CapMember, s.handleWorkspaceInbox},
		{"GET /w/{ws}/p/{pageID}", CapPageView, s.handleWorkspacePage},
		{"GET /w/{ws}/p/{pageID}/comments", CapPageView, s.handleWorkspacePageComments},
		{"GET /w/{ws}/p/{pageID}/backlinks", CapPageView, s.handleWorkspacePageBacklinks},
		{"POST /w/{ws}/p/{pageID}/values", CapPageEdit, s.handleWorkspaceRowValuesPost},
		{"GET /w/{ws}/d/{collectionSlug}", CapPageView, s.handleCollectionSlugRedirect},
		{"GET /w/{ws}/search", CapMember, s.handleWorkspaceSearch},
		{"GET /w/{ws}/trash", CapMember, s.handleWorkspaceTrashGet},
		{"POST /w/{ws}/trash/{pageID}/restore", CapPageEdit, s.handleWorkspaceTrashRestorePost},
		{"POST /w/{ws}/trash/{pageID}/purge", CapPageEdit, s.handleWorkspaceTrashPurgePost},
		{"POST /w/{ws}/trash/{pageID}/unarchive", CapPageEdit, s.handleWorkspaceTrashUnarchivePost},
		{"POST /w/{ws}/trash/empty", CapMember, s.handleWorkspaceTrashEmptyPost},
		{"DELETE /api/v1/trash/{pageID}", CapPageEdit, s.handleAPITrashPageDelete},
		{"POST /api/v1/workspaces/{workspaceID}/trash/empty", CapMember, s.handleAPITrashEmpty},
		{"GET /p/{slug}", CapPublic, s.handleLegacyPageRedirect},

		{"GET /w/{ws}/settings", CapMember, s.handleSettingsRedirect},
		{"GET /w/{ws}/settings/account", CapMember, s.handleSettingsAccountGet},
		{"POST /w/{ws}/settings/account", CapMember, s.handleSettingsAccountPost},
		{"GET /w/{ws}/settings/servers", CapMember, s.handleSettingsServersGet},
		{"GET /w/{ws}/settings/mcp", CapMember, s.handleSettingsMCPGet},
		{"GET /w/{ws}/settings/appearance", CapMember, s.handleSettingsAppearanceGet},
		{"POST /w/{ws}/settings/appearance", CapMember, s.handleSettingsAppearancePost},
		{"GET /w/{ws}/settings/members", CapWorkspaceAdmin, s.handleSettingsMembersGet},
		{"POST /w/{ws}/settings/members", CapWorkspaceAdmin, s.handleSettingsMembersPost},
		{"GET /w/{ws}/settings/workspace", CapWorkspaceAdmin, s.handleSettingsWorkspaceGet},
		{"POST /w/{ws}/settings/workspace", CapWorkspaceAdmin, s.handleSettingsWorkspacePost},
		{"GET /w/{ws}/settings/audit", CapWorkspaceAdmin, s.handleSettingsAuditGet},

		{"GET /api/v1/pages", CapMember, s.handleAPIPagesList},
		{"POST /api/v1/pages", CapMember, s.handleAPIPageCreate},
		{"PATCH /api/v1/pages/{pageID}", CapPageEdit, s.handleAPIPagePatch},
		{"DELETE /api/v1/pages/{pageID}", CapPageEdit, s.handleAPIPageDelete},
		{"POST /api/v1/pages/{pageID}/restore", CapPageEdit, s.handleAPIPageRestore},
		{"POST /api/v1/pages/{pageID}/duplicate", CapPageView, s.handleAPIPageDuplicate},
		{"GET /api/v1/pages/{pageID}/bundle", CapPageView, s.handleAPIPageBundle},
		{"GET /api/v1/pages/{pageID}/export", CapPageView, s.handleAPIPageExport},
		{"GET /api/v1/pages/{pageID}/snapshot", CapPageView, s.handleAPIPageSnapshot},
		{"GET /api/v1/pages/{pageID}/history", CapPageEdit, s.handleAPIPageHistoryList},
		{"GET /api/v1/pages/{pageID}/history/{version}", CapPageEdit, s.handleAPIPageHistoryVersionGet},
		{"POST /api/v1/pages/{pageID}/history/{version}/restore", CapPageEdit, s.handleAPIPageHistoryVersionRestore},
		{"POST /api/v1/pages/{pageID}/ops", CapPageEdit, s.handleAPIPageOps},
		{"PATCH /api/v1/pages/{pageID}/ops", CapPageEdit, s.handleAPIPageOps},
		{"POST /api/v1/pages/{pageID}/leases", CapPageEdit, s.handleAPILeaseAcquire},
		{"DELETE /api/v1/pages/{pageID}/leases/{blockID}", CapPageEdit, s.handleAPILeaseRelease},
		{"GET /api/v1/pages/{pageID}/watch", CapPageView, s.handleAPIPageWatchGet},
		{"PUT /api/v1/pages/{pageID}/watch", CapPageView, s.handleAPIPageWatchPut},
		{"DELETE /api/v1/pages/{pageID}/watch", CapPageView, s.handleAPIPageWatchDelete},
		{"GET /api/v1/collections", CapMember, s.handleAPICollectionList},
		{"POST /api/v1/collections", CapMember, s.handleAPICollectionCreate},
		{"GET /api/v1/collections/{collectionID}/fragment", CapPageView, s.handleAPICollectionFragment},
		{"GET /api/v1/collections/{collectionID}/rows", CapPageView, s.handleAPICollectionRowsList},
		{"POST /api/v1/collections/{collectionID}/rows", CapPageEdit, s.handleAPICollectionRowCreate},
		{"PATCH /api/v1/rows/{pageID}/values", CapPageEdit, s.handleAPIRowValuesPatch},
		{"POST /api/v1/collections/{collectionID}/views", CapPageEdit, s.handleAPICollectionViewCreate},
		{"PATCH /api/v1/views/{viewID}", CapPageEdit, s.handleAPIViewPatch},
		{"DELETE /api/v1/views/{viewID}", CapPageEdit, s.handleAPIViewDelete},
		{"POST /api/v1/collections/{collectionID}/properties", CapPageEdit, s.handleAPICollectionPropertyCreate},
		{"GET /api/v1/collections/{collectionID}/properties/{propertyID}/dependencies", CapPageView, s.handleAPIPropertyDependenciesGet},
		{"PATCH /api/v1/properties/{propertyID}", CapPageEdit, s.handleAPIPropertyPatch},
		{"DELETE /api/v1/properties/{propertyID}", CapPageEdit, s.handleAPIPropertyDelete},
		{"GET /api/v1/collections/{collectionID}/templates", CapPageView, s.handleAPICollectionTemplatesList},
		{"POST /api/v1/collections/{collectionID}/templates", CapPageEdit, s.handleAPICollectionTemplateCreate},
		{"PATCH /api/v1/collections/{collectionID}/templates/{templateID}", CapPageEdit, s.handleAPICollectionTemplatePatch},
		{"DELETE /api/v1/collections/{collectionID}/templates/{templateID}", CapPageEdit, s.handleAPICollectionTemplateDelete},
		{"POST /api/v1/collections/{collectionID}/formula-preview", CapPageView, s.handleAPICollectionFormulaPreview},
		{"GET /api/v1/collections/{collectionID}/export.csv", CapPageView, s.handleAPICollectionExportCSV},
		{"POST /api/v1/collections/import-csv", CapMember, s.handleAPICollectionImportCSV},
		{"GET /api/v1/pages/{pageID}/threads", CapPageView, s.handleAPIPageThreadsList},
		{"POST /api/v1/pages/{pageID}/threads", CapPageComment, s.handleAPIPageThreadCreate},
		{"GET /api/v1/pages/{pageID}/mentionables", CapPageView, s.handleAPIPageMentionables},
		{"POST /api/v1/threads/{threadID}/comments", CapPageComment, s.handleAPIThreadCommentCreate},
		{"PATCH /api/v1/threads/{threadID}", CapPageComment, s.handleAPIThreadPatch},
		{"PATCH /api/v1/comments/{commentID}", CapPageComment, s.handleAPICommentPatch},
		{"POST /api/v1/comments/{commentID}/reactions", CapPageComment, s.handleAPICommentReactionAdd},
		{"DELETE /api/v1/comments/{commentID}/reactions", CapPageComment, s.handleAPICommentReactionRemove},
		{"GET /api/v1/search", CapMember, s.handleAPISearch},
		{"POST /api/v1/bookmarks/unfurl", CapMember, s.handleAPIBookmarkUnfurl},
		{"GET /api/v1/notifications", CapMember, s.handleAPINotificationsList},
		{"PATCH /api/v1/notifications/{notificationID}", CapMember, s.handleAPINotificationPatch},
		{"POST /api/v1/notifications/read-all", CapMember, s.handleAPINotificationsReadAll},
		{"POST /api/v1/access-requests/{requestID}/decide", CapPageFull, s.handleAPIAccessRequestDecide},
		{"GET /api/v1/pages/{pageID}/share", CapPageFull, s.handleAPIPageShareGet},
		{"POST /api/v1/pages/{pageID}/share/links", CapPageFull, s.handleAPIPageShareLinkCreate},
		{"DELETE /api/v1/share-links/{linkID}", CapPageFull, s.handleAPIShareLinkDelete},
		{"PATCH /api/v1/pages/{pageID}/share", CapPageFull, s.handleAPIPageSharePatch},
		{"POST /api/v1/pages/{pageID}/invite", CapPageFull, s.handleAPIPageInvite},
		{"PATCH /api/v1/pages/{pageID}/share/grants/{grantID}", CapPageFull, s.handleAPIPageShareGrantPatch},
		{"POST /api/v1/pages/{pageID}/access-requests", CapMember, s.handleAPIAccessRequestCreate},
		{"POST /api/v1/workspaces/{workspaceID}/invites", CapWorkspaceAdmin, s.handleAPIWorkspaceInviteCreate},
		{"POST /api/v1/files", CapPageEdit, s.handleAPIFileUpload},
		{"GET /api/v1/files/{fileID}", CapPageView, s.handleAPIFileServe},
		{"GET /f/{fileID}", CapPublic, s.handleAPIFileServe},
		{"POST /api/v1/ws-ticket", CapSession, s.handleAPIWSTicketCreate},
		{"GET /api/v1/ws", CapPublic, s.handleAPIWSConnect},
		{"POST /api/v1/workspaces/{workspaceID}/export", CapWorkspaceAdmin, s.handleAPIWorkspaceExportCreate},
		{"POST /api/v1/workspaces/{workspaceID}/import", CapWorkspaceAdmin, s.handleAPIWorkspaceImport},
		{"POST /api/v1/workspaces/{workspaceID}/import/notion", CapWorkspaceAdmin, s.handleAPIWorkspaceImportNotion},
		{"POST /api/v1/workspaces/{workspaceID}/import/markdown", CapWorkspaceAdmin, s.handleAPIWorkspaceImportMarkdown},
		{"POST /api/v1/workspaces/{workspaceID}/pages/import", CapMember, s.handleAPIPageSubtreeImport},
		{"GET /api/v1/workspaces/{workspaceID}/templates", CapMember, s.handleAPITemplateList},
		{"POST /api/v1/workspaces/{workspaceID}/templates", CapMember, s.handleAPITemplateCreate},
		{"PATCH /api/v1/workspaces/{workspaceID}/templates/{templateID}", CapMember, s.handleAPITemplateUpdate},
		{"DELETE /api/v1/workspaces/{workspaceID}/templates/{templateID}", CapMember, s.handleAPITemplateDelete},
		{"GET /api/v1/pub/duplicate/targets", CapSession, s.handleAPIPubDuplicateTargets},
		{"POST /api/v1/pub/duplicate", CapSession, s.handleAPIPublicPageDuplicate},
		{"POST /api/v1/transfer", CapSession, s.handleAPIPageTransfer},
		{"GET /api/v1/exports/{exportID}", CapWorkspaceAdmin, s.handleAPIWorkspaceExportDownload},
		{"GET /pub/{ws}/{slug}", CapPublic, s.handlePublicPageGet},
		{"GET /pub/{ws}/{slug}/{subPageID}", CapPublic, s.handlePublicSiteSubpageGet},
		{"GET /pub/{slug}", CapPublic, s.handlePublicPageGet},
		{"GET /robots.txt", CapPublic, s.handleRobotsTxt},
		{"GET /sitemap.xml", CapPublic, s.handleSitemapXML},
		{"GET /s/{token}", CapShareLink, s.handleShareLinkGet},
		{"POST /s/{token}", CapShareLink, s.handleShareLinkPost},
		{"GET /invites/{token}", CapPublic, s.handleInviteAcceptGet},
		{"POST /invites/{token}", CapSession, s.handleInviteAcceptPost},
		{"GET /api/v1/workspaces", CapSession, s.handleAPIWorkspaceList},
		{"POST /api/v1/workspaces", CapSession, s.handleAPIWorkspaceCreate},
		{"POST /api/v1/session/workspace", CapSession, s.handleAPISessionWorkspace},
		{"GET /api/v1/remotes", CapSession, s.handleAPIRemotesList},
		{"POST /api/v1/remotes", CapSession, s.handleAPIRemoteCreate},
		{"POST /api/v1/remotes/oauth/start", CapSession, s.handleAPIRemoteOAuthStart},
		{"GET /api/v1/remotes/oauth/callback", CapSession, s.handleAPIRemoteOAuthCallback},
		{"DELETE /api/v1/remotes/{connID}", CapSession, s.handleAPIRemoteDelete},
		{"GET /api/v1/remotes/{connID}/outbox", CapSession, s.handleAPIRemoteOutboxList},
		{"POST /api/v1/remotes/{connID}/outbox/flush", CapSession, s.handleAPIRemoteOutboxFlush},
		{"POST /api/v1/remotes/{connID}/outbox/{deviceSeq}/retry", CapSession, s.handleAPIRemoteOutboxRetry},
		{"DELETE /api/v1/remotes/{connID}/outbox/{deviceSeq}", CapSession, s.handleAPIRemoteOutboxDiscard},
		{"GET /r/{connID}", CapSession, s.handleRemoteProxy},
		{"GET /r/{connID}/{rest...}", CapSession, s.handleRemoteProxy},
		{"POST /r/{connID}/{rest...}", CapSession, s.handleRemoteProxy},
		{"PATCH /r/{connID}/{rest...}", CapSession, s.handleRemoteProxy},
		{"PUT /r/{connID}/{rest...}", CapSession, s.handleRemoteProxy},
		{"DELETE /r/{connID}/{rest...}", CapSession, s.handleRemoteProxy},
		{"PATCH /api/v1/me/preferences", CapSession, s.handleAPIPreferencesPatch},
		{"PATCH /api/v1/pages/{pageID}/state", CapSession, s.handleAPIPageStatePatch},
		{"PATCH /api/v1/pages/{pageID}/protection", CapPageView, s.handleAPIPageProtectionPatch},
		{"GET /api/v1/users/directory", CapSession, s.handleAPIUserDirectory},
		{"GET /api/v1/workspaces/{workspaceID}/members", CapWorkspaceAdmin, s.handleAPIWorkspaceMembersList},
		{"POST /api/v1/workspaces/{workspaceID}/members", CapWorkspaceAdmin, s.handleAPIWorkspaceMemberUpsert},
		{"DELETE /api/v1/workspaces/{workspaceID}/members/{membershipID}", CapWorkspaceAdmin, s.handleAPIWorkspaceMemberDelete},
		{"PATCH /api/v1/memberships/{membershipID}", CapWorkspaceAdmin, s.handleAPIMembershipPatch},
		{"GET /api/v1/workspaces/{workspaceID}/audit", CapWorkspaceAdmin, s.handleAPIWorkspaceAuditList},

		{"GET /login", CapPublic, s.handleLoginGet},
		{"POST /logout", CapSession, s.handleLogoutPost},
		{"GET /auth/oidc/login", CapPublic, s.handleOIDCLogin},
		{"GET /auth/oidc/callback", CapPublic, s.handleOIDCCallback},

		{"GET /.well-known/oauth-protected-resource", CapPublic, s.handleOAuthProtectedResource},
		{"GET /.well-known/oauth-authorization-server", CapPublic, s.handleOAuthServerMetadata},
		{"POST /oauth/register", CapPublic, s.handleOAuthRegister},
		{"GET /oauth/authorize", CapPublic, s.handleOAuthAuthorize},
		{"POST /oauth/authorize", CapSession, s.handleOAuthAuthorizePost},
		{"POST /oauth/token", CapPublic, s.handleOAuthToken},

		{"GET /mcp", CapSession, s.handleMCP},
		{"POST /mcp", CapSession, s.handleMCP},
		{"DELETE /mcp", CapSession, s.handleMCP},
	}

	for _, reg := range registrations {
		if err := s.handleFunc(reg.pattern, reg.cap, reg.fn); err != nil {
			return err
		}
	}
	s.RegisterUpdaterRoutes(nil)
	return s.verifyRegisteredRoutes()
}

func (s *Server) buildAdminHandler() http.Handler {
	adminMux := http.NewServeMux()
	adminMux.Handle("GET /metrics", s.metrics.Handler())
	adminMux.HandleFunc("/debug/pprof/", pprof.Index)
	adminMux.HandleFunc("/debug/pprof/cmdline", pprof.Cmdline)
	adminMux.HandleFunc("/debug/pprof/profile", pprof.Profile)
	adminMux.HandleFunc("/debug/pprof/symbol", pprof.Symbol)
	adminMux.HandleFunc("/debug/pprof/trace", pprof.Trace)
	return adminMux
}
