package server

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"sort"
	"strings"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/blob"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/page"
	"git.packden.us/crueber/metis/internal/store"
)

type templateBlockSnapshot struct {
	ID            string          `json:"id"`
	ParentBlockID *string         `json:"parent_block_id,omitempty"`
	ParentID      *string         `json:"parent_id,omitempty"`
	Depth         int             `json:"depth,omitempty"`
	OrderKey      string          `json:"order_key,omitempty"`
	Type          string          `json:"type"`
	Props         json.RawMessage `json:"props"`
}

type pageTemplateDTO struct {
	ID          string                  `json:"id"`
	WorkspaceID string                  `json:"workspace_id"`
	Name        string                  `json:"name"`
	Description string                  `json:"description"`
	Icon        *string                 `json:"icon,omitempty"`
	Cover       *string                 `json:"cover,omitempty"`
	Blocks      []templateBlockSnapshot `json:"blocks"`
	CreatedBy   string                  `json:"created_by"`
	CreatedAt   string                  `json:"created_at"`
	UpdatedAt   string                  `json:"updated_at"`
}

func toPageTemplateDTO(pt store.PageTemplate) pageTemplateDTO {
	var blocks []templateBlockSnapshot
	if strings.TrimSpace(pt.BlocksJSON) != "" {
		_ = json.Unmarshal([]byte(pt.BlocksJSON), &blocks)
	}
	if blocks == nil {
		blocks = []templateBlockSnapshot{}
	}
	return pageTemplateDTO{
		ID:          pt.ID,
		WorkspaceID: pt.WorkspaceID,
		Name:        pt.Name,
		Description: pt.Description,
		Icon:        pt.Icon,
		Cover:       pt.Cover,
		Blocks:      blocks,
		CreatedBy:   pt.CreatedBy,
		CreatedAt:   pt.CreatedAt.UTC().Format("2006-01-02T15:04:05Z"),
		UpdatedAt:   pt.UpdatedAt.UTC().Format("2006-01-02T15:04:05Z"),
	}
}

func isReadOnlyPrincipalTier(u store.User, mem store.Membership) bool {
	if mem.Role == "guest" {
		return true
	}
	if u.OIDCTier == "metis_guest" && !(u.OIDCIssuer != nil && u.IsInstanceAdmin) {
		return true
	}
	return false
}

// GET /api/v1/workspaces/{workspaceID}/templates
func (s *Server) handleAPITemplateList(w http.ResponseWriter, r *http.Request) {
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
	if _, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID); err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}

	raw, err := s.deps.Store.ListPageTemplates(r.Context(), ws.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list page templates.", true, nil)
		return
	}
	out := make([]pageTemplateDTO, 0, len(raw))
	for _, pt := range raw {
		out = append(out, toPageTemplateDTO(pt))
	}
	writeJSON(w, http.StatusOK, map[string]any{"templates": out})
}

