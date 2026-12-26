package view

import (
	"html/template"
	"strings"

	"git.packden.us/crueber/metis/internal/block"
)

// AvatarClass resolves a stored user avatar color or alias to one of the
// theme-safe CSS avatar classes (av-l, av-e, av-h, av-m).
func AvatarClass(color string) string {
	switch strings.ToLower(strings.TrimSpace(color)) {
	case "av-e", "slate", "blue":
		return "av-e"
	case "av-h", "sage", "green":
		return "av-h"
	case "av-m", "plum", "purple":
		return "av-m"
	default:
		return "av-l"
	}
}

// WorkspaceSummary holds workspace metadata needed by the app shell and switcher.
type WorkspaceSummary struct {
	ID       string `json:"id"`
	Slug     string `json:"slug"`
	Name     string `json:"name"`
	Plan     string `json:"plan"`
	Kind     string `json:"kind"`
	Initials string `json:"initials"`
	Role     string `json:"role"`
	CanWrite bool   `json:"can_write"`
	IsActive bool   `json:"is_active"`
}

// UserSummary holds signed-in user identity and display fields for the shell.
type UserSummary struct {
	ID            string `json:"id"`
	Email         string `json:"email"`
	EmailVerified bool   `json:"email_verified"`
	DisplayName   string `json:"display_name"`
	FirstName     string `json:"first_name"`
	Initials      string `json:"initials"`
	AvatarColor   string `json:"avatar_color"`
	Timezone      string `json:"timezone"`
	Role          string `json:"role"`
	IsStandalone  bool   `json:"is_standalone"`
}

// Breadcrumb represents one segment of the topbar ancestry trail.
type Breadcrumb struct {
	Label     string `json:"label"`
	Href      string `json:"href"`
	IsCurrent bool   `json:"is_current"`
}

// NavPage represents a page entry in the sidebar navigation tree.
type NavPage struct {
	ID                 string    `json:"id"`
	Title              string    `json:"title"`
	Slug               string    `json:"slug"`
	Icon               string    `json:"icon"`
	ParentPageID       string    `json:"parent_page_id,omitempty"`
	IsFavorited        bool      `json:"is_favorited"`
	IsActive           bool      `json:"is_active"`
	HasChildren        bool      `json:"has_children,omitempty"`
	ChildCount         int       `json:"child_count,omitempty"`
	HasMoreChildren    bool      `json:"has_more_children,omitempty"`
	NextChildrenOffset int       `json:"next_children_offset,omitempty"`
	Children           []NavPage `json:"children,omitempty"`
}

// SidebarCollapseState tracks collapsed state for sidebar top-level sections.
type SidebarCollapseState struct {
	Favorites bool `json:"favorites"`
	Private   bool `json:"private"`
}

// BootstrapData is serialized safely into <script type="application/json" id="page-bootstrap">.
type BootstrapData struct {
	WorkspaceID        string                 `json:"workspace_id"`
	WorkspaceSlug      string                 `json:"workspace_slug"`
	UserID             string                 `json:"user_id"`
	Screen             string                 `json:"screen"`
	PageID             string                 `json:"page_id,omitempty"`
	ActiveParentPageID string                 `json:"active_parent_page_id,omitempty"`
	PageParentID       string                 `json:"page_parent_id,omitempty"`
	PageVersion        int                    `json:"page_version,omitempty"`
	Theme              string                 `json:"theme"`
	Density            string                 `json:"density"`
	Width              string                 `json:"width"`
	SidebarCollapsed   SidebarCollapseState   `json:"sidebar_collapsed"`
	IsStandalone       bool                   `json:"is_standalone"`
	CanEdit            bool                   `json:"can_edit,omitempty"`
	CanCreatePages     bool                   `json:"can_create_pages,omitempty"`
	CanPin             bool                   `json:"can_pin,omitempty"`
	PinnedPageIDs      []string               `json:"pinned_page_ids,omitempty"`
	WatchedPageIDs     []string               `json:"watched_page_ids,omitempty"`
	BlockVersions      map[string]int64       `json:"block_versions,omitempty"`
	Blocks             []BootstrapBlock       `json:"blocks,omitempty"`
	Leases             []ActiveLease          `json:"leases,omitempty"`
	HasMoreBlocks      bool                   `json:"has_more_blocks,omitempty"`
	TotalBlocks        int                    `json:"total_blocks,omitempty"`
	Plugins            []block.PluginManifest `json:"plugins,omitempty"`
}

