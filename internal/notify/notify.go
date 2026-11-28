package notify

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	DefaultInboxLimit = 50
	MaxInboxLimit     = 200
)

var (
	ErrInvalidFilter      = errors.New("invalid inbox filter")
	ErrInvalidDesiredRole = errors.New("desired role must be view, comment, or edit")
	ErrInvalidCursor      = errors.New("invalid inbox cursor")
)

// InboxItem pairs a store.Notification with its decoded JSON payload.
type InboxItem struct {
	Notification store.Notification
	Payload      map[string]any
}

// InboxPage is a cursor-paginated inbox response with live unread count.
type InboxPage struct {
	Items       []InboxItem
	UnreadCount int
	HasMore     bool
	NextCursor  string
}

// BlockExcerpt provides deep-link context for a referenced block in the inbox detail pane.
type BlockExcerpt struct {
	PageID    string
	PageTitle string
	BlockID   string
	BlockType string
	PlainText string
	Orphaned  bool
}

// Service wraps store notification and access-request repositories for the Inbox.
type Service struct {
	store *store.Store
	nowFn func() time.Time
}

// NewService constructs a notify Service backed by st.
func NewService(st *store.Store, nowFn func() time.Time) *Service {
	if nowFn == nil {
		nowFn = time.Now
	}
	return &Service{
		store: st,
		nowFn: nowFn,
	}
}

// ListInbox returns cursor-paginated notifications (default 50/page) for filter ("all", "unread", "mentions")
// together with the live unread count.
func (s *Service) ListInbox(ctx context.Context, workspaceID, userID, filter, cursor string, limit int) (InboxPage, error) {
	normFilter := strings.ToLower(strings.TrimSpace(filter))
	if normFilter == "" {
		normFilter = "all"
	}
	if normFilter != "all" && normFilter != "unread" && normFilter != "mentions" {
		return InboxPage{}, ErrInvalidFilter
	}

	if limit <= 0 {
		limit = DefaultInboxLimit
	}
	if limit > MaxInboxLimit {
		limit = MaxInboxLimit
	}

	var afterCreatedAt *time.Time
	var afterID string
	if cursor != "" {
		sortKey, id, err := ids.DecodeCursorAt(cursor, s.nowFn().UTC())
		if err != nil {
			return InboxPage{}, ErrInvalidCursor
		}
		t, err := time.Parse(time.RFC3339Nano, sortKey)
		if err != nil {
			return InboxPage{}, ErrInvalidCursor
		}
		afterCreatedAt = &t
		afterID = id
	}

	res, err := s.store.ListNotifications(ctx, workspaceID, userID, normFilter, afterCreatedAt, afterID, limit)
	if err != nil {
		return InboxPage{}, err
	}

	items := make([]InboxItem, 0, len(res.Items))
	for _, n := range res.Items {
		payload := make(map[string]any)
		if n.Payload != "" {
			_ = json.Unmarshal([]byte(n.Payload), &payload)
		}
		items = append(items, InboxItem{
			Notification: n,
			Payload:      payload,
		})
	}

	return InboxPage{
		Items:       items,
		UnreadCount: res.UnreadCount,
		HasMore:     res.HasMore,
		NextCursor:  res.NextCursor,
	}, nil
}

// GetNotification fetches a single notification by ID for deep-link preview resolution.
func (s *Service) GetNotification(ctx context.Context, workspaceID, userID, notificationID string) (InboxItem, error) {
	n, err := s.store.GetNotificationByID(ctx, workspaceID, userID, notificationID)
	if err != nil {
		return InboxItem{}, err
	}
	payload := make(map[string]any)
	if n.Payload != "" {
		_ = json.Unmarshal([]byte(n.Payload), &payload)
	}
	return InboxItem{Notification: n, Payload: payload}, nil
}