// POST /api/v1/workspaces/{workspaceID}/templates
func (s *Server) handleAPITemplateCreate(w http.ResponseWriter, r *http.Request) {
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
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}
	callerUser, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if uerr != nil || isReadOnlyPrincipalTier(callerUser, mem) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Read-only guests cannot create templates.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name         string                  `json:"name"`
		Description  string                  `json:"description"`
		Icon         *string                 `json:"icon"`
		Cover        *string                 `json:"cover"`
		SourcePageID string                  `json:"source_page_id"`
		Blocks       []templateBlockSnapshot `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	name := strings.TrimSpace(body.Name)
	if name == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Template name is required.", false, []FieldError{{Field: "name", Code: "required"}})
		return
	}
	if utf8.RuneCountInString(name) > 120 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Template name must be 120 characters or fewer.", false, []FieldError{{Field: "name", Code: "max_length"}})
		return
	}
	desc := strings.TrimSpace(body.Description)
	if utf8.RuneCountInString(desc) > 500 {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Description must be 500 characters or fewer.", false, []FieldError{{Field: "description", Code: "max_length"}})
		return
	}

	iconPtr := body.Icon
	if iconPtr != nil {
		if validIC, okIC := validatePageIconInput(iconPtr); !okIC {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Icon must be 16 characters (64 bytes) or fewer.", false, []FieldError{{Field: "icon", Code: "too_long"}})
			return
		} else if *validIC == "" {
			iconPtr = nil
		} else {
			iconPtr = validIC
		}
	}

	coverPtr, okCov := validateTemplateCoverPtr(body.Cover)
	if !okCov {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid template cover.", false, []FieldError{{Field: "cover", Code: "invalid"}})
		return
	}

	var snapshots []templateBlockSnapshot
	srcPageID := strings.TrimSpace(body.SourcePageID)
	if srcPageID != "" {
		srcPg, perr := s.deps.Store.GetPageByID(r.Context(), ws.ID, srcPageID)
		if errors.Is(perr, store.ErrNotFound) || srcPg.DeletedAt != nil || !s.canViewPageACL(r.Context(), w, r, ws, mem, srcPg) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Source page not found.", false, nil)
			return
		}
		if perr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load source page.", true, nil)
			return
		}
		if iconPtr == nil && srcPg.Icon != nil && strings.TrimSpace(*srcPg.Icon) != "" {
			ic := strings.TrimSpace(*srcPg.Icon)
			iconPtr = &ic
		}
		if coverPtr == nil && srcPg.Cover != nil && strings.TrimSpace(*srcPg.Cover) != "" {
			if pc, ok := store.ParsePageCover(*srcPg.Cover); ok && pc.Kind != "image" {
				cCopy := *srcPg.Cover
				coverPtr = &cCopy
			}
		}

		liveBlocks, berr := s.deps.Store.ListLiveBlocksByPage(r.Context(), srcPg.ID)
		if berr != nil {
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load source page blocks.", true, nil)
			return
		}
		snapshots, err = sanitizeBlocksForTemplate(liveBlocks)
		if err != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
			return
		}
	} else {
		snapshots, err = validateTemplateBlockSnapshots(body.Blocks)
		if err != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, []FieldError{{Field: "blocks", Code: "invalid"}})
			return
		}
	}

	blocksBytes, err := json.Marshal(snapshots)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encode template blocks.", true, nil)
		return
	}

	pt, err := s.deps.Store.CreatePageTemplate(r.Context(), store.CreatePageTemplateInput{
		WorkspaceID: ws.ID,
		Name:        name,
		Description: desc,
		Icon:        iconPtr,
		Cover:       coverPtr,
		BlocksJSON:  string(blocksBytes),
		CreatedBy:   p.UserID,
		Now:         s.nowFn().UTC(),
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create template.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "template_create", "workspace", ws.ID, "allow", ws.ID, map[string]any{"template_id": pt.ID, "source_page_id": srcPageID})
	writeJSON(w, http.StatusCreated, map[string]any{"template": toPageTemplateDTO(pt)})
}

// PATCH /api/v1/workspaces/{workspaceID}/templates/{templateID}
func (s *Server) handleAPITemplateUpdate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	tplID := strings.TrimSpace(r.PathValue("templateID"))

	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) || ws.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}
	existing, err := s.deps.Store.GetPageTemplateByID(r.Context(), ws.ID, tplID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load template.", true, nil)
		return
	}
	if existing.CreatedBy != p.UserID && !isWorkspaceAdmin(mem.Role) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only the template creator or workspace admins can update this template.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Name        *string                 `json:"name"`
		Description *string                 `json:"description"`
		Icon        *string                 `json:"icon"`
		Cover       *string                 `json:"cover"`
		Blocks      []templateBlockSnapshot `json:"blocks"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	var rawMap map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawMap)
	_, hasIcon := rawMap["icon"]
	_, hasCover := rawMap["cover"]
	_, hasBlocks := rawMap["blocks"]

	in := store.UpdatePageTemplateInput{Now: s.nowFn().UTC()}
	if body.Name != nil {
		name := strings.TrimSpace(*body.Name)
		if name == "" || utf8.RuneCountInString(name) > 120 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Template name must be 1 to 120 characters.", false, []FieldError{{Field: "name", Code: "invalid"}})
			return
		}
		in.Name = &name
	}
	if body.Description != nil {
		desc := strings.TrimSpace(*body.Description)
		if utf8.RuneCountInString(desc) > 500 {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Description must be 500 characters or fewer.", false, []FieldError{{Field: "description", Code: "max_length"}})
			return
		}
		in.Description = &desc
	}
	if hasIcon {
		if body.Icon == nil || strings.TrimSpace(*body.Icon) == "" {
			in.ClearIcon = true
		} else if validIC, okIC := validatePageIconInput(body.Icon); !okIC {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Icon must be 16 characters (64 bytes) or fewer.", false, []FieldError{{Field: "icon", Code: "too_long"}})
			return
		} else {
			in.Icon = validIC
		}
	}
	if hasCover {
		if body.Cover == nil || strings.TrimSpace(*body.Cover) == "" {
			in.ClearCover = true
		} else if covPtr, okCov := validateTemplateCoverPtr(body.Cover); !okCov {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid template cover.", false, []FieldError{{Field: "cover", Code: "invalid"}})
			return
		} else {
			in.Cover = covPtr
		}
	}
	if hasBlocks {
		snaps, berr := validateTemplateBlockSnapshots(body.Blocks)
		if berr != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", berr.Error(), false, []FieldError{{Field: "blocks", Code: "invalid"}})
			return
		}
		bRaw, _ := json.Marshal(snaps)
		bj := string(bRaw)
		in.BlocksJSON = &bj
	}

	updated, err := s.deps.Store.UpdatePageTemplate(r.Context(), ws.ID, tplID, in)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update template.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "template_update", "workspace", ws.ID, "allow", ws.ID, map[string]any{"template_id": updated.ID})
	writeJSON(w, http.StatusOK, map[string]any{"template": toPageTemplateDTO(updated)})
}

