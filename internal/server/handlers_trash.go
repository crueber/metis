package server

import (
	"errors"
	"net/http"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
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

	if err := s.ensureSidebarWindow(ctx, &wctx, ""); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load pages.", true)
		return
	}
	sidebarPages := wctx.sidebarPages
	favSummaries, _ := s.deps.Store.ListFavoritePages(ctx, wctx.principal.UserID, wctx.ws.ID, 50)

	trashed, err := s.deps.Store.ListTrashedPages(ctx, wctx.ws.ID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load trash.", true)
		return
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
		deletedLabel := "Recently"
		if pg.DeletedAt != nil {
			deletedLabel = formatRelativeTime(now, *pg.DeletedAt)
		}
		items = append(items, view.TrashedPageItem{
			ID:            pg.ID,
			Title:         pg.Title,
			Kind:          pg.Kind,
			ContainerName: wctx.ws.Name,
			DeletedLabel:  deletedLabel,
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: "/w/" + wctx.ws.Slug + "/home"},
		{Label: "Trash", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "trash", "Trash", "", crumbs, nil, sidebarPages, favSummaries)
	notice := ""
	if r.URL.Query().Get("notice") == "restored" {
		notice = "Page restored."
	}

	s.renderScreenHTML(w, r, http.StatusOK, "trash", view.TrashData{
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
	s.publishPageACLChanged(ctx, wctx.ws.ID, restored.ID)
	http.Redirect(w, r, "/w/"+wctx.ws.Slug+"/p/"+restored.ID, http.StatusSeeOther)
}

// POST /api/v1/pages/{pageID}/duplicate
func (s *Server) handleAPIPageDuplicate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, src, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || src.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, src) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have access to this page.", false, nil)
		return
	}
	if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, src.ParentPageID) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to duplicate this page here.", false, nil)
		return
	}

	// Check whether src or any ancestor is restricted. Duplicating a restricted page
	// requires share capability (full access / workspace admin) and clones restriction,
	// general_role, owner, and page_acl grants atomically so the copy never widens access.
	var restrictedSrc *store.Page
	var copyACLPageIDs []string
	if src.Restricted {
		cp := src
		restrictedSrc = &cp
		copyACLPageIDs = append(copyACLPageIDs, src.ID)
	}
	if chain, aerr := s.deps.Store.GetPageAncestry(r.Context(), ws.ID, src.ID); aerr == nil {
		for i := len(chain) - 1; i >= 0; i-- {
			if chain[i].Restricted {
				if restrictedSrc == nil {
					cp := chain[i]
					restrictedSrc = &cp
				}
				if chain[i].ID != src.ID {
					copyACLPageIDs = append(copyACLPageIDs, chain[i].ID)
				}
				break
			}
		}
	}
	if restrictedSrc != nil && !s.canSharePageACL(r.Context(), w, r, ws, mem, src) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Full access is required to duplicate a restricted page.", false, nil)
		return
	}

	if src.Kind == "row" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Row pages cannot be duplicated as standalone pages.", false, nil)
		return
	}

	title := strings.TrimSpace(src.Title)
	if title == "" {
		title = "Untitled"
	}
	dupCtx := r.Context()
	if bundle, berr := s.deps.Store.ResolveWorkspaceBundle(dupCtx, p.UserID, ws.Slug); berr == nil {
		pageByID := make(map[string]store.Page, len(bundle.SidebarPages))
		for _, sp := range bundle.SidebarPages {
			pageByID[sp.ID] = sp
		}
		snap := bundle.ACLSnapshot
		dupCtx = withACLBatchContext(dupCtx, &snap, pageByID)
	}
	dupIn := store.DuplicatePageInput{
		WorkspaceID:        ws.ID,
		SourcePageID:       src.ID,
		ParentPageID:       src.ParentPageID,
		OwnerMemberID:      src.OwnerMemberID,
		Title:              title + " (Copy)",
		Icon:               src.Icon,
		CopyACLFromPageIDs: copyACLPageIDs,
		ActorID:            p.UserID,
		Now:                s.nowFn().UTC(),
		CanViewRow: func(rp store.Page) bool {
			return s.canViewPageACL(dupCtx, nil, nil, ws, mem, rp)
		},
	}
	if restrictedSrc != nil {
		dupIn.Restricted = true
		dupIn.GeneralRole = restrictedSrc.GeneralRole
	}
	copyPg, err := s.deps.Store.DuplicatePage(dupCtx, dupIn)
	if errors.Is(err, store.ErrInvalidMove) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		return
	}
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to duplicate page.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_duplicate", "page", copyPg.ID, "allow", ws.ID, map[string]any{"source_page_id": src.ID})
	s.publishTreeInv(r.Context(), ws.ID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"page": map[string]any{
			"id":    copyPg.ID,
			"title": copyPg.Title,
			"slug":  copyPg.Slug,
		},
	})
}
