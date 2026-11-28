package server

import (
	"errors"
	"net/http"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

// GET /w/{ws}/trash
func (s *Server) handleWorkspaceTrashGet(w http.ResponseWriter, r *http.Request) {
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	ctx := r.Context()

	teamspaces, err := s.deps.Store.ListTeamspaces(ctx, wctx.ws.ID, false)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load teamspaces.", true)
		return
	}
	sidebarPages, err := s.deps.Store.ListSidebarPages(ctx, wctx.ws.ID, wctx.principal.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load pages.", true)
		return
	}
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	trashed, err := s.deps.Store.ListTrashedPages(ctx, wctx.ws.ID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load trash.", true)
		return
	}

	tsNames := make(map[string]string, len(teamspaces))
	for _, ts := range teamspaces {
		tsNames[ts.ID] = ts.Name
	}

	now := s.nowFn().UTC()
	items := make([]view.TrashedPageItem, 0, len(trashed))
	for _, pg := range trashed {
		checkPg := pg
		checkPg.DeletedAt = nil
		checkPg.ArchivedAt = nil
		if !s.evaluatePageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg, acl.CapDelete).Allowed {
			continue
		}
		container := "My Docs"
		if pg.TeamspaceID != nil {
			if name, ok := tsNames[*pg.TeamspaceID]; ok && name != "" {
				container = name
			}
		}
		deletedLabel := "Recently"
		if pg.DeletedAt != nil {
			deletedLabel = formatRelativeTime(now, *pg.DeletedAt)
		}
		items = append(items, view.TrashedPageItem{
			ID:            pg.ID,
			Title:         pg.Title,
			Kind:          pg.Kind,
			ContainerName: container,
			DeletedLabel:  deletedLabel,
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: "/w/" + wctx.ws.Slug + "/home"},
		{Label: "Trash", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "trash", "Trash", "", crumbs, nil, teamspaces, sidebarPages, favSummaries)
	notice := ""
	if r.URL.Query().Get("notice") == "restored" {
		notice = "Page restored."
	}

	s.renderHTML(w, http.StatusOK, "trash", view.TrashData{
		Shell:  shell,
		Pages:  items,
		Notice: notice,
	})
}

// POST /w/{ws}/trash/{pageID}/restore
func (s *Server) handleWorkspaceTrashRestorePost(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	pg, err := s.deps.Store.GetPageByID(ctx, wctx.ws.ID, pageID)
	if errors.Is(err, store.ErrNotFound) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
		return
	}
	checkPg := pg
	checkPg.DeletedAt = nil
	checkPg.ArchivedAt = nil
	if !s.evaluatePageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg, acl.CapDelete).Allowed {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to restore this page.", false)
		return
	}

	restored, err := s.deps.Store.RestorePage(ctx, wctx.ws.ID, pg.ID, wctx.principal.UserID, s.nowFn().UTC())
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to restore page.", true)
		return
	}
	s.recordAudit(ctx, r, wctx.principal.UserID, "user", "page_restore", "page", restored.ID, "allow", wctx.ws.ID, nil)
	s.publishTreeInv(ctx, wctx.ws.ID)
	http.Redirect(w, r, "/w/"+wctx.ws.Slug+"/p/"+restored.ID, http.StatusSeeOther)
}
