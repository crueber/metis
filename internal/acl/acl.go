package acl

// Capability represents one of the seven v1 authorization actions.
type Capability uint8

const (
	CapView Capability = 1 << iota
	CapComment
	CapEditContent
	CapCreate
	CapShare
	CapDelete
	CapAdminister
)

// AllCapabilities includes all seven v1 capabilities.
const AllCapabilities = CapabilitySet(CapView | CapComment | CapEditContent | CapCreate | CapShare | CapDelete | CapAdminister)

// CapabilitySet is a bitmask of capabilities expanded at evaluation time.
type CapabilitySet uint8

// Has reports whether s contains c.
func (s CapabilitySet) Has(c Capability) bool {
	return CapabilitySet(c) != 0 && s&CapabilitySet(c) == CapabilitySet(c)
}

// Intersect returns the capabilities present in both s and other.
func (s CapabilitySet) Intersect(other CapabilitySet) CapabilitySet {
	return s & other
}

// IsSubsetOf reports whether every capability in s is also in other.
func (s CapabilitySet) IsSubsetOf(other CapabilitySet) bool {
	return s&other == s
}

// PrincipalKind identifies the caller class.
type PrincipalKind uint8

const (
	PrincipalUser PrincipalKind = iota
	PrincipalShareLink
	PrincipalGuest
)

// RoleScope identifies the resource scope of a role.
type RoleScope uint8

const (
	ScopeWorkspace RoleScope = iota
	ScopeTeamspace
	ScopePage
)

// Role identifies a named role across workspace, teamspace, page, or share-link scopes.
type Role string

const (
	RoleNone             Role = "none"
	RoleOwner            Role = "owner"
	RoleAdmin            Role = "admin"
	RoleMember           Role = "member"
	RoleTeamspaceAdmin   Role = "teamspace_admin"
	RoleTeamspaceEditor  Role = "teamspace_editor"
	RoleTeamspaceComment Role = "teamspace_commenter"
	RoleTeamspaceViewer  Role = "teamspace_viewer"
	RolePageFull         Role = "full"
	RolePageEdit         Role = "edit"
	RolePageComment      Role = "comment"
	RolePageView         Role = "view"
	RoleShareLinkView    Role = "share_view"
	RoleShareLinkComment Role = "share_comment"
	RoleGuestView        Role = "guest_view"
	RoleGuestComment     Role = "guest_comment"
)

// AllV1Actions lists the seven canonical capabilities in matrix order.
var AllV1Actions = []Capability{
	CapView,
	CapComment,
	CapEditContent,
	CapCreate,
	CapShare,
	CapDelete,
	CapAdminister,
}

// ExpandRole expands a role at evaluation time into its CapabilitySet.
func ExpandRole(role Role) CapabilitySet {
	switch role {
	case RoleOwner, RoleAdmin:
		return AllCapabilities
	case RoleMember:
		// Workspace member baseline: view + comment on open teamspaces;
		// own private pages are evaluated with page full grant semantics.
		return CapabilitySet(CapView | CapComment)
	case RoleTeamspaceAdmin:
		return CapabilitySet(CapView | CapComment | CapEditContent | CapCreate | CapDelete | CapAdminister)
	case RoleTeamspaceEditor:
		return CapabilitySet(CapView | CapComment | CapEditContent | CapCreate | CapDelete)
	case RoleTeamspaceComment:
		return CapabilitySet(CapView | CapComment)
	case RoleTeamspaceViewer:
		return CapabilitySet(CapView)
	case RolePageFull:
		return AllCapabilities
	case RolePageEdit:
		return CapabilitySet(CapView | CapComment | CapEditContent | CapCreate | CapDelete)
	case RolePageComment, RoleShareLinkComment, RoleGuestComment:
		return CapabilitySet(CapView | CapComment)
	case RolePageView, RoleShareLinkView, RoleGuestView:
		return CapabilitySet(CapView)
	default:
		return 0
	}
}

// EvalInput supplies all inputs required for a 5-layer ACL decision.
type EvalInput struct {
	// Hard deny flags (R1)
	PrincipalKind      PrincipalKind
	UserDisabled       bool
	WorkspaceSuspended bool
	PageTrashed        bool

	// Workspace membership & role
	IsWorkspaceMember bool
	WorkspaceRole     Role

	// Layer 1: Direct page grant (page_acl)
	HasPageGrant  bool
	PageGrantRole Role

	// Layer 2: Collection host page ACL (for row pages)
	HasCollectionGrant  bool
	CollectionGrantRole Role

	// Layer 3: Teamspace membership
	HasTeamspaceRole bool
	TeamspaceRole    Role

	// Layer 4: Workspace baseline helpers
	IsOwnPrivatePage bool
	IsOpenTeamspace  bool

	// Layer 5: Page general access (general_role)
	HasGeneralRole bool
	GeneralRole    Role

	// Modifiers (R8, R9)
	CommentOnly         bool
	PageRestricted      bool
	HasRestrictedGrant  bool
	RestrictedGrantRole Role

	// Share-link inputs (R6, R10)
	ShareLinkInvalid       bool
	ShareLinkTargetMatches bool
	ShareLinkRole          Role
	ShareLinkCreatorActive bool
	ShareLinkCreatorRole   Role

	// Feature flag (08 §2, 13 §4)
	GuestAccessEnabled bool
}