// DELETE /api/v1/workspaces/{workspaceID}/templates/{templateID}
func (s *Server) handleAPITemplateDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	tplID := strings.TrimSpace(r.PathValue("templateID"))

	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) || ws.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}
	existing, err := s.deps.Store.GetPageTemplateByID(r.Context(), ws.ID, tplID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load template.", true, nil)
		return
	}
	if existing.CreatedBy != p.UserID && !isWorkspaceAdmin(mem.Role) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only the template creator or workspace admins can delete this template.", false, nil)
		return
	}

	if err := s.deps.Store.DeletePageTemplate(r.Context(), ws.ID, tplID); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Template not found.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to delete template.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "template_delete", "workspace", ws.ID, "allow", ws.ID, map[string]any{"template_id": tplID})
	w.WriteHeader(http.StatusNoContent)
}

type pubDuplicateTargetDTO struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Slug      string `json:"slug"`
	Kind      string `json:"kind"`
	IsDefault bool   `json:"is_default"`
}

// GET /api/v1/pub/duplicate/targets
func (s *Server) handleAPIPubDuplicateTargets(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	callerUser, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if uerr != nil || (callerUser.OIDCTier == "metis_guest" && !(callerUser.OIDCIssuer != nil && callerUser.IsInstanceAdmin)) {
		writeJSON(w, http.StatusOK, map[string]any{
			"can_duplicate": false,
			"workspaces":    []pubDuplicateTargetDTO{},
		})
		return
	}

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load user workspaces.", true, nil)
		return
	}

	targets := make([]pubDuplicateTargetDTO, 0, len(workspaces))
	for _, ws := range workspaces {
		if ws.DeletedAt != nil {
			continue
		}
		mem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
		if merr != nil || mem.Role == "guest" || !s.canCreatePageInContainer(r.Context(), w, r, ws, mem, nil) {
			continue
		}
		targets = append(targets, pubDuplicateTargetDTO{
			ID:   ws.ID,
			Name: ws.Name,
			Slug: ws.Slug,
			Kind: ws.Kind,
		})
	}

	sort.SliceStable(targets, func(i, j int) bool {
		iPriv := targets[i].Kind == "private" || targets[i].Kind == "local"
		jPriv := targets[j].Kind == "private" || targets[j].Kind == "local"
		if iPriv != jPriv {
			return iPriv
		}
		return strings.ToLower(targets[i].Name) < strings.ToLower(targets[j].Name)
	})
	if len(targets) > 0 {
		targets[0].IsDefault = true
	}

	writeJSON(w, http.StatusOK, map[string]any{
		"can_duplicate": len(targets) > 0,
		"workspaces":    targets,
	})
}

