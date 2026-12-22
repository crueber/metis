package comment

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"git.packden.us/crueber/metis/internal/block"
	"git.packden.us/crueber/metis/internal/ids"
	"git.packden.us/crueber/metis/internal/store"
)

const (
	StatusOpen     = "open"
	StatusResolved = "resolved"

	DefaultThreadLimit = 50
	MaxThreadLimit     = 200

	MaxAnchorQuoteRunes      = 240
	MaxAnchorContextRunes    = 64
	MaxAnchorLabelQuoteRunes = 60
	MaxReactionEmojiBytes    = 32
	MaxCommentReactionEmojis = 20
)

var (
	ErrEmptyComment   = errors.New("comment body cannot be empty")
	ErrInvalidComment = errors.New("invalid comment or thread input")
	ErrInvalidAnchor  = fmt.Errorf("%w: invalid anchor", ErrInvalidComment)
	ErrInvalidEmoji   = fmt.Errorf("%w: invalid reaction emoji", ErrInvalidComment)
	ErrForbidden      = errors.New("forbidden")
	ErrNotFound       = errors.New("thread, comment, or page not found")
)

// ThreadAnchor describes an optional inline text selection anchor within a block.
type ThreadAnchor struct {
	Quote  string `json:"quote,omitempty"`
	Start  int    `json:"start,omitempty"`
	End    int    `json:"end,omitempty"`
	Prefix string `json:"prefix,omitempty"`
	Suffix string `json:"suffix,omitempty"`
}

// ReactionGroup represents aggregated emoji reactions for a single comment.
type ReactionGroup struct {
	Emoji   string `json:"emoji"`
	Count   int    `json:"count"`
	Reacted bool   `json:"reacted"`
}

// CommentView represents a comment with canonicalized rich-text spans and tombstone state.
type CommentView struct {
	ID          string          `json:"id"`
	WorkspaceID string          `json:"workspace_id"`
	ThreadID    string          `json:"thread_id"`
	PageID      string          `json:"page_id"`
	AuthorID    string          `json:"author_id"`
	AuthorName  string          `json:"author_name"`
	AuthorColor string          `json:"author_color"`
	Spans       []block.Span    `json:"spans"`
	BodyText    string          `json:"body_text"`
	IsDeleted   bool            `json:"is_deleted"`
	Reactions   []ReactionGroup `json:"reactions,omitempty"`
	ClientOpID  *string         `json:"client_op_id,omitempty"`
	CreatedAt   time.Time       `json:"created_at"`
	EditedAt    *time.Time      `json:"edited_at,omitempty"`
	DeletedAt   *time.Time      `json:"deleted_at,omitempty"`
}

// ThreadView represents a comment thread with anchor resolution metadata.
type ThreadView struct {
	ID          string        `json:"id"`
	WorkspaceID string        `json:"workspace_id"`
	PageID      string        `json:"page_id"`
	BlockID     *string       `json:"block_id,omitempty"`
	Anchor      string        `json:"anchor"`
	AnchorData  *ThreadAnchor `json:"anchor_data,omitempty"`
	AnchorLabel string        `json:"anchor_label,omitempty"`
	Orphaned    bool          `json:"orphaned"`
	Status      string        `json:"status"`
	ResolvedBy  *string       `json:"resolved_by,omitempty"`
	ResolvedAt  *time.Time    `json:"resolved_at,omitempty"`
	CreatedBy   string        `json:"created_by"`
	CreatedAt   time.Time     `json:"created_at"`
	UpdatedAt   time.Time     `json:"updated_at"`
	Comments    []CommentView `json:"comments"`
}

// ThreadListResult is a cursor-paginated page of threads and live open counts.
type ThreadListResult struct {
	Threads          []ThreadView `json:"threads"`
	OpenCount        int          `json:"open_count"`
	OpenCommentCount int          `json:"open_comment_count"`
	CurrentUserID    string       `json:"current_user_id,omitempty"`
	IsAdmin          bool         `json:"is_admin,omitempty"`
	HasMore          bool         `json:"has_more"`
	NextCursor       string       `json:"next_cursor,omitempty"`
}

