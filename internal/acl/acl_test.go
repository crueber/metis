package acl

import (
	"sync"
	"testing"
	"time"
)

func TestWorkedExamplesAndRules(t *testing.T) {
	// 1. Hard deny (R1): disabled user, suspended workspace, trashed page, invalid/inactive share link
	if d := Authorize(EvalInput{UserDisabled: true, IsWorkspaceMember: true, WorkspaceRole: RoleOwner}, CapView); d.Allowed || d.Source != "hard_deny" || d.Reason != "user_disabled" {
		t.Fatalf("expected user_disabled hard deny, got %+v", d)
	}
	if d := Authorize(EvalInput{WorkspaceSuspended: true, IsWorkspaceMember: true, WorkspaceRole: RoleOwner}, CapView); d.Allowed || d.Source != "hard_deny" || d.Reason != "workspace_suspended" {
		t.Fatalf("expected workspace_suspended hard deny, got %+v", d)
	}
	if d := Authorize(EvalInput{PageTrashed: true, IsWorkspaceMember: true, WorkspaceRole: RoleOwner}, CapView); d.Allowed || d.Source != "hard_deny" || d.Reason != "page_trashed" {
		t.Fatalf("expected page_trashed hard deny, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalShareLink, ShareLinkInvalid: true}, CapView); d.Allowed || d.Source != "hard_deny" || d.Reason != "share_link_invalid" {
		t.Fatalf("expected share_link_invalid hard deny, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalShareLink, ShareLinkTargetMatches: false}, CapView); d.Allowed || d.Source != "link" || d.Reason != "outside_link_subtree" {
		t.Fatalf("expected outside_link_subtree deny, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalShareLink, ShareLinkTargetMatches: true, ShareLinkCreatorActive: false}, CapView); d.Allowed || d.Source != "hard_deny" || d.Reason != "share_link_creator_inactive" {
		t.Fatalf("expected share_link_creator_inactive deny, got %+v", d)
	}

	// 2. Workspace page + page entry comment -> comment only (R2, R4)
	d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleMember,
		IsWorkspacePage:   true,
		HasPageGrant:      true,
		PageGrantRole:     RolePageComment,
	}, CapEditContent)
	if d.Allowed || d.Source != "direct" || !d.Caps.Has(CapComment) || d.Caps.Has(CapEditContent) {
		t.Fatalf("expected page comment override to block edit_content, got %+v", d)
	}

	// 3. Page entry none on workspace page -> denied (R4)
	d = Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleMember,
		IsWorkspacePage:   true,
		HasPageGrant:      true,
		PageGrantRole:     RoleNone,
	}, CapView)
	if d.Allowed || d.Source != "direct" || d.Reason != "denied" {
		t.Fatalf("expected page none grant to deny, got %+v", d)
	}

	// 4. Share link attenuation (R10): comment link whose creator was demoted to view -> view only
	d = Authorize(EvalInput{
		PrincipalKind:          PrincipalShareLink,
		ShareLinkTargetMatches: true,
		ShareLinkRole:          RoleShareLinkComment,
		ShareLinkCreatorActive: true,
		ShareLinkCreatorRole:   RolePageView,
	}, CapComment)
	if d.Allowed || d.Source != "link" || !d.Caps.Has(CapView) {
		t.Fatalf("expected attenuated link to deny comment and keep view, got %+v", d)
	}
	// Share link attenuated to none (creator lost role)
	d = Authorize(EvalInput{
		PrincipalKind:          PrincipalShareLink,
		ShareLinkTargetMatches: true,
		ShareLinkRole:          RoleShareLinkView,
		ShareLinkCreatorActive: true,
		ShareLinkCreatorRole:   RoleNone,
	}, CapView)
	if d.Allowed || d.Reason != "link_attenuated_to_none" {
		t.Fatalf("expected link_attenuated_to_none, got %+v", d)
	}
	// Share link on restricted page without restricted grant
	d = Authorize(EvalInput{
		PrincipalKind:          PrincipalShareLink,
		ShareLinkTargetMatches: true,
		ShareLinkRole:          RoleShareLinkView,
		ShareLinkCreatorActive: true,
		ShareLinkCreatorRole:   RolePageFull,
		PageRestricted:         true,
		HasRestrictedGrant:     false,
	}, CapView)
	if d.Allowed || d.Reason != "link_attenuated_to_none" {
		t.Fatalf("expected restricted share link without grant to deny, got %+v", d)
	}

	// 5. Guest branch: flag off vs flag on
	if d := Authorize(EvalInput{PrincipalKind: PrincipalGuest, GuestAccessEnabled: false, HasPageGrant: true, PageGrantRole: RoleGuestComment}, CapView); d.Allowed || d.Reason != "guest_access_disabled" {
		t.Fatalf("expected guest_access_disabled, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalGuest, GuestAccessEnabled: true}, CapView); d.Allowed || d.Reason != "guest_no_grant" {
		t.Fatalf("expected guest_no_grant, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalGuest, GuestAccessEnabled: true, HasCollectionGrant: true, CollectionGrantRole: RoleGuestView}, CapView); !d.Allowed || d.Source != "collection" {
		t.Fatalf("expected guest collection view allowed, got %+v", d)
	}
	if d := Authorize(EvalInput{PrincipalKind: PrincipalGuest, GuestAccessEnabled: true, HasPageGrant: true, PageGrantRole: RoleGuestComment, PageRestricted: true, HasRestrictedGrant: false}, CapView); d.Allowed || d.Reason != "guest_denied" {
		t.Fatalf("expected guest restricted deny, got %+v", d)
	}

	// 6. Workspace admin override (R7)
	d = Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleAdmin,
		HasPageGrant:      true,
		PageGrantRole:     RoleNone,
	}, CapView)
	if !d.Allowed || d.Source != "admin_override" || !d.AdminOverride {
		t.Fatalf("expected admin_override allow, got %+v", d)
	}

	// 7. Non-member, no-grant, general_access, collection, own private page, commentOnly, restricted
	if d := Authorize(EvalInput{IsWorkspaceMember: false}, CapView); d.Allowed || d.Reason != "not_member" {
		t.Fatalf("expected not_member, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember}, CapView); d.Allowed || d.Reason != "no_grant" {
		t.Fatalf("expected no_grant, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, HasGeneralRole: true, GeneralRole: RolePageView}, CapView); !d.Allowed || d.Source != "general_access" {
		t.Fatalf("expected general_access allow, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, HasCollectionGrant: true, CollectionGrantRole: RolePageEdit}, CapEditContent); !d.Allowed || d.Source != "collection" {
		t.Fatalf("expected collection allow, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, IsOwnPrivatePage: true}, CapShare); !d.Allowed || d.Source != "workspace" {
		t.Fatalf("expected own private page share allow, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, IsOwnPrivatePage: true, CommentOnly: true}, CapEditContent); d.Allowed || d.Reason != "missing_capability" {
		t.Fatalf("expected CommentOnly to strip edit_content, got %+v", d)
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, IsWorkspacePage: true, PageRestricted: true, HasRestrictedGrant: true, RestrictedGrantRole: RolePageView}, CapComment); d.Allowed {
		t.Fatalf("expected restricted ancestor view grant to strip comment, got %+v", d)
	}
	// SEC-01 / BE-06: Page Edit must NOT include CapDelete; Page Full must include CapDelete.
	if ExpandRole(RolePageEdit).Has(CapDelete) {
		t.Fatalf("RolePageEdit must not include CapDelete")
	}
	if !ExpandRole(RolePageFull).Has(CapDelete) {
		t.Fatalf("RolePageFull must include CapDelete")
	}
	if d := Authorize(EvalInput{IsWorkspaceMember: true, WorkspaceRole: RoleMember, HasPageGrant: true, PageGrantRole: RolePageEdit}, CapDelete); d.Allowed {
		t.Fatalf("page edit grantee must be denied CapDelete")
	}
}

func TestCanGrantAndOwnershipTransfer(t *testing.T) {
	owner := GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleOwner, EffectivePageCaps: AllCapabilities, GuestAccessEnabled: true}
	admin := GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleAdmin, EffectivePageCaps: AllCapabilities}
	pageFull := GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleMember, EffectivePageCaps: ExpandRole(RolePageFull)}
	pageEdit := GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleMember, EffectivePageCaps: ExpandRole(RolePageEdit)}

	// Disabled / non-member / owner grant blocked
	if ok, _ := CanGrant(GrantorInfo{UserDisabled: true, IsWorkspaceMember: true, WorkspaceRole: RoleOwner}, ScopePage, RolePageView); ok {
		t.Fatal("disabled grantor must fail")
	}
	if ok, _ := CanGrant(owner, ScopeWorkspace, RoleOwner); ok {
		t.Fatal("cannot grant RoleOwner via CanGrant")
	}
	if !CanTransferOwnership(owner) || CanTransferOwnership(admin) {
		t.Fatal("only owner may transfer ownership")
	}

	// Guest grant blocked when flag off, allowed when flag on
	if ok, _ := CanGrant(admin, ScopePage, RoleGuestComment); ok {
		t.Fatal("guest grant must fail when GuestAccessEnabled=false")
	}
	if ok, _ := CanGrant(owner, ScopePage, RoleGuestComment); !ok {
		t.Fatal("owner should grant guest when GuestAccessEnabled=true")
	}

	// Workspace scope
	if ok, _ := CanGrant(pageFull, ScopeWorkspace, RoleMember); ok {
		t.Fatal("non-workspace-admin must not grant workspace role")
	}
	if ok, _ := CanGrant(admin, ScopeWorkspace, RolePageEdit); ok {
		t.Fatal("page role invalid in workspace scope")
	}
	if ok, _ := CanGrant(admin, ScopeWorkspace, RoleMember); !ok {
		t.Fatal("workspace admin should grant workspace member")
	}

	// Page scope
	if ok, _ := CanGrant(pageEdit, ScopePage, RolePageView); ok {
		t.Fatal("page edit MUST NOT be able to share")
	}
	if ok, _ := CanGrant(pageFull, ScopePage, RoleAdmin); ok {
		t.Fatal("workspace role invalid in page scope")
	}
	if ok, _ := CanGrant(pageFull, ScopePage, RolePageEdit); !ok {
		t.Fatal("page full should grant page edit")
	}
	// Escalation check: synthetic grantor holding CapShare without CapDelete cannot grant RolePageFull
	shareOnly := GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleMember, EffectivePageCaps: CapabilitySet(CapView | CapShare)}
	if ok, reason := CanGrant(shareOnly, ScopePage, RolePageFull); ok || reason != "escalation_exceeds_grantor" {
		t.Fatalf("expected escalation_exceeds_grantor, got ok=%v reason=%s", ok, reason)
	}

	// Invalid scope & unknown role & empty CapabilitySet.Has & ExpandRole owner/admin
	if ExpandRole(RoleOwner) != AllCapabilities || ExpandRole(RoleAdmin) != AllCapabilities {
		t.Fatal("owner/admin should expand to AllCapabilities")
	}
	if ok, _ := CanGrant(owner, RoleScope(99), RolePageView); ok {
		t.Fatal("invalid scope should fail")
	}
	if ExpandRole(Role("unknown")) != 0 {
		t.Fatal("unknown role should expand to 0")
	}
	if AllCapabilities.Has(0) {
		t.Fatal("Has(0) should be false")
	}
}