// POST /api/v1/pub/duplicate
func (s *Server) handleAPIPublicPageDuplicate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		WS                string `json:"ws"`
		Slug              string `json:"slug"`
		TargetWorkspaceID string `json:"target_workspace_id"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	wsSlug := strings.TrimSpace(body.WS)
	slug := strings.TrimSpace(body.Slug)
	if slug == "" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "slug is required.", false, []FieldError{{Field: "slug", Code: "required"}})
		return
	}

	now := s.nowFn().UTC()
	var (
		sl    store.ShareLink
		srcPg store.Page
		err   error
	)
	if wsSlug != "" {
		sl, srcPg, err = s.deps.Store.GetPublishedPageByWorkspaceAndSlug(r.Context(), wsSlug, slug, now)
		if errors.Is(err, store.ErrNotFound) {
			if alias, aerr := s.deps.Store.GetPublishedPageAliasByWorkspaceAndSlug(r.Context(), wsSlug, slug, now); aerr == nil && alias.Page.DeletedAt == nil {
				sl, srcPg, err = alias.Link, alias.Page, nil
			}
		}
	} else {
		sl, srcPg, err = s.deps.Store.GetPublishedPageBySlug(r.Context(), slug, now)
	}
	if errors.Is(err, store.ErrNotFound) || srcPg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Published page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load published page.", true, nil)
		return
	}

	dec := s.evalShareLinkDecision(r.Context(), sl, srcPg)
	if !dec.Allowed {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Published page not found.", false, nil)
		return
	}
	if !sl.AllowDuplicate {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Duplication is not enabled for this published page.", false, nil)
		return
	}

	callerUser, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if uerr != nil || (callerUser.OIDCTier == "metis_guest" && !(callerUser.OIDCIssuer != nil && callerUser.IsInstanceAdmin)) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Guest accounts cannot duplicate pages.", false, nil)
		return
	}

	workspaces, err := s.deps.Store.ListUserWorkspaces(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load user workspaces.", true, nil)
		return
	}

	var targetWS store.Workspace
	foundTarget := false
	reqTargetWS := strings.TrimSpace(body.TargetWorkspaceID)
	if reqTargetWS != "" {
		for _, ws := range workspaces {
			if ws.ID == reqTargetWS {
				targetWS = ws
				foundTarget = true
				break
			}
		}
		if !foundTarget {
			writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target workspace not found.", false, nil)
			return
		}
	} else {
		for _, ws := range workspaces {
			if (ws.Kind == "private" || ws.Kind == "local") && (ws.OwnerUserID == nil || *ws.OwnerUserID == p.UserID) {
				targetWS = ws
				foundTarget = true
				break
			}
		}
		if !foundTarget && acl.CanCreateSharedWorkspace(callerUser.OIDCTier, callerUser.OIDCIssuer != nil && callerUser.IsInstanceAdmin) {
			if createdWS, cerr := s.createUniquePrivateWorkspace(r.Context(), p.UserID); cerr == nil {
				targetWS = createdWS
				foundTarget = true
			}
		}
		if !foundTarget {
			for _, ws := range workspaces {
				if ws.DeletedAt != nil {
					continue
				}
				memCand, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
				if merr == nil && memCand.Role != "guest" && s.canCreatePageInContainer(r.Context(), w, r, ws, memCand, nil) {
					targetWS = ws
					foundTarget = true
					break
				}
			}
		}
		if !foundTarget {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "No writable target workspace available.", false, nil)
			return
		}
	}

	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), targetWS.ID, p.UserID)
	if err != nil || !s.canCreatePageInContainer(r.Context(), w, r, targetWS, mem, nil) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "You do not have permission to create pages in the target workspace.", false, nil)
		return
	}

	title := strings.TrimSpace(srcPg.Title)
	if title == "" {
		title = "Untitled"
	}

	var dupCover *string
	var imgCover store.PageCover
	hasImgCover := false
	if srcPg.Cover != nil && strings.TrimSpace(*srcPg.Cover) != "" {
		if pc, ok := store.ParsePageCover(*srcPg.Cover); ok {
			if pc.Kind == "image" && pc.FileID != "" {
				imgCover = pc
				hasImgCover = true
			} else if pc.Kind != "image" {
				cCopy := *srcPg.Cover
				dupCover = &cCopy
			}
		}
	}

	createdPage, err := s.deps.Store.CreatePage(r.Context(), store.CreatePageInput{
		WorkspaceID: targetWS.ID,
		Kind:        "doc",
		Title:       title,
		Icon:        srcPg.Icon,
		Cover:       dupCover,
		Restricted:  false,
		CreatedBy:   p.UserID,
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to duplicate published page.", true, nil)
		return
	}

	liveBlocks, blocksErr := s.deps.Store.ListLiveBlocksByPage(r.Context(), srcPg.ID)

	warnings := []store.ImportWarning{}
	fileIDMap := make(map[string]string)
	seenFileIDs := make(map[string]bool)
	var orderedFileIDs []string
	if hasImgCover {
		seenFileIDs[imgCover.FileID] = true
		orderedFileIDs = append(orderedFileIDs, imgCover.FileID)
	}
	if blocksErr == nil {
		for _, b := range liveBlocks {
			for _, fid := range block.ExtractFileIDs(b.Type, json.RawMessage(b.Props)) {
				if fid != "" && !seenFileIDs[fid] {
					seenFileIDs[fid] = true
					orderedFileIDs = append(orderedFileIDs, fid)
				}
			}
		}
	}

	if len(orderedFileIDs) > 0 {
		var (
			srcWS       store.Workspace
			creatorMem  store.Membership
			srcACLReady bool
		)
		loadSrcACL := func() bool {
			if srcACLReady {
				return true
			}
			w, werr := s.deps.Store.GetWorkspaceByID(r.Context(), srcPg.WorkspaceID)
			if werr != nil {
				return false
			}
			m, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), srcPg.WorkspaceID, sl.CreatedBy)
			if merr != nil {
				return false
			}
			srcWS = w
			creatorMem = m
			srcACLReady = true
			return true
		}

		usedBytes, uerr := s.deps.Store.WorkspaceBlobUsageBytes(r.Context(), targetWS.ID)
		if uerr != nil {
			usedBytes = 0
		}
		quota := s.deps.Config.WorkspaceQuotaBytes
		if quota <= 0 {
			quota = blob.DefaultWorkspaceQuota
		}

		for _, oldFID := range orderedFileIDs {
			srcRec, ferr := s.deps.Store.GetFileByID(r.Context(), srcPg.WorkspaceID, oldFID)
			if ferr != nil || srcRec.DeletedAt != nil || srcRec.Status != "ready" {
				warnings = append(warnings, store.ImportWarning{
					Code:    "missing_blob_skipped",
					Message: fmt.Sprintf("Skipped missing media file %q.", oldFID),
					FileID:  oldFID,
				})
				continue
			}
			if srcRec.PageID != nil && *srcRec.PageID != "" && *srcRec.PageID != srcPg.ID {
				canViewFile := false
				if loadSrcACL() {
					if fpg, perr := s.deps.Store.GetPageByID(r.Context(), srcPg.WorkspaceID, *srcRec.PageID); perr == nil && fpg.DeletedAt == nil {
						canViewFile = s.canViewPageACL(r.Context(), nil, nil, srcWS, creatorMem, fpg)
					}
				}
				if !canViewFile {
					warnings = append(warnings, store.ImportWarning{
						Code:    "inaccessible_media_skipped",
						Message: fmt.Sprintf("Skipped inaccessible media file %q.", srcRec.Name),
						FileID:  oldFID,
					})
					continue
				}
			}
			if s.blobSvc == nil || s.blobSvc.Store() == nil || s.blobSvc.Store().Backend() == nil {
				warnings = append(warnings, store.ImportWarning{
					Code:    "missing_blob_skipped",
					Message: fmt.Sprintf("Skipped media file %q (blob storage unavailable).", srcRec.Name),
					FileID:  oldFID,
				})
				continue
			}
			storageKey := srcRec.StorageKey
			if storageKey == "" {
				storageKey = blob.StorageKey(srcRec.SHA256)
			}
			exists, exErr := s.blobSvc.Store().Backend().Exists(r.Context(), storageKey)
			if exErr != nil || !exists {
				warnings = append(warnings, store.ImportWarning{
					Code:    "missing_blob_skipped",
					Message: fmt.Sprintf("Skipped missing media file %q.", srcRec.Name),
					FileID:  oldFID,
				})
				continue
			}
			if usedBytes+srcRec.SizeBytes > quota {
				warnings = append(warnings, store.ImportWarning{
					Code:    "quota_exceeded_skipped",
					Message: fmt.Sprintf("Skipped media file %q because target workspace storage quota was reached.", srcRec.Name),
					FileID:  oldFID,
				})
				continue
			}
			var clonedRec store.FileRecord
			lockErr := s.deps.Store.WithBlobSHALock(r.Context(), srcRec.SHA256, func(tx *sql.Tx) error {
				var cerr error
				clonedRec, cerr = s.deps.Store.CreateFileRecordTx(r.Context(), tx, store.FileRecord{
					ID:          ids.New(),
					WorkspaceID: targetWS.ID,
					PageID:      &createdPage.ID,
					UploaderID:  p.UserID,
					Name:        srcRec.Name,
					MIME:        srcRec.MIME,
					SizeBytes:   srcRec.SizeBytes,
					SHA256:      srcRec.SHA256,
					StorageKey:  storageKey,
					Width:       srcRec.Width,
					Height:      srcRec.Height,
					Status:      "ready",
					CreatedAt:   now,
				})
				return cerr
			})
			if lockErr != nil {
				warnings = append(warnings, store.ImportWarning{
					Code:    "media_clone_skipped",
					Message: fmt.Sprintf("Skipped media file %q due to storage error.", srcRec.Name),
					FileID:  oldFID,
				})
				continue
			}
			fileIDMap[oldFID] = clonedRec.ID
			usedBytes += srcRec.SizeBytes
		}
	}

	if hasImgCover {
		if newCoverFID, ok := fileIDMap[imgCover.FileID]; ok && newCoverFID != "" {
			imgCover.FileID = newCoverFID
			if normCover, _, nerr := store.NormalizePageCover(imgCover); nerr == nil && normCover != "" {
				if upPg, uerr := s.deps.Store.UpdatePageCover(r.Context(), targetWS.ID, createdPage.ID, &normCover, p.UserID, now); uerr == nil {
					createdPage = upPg
				}
			}
		}
	}

	if blocksErr == nil && len(liveBlocks) > 0 && s.pageSvc != nil {
		snaps, serr := sanitizeBlocksForTemplate(liveBlocks)
		if serr == nil && len(snaps) > 0 {
			if len(fileIDMap) > 0 {
				rwMaps := store.PropsRewriteMaps{FileIDMap: fileIDMap}
				for i := range snaps {
					if rw, changed := store.RewritePropsLinksAndIDs(string(snaps[i].Props), rwMaps); changed {
						if normProps, _, verr := block.Validate(snaps[i].Type, json.RawMessage(rw)); verr == nil {
							snaps[i].Props = normProps
						}
					}
				}
			}
			ops := buildTemplateInsertOps(snaps)
			if newVer, berr := applyImportBlocksBatched(r.Context(), s.pageSvc, targetWS.ID, createdPage.ID, p.UserID, int64(createdPage.Version), ops); berr == nil {
				createdPage.Version = int(newVer)
			}
		}
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "page_duplicate_from_public", "page", createdPage.ID, "allow", targetWS.ID, map[string]any{
		"source_page_id": srcPg.ID,
		"share_link_id":  sl.ID,
	})
	s.publishTreeInv(r.Context(), targetWS.ID)

	writeJSON(w, http.StatusCreated, map[string]any{
		"page": map[string]any{
			"id":      createdPage.ID,
			"title":   createdPage.Title,
			"slug":    createdPage.Slug,
			"version": createdPage.Version,
		},
		"workspace_id":   targetWS.ID,
		"workspace_slug": targetWS.Slug,
		"redirect_url":   fmt.Sprintf("/w/%s/p/%s", targetWS.Slug, createdPage.ID),
		"warnings":       warnings,
	})
}

func validateTemplateCoverPtr(raw *string) (*string, bool) {
	if raw == nil {
		return nil, true
	}
	trimmed := strings.TrimSpace(*raw)
	if trimmed == "" {
		return nil, true
	}
	pc, ok := store.ParsePageCover(trimmed)
	if !ok {
		return nil, false
	}
	norm, _, err := store.NormalizePageCover(pc)
	if err != nil {
		return nil, false
	}
	return &norm, true
}

func sanitizeBlocksForTemplate(blocks []store.Block) ([]templateBlockSnapshot, error) {
	if len(blocks) == 0 {
		return []templateBlockSnapshot{}, nil
	}
	roots := orderPageBlocksTree(blocks)
	var ordered []store.Block
	var flatten func(nd *orderedBlockNode)
	flatten = func(nd *orderedBlockNode) {
		ordered = append(ordered, nd.block)
		for _, ch := range nd.children {
			flatten(ch)
		}
	}
	for _, r := range roots {
		flatten(r)
	}

	out := make([]templateBlockSnapshot, 0, len(ordered))
	kept := make(map[string]bool, len(ordered))
	for _, b := range ordered {
		normProps, _, err := block.Validate(b.Type, json.RawMessage(b.Props))
		if err != nil {
			continue
		}
		var parentPtr *string
		if b.ParentBlockID != nil && *b.ParentBlockID != "" && kept[*b.ParentBlockID] {
			pCopy := *b.ParentBlockID
			parentPtr = &pCopy
		}
		kept[b.ID] = true
		out = append(out, templateBlockSnapshot{
			ID:            b.ID,
			ParentBlockID: parentPtr,
			Depth:         b.Depth,
			OrderKey:      b.OrderKey,
			Type:          b.Type,
			Props:         normProps,
		})
	}
	return out, nil
}

func validateTemplateBlockSnapshots(raw []templateBlockSnapshot) ([]templateBlockSnapshot, error) {
	if len(raw) == 0 {
		return []templateBlockSnapshot{}, nil
	}
	if len(raw) > page.MaxLiveBlocksPerPage {
		return nil, fmt.Errorf("template exceeds maximum %d blocks", page.MaxLiveBlocksPerPage)
	}
	seenIDs := make(map[string]bool, len(raw))
	out := make([]templateBlockSnapshot, 0, len(raw))
	for i, item := range raw {
		typ := strings.TrimSpace(item.Type)
		if typ == "" {
			return nil, fmt.Errorf("block %d is missing type", i)
		}
		propsRaw := item.Props
		if len(propsRaw) == 0 {
			propsRaw = json.RawMessage("{}")
		}
		normProps, _, err := block.Validate(typ, propsRaw)
		if err != nil {
			return nil, fmt.Errorf("block %d (%s): %w", i, typ, err)
		}
		bid := strings.TrimSpace(item.ID)
		if bid == "" || seenIDs[bid] {
			bid = ids.New()
		}
		seenIDs[bid] = true

		var parentPtr *string
		if item.ParentBlockID != nil && strings.TrimSpace(*item.ParentBlockID) != "" {
			pv := strings.TrimSpace(*item.ParentBlockID)
			parentPtr = &pv
		} else if item.ParentID != nil && strings.TrimSpace(*item.ParentID) != "" {
			pv := strings.TrimSpace(*item.ParentID)
			parentPtr = &pv
		}
		out = append(out, templateBlockSnapshot{
			ID:            bid,
			ParentBlockID: parentPtr,
			Depth:         item.Depth,
			OrderKey:      item.OrderKey,
			Type:          typ,
			Props:         normProps,
		})
	}
	return out, nil
}

func buildTemplateInsertOps(snaps []templateBlockSnapshot) []page.Op {
	if len(snaps) == 0 {
		return nil
	}
	// Pre-assign fresh IDs and ensure parents precede children.
	idMap := make(map[string]string, len(snaps))
	for i := range snaps {
		if snaps[i].ID == "" {
			snaps[i].ID = ids.New()
		}
		idMap[snaps[i].ID] = ids.New()
	}

	childrenByParent := make(map[string][]templateBlockSnapshot)
	var roots []templateBlockSnapshot
	for _, sn := range snaps {
		pKey := ""
		if sn.ParentBlockID != nil && *sn.ParentBlockID != "" {
			pKey = *sn.ParentBlockID
		} else if sn.ParentID != nil && *sn.ParentID != "" {
			pKey = *sn.ParentID
		}
		if pKey != "" {
			if _, ok := idMap[pKey]; ok {
				childrenByParent[pKey] = append(childrenByParent[pKey], sn)
				continue
			}
		}
		roots = append(roots, sn)
	}

	var ops []page.Op
	var emit func(sn templateBlockSnapshot, mappedParent *string)
	emit = func(sn templateBlockSnapshot, mappedParent *string) {
		newID := idMap[sn.ID]
		props := sn.Props
		if len(props) == 0 {
			props = json.RawMessage("{}")
		}
		prependFalse := false
		ops = append(ops, page.Op{
			OpID:          ids.New(),
			Kind:          "insert_block",
			ClientBlockID: newID,
			ParentID:      mappedParent,
			Prepend:       &prependFalse,
			Type:          sn.Type,
			Props:         props,
		})
		for _, ch := range childrenByParent[sn.ID] {
			pCopy := newID
			emit(ch, &pCopy)
		}
	}
	for _, rt := range roots {
		emit(rt, nil)
	}
	return ops
}

func (s *Server) instantiatePageTemplate(
	ctx context.Context,
	wsID, pageID, actorID string,
	baseVersion int64,
	tpl store.PageTemplate,
) (int64, error) {
	if s.pageSvc == nil || strings.TrimSpace(tpl.BlocksJSON) == "" {
		return baseVersion, nil
	}
	var snaps []templateBlockSnapshot
	if err := json.Unmarshal([]byte(tpl.BlocksJSON), &snaps); err != nil {
		return baseVersion, err
	}
	ops := buildTemplateInsertOps(snaps)
	if len(ops) == 0 {
		return baseVersion, nil
	}
	return applyImportBlocksBatched(ctx, s.pageSvc, wsID, pageID, actorID, baseVersion, ops)
}