// Service coordinates comments, threads, notifications, and ACL-filtered backlinks.
type Service struct {
	store   *store.Store
	Now     func() time.Time
	CanView func(ctx context.Context, workspaceID, pageID, userID string) bool
}

// NewService constructs a comment Service backed by store.
func NewService(st *store.Store) *Service {
	return &Service{
		store: st,
		Now:   func() time.Time { return time.Now().UTC() },
	}
}

func (s *Service) nowUTC() time.Time {
	if s.Now != nil {
		return s.Now().UTC()
	}
	return time.Now().UTC()
}

func mapStoreErr(err error) error {
	if err == nil {
		return nil
	}
	if errors.Is(err, store.ErrNotFound) {
		return ErrNotFound
	}
	return err
}

// CreateThreadInput defines parameters for creating a page or block-anchored thread.
type CreateThreadInput struct {
	WorkspaceID string
	PageID      string
	BlockID     *string
	AnchorJSON  string
	Spans       []block.Span
	RawText     string
	AuthorID    string
	ClientOpID  *string
}

// CreateThread validates the initial comment spans, creates the thread + first comment,
// and enqueues mention notifications.
func (s *Service) CreateThread(ctx context.Context, in CreateThreadInput) (ThreadView, error) {
	if !ids.IsValid(in.WorkspaceID) || !ids.IsValid(in.PageID) || !ids.IsValid(in.AuthorID) {
		return ThreadView{}, fmt.Errorf("%w: invalid workspace_id, page_id, or author_id", ErrInvalidComment)
	}
	if in.BlockID != nil && *in.BlockID != "" && !ids.IsValid(*in.BlockID) {
		return ThreadView{}, fmt.Errorf("%w: invalid block_id", ErrInvalidComment)
	}
	anchor, _, err := normalizeAnchor(in.AnchorJSON)
	if err != nil {
		return ThreadView{}, err
	}

	canon, bodyJSON, bodyText, err := validateCommentSpans(in.Spans, in.RawText)
	if err != nil {
		return ThreadView{}, err
	}

	now := s.nowUTC()
	th, err := s.store.CreateThread(ctx, in.WorkspaceID, in.PageID, in.BlockID, anchor, bodyJSON, bodyText, in.AuthorID, in.ClientOpID, now)
	if err != nil {
		return ThreadView{}, mapStoreErr(err)
	}

	firstCommentID := ""
	if len(th.Comments) > 0 {
		firstCommentID = th.Comments[0].ID
	}
	s.enqueueCommentNotifications(ctx, in.WorkspaceID, in.PageID, th.ID, firstCommentID, derefStr(in.BlockID), in.AuthorID, bodyText, "comment", canon, false, now)

	orphaned := false
	if in.BlockID != nil && *in.BlockID != "" {
		live, lerr := s.store.GetBlocksByIDs(ctx, in.PageID, []string{*in.BlockID})
		if lerr == nil && len(live) == 0 {
			orphaned = true
		}
	}
	return toThreadView(th, orphaned, nil, in.AuthorID), nil
}

// ListThreads returns threads in chronological order with cursor pagination and orphan anchor detection.
func (s *Service) ListThreads(ctx context.Context, wsID, pageID, cursor string, limit int) (ThreadListResult, error) {
	return s.ListThreadsForUser(ctx, wsID, pageID, cursor, limit, "")
}

