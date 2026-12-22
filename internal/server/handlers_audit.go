package server

import (
	"context"
	"encoding/csv"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/audit"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/metrics"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func (s *Server) handleSettingsAuditGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	if !isWorkspaceAdmin(wctx.mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		s.renderSettingsAuditForbidden(w, r, wctx)
		return
	}

	ctx := r.Context()
	_ = s.ensureSidebarWindow(ctx, &wctx, "")
	sidebarPages := wctx.sidebarPages
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	q := r.URL.Query()
	actionFilter := strings.TrimSpace(q.Get("action"))
	actorFilter := strings.TrimSpace(q.Get("actor_id"))
	sinceRaw := strings.TrimSpace(q.Get("since"))
	untilRaw := strings.TrimSpace(q.Get("until"))
	cursor := strings.TrimSpace(q.Get("cursor"))

	filter := store.AuditFilter{
		WorkspaceID: wctx.ws.ID,
		Action:      actionFilter,
		ActorID:     actorFilter,
		Since:       normalizeAuditDateBound(sinceRaw, false),
		Until:       normalizeAuditDateBound(untilRaw, true),
		Cursor:      cursor,
		Limit:       50,
	}

	chainStatus := s.buildAuditChainStatus(ctx)
	facets, _ := s.deps.Store.ListWorkspaceAuditFacets(ctx, wctx.ws.ID)
	members, _ := s.deps.Store.ListWorkspaceMembers(ctx, wctx.ws.ID)
	memberNames := buildAuditMemberNameMap(members)

	var errMsg string
	res, err := s.deps.Store.ListAuditEventsFiltered(ctx, filter)
	if err != nil {
		errMsg = "Invalid filter or unable to load audit events."
		res = store.AuditPageResult{}
	}

	items := s.buildAuditEventItems(res.Items, memberNames)
	actorOpts := buildAuditActorOptions(facets.Actors, memberNames)

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Audit Log", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_audit", "Audit Log", "", crumbs, nil, sidebarPages, favSummaries)
	s.renderScreenHTML(w, r, http.StatusOK, "settings_audit", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "audit",
		CanManageWorkspace: true,
		WorkspaceID:        wctx.ws.ID,
		WorkspaceName:      wctx.ws.Name,
		WorkspaceSlug:      wctx.ws.Slug,
		Notice:             settingsNoticeFromQuery(r),
		Error:              errMsg,
		AuditChain:         chainStatus,
		AuditActions:       facets.Actions,
		AuditActors:        actorOpts,
		AuditEvents:        items,
		AuditFilterAction:  actionFilter,
		AuditFilterActorID: actorFilter,
		AuditFilterSince:   sinceRaw,
		AuditFilterUntil:   untilRaw,
		AuditHasMore:       res.HasMore,
		AuditNextCursor:    res.NextCursor,
	})
}

func (s *Server) renderSettingsAuditForbidden(w http.ResponseWriter, r *http.Request, wctx workspaceContext) {
	ctx := r.Context()
	_ = s.ensureSidebarWindow(ctx, &wctx, "")
	sidebarPages := wctx.sidebarPages
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)
	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: fmt.Sprintf("/w/%s/home", wctx.ws.Slug)},
		{Label: "Settings", Href: fmt.Sprintf("/w/%s/settings/account", wctx.ws.Slug)},
		{Label: "Audit Log", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "settings_audit", "Audit Log", "", crumbs, nil, sidebarPages, favSummaries)
	s.renderScreenHTML(w, r, http.StatusForbidden, "settings_audit", view.SettingsData{
		Shell:              shell,
		ActiveSection:      "audit",
		CanManageWorkspace: false,
		Forbidden:          true,
	})
}

