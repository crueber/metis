package server

import (
	"database/sql"
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/ids"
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
	if !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, src.TeamspaceID, src.ParentPageID) {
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

	title := strings.TrimSpace(src.Title)
	if title == "" {
		title = "Untitled"
	}
	createIn := store.CreatePageInput{
		WorkspaceID:        ws.ID,
		TeamspaceID:        src.TeamspaceID,
		ParentPageID:       src.ParentPageID,
		OwnerMemberID:      src.OwnerMemberID,
		Kind:               "doc",
		Title:              title + " (Copy)",
		Icon:               src.Icon,
		CreatedBy:          p.UserID,
		CopyACLFromPageIDs: copyACLPageIDs,
	}
	if restrictedSrc != nil {
		createIn.Restricted = true
		createIn.GeneralRole = restrictedSrc.GeneralRole
	}
	copyPg, err := s.deps.Store.CreatePage(r.Context(), createIn)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to duplicate page.", true, nil)
		return
	}

	srcBlocks, err := s.deps.Store.ListLiveBlocksByPage(r.Context(), src.ID)
	if err == nil && len(srcBlocks) > 0 {
		now := s.nowFn().UTC()
		batchID := ids.New()
		idMap := make(map[string]string, len(srcBlocks))
		for _, b := range srcBlocks {
			idMap[b.ID] = ids.New()
		}
		_ = s.deps.Store.WithTx(r.Context(), func(tx *sql.Tx) error {
			newVer, berr := s.deps.Store.BumpPageVersionTx(r.Context(), tx, ws.ID, copyPg.ID, p.UserID, nil, now)
			if berr != nil {
				return berr
			}
			for _, b := range srcBlocks {
				var newParent *string
				if b.ParentBlockID != nil {
					if mapped, ok := idMap[*b.ParentBlockID]; ok {
						v := mapped
						newParent = &v
					}
				}
				nb := store.Block{
					ID:            idMap[b.ID],
					WorkspaceID:   ws.ID,
					PageID:        copyPg.ID,
					ParentBlockID: newParent,
					Depth:         b.Depth,
					OrderKey:      b.OrderKey,
					Type:          b.Type,
					Props:         b.Props,
					PlainText:     b.PlainText,
					Version:       1,
					CreatedBy:     p.UserID,
					UpdatedBy:     p.UserID,
					CreatedAt:     now,
					UpdatedAt:     now,
				}
				inserted, ierr := s.deps.Store.InsertBlockTx(r.Context(), tx, nb)
				if ierr != nil {
					return ierr
				}
				rawAfter, _ := json.Marshal(inserted)
				afterStr := string(rawAfter)
				_, _ = s.deps.Store.AppendBlockRevisionTx(r.Context(), tx, store.BlockRevision{
					WorkspaceID:  ws.ID,
					PageID:       copyPg.ID,
					BlockID:      inserted.ID,
					PageVersion:  newVer,
					BlockVersion: 1,
					Op:           "insert",
					OpID:         ids.New(),
					BatchID:      batchID,
					ActorID:      p.UserID,
					After:        &afterStr,
					CreatedAt:    now,
				})
				_ = s.deps.Store.UpsertBlockFTSTx(r.Context(), tx, ws.ID, copyPg.ID, inserted.ID, copyPg.Title, inserted.PlainText)
			}
			return s.deps.Store.RebuildPageFTSBodyTx(r.Context(), tx, ws.ID, copyPg.ID)
		})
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