// ListThreadsForUser returns threads in chronological order with cursor pagination,
// orphan anchor detection, and batched reaction aggregation for viewerUserID.
func (s *Service) ListThreadsForUser(ctx context.Context, wsID, pageID, cursor string, limit int, viewerUserID string) (ThreadListResult, error) {
	if limit <= 0 || limit > MaxThreadLimit {
		limit = DefaultThreadLimit
	}
	var afterCreatedAt *time.Time
	var afterID string
	if cursor != "" {
		k, id, err := ids.DecodeCursor(cursor)
		if err != nil {
			return ThreadListResult{}, fmt.Errorf("%w: invalid cursor", ErrInvalidComment)
		}
		t, err := time.Parse("2006-01-02T15:04:05.000Z", k)
		if err != nil {
			if t2, err2 := time.Parse(time.RFC3339Nano, k); err2 == nil {
				t = t2.UTC()
			} else {
				return ThreadListResult{}, fmt.Errorf("%w: invalid cursor timestamp", ErrInvalidComment)
			}
		}
		afterCreatedAt = &t
		afterID = id
	}

	res, err := s.store.ListThreadsByPage(ctx, wsID, pageID, afterCreatedAt, afterID, limit)
	if err != nil {
		return ThreadListResult{}, mapStoreErr(err)
	}

	blockIDSet := make(map[string]bool)
	var blockIDs []string
	var commentIDs []string
	for _, th := range res.Threads {
		if th.BlockID != nil && *th.BlockID != "" && !blockIDSet[*th.BlockID] {
			blockIDSet[*th.BlockID] = true
			blockIDs = append(blockIDs, *th.BlockID)
		}
		for _, cm := range th.Comments {
			if cm.DeletedAt == nil {
				commentIDs = append(commentIDs, cm.ID)
			}
		}
	}
	liveBlocks := make(map[string]bool, len(blockIDs))
	if len(blockIDs) > 0 {
		found, err := s.store.GetBlocksByIDs(ctx, pageID, blockIDs)
		if err != nil {
			return ThreadListResult{}, mapStoreErr(err)
		}
		for _, b := range found {
			liveBlocks[b.ID] = true
		}
	}

	var rxByComment map[string][]store.CommentReaction
	if len(commentIDs) > 0 {
		rxByComment, err = s.store.ListCommentReactionsByCommentIDs(ctx, commentIDs)
		if err != nil {
			return ThreadListResult{}, mapStoreErr(err)
		}
	}

	views := make([]ThreadView, len(res.Threads))
	for i, th := range res.Threads {
		orphaned := th.BlockID != nil && *th.BlockID != "" && !liveBlocks[*th.BlockID]
		views[i] = toThreadView(th, orphaned, rxByComment, viewerUserID)
	}

	openCommentCount, cntErr := s.store.CountOpenCommentsByPage(ctx, wsID, pageID)
	if cntErr != nil {
		for _, tv := range views {
			if tv.Status != StatusOpen {
				continue
			}
			for _, cm := range tv.Comments {
				if !cm.IsDeleted {
					openCommentCount++
				}
			}
		}
	}

	return ThreadListResult{
		Threads:          views,
		OpenCount:        res.OpenCount,
		OpenCommentCount: openCommentCount,
		CurrentUserID:    viewerUserID,
		HasMore:          res.HasMore,
		NextCursor:       res.NextCursor,
	}, nil
}

// SetThreadStatus resolves or reopens a thread.
func (s *Service) SetThreadStatus(ctx context.Context, wsID, threadID, status, actorID string) (ThreadView, error) {
	if status != StatusOpen && status != StatusResolved {
		return ThreadView{}, fmt.Errorf("%w: invalid status %q", ErrInvalidComment, status)
	}
	th, err := s.store.SetThreadStatus(ctx, wsID, threadID, status, actorID, s.nowUTC())
	if err != nil {
		return ThreadView{}, mapStoreErr(err)
	}
	orphaned := false
	if th.BlockID != nil && *th.BlockID != "" {
		if live, lerr := s.store.GetBlocksByIDs(ctx, th.PageID, []string{*th.BlockID}); lerr == nil && len(live) == 0 {
			orphaned = true
		}
	}
	return toThreadView(th, orphaned, nil, actorID), nil
}

// ReplyInput defines parameters for replying to an existing thread.
type ReplyInput struct {
	WorkspaceID string
	ThreadID    string
	PageID      string
	AuthorID    string
	Spans       []block.Span
	RawText     string
	ClientOpID  *string
}

