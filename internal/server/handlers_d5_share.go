package server

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"html/template"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/auth"
	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/comment"
	"git.packden.us/crueber/metis/internal/dbview"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/jobs"
	"git.packden.us/crueber/metis/internal/notify"
	"git.packden.us/crueber/metis/internal/store"
	"git.packden.us/crueber/metis/internal/view"
)

func generateOpaquePublishSlug() (string, error) {
	var b [6]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	return hex.EncodeToString(b[:]), nil
}

func isValidPageACLRole(role string) bool {
	switch role {
	case "full", "edit", "comment", "view", "none":
		return true
	default:
		return false
	}
}

func mapShareLinkRoleToACL(role string) acl.Role {
	if role == "comment" {
		return acl.RoleShareLinkComment
	}
	return acl.RoleShareLinkView
}

func (s *Server) computeShareGeneralRoleState(ctx context.Context, ws store.Workspace, pg store.Page) (effRole string, isDefault bool, inheritedRestricted bool) {
	inheritedRestricted = s.hasRestrictedAncestor(ctx, ws, pg)
	isPrivate := pg.OwnerMemberID != nil && *pg.OwnerMemberID != ""
	if pg.Restricted || inheritedRestricted || (isPrivate && (pg.GeneralRole == nil || *pg.GeneralRole == "")) {
		return "", false, inheritedRestricted
	}
	if pg.GeneralRole != nil && *pg.GeneralRole != "" {
		return *pg.GeneralRole, false, inheritedRestricted
	}
	return "edit", true, inheritedRestricted
}

func (s *Server) buildShareModalData(ctx context.Context, r *http.Request, wctx workspaceContext, pg store.Page, canShare bool) view.ShareModalData {
	grantsRaw, err := s.deps.Store.ListPageACL(ctx, wctx.ws.ID, pg.ID)
	if err != nil {
		grantsRaw = nil
	}
	linksRaw, err := s.deps.Store.ListPageShareLinks(ctx, wctx.ws.ID, pg.ID)
	if err != nil {
		linksRaw = nil
	}
	return s.buildShareModalFromPreloaded(ctx, r, wctx, pg, canShare, grantsRaw, linksRaw)
}

func (s *Server) buildShareModalFromPreloaded(ctx context.Context, r *http.Request, wctx workspaceContext, pg store.Page, canShare bool, grantsRaw []store.PageACL, linksRaw []store.ShareLink) view.ShareModalData {
	var grants []view.ShareGrantRow
	if canShare {
		grants = make([]view.ShareGrantRow, 0, len(grantsRaw))
		for _, g := range grantsRaw {
			name := g.UserDisplayName
			if name == "" {
				name = g.UserEmail
			}
			grants = append(grants, view.ShareGrantRow{
				GrantID:     g.ID,
				UserID:      g.UserID,
				DisplayName: name,
				Email:       g.UserEmail,
				Initials:    initialsOf(name),
				AvatarColor: g.UserAvatarColor,
				Role:        g.Role,
				IsSelf:      g.UserID == wctx.principal.UserID,
			})
		}
	}

	var published, allowIndex, includeSubpages, allowDuplicate bool
	var customSlug, publicURL string
	var shareLinks []view.ShareLinkItem
	base := s.effectiveBaseURL(r)
	for _, l := range linksRaw {
		if l.RevokedAt != nil {
			continue
		}
		if l.Kind == "publish" {
			published = true
			allowIndex = l.AllowIndex
			includeSubpages = l.IncludeSubpages
			allowDuplicate = l.AllowDuplicate
			if l.CustomSlug {
				customSlug = l.Slug
			}
			publicURL = fmt.Sprintf("%s/pub/%s/%s", base, wctx.ws.Slug, l.Slug)
			continue
		}
		if !canShare {
			continue
		}
		exp := ""
		if l.ExpiresAt != nil {
			exp = l.ExpiresAt.UTC().Format("2006-01-02")
		}
		label := fmt.Sprintf("Share link (%s)", l.Role)
		if exp != "" {
			label = fmt.Sprintf("Share link (%s · expires %s)", l.Role, exp)
		}
		shareLinks = append(shareLinks, view.ShareLinkItem{
			ID:        l.ID,
			Kind:      l.Kind,
			Role:      l.Role,
			URL:       label,
			ExpiresAt: exp,
			HasPass:   l.PasswordHash != nil && *l.PasswordHash != "",
		})
	}

	csrfTok := ""
	if !wctx.principal.IsStandalone {
		csrfTok = readCookieAny(r, auth.CSRFCookieName, "metis_csrf")
	}

	effGeneralRole, generalRoleIsDefault, inheritedRestricted := s.computeShareGeneralRoleState(ctx, wctx.ws, pg)

	return view.ShareModalData{
		PageID:               pg.ID,
		PageTitle:            fallbackTitle(pg.Title),
		WorkspaceID:          wctx.ws.ID,
		WorkspaceSlug:        wctx.ws.Slug,
		WorkspaceName:        wctx.ws.Name,
		CanonicalURL:         fmt.Sprintf("%s/w/%s/p/%s", base, wctx.ws.Slug, pg.ID),
		CSRFToken:            csrfTok,
		CanShare:             canShare,
		IsStandalone:         wctx.principal.IsStandalone,
		GeneralRole:          ptrString(pg.GeneralRole),
		EffectiveGeneralRole: effGeneralRole,
		GeneralRoleIsDefault: generalRoleIsDefault,
		Restricted:           pg.Restricted,
		InheritedRestricted:  inheritedRestricted,
		EditProtected:        pg.EditProtected,
		Published:            published,
		AllowIndex:           allowIndex,
		IncludeSubpages:      includeSubpages,
		CustomSlug:           customSlug,
		AllowDuplicate:       allowDuplicate,
		PublicURL:            publicURL,
		Grants:               grants,
		Links:                shareLinks,
	}
}

func (s *Server) resolveAccessibleShareLink(ctx context.Context, userID, linkID string) (store.Workspace, store.Membership, store.Page, store.ShareLink, error) {
	workspaces, err := s.deps.Store.ListUserWorkspaces(ctx, userID)
	if err != nil {
		return store.Workspace{}, store.Membership{}, store.Page{}, store.ShareLink{}, err
	}
	for _, ws := range workspaces {
		pages, err := s.deps.Store.ListSidebarPages(ctx, ws.ID, userID)
		if err != nil {
			continue
		}
		for _, pg := range pages {
			links, err := s.deps.Store.ListPageShareLinks(ctx, ws.ID, pg.ID)
			if err != nil {
				continue
			}
			for _, l := range links {
				if l.ID == linkID {
					mem, err := s.deps.Store.GetWorkspaceMembership(ctx, ws.ID, userID)
					if err != nil {
						return store.Workspace{}, store.Membership{}, store.Page{}, store.ShareLink{}, err
					}
					return ws, mem, pg, l, nil
				}
			}
		}
	}
	return store.Workspace{}, store.Membership{}, store.Page{}, store.ShareLink{}, store.ErrNotFound
}

// A26: GET /api/v1/pages/{pageID}/share
func (s *Server) handleAPIPageShareGet(w http.ResponseWriter, r *http.Request) {
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, pg, acl.CapShare)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Full access permission is required to view share settings.", false, nil)
		return
	}

	wctx := workspaceContext{ws: ws, mem: mem, principal: p}
	modal := s.buildShareModalData(r.Context(), r, wctx, pg, dec.Caps.Has(acl.CapShare))
	writeJSON(w, http.StatusOK, map[string]any{
		"page_id":                 pg.ID,
		"can_share":               modal.CanShare,
		"general_role":            modal.GeneralRole,
		"effective_general_role":  modal.EffectiveGeneralRole,
		"general_role_is_default": modal.GeneralRoleIsDefault,
		"restricted":              modal.Restricted,
		"inherited_restricted":    modal.InheritedRestricted,
		"edit_protected":          modal.EditProtected,
		"published":               modal.Published,
		"allow_index":             modal.AllowIndex,
		"include_subpages":        modal.IncludeSubpages,
		"custom_slug":             modal.CustomSlug,
		"allow_duplicate":         modal.AllowDuplicate,
		"public_url":              modal.PublicURL,
		"grants":                  modal.Grants,
		"links":                   modal.Links,
	})
}

