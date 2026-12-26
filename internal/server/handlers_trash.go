package server

import (
	"context"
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

	archivedPages, _ := s.deps.Store.ListArchivedPages(ctx, wctx.ws.ID)
	archivedItems := make([]view.ArchivedPageItem, 0, len(archivedPages))
	for _, pg := range archivedPages {
		if !s.canViewPageACL(ctx, nil, nil, wctx.ws, wctx.mem, pg) {
			continue
		}
		checkPg := pg
		checkPg.ArchivedAt = nil
		archLabel := "Recently"
		if pg.ArchivedAt != nil {
			archLabel = formatRelativeTime(now, *pg.ArchivedAt)
		}
		archivedItems = append(archivedItems, view.ArchivedPageItem{
			ID:            pg.ID,
			Title:         fallbackTitle(pg.Title),
			Kind:          pg.Kind,
			ContainerName: wctx.ws.Name,
			ArchivedLabel: archLabel,
			Href:          "/w/" + wctx.ws.Slug + "/p/" + pg.ID,
			CanUnarchive:  s.canEditPageACL(ctx, nil, nil, wctx.ws, wctx.mem, checkPg),
		})
	}

	crumbs := []view.Breadcrumb{
		{Label: wctx.ws.Name, Href: "/w/" + wctx.ws.Slug + "/home"},
		{Label: "Trash", IsCurrent: true},
	}
	shell := s.buildShellData(ctx, w, r, wctx, "trash", "Trash", "", crumbs, nil, sidebarPages, favSummaries)
	notice := ""
	switch r.URL.Query().Get("notice") {
	case "restored":
		notice = "Page restored."
	case "purged":
		notice = "Page permanently deleted."
	case "emptied":
		notice = "Trash emptied."
	case "unarchived":
		notice = "Page unarchived."
	}

	s.renderScreenHTML(w, r, http.StatusOK, "trash", view.TrashData{
		Shell:    shell,
		Pages:    items,
		Archived: archivedItems,
		Notice:   notice,
	})
}

func (s *Server) cleanupPurgedBlobs(ctx context.Context, rep store.PurgeReport) {
	if s.blobSvc == nil || len(rep.OrphanedSHA256) == 0 {
		return
	}
	for _, sha := range rep.OrphanedSHA256 {
		_ = s.blobSvc.DeleteUnreferencedBlob(ctx, sha)
	}
}

// POST /w/{ws}/trash/{pageID}/purge
func (s *Server) handleWorkspaceTrashPurgePost(w http.ResponseWriter, r *http.Request) {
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
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt == nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Trashed page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
		return
	}
	checkPg := pg
	checkPg.DeletedAt = nil
	checkPg.ArchivedAt = nil
	dec := s.evaluatePageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg, acl.CapDelete)
	if !dec.Caps.Has(acl.CapView) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Trashed page not found.", false)
		return
	}
	if !dec.Allowed {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to permanently delete this page.", false)
		return
	}

	rep, err := s.deps.Store.PurgeTrashedPages(ctx, wctx.ws.ID, []string{pg.ID}, s.nowFn().UTC())
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to permanently delete page.", true)
		return
	}
	s.cleanupPurgedBlobs(ctx, rep)
	s.recordAudit(ctx, r, wctx.principal.UserID, "user", "page_purge", "page", pg.ID, "allow", wctx.ws.ID, nil)
	http.Redirect(w, r, "/w/"+wctx.ws.Slug+"/trash?notice=purged", http.StatusSeeOther)
}

// POST /w/{ws}/trash/empty
func (s *Server) handleWorkspaceTrashEmptyPost(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	wctx, ok := s.resolveWorkspace(w, r)
	if !ok {
		return
	}
	ctx := r.Context()
	trashed, err := s.deps.Store.ListTrashedPages(ctx, wctx.ws.ID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load trash.", true)
		return
	}
	seedIDs := make([]string, 0, len(trashed))
	for _, pg := range trashed {
		checkPg := pg
		checkPg.DeletedAt = nil
		checkPg.ArchivedAt = nil
		if s.evaluatePageACL(ctx, nil, nil, wctx.ws, wctx.mem, checkPg, acl.CapDelete).Allowed {
			seedIDs = append(seedIDs, pg.ID)
		}
	}
	rep, err := s.deps.Store.PurgeTrashedPages(ctx, wctx.ws.ID, seedIDs, s.nowFn().UTC())
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to empty trash.", true)
		return
	}
	s.cleanupPurgedBlobs(ctx, rep)
	s.recordAudit(ctx, r, wctx.principal.UserID, "user", "trash_empty", "workspace", wctx.ws.ID, "allow", wctx.ws.ID, map[string]any{"pages_purged": rep.PagesPurged})
	http.Redirect(w, r, "/w/"+wctx.ws.Slug+"/trash?notice=emptied", http.StatusSeeOther)
}