// Reply appends a comment to threadID (idempotent on client_op_id) and rejects whitespace-only text.
func (s *Service) Reply(ctx context.Context, in ReplyInput) (CommentView, bool, error) {
	if !ids.IsValid(in.WorkspaceID) || !ids.IsValid(in.ThreadID) || !ids.IsValid(in.PageID) || !ids.IsValid(in.AuthorID) {
		return CommentView{}, false, fmt.Errorf("%w: invalid ids", ErrInvalidComment)
	}
	canon, bodyJSON, bodyText, err := validateCommentSpans(in.Spans, in.RawText)
	if err != nil {
		return CommentView{}, false, err
	}

	now := s.nowUTC()
	cm, replayed, err := s.store.CreateComment(ctx, in.WorkspaceID, in.ThreadID, in.PageID, in.AuthorID, bodyJSON, bodyText, in.ClientOpID, now)
	if err != nil {
		return CommentView{}, false, mapStoreErr(err)
	}
	if !replayed {
		s.enqueueCommentNotifications(ctx, in.WorkspaceID, in.PageID, in.ThreadID, cm.ID, "", in.AuthorID, bodyText, "reply", canon, true, now)
	}
	var reactions []ReactionGroup
	if replayed && cm.DeletedAt == nil {
		rxMap, rerr := s.store.ListCommentReactionsByCommentIDs(ctx, []string{cm.ID})
		if rerr != nil {
			return CommentView{}, false, mapStoreErr(rerr)
		}
		reactions = AggregateReactions(rxMap[cm.ID], in.AuthorID)
	}
	return toCommentView(cm, reactions), replayed, nil
}

// EditCommentInput defines parameters for editing an existing comment.
type EditCommentInput struct {
	WorkspaceID string
	CommentID   string
	ActorID     string
	IsAdmin     bool
	Spans       []block.Span
	RawText     string
}

// EditComment updates a comment if the caller is the author or a workspace admin.
func (s *Service) EditComment(ctx context.Context, in EditCommentInput) (CommentView, error) {
	cur, err := s.store.GetComment(ctx, in.WorkspaceID, in.CommentID)
	if err != nil {
		return CommentView{}, mapStoreErr(err)
	}
	if cur.DeletedAt != nil {
		return CommentView{}, ErrNotFound
	}
	if cur.AuthorID != in.ActorID && !in.IsAdmin {
		return CommentView{}, ErrForbidden
	}

	canon, bodyJSON, bodyText, err := validateCommentSpans(in.Spans, in.RawText)
	if err != nil {
		return CommentView{}, err
	}

	now := s.nowUTC()
	updated, err := s.store.EditComment(ctx, in.WorkspaceID, in.CommentID, bodyJSON, bodyText, now)
	if err != nil {
		return CommentView{}, mapStoreErr(err)
	}
	s.enqueueMentions(ctx, in.WorkspaceID, updated.PageID, "", in.ActorID, canon, now)
	rxMap, err := s.store.ListCommentReactionsByCommentIDs(ctx, []string{updated.ID})
	if err != nil {
		return CommentView{}, mapStoreErr(err)
	}
	return toCommentView(updated, AggregateReactions(rxMap[updated.ID], in.ActorID)), nil
}

// DeleteComment soft-deletes a comment leaving a "deleted" tombstone if caller is author or workspace admin.
func (s *Service) DeleteComment(ctx context.Context, wsID, commentID, actorID string, isAdmin bool) error {
	cur, err := s.store.GetComment(ctx, wsID, commentID)
	if err != nil {
		return mapStoreErr(err)
	}
	if cur.DeletedAt != nil {
		return ErrNotFound
	}
	if cur.AuthorID != actorID && !isAdmin {
		return ErrForbidden
	}
	return mapStoreErr(s.store.SoftDeleteComment(ctx, wsID, commentID, s.nowUTC()))
}