// A27: POST /api/v1/pages/{pageID}/share/links
func (s *Server) handleAPIPageShareLinkCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canSharePageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access users or workspace admins can create share links.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Role           string `json:"role"`
		Password       string `json:"password"`
		ExpiresInHours *int   `json:"expires_in_hours"`
		MaxUses        *int   `json:"max_uses"`
		AllowIndex     bool   `json:"allow_index"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}

	role := strings.TrimSpace(body.Role)
	if role == "" {
		role = "view"
	}
	if role != "view" && role != "comment" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Share link role must be view or comment.", false, []FieldError{{Field: "role", Code: "invalid"}})
		return
	}

	const (
		defaultShareExpiryHours = 7 * 24  // 7 days default per plan 08
		maxShareExpiryHours     = 90 * 24 // 90 days max per plan 08
		maxShareUses            = 10000
		minSharePasswordLen     = 8
	)
	expHours := defaultShareExpiryHours
	if body.ExpiresInHours != nil {
		expHours = *body.ExpiresInHours
	}
	if expHours < 1 || expHours > maxShareExpiryHours {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "expires_in_hours must be between 1 and 2160 (90 days).", false, []FieldError{{Field: "expires_in_hours", Code: "invalid"}})
		return
	}
	if body.MaxUses != nil && (*body.MaxUses <= 0 || *body.MaxUses > maxShareUses) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "max_uses must be between 1 and 10000.", false, []FieldError{{Field: "max_uses", Code: "invalid"}})
		return
	}

	rawTok, tokHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate share token.", true, nil)
		return
	}

	var pwHash *string
	if body.Password != "" {
		if len(body.Password) < minSharePasswordLen {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Share link password must be at least 8 characters.", false, []FieldError{{Field: "password", Code: "too_short"}})
			return
		}
		h, herr := auth.HashPassword(r.Context(), body.Password)
		if herr != nil {
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid share link password.", false, nil)
			return
		}
		pwHash = &h
	}
	now := s.nowFn().UTC()
	expTime := now.Add(time.Duration(expHours) * time.Hour)
	expAt := &expTime

	sl, err := s.deps.Store.CreateShareLink(r.Context(), store.CreateShareLinkInput{
		WorkspaceID:  ws.ID,
		PageID:       &pg.ID,
		Kind:         "page",
		Slug:         "s-" + ids.New()[:10],
		TokenHash:    &tokHash,
		Role:         role,
		PasswordHash: pwHash,
		AllowIndex:   body.AllowIndex,
		MaxUses:      body.MaxUses,
		ExpiresAt:    expAt,
		CreatedBy:    p.UserID,
		Now:          now,
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create share link.", true, nil)
		return
	}

	linkURL := s.effectiveBaseURL(r) + "/s/" + rawTok
	s.recordAudit(r.Context(), r, p.UserID, "user", "share_link_create", "page", pg.ID, "allow", ws.ID, map[string]any{"link_id": sl.ID, "role": sl.Role})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
	writeJSON(w, http.StatusCreated, map[string]any{
		"link": map[string]any{
			"id":           sl.ID,
			"role":         sl.Role,
			"url":          linkURL,
			"token":        rawTok,
			"expires_at":   sl.ExpiresAt,
			"has_password": sl.PasswordHash != nil,
		},
	})
}

// A28: DELETE /api/v1/share-links/{linkID}
func (s *Server) handleAPIShareLinkDelete(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	linkID := strings.TrimSpace(r.PathValue("linkID"))
	ws, mem, pg, link, err := s.resolveAccessibleShareLink(r.Context(), p.UserID, linkID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Share link not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to resolve share link.", true, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Share link not found.", false, nil)
		return
	}
	if !s.canSharePageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access users or workspace admins can revoke share links.", false, nil)
		return
	}

	if err := s.deps.Store.RevokeShareLink(r.Context(), ws.ID, link.ID, s.nowFn().UTC()); err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to revoke share link.", true, nil)
		return
	}
	if link.Kind == "publish" && link.Slug != "" {
		w.Header().Set("X-Metis-Purge-Tag", "pub:"+ws.Slug+":"+link.Slug)
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "share_link_revoke", "page", pg.ID, "allow", ws.ID, map[string]any{"link_id": link.ID})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
	w.WriteHeader(http.StatusNoContent)
}

var customSlugPattern = regexp.MustCompile(`^[a-z0-9](?:[a-z0-9-]{1,62}[a-z0-9])?$`)

var reservedCustomSlugs = map[string]bool{
	"admin":       true,
	"api":         true,
	"auth":        true,
	"login":       true,
	"logout":      true,
	"oauth":       true,
	"pub":         true,
	"s":           true,
	"w":           true,
	"r":           true,
	"f":           true,
	"robots.txt":  true,
	"sitemap.xml": true,
	"healthz":     true,
	"readyz":      true,
	"metrics":     true,
	"static":      true,
	"mcp":         true,
}

func isValidCustomPublishSlug(slug string) bool {
	return customSlugPattern.MatchString(slug) && !reservedCustomSlugs[slug]
}

// A29: PATCH /api/v1/pages/{pageID}/share
func (s *Server) handleAPIPageSharePatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}
	if !s.canViewPageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !s.canSharePageACL(r.Context(), w, r, ws, mem, pg) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access users or workspace admins can change sharing settings.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		GeneralRole     *string `json:"general_role"`
		Restricted      *bool   `json:"restricted"`
		Published       *bool   `json:"published"`
		AllowIndex      *bool   `json:"allow_index"`
		IncludeSubpages *bool   `json:"include_subpages"`
		AllowDuplicate  *bool   `json:"allow_duplicate"`
		CustomSlug      *string `json:"custom_slug"`
	}
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
			return
		}
	}
	var rawMap map[string]json.RawMessage
	_ = json.Unmarshal(raw, &rawMap)
	_, hasGeneralRole := rawMap["general_role"]

	var generalRole *string
	var clearGeneralRole bool
	if hasGeneralRole {
		if body.GeneralRole == nil || strings.TrimSpace(*body.GeneralRole) == "" {
			clearGeneralRole = true
		} else {
			gr := strings.TrimSpace(*body.GeneralRole)
			if gr != "view" && gr != "comment" && gr != "edit" {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid general_role.", false, []FieldError{{Field: "general_role", Code: "invalid"}})
				return
			}
			generalRole = &gr
		}
	}

	var hasCustomSlug, clearCustomSlug bool
	var nextCustomSlug string
	if body.CustomSlug != nil {
		hasCustomSlug = true
		trimmed := strings.TrimSpace(*body.CustomSlug)
		if trimmed == "" {
			clearCustomSlug = true
		} else {
			if !isValidCustomPublishSlug(trimmed) {
				writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid or reserved custom slug.", false, []FieldError{{Field: "custom_slug", Code: "invalid"}})
				return
			}
			nextCustomSlug = trimmed
		}
	}

	now := s.nowFn().UTC()
	if nextCustomSlug != "" {
		if _, existingPg, serr := s.deps.Store.GetPublishedPageByWorkspaceAndSlug(r.Context(), ws.Slug, nextCustomSlug, now); serr == nil && existingPg.ID != pg.ID {
			writeProblem(w, r, http.StatusConflict, "slug_taken", "Conflict", "Custom slug is already in use by another published page.", false, []FieldError{{Field: "custom_slug", Code: "slug_taken"}})
			return
		}
	}

	restrictedPtr := body.Restricted
	if restrictedPtr != nil && *restrictedPtr && generalRole != nil {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Cannot set general_role while page is restricted.", false, []FieldError{{Field: "general_role", Code: "conflict"}})
		return
	}
	if hasGeneralRole && (pg.OwnerMemberID == nil || *pg.OwnerMemberID == "") {
		if clearGeneralRole && (restrictedPtr == nil || *restrictedPtr) {
			t := true
			restrictedPtr = &t
			_, _ = s.deps.Store.UpsertPageACL(r.Context(), ws.ID, pg.ID, p.UserID, "full", p.UserID, now)
		} else if restrictedPtr == nil && generalRole != nil {
			f := false
			restrictedPtr = &f
		}
	}
	updatedPg, err := s.deps.Store.UpdatePageShareSettings(r.Context(), ws.ID, pg.ID, generalRole, clearGeneralRole, restrictedPtr, body.AllowIndex, now)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update share settings.", true, nil)
		return
	}

	var pubSlug, pubURL, customSlugOut string
	var isPublished, allowIdx, includeSubpages, allowDuplicate, isCustomSlug bool
	if body.AllowIndex != nil {
		allowIdx = *body.AllowIndex
	}
	if body.IncludeSubpages != nil {
		includeSubpages = *body.IncludeSubpages
	}
	if body.AllowDuplicate != nil {
		allowDuplicate = *body.AllowDuplicate
	}

	existingLinks, _ := s.deps.Store.ListPageShareLinks(r.Context(), ws.ID, pg.ID)
	var activePub *store.ShareLink
	for i := range existingLinks {
		if existingLinks[i].Kind == "publish" {
			activePub = &existingLinks[i]
			break
		}
	}

	applyPublishUpdates := func(link store.ShareLink) (store.ShareLink, bool) {
		opts := store.UpdatePublishedShareLinkOptionsInput{
			AllowIndex:      body.AllowIndex,
			IncludeSubpages: body.IncludeSubpages,
			AllowDuplicate:  body.AllowDuplicate,
			Now:             now,
		}
		needUpdate := body.AllowIndex != nil || body.IncludeSubpages != nil || body.AllowDuplicate != nil
		if hasCustomSlug {
			if clearCustomSlug {
				if link.CustomSlug || !isOpaquePublishSlug(link.Slug) {
					genSlug, genErr := generateOpaquePublishSlug()
					if genErr != nil {
						writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate publish link.", true, nil)
						return link, false
					}
					f := false
					opts.Slug = &genSlug
					opts.CustomSlug = &f
					needUpdate = true
				}
			} else {
				t := true
				opts.Slug = &nextCustomSlug
				opts.CustomSlug = &t
				needUpdate = true
			}
		}
		if !needUpdate {
			return link, true
		}
		updatedLink, uerr := s.deps.Store.UpdatePublishedShareLinkOptions(r.Context(), ws.ID, link.ID, opts)
		if uerr != nil {
			if errors.Is(uerr, store.ErrConflict) {
				writeProblem(w, r, http.StatusConflict, "slug_taken", "Conflict", "Custom slug is already in use by another published page.", false, []FieldError{{Field: "custom_slug", Code: "slug_taken"}})
				return link, false
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update publish settings.", true, nil)
			return link, false
		}
		return updatedLink, true
	}

	if body.Published != nil {
		if *body.Published {
			isPublished = true
			if activePub == nil {
				reused, rerr := s.deps.Store.ReactivatePublishedShareLink(r.Context(), ws.ID, pg.ID, allowIdx, now)
				if rerr == nil && (reused.CustomSlug || isOpaquePublishSlug(reused.Slug)) {
					updatedLink, ok := applyPublishUpdates(reused)
					if !ok {
						return
					}
					pubSlug = updatedLink.Slug
					allowIdx = updatedLink.AllowIndex
					includeSubpages = updatedLink.IncludeSubpages
					allowDuplicate = updatedLink.AllowDuplicate
					isCustomSlug = updatedLink.CustomSlug
				} else {
					if rerr == nil {
						_ = s.deps.Store.RevokeShareLink(r.Context(), ws.ID, reused.ID, now)
					}
					if hasCustomSlug && !clearCustomSlug {
						pubSlug = nextCustomSlug
						isCustomSlug = true
					} else {
						genSlug, genErr := generateOpaquePublishSlug()
						if genErr != nil {
							writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate publish link.", true, nil)
							return
						}
						pubSlug = genSlug
						isCustomSlug = false
					}
					createdPub, cerr := s.deps.Store.CreateShareLink(r.Context(), store.CreateShareLinkInput{
						WorkspaceID:     ws.ID,
						PageID:          &pg.ID,
						Kind:            "publish",
						Slug:            pubSlug,
						Role:            "view",
						AllowIndex:      allowIdx,
						IncludeSubpages: includeSubpages,
						CustomSlug:      isCustomSlug,
						AllowDuplicate:  allowDuplicate,
						CreatedBy:       p.UserID,
						Now:             now,
					})
					if cerr != nil {
						writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to publish page.", true, nil)
						return
					}
					if isCustomSlug && createdPub.Slug != pubSlug {
						_ = s.deps.Store.RevokeShareLink(r.Context(), ws.ID, createdPub.ID, now)
						writeProblem(w, r, http.StatusConflict, "slug_taken", "Conflict", "Custom slug is already in use by another published page.", false, []FieldError{{Field: "custom_slug", Code: "slug_taken"}})
						return
					}
					pubSlug = createdPub.Slug
					allowIdx = createdPub.AllowIndex
					includeSubpages = createdPub.IncludeSubpages
					allowDuplicate = createdPub.AllowDuplicate
					isCustomSlug = createdPub.CustomSlug
				}
			} else {
				updatedLink, ok := applyPublishUpdates(*activePub)
				if !ok {
					return
				}
				pubSlug = updatedLink.Slug
				allowIdx = updatedLink.AllowIndex
				includeSubpages = updatedLink.IncludeSubpages
				allowDuplicate = updatedLink.AllowDuplicate
				isCustomSlug = updatedLink.CustomSlug
			}
			pubURL = fmt.Sprintf("%s/pub/%s/%s", s.effectiveBaseURL(r), ws.Slug, pubSlug)
		} else {
			isPublished = false
			for _, l := range existingLinks {
				if l.Kind == "publish" {
					_ = s.deps.Store.RevokeShareLink(r.Context(), ws.ID, l.ID, now)
					pubSlug = l.Slug
				}
			}
		}
	} else if activePub != nil {
		isPublished = true
		updatedLink, ok := applyPublishUpdates(*activePub)
		if !ok {
			return
		}
		pubSlug = updatedLink.Slug
		allowIdx = updatedLink.AllowIndex
		includeSubpages = updatedLink.IncludeSubpages
		allowDuplicate = updatedLink.AllowDuplicate
		isCustomSlug = updatedLink.CustomSlug
		pubURL = fmt.Sprintf("%s/pub/%s/%s", s.effectiveBaseURL(r), ws.Slug, pubSlug)
	}
	if isPublished && isCustomSlug {
		customSlugOut = pubSlug
	}

	purgeSlug := pubSlug
	if purgeSlug == "" {
		purgeSlug = updatedPg.Slug
	}
	w.Header().Set("X-Metis-Purge-Tag", "pub:"+ws.Slug+":"+purgeSlug)
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_share_update", "page", pg.ID, "allow", ws.ID, map[string]any{"published": isPublished, "restricted": updatedPg.Restricted})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)

	effGeneralRole, generalRoleIsDefault, inheritedRestricted := s.computeShareGeneralRoleState(r.Context(), ws, updatedPg)
	wctxShare := workspaceContext{ws: ws, mem: mem, principal: p}
	modalShare := s.buildShareModalData(r.Context(), r, wctxShare, updatedPg, true)

	writeJSON(w, http.StatusOK, map[string]any{
		"page": map[string]any{
			"id":                      updatedPg.ID,
			"acl_epoch":               updatedPg.ACLEpoch,
			"general_role":            ptrString(updatedPg.GeneralRole),
			"effective_general_role":  effGeneralRole,
			"general_role_is_default": generalRoleIsDefault,
			"restricted":              updatedPg.Restricted,
			"inherited_restricted":    inheritedRestricted,
			"edit_protected":          updatedPg.EditProtected,
		},
		"effective_general_role":  effGeneralRole,
		"general_role":            ptrString(updatedPg.GeneralRole),
		"general_role_is_default": generalRoleIsDefault,
		"inherited_restricted":    inheritedRestricted,
		"edit_protected":          updatedPg.EditProtected,
		"grants":                  modalShare.Grants,
		"publish": map[string]any{
			"published":        isPublished,
			"slug":             pubSlug,
			"url":              pubURL,
			"allow_index":      allowIdx,
			"include_subpages": includeSubpages,
			"custom_slug":      customSlugOut,
			"allow_duplicate":  allowDuplicate,
		},
	})
}

// A30: POST /api/v1/pages/{pageID}/invite
func (s *Server) handleAPIPageInvite(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, pg, acl.CapShare)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access users or workspace admins can invite people.", false, nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if !isValidEmailBasic(email) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Valid email is required.", false, []FieldError{{Field: "email", Code: "invalid"}})
		return
	}
	role := strings.TrimSpace(body.Role)
	if role == "" {
		role = "edit"
	}
	if !isValidPageACLRole(role) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Role must be full, edit, comment, view, or none.", false, []FieldError{{Field: "role", Code: "invalid"}})
		return
	}

	okGrant, reason := acl.CanGrant(acl.GrantorInfo{
		IsWorkspaceMember: true,
		WorkspaceRole:     acl.Role(mem.Role),
		EffectivePageCaps: dec.Caps,
	}, acl.ScopePage, acl.Role(role))
	if !okGrant {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cannot grant requested permission level ("+reason+").", false, nil)
		return
	}

	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyInvite, ws.ID); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	now := s.nowFn().UTC()
	if existingUser, uerr := s.deps.Store.GetUserByEmail(r.Context(), email); uerr == nil && existingUser.DeactivatedAt == nil {
		if _, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, existingUser.ID); merr == nil {
			grant, gerr := s.deps.Store.UpsertPageACL(r.Context(), ws.ID, pg.ID, existingUser.ID, role, p.UserID, now)
			if gerr != nil {
				writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to grant page access.", true, nil)
				return
			}
			s.recordAudit(r.Context(), r, p.UserID, "user", "page_acl_grant", "page", pg.ID, "allow", ws.ID, map[string]any{"target_user_id": existingUser.ID, "role": role})
			s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
			writeJSON(w, http.StatusCreated, map[string]any{"grant": grant})
			return
		}
	}

	// Creating a workspace membership invite grants workspace-wide access.
	// Require workspace administer capability; page-full non-admin members can only grant existing members or share links.
	if !isWorkspaceAdmin(mem.Role) {
		s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_invite_create", "page", pg.ID, "deny", ws.ID, map[string]any{"reason": "requires_workspace_admin", "role": role})
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only workspace owners or admins can invite people outside the workspace.", false, nil)
		return
	}

	rawTok, tokHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to generate invite token.", true, nil)
		return
	}
	inv, err := s.deps.Store.CreateWorkspaceInvite(r.Context(), store.CreateWorkspaceInviteInput{
		WorkspaceID:   ws.ID,
		Email:         email,
		WorkspaceRole: "member",
		PageID:        &pg.ID,
		PageRole:      &role,
		TokenHash:     tokHash,
		InvitedBy:     p.UserID,
		ExpiresAt:     now.Add(7 * 24 * time.Hour),
		Now:           now,
	})
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create invitation.", true, nil)
		return
	}

	invURL := s.effectiveBaseURL(r) + "/invites/" + url.PathEscape(rawTok)
	_ = s.enqueueOrSendEmail(r.Context(), jobs.EmailJobPayload{
		Template:      "invite",
		To:            email,
		InviterName:   p.DisplayName,
		WorkspaceName: ws.Name,
		URL:           invURL,
	})
	s.recordAudit(r.Context(), r, p.UserID, "user", "workspace_invite_create", "page", pg.ID, "allow", ws.ID, map[string]any{"invite_id": inv.ID, "role": role})
	writeJSON(w, http.StatusCreated, map[string]any{
		"invite":     inv,
		"invite_url": invURL,
	})
}

// A42: PATCH /api/v1/pages/{pageID}/share/grants/{grantID}
func (s *Server) handleAPIPageShareGrantPatch(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	grantID := strings.TrimSpace(r.PathValue("grantID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true, nil)
		return
	}

	dec := s.evaluatePageACL(r.Context(), w, r, ws, mem, pg, acl.CapShare)
	if !dec.Caps.Has(acl.CapView) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false, nil)
		return
	}
	if !dec.Allowed {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Only full-access users or workspace admins can modify grants.", false, nil)
		return
	}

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

	now := s.nowFn().UTC()
	if body.Role == nil || strings.TrimSpace(*body.Role) == "" {
		if err := s.deps.Store.DeletePageACL(r.Context(), ws.ID, pg.ID, grantID, now); err != nil {
			if errors.Is(err, store.ErrNotFound) {
				writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Grant not found.", false, nil)
				return
			}
			writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to remove grant.", true, nil)
			return
		}
		s.recordAudit(r.Context(), r, p.UserID, "user", "page_acl_remove", "page", pg.ID, "allow", ws.ID, map[string]any{"grant_id": grantID})
		s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
		writeJSON(w, http.StatusOK, map[string]any{"removed": true, "grant_id": grantID})
		return
	}

	newRole := strings.TrimSpace(*body.Role)
	if !isValidPageACLRole(newRole) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Invalid role.", false, []FieldError{{Field: "role", Code: "invalid"}})
		return
	}
	okGrant, reason := acl.CanGrant(acl.GrantorInfo{
		IsWorkspaceMember: true,
		WorkspaceRole:     acl.Role(mem.Role),
		EffectivePageCaps: dec.Caps,
	}, acl.ScopePage, acl.Role(newRole))
	if !okGrant {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Cannot grant role ("+reason+").", false, nil)
		return
	}

	grants, err := s.deps.Store.ListPageACL(r.Context(), ws.ID, pg.ID)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load grants.", true, nil)
		return
	}
	var targetUserID string
	for _, g := range grants {
		if g.ID == grantID {
			targetUserID = g.UserID
			break
		}
	}
	if targetUserID == "" {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Grant not found.", false, nil)
		return
	}

	updated, err := s.deps.Store.UpsertPageACL(r.Context(), ws.ID, pg.ID, targetUserID, newRole, p.UserID, now)
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to update grant.", true, nil)
		return
	}
	s.recordAudit(r.Context(), r, p.UserID, "user", "page_acl_update", "page", pg.ID, "allow", ws.ID, map[string]any{"grant_id": grantID, "role": newRole})
	s.publishPageACLChanged(r.Context(), ws.ID, pg.ID)
	writeJSON(w, http.StatusOK, map[string]any{"grant": updated})
}

// A39: POST /api/v1/pages/{pageID}/access-requests
func (s *Server) handleAPIAccessRequestCreate(w http.ResponseWriter, r *http.Request) {
	isJSON := strings.HasPrefix(strings.ToLower(r.Header.Get("Content-Type")), "application/json")
	if !isJSON {
		if !s.parseLimitedForm(w, r) {
			return
		}
	}
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	pageID := strings.TrimSpace(r.PathValue("pageID"))
	ws, mem, pg, err := s.resolveAccessiblePage(r.Context(), p.UserID, pageID)
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		s.writeErrorResponse(w, r, http.StatusNotFound, "not_found", "Not Found", "Page not found.", false)
		return
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load page.", true)
		return
	}

	desiredRole := "view"
	if isJSON {
		raw, ok := s.readLimitedJSON(w, r)
		if !ok {
			return
		}
		var body struct {
			DesiredRole string `json:"desired_role"`
		}
		if len(raw) > 0 && json.Unmarshal(raw, &body) == nil && strings.TrimSpace(body.DesiredRole) != "" {
			desiredRole = strings.TrimSpace(body.DesiredRole)
		}
	} else if dr := strings.TrimSpace(r.FormValue("desired_role")); dr != "" {
		desiredRole = dr
	}

	isGuestOnly := mem.Role == "guest"
	if !isGuestOnly {
		if u, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID); uerr == nil {
			if u.OIDCTier == "metis_guest" && !(u.OIDCIssuer != nil && u.IsInstanceAdmin) {
				isGuestOnly = true
			}
		}
	}
	if isGuestOnly && desiredRole != "view" {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Guest accounts may only request view access.", false, []FieldError{{Field: "desired_role", Code: "invalid"}})
		return
	}

	reqRow, err := s.notifySvc.RequestAccess(r.Context(), ws.ID, pg.ID, p.UserID, desiredRole)
	if err != nil {
		switch {
		case errors.Is(err, notify.ErrInvalidDesiredRole):
			writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", err.Error(), false, nil)
		case errors.Is(err, store.ErrConflict):
			if !isJSON && !wantsJSON(r) {
				http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s?requested=1", ws.Slug, pg.ID), http.StatusSeeOther)
				return
			}
			writeProblem(w, r, http.StatusConflict, "conflict", "Conflict", "Pending access request already exists.", false, nil)
		default:
			s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create access request.", true)
		}
		return
	}

	s.recordAudit(r.Context(), r, p.UserID, "user", "access_request_create", "page", pg.ID, "allow", ws.ID, map[string]any{"desired_role": desiredRole})
	if s.hub != nil {
		if recipients, rerr := s.notifySvc.ListAccessRequestRecipientIDs(r.Context(), ws.ID, reqRow.ID); rerr == nil {
			ts := s.nowFn().UTC().UnixMilli()
			for _, uid := range recipients {
				s.hub.PublishInv(ws.ID, "inbox:"+uid, ts, []string{"inbox"}, "")
			}
		}
	}
	if !isJSON && !wantsJSON(r) {
		http.Redirect(w, r, fmt.Sprintf("/w/%s/p/%s?requested=1", ws.Slug, pg.ID), http.StatusSeeOther)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{"access_request": reqRow})
}

// A40: POST /api/v1/workspaces/{workspaceID}/invites
func (s *Server) handleAPIWorkspaceInviteCreate(w http.ResponseWriter, r *http.Request) {
	if !s.requireCSRF(w, r) {
		return
	}
	p, _ := auth.PrincipalFromContext(r.Context())
	wsID := strings.TrimSpace(r.PathValue("workspaceID"))
	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), wsID)
	if errors.Is(err, store.ErrNotFound) {
		writeProblem(w, r, http.StatusNotFound, "not_found", "Not Found", "Workspace not found.", false, nil)
		return
	}
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true, nil)
		return
	}
	mem, err := s.deps.Store.GetWorkspaceMembership(r.Context(), ws.ID, p.UserID)
	if err != nil || !isWorkspaceAdmin(mem.Role) {
		writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Workspace admin access required.", false, nil)
		return
	}
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyInvite, ws.ID); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}

	raw, ok := s.readLimitedJSON(w, r)
	if !ok {
		return
	}
	var body struct {
		Email string `json:"email"`
		Role  string `json:"role"`
	}
	if err := json.Unmarshal(raw, &body); err != nil {
		writeProblem(w, r, http.StatusBadRequest, "bad_request", "Bad Request", "Invalid JSON payload.", false, nil)
		return
	}
	email := strings.ToLower(strings.TrimSpace(body.Email))
	if !isValidEmailBasic(email) {
		writeProblem(w, r, http.StatusUnprocessableEntity, "validation_failed", "Validation Failed", "Valid email is required.", false, []FieldError{{Field: "email", Code: "invalid"}})
		return
	}
	inv, invURL, err := s.createWorkspaceInviteAndNotify(r.Context(), r, ws, mem.Role, p.UserID, p.DisplayName, email, body.Role)
	if err != nil {
		if errors.Is(err, errInviteRoleForbidden) {
			writeProblem(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Invalid workspace invite role.", false, nil)
			return
		}
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to create workspace invite.", true, nil)
		return
	}
	writeJSON(w, http.StatusCreated, map[string]any{
		"invite":     inv,
		"invite_url": invURL,
	})
}

var errInviteRoleForbidden = errors.New("invite role forbidden")

func (s *Server) createWorkspaceInviteAndNotify(ctx context.Context, r *http.Request, ws store.Workspace, callerRole, actorID, actorName, email, role string) (store.WorkspaceInvite, string, error) {
	role = strings.TrimSpace(role)
	if role == "" {
		role = "member"
	}
	if okGrant, reason := acl.CanGrant(acl.GrantorInfo{
		IsWorkspaceMember: true,
		WorkspaceRole:     acl.Role(callerRole),
	}, acl.ScopeWorkspace, acl.Role(role)); !okGrant {
		return store.WorkspaceInvite{}, "", fmt.Errorf("%w: %s", errInviteRoleForbidden, reason)
	}

	rawTok, tokHash, err := auth.GenerateOpaqueToken()
	if err != nil {
		return store.WorkspaceInvite{}, "", err
	}
	now := s.nowFn().UTC()
	inv, err := s.deps.Store.CreateWorkspaceInvite(ctx, store.CreateWorkspaceInviteInput{
		WorkspaceID:   ws.ID,
		Email:         email,
		WorkspaceRole: role,
		TokenHash:     tokHash,
		InvitedBy:     actorID,
		ExpiresAt:     now.Add(7 * 24 * time.Hour),
		Now:           now,
	})
	if err != nil {
		return store.WorkspaceInvite{}, "", err
	}
	invURL := s.effectiveBaseURL(r) + "/invites/" + url.PathEscape(rawTok)
	_ = s.enqueueOrSendEmail(ctx, jobs.EmailJobPayload{
		Template:      "invite",
		To:            email,
		InviterName:   actorName,
		WorkspaceName: ws.Name,
		URL:           invURL,
	})
	s.recordAudit(ctx, r, actorID, "user", "workspace_invite_create", "workspace", ws.ID, "allow", ws.ID, map[string]any{"invite_id": inv.ID, "role": role})
	return inv, invURL, nil
}

func (s *Server) renderInvitePage(w http.ResponseWriter, r *http.Request, token string) (store.WorkspaceInvite, store.Workspace, *store.User, bool) {
	inv, err := s.deps.Store.GetInviteByTokenHash(r.Context(), auth.HashToken(token))
	now := s.nowFn().UTC()
	if errors.Is(err, store.ErrNotFound) || inv.RevokedAt != nil || inv.AcceptedAt != nil || !now.Before(inv.ExpiresAt) {
		s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{
			Token:   token,
			Expired: true,
		})
		return store.WorkspaceInvite{}, store.Workspace{}, nil, false
	}
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load invitation.", true)
		return store.WorkspaceInvite{}, store.Workspace{}, nil, false
	}

	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), inv.WorkspaceID)
	if err != nil {
		s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{Token: token, Expired: true})
		return store.WorkspaceInvite{}, store.Workspace{}, nil, false
	}
	inviterName := ""
	if inviter, uerr := s.deps.Store.GetUserByID(r.Context(), inv.InvitedBy); uerr == nil {
		inviterName = inviter.DisplayName
	}

	roleLabel := inv.WorkspaceRole
	if inv.PageRole != nil && *inv.PageRole != "" {
		roleLabel = *inv.PageRole
	}

	p, hasAuth := auth.PrincipalFromContext(r.Context())
	if !hasAuth || p.UserID == "" {
		s.renderHTML(w, http.StatusOK, "invite_accept", view.InviteAcceptData{
			Token:         token,
			WorkspaceName: ws.Name,
			WorkspaceSlug: ws.Slug,
			InviterName:   inviterName,
			InviteEmail:   inv.Email,
			Role:          roleLabel,
			NeedsAuth:     true,
		})
		return inv, ws, nil, false
	}

	u, uerr := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if uerr != nil {
		s.renderHTML(w, http.StatusOK, "invite_accept", view.InviteAcceptData{
			Token:         token,
			WorkspaceName: ws.Name,
			WorkspaceSlug: ws.Slug,
			InviterName:   inviterName,
			InviteEmail:   inv.Email,
			Role:          roleLabel,
			NeedsAuth:     true,
		})
		return inv, ws, nil, false
	}
	if u.EmailVerifiedAt == nil {
		s.renderHTML(w, http.StatusOK, "invite_accept", view.InviteAcceptData{
			Token:         token,
			WorkspaceName: ws.Name,
			WorkspaceSlug: ws.Slug,
			InviterName:   inviterName,
			InviteEmail:   inv.Email,
			Role:          roleLabel,
			NeedsVerify:   true,
		})
		return inv, ws, &u, false
	}

	csrfTok := s.ensureCSRFCookie(w, r, p.SessionID)
	if r.Method == http.MethodGet {
		s.renderHTML(w, http.StatusOK, "invite_accept", view.InviteAcceptData{
			Token:         token,
			WorkspaceName: ws.Name,
			WorkspaceSlug: ws.Slug,
			InviterName:   inviterName,
			InviteEmail:   inv.Email,
			Role:          roleLabel,
			CSRFToken:     csrfTok,
		})
		return inv, ws, &u, false
	}
	return inv, ws, &u, true
}

// H22: GET /invites/{token}
func (s *Server) handleInviteAcceptGet(w http.ResponseWriter, r *http.Request) {
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{Expired: true})
		return
	}
	_, _, _, _ = s.renderInvitePage(w, r, token)
}

// H22: POST /invites/{token}
func (s *Server) handleInviteAcceptPost(w http.ResponseWriter, r *http.Request) {
	if !s.parseLimitedForm(w, r) {
		return
	}
	if !s.requireCSRF(w, r) {
		return
	}
	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{Expired: true})
		return
	}

	p, _ := auth.PrincipalFromContext(r.Context())
	u, err := s.deps.Store.GetUserByID(r.Context(), p.UserID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Invalid user account.", false)
		return
	}
	if u.EmailVerifiedAt == nil {
		s.renderHTML(w, http.StatusForbidden, "invite_accept", view.InviteAcceptData{
			Token:       token,
			NeedsVerify: true,
			Error:       "Verify your email address before accepting invitations.",
		})
		return
	}

	inv, err := s.deps.Store.GetInviteByTokenHash(r.Context(), auth.HashToken(token))
	if errors.Is(err, store.ErrNotFound) || inv.RevokedAt != nil || inv.AcceptedAt != nil || !s.nowFn().UTC().Before(inv.ExpiresAt) {
		s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{Token: token, Expired: true})
		return
	}
	if !strings.EqualFold(u.Email, inv.Email) {
		s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Signed-in account email does not match this invitation.", false)
		return
	}
	if u.OIDCTier == "metis_guest" && !(u.OIDCIssuer != nil && u.IsInstanceAdmin) {
		normRole, _ := acl.NormalizeWorkspaceRole(inv.WorkspaceRole)
		if normRole != acl.RoleGuest {
			s.writeErrorResponse(w, r, http.StatusForbidden, "forbidden", "Forbidden", "Guest-tier accounts cannot accept member or admin workspace invitations.", false)
			return
		}
	}

	accepted, err := s.deps.Store.AcceptWorkspaceInviteTx(r.Context(), auth.HashToken(token), u.ID, s.nowFn().UTC())
	if err != nil {
		if errors.Is(err, store.ErrTokenExpired) || errors.Is(err, store.ErrTokenUsed) || errors.Is(err, store.ErrNotFound) {
			s.renderHTML(w, http.StatusGone, "invite_accept", view.InviteAcceptData{Token: token, Expired: true})
			return
		}
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to accept invitation.", true)
		return
	}

	ws, err := s.deps.Store.GetWorkspaceByID(r.Context(), accepted.WorkspaceID)
	if err != nil {
		s.writeErrorResponse(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to load workspace.", true)
		return
	}
	if p.SessionID != "" {
		_ = s.deps.Store.SetSessionActiveWorkspace(r.Context(), p.SessionID, ws.ID)
	}
	s.recordAudit(r.Context(), r, u.ID, "user", "workspace_invite_accept", "workspace", ws.ID, "allow", ws.ID, map[string]any{"invite_id": accepted.ID})

	target := fmt.Sprintf("/w/%s/home", ws.Slug)
	if accepted.PageID != nil && *accepted.PageID != "" {
		target = fmt.Sprintf("/w/%s/p/%s", ws.Slug, *accepted.PageID)
	}
	http.Redirect(w, r, target, http.StatusSeeOther)
}

const shareMediaTokenTTL = 15 * time.Minute

type shareMediaTokenClaims struct {
	WorkspaceID string    `json:"ws"`
	PageID      string    `json:"pg"`
	ShareLinkID string    `json:"sl"`
	FileID      string    `json:"fid"`
	ExpiresAt   time.Time `json:"exp"`
}

func (s *Server) signShareMediaToken(claims shareMediaTokenClaims) (string, error) {
	raw, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	payload := base64.RawURLEncoding.EncodeToString(raw)
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte("share-media:"))
	_, _ = mac.Write([]byte(payload))
	sig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	return payload + "." + sig, nil
}

func (s *Server) verifyShareMediaToken(tok string, now time.Time) (shareMediaTokenClaims, bool) {
	parts := strings.Split(tok, ".")
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return shareMediaTokenClaims{}, false
	}
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte("share-media:"))
	_, _ = mac.Write([]byte(parts[0]))
	wantSig := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
	if !hmac.Equal([]byte(parts[1]), []byte(wantSig)) {
		return shareMediaTokenClaims{}, false
	}
	raw, err := base64.RawURLEncoding.DecodeString(parts[0])
	if err != nil {
		return shareMediaTokenClaims{}, false
	}
	var claims shareMediaTokenClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return shareMediaTokenClaims{}, false
	}
	if claims.WorkspaceID == "" || claims.PageID == "" || claims.ShareLinkID == "" || claims.FileID == "" {
		return shareMediaTokenClaims{}, false
	}
	if !now.UTC().Before(claims.ExpiresAt.UTC()) {
		return shareMediaTokenClaims{}, false
	}
	return claims, true
}

func (s *Server) attachShareMediaQueries(nodes []view.BlockView, wsID, pageID, shareLinkID string, exp time.Time) {
	for i := range nodes {
		targetFileID := ""
		if nodes[i].FileID != "" && (nodes[i].Type == "image" || nodes[i].Type == "file" || nodes[i].IsPlugin) {
			targetFileID = nodes[i].FileID
		} else if nodes[i].PreviewFileID != "" {
			targetFileID = nodes[i].PreviewFileID
		}
		if targetFileID != "" {
			if tok, err := s.signShareMediaToken(shareMediaTokenClaims{
				WorkspaceID: wsID,
				PageID:      pageID,
				ShareLinkID: shareLinkID,
				FileID:      targetFileID,
				ExpiresAt:   exp,
			}); err == nil {
				nodes[i].MediaQuery = "?st=" + url.QueryEscape(tok)
			}
		}
		if len(nodes[i].Children) > 0 {
			s.attachShareMediaQueries(nodes[i].Children, wsID, pageID, shareLinkID, exp)
		}
	}
}

func scrubPublicDatabaseRow(r *view.DatabaseRow) {
	r.Href = ""
	r.OwnerID = ""
	r.OwnerName = ""
	r.OwnerInitials = ""
	r.OwnerColor = ""
	r.CoverURL = ""
	for i := range r.Cells {
		switch r.Cells[i].PropertyType {
		case dbview.PropPerson:
			r.Cells[i].RawValue = ""
			r.Cells[i].DisplayText = ""
			r.Cells[i].AvatarInitials = ""
			r.Cells[i].AvatarColor = ""
		case dbview.PropCreatedBy, dbview.PropLastEditedBy:
			r.Cells[i].RawValue = ""
			r.Cells[i].AvatarInitials = ""
			r.Cells[i].AvatarColor = ""
			if r.Cells[i].DisplayText != "" {
				r.Cells[i].DisplayText = "Member"
			}
		case dbview.PropEmail, dbview.PropPhone:
			r.Cells[i].RawValue = ""
			r.Cells[i].DisplayText = ""
			r.Cells[i].URL = ""
		case dbview.PropFiles:
			r.Cells[i].RawValue = ""
			for j := range r.Cells[i].Files {
				r.Cells[i].Files[j].FileID = ""
				r.Cells[i].Files[j].Href = ""
			}
		case dbview.PropRelation:
			for j := range r.Cells[i].Links {
				r.Cells[i].Links[j].Href = ""
			}
		}
	}
}

func (s *Server) buildPublicDatabaseViewData(ctx context.Context, sl store.ShareLink, collectionID, viewParam, basePublicURL string) (view.DatabaseViewData, error) {
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, sl.WorkspaceID)
	if err != nil || ws.DeletedAt != nil {
		return view.DatabaseViewData{}, store.ErrNotFound
	}
	creatorUser, uerr := s.deps.Store.GetUserByID(ctx, sl.CreatedBy)
	creatorMem, merr := s.deps.Store.GetWorkspaceMembership(ctx, sl.WorkspaceID, sl.CreatedBy)
	if uerr != nil || creatorUser.DeactivatedAt != nil || merr != nil {
		return view.DatabaseViewData{}, store.ErrNotFound
	}

	coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, collectionID)
	if err != nil {
		return view.DatabaseViewData{}, err
	}
	hostPg, err := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID)
	if err != nil || hostPg.DeletedAt != nil {
		return view.DatabaseViewData{}, store.ErrNotFound
	}
	// If embedded on another page, reject restricted host collections; always attenuate by creator CapView.
	isDirectTarget := sl.PageID != nil && *sl.PageID == hostPg.ID
	if !isDirectTarget && hostPg.Restricted {
		return view.DatabaseViewData{}, store.ErrNotFound
	}
	if !s.canViewPageACL(ctx, nil, nil, ws, creatorMem, hostPg) {
		return view.DatabaseViewData{}, store.ErrNotFound
	}

	in := dbview.ProjectViewInput{
		WorkspaceID:  ws.ID,
		CollectionID: collectionID,
		CanViewRow: func(rp store.Page) bool {
			if rp.Restricted {
				return false
			}
			return s.canViewPageACL(ctx, nil, nil, ws, creatorMem, rp)
		},
	}
	if viewParam != "" {
		if ids.IsValid(viewParam) {
			in.ViewID = viewParam
		} else {
			in.ViewSlug = viewParam
		}
	}

	proj, err := s.dbViewSvc.ProjectView(ctx, in)
	if err != nil {
		return view.DatabaseViewData{}, err
	}

	members, err := s.deps.Store.ListWorkspaceMembers(ctx, ws.ID)
	if err != nil {
		members = nil
	}
	memberByID := buildMemberMap(members)

	tabs := make([]view.DatabaseViewTab, 0, len(proj.Views))
	for _, v := range proj.Views {
		q := url.Values{}
		q.Set("view", v.Slug)
		tabs = append(tabs, view.DatabaseViewTab{
			ID:       v.ID,
			Name:     v.Name,
			Slug:     v.Slug,
			Kind:     v.Kind,
			IsActive: v.ID == proj.View.ID,
			Href:     basePublicURL + "?" + q.Encode(),
		})
	}

	props := buildViewDatabaseProperties(proj.Properties)
	coverPropID := ptrString(proj.View.CoverPropertyID)

	rows := make([]view.DatabaseRow, 0, len(proj.Rows))
	for _, pr := range proj.Rows {
		vr := mapProjectedRowToViewWithCover("", pr, proj.Properties, memberByID, coverPropID)
		scrubPublicDatabaseRow(&vr)
		rows = append(rows, vr)
	}

	boardCols := make([]view.BoardColumn, 0, len(proj.BoardColumns))
	boardCounts := make(map[string]int, len(proj.BoardColumns))
	for _, col := range proj.BoardColumns {
		colRows := make([]view.DatabaseRow, 0, len(col.Rows))
		for _, pr := range col.Rows {
			vr := mapProjectedRowToViewWithCover("", pr, proj.Properties, memberByID, coverPropID)
			scrubPublicDatabaseRow(&vr)
			colRows = append(colRows, vr)
		}
		boardCounts[col.Label] = col.Count
		boardCols = append(boardCols, view.BoardColumn{
			Key:         col.Label,
			Label:       col.Label,
			StatusClass: statusClassFor(col.Label),
			Count:       col.Count,
			Rows:        colRows,
		})
	}

	var visiblePropIDs []string
	if strings.TrimSpace(proj.View.VisiblePropertyIDs) != "" && proj.View.VisiblePropertyIDs != "[]" {
		_ = json.Unmarshal([]byte(proj.View.VisiblePropertyIDs), &visiblePropIDs)
	}

	return view.DatabaseViewData{
		CollectionID:       proj.Collection.ID,
		PageID:             proj.Collection.PageID,
		Title:              proj.Collection.Name,
		ActiveViewID:       proj.View.ID,
		ActiveKind:         proj.View.Kind,
		ActiveFilter:       proj.QuickFilter,
		ActiveSort:         proj.SortBy,
		ActiveSortDir:      proj.SortDir,
		CoverPropertyID:    coverPropID,
		FilterGroup:        proj.FilterGroup,
		Aggregations:       mapViewAggregations(proj.Aggregations),
		ViewOptions:        proj.ViewOptions,
		PublicMode:         true,
		CanEdit:            false,
		TotalCount:         proj.TotalCount,
		BoardCounts:        boardCounts,
		HasMore:            proj.HasMore,
		NextCursor:         proj.NextCursor,
		Tabs:               tabs,
		Properties:         props,
		VisiblePropertyIDs: visiblePropIDs,
		Rows:               rows,
		BoardColumns:       boardCols,
		CalendarDays:       buildCalendarDays(proj.View.Kind, proj.ViewOptions, proj.Properties, rows),
		TimelineRows:       buildTimelineRows(proj.View.Kind, proj.ViewOptions, proj.Properties, rows),
	}, nil
}

func (s *Server) attachPublicDatabases(ctx context.Context, sl store.ShareLink, nodes []view.BlockView, qView, basePublicURL string) {
	for i := range nodes {
		if nodes[i].Type == "database" && nodes[i].CollectionID != "" {
			vParam := qView
			if vParam == "" {
				vParam = nodes[i].ViewID
			}
			dbData, err := s.buildPublicDatabaseViewData(ctx, sl, nodes[i].CollectionID, vParam, basePublicURL)
			if err != nil && vParam != "" && vParam != nodes[i].ViewID {
				dbData, err = s.buildPublicDatabaseViewData(ctx, sl, nodes[i].CollectionID, nodes[i].ViewID, basePublicURL)
			}
			if err != nil && (vParam != "" || nodes[i].ViewID != "") {
				dbData, err = s.buildPublicDatabaseViewData(ctx, sl, nodes[i].CollectionID, "", basePublicURL)
			}
			if err == nil {
				nodes[i].Database = &dbData
			}
		}
		if len(nodes[i].Children) > 0 {
			s.attachPublicDatabases(ctx, sl, nodes[i].Children, qView, basePublicURL)
		}
	}
}

func (s *Server) buildReadOnlyPublicBlockTreeWithRaw(ctx context.Context, sl store.ShareLink, wsID, pageID, shareLinkID, qView, basePublicURL string) ([]view.BlockView, []store.Block, error) {
	rawBlocks, err := s.deps.Store.ListLiveBlocksWindow(ctx, pageID, initialPageBlockLimit, 0)
	if err != nil {
		return nil, nil, err
	}
	inputs := make([]view.BlockInput, 0, len(rawBlocks))
	for _, b := range rawBlocks {
		inputs = append(inputs, view.BlockInput{
			ID:        b.ID,
			ParentID:  ptrString(b.ParentBlockID),
			Depth:     b.Depth,
			Type:      b.Type,
			OrderKey:  b.OrderKey,
			Version:   b.Version,
			Props:     json.RawMessage(b.Props),
			PlainText: b.PlainText,
		})
	}
	tree, _, _, err := view.BuildBlockTree(inputs, false, nil)
	if err == nil {
		view.MarkPluginBlocks(tree, s.pluginsByType, false)
		if shareLinkID != "" {
			s.attachShareMediaQueries(tree, wsID, pageID, shareLinkID, s.nowFn().UTC().Add(shareMediaTokenTTL))
		}
		s.attachPublicDatabases(ctx, sl, tree, qView, basePublicURL)
	}
	return tree, rawBlocks, err
}

func (s *Server) buildReadOnlyPublicBlockTree(ctx context.Context, sl store.ShareLink, wsID, pageID, shareLinkID, qView, basePublicURL string) ([]view.BlockView, error) {
	tree, _, err := s.buildReadOnlyPublicBlockTreeWithRaw(ctx, sl, wsID, pageID, shareLinkID, qView, basePublicURL)
	return tree, err
}

const maxPublishedSubtreePages = 500

func (s *Server) buildPublishedSubtree(ctx context.Context, ws store.Workspace, sl store.ShareLink, rootPg store.Page, creatorMem *store.Membership) ([]store.Page, error) {
	if !sl.IncludeSubpages || creatorMem == nil || ws.DeletedAt != nil || rootPg.DeletedAt != nil || rootPg.ArchivedAt != nil {
		return nil, nil
	}
	allPages, err := s.deps.Store.ListSidebarPages(ctx, ws.ID, creatorMem.UserID)
	if err != nil {
		return nil, err
	}

	pageByID := make(map[string]store.Page, len(allPages)+1)
	childrenByParent := make(map[string][]store.Page)
	for _, p := range allPages {
		pageByID[p.ID] = p
		if p.ParentPageID != nil && *p.ParentPageID != "" {
			childrenByParent[*p.ParentPageID] = append(childrenByParent[*p.ParentPageID], p)
		}
	}
	pageByID[rootPg.ID] = rootPg

	for pid, kids := range childrenByParent {
		sort.SliceStable(kids, func(i, j int) bool {
			if kids[i].OrderKey != kids[j].OrderKey {
				return kids[i].OrderKey < kids[j].OrderKey
			}
			if !kids[i].CreatedAt.Equal(kids[j].CreatedAt) {
				return kids[i].CreatedAt.Before(kids[j].CreatedAt)
			}
			return kids[i].ID < kids[j].ID
		})
		childrenByParent[pid] = kids
	}

	aclCtx := withACLBatchContext(ctx, nil, pageByID)
	out := make([]store.Page, 0, 16)
	visited := map[string]bool{rootPg.ID: true}
	out = append(out, rootPg)

	var walk func(parentID string)
	walk = func(parentID string) {
		if len(out) >= maxPublishedSubtreePages {
			return
		}
		for _, child := range childrenByParent[parentID] {
			if len(out) >= maxPublishedSubtreePages {
				return
			}
			if visited[child.ID] {
				continue
			}
			visited[child.ID] = true
			if child.Restricted || child.DeletedAt != nil || child.ArchivedAt != nil || child.Kind == "row" {
				continue
			}
			if child.OwnerMemberID != nil && *child.OwnerMemberID != "" {
				if rootPg.OwnerMemberID == nil || *child.OwnerMemberID != *rootPg.OwnerMemberID {
					continue
				}
			}
			if !acl.Authorize(s.buildPageEvalInput(aclCtx, ws, *creatorMem, child), acl.CapView).Allowed {
				continue
			}
			out = append(out, child)
			walk(child.ID)
		}
	}
	walk(rootPg.ID)
	return out, nil
}

func (s *Server) isPageInPublishedSubtree(ctx context.Context, sl store.ShareLink, targetPageID string) bool {
	if !sl.IncludeSubpages || sl.PageID == nil || *sl.PageID == "" || targetPageID == "" {
		return false
	}
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, sl.WorkspaceID)
	if err != nil || ws.DeletedAt != nil {
		return false
	}
	rootPg, err := s.deps.Store.GetPageByID(ctx, sl.WorkspaceID, *sl.PageID)
	if err != nil || rootPg.DeletedAt != nil {
		return false
	}
	if !s.evalShareLinkDecision(ctx, sl, rootPg).Allowed {
		return false
	}
	creatorUser, uerr := s.deps.Store.GetUserByID(ctx, sl.CreatedBy)
	creatorMem, merr := s.deps.Store.GetWorkspaceMembership(ctx, sl.WorkspaceID, sl.CreatedBy)
	if uerr != nil || creatorUser.DeactivatedAt != nil || merr != nil {
		return false
	}
	subtree, err := s.buildPublishedSubtree(ctx, ws, sl, rootPg, &creatorMem)
	if err != nil {
		return false
	}
	for _, p := range subtree {
		if p.ID == targetPageID {
			return true
		}
	}
	return false
}

var internalPageHrefPattern = regexp.MustCompile(`href="(/w/[^"/]+/p/([0-9a-fA-F-]+)((?:[?#][^"]*)?))"`)
var internalPageURLPattern = regexp.MustCompile(`^/w/[^/]+/p/([0-9a-fA-F-]+)((?:[?#].*)?)$`)

func rewritePublicSiteHTML(raw template.HTML, hrefByID map[string]string) template.HTML {
	if len(hrefByID) == 0 || raw == "" {
		return raw
	}
	s := string(raw)
	if !strings.Contains(s, "/w/") {
		return raw
	}
	replaced := internalPageHrefPattern.ReplaceAllStringFunc(s, func(match string) string {
		sub := internalPageHrefPattern.FindStringSubmatch(match)
		if len(sub) < 4 {
			return match
		}
		targetHref, ok := hrefByID[strings.ToLower(sub[2])]
		if !ok {
			return match
		}
		return `href="` + targetHref + sub[3] + `"`
	})
	// #nosec G203 -- targetHref is strictly /pub/{ws}/{slug}[/{id}] derived from escaped slugs/UUIDs; suffix is preserved from already-escaped HTML.
	return template.HTML(replaced)
}

func rewritePublicSiteLinks(nodes []view.BlockView, hrefByID map[string]string) {
	if len(hrefByID) == 0 {
		return
	}
	for i := range nodes {
		nodes[i].RichHTML = rewritePublicSiteHTML(nodes[i].RichHTML, hrefByID)
		for j := range nodes[i].ListItems {
			nodes[i].ListItems[j].RichHTML = rewritePublicSiteHTML(nodes[i].ListItems[j].RichHTML, hrefByID)
		}
		for ri := range nodes[i].TableRows {
			for ci := range nodes[i].TableRows[ri] {
				nodes[i].TableRows[ri][ci] = rewritePublicSiteHTML(nodes[i].TableRows[ri][ci], hrefByID)
			}
		}
		if strings.HasPrefix(nodes[i].BookmarkURL, "/w/") {
			if sub := internalPageURLPattern.FindStringSubmatch(nodes[i].BookmarkURL); len(sub) >= 3 {
				if targetHref, ok := hrefByID[strings.ToLower(sub[1])]; ok {
					nodes[i].BookmarkURL = targetHref + sub[2]
				}
			}
		}
		if len(nodes[i].Children) > 0 {
			rewritePublicSiteLinks(nodes[i].Children, hrefByID)
		}
	}
}

func isTextDescriptionBlock(blockType string) bool {
	switch blockType {
	case "paragraph", "heading", "blockquote", "callout", "toggle", "bullet_list", "numbered_list", "todo":
		return true
	default:
		return false
	}
}

func extractPublicOGDescription(rawBlocks []store.Block) string {
	for _, b := range rawBlocks {
		if !isTextDescriptionBlock(b.Type) {
			continue
		}
		txt := strings.Join(strings.Fields(strings.TrimSpace(b.PlainText)), " ")
		if txt == "" {
			continue
		}
		if utf8.RuneCountInString(txt) <= 160 {
			return txt
		}
		runes := []rune(txt)
		return strings.TrimSpace(string(runes[:159])) + "…"
	}
	return ""
}

func findFirstPublicImageURL(nodes []view.BlockView) string {
	for _, n := range nodes {
		if n.Type == "image" && n.FileID != "" && n.MediaQuery != "" {
			return "/f/" + url.PathEscape(n.FileID) + n.MediaQuery
		}
		if n.PreviewFileID != "" && n.MediaQuery != "" {
			return "/f/" + url.PathEscape(n.PreviewFileID) + n.MediaQuery
		}
		if len(n.Children) > 0 {
			if found := findFirstPublicImageURL(n.Children); found != "" {
				return found
			}
		}
	}
	return ""
}

func (s *Server) hasAuthenticatedSession(r *http.Request) bool {
	if p, ok := auth.PrincipalFromContext(r.Context()); ok && p.Kind == auth.PrincipalUser && p.UserID != "" {
		return true
	}
	if s.deps.Auth == nil || r == nil {
		return false
	}
	if tok := readCookieAny(r, auth.SessionCookieName, auth.DevSessionCookieName); tok != "" {
		if _, _, err := s.deps.Auth.ValidateSession(r.Context(), tok); err == nil {
			return true
		}
	}
	return false
}

func (s *Server) evalShareLinkDecision(ctx context.Context, sl store.ShareLink, pg store.Page) acl.Decision {
	ws, err := s.deps.Store.GetWorkspaceByID(ctx, sl.WorkspaceID)
	if err != nil || ws.DeletedAt != nil {
		return acl.Decision{Allowed: false, Reason: "workspace_missing"}
	}
	creatorUser, uerr := s.deps.Store.GetUserByID(ctx, sl.CreatedBy)
	creatorMem, merr := s.deps.Store.GetWorkspaceMembership(ctx, sl.WorkspaceID, sl.CreatedBy)
	creatorActive := uerr == nil && creatorUser.DeactivatedAt == nil && merr == nil

	var creatorRole acl.Role
	if creatorActive {
		creatorDec := acl.Authorize(s.buildPageEvalInput(ctx, ws, creatorMem, pg), acl.CapView)
		creatorRole = roleFromCaps(creatorDec.Caps)
		if creatorDec.AdminOverride {
			creatorRole = acl.RoleOwner
		}
	}

	// Share-link target checks restriction (R9) without a user grant unless creator is active.
	in := acl.EvalInput{
		PrincipalKind:          acl.PrincipalShareLink,
		WorkspaceSuspended:     ws.DeletedAt != nil,
		PageTrashed:            pg.DeletedAt != nil,
		ShareLinkInvalid:       sl.RevokedAt != nil || (sl.ExpiresAt != nil && !s.nowFn().UTC().Before(*sl.ExpiresAt)) || (sl.MaxUses != nil && sl.UseCount >= *sl.MaxUses),
		ShareLinkTargetMatches: sl.PageID != nil && *sl.PageID == pg.ID,
		ShareLinkRole:          mapShareLinkRoleToACL(sl.Role),
		ShareLinkCreatorActive: creatorActive,
		ShareLinkCreatorRole:   creatorRole,
		PageRestricted:         pg.Restricted,
		HasRestrictedGrant:     creatorActive && creatorRole != acl.RoleNone,
		RestrictedGrantRole:    creatorRole,
	}
	return acl.Authorize(in, acl.CapView)
}

func (s *Server) renderPublishedSitePage(w http.ResponseWriter, r *http.Request, sl store.ShareLink, rootPg, targetPg store.Page, wsSlugRoute string) {
	ctx := r.Context()
	ws, werr := s.deps.Store.GetWorkspaceByID(ctx, sl.WorkspaceID)
	if werr != nil || ws.DeletedAt != nil {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	siteRootHref := "/pub/" + url.PathEscape(ws.Slug) + "/" + url.PathEscape(sl.Slug)
	if wsSlugRoute == "" {
		siteRootHref = "/pub/" + url.PathEscape(sl.Slug)
	}
	currentHref := siteRootHref
	if targetPg.ID != rootPg.ID {
		currentHref = siteRootHref + "/" + url.PathEscape(targetPg.ID)
	}

	var siteNav []view.PublicNavItem
	var hrefByID map[string]string
	if sl.IncludeSubpages {
		if creatorMem, merr := s.deps.Store.GetWorkspaceMembership(ctx, sl.WorkspaceID, sl.CreatedBy); merr == nil {
			if subtree, serr := s.buildPublishedSubtree(ctx, ws, sl, rootPg, &creatorMem); serr == nil && len(subtree) > 0 {
				depthByID := map[string]int{rootPg.ID: 0}
				hrefByID = make(map[string]string, len(subtree))
				siteNav = make([]view.PublicNavItem, 0, len(subtree))
				for _, item := range subtree {
					d := 0
					parentID := ptrString(item.ParentPageID)
					if item.ID != rootPg.ID {
						if pd, ok := depthByID[parentID]; ok {
							d = pd + 1
						} else {
							d = 1
						}
						depthByID[item.ID] = d
					} else {
						parentID = ""
					}
					href := siteRootHref
					if item.ID != rootPg.ID {
						href = siteRootHref + "/" + url.PathEscape(item.ID)
					}
					hrefByID[strings.ToLower(item.ID)] = href
					siteNav = append(siteNav, view.PublicNavItem{
						PageID:    item.ID,
						Title:     fallbackTitle(item.Title),
						Icon:      ptrString(item.Icon),
						Href:      href,
						Depth:     d,
						IsCurrent: item.ID == targetPg.ID,
						ParentID:  parentID,
					})
				}
			}
		}
	}

	qView := strings.TrimSpace(r.URL.Query().Get("view"))
	tree, rawBlocks, err := s.buildReadOnlyPublicBlockTreeWithRaw(ctx, sl, sl.WorkspaceID, targetPg.ID, sl.ID, qView, currentHref)
	if err != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to render published page.")
		return
	}
	if len(hrefByID) > 0 {
		rewritePublicSiteLinks(tree, hrefByID)
	}

	var pubDB *view.DatabaseViewData
	if targetPg.Kind == "collection" {
		if coll, cerr := s.dbViewSvc.GetCollectionByPageID(ctx, sl.WorkspaceID, targetPg.ID); cerr == nil {
			if dbData, derr := s.buildPublicDatabaseViewData(ctx, sl, coll.ID, qView, currentHref); derr == nil {
				pubDB = &dbData
			}
		}
	}

	cover := s.buildPageCoverView(targetPg.Cover, sl.WorkspaceID, targetPg.ID, sl.ID)
	baseOrigin := strings.TrimRight(s.effectiveBaseURL(r), "/")
	canonicalURL := baseOrigin + currentHref
	ogImage := ""
	if cover.HasCover && cover.ImageURL != "" {
		ogImage = baseOrigin + cover.ImageURL
	} else if firstImg := findFirstPublicImageURL(tree); firstImg != "" {
		ogImage = baseOrigin + firstImg
	}
	siteName := strings.TrimSpace(ws.Name)
	if siteName == "" {
		siteName = "Metis"
	}
	title := fallbackTitle(targetPg.Title)

	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "no-store")
	if !sl.AllowIndex {
		w.Header().Set("X-Robots-Tag", "noindex, nofollow")
	}

	if err := s.deps.View.Render(w, http.StatusOK, "public_page", view.PublicPageData{
		Title:               title,
		Icon:                ptrString(targetPg.Icon),
		Cover:               cover,
		Kind:                "publish",
		AllowIndex:          sl.AllowIndex,
		BlockTree:           tree,
		Database:            pubDB,
		OGTitle:             title,
		OGDescription:       extractPublicOGDescription(rawBlocks),
		OGURL:               canonicalURL,
		OGImage:             ogImage,
		OGType:              "article",
		CanonicalURL:        canonicalURL,
		SiteName:            siteName,
		SiteRootTitle:       fallbackTitle(rootPg.Title),
		SiteRootHref:        siteRootHref,
		SiteNav:             siteNav,
		AllowDuplicate:      sl.AllowDuplicate,
		DuplicateSourceWS:   ws.Slug,
		DuplicateSourceSlug: sl.Slug,
		IsAuthed:            s.hasAuthenticatedSession(r),
	}); err != nil {
		s.logger.Error("public page render error", "request_id", RequestIDFromContext(ctx), "error", err)
	}
}

// H13: GET /pub/{ws}/{slug} (canonical) and GET /pub/{slug} (legacy fallback)
// Separate chrome-free public renderer; zero session cookies.
func (s *Server) handlePublicPageGet(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyPublicPage, s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	wsSlug := strings.TrimSpace(r.PathValue("ws"))
	slug := strings.TrimSpace(r.PathValue("slug"))
	if slug == "" {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	now := s.nowFn().UTC()
	var (
		sl  store.ShareLink
		pg  store.Page
		err error
	)
	if wsSlug != "" {
		sl, pg, err = s.deps.Store.GetPublishedPageByWorkspaceAndSlug(r.Context(), wsSlug, slug, now)
		if errors.Is(err, store.ErrNotFound) {
			alias, aerr := s.deps.Store.GetPublishedPageAliasByWorkspaceAndSlug(r.Context(), wsSlug, slug, now)
			if aerr == nil && alias.Page.DeletedAt == nil {
				if dec := s.evalShareLinkDecision(r.Context(), alias.Link, alias.Page); dec.Allowed &&
					alias.NewWorkspaceSlug != "" && alias.Link.Slug != "" &&
					(alias.NewWorkspaceSlug != wsSlug || alias.Link.Slug != slug) {
					w.Header().Set("Referrer-Policy", "no-referrer")
					w.Header().Set("Cache-Control", "no-store")
					if !alias.Link.AllowIndex {
						w.Header().Set("X-Robots-Tag", "noindex, nofollow")
					}
					http.Redirect(w, r, fmt.Sprintf("/pub/%s/%s", alias.NewWorkspaceSlug, alias.Link.Slug), http.StatusMovedPermanently)
					return
				}
			} else if aerr != nil && !errors.Is(aerr, store.ErrNotFound) {
				err = aerr
			}
		}
	} else {
		sl, pg, err = s.deps.Store.GetPublishedPageBySlug(r.Context(), slug, now)
	}
	if errors.Is(err, store.ErrNotFound) || pg.DeletedAt != nil {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}
	if err != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to load published page.")
		return
	}

	// Verify R10 creator attenuation
	dec := s.evalShareLinkDecision(r.Context(), sl, pg)
	if !dec.Allowed {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	s.renderPublishedSitePage(w, r, sl, pg, pg, wsSlug)
}

// GET /pub/{ws}/{slug}/{subPageID}
func (s *Server) handlePublicSiteSubpageGet(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyPublicPage, s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	wsSlug := strings.TrimSpace(r.PathValue("ws"))
	slug := strings.TrimSpace(r.PathValue("slug"))
	subPageID := strings.TrimSpace(r.PathValue("subPageID"))
	if wsSlug == "" || slug == "" || subPageID == "" {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	now := s.nowFn().UTC()
	sl, rootPg, err := s.deps.Store.GetPublishedPageByWorkspaceAndSlug(r.Context(), wsSlug, slug, now)
	if errors.Is(err, store.ErrNotFound) {
		alias, aerr := s.deps.Store.GetPublishedPageAliasByWorkspaceAndSlug(r.Context(), wsSlug, slug, now)
		if aerr == nil && alias.Page.DeletedAt == nil && alias.Link.IncludeSubpages {
			if dec := s.evalShareLinkDecision(r.Context(), alias.Link, alias.Page); dec.Allowed &&
				alias.NewWorkspaceSlug != "" && alias.Link.Slug != "" &&
				(alias.NewWorkspaceSlug != wsSlug || alias.Link.Slug != slug) {
				w.Header().Set("Referrer-Policy", "no-referrer")
				w.Header().Set("Cache-Control", "no-store")
				if !alias.Link.AllowIndex {
					w.Header().Set("X-Robots-Tag", "noindex, nofollow")
				}
				http.Redirect(w, r, fmt.Sprintf("/pub/%s/%s/%s", url.PathEscape(alias.NewWorkspaceSlug), url.PathEscape(alias.Link.Slug), url.PathEscape(subPageID)), http.StatusMovedPermanently)
				return
			}
		} else if aerr != nil && !errors.Is(aerr, store.ErrNotFound) {
			err = aerr
		}
	}
	if errors.Is(err, store.ErrNotFound) || rootPg.DeletedAt != nil || !sl.IncludeSubpages {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}
	if err != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to load published page.")
		return
	}

	if !s.evalShareLinkDecision(r.Context(), sl, rootPg).Allowed {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	if subPageID == rootPg.ID {
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Cache-Control", "no-store")
		if !sl.AllowIndex {
			w.Header().Set("X-Robots-Tag", "noindex, nofollow")
		}
		http.Redirect(w, r, fmt.Sprintf("/pub/%s/%s", url.PathEscape(wsSlug), url.PathEscape(slug)), http.StatusMovedPermanently)
		return
	}

	ws, werr := s.deps.Store.GetWorkspaceByID(r.Context(), sl.WorkspaceID)
	creatorUser, uerr := s.deps.Store.GetUserByID(r.Context(), sl.CreatedBy)
	creatorMem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), sl.WorkspaceID, sl.CreatedBy)
	if werr != nil || ws.DeletedAt != nil || uerr != nil || creatorUser.DeactivatedAt != nil || merr != nil {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	subtree, serr := s.buildPublishedSubtree(r.Context(), ws, sl, rootPg, &creatorMem)
	if serr != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to load published site.")
		return
	}
	var targetPg *store.Page
	for i := range subtree {
		if subtree[i].ID == subPageID {
			targetPg = &subtree[i]
			break
		}
	}
	if targetPg == nil {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Published page not found.")
		return
	}

	s.renderPublishedSitePage(w, r, sl, rootPg, *targetPg, wsSlug)
}

// GET /robots.txt
func (s *Server) handleRobotsTxt(w http.ResponseWriter, r *http.Request) {
	origin := strings.NewReplacer("\r", "", "\n", "").Replace(strings.TrimRight(s.effectiveBaseURL(r), "/"))
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Header().Set("Cache-Control", "public, max-age=300")
	w.WriteHeader(http.StatusOK)
	// #nosec G705 -- Content-Type is text/plain with nosniff; origin is sanitized against CR/LF
	_, _ = fmt.Fprintf(w, "User-agent: *\nAllow: /pub/\nDisallow: /api/\nDisallow: /w/\nDisallow: /r/\nDisallow: /s/\nDisallow: /auth/\nDisallow: /oauth/\nSitemap: %s/sitemap.xml\n", origin)
}

type sitemapURL struct {
	Loc     string `xml:"loc"`
	LastMod string `xml:"lastmod,omitempty"`
}

type sitemapURLSet struct {
	XMLName xml.Name     `xml:"urlset"`
	Xmlns   string       `xml:"xmlns,attr"`
	URLs    []sitemapURL `xml:"url"`
}

// GET /sitemap.xml
func (s *Server) handleSitemapXML(w http.ResponseWriter, r *http.Request) {
	if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyPublicPage, s.clientIP(r)); !allowed {
		s.writeRateLimited(w, r, retryAfter, "error", nil)
		return
	}
	entries, err := s.deps.Store.ListIndexablePublishedPages(r.Context())
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to build sitemap.", true, nil)
		return
	}

	base := strings.TrimRight(s.effectiveBaseURL(r), "/")
	const maxSitemapURLs = 50000
	seen := make(map[string]bool, len(entries))
	urls := make([]sitemapURL, 0, len(entries))

	for _, entry := range entries {
		if len(urls) >= maxSitemapURLs {
			break
		}
		rootPg, perr := s.deps.Store.GetPageByID(r.Context(), entry.WorkspaceID, entry.PageID)
		if perr != nil || rootPg.DeletedAt != nil {
			continue
		}
		if !s.evalShareLinkDecision(r.Context(), entry.ShareLink, rootPg).Allowed {
			continue
		}
		rootLoc := fmt.Sprintf("%s/pub/%s/%s", base, url.PathEscape(entry.WorkspaceSlug), url.PathEscape(entry.ShareLink.Slug))
		if !seen[rootLoc] {
			seen[rootLoc] = true
			urls = append(urls, sitemapURL{
				Loc:     rootLoc,
				LastMod: entry.PageUpdatedAt.UTC().Format(time.RFC3339),
			})
		}
		if entry.ShareLink.IncludeSubpages && len(urls) < maxSitemapURLs {
			ws, werr := s.deps.Store.GetWorkspaceByID(r.Context(), entry.WorkspaceID)
			creatorMem, merr := s.deps.Store.GetWorkspaceMembership(r.Context(), entry.WorkspaceID, entry.ShareLink.CreatedBy)
			if werr == nil && merr == nil {
				if subtree, serr := s.buildPublishedSubtree(r.Context(), ws, entry.ShareLink, rootPg, &creatorMem); serr == nil {
					for _, sub := range subtree {
						if len(urls) >= maxSitemapURLs {
							break
						}
						if sub.ID == rootPg.ID {
							continue
						}
						subLoc := rootLoc + "/" + url.PathEscape(sub.ID)
						if !seen[subLoc] {
							seen[subLoc] = true
							urls = append(urls, sitemapURL{
								Loc:     subLoc,
								LastMod: sub.UpdatedAt.UTC().Format(time.RFC3339),
							})
						}
					}
				}
			}
		}
	}

	payload, err := xml.MarshalIndent(sitemapURLSet{
		Xmlns: "http://www.sitemaps.org/schemas/sitemap/0.9",
		URLs:  urls,
	}, "", "  ")
	if err != nil {
		writeProblem(w, r, http.StatusInternalServerError, "internal", "Internal Server Error", "Unable to encode sitemap.", true, nil)
		return
	}
	w.Header().Set("Content-Type", "application/xml; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write([]byte(xml.Header))
	_, _ = w.Write(payload)
}

// H23: GET /s/{token}
func (s *Server) handleShareLinkGet(w http.ResponseWriter, r *http.Request) {
	s.serveShareLink(w, r, false)
}

// H23: POST /s/{token} (password unlock and/or share-link comment; NEVER sets a session cookie)
func (s *Server) handleShareLinkPost(w http.ResponseWriter, r *http.Request) {
	s.serveShareLink(w, r, true)
}

func (s *Server) signShareCSRF(shareLinkID string, now time.Time) string {
	bucket := now.UTC().Unix() / 3600
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte(fmt.Sprintf("share-csrf:%s:%d", shareLinkID, bucket)))
	return fmt.Sprintf("%d.%s", bucket, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

func (s *Server) signShareUnlock(shareLinkID, passwordHash string, now time.Time) string {
	bucket := now.UTC().Unix() / 3600
	mac := hmac.New(sha256.New, s.secretKey)
	_, _ = mac.Write([]byte(fmt.Sprintf("share-unlock:%s:%s:%d", shareLinkID, passwordHash, bucket)))
	return fmt.Sprintf("%d.%s", bucket, base64.RawURLEncoding.EncodeToString(mac.Sum(nil)))
}

func (s *Server) verifyShareUnlock(tok, shareLinkID, passwordHash string, now time.Time) bool {
	parts := strings.SplitN(strings.TrimSpace(tok), ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	curBucket := now.UTC().Unix() / 3600
	for _, b := range []int64{curBucket, curBucket - 1} {
		if parts[0] != fmt.Sprintf("%d", b) {
			continue
		}
		mac := hmac.New(sha256.New, s.secretKey)
		_, _ = mac.Write([]byte(fmt.Sprintf("share-unlock:%s:%s:%d", shareLinkID, passwordHash, b)))
		want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if hmac.Equal([]byte(parts[1]), []byte(want)) {
			return true
		}
	}
	return false
}

func (s *Server) verifyShareCSRF(r *http.Request, shareLinkID string, now time.Time) bool {
	// Reject explicitly cross-site requests. Note: browsers send Origin: null on same-origin
	// POSTs from pages served with Referrer-Policy: no-referrer, so Origin: null falls through
	// to the mandatory HMAC csrf_token check bound to shareLinkID + hour bucket.
	if strings.EqualFold(strings.TrimSpace(r.Header.Get("Sec-Fetch-Site")), "cross-site") {
		return false
	}
	expectedOrigin := strings.ToLower(s.effectiveBaseURL(r))
	origin := strings.TrimSpace(r.Header.Get("Origin"))
	if origin != "" && !strings.EqualFold(origin, "null") {
		if strings.ToLower(strings.TrimRight(origin, "/")) != expectedOrigin {
			return false
		}
	} else if ref := strings.TrimSpace(r.Header.Get("Referer")); ref != "" {
		if u, err := url.Parse(ref); err == nil {
			refOrigin := strings.ToLower(u.Scheme + "://" + u.Host)
			if refOrigin != expectedOrigin {
				return false
			}
		} else {
			return false
		}
	}

	tok := strings.TrimSpace(r.FormValue("csrf_token"))
	if tok == "" {
		tok = strings.TrimSpace(r.Header.Get("X-CSRF-Token"))
	}
	parts := strings.SplitN(tok, ".", 2)
	if len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return false
	}
	curBucket := now.UTC().Unix() / 3600
	for _, b := range []int64{curBucket, curBucket - 1} {
		if parts[0] != fmt.Sprintf("%d", b) {
			continue
		}
		mac := hmac.New(sha256.New, s.secretKey)
		_, _ = mac.Write([]byte(fmt.Sprintf("share-csrf:%s:%d", shareLinkID, b)))
		want := base64.RawURLEncoding.EncodeToString(mac.Sum(nil))
		if hmac.Equal([]byte(parts[1]), []byte(want)) {
			return true
		}
	}
	return false
}

func (s *Server) serveShareLink(w http.ResponseWriter, r *http.Request, isPost bool) {
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Cache-Control", "private, no-store")
	w.Header().Set("X-Robots-Tag", "noindex, nofollow")

	token := strings.TrimSpace(r.PathValue("token"))
	if token == "" {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Share link not found.")
		return
	}

	sl, err := s.deps.Store.GetShareLinkByTokenHash(r.Context(), auth.HashToken(token))
	if errors.Is(err, store.ErrNotFound) {
		s.renderErrorPage(w, http.StatusNotFound, "Not Found", "Share link not found.")
		return
	}
	if err != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to load share link.")
		return
	}

	now := s.nowFn().UTC()
	if sl.RevokedAt != nil || (sl.ExpiresAt != nil && !now.Before(*sl.ExpiresAt)) || (sl.MaxUses != nil && sl.UseCount >= *sl.MaxUses) || sl.PageID == nil {
		s.renderErrorPage(w, http.StatusGone, "Link Expired", "This share link is no longer active.")
		return
	}

	pg, err := s.deps.Store.GetPageByID(r.Context(), sl.WorkspaceID, *sl.PageID)
	if err != nil || pg.DeletedAt != nil {
		s.renderErrorPage(w, http.StatusGone, "Link Unavailable", "The shared page is no longer available.")
		return
	}

	dec := s.evalShareLinkDecision(r.Context(), sl, pg)
	if !dec.Allowed {
		s.renderErrorPage(w, http.StatusGone, "Link Unavailable", "This share link is no longer authorized.")
		return
	}

	qView := strings.TrimSpace(r.URL.Query().Get("view"))
	baseShareURL := "/s/" + url.PathEscape(token)
	actionURL := baseShareURL
	if qView != "" {
		actionURL = baseShareURL + "?view=" + url.QueryEscape(qView)
	}
	shareCSRF := s.signShareCSRF(sl.ID, now)
	var notice, errMsg string

	if isPost {
		if !s.parseLimitedForm(w, r) {
			return
		}
		if !s.verifyShareCSRF(r, sl.ID, now) {
			s.renderErrorPage(w, http.StatusForbidden, "Forbidden", "Invalid or cross-origin form submission.")
			return
		}
	}

	var unlockTok string
	if sl.PasswordHash != nil && *sl.PasswordHash != "" {
		if !isPost {
			_ = s.deps.View.Render(w, http.StatusOK, "public_page", view.PublicPageData{
				Title:            fallbackTitle(pg.Title),
				Kind:             "share",
				PasswordRequired: true,
				ActionURL:        actionURL,
				CSRFToken:        shareCSRF,
			})
			return
		}
		if s.verifyShareUnlock(r.FormValue("unlock_token"), sl.ID, *sl.PasswordHash, now) {
			unlockTok = s.signShareUnlock(sl.ID, *sl.PasswordHash, now)
		} else {
			clientIP := s.clientIP(r)
			pwLockKey := "sharepw:" + sl.ID + ":" + clientIP
			pwRateKey := sl.ID + ":" + clientIP
			renderSharePW429 := func(retryAfter time.Duration, lockoutMsg bool) {
				secs := int((retryAfter + time.Second - 1) / time.Second)
				if secs < 1 {
					secs = 1
				}
				w.Header().Set("Retry-After", fmt.Sprintf("%d", secs))
				msg := fmt.Sprintf("Please wait %d seconds before trying again.", secs)
				if secs == 1 {
					msg = "Please wait 1 second before trying again."
				}
				if lockoutMsg {
					mins := (secs + 59) / 60
					if mins < 1 {
						mins = 1
					}
					if mins == 1 {
						msg = "Too many incorrect attempts. Try again in 1 minute."
					} else {
						msg = fmt.Sprintf("Too many incorrect attempts. Try again in %d minutes.", mins)
					}
				}
				_ = s.deps.View.Render(w, http.StatusTooManyRequests, "public_page", view.PublicPageData{
					Title:            fallbackTitle(pg.Title),
					Kind:             "share",
					PasswordRequired: true,
					ActionURL:        actionURL,
					CSRFToken:        shareCSRF,
					Error:            msg,
				})
			}

			if locked, lockRem := s.deps.Auth.Limiter().IsAccountLocked(pwLockKey); locked {
				renderSharePW429(lockRem, true)
				return
			}
			if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicySharePassword, pwRateKey); !allowed {
				renderSharePW429(retryAfter, false)
				return
			}
			if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicySharePasswordDaily, pwRateKey); !allowed {
				renderSharePW429(retryAfter, true)
				return
			}
			pw := r.FormValue("password")
			matched, _, verr := auth.VerifyPassword(r.Context(), pw, *sl.PasswordHash)
			if verr != nil || !matched {
				if locked, lockRem := s.deps.Auth.Limiter().RecordLoginFailure(pwLockKey); locked {
					renderSharePW429(lockRem, true)
					return
				}
				_ = s.deps.View.Render(w, http.StatusForbidden, "public_page", view.PublicPageData{
					Title:            fallbackTitle(pg.Title),
					Kind:             "share",
					PasswordRequired: true,
					ActionURL:        actionURL,
					CSRFToken:        shareCSRF,
					Error:            "Incorrect password.",
				})
				return
			}
			s.deps.Auth.Limiter().ResetAccountFailures(pwLockKey)
			unlockTok = s.signShareUnlock(sl.ID, *sl.PasswordHash, now)
		}
	}

	renderStatus := http.StatusOK
	allowComment := dec.Caps.Has(acl.CapComment)
	if isPost && strings.TrimSpace(r.FormValue("body")) != "" {
		if !allowComment {
			s.renderErrorPage(w, http.StatusForbidden, "Forbidden", "Commenting is disabled on this share link.")
			return
		}
		if allowed, retryAfter := s.deps.Auth.Limiter().Allow(auth.PolicyComment, "sharecomment:"+sl.ID+":"+s.clientIP(r)); !allowed {
			secs := int((retryAfter + time.Second - 1) / time.Second)
			if secs < 1 {
				secs = 1
			}
			w.Header().Set("Retry-After", fmt.Sprintf("%d", secs))
			renderStatus = http.StatusTooManyRequests
			if secs == 1 {
				errMsg = "Please wait 1 second before trying again."
			} else {
				errMsg = fmt.Sprintf("Please wait %d seconds before trying again.", secs)
			}
		} else {
			visitorUser, verr := s.deps.Store.EnsureShareVisitorUser(r.Context())
			if verr != nil {
				s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to post share comment.")
				return
			}
			if _, cerr := s.commentSvc.CreateThread(r.Context(), comment.CreateThreadInput{
				WorkspaceID: sl.WorkspaceID,
				PageID:      pg.ID,
				RawText:     r.FormValue("body"),
				AuthorID:    visitorUser.ID,
			}); cerr != nil {
				errMsg = cerr.Error()
			} else {
				notice = "Comment posted."
			}
		}
	}

	if renderStatus == http.StatusOK {
		if err := s.deps.Store.IncrementShareLinkUse(r.Context(), sl.ID, now); err != nil && errors.Is(err, store.ErrTokenExpired) {
			s.renderErrorPage(w, http.StatusGone, "Link Expired", "This share link has expired.")
			return
		}
	}

	tree, err := s.buildReadOnlyPublicBlockTree(r.Context(), sl, sl.WorkspaceID, pg.ID, sl.ID, qView, baseShareURL)
	if err != nil {
		s.renderErrorPage(w, http.StatusInternalServerError, "Internal Server Error", "Unable to render shared page.")
		return
	}

	var shareDB *view.DatabaseViewData
	if pg.Kind == "collection" {
		if coll, cerr := s.dbViewSvc.GetCollectionByPageID(r.Context(), sl.WorkspaceID, pg.ID); cerr == nil {
			if dbData, derr := s.buildPublicDatabaseViewData(r.Context(), sl, coll.ID, qView, baseShareURL); derr == nil {
				shareDB = &dbData
			}
		}
	}

	var commentsView []view.CommentItem
	if allowComment {
		if thRes, terr := s.commentSvc.ListThreads(r.Context(), sl.WorkspaceID, pg.ID, "", 20); terr == nil {
			for _, th := range thRes.Threads {
				for _, cm := range th.Comments {
					if cm.IsDeleted {
						continue
					}
					commentsView = append(commentsView, view.CommentItem{
						ID:             cm.ID,
						AuthorID:       cm.AuthorID,
						AuthorName:     "Share visitor",
						AuthorInitials: "S",
						AuthorColor:    "av-l",
						CreatedLabel:   formatRelativeTime(now, cm.CreatedAt),
						RichHTML:       block.RenderSpansHTML(cm.Spans),
						BodyText:       cm.BodyText,
					})
				}
			}
		}
	}

	if err := s.deps.View.Render(w, renderStatus, "public_page", view.PublicPageData{
		Title:            fallbackTitle(pg.Title),
		Icon:             ptrString(pg.Icon),
		Cover:            s.buildPageCoverView(pg.Cover, sl.WorkspaceID, pg.ID, sl.ID),
		Kind:             "share",
		AllowComment:     allowComment,
		ActionURL:        actionURL,
		CommentActionURL: actionURL,
		CSRFToken:        shareCSRF,
		UnlockToken:      unlockTok,
		Notice:           notice,
		Error:            errMsg,
		BlockTree:        tree,
		Database:         shareDB,
		Comments:         commentsView,
	}); err != nil {
		s.logger.Error("share link render error", "request_id", RequestIDFromContext(r.Context()), "error", err)
	}
}

func isOpaquePublishSlug(slug string) bool {
	if len(slug) != 12 {
		return false
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		if !((c >= '0' && c <= '9') || (c >= 'a' && c <= 'f')) {
			return false
		}
	}
	return true
}