func TestCacheLRUExpiryEpochAndConcurrency(t *testing.T) {
	now := time.Date(2026, 11, 27, 12, 0, 0, 0, time.UTC)
	c := NewCache(2, 60*time.Second, func() time.Time { return now })
	def := NewCache(0, 0, nil)
	if def.Len() != 0 {
		t.Fatalf("expected empty default cache")
	}

	k1 := EpochKey("u1", "p1", 1, 2)
	k2 := EpochKey("u2", "p1", 3, 2)
	k3 := EpochKey("u3", "p1", 3, 2)
	if k1.Epoch != 2 || k2.Epoch != 3 {
		t.Fatalf("unexpected EpochKey max: k1=%+v k2=%+v", k1, k2)
	}

	dAllow := Decision{Allowed: true, Source: "direct", Caps: AllCapabilities}
	c.Set(k1, dAllow)
	c.Set(k2, dAllow)
	if c.Len() != 2 {
		t.Fatalf("expected len 2, got %d", c.Len())
	}

	// Promote k1 via Get, then insert k3 -> k2 evicted (LRU)
	if got, ok := c.Get(k1); !ok || !got.Allowed {
		t.Fatalf("expected cache hit for k1")
	}
	c.Set(k3, dAllow)
	if _, ok := c.Get(k2); ok {
		t.Fatalf("expected k2 to be evicted as LRU")
	}
	if _, ok := c.Get(k1); !ok {
		t.Fatalf("expected k1 to remain in cache")
	}

	// Update existing k1 resets TTL and updates value
	c.Set(k1, Decision{Allowed: false, Source: "direct"})
	if got, ok := c.Get(k1); !ok || got.Allowed {
		t.Fatalf("expected updated k1 entry, got ok=%v %+v", ok, got)
	}

	// Epoch bump immediately misses
	if _, ok := c.Get(EpochKey("u1", "p1", 3, 2)); ok {
		t.Fatalf("epoch bump must make stale entry unreachable")
	}

	// 60s TTL expiration
	now = now.Add(60 * time.Second)
	if _, ok := c.Get(k1); ok {
		t.Fatalf("expected TTL expiry at 60s")
	}

	// Clear removes all cached entries immediately.
	c.Set(k1, dAllow)
	c.Clear()
	if c.Len() != 0 {
		t.Fatalf("expected len 0 after Clear, got %d", c.Len())
	}

	// Concurrent stress under -race
	var wg sync.WaitGroup
	for g := 0; g < 8; g++ {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := 0; i < 100; i++ {
				key := EpochKey("u", "p", id, i%5)
				def.Set(key, dAllow)
				def.Get(key)
			}
		}(g)
	}
	wg.Wait()
}