// AddReaction validates the target comment/page ACL and emoji, idempotently records
// the user's reaction (up to MaxCommentReactionEmojis distinct emojis per comment),
// and returns the updated aggregated reactions for viewer userID.
func (s *Service) AddReaction(ctx context.Context, wsID, pageID, commentID, userID, emoji string) ([]ReactionGroup, error) {
	if !ids.IsValid(wsID) || !ids.IsValid(pageID) || !ids.IsValid(commentID) || !ids.IsValid(userID) {
		return nil, fmt.Errorf("%w: invalid ids", ErrInvalidComment)
	}
	cleanEmoji, err := validateEmoji(emoji)
	if err != nil {
		return nil, err
	}
	if err := s.verifyReactionTarget(ctx, wsID, pageID, commentID, userID); err != nil {
		return nil, err
	}

	existing, err := s.store.ListCommentReactionsByCommentIDs(ctx, []string{commentID})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	distinct := make(map[string]bool)
	for _, r := range existing[commentID] {
		if r.Emoji != "" {
			distinct[r.Emoji] = true
		}
	}
	if !distinct[cleanEmoji] && len(distinct) >= MaxCommentReactionEmojis {
		return nil, fmt.Errorf("%w: comment has reached maximum of %d distinct reactions", ErrInvalidComment, MaxCommentReactionEmojis)
	}

	if _, err := s.store.AddCommentReaction(ctx, wsID, pageID, commentID, userID, cleanEmoji); err != nil {
		return nil, mapStoreErr(err)
	}
	updated, err := s.store.ListCommentReactionsByCommentIDs(ctx, []string{commentID})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	return AggregateReactions(updated[commentID], userID), nil
}

// RemoveReaction validates the target comment/page ACL and emoji, idempotently removes
// the user's reaction, and returns the updated aggregated reactions for viewer userID.
func (s *Service) RemoveReaction(ctx context.Context, wsID, pageID, commentID, userID, emoji string) ([]ReactionGroup, error) {
	if !ids.IsValid(wsID) || !ids.IsValid(pageID) || !ids.IsValid(commentID) || !ids.IsValid(userID) {
		return nil, fmt.Errorf("%w: invalid ids", ErrInvalidComment)
	}
	cleanEmoji, err := validateEmoji(emoji)
	if err != nil {
		return nil, err
	}
	if err := s.verifyReactionTarget(ctx, wsID, pageID, commentID, userID); err != nil {
		return nil, err
	}

	if err := s.store.RemoveCommentReaction(ctx, commentID, userID, cleanEmoji); err != nil {
		return nil, mapStoreErr(err)
	}
	updated, err := s.store.ListCommentReactionsByCommentIDs(ctx, []string{commentID})
	if err != nil {
		return nil, mapStoreErr(err)
	}
	return AggregateReactions(updated[commentID], userID), nil
}

// AggregateReactions groups raw comment reaction rows by emoji in first-seen order,
// counting reactions per emoji and setting Reacted when viewerUserID reacted.
func AggregateReactions(rows []store.CommentReaction, viewerUserID string) []ReactionGroup {
	if len(rows) == 0 {
		return nil
	}
	groups := make([]ReactionGroup, 0, len(rows))
	idxByEmoji := make(map[string]int, len(rows))
	for _, r := range rows {
		emoji := strings.TrimSpace(r.Emoji)
		if emoji == "" {
			continue
		}
		idx, ok := idxByEmoji[emoji]
		if !ok {
			idx = len(groups)
			idxByEmoji[emoji] = idx
			groups = append(groups, ReactionGroup{Emoji: emoji})
		}
		groups[idx].Count++
		if viewerUserID != "" && r.UserID == viewerUserID {
			groups[idx].Reacted = true
		}
	}
	if len(groups) == 0 {
		return nil
	}
	return groups
}

