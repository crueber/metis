package acl

import (
	"fmt"
	"math/rand/v2"
	"testing"
)

type matrixContext struct {
	name string
}

var sixResourceContexts = []matrixContext{
	{name: "workspace_baseline"},
	{name: "teamspace"},
	{name: "page_grant"},
	{name: "collection"},
	{name: "share_link"},
	{name: "guest_or_restricted"},
}

var v1MatrixRoles = []Role{
	RoleOwner,
	RoleAdmin,
	RoleMember,
	RoleTeamspaceAdmin,
	RoleTeamspaceEditor,
	RoleTeamspaceComment,
	RoleTeamspaceViewer,
	RolePageFull,
	RolePageEdit,
	RolePageComment,
	RolePageView,
	RoleShareLinkView,
	RoleShareLinkComment,
}

func buildMatrixInput(role Role, ctxName string, guestFlag bool) (EvalInput, bool, string) {
	// Baseline input for each role across the 6 contexts.
	switch role {
	case RoleOwner, RoleAdmin:
		return EvalInput{
			IsWorkspaceMember:   true,
			WorkspaceRole:       role,
			IsOpenTeamspace:     ctxName == "workspace_baseline",
			HasTeamspaceRole:    ctxName == "teamspace",
			TeamspaceRole:       RoleTeamspaceViewer,
			HasPageGrant:        ctxName == "page_grant" || ctxName == "guest_or_restricted",
			PageGrantRole:       RolePageView,
			HasCollectionGrant:  ctxName == "collection",
			CollectionGrantRole: RolePageView,
			PageRestricted:      ctxName == "guest_or_restricted",
		}, true, "admin_override"

	case RoleMember:
		switch ctxName {
		case "workspace_baseline":
			return EvalInput{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
				IsOpenTeamspace:   true,
			}, false, "workspace"
		case "teamspace":
			// Non-open teamspace without teamspace grant denies member
			return EvalInput{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
			}, false, "workspace"
		case "page_grant":
			// Own private page gives member full page caps
			return EvalInput{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
				IsOwnPrivatePage:  true,
			}, false, "workspace"
		case "collection":
			return EvalInput{
				IsWorkspaceMember:   true,
				WorkspaceRole:       RoleMember,
				HasCollectionGrant:  true,
				CollectionGrantRole: RolePageView,
			}, false, "collection"
		case "share_link":
			return EvalInput{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
				HasGeneralRole:    true,
				GeneralRole:       RolePageView,
			}, false, "general_access"
		default: // guest_or_restricted
			return EvalInput{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
				IsOpenTeamspace:   true,
				PageRestricted:    true,
			}, false, "workspace"
		}

	case RoleTeamspaceAdmin, RoleTeamspaceEditor, RoleTeamspaceComment, RoleTeamspaceViewer:
		in := EvalInput{
			IsWorkspaceMember: true,
			WorkspaceRole:     RoleMember,
			HasTeamspaceRole:  true,
			TeamspaceRole:     role,
		}
		if ctxName == "guest_or_restricted" {
			in.PageRestricted = true
			in.HasRestrictedGrant = true
			in.RestrictedGrantRole = role
		}
		return in, false, "teamspace"

	case RolePageFull, RolePageEdit, RolePageComment, RolePageView:
		if ctxName == "collection" {
			return EvalInput{
				IsWorkspaceMember:   true,
				WorkspaceRole:       RoleMember,
				HasCollectionGrant:  true,
				CollectionGrantRole: role,
			}, false, "collection"
		}
		in := EvalInput{
			IsWorkspaceMember: true,
			WorkspaceRole:     RoleMember,
			HasPageGrant:      true,
			PageGrantRole:     role,
		}
		if ctxName == "guest_or_restricted" {
			in.PageRestricted = true
			in.HasRestrictedGrant = true
			in.RestrictedGrantRole = role
		}
		return in, false, "direct"

	case RoleShareLinkView, RoleShareLinkComment:
		return EvalInput{
			PrincipalKind:          PrincipalShareLink,
			ShareLinkTargetMatches: true,
			ShareLinkRole:          role,
			ShareLinkCreatorActive: true,
			ShareLinkCreatorRole:   RolePageFull,
		}, false, "link"

	default: // RoleGuestComment
		return EvalInput{
			PrincipalKind:       PrincipalGuest,
			GuestAccessEnabled:  guestFlag,
			HasPageGrant:        ctxName != "collection",
			PageGrantRole:       RoleGuestComment,
			HasCollectionGrant:  ctxName == "collection",
			CollectionGrantRole: RoleGuestComment,
		}, false, map[bool]string{true: "collection", false: "direct"}[ctxName == "collection"]
	}
}

func expectedMatrixAllowed(role Role, ctxName string, action Capability, guestFlag bool) bool {
	if role == RoleOwner || role == RoleAdmin {
		return true
	}
	if role == RoleMember {
		switch ctxName {
		case "workspace_baseline":
			return action == CapView || action == CapComment
		case "teamspace", "guest_or_restricted":
			return false
		case "page_grant":
			return action != CapAdminister
		case "collection", "share_link":
			return action == CapView
		}
	}
	if role == RoleGuestComment && !guestFlag {
		return false
	}
	return ExpandRole(role).Has(action)
}