// ShellData provides the shared state required by layouts/app.html, sidebar, topbar, and Quick Find.
type ShellData struct {
	Title                    string
	Screen                   string
	Theme                    string
	ResolvedTheme            string
	ThemeTone                string
	Density                  string
	Width                    string
	TightDensityFlag         bool
	IncludeEditorScript      bool
	IncludeDBViewScript      bool
	IncludeCommentsScript    bool
	IncludeInboxScript       bool
	CSRFToken                string
	Workspace                WorkspaceSummary
	Workspaces               []WorkspaceSummary
	User                     UserSummary
	InboxUnreadCount         int
	ActivePageID             string
	NewPageParentPageID      string
	Breadcrumbs              []Breadcrumb
	Favorites                []NavPage
	Pages                    []NavPage
	SoftNavAncestors         []NavPage
	SidebarWindowed          bool
	HasMorePages             bool
	NextPagesOffset          int
	SidebarCollapsed         SidebarCollapseState
	ShowPageControls         bool
	IsPageFavorited          bool
	IsPageWatching           bool
	IsPageArchived           bool
	IsPagePinned             bool
	PageID                   string
	PageCommentCount         int
	CanShare                 bool
	CanEdit                  bool
	CanArchive               bool
	CanToggleProtection      bool
	CanToggleProtectManagers bool
	PageEditProtected        bool
	PageProtectManagers      bool
	IsOffline                bool
	QuickFindUser            string
	RecentPages              []RecentPageItem
	Bootstrap                BootstrapData
}

// RecentPageItem represents a card in the Home Recently Visited grid or Quick Find Recent list.
type RecentPageItem struct {
	ID            string
	Title         string
	Slug          string
	Icon          string
	ContainerName string
	MetaLabel     string
	Href          string
}

// HomeTaskItem represents a row in the Home My Tasks compact table.
type HomeTaskItem struct {
	ID          string
	Code        string
	Title       string
	Status      string
	StatusClass string
	DueLabel    string
	Href        string
}

// HomeChecklistItem represents an item in the Home My Tasks checklist card.
type HomeChecklistItem struct {
	ID        string
	ItemIndex int
	PageID    string
	PageTitle string
	PageHref  string
	Text      string
	Done      bool
	CanToggle bool
}

// FavoriteRowItem represents a row in the Home Favorites list.
type FavoriteRowItem struct {
	ID    string
	Title string
	Kind  string // "page"
	Color string
	Icon  string
	Href  string
}

// HomeData is the ViewModel for screens/home.html.
type HomeData struct {
	Shell           ShellData
	Greeting        string
	DateLabel       string
	RecentPages     []RecentPageItem
	PinnedPages     []FavoriteRowItem
	PinCandidates   []FavoriteRowItem
	CanManagePins   bool
	Tasks           []HomeTaskItem
	Checklist       []HomeChecklistItem
	TaskTrackerHref string
	Favorites       []FavoriteRowItem
	CalloutLead     string
	CalloutBody     string
	Error           string
}

// PageCoverView holds validated Editorial Masthead cover state for templates.
type PageCoverView struct {
	HasCover bool
	Kind     string
	Value    string
	FileID   string
	ImageURL string
	FocalY   int
	IsLight  bool
}

// PageDetail describes the active page metadata rendered by screens/page.html.
type PageDetail struct {
	ID              string
	Title           string
	Slug            string
	Icon            string
	Cover           PageCoverView
	Kind            string // "doc" | "collection" | "row"
	Version         int
	SyncState       string // "synced" | "offline"
	UpdatedLabel    string
	IsArchived      bool
	IsFavorited     bool
	IsWatching      bool
	CanEdit         bool
	CanArchive      bool
	CanComment      bool
	CanShare        bool
	EditProtected   bool
	ProtectManagers bool
	AccessDenied    bool
}