func (s *Service) verifyReactionTarget(ctx context.Context, wsID, pageID, commentID, userID string) error {
	cm, err := s.store.GetComment(ctx, wsID, commentID)
	if err != nil {
		return mapStoreErr(err)
	}
	if cm.DeletedAt != nil || cm.PageID != pageID {
		return ErrNotFound
	}
	th, err := s.store.GetThread(ctx, wsID, cm.ThreadID)
	if err != nil {
		return mapStoreErr(err)
	}
	if th.PageID != pageID {
		return ErrNotFound
	}
	pg, err := s.store.GetPageByID(ctx, wsID, pageID)
	if err != nil {
		return mapStoreErr(err)
	}
	if pg.DeletedAt != nil {
		return ErrNotFound
	}
	if !s.canUserView(ctx, wsID, pageID, userID) {
		return ErrNotFound
	}
	return nil
}

func validateEmoji(raw string) (string, error) {
	emoji := strings.TrimSpace(raw)
	if emoji == "" || len(emoji) > MaxReactionEmojiBytes {
		return "", fmt.Errorf("%w: emoji must be 1..%d bytes", ErrInvalidEmoji, MaxReactionEmojiBytes)
	}
	if !utf8.ValidString(emoji) {
		return "", fmt.Errorf("%w: emoji must be valid UTF-8", ErrInvalidEmoji)
	}
	for _, r := range emoji {
		if r < 0x20 || r == 0x7f || unicode.IsSpace(r) {
			return "", fmt.Errorf("%w: emoji contains invalid whitespace or control characters", ErrInvalidEmoji)
		}
		switch r {
		case '<', '>', '&', '"', '\'':
			return "", fmt.Errorf("%w: emoji contains disallowed characters", ErrInvalidEmoji)
		}
	}
	return emoji, nil
}

// CountOpenThreads returns the count of unresolved threads on pageID.
func (s *Service) CountOpenThreads(ctx context.Context, wsID, pageID string) (int, error) {
	cnt, err := s.store.CountOpenThreadsByPage(ctx, wsID, pageID)
	return cnt, mapStoreErr(err)
}

// ListBacklinks returns referring pages to targetPageID filtered strictly by canView(sourcePageID).
func (s *Service) ListBacklinks(ctx context.Context, wsID, targetPageID string, canView func(pageID string) bool) ([]store.Backlink, error) {
	if canView == nil {
		return nil, nil
	}
	all, err := s.store.ListBacklinks(ctx, wsID, targetPageID)
	if err != nil {
		return nil, mapStoreErr(err)
	}
	out := make([]store.Backlink, 0, len(all))
	for _, bl := range all {
		if canView(bl.SourcePageID) {
			out = append(out, bl)
		}
	}
	return out, nil
}

func validateCommentSpans(spans []block.Span, rawText string) ([]block.Span, string, string, error) {
	if len(spans) == 0 && rawText != "" {
		spans = []block.Span{{T: block.SpanText, V: rawText}}
	}
	canon, err := block.CanonicalizeSpans(spans)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %v", ErrInvalidComment, err)
	}
	plain := block.PlainText(canon)
	if strings.TrimSpace(plain) == "" {
		return nil, "", "", ErrEmptyComment
	}
	encoded, err := json.Marshal(canon)
	if err != nil {
		return nil, "", "", fmt.Errorf("%w: %v", ErrInvalidComment, err)
	}
	return canon, string(encoded), plain, nil
}

func (s *Service) canUserView(ctx context.Context, wsID, pageID, userID string) bool {
	if s.CanView == nil {
		return true
	}
	return s.CanView(ctx, wsID, pageID, userID)
}

func (s *Service) enqueueMentions(ctx context.Context, wsID, pageID, blockID, actorID string, spans []block.Span, now time.Time) {
	mentions := block.ExtractMentions(spans)
	for _, uid := range mentions {
		if !s.canUserView(ctx, wsID, pageID, uid) {
			continue
		}
		payload, _ := json.Marshal(map[string]string{
			"page_id":  pageID,
			"block_id": blockID,
		})
		_, _ = s.store.InsertMentionNotification(ctx, store.MentionNotificationInput{
			WorkspaceID:     wsID,
			RecipientUserID: uid,
			ActorID:         actorID,
			PageID:          pageID,
			BlockID:         blockID,
			Payload:         string(payload),
			CreatedAt:       now,
		})
	}
}

