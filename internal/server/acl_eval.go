package server

import (
	"context"
	"errors"
	"net/http"

	"git.packden.us/crueber/metis/internal/acl"
	"git.packden.us/crueber/metis/internal/store"
)

func mapTeamspaceRoleToACL(role string) acl.Role {
	switch role {
	case "admin":
		return acl.RoleTeamspaceAdmin
	case "editor":
		return acl.RoleTeamspaceEditor
	case "commenter":
		return acl.RoleTeamspaceComment
	case "viewer":
		return acl.RoleTeamspaceViewer
	default:
		return acl.RoleNone
	}
}

func roleFromCaps(caps acl.CapabilitySet) acl.Role {
	switch {
	case caps.Has(acl.CapAdminister) || caps.Has(acl.CapShare):
		return acl.RolePageFull
	case caps.Has(acl.CapEditContent):
		return acl.RolePageEdit
	case caps.Has(acl.CapComment):
		return acl.RolePageComment
	case caps.Has(acl.CapView):
		return acl.RolePageView
	default:
		return acl.RoleNone
	}
}

func (s *Server) pageEffectiveDecision(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) acl.Decision {
	pageEpoch := pg.ACLEpoch
	if pg.DeletedAt != nil {
		pageEpoch ^= 0x777777
	}
	if pg.CollectionID != nil && *pg.CollectionID != "" && s.dbViewSvc != nil {
		if coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, *pg.CollectionID); err == nil {
			if hp, perr := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID); perr == nil {
				pageEpoch = pageEpoch*1000003 ^ hp.ACLEpoch
				if hp.DeletedAt != nil {
					pageEpoch ^= 0x555555
				}
			}
		}
	}
	key := acl.EpochKey(mem.UserID, pg.ID, ws.ACLEpoch, pageEpoch)
	if s.aclCache != nil {
		if cached, ok := s.aclCache.Get(key); ok {
			s.auditAdminOverrideIfNeeded(ctx, r, ws, mem, pg, cached)
			return cached
		}
	}

	in := s.buildPageEvalInput(ctx, ws, mem, pg)
	d := acl.Authorize(in, acl.CapView)
	if d.Caps == 0 {
		// Ensure decision reflects non-allowed cleanly even when CapView is absent.
		d.Allowed = false
	}

	if s.aclCache != nil {
		s.aclCache.Set(key, d)
	}
	s.auditAdminOverrideIfNeeded(ctx, r, ws, mem, pg, d)
	return d
}

func (s *Server) auditAdminOverrideIfNeeded(ctx context.Context, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page, d acl.Decision) {
	if !d.AdminOverride || r == nil {
		return
	}
	isCrossUserPrivate := pg.OwnerMemberID != nil && *pg.OwnerMemberID != mem.ID
	if !isCrossUserPrivate && !pg.Restricted {
		return
	}
	s.recordAudit(ctx, r, mem.UserID, "user", "acl_admin_override", "page", pg.ID, "allow", ws.ID, map[string]any{
		"source":     d.Source,
		"restricted": pg.Restricted,
		"private":    isCrossUserPrivate,
	})
}

type aclBatchContext struct {
	snap      *store.UserWorkspaceACLSnapshot
	pagesByID map[string]store.Page
}

type aclBatchCtxKey struct{}

func withACLBatchContext(ctx context.Context, snap *store.UserWorkspaceACLSnapshot, pagesByID map[string]store.Page) context.Context {
	if snap == nil && len(pagesByID) == 0 {
		return ctx
	}
	return context.WithValue(ctx, aclBatchCtxKey{}, &aclBatchContext{
		snap:      snap,
		pagesByID: pagesByID,
	})
}

func aclBatchFromContext(ctx context.Context) *aclBatchContext {
	if ctx == nil {
		return nil
	}
	b, _ := ctx.Value(aclBatchCtxKey{}).(*aclBatchContext)
	return b
}