// PageBlockPreview represents a read-only or placeholder block in the D1 page shell.
type PageBlockPreview struct {
	ID   string
	Type string
	Text string
}

// SnippetPart represents a plain or highlighted segment of a search/backlink excerpt.
type SnippetPart struct {
	Text      string
	Highlight bool
}

// ParseMarkedSnippet splits an FTS5 <mark>...</mark> snippet safely into plain/highlighted parts.
func ParseMarkedSnippet(raw string) []SnippetPart {
	if raw == "" {
		return nil
	}
	var parts []SnippetPart
	rest := raw
	for rest != "" {
		openIdx := strings.Index(rest, "<mark>")
		if openIdx == -1 {
			parts = append(parts, SnippetPart{Text: rest})
			break
		}
		if openIdx > 0 {
			parts = append(parts, SnippetPart{Text: rest[:openIdx]})
		}
		afterOpen := rest[openIdx+len("<mark>"):]
		closeIdx := strings.Index(afterOpen, "</mark>")
		if closeIdx == -1 {
			parts = append(parts, SnippetPart{Text: afterOpen})
			break
		}
		parts = append(parts, SnippetPart{Text: afterOpen[:closeIdx], Highlight: true})
		rest = afterOpen[closeIdx+len("</mark>"):]
	}
	return parts
}

// PropertyOption represents a select, status, or multi_select option in a database schema.
type PropertyOption struct {
	ID       string `json:"id"`
	Label    string `json:"label"`
	Color    string `json:"color"`
	Selected bool   `json:"-"`
}

// DatabaseProperty describes a property column in an embedded database view.
type DatabaseProperty struct {
	ID                 string           `json:"id"`
	Name               string           `json:"name"`
	Type               string           `json:"type"`
	ReadOnly           bool             `json:"read_only,omitempty"`
	NumberFormat       string           `json:"number_format,omitempty"`
	Currency           string           `json:"currency,omitempty"`
	BarMax             float64          `json:"bar_max,omitempty"`
	TargetCollectionID string           `json:"target_collection_id,omitempty"`
	TwoWay             bool             `json:"two_way,omitempty"`
	SyncedPropertyID   string           `json:"synced_property_id,omitempty"`
	RelationPropertyID string           `json:"relation_property_id,omitempty"`
	TargetPropertyID   string           `json:"target_property_id,omitempty"`
	Aggregation        string           `json:"aggregation,omitempty"`
	Expression         string           `json:"expression,omitempty"`
	Options            []PropertyOption `json:"options,omitempty"`
}

// DatabaseViewTab describes a saved view tab (Table/Board/List/Calendar/Gallery/Timeline) on an embedded database.
type DatabaseViewTab struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Slug     string `json:"slug"`
	Kind     string `json:"kind"`
	IsActive bool   `json:"is_active"`
	Href     string `json:"href"`
}

// DatabaseFileRef describes a file attachment inside a database cell or row detail.
type DatabaseFileRef struct {
	FileID    string `json:"file_id"`
	Name      string `json:"name"`
	Mime      string `json:"mime,omitempty"`
	SizeBytes int64  `json:"size_bytes,omitempty"`
	Href      string `json:"href,omitempty"`
}

// DatabaseRelationLink describes a linked row inside a relation cell or row detail.
type DatabaseRelationLink struct {
	PageID  string `json:"page_id"`
	Title   string `json:"title"`
	RowCode string `json:"row_code,omitempty"`
	Href    string `json:"href,omitempty"`
}

