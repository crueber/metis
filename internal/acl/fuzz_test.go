package acl

import "testing"

func FuzzACL(f *testing.F) {
	f.Add(uint8(0), uint8(1), uint8(2), uint8(3), uint8(4), false, false)
	f.Add(uint8(1), uint8(2), uint8(0), uint8(1), uint8(2), true, true)
	f.Add(uint8(2), uint8(3), uint8(4), uint8(0), uint8(1), true, false)

	pageRoles := []Role{RoleNone, RolePageView, RolePageComment, RolePageEdit, RolePageFull}
	tsRoles := []Role{RoleNone, RoleTeamspaceViewer, RoleTeamspaceComment, RoleTeamspaceEditor, RoleTeamspaceAdmin}
	wsRoles := []Role{RoleMember, RoleAdmin, RoleOwner}

	f.Fuzz(func(t *testing.T, wsIdx, tsIdx, colIdx, pageIdx, restrIdx uint8, restricted, commentOnly bool) {
		wsRole := wsRoles[int(wsIdx)%len(wsRoles)]
		tsRole := tsRoles[int(tsIdx)%len(tsRoles)]
		colRole := pageRoles[int(colIdx)%len(pageRoles)]
		pageRole := pageRoles[int(pageIdx)%len(pageRoles)]
		restrRole := pageRoles[int(restrIdx)%len(pageRoles)]

		// 1. Grantor escalation invariant for members
		g := GrantorInfo{
			IsWorkspaceMember: true,
			WorkspaceRole:     RoleMember,
			EffectivePageCaps: ExpandRole(pageRole),
		}
		for _, desired := range pageRoles {
			if ok, _ := CanGrant(g, ScopePage, desired); ok {
				if !g.EffectivePageCaps.Has(CapShare) {
					t.Fatalf("member without CapShare (%s) granted %s", pageRole, desired)
				}
				if !ExpandRole(desired).IsSubsetOf(g.EffectivePageCaps) {
					t.Fatalf("escalation: grantor %s granted %s", pageRole, desired)
				}
			}
		}

		// 2. Hard deny and restricted ceiling invariants for non-admin members
		in := EvalInput{
			IsWorkspaceMember:   true,
			WorkspaceRole:       wsRole,
			HasTeamspaceRole:    true,
			TeamspaceRole:       tsRole,
			HasCollectionGrant:  true,
			CollectionGrantRole: colRole,
			HasPageGrant:        true,
			PageGrantRole:       pageRole,
			PageRestricted:      restricted,
			HasRestrictedGrant:  restrRole != RoleNone,
			RestrictedGrantRole: restrRole,
			CommentOnly:         commentOnly,
		}
		d := Authorize(in, CapView)
		if wsRole == RoleMember {
			if pageRole == RoleNone && d.Allowed {
				t.Fatalf("page none override allowed view")
			}
			if restricted && !d.Caps.IsSubsetOf(ExpandRole(restrRole)) {
				t.Fatalf("restricted ceiling breached: caps=%b restr=%s", d.Caps, restrRole)
			}
			if commentOnly && !d.Caps.IsSubsetOf(CapabilitySet(CapView|CapComment)) {
				t.Fatalf("commentOnly cap breached: caps=%b", d.Caps)
			}
		}
	})
}