func TestPermissionMatrix546V1AndGuestFlag(t *testing.T) {
	// 13 v1 roles x 7 actions x 6 contexts = 546 cells
	cells := 0
	for _, role := range v1MatrixRoles {
		for _, ctx := range sixResourceContexts {
			for _, action := range AllV1Actions {
				cells++
				in, wantOverride, wantSource := buildMatrixInput(role, ctx.name, false)
				wantAllow := expectedMatrixAllowed(role, ctx.name, action, false)

				got := Authorize(in, action)
				if got.Allowed != wantAllow || got.Source != wantSource || got.AdminOverride != wantOverride {
					t.Fatalf("cell (%s, %s, %d): got allow=%v source=%s override=%v, want allow=%v source=%s override=%v",
						role, ctx.name, action, got.Allowed, got.Source, got.AdminOverride, wantAllow, wantSource, wantOverride)
				}
			}
		}
	}
	if cells != 546 {
		t.Fatalf("expected 546 v1 matrix cells, executed %d", cells)
	}

	// Enabling guest_access adds 1 role x 7 actions x 6 contexts = 42 cells (588 total).
	withGuestRoles := append(append([]Role{}, v1MatrixRoles...), RoleGuestComment)
	guestCells := 0
	for _, role := range withGuestRoles {
		for _, ctx := range sixResourceContexts {
			for _, action := range AllV1Actions {
				guestCells++
				in, wantOverride, wantSource := buildMatrixInput(role, ctx.name, true)
				wantAllow := expectedMatrixAllowed(role, ctx.name, action, true)
				got := Authorize(in, action)
				if got.Allowed != wantAllow || got.Source != wantSource || got.AdminOverride != wantOverride {
					t.Fatalf("guest-enabled cell (%s, %s, %d): got %+v, want allow=%v source=%s",
						role, ctx.name, action, got, wantAllow, wantSource)
				}
			}
		}
	}
	if guestCells-cells != 42 {
		t.Fatalf("expected guest flag to add 42 cells, added %d", guestCells-cells)
	}
}

func Test60ACLProperties(t *testing.T) {
	rng := rand.New(rand.NewPCG(20261127, 42))
	allPageRoles := []Role{RoleNone, RolePageView, RolePageComment, RolePageEdit, RolePageFull}
	allTSRoles := []Role{RoleNone, RoleTeamspaceViewer, RoleTeamspaceComment, RoleTeamspaceEditor, RoleTeamspaceAdmin}
	allLinkRoles := []Role{RoleShareLinkView, RoleShareLinkComment}

	// 60 randomized property trials verifying all 4 core ACL invariants simultaneously.
	for trial := 0; trial < 60; trial++ {
		t.Run(fmt.Sprintf("prop_%02d", trial+1), func(t *testing.T) {
			// Property 1: Grantor cannot escalate beyond own caps; page edit cannot share.
			grantorRole := allPageRoles[rng.IntN(len(allPageRoles))]
			desired := allPageRoles[rng.IntN(len(allPageRoles))]
			g := GrantorInfo{
				IsWorkspaceMember: true,
				WorkspaceRole:     RoleMember,
				EffectivePageCaps: ExpandRole(grantorRole),
			}
			ok, _ := CanGrant(g, ScopePage, desired)
			if ok {
				if !g.EffectivePageCaps.Has(CapShare) {
					t.Fatalf("grantor without CapShare (%s) was allowed to grant %s", grantorRole, desired)
				}
				if !ExpandRole(desired).IsSubsetOf(g.EffectivePageCaps) {
					t.Fatalf("grantor (%s) escalated by granting %s", grantorRole, desired)
				}
			}

			// Property 2: Share link never exceeds creator's current role or comment ceiling.
			linkRole := allLinkRoles[rng.IntN(len(allLinkRoles))]
			creatorRole := allPageRoles[rng.IntN(len(allPageRoles))]
			dLink := Authorize(EvalInput{
				PrincipalKind:          PrincipalShareLink,
				ShareLinkTargetMatches: true,
				ShareLinkRole:          linkRole,
				ShareLinkCreatorActive: true,
				ShareLinkCreatorRole:   creatorRole,
			}, CapView)
			if !dLink.Caps.IsSubsetOf(ExpandRole(creatorRole)) || !dLink.Caps.IsSubsetOf(CapabilitySet(CapView|CapComment)) {
				t.Fatalf("share link caps %b exceeded creator (%s) or ceiling", dLink.Caps, creatorRole)
			}

			// Property 3: Explicit 'none' at a more specific layer always wins over lower grants.
			tsRole := allTSRoles[rng.IntN(len(allTSRoles))]
			dNone := Authorize(EvalInput{
				IsWorkspaceMember:   true,
				WorkspaceRole:       RoleMember,
				IsOpenTeamspace:     true,
				HasTeamspaceRole:    true,
				TeamspaceRole:       tsRole,
				HasCollectionGrant:  true,
				CollectionGrantRole: RolePageFull,
				HasPageGrant:        true,
				PageGrantRole:       RoleNone,
			}, AllV1Actions[rng.IntN(len(AllV1Actions))])
			if dNone.Allowed {
				t.Fatalf("explicit page none must deny even with collection full and teamspace %s", tsRole)
			}

			// Property 4: page.restricted caps descendants by ancestor grant.
			childRole := allPageRoles[rng.IntN(len(allPageRoles))]
			ancestorRole := allPageRoles[rng.IntN(len(allPageRoles))]
			dRestr := Authorize(EvalInput{
				IsWorkspaceMember:   true,
				WorkspaceRole:       RoleMember,
				HasPageGrant:        true,
				PageGrantRole:       childRole,
				PageRestricted:      true,
				HasRestrictedGrant:  ancestorRole != RoleNone,
				RestrictedGrantRole: ancestorRole,
			}, CapView)
			if !dRestr.Caps.IsSubsetOf(ExpandRole(ancestorRole)) || !dRestr.Caps.IsSubsetOf(ExpandRole(childRole)) {
				t.Fatalf("restricted page caps %b exceeded ancestor (%s) or child (%s)", dRestr.Caps, ancestorRole, childRole)
			}
		})
	}
}