// DatabaseCell holds one property cell value inside a database row.
type DatabaseCell struct {
	PropertyID     string                 `json:"property_id"`
	PropertyName   string                 `json:"property_name"`
	PropertyType   string                 `json:"property_type"`
	RawValue       string                 `json:"raw_value"`
	DisplayText    string                 `json:"display_text"`
	ReadOnly       bool                   `json:"read_only,omitempty"`
	StatusClass    string                 `json:"status_class,omitempty"`
	PriorityClass  string                 `json:"priority_class,omitempty"`
	AvatarInitials string                 `json:"avatar_initials,omitempty"`
	AvatarColor    string                 `json:"avatar_color,omitempty"`
	Checked        bool                   `json:"checked,omitempty"`
	Tags           []PropertyOption       `json:"tags,omitempty"`
	URL            string                 `json:"url,omitempty"`
	Files          []DatabaseFileRef      `json:"files,omitempty"`
	Links          []DatabaseRelationLink `json:"links,omitempty"`
	HasBar         bool                   `json:"has_bar,omitempty"`
	BarPercent     int                    `json:"bar_percent,omitempty"`
	DateStart      string                 `json:"date_start,omitempty"`
	DateEnd        string                 `json:"date_end,omitempty"`
	Version        int64                  `json:"version"`
}

// DatabaseRow holds a single row projected for Table, Board, List, Calendar, Gallery, and Timeline views.
type DatabaseRow struct {
	PageID        string         `json:"page_id"`
	RowCode       string         `json:"row_code"`
	Title         string         `json:"title"`
	Href          string         `json:"href"`
	Status        string         `json:"status"`
	StatusClass   string         `json:"status_class"`
	Priority      string         `json:"priority"`
	PriorityClass string         `json:"priority_class"`
	OwnerID       string         `json:"owner_id,omitempty"`
	OwnerName     string         `json:"owner_name"`
	OwnerInitials string         `json:"owner_initials"`
	OwnerColor    string         `json:"owner_color"`
	DueLabel      string         `json:"due_label"`
	CoverURL      string         `json:"cover_url,omitempty"`
	CreatedAt     string         `json:"created_at,omitempty"`
	UpdatedAt     string         `json:"updated_at,omitempty"`
	Cells         []DatabaseCell `json:"cells,omitempty"`
	Version       int64          `json:"version"`
}

// DatabaseMember holds a workspace member option for inline person assignment.
type DatabaseMember struct {
	ID       string `json:"id"`
	Name     string `json:"name"`
	Initials string `json:"initials"`
	Color    string `json:"color"`
}

// BoardColumn holds a status group for the Board view.
type BoardColumn struct {
	Key         string
	Label       string
	StatusClass string
	Count       int
	Rows        []DatabaseRow
}

// DatabaseFilterRule represents a persisted view filter predicate.
type DatabaseFilterRule struct {
	PropertyID string `json:"property_id"`
	Op         string `json:"op"` // "eq" | "neq" | "contains"
	Value      string `json:"value"`
}

// DatabaseSortRule represents a persisted view sort rule.
type DatabaseSortRule struct {
	PropertyID string `json:"property_id"`
	Dir        string `json:"dir"` // "asc" | "desc"
}

// DatabaseAggregation holds a computed column footer aggregation result.
type DatabaseAggregation struct {
	Fn      string   `json:"fn"`
	Value   *float64 `json:"value,omitempty"`
	Display string   `json:"display"`
}

// DatabaseTemplate describes a row template in a collection.
type DatabaseTemplate struct {
	ID        string `json:"id"`
	Name      string `json:"name"`
	Icon      string `json:"icon,omitempty"`
	IsDefault bool   `json:"is_default,omitempty"`
}

// CalendarDayGroup groups rows under a date heading for SSR Calendar rendering.
type CalendarDayGroup struct {
	DateLabel string
	Rows      []DatabaseRow
}

// TimelineRowItem pairs a row with its start/end dates for SSR Timeline rendering.
type TimelineRowItem struct {
	Row       DatabaseRow
	StartDate string
	EndDate   string
}