func TestSharedWorkspaceOIDCTiersAndPageProtection(t *testing.T) {
	// NormalizeWorkspaceRole + ExpandRole RoleGuest
	cases := []struct {
		raw  string
		role Role
		ok   bool
	}{
		{"owner", RoleOwner, true},
		{" Manager ", RoleManager, true},
		{"admin", RoleManager, true},
		{"user", RoleUser, true},
		{"member", RoleUser, true},
		{"guest", RoleGuest, true},
		{"invalid", RoleNone, false},
	}
	for _, tc := range cases {
		got, ok := NormalizeWorkspaceRole(tc.raw)
		if got != tc.role || ok != tc.ok {
			t.Fatalf("NormalizeWorkspaceRole(%q) = (%q, %v), want (%q, %v)", tc.raw, got, ok, tc.role, tc.ok)
		}
	}
	if ExpandRole(RoleGuest) != CapabilitySet(CapView) {
		t.Fatalf("expected RoleGuest to expand to CapView, got %v", ExpandRole(RoleGuest))
	}

	// Instance admin override even without workspace membership
	if d := Authorize(EvalInput{IsInstanceAdmin: true}, CapAdminister); !d.Allowed || d.Source != "instance_admin_override" {
		t.Fatalf("expected instance_admin_override, got %+v", d)
	}

	// Owner can never be edit-protected even when ProtectManagers is true
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleOwner,
		SharedWorkspace:   true,
		EditProtected:     true,
		ProtectManagers:   true,
	}, CapEditContent); !d.Allowed || d.Source != "admin_override" {
		t.Fatalf("expected Owner always editable, got %+v", d)
	}

	// Manager edits protected page by default, restricted when ProtectManagers is true
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleManager,
		SharedWorkspace:   true,
		EditProtected:     true,
		ProtectManagers:   false,
	}, CapEditContent); !d.Allowed || d.Source != "admin_override" {
		t.Fatalf("expected Manager editable when ProtectManagers=false, got %+v", d)
	}
	dMgrProt := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleManager,
		SharedWorkspace:   true,
		EditProtected:     true,
		ProtectManagers:   true,
	}, CapEditContent)
	if dMgrProt.Allowed || dMgrProt.Source != "edit_protected_manager" || !dMgrProt.Caps.Has(CapView) || !dMgrProt.Caps.Has(CapAdminister) {
		t.Fatalf("expected edit_protected_manager to keep admin/view and deny edit, got %+v", dMgrProt)
	}

	// Workspace guest is strictly view-only, and respects restricted page denial
	dGuest := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleGuest,
		SharedWorkspace:   true,
	}, CapComment)
	if dGuest.Allowed || dGuest.Source != "workspace_guest" || !dGuest.Caps.Has(CapView) {
		t.Fatalf("expected workspace guest view-only, got %+v", dGuest)
	}
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleGuest,
		PageRestricted:    true,
	}, CapView); d.Allowed || d.Source != "workspace_guest" || d.Reason != "denied" {
		t.Fatalf("expected restricted guest without grant denied, got %+v", d)
	}

	// Shared workspace User baseline on workspace page vs denied private page, plus EditProtected.
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
	}, CapView); d.Allowed || d.Reason != "no_grant" {
		t.Fatalf("expected another member's private page in shared workspace to be denied with no_grant, got %+v", d)
	}
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
	}, CapEditContent); !d.Allowed || d.Source != "shared_workspace" || d.Caps.Has(CapAdminister) {
		t.Fatalf("expected shared_workspace User edit without administer, got %+v", d)
	}
	if d := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
	}, CapCreate); !d.Allowed || d.Source != "shared_workspace" {
		t.Fatalf("expected workspace-page shared User edit, got %+v", d)
	}
	dProtectedUser := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		EditProtected:     true,
	}, CapEditContent)
	if dProtectedUser.Allowed || !dProtectedUser.Caps.Has(CapComment) || dProtectedUser.Caps.Has(CapDelete) {
		t.Fatalf("expected EditProtected to block User edits/creates/deletes, got %+v", dProtectedUser)
	}

	// Governance helpers
	if !CanCreateSharedWorkspace("metis_admin", false) || !CanCreateSharedWorkspace("metis_user", false) || CanCreateSharedWorkspace("metis_guest", false) {
		t.Fatal("unexpected CanCreateSharedWorkspace results")
	}
	if !CanCreateSharedWorkspace("metis_guest", true) {
		t.Fatal("instance admin override should allow shared workspace creation")
	}
	if ok, reason := CanBootMember(RoleOwner, RoleOwner); ok || reason != "cannot_boot_owner" {
		t.Fatalf("owner must never be booted, got ok=%v reason=%s", ok, reason)
	}
	if ok, reason := CanBootMember(RoleUser, RoleGuest); ok || reason != "manager_required" {
		t.Fatalf("user must not boot members, got ok=%v reason=%s", ok, reason)
	}
	if ok, reason := CanBootMember(RoleManager, RoleManager); !ok || reason != "allowed" {
		t.Fatalf("manager must be able to boot manager, got ok=%v reason=%s", ok, reason)
	}
	if !CanTogglePageProtection(RoleManager) || CanTogglePageProtection(RoleUser) {
		t.Fatal("only owner/manager may toggle page protection")
	}
	if !CanToggleProtectManagers(RoleOwner) || CanToggleProtectManagers(RoleManager) {
		t.Fatal("only owner may toggle ProtectManagers")
	}
	if ok, _ := CanGrant(GrantorInfo{IsWorkspaceMember: true, WorkspaceRole: RoleManager}, ScopeWorkspace, RoleGuest); !ok {
		t.Fatal("manager should grant workspace RoleGuest")
	}

	// OIDC metis_guest attenuation: even if membership role is member/admin/owner,
	// metis_guest (without IsInstanceAdmin) is strictly clamped to view-only.
	for _, r := range []Role{RoleOwner, RoleManager, RoleUser} {
		dAtten := Authorize(EvalInput{
			OIDCTier:          "metis_guest",
			IsWorkspaceMember: true,
			WorkspaceRole:     r,
			SharedWorkspace:   true,
			IsWorkspacePage:   true,
			HasPageGrant:      true,
			PageGrantRole:     RolePageFull,
		}, CapEditContent)
		if dAtten.Allowed || dAtten.Source != "workspace_guest" || dAtten.Caps != CapabilitySet(CapView) {
			t.Fatalf("metis_guest with workspace role %q must be attenuated to view-only, got %+v", r, dAtten)
		}
		if dView := Authorize(EvalInput{
			OIDCTier:          "metis_guest",
			IsWorkspaceMember: true,
			WorkspaceRole:     r,
			SharedWorkspace:   true,
		}, CapView); !dView.Allowed || dView.Source != "workspace_guest" {
			t.Fatalf("metis_guest with workspace role %q should retain CapView, got %+v", r, dView)
		}
	}
}