func (s *Service) enqueueCommentNotifications(ctx context.Context, wsID, pageID, threadID, commentID, blockID, authorID, bodyText, kind string, spans []block.Span, includeParticipants bool, now time.Time) {
	s.enqueueMentions(ctx, wsID, pageID, blockID, authorID, spans, now)

	notified := map[string]bool{authorID: true}
	for _, uid := range block.ExtractMentions(spans) {
		if uid != "" {
			notified[uid] = true
		}
	}

	var recipients []string
	var staleWatchers []string
	addRecipient := func(uid string, isWatcher bool) {
		if uid == "" || notified[uid] {
			return
		}
		if !s.canUserView(ctx, wsID, pageID, uid) {
			if isWatcher {
				staleWatchers = append(staleWatchers, uid)
			}
			return
		}
		notified[uid] = true
		recipients = append(recipients, uid)
	}

	if includeParticipants && threadID != "" {
		if participants, perr := s.store.ListThreadParticipantIDs(ctx, wsID, threadID); perr == nil {
			for _, uid := range participants {
				addRecipient(uid, false)
			}
		}
	}
	if pg, gerr := s.store.GetPageByID(ctx, wsID, pageID); gerr == nil {
		addRecipient(pg.CreatedBy, false)
	}
	if watchers, werr := s.store.ListPageWatchers(ctx, wsID, pageID); werr == nil {
		for _, uid := range watchers {
			addRecipient(uid, true)
		}
	}
	if len(staleWatchers) > 0 {
		_ = s.store.DeletePageWatches(ctx, wsID, pageID, staleWatchers)
	}
	if len(recipients) == 0 {
		return
	}

	snippet := bodyText
	if len(snippet) > 140 {
		snippet = snippet[:140] + "…"
	}
	payloadBytes, _ := json.Marshal(map[string]string{
		"page_id":    pageID,
		"thread_id":  threadID,
		"comment_id": commentID,
		"snippet":    snippet,
		"kind":       kind,
	})
	for _, uid := range recipients {
		_, _ = s.store.InsertReplyNotification(ctx, store.ReplyNotificationInput{
			WorkspaceID:     wsID,
			RecipientUserID: uid,
			ActorID:         authorID,
			PageID:          pageID,
			ThreadID:        threadID,
			CommentID:       commentID,
			Payload:         string(payloadBytes),
			CreatedAt:       now,
		})
	}
}

func normalizeAnchor(raw string) (string, *ThreadAnchor, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" {
		return "{}", nil, nil
	}
	if !utf8.ValidString(trimmed) {
		return "", nil, fmt.Errorf("%w: anchor must be valid UTF-8", ErrInvalidAnchor)
	}
	if !strings.HasPrefix(trimmed, "{") || !json.Valid([]byte(trimmed)) {
		return "", nil, fmt.Errorf("%w: invalid anchor JSON", ErrInvalidAnchor)
	}
	var anchor ThreadAnchor
	if err := json.Unmarshal([]byte(trimmed), &anchor); err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalidAnchor, err)
	}
	if anchor.Start < 0 || anchor.End < anchor.Start {
		return "", nil, fmt.Errorf("%w: start must be >= 0 and end >= start", ErrInvalidAnchor)
	}
	anchor.Quote = truncateRunes(strings.TrimSpace(anchor.Quote), MaxAnchorQuoteRunes)
	anchor.Prefix = truncateRunes(strings.TrimSpace(anchor.Prefix), MaxAnchorContextRunes)
	anchor.Suffix = truncateRunes(strings.TrimSpace(anchor.Suffix), MaxAnchorContextRunes)
	if !utf8.ValidString(anchor.Quote) || !utf8.ValidString(anchor.Prefix) || !utf8.ValidString(anchor.Suffix) {
		return "", nil, fmt.Errorf("%w: anchor fields must be valid UTF-8", ErrInvalidAnchor)
	}
	if anchor.Quote == "" && anchor.Prefix == "" && anchor.Suffix == "" && anchor.Start == 0 && anchor.End == 0 {
		return "{}", nil, nil
	}
	encoded, err := json.Marshal(anchor)
	if err != nil {
		return "", nil, fmt.Errorf("%w: %v", ErrInvalidAnchor, err)
	}
	return string(encoded), &anchor, nil
}