// POST /w/{ws}/trash/{pageID}/unarchive
func (s *Server) handleWorkspaceTrashUnarchivePost(w http.ResponseWriter, r *http.Request) {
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
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
		return
	}
	checkPg := pg
	checkPg.ArchivedAt = nil
	if !s.canViewPageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if !s.canEditPageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to unarchive this page.", false)
		return
	}
	if _, err := s.deps.Store.SetPageArchived(ctx, wctx.ws.ID, pg.ID, false, wctx.principal.UserID, s.nowFn().UTC()); err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to unarchive page.", true)
		return
	}
	s.invalidatePageRender(pg.ID)
	s.recordAudit(ctx, r, wctx.principal.UserID, "user", "page_unarchive", "page", pg.ID, "allow", wctx.ws.ID, nil)
	s.publishTreeInv(ctx, wctx.ws.ID)
	s.publishPageACLChanged(ctx, wctx.ws.ID, pg.ID)
	next := sanitizeNext(r.FormValue("next"))
	if next == "" {
		next = "/w/" + wctx.ws.Slug + "/p/" + pg.ID
	}
	// #nosec G710 -- next is sanitizeNext output or a local /w/{slug}/p/{id} fallback
	http.Redirect(w, r, next, http.StatusSeeOther)
}

// DELETE /api/v1/trash/{pageID}
func (s *Server) handleAPITrashPageDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt == nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Trashed page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	checkPg := pg
	checkPg.DeletedAt = nil
	checkPg.ArchivedAt = nil
	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, checkPg, acl.CapDelete)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Trashed page not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to permanently delete this page.", false, nil)
		return
	}
	rep, err := s.deps.Store.PurgeTrashedPages(r.Context(), ws.ID, []string{pg.ID}, s.nowFn().UTC())
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to permanently delete page.", true, nil)
		return
	}
	s.cleanupPurgedBlobs(r.Context(), rep)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_purge", "page", pg.ID, "allow", ws.ID, nil)
	w.WriteHeader(http.StatusNoContent)
}

// POST /api/v1/workspaces/{workspaceID}/trash/empty
func (s *Server) handleAPITrashEmpty(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) || ws.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if errors.Is(merr, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if merr != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify workspace membership.", true, nil)
		return
	}
	trashed, err := s.deps.Store.ListTrashedPages(r.Context(), ws.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load trash.", true, nil)
		return
	}
	seedIDs := make([]string, 0, len(trashed))
	for _, pg := range trashed {
		checkPg := pg
		checkPg.DeletedAt = nil
		checkPg.ArchivedAt = nil
		if s.evaluatePageACL(r.Context(), nil, nil, ws, mem, checkPg, acl.CapDelete).Allowed {
			seedIDs = append(seedIDs, pg.ID)
		}
	}
	rep, err := s.deps.Store.PurgeTrashedPages(r.Context(), ws.ID, seedIDs, s.nowFn().UTC())
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to empty trash.", true, nil)
		return
	}
	s.cleanupPurgedBlobs(r.Context(), rep)
	s.recordAudit(r.Context(), r, p.UserID, "user", "trash_empty", "workspace", ws.ID, "allow", ws.ID, map[string]any{"pages_purged": rep.PagesPurged})
	writeJSON(w, http.StatusOK, map[string]any{
		"purged_pages": rep.PagesPurged,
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
	dec := s.evaluatePageACL(ctx, w, r, wctx.ws, wctx.mem, checkPg, acl.CapDelete)
	if !dec.Caps.Has(acl.CapView) {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if !dec.Allowed {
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
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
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
