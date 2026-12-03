package server

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/oidc"
	"git.packden.us/crueber/metis/internal/store"
)

func displayWorkspaceRole(role string) string {
	switch role {
	case "admin":
		return "manager"
	case "member":
		return "user"
	default:
		return role
	}
}

func (s *Server) handleAPIUserDirectory(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	caller, err := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to verify caller permissions.", true, nil)
		return
	}
	isInstanceAdmin := caller.OIDCIssuer != nil && caller.OIDCTier == oidc.TierAdmin && caller.IsInstanceAdmin
	if caller.OIDCTier == oidc.TierGuest && !isInstanceAdmin {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Guests cannot browse the user directory.", false, nil)
		return
	}

	var users []store.User
	if isInstanceAdmin {
		users, err = s.deps.Store.ListOIDCUserDirectory(r.Context(), 200)
	} else {
		users, err = s.deps.Store.ListSharedWorkspacePeers(r.Context(), p.UserID, 200)
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list user directory.", true, nil)
		return
	}

	type dirItem struct {
		ID          string `json:"id"`
		DisplayName string `json:"display_name"`
		Email       string `json:"email"`
		OIDCTier    string `json:"oidc_tier"`
	}
	out := make([]dirItem, 0, len(users))
	for _, u := range users {
		out = append(out, dirItem{
			ID:          u.ID,
			DisplayName: u.DisplayName,
			Email:       u.Email,
			OIDCTier:    u.OIDCTier,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"users": out})
}

func (s *Server) handleAPIWorkspaceMembersList(w http.ResponseWriter, r *http.Request) {
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	members, err := s.deps.Store.ListWorkspaceMembers(r.Context(), wsID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to list workspace members.", true, nil)
		return
	}
	type memberItem struct {
		MembershipID string `json:"membership_id"`
		WorkspaceID  string `json:"workspace_id"`
		UserID       string `json:"user_id"`
		Email        string `json:"email"`
		DisplayName  string `json:"display_name"`
		Role         string `json:"role"`
		DisplayRole  string `json:"display_role"`
	}
	out := make([]memberItem, 0, len(members))
	for _, m := range members {
		out = append(out, memberItem{
			MembershipID: m.MembershipID,
			WorkspaceID:  m.WorkspaceID,
			UserID:       m.UserID,
			Email:        m.Email,
			DisplayName:  m.DisplayName,
			Role:         m.Role,
			DisplayRole:  displayWorkspaceRole(m.Role),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"members": out})
}

func (s *Server) handleAPIWorkspaceMemberUpsert(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		UserID string `json:"user_id"`
		Role   string `json:"role"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	targetUserID := strings.TrimSpace(body.UserID)
	normRole, validRole := acl.NormalizeWorkspaceRole(body.Role)
	if targetUserID == "" || !validRole || normRole == acl.RoleOwner {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Valid user_id and non-owner role (manager, user, guest) are required.", false, []FieldError{{Field: "role", Code: "invalid"}})
		return
	}
	targetUser, err := s.deps.Store.GetUserByID(r.Context(), targetUserID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Target user not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load target user.", true, nil)
		return
	}
	if targetUser.OIDCTier == oidc.TierGuest && !(targetUser.OIDCIssuer != nil && targetUser.IsInstanceAdmin) && normRole != acl.RoleGuest {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "OIDC guest-tier users can only be assigned the guest workspace role.", false, []FieldError{{Field: "role", Code: "guest_tier_restricted"}})
		return
	}

	mem, err := s.deps.Store.UpsertWorkspaceMembership(r.Context(), wsID, targetUserID, string(normRole), p.UserID, s.nowFn().UTC())
	if err != nil {
		if errors.Is(err, store.ErrConflict) {
			writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", "Workspace owner cannot be overwritten.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to assign workspace member.", true, nil)
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "member_upsert", "membership", mem.ID, "allow", wsID, map[string]any{"target_user_id": targetUserID, "role": mem.Role})
	s.publishPageACLChanged(r.Context(), wsID, "")
	writeJSON(w, http.StatusOK, map[string]any{
		"membership": map[string]any{
			"id":           mem.ID,
			"workspace_id": mem.WorkspaceID,
			"user_id":      mem.UserID,
			"role":         mem.Role,
			"display_role": displayWorkspaceRole(mem.Role),
		},
	})
}

func (s *Server) handleAPIWorkspaceMemberDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	membershipID := strings.TrimSpace(r.PathValue("membershipID"))

	callerMem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), wsID, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace membership required.", false, nil)
		return
	}
	targetMem, err := s.deps.Store.GetWorkspaceMembershipByID(r.Context(), wsID, membershipID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Membership not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load membership.", true, nil)
		return
	}

	allowed, reason := acl.CanBootMember(acl.Role(callerMem.Role), acl.Role(targetMem.Role))
	if !allowed {
		msg := "Insufficient permissions to remove member."
		if reason == "cannot_boot_owner" {
			msg = "Workspace owner can never be removed."
		}
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", msg, false, nil)
		return
	}

	if err := s.deps.Store.RemoveMembership(r.Context(), wsID, membershipID, s.nowFn().UTC()); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to remove workspace member.", true, nil)
		return
	}
	_ = s.deps.Store.DeleteUserWorkspaceWatches(r.Context(), wsID, targetMem.UserID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "member_remove", "membership", membershipID, "allow", wsID, map[string]any{"target_user_id": targetMem.UserID})
	s.publishPageACLChanged(r.Context(), wsID, "")
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) handleAPIPageProtectionPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		EditProtected   *bool `json:"edit_protected"`
		ProtectManagers *bool `json:"protect_managers"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}

	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	actorRole := acl.Role(mem.Role)
	if !acl.CanTogglePageProtection(actorRole) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only workspace Owners and Managers may change page edit protection.", false, nil)
		return
	}

	nextEditProt := pg.EditProtected
	if body.EditProtected != nil {
		nextEditProt = *body.EditProtected
	}
	nextProtMgrs := pg.ProtectManagers
	if body.ProtectManagers != nil {
		if !acl.CanToggleProtectManagers(actorRole) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only a workspace Owner can restrict Managers from editing protected pages.", false, nil)
			return
		}
		nextProtMgrs = *body.ProtectManagers
	}

	updated, err := s.deps.Store.SetPageEditProtection(r.Context(), ws.ID, pg.ID, nextEditProt, nextProtMgrs, p.UserID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update page protection.", true, nil)
		return
	}

	s.invalidatePageRender(pg.ID)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_protection_update", "page", pg.ID, "allow", ws.ID, map[string]any{
		"edit_protected":   updated.EditProtected,
		"protect_managers": updated.ProtectManagers,
	})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)

	writeJSON(w, http.StatusOK, map[string]any{
		"page": map[string]any{
			"id":               updated.ID,
			"edit_protected":   updated.EditProtected,
			"protect_managers": updated.ProtectManagers,
			"acl_epoch":        updated.ACLEpoch,
		},
	})
}