// DatabaseViewData holds the complete SSR/JS projection for an embedded or full-page database.
type DatabaseViewData struct {
	CollectionID       string                         `json:"collection_id"`
	PageID             string                         `json:"page_id"`
	WorkspaceSlug      string                         `json:"workspace_slug,omitempty"`
	Title              string                         `json:"title"`
	ActiveViewID       string                         `json:"active_view_id"`
	ActiveKind         string                         `json:"active_kind"` // "table" | "board" | "list" | "calendar" | "gallery" | "timeline"
	ActiveFilter       string                         `json:"active_filter"`
	ActiveSort         string                         `json:"active_sort"`
	ActiveSortDir      string                         `json:"active_sort_dir,omitempty"`
	GroupByPropertyID  string                         `json:"group_by_property_id,omitempty"`
	CoverPropertyID    string                         `json:"cover_property_id,omitempty"`
	SavedFilters       []DatabaseFilterRule           `json:"saved_filters,omitempty"`
	FilterGroup        any                            `json:"filter_group,omitempty"`
	SavedSorts         []DatabaseSortRule             `json:"saved_sorts,omitempty"`
	SavedAggregations  map[string]string              `json:"saved_aggregations,omitempty"`
	Aggregations       map[string]DatabaseAggregation `json:"aggregations,omitempty"`
	ViewOptions        map[string]any                 `json:"view_options,omitempty"`
	Templates          []DatabaseTemplate             `json:"templates,omitempty"`
	PublicMode         bool                           `json:"public_mode,omitempty"`
	CanEdit            bool                           `json:"can_edit"`
	TotalCount         int                            `json:"total_count"`
	BoardCounts        map[string]int                 `json:"board_counts,omitempty"`
	HasMore            bool                           `json:"has_more"`
	NextCursor         string                         `json:"next_cursor,omitempty"`
	Tabs               []DatabaseViewTab              `json:"tabs"`
	Properties         []DatabaseProperty             `json:"properties"`
	VisiblePropertyIDs []string                       `json:"visible_property_ids,omitempty"`
	Rows               []DatabaseRow                  `json:"rows"`
	Members            []DatabaseMember               `json:"members,omitempty"`
	BoardColumns       []BoardColumn                  `json:"-"`
	CalendarDays       []CalendarDayGroup             `json:"-"`
	TimelineRows       []TimelineRowItem              `json:"-"`
}

// RowPropertyField holds a property editor field in S10 Row detail.
type RowPropertyField struct {
	PropertyID         string
	Name               string
	Type               string
	ReadOnly           bool
	Value              string
	RawValue           string
	DisplayText        string
	Checked            bool
	Version            int64
	Options            []PropertyOption
	Tags               []PropertyOption
	URL                string
	Files              []DatabaseFileRef
	Links              []DatabaseRelationLink
	DateStart          string
	DateEnd            string
	TargetCollectionID string
	HasBar             bool
	BarPercent         int
	Required           bool
	NumberFormat       string
	Currency           string
}

// RowDetailData is the ViewModel for screens/row_detail.html (S10).
type RowDetailData struct {
	Shell          ShellData
	Page           PageDetail
	RowCode        string
	CollectionID   string
	CollectionName string
	CollectionHref string
	Properties     []RowPropertyField
	Members        []DatabaseMember
	BlockTree      []BlockView
	SlashPlugins   []block.PluginManifest
	Drawer         *DrawerData
	ShareModal     *ShareModalData
	CanEdit        bool
	Notice         string
	Error          string
}

// CommentReactionView holds an aggregated emoji reaction pill for a comment.
type CommentReactionView struct {
	Emoji   string
	Count   int
	Reacted bool
}

// CommentItem holds a rendered comment inside a thread.
type CommentItem struct {
	ID             string
	AuthorID       string
	AuthorName     string
	AuthorInitials string
	AuthorColor    string
	CreatedLabel   string
	RichHTML       template.HTML
	BodyText       string
	IsDeleted      bool
	IsEdited       bool
	CanEdit        bool
	Reactions      []CommentReactionView
}

// ThreadItem holds a flat discussion thread in the Comments drawer.
type ThreadItem struct {
	ID           string
	BlockID      string
	AnchorLabel  string
	AnchorQuote  string
	AnchorStart  int
	AnchorEnd    int
	Status       string // "open" | "resolved"
	IsResolved   bool
	IsOrphaned   bool
	CommentCount int
	Comments     []CommentItem
}

// BacklinkItem holds a backlink card in the Backlinks drawer tab.
type BacklinkItem struct {
	SourcePageID string
	SourceTitle  string
	PathLabel    string
	Href         string
	SnippetParts []SnippetPart
}