func (s *Server) buildPageEvalInput(ctx context.Context, ws store.Workspace, mem store.Membership, pg store.Page) acl.EvalInput {
	in := acl.EvalInput{
		PrincipalKind:      acl.PrincipalUser,
		WorkspaceSuspended: ws.DeletedAt != nil,
		PageTrashed:        pg.DeletedAt != nil,
		IsWorkspaceMember:  mem.ID != "" && mem.UserID != "",
		WorkspaceRole:      acl.Role(mem.Role),
		SharedWorkspace:    ws.Kind == "shared",
		EditProtected:      pg.EditProtected,
		ProtectManagers:    pg.ProtectManagers,
		GuestAccessEnabled: false,
	}
	if mem.Role == "guest" && ws.Kind != "shared" {
		in.PrincipalKind = acl.PrincipalGuest
	}

	batch := aclBatchFromContext(ctx)
	var snap *store.UserWorkspaceACLSnapshot
	if batch != nil && batch.snap != nil && batch.snap.WorkspaceID == ws.ID && batch.snap.UserID == mem.UserID {
		snap = batch.snap
	}

	if snap != nil {
		in.UserDisabled = snap.UserDisabled
		in.IsInstanceAdmin = snap.UserIsInstanceAdmin
	} else if u, err := s.deps.Store.GetUserByID(ctx, mem.UserID); err == nil {
		if u.DeactivatedAt != nil {
			in.UserDisabled = true
		}
		if u.OIDCIssuer != nil && u.OIDCTier == "metis_admin" && u.IsInstanceAdmin {
			in.IsInstanceAdmin = true
		}
	}

	// Layer 1: Direct page grant (page_acl)
	if snap != nil {
		if role, ok := snap.PageGrants[pg.ID]; ok {
			in.HasPageGrant = true
			in.PageGrantRole = acl.Role(role)
		}
	} else if grant, err := s.deps.Store.GetUserPageACL(ctx, ws.ID, pg.ID, mem.UserID); err == nil {
		in.HasPageGrant = true
		in.PageGrantRole = acl.Role(grant.Role)
	}

	// Layer 2: Collection host page ACL (for row pages)
	var hostPage *store.Page
	if pg.CollectionID != nil && *pg.CollectionID != "" {
		if coll, err := s.dbViewSvc.GetCollection(ctx, ws.ID, *pg.CollectionID); err == nil {
			if snap != nil {
				if role, ok := snap.PageGrants[coll.PageID]; ok {
					in.HasCollectionGrant = true
					in.CollectionGrantRole = acl.Role(role)
				}
			} else if cGrant, gerr := s.deps.Store.GetUserPageACL(ctx, ws.ID, coll.PageID, mem.UserID); gerr == nil {
				in.HasCollectionGrant = true
				in.CollectionGrantRole = acl.Role(cGrant.Role)
			}
			if batch != nil && batch.pagesByID != nil {
				if hp, ok := batch.pagesByID[coll.PageID]; ok {
					hostPage = &hp
					if hp.DeletedAt != nil {
						in.PageTrashed = true
					}
				}
			}
			if hostPage == nil {
				if hp, perr := s.deps.Store.GetPageByID(ctx, ws.ID, coll.PageID); perr == nil {
					hostPage = &hp
					if hp.DeletedAt != nil {
						in.PageTrashed = true
					}
				}
			}
		}
	}

	// Layer 3: Teamspace membership or teamspace open default
	tsID := ""
	if pg.TeamspaceID != nil && *pg.TeamspaceID != "" {
		tsID = *pg.TeamspaceID
	} else if hostPage != nil && hostPage.TeamspaceID != nil && *hostPage.TeamspaceID != "" {
		tsID = *hostPage.TeamspaceID
	}
	if tsID != "" {
		if snap != nil {
			if role, ok := snap.TeamspaceRoles[tsID]; ok {
				in.HasTeamspaceRole = true
				in.TeamspaceRole = mapTeamspaceRoleToACL(role)
			} else if ts, ok := snap.TeamspacesByID[tsID]; ok {
				if ts.DefaultRole != "" {
					in.HasTeamspaceRole = true
					in.TeamspaceRole = mapTeamspaceRoleToACL(ts.DefaultRole)
				} else {
					in.IsOpenTeamspace = true
				}
			}
		} else {
			if tsMembers, err := s.deps.Store.ListTeamspaceMembers(ctx, ws.ID, tsID); err == nil {
				for _, tm := range tsMembers {
					if tm.UserID == mem.UserID {
						in.HasTeamspaceRole = true
						in.TeamspaceRole = mapTeamspaceRoleToACL(tm.Role)
						break
					}
				}
			}
			if !in.HasTeamspaceRole {
				if teamspaces, err := s.deps.Store.ListTeamspaces(ctx, ws.ID, true); err == nil {
					for _, ts := range teamspaces {
						if ts.ID == tsID {
							if ts.DefaultRole != "" {
								in.HasTeamspaceRole = true
								in.TeamspaceRole = mapTeamspaceRoleToACL(ts.DefaultRole)
							} else {
								in.IsOpenTeamspace = true
							}
							break
						}
					}
				}
			}
		}
	}

	// Layer 4: Own private page (inherit host page owner for private collection rows)
	if (pg.OwnerMemberID != nil && *pg.OwnerMemberID != "" && *pg.OwnerMemberID == mem.ID) ||
		(hostPage != nil && hostPage.OwnerMemberID != nil && *hostPage.OwnerMemberID != "" && *hostPage.OwnerMemberID == mem.ID) {
		in.IsOwnPrivatePage = true
	}

	// Layer 5: General role on page (inherit host general role for rows if unset on row)
	if pg.GeneralRole != nil && *pg.GeneralRole != "" {
		in.HasGeneralRole = true
		in.GeneralRole = acl.Role(*pg.GeneralRole)
	} else if hostPage != nil && hostPage.GeneralRole != nil && *hostPage.GeneralRole != "" {
		in.HasGeneralRole = true
		in.GeneralRole = acl.Role(*hostPage.GeneralRole)
	}

	// R9: Page, collection host, or ancestor restriction
	in.PageRestricted, in.HasRestrictedGrant, in.RestrictedGrantRole = s.resolvePageRestriction(ctx, ws, mem, pg, hostPage)

	_ = errors.Is // keep import if unused
	return in
}