// Decision captures the authorization result, winning layer, and expanded capabilities.
type Decision struct {
	Allowed       bool
	Source        string
	Reason        string
	Caps          CapabilitySet
	AdminOverride bool
}

func deny(source, reason string) Decision {
	return Decision{
		Allowed: false,
		Source:  source,
		Reason:  reason,
		Caps:    0,
	}
}

// Authorize evaluates the 5-layer ACL per 08-permissions-and-security.md §3.3–§3.4.
func Authorize(in EvalInput, action Capability) Decision {
	// R1: Hard deny first.
	if in.UserDisabled {
		return deny("hard_deny", "user_disabled")
	}
	if in.WorkspaceSuspended {
		return deny("hard_deny", "workspace_suspended")
	}
	if in.PageTrashed {
		return deny("hard_deny", "page_trashed")
	}

	// Share-link branch (R6, R10).
	if in.PrincipalKind == PrincipalShareLink {
		if in.ShareLinkInvalid {
			return deny("hard_deny", "share_link_invalid")
		}
		if !in.ShareLinkTargetMatches {
			return deny("link", "outside_link_subtree")
		}
		if !in.ShareLinkCreatorActive {
			return deny("hard_deny", "share_link_creator_inactive")
		}
		// R10 attenuation: min(linkRole, creatorCurrentRole) capped at R6 share-link ceiling (comment).
		linkCaps := ExpandRole(in.ShareLinkRole)
		creatorCaps := ExpandRole(in.ShareLinkCreatorRole)
		ceiling := CapabilitySet(CapView | CapComment)
		caps := linkCaps.Intersect(creatorCaps).Intersect(ceiling)
		if in.PageRestricted {
			caps = applyRestricted(caps, in.HasRestrictedGrant, in.RestrictedGrantRole)
		}
		if caps == 0 {
			return deny("link", "link_attenuated_to_none")
		}
		return decide(caps, action, "link", false)
	}

	// Guest branch (flag-gated, R6 ceiling = comment, explicit page/collection grants only).
	if in.PrincipalKind == PrincipalGuest {
		if !in.GuestAccessEnabled {
			return deny("hard_deny", "guest_access_disabled")
		}
		var role Role
		var source string
		switch {
		case in.HasPageGrant:
			role, source = in.PageGrantRole, "direct"
		case in.HasCollectionGrant:
			role, source = in.CollectionGrantRole, "collection"
		default:
			return deny("direct", "guest_no_grant")
		}
		caps := ExpandRole(role).Intersect(CapabilitySet(CapView | CapComment))
		if in.PageRestricted {
			caps = applyRestricted(caps, in.HasRestrictedGrant, in.RestrictedGrantRole)
		}
		if caps == 0 {
			return deny(source, "guest_denied")
		}
		return decide(caps, action, source, false)
	}

	// R7: Workspace owner/admin bypass (explicit and audited).
	if in.IsWorkspaceMember && (in.WorkspaceRole == RoleOwner || in.WorkspaceRole == RoleAdmin) {
		return decide(AllCapabilities, action, "admin_override", true)
	}

	if !in.IsWorkspaceMember {
		return deny("workspace", "not_member")
	}

	// R2–R4: Exact 5-layer most-specific-wins evaluation.
	role, source, found := resolveLayer(in)
	if !found {
		return deny("workspace", "no_grant")
	}

	var caps CapabilitySet
	if source == "workspace" && in.IsOwnPrivatePage {
		// Member owns their private page: full page capabilities without workspace administration.
		caps = CapabilitySet(CapView | CapComment | CapEditContent | CapCreate | CapShare | CapDelete)
	} else {
		caps = ExpandRole(role)
	}

	// R9: Page restriction intersects with restricted page/ancestor explicit ACL.
	if in.PageRestricted {
		caps = applyRestricted(caps, in.HasRestrictedGrant, in.RestrictedGrantRole)
	}
	// R8: Comment-only cap.
	if in.CommentOnly {
		caps = caps.Intersect(CapabilitySet(CapView | CapComment))
	}
	if caps == 0 {
		return deny(source, "denied")
	}
	return decide(caps, action, source, false)
}