func parseThreadAnchor(raw string) *ThreadAnchor {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "{}" || !strings.HasPrefix(trimmed, "{") {
		return nil
	}
	var anchor ThreadAnchor
	if err := json.Unmarshal([]byte(trimmed), &anchor); err != nil {
		return nil
	}
	anchor.Quote = strings.TrimSpace(anchor.Quote)
	anchor.Prefix = strings.TrimSpace(anchor.Prefix)
	anchor.Suffix = strings.TrimSpace(anchor.Suffix)
	if anchor.Quote == "" && anchor.Prefix == "" && anchor.Suffix == "" && anchor.Start == 0 && anchor.End == 0 {
		return nil
	}
	return &anchor
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 || s == "" {
		return ""
	}
	if utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes])
}

func truncateQuote(s string, maxRunes int) string {
	if maxRunes <= 1 || s == "" {
		return s
	}
	runes := []rune(s)
	if len(runes) <= maxRunes {
		return s
	}
	return strings.TrimSpace(string(runes[:maxRunes-1])) + "…"
}

func toThreadView(th store.Thread, orphaned bool, rxByComment map[string][]store.CommentReaction, viewerUserID string) ThreadView {
	anchorData := parseThreadAnchor(th.Anchor)
	var anchorLabel string
	if th.BlockID != nil && *th.BlockID != "" {
		if orphaned {
			anchorLabel = "anchor removed"
		} else if anchorData != nil && anchorData.Quote != "" {
			anchorLabel = fmt.Sprintf("“%s”", truncateQuote(anchorData.Quote, MaxAnchorLabelQuoteRunes))
		} else {
			anchorLabel = "block " + *th.BlockID
		}
	}
	comments := make([]CommentView, len(th.Comments))
	for i, c := range th.Comments {
		var reactions []ReactionGroup
		if c.DeletedAt == nil && len(rxByComment) > 0 {
			reactions = AggregateReactions(rxByComment[c.ID], viewerUserID)
		}
		comments[i] = toCommentView(c, reactions)
	}
	return ThreadView{
		ID:          th.ID,
		WorkspaceID: th.WorkspaceID,
		PageID:      th.PageID,
		BlockID:     th.BlockID,
		Anchor:      th.Anchor,
		AnchorData:  anchorData,
		AnchorLabel: anchorLabel,
		Orphaned:    orphaned,
		Status:      th.Status,
		ResolvedBy:  th.ResolvedBy,
		ResolvedAt:  th.ResolvedAt,
		CreatedBy:   th.CreatedBy,
		CreatedAt:   th.CreatedAt,
		UpdatedAt:   th.UpdatedAt,
		Comments:    comments,
	}
}

func toCommentView(c store.Comment, reactions []ReactionGroup) CommentView {
	isDeleted := c.DeletedAt != nil
	var spans []block.Span
	bodyText := c.BodyText
	if isDeleted {
		bodyText = "deleted"
		spans = []block.Span{}
		reactions = nil
	} else {
		_ = json.Unmarshal([]byte(c.Body), &spans)
		if spans == nil {
			spans = []block.Span{}
		}
	}
	return CommentView{
		ID:          c.ID,
		WorkspaceID: c.WorkspaceID,
		ThreadID:    c.ThreadID,
		PageID:      c.PageID,
		AuthorID:    c.AuthorID,
		AuthorName:  c.AuthorName,
		AuthorColor: c.AuthorColor,
		Spans:       spans,
		BodyText:    bodyText,
		IsDeleted:   isDeleted,
		Reactions:   reactions,
		ClientOpID:  c.ClientOpID,
		CreatedAt:   c.CreatedAt,
		EditedAt:    c.EditedAt,
		DeletedAt:   c.DeletedAt,
	}
}

func derefStr(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}