// DrawerData holds the Comments and Backlinks drawer state (S3).
type DrawerData struct {
	PageID        string
	WorkspaceSlug string
	ActiveTab     string // "comments" | "backlinks"
	CSRFToken     string
	OpenCount     int
	BacklinkCount int
	CanComment    bool
	Threads       []ThreadItem
	Backlinks     []BacklinkItem
	NextCursor    string
	HasMore       bool
	Error         string
}

// SearchResultItem represents one hit on screens/search.html.
type SearchResultItem struct {
	PageID       string
	BlockID      string
	Title        string
	PathLabel    string
	Href         string
	SnippetParts []SnippetPart
	UpdatedLabel string
}

// SearchData is the ViewModel for screens/search.html (H11).
type SearchData struct {
	Shell     ShellData
	Query     string
	TitleOnly bool
	Author    string
	Type      string
	Since     string
	Authors   []MemberItem
	Offset    int
	HasMore   bool
	PrevHref  string
	NextHref  string
	Results   []SearchResultItem
	Recent    []SearchResultItem
	TookMS    int64
	Error     string
}

// TrashedPageItem represents one soft-deleted page in screens/trash.html.
type TrashedPageItem struct {
	ID            string
	Title         string
	Kind          string
	ContainerName string
	DeletedLabel  string
}

// ArchivedPageItem represents one archived live page in screens/trash.html.
type ArchivedPageItem struct {
	ID            string
	Title         string
	Kind          string
	ContainerName string
	ArchivedLabel string
	Href          string
	CanUnarchive  bool
}

// TrashData is the ViewModel for screens/trash.html.
type TrashData struct {
	Shell    ShellData
	Pages    []TrashedPageItem
	Archived []ArchivedPageItem
	Notice   string
	Error    string
}

// PageData is the ViewModel for screens/page.html.
type PageData struct {
	Shell         ShellData
	Page          PageDetail
	Blocks        []PageBlockPreview
	BlockTree     []BlockView
	SlashPlugins  []block.PluginManifest
	Database      *DatabaseViewData
	Drawer        *DrawerData
	ShareModal    *ShareModalData
	Leases        []ActiveLease
	HasMoreBlocks bool
	TotalBlocks   int
	Notice        string
	Error         string
}

// ShareGrantRow represents a direct user grant row in the Share dialog.
type ShareGrantRow struct {
	GrantID     string `json:"grant_id"`
	UserID      string `json:"user_id"`
	DisplayName string `json:"display_name"`
	Email       string `json:"email"`
	Initials    string `json:"initials"`
	AvatarColor string `json:"avatar_color"`
	Role        string `json:"role"` // "full" | "edit" | "comment" | "view" | "none"
	IsSelf      bool   `json:"is_self"`
}

// ShareLinkItem represents a secret share link (/s/{token}) or publish entry.
type ShareLinkItem struct {
	ID        string `json:"id"`
	Kind      string `json:"kind"` // "page" | "publish"
	Role      string `json:"role"`
	URL       string `json:"url"`
	ExpiresAt string `json:"expires_at,omitempty"`
	HasPass   bool   `json:"has_password"`
}

// ShareModalData holds state for partials/share_modal.html (S7).
type ShareModalData struct {
	PageID               string
	PageTitle            string
	WorkspaceID          string
	WorkspaceSlug        string
	WorkspaceName        string
	CanonicalURL         string
	CSRFToken            string
	CanShare             bool
	IsStandalone         bool
	GeneralRole          string // "" (Only invited) | "view" | "comment" | "edit"
	EffectiveGeneralRole string // "" (Only invited) | "view" | "comment" | "edit"
	GeneralRoleIsDefault bool
	Restricted           bool
	InheritedRestricted  bool
	EditProtected        bool
	Published            bool
	AllowIndex           bool
	IncludeSubpages      bool
	CustomSlug           string
	AllowDuplicate       bool
	PublicURL            string
	Grants               []ShareGrantRow
	Links                []ShareLinkItem
}

// PublicNavItem represents a page link in a published Metis Site subtree navigation tree.
type PublicNavItem struct {
	PageID    string
	Title     string
	Icon      string
	Href      string
	Depth     int
	IsCurrent bool
	ParentID  string
}