func resolveLayer(in EvalInput) (Role, string, bool) {
	if in.HasPageGrant {
		return in.PageGrantRole, "direct", true
	}
	if in.HasCollectionGrant {
		return in.CollectionGrantRole, "collection", true
	}
	if in.HasTeamspaceRole {
		return in.TeamspaceRole, "teamspace", true
	}
	if in.IsOwnPrivatePage || in.IsOpenTeamspace {
		return in.WorkspaceRole, "workspace", true
	}
	if in.HasGeneralRole {
		return in.GeneralRole, "general_access", true
	}
	return RoleNone, "", false
}

func applyRestricted(caps CapabilitySet, hasGrant bool, grantRole Role) CapabilitySet {
	if !hasGrant {
		return 0
	}
	return caps.Intersect(ExpandRole(grantRole))
}

func decide(caps CapabilitySet, action Capability, source string, adminOverride bool) Decision {
	allowed := caps.Has(action)
	reason := "allowed"
	if !allowed {
		reason = "missing_capability"
	}
	return Decision{
		Allowed:       allowed,
		Source:        source,
		Reason:        reason,
		Caps:          caps,
		AdminOverride: adminOverride,
	}
}

// GrantorInfo describes the user attempting to grant or modify an ACL entry.
type GrantorInfo struct {
	UserDisabled       bool
	WorkspaceSuspended bool
	IsWorkspaceMember  bool
	WorkspaceRole      Role
	TeamspaceRole      Role
	EffectivePageCaps  CapabilitySet
	GuestAccessEnabled bool
}

// CanGrant enforces R5 (no escalation on grant):
//   - Nobody can grant RoleOwner via CanGrant (ownership transfer is separate).
//   - Page edit CANNOT share; only page full, teamspace admin (in teamspace scope),
//     or workspace owner/admin may grant.
//   - Grantor cannot grant a role with capabilities exceeding their own effective capabilities.
func CanGrant(g GrantorInfo, scope RoleScope, desired Role) (bool, string) {
	if g.UserDisabled || g.WorkspaceSuspended || !g.IsWorkspaceMember {
		return false, "grantor_not_eligible"
	}
	if desired == RoleOwner {
		return false, "cannot_grant_owner"
	}
	if desired == RoleGuestView || desired == RoleGuestComment {
		if !g.GuestAccessEnabled {
			return false, "guest_access_disabled"
		}
	}

	switch scope {
	case ScopeWorkspace:
		if g.WorkspaceRole != RoleOwner && g.WorkspaceRole != RoleAdmin {
			return false, "workspace_admin_required"
		}
		if !isWorkspaceGrantable(desired) {
			return false, "invalid_workspace_role"
		}
		return true, "allowed"

	case ScopeTeamspace:
		if g.WorkspaceRole != RoleOwner && g.WorkspaceRole != RoleAdmin && g.TeamspaceRole != RoleTeamspaceAdmin {
			return false, "teamspace_admin_required"
		}
		if !isTeamspaceGrantable(desired) {
			return false, "invalid_teamspace_role"
		}
		return true, "allowed"

	case ScopePage:
		isWSAdmin := g.WorkspaceRole == RoleOwner || g.WorkspaceRole == RoleAdmin
		if !isWSAdmin && !g.EffectivePageCaps.Has(CapShare) {
			return false, "share_capability_required"
		}
		if !isPageGrantable(desired) {
			return false, "invalid_page_role"
		}
		desiredCaps := ExpandRole(desired)
		if !isWSAdmin && !desiredCaps.IsSubsetOf(g.EffectivePageCaps) {
			return false, "escalation_exceeds_grantor"
		}
		return true, "allowed"

	default:
		return false, "invalid_scope"
	}
}

// CanTransferOwnership reports whether grantor may transfer workspace ownership.
func CanTransferOwnership(g GrantorInfo) bool {
	return !g.UserDisabled && !g.WorkspaceSuspended && g.IsWorkspaceMember && g.WorkspaceRole == RoleOwner
}

func isWorkspaceGrantable(r Role) bool {
	switch r {
	case RoleAdmin, RoleMember, RoleGuestView, RoleGuestComment:
		return true
	default:
		return false
	}
}

func isTeamspaceGrantable(r Role) bool {
	switch r {
	case RoleTeamspaceAdmin, RoleTeamspaceEditor, RoleTeamspaceComment, RoleTeamspaceViewer, RoleNone:
		return true
	default:
		return false
	}
}

func isPageGrantable(r Role) bool {
	switch r {
	case RolePageFull, RolePageEdit, RolePageComment, RolePageView, RoleShareLinkView, RoleShareLinkComment, RoleGuestView, RoleGuestComment, RoleNone:
		return true
	default:
		return false
	}
}