func (s *Server) resolvePageRestriction(ctx context.Context, ws store.Workspace, mem store.Membership, pg store.Page, hostPage *store.Page) (restricted bool, hasGrant bool, grantRole acl.Role) {
	batch := aclBatchFromContext(ctx)
	var snap *store.UserWorkspaceACLSnapshot
	if batch != nil && batch.snap != nil && batch.snap.WorkspaceID == ws.ID && batch.snap.UserID == mem.UserID {
		snap = batch.snap
	}

	visited := make(map[string]bool)
	var restrictedChain []store.Page

	walkChain := func(start store.Page) {
		cur := start
		for i := 0; i < 12; i++ {
			if visited[cur.ID] {
				break
			}
			visited[cur.ID] = true
			if cur.Restricted {
				restrictedChain = append(restrictedChain, cur)
			}
			if cur.ParentPageID == nil || *cur.ParentPageID == "" {
				break
			}
			if batch != nil && batch.pagesByID != nil {
				if parent, ok := batch.pagesByID[*cur.ParentPageID]; ok {
					cur = parent
					continue
				}
			}
			parent, err := s.deps.Store.GetPageByID(ctx, ws.ID, *cur.ParentPageID)
			if err != nil {
				break
			}
			cur = parent
		}
	}
	walkChain(pg)
	if hostPage != nil {
		walkChain(*hostPage)
	}

	if len(restrictedChain) == 0 {
		return false, false, ""
	}

	var narrowestCaps acl.CapabilitySet
	for idx, rp := range restrictedChain {
		var rRole acl.Role
		found := false
		if snap != nil {
			if role, ok := snap.PageGrants[rp.ID]; ok {
				rRole = acl.Role(role)
				found = true
			} else if rp.OwnerMemberID != nil && *rp.OwnerMemberID == mem.ID {
				rRole = acl.RolePageFull
				found = true
			}
		} else if grant, err := s.deps.Store.GetUserPageACL(ctx, ws.ID, rp.ID, mem.UserID); err == nil {
			rRole = acl.Role(grant.Role)
			found = true
		} else if rp.OwnerMemberID != nil && *rp.OwnerMemberID == mem.ID {
			rRole = acl.RolePageFull
			found = true
		}
		if !found {
			return true, false, acl.RoleNone
		}
		caps := acl.ExpandRole(rRole)
		if idx == 0 {
			narrowestCaps = caps
		} else {
			narrowestCaps = narrowestCaps.Intersect(caps)
		}
	}
	return true, true, roleFromCaps(narrowestCaps)
}