// PublicPageData is the ViewModel for the chrome-free public/share-link renderer (ADR-006).
type PublicPageData struct {
	Title               string
	Icon                string
	Cover               PageCoverView
	Kind                string // "publish" | "share"
	AllowIndex          bool
	AllowComment        bool
	PasswordRequired    bool
	ActionURL           string
	CommentActionURL    string
	CSRFToken           string
	UnlockToken         string
	Error               string
	Notice              string
	BlockTree           []BlockView
	Database            *DatabaseViewData
	Comments            []CommentItem
	OGTitle             string
	OGDescription       string
	OGURL               string
	OGImage             string
	OGType              string
	CanonicalURL        string
	SiteName            string
	SiteRootTitle       string
	SiteRootHref        string
	SiteNav             []PublicNavItem
	AllowDuplicate      bool
	DuplicateSourceWS   string
	DuplicateSourceSlug string
	IsAuthed            bool
}

// InboxItemView represents a single notification row in screens/inbox.html (S5).
type InboxItemView struct {
	ID              string `json:"id"`
	Type            string `json:"type"` // "access_request" | "mention" | "reply" | "system"
	Unread          bool   `json:"unread"`
	IsMention       bool   `json:"is_mention"`
	ActorName       string `json:"actor_name"`
	ActorInitials   string `json:"actor_initials"`
	ActorColor      string `json:"actor_color"`
	TimeLabel       string `json:"time_label"`
	Headline        string `json:"headline"`
	Snippet         string `json:"snippet"`
	PageID          string `json:"page_id"`
	PageTitle       string `json:"page_title"`
	PageHref        string `json:"page_href"`
	Breadcrumb      string `json:"breadcrumb"`
	BlockID         string `json:"block_id,omitempty"`
	BlockPreview    string `json:"block_preview,omitempty"`
	AccessRequestID string `json:"access_request_id,omitempty"`
	DesiredRole     string `json:"desired_role,omitempty"`
	RequestStatus   string `json:"request_status,omitempty"` // "pending" | "approved" | "declined"
	IsSelected      bool   `json:"is_selected"`
}

// InboxData is the ViewModel for screens/inbox.html (S5).
type InboxData struct {
	Shell             ShellData
	Filter            string // "all" | "unread" | "mentions"
	UnreadCount       int
	Items             []InboxItemView
	Selected          *InboxItemView
	ExplicitSelection bool
	HasMore           bool
	NextCursor        string
	Notice            string
	Error             string
}

// AccessDeniedData is the ViewModel for screens/access_denied.html (FR-088).
type AccessDeniedData struct {
	Shell            ShellData
	PageID           string
	PageTitle        string
	CanRequest       bool
	AlreadyRequested bool
	IsGuestReadOnly  bool
	DesiredRole      string
	Notice           string
	Error            string
}

// WorkspaceErrorData is the ViewModel for screens/workspace_error.html.
type WorkspaceErrorData struct {
	Shell         ShellData
	Status        int
	Title         string
	Message       string
	ShowTrashLink bool
}

// InviteAcceptData is the ViewModel for screens/invite_accept.html (H22).
type InviteAcceptData struct {
	Token         string
	WorkspaceName string
	WorkspaceSlug string
	InviterName   string
	InviteEmail   string
	Role          string
	CSRFToken     string
	NeedsAuth     bool
	NeedsVerify   bool
	Expired       bool
	Notice        string
	Error         string
}

// OAuthConsentData is the ViewModel for screens/oauth_consent.html.
type OAuthConsentData struct {
	CSRFToken           string
	ClientID            string
	ClientName          string
	RedirectURI         string
	RedirectHost        string
	Scope               string
	Scopes              []string
	Resource            string
	State               string
	CodeChallenge       string
	CodeChallengeMethod string
	ResponseType        string
	UserEmail           string
	UserName            string
	Error               string
}

// TimezoneOption is a selectable timezone entry in Account/Workspace settings.
type TimezoneOption struct {
	Value string
	Label string
}

// SessionItem describes an active session row in Account settings (FR-093).
type SessionItem struct {
	ID              string
	DeviceLabel     string
	RawUA           string
	MaskedIP        string
	LastActiveLabel string
	IsCurrent       bool
}