// UnreadCount returns the live unread notification count for userID in workspaceID.
func (s *Service) UnreadCount(ctx context.Context, workspaceID, userID string) (int, error) {
	res, err := s.store.ListNotifications(ctx, workspaceID, userID, "unread", nil, "", 1)
	if err != nil {
		return 0, err
	}
	return res.UnreadCount, nil
}

// SetRead marks a notification as read or unread.
func (s *Service) SetRead(ctx context.Context, workspaceID, userID, notificationID string, read bool) (store.Notification, error) {
	return s.store.SetNotificationRead(ctx, workspaceID, userID, notificationID, read, s.nowFn().UTC())
}

// MarkAllRead marks all unread notifications for userID in workspaceID as read.
func (s *Service) MarkAllRead(ctx context.Context, workspaceID, userID string) (int64, error) {
	return s.store.MarkAllNotificationsReadFiltered(ctx, workspaceID, userID, "all", s.nowFn().UTC())
}

// MarkAllReadFiltered marks unread notifications matching the visible filter ("all", "unread", "mentions") as read.
func (s *Service) MarkAllReadFiltered(ctx context.Context, workspaceID, userID, filter string) (int64, error) {
	normFilter := strings.ToLower(strings.TrimSpace(filter))
	if normFilter == "" {
		normFilter = "all"
	}
	if normFilter != "all" && normFilter != "unread" && normFilter != "mentions" {
		return 0, ErrInvalidFilter
	}
	return s.store.MarkAllNotificationsReadFiltered(ctx, workspaceID, userID, normFilter, s.nowFn().UTC())
}

// ListAccessRequestRecipientIDs returns the user IDs notified for an access request.
func (s *Service) ListAccessRequestRecipientIDs(ctx context.Context, workspaceID, requestID string) ([]string, error) {
	return s.store.ListAccessRequestRecipientIDs(ctx, workspaceID, requestID)
}

// RequestAccess submits a page access request at view, comment, or edit level and notifies page admins.
func (s *Service) RequestAccess(ctx context.Context, workspaceID, pageID, requesterID, desiredRole string) (store.AccessRequest, error) {
	if !isValidAccessRequestRole(desiredRole) {
		return store.AccessRequest{}, ErrInvalidDesiredRole
	}
	return s.store.CreateAccessRequest(ctx, workspaceID, pageID, requesterID, desiredRole, s.nowFn().UTC())
}

// DecideAccessRequest atomically approves or declines a pending access request.
// Approving grants page_acl, bumps acl_epoch, marks request notifications read, and notifies the requester.
func (s *Service) DecideAccessRequest(ctx context.Context, workspaceID, requestID, deciderID string, approve bool, grantedRole string) (store.AccessRequest, error) {
	if approve && grantedRole != "" && !isValidAccessRequestRole(grantedRole) {
		return store.AccessRequest{}, ErrInvalidDesiredRole
	}
	return s.store.DecideAccessRequestTx(ctx, workspaceID, requestID, deciderID, approve, grantedRole, s.nowFn().UTC())
}

// LoadBlockExcerpt loads deep-link page & block context for a notification detail pane.
// If the referenced block was deleted, Orphaned is true rather than failing.
func (s *Service) LoadBlockExcerpt(ctx context.Context, workspaceID, pageID, blockID string) (BlockExcerpt, error) {
	page, err := s.store.GetPageByID(ctx, workspaceID, pageID)
	if err != nil {
		return BlockExcerpt{}, err
	}
	ex := BlockExcerpt{
		PageID:    page.ID,
		PageTitle: page.Title,
		BlockID:   blockID,
	}
	if blockID == "" {
		return ex, nil
	}

	blocks, err := s.store.GetBlocksByIDs(ctx, pageID, []string{blockID})
	if err != nil {
		return BlockExcerpt{}, err
	}
	if len(blocks) == 0 {
		ex.Orphaned = true
		return ex, nil
	}
	ex.BlockType = blocks[0].Type
	ex.PlainText = blocks[0].PlainText
	return ex, nil
}

func isValidAccessRequestRole(role string) bool {
	return role == "view" || role == "comment" || role == "edit"
}