func (s *Server) evaluatePageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page, action acl.Capability) acl.Decision {
	d := s.pageEffectiveDecision(ctx, w, r, ws, mem, pg)
	if pg.ArchivedAt != nil {
		d.Caps = d.Caps.Intersect(acl.CapabilitySet(acl.CapView))
	}
	return acl.Decision{
		Allowed:       d.Caps.Has(action),
		Source:        d.Source,
		Reason:        d.Reason,
		Caps:          d.Caps,
		AdminOverride: d.AdminOverride,
	}
}

func (s *Server) canViewPageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) bool {
	return s.evaluatePageACL(ctx, w, r, ws, mem, pg, acl.CapView).Allowed
}

func (s *Server) canEditPageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) bool {
	if pg.ArchivedAt != nil || pg.DeletedAt != nil {
		return false
	}
	return s.evaluatePageACL(ctx, w, r, ws, mem, pg, acl.CapEditContent).Allowed
}

func (s *Server) canCommentPageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) bool {
	if pg.ArchivedAt != nil || pg.DeletedAt != nil {
		return false
	}
	return s.evaluatePageACL(ctx, w, r, ws, mem, pg, acl.CapComment).Allowed
}

func (s *Server) canDeletePageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) bool {
	if pg.DeletedAt != nil {
		return false
	}
	return s.evaluatePageACL(ctx, w, r, ws, mem, pg, acl.CapDelete).Allowed
}

func (s *Server) canSharePageACL(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, pg store.Page) bool {
	if pg.DeletedAt != nil {
		return false
	}
	return s.evaluatePageACL(ctx, w, r, ws, mem, pg, acl.CapShare).Allowed
}

func (s *Server) canCreatePageInContainer(ctx context.Context, w http.ResponseWriter, r *http.Request, ws store.Workspace, mem store.Membership, teamspaceID, parentPageID *string) bool {
	if isWorkspaceAdmin(mem.Role) {
		return true
	}
	if mem.Role == "guest" {
		return false
	}
	if parentPageID != nil && *parentPageID != "" {
		parent, err := s.deps.Store.GetPageByID(ctx, ws.ID, *parentPageID)
		if err != nil {
			return false
		}
		return s.evaluatePageACL(ctx, w, r, ws, mem, parent, acl.CapCreate).Allowed
	}
	if teamspaceID != nil && *teamspaceID != "" {
		if tsMembers, err := s.deps.Store.ListTeamspaceMembers(ctx, ws.ID, *teamspaceID); err == nil {
			for _, tm := range tsMembers {
				if tm.UserID == mem.UserID {
					return acl.ExpandRole(mapTeamspaceRoleToACL(tm.Role)).Has(acl.CapCreate)
				}
			}
		}
		if teamspaces, err := s.deps.Store.ListTeamspaces(ctx, ws.ID, false); err == nil {
			for _, ts := range teamspaces {
				if ts.ID == *teamspaceID {
					return acl.ExpandRole(mapTeamspaceRoleToACL(ts.DefaultRole)).Has(acl.CapCreate)
				}
			}
		}
		return false
	}
	// Personal private page
	return mem.Role == "member"
}