// GET /api/v1/workspaces/{workspaceID}/audit
func (s *Server) handleAPIWorkspaceAuditList(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	if wsID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}

	ctx := r.Context()
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, wsID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, merr := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, p.UserID)
	if merr != nil || !isWorkspaceAdmin(mem.Role) {
		s.metrics.IncCounterWithLabels("metis_authz_denied_total", metrics.Labels{"capability": string(CapWorkspaceAdmin)})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace admin access required.", false, nil)
		return
	}

	q := r.URL.Query()
	format := strings.ToLower(strings.TrimSpace(q.Get("format")))
	if format == "" {
		format = "json"
	}
	if format != "json" && format != "csv" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "format must be json or csv.", false, []FieldError{{Field: "format", Code: "invalid"}})
		return
	}
	download := q.Get("download") == "1" || strings.EqualFold(strings.TrimSpace(q.Get("download")), "true")

	limit := 50
	if rawLim := strings.TrimSpace(q.Get("limit")); rawLim != "" {
		n, perr := strconv.Atoi(rawLim)
		if perr != nil || n <= 0 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "limit must be a positive integer.", false, []FieldError{{Field: "limit", Code: "invalid"}})
			return
		}
		if n > 200 {
			n = 200
		}
		limit = n
	}

	baseFilter := store.AuditFilter{
		WorkspaceID: ws.ID,
		Action:      strings.TrimSpace(q.Get("action")),
		ActorID:     strings.TrimSpace(q.Get("actor_id")),
		Since:       normalizeAuditDateBound(strings.TrimSpace(q.Get("since")), false),
		Until:       normalizeAuditDateBound(strings.TrimSpace(q.Get("until")), true),
		Cursor:      strings.TrimSpace(q.Get("cursor")),
		Limit:       limit,
	}

	members, _ := s.deps.Store.ListWorkspaceMembers(ctx, ws.ID)
	memberNames := buildAuditMemberNameMap(members)

	if format == "csv" {
		const maxCSVExportRows = 5000
		exportRows := make([]store.AuditEvent, 0, 128)
		curFilter := baseFilter
		if strings.TrimSpace(q.Get("limit")) == "" {
			curFilter.Limit = 200
		}
		for len(exportRows) < maxCSVExportRows {
			pageRes, ferr := s.deps.Store.ListAuditEventsFiltered(ctx, curFilter)
			if ferr != nil {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", ferr.Error(), false, nil)
				return
			}
			for _, evt := range pageRes.Items {
				exportRows = append(exportRows, evt)
				if len(exportRows) >= maxCSVExportRows {
					break
				}
			}
			if !pageRes.HasMore || pageRes.NextCursor == "" || strings.TrimSpace(q.Get("limit")) != "" {
				break
			}
			curFilter.Cursor = pageRes.NextCursor
		}

		items := s.buildAuditEventItems(exportRows, memberNames)
		filename := sanitizeAuditExportFilename(ws.Slug, "csv")
		w.Header().Set("Content-Type", "text/csv; charset=utf-8")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
		w.Header().Set("Cache-Control", "no-store")
		w.WriteHeader(http.StatusOK)

		cw := csv.NewWriter(w)
		_ = cw.Write([]string{"id", "created_at", "workspace_id", "actor_id", "actor_name", "actor_kind", "action", "target_type", "target_id", "outcome", "ip", "metadata"})
		for _, it := range items {
			_ = cw.Write([]string{
				csvSafeAuditCell(it.ID),
				csvSafeAuditCell(it.CreatedAt),
				csvSafeAuditCell(ws.ID),
				csvSafeAuditCell(it.ActorID),
				csvSafeAuditCell(it.ActorName),
				csvSafeAuditCell(it.ActorKind),
				csvSafeAuditCell(it.Action),
				csvSafeAuditCell(it.TargetType),
				csvSafeAuditCell(it.TargetID),
				csvSafeAuditCell(it.Outcome),
				csvSafeAuditCell(it.IP),
				csvSafeAuditCell(it.Metadata),
			})
		}
		cw.Flush()
		return
	}

	res, err := s.deps.Store.ListAuditEventsFiltered(ctx, baseFilter)
	if err != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}

	chainStatus := s.buildAuditChainStatus(ctx)
	facets, _ := s.deps.Store.ListWorkspaceAuditFacets(ctx, ws.ID)
	actorOpts := buildAuditActorOptions(facets.Actors, memberNames)
	if facets.Actions == nil {
		facets.Actions = []string{}
	}
	items := s.buildAuditEventItems(res.Items, memberNames)

	if download {
		filename := sanitizeAuditExportFilename(ws.Slug, "json")
		w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename=%q`, filename))
	}
	writeJSON(w, http.StatusOK, map[string]any{
		"workspace_id": ws.ID,
		"chain":        chainStatus,
		"facets": map[string]any{
			"actions": facets.Actions,
			"actors":  actorOpts,
		},
		"items":       items,
		"has_more":    res.HasMore,
		"next_cursor": res.NextCursor,
	})
}

func (s *Server) buildAuditChainStatus(ctx context.Context) view.AuditChainStatus {
	ok, err := s.deps.Store.VerifyAuditChain(ctx)
	count, headHash, headErr := s.deps.Store.AuditChainHead(ctx)
	status := view.AuditChainStatus{
		OK:       err == nil && ok,
		Checked:  count,
		HeadHash: shortAuditHash(headHash),
	}
	if err != nil {
		status.OK = false
		status.Error = "verification_failed"
	} else if !ok {
		status.Error = "hash_chain_mismatch"
	} else if headErr != nil {
		status.Error = "head_unavailable"
	}
	return status
}

func shortAuditHash(h string) string {
	h = strings.TrimSpace(h)
	if len(h) > 12 {
		return h[:12]
	}
	return h
}

func normalizeAuditDateBound(raw string, isEnd bool) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if len(raw) == 10 {
		if t, err := time.Parse("2006-01-02", raw); err == nil {
			if isEnd {
				return t.UTC().Add(24*time.Hour - time.Millisecond).Format("2006-01-02T15:04:05.000Z")
			}
			return t.UTC().Format("2006-01-02T15:04:05.000Z")
		}
	}
	return raw
}

func buildAuditMemberNameMap(members []store.WorkspaceMember) map[string]string {
	out := make(map[string]string, len(members))
	for _, m := range members {
		name := strings.TrimSpace(m.DisplayName)
		if name != "" {
			out[m.UserID] = name
		}
	}
	return out
}

func resolveAuditActorName(actorID, actorKind string, memberNames map[string]string, fallbackName string) string {
	if actorID != "" {
		if n := strings.TrimSpace(memberNames[actorID]); n != "" {
			return n
		}
		if n := strings.TrimSpace(fallbackName); n != "" {
			return n
		}
		return "Member"
	}
	switch actorKind {
	case "system":
		return "System"
	case "share_link":
		return "Share link"
	default:
		return "Anonymous"
	}
}

func buildAuditActorOptions(facets []store.AuditActorFacet, memberNames map[string]string) []view.AuditActorOption {
	out := make([]view.AuditActorOption, 0, len(facets))
	for _, af := range facets {
		if af.ActorID == "" {
			continue
		}
		out = append(out, view.AuditActorOption{
			ID:   af.ActorID,
			Name: resolveAuditActorName(af.ActorID, "user", memberNames, af.DisplayName),
		})
	}
	return out
}

func (s *Server) buildAuditEventItems(events []store.AuditEvent, memberNames map[string]string) []view.AuditEventItem {
	now := s.nowFn().UTC()
	items := make([]view.AuditEventItem, 0, len(events))
	for _, evt := range events {
		items = append(items, view.AuditEventItem{
			ID:         evt.ID,
			CreatedAt:  evt.CreatedAt.UTC().Format(time.RFC3339),
			TimeLabel:  formatRelativeTime(now, evt.CreatedAt),
			ActorID:    evt.ActorID,
			ActorName:  resolveAuditActorName(evt.ActorID, evt.ActorKind, memberNames, ""),
			ActorKind:  evt.ActorKind,
			Action:     evt.Action,
			TargetType: evt.TargetType,
			TargetID:   evt.TargetID,
			Outcome:    evt.Outcome,
			IP:         audit.TruncateIP(evt.IP),
			Metadata:   audit.RedactMetadata(nil, evt.Metadata),
		})
	}
	return items
}

func csvSafeAuditCell(v string) string {
	if v == "" {
		return ""
	}
	switch v[0] {
	case '=', '+', '-', '@', '\t', '\r':
		return "'" + v
	}
	return v
}

func sanitizeAuditExportFilename(wsSlug, ext string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(strings.TrimSpace(wsSlug)) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	slug := b.String()
	if slug == "" {
		slug = "workspace"
	}
	return fmt.Sprintf("audit-%s.%s", slug, ext)
}