func TestB2GeneralRolePrecedenceOverWorkspacePage(t *testing.T) {
	// Explicit general_role ("view", "comment", "edit") governs RoleUser above IsWorkspacePage.
	dView := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageView,
	}, CapView)
	if !dView.Allowed || dView.Source != "general_access" || dView.Caps != CapabilitySet(CapView) {
		t.Fatalf("expected general_access view-only, got %+v", dView)
	}
	if dComment := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageView,
	}, CapComment); dComment.Allowed {
		t.Fatalf("general_role=view must deny CapComment on workspace page, got %+v", dComment)
	}

	dComm := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageComment,
	}, CapComment)
	if !dComm.Allowed || dComm.Source != "general_access" || dComm.Caps.Has(CapEditContent) {
		t.Fatalf("expected general_access comment without edit, got %+v", dComm)
	}

	dEdit := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageEdit,
	}, CapEditContent)
	if !dEdit.Allowed || dEdit.Source != "general_access" || dEdit.Caps.Has(CapDelete) || dEdit.Caps.Has(CapShare) {
		t.Fatalf("expected general_access edit without delete/share, got %+v", dEdit)
	}

	// Direct page_acl grant still beats general_role (Layer 1 > Layer 3b).
	dDirect := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageView,
		HasPageGrant:      true,
		PageGrantRole:     RolePageEdit,
	}, CapEditContent)
	if !dDirect.Allowed || dDirect.Source != "direct" {
		t.Fatalf("direct grant must override general_role, got %+v", dDirect)
	}

	// Own private page keeps full page caps even if general_role is set to view.
	dOwnPriv := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsOwnPrivatePage:  true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageView,
	}, CapShare)
	if !dOwnPriv.Allowed || dOwnPriv.Source != "workspace" {
		t.Fatalf("own private page must retain CapShare above general_role, got %+v", dOwnPriv)
	}

	// Guardrails: R6 guest ceiling, R7 manager override, R9 restriction, EditProtected.
	if dGuest := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleGuest,
		OIDCTier:          "metis_guest",
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageEdit,
	}, CapComment); dGuest.Allowed || dGuest.Source != "workspace_guest" || dGuest.Caps != CapabilitySet(CapView) {
		t.Fatalf("R6 guest must not be escalated by general_role=edit, got %+v", dGuest)
	}
	if dMgr := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleManager,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageView,
	}, CapDelete); !dMgr.Allowed || dMgr.Source != "admin_override" {
		t.Fatalf("R7 manager must override general_role=view, got %+v", dMgr)
	}
	if dRestr := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageEdit,
		PageRestricted:    true,
	}, CapView); dRestr.Allowed || dRestr.Reason != "denied" {
		t.Fatalf("R9 restriction without grant must deny even with general_role=edit, got %+v", dRestr)
	}
	if dProt := Authorize(EvalInput{
		IsWorkspaceMember: true,
		WorkspaceRole:     RoleUser,
		SharedWorkspace:   true,
		IsWorkspacePage:   true,
		HasGeneralRole:    true,
		GeneralRole:       RolePageEdit,
		EditProtected:     true,
	}, CapEditContent); dProt.Allowed || !dProt.Caps.Has(CapComment) {
		t.Fatalf("EditProtected must block edit_content even with general_role=edit, got %+v", dProt)
	}
}