// MemberItem describes a workspace member row in Members settings (FR-092).
type MemberItem struct {
	MembershipID string
	UserID       string
	DisplayName  string
	Email        string
	Initials     string
	AvatarColor  string
	Role         string
	JoinedLabel  string
	IsSelf       bool
	IsSoleOwner  bool
}

// InviteItem describes a pending workspace invite row.
type InviteItem struct {
	ID           string
	Email        string
	Role         string
	ExpiresLabel string
	Status       string
}

// MCPInfo carries availability and connection details for Settings -> MCP.
type MCPInfo struct {
	IsLocal               bool   // true for standalone desktop / local workspaces
	HostedAvailable       bool   // true when hosted Streamable HTTP /mcp is active
	OIDCConfigured        bool   // true when server OIDC login is configured
	EndpointURL           string // hosted: "<base>/mcp"
	ProtectedResourceURL  string // hosted: "<base>/.well-known/oauth-protected-resource"
	AuthServerMetadataURL string // hosted: "<base>/.well-known/oauth-authorization-server"
	Scopes                string // hosted: "mcp metis:read metis:write"
	WorkspaceID           string
	WorkspaceName         string
	AccessSummary         string // e.g. "Read-only (Guest)" or "Read & write (respects page edit protection)"
	DataDir               string // standalone only; NEVER populated on hosted server
	LocalCommand          string // standalone only: "metis mcp" or "metis mcp --data-dir \"...\""
	ClientConfigJSON      string // formatted JSON snippet for MCP clients
	ConnectedRemotesCount int    // standalone: number of connected hosted servers bridged by metis mcp
	ToolCount             int    // 18
}

// AuditChainStatus summarizes audit_event hash-chain verification for Settings -> Audit Log.
type AuditChainStatus struct {
	OK       bool   `json:"ok"`
	Checked  int64  `json:"checked"`
	HeadHash string `json:"head_hash,omitempty"`
	Error    string `json:"error,omitempty"`
}

// AuditActorOption represents a redacted workspace audit actor filter option.
type AuditActorOption struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

// AuditEventItem represents a redacted workspace audit log entry for SSR/API rendering.
type AuditEventItem struct {
	ID         string `json:"id"`
	CreatedAt  string `json:"created_at"`
	TimeLabel  string `json:"time_label"`
	ActorID    string `json:"actor_id,omitempty"`
	ActorName  string `json:"actor_name"`
	ActorKind  string `json:"actor_kind"`
	Action     string `json:"action"`
	TargetType string `json:"target_type"`
	TargetID   string `json:"target_id,omitempty"`
	Outcome    string `json:"outcome"`
	IP         string `json:"ip,omitempty"`
	Metadata   string `json:"metadata,omitempty"`
}

// SettingsData is the ViewModel for settings_account, settings_servers, settings_mcp, settings_members, settings_workspace, and settings_audit.
type SettingsData struct {
	Shell                   ShellData
	ActiveSection           string // "account" | "appearance" | "servers" | "mcp" | "members" | "workspace" | "audit"
	CanManageWorkspace      bool
	Forbidden               bool
	Notice                  string
	Error                   string
	DisplayName             string
	Email                   string
	EmailVerified           bool
	Timezone                string
	Timezones               []TimezoneOption
	Theme                   string
	Density                 string
	Width                   string
	TightDensityFlag        bool
	Sessions                []SessionItem
	MFAEnabledFlag          bool
	MFAEnrolled             bool
	Members                 []MemberItem
	Invites                 []InviteItem
	WorkspaceID             string
	WorkspaceName           string
	WorkspaceSlug           string
	WorkspaceTimezone       string
	IsOwner                 bool
	IsSoleOwner             bool
	OwnerTransferCandidates []MemberItem
	MCP                     *MCPInfo
	AuditChain              AuditChainStatus
	AuditActions            []string
	AuditActors             []AuditActorOption
	AuditEvents             []AuditEventItem
	AuditFilterAction       string
	AuditFilterActorID      string
	AuditFilterSince        string
	AuditFilterUntil        string
	AuditHasMore            bool
	AuditNextCursor         string
}
