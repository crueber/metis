package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"sort"
	"time"
)

// ActiveLeaseRecord is a lightweight active block lease loaded with the page render bundle.
type ActiveLeaseRecord struct {
	ID         string
	BlockID    string
	Field      string
	HolderID   string
	HolderName string
	ExpiresAt  time.Time
}

// PageRenderBundle holds all auxiliary page render data loaded in a single SQL query.
type PageRenderBundle struct {
	Blocks           []Block
	HasMore          bool
	TotalBlocks      int
	FavoriteIDs      map[string]time.Time
	RecentStates     []RecentPageState
	UnreadCount      int
	Threads          []Thread
	Comments         []Comment
	CommentReactions map[string][]CommentReaction
	Backlinks        []Backlink
	PageACLs         []PageACL
	ShareLinks       []ShareLink
	Members          []WorkspaceMember
	Leases           []ActiveLeaseRecord
}

// RecentPageState is a lightweight user_page_state entry resolved against prefetched sidebar pages.
type RecentPageState struct {
	PageID       string
	LastOpenedAt time.Time
}

// LoadPageRenderBundle fetches blocks (+ total count), user favorites/recents, unread notifications,
// threads/comments, backlinks, and (when includeShare is true) share modal data in ONE SQL query
// on SQLite, or clean ANSI SQL queries on PostgreSQL.
func (s *Store) LoadPageRenderBundle(ctx context.Context, workspaceID, userID, pageID string, blockLimit int, includeShare bool, now time.Time) (PageRenderBundle, error) {
	if blockLimit <= 0 {
		blockLimit = 500
	}
	if now.IsZero() {
		now = time.Now().UTC()
	}
	if s.isPostgres() {
		return s.loadPageRenderBundlePostgres(ctx, workspaceID, userID, pageID, blockLimit, includeShare, now)
	}
	nowStr := formatTime(now)
	shareFlag := 0
	if includeShare {
		shareFlag = 1
	}

	const q = `
		SELECT 'blk' AS kind,
			json_object(
				'id', b.id, 'workspace_id', b.workspace_id, 'page_id', b.page_id,
				'parent_block_id', b.parent_block_id, 'type', b.type, 'props', b.props,
				'plain_text', b.plain_text, 'order_key', b.order_key, 'depth', b.depth,
				'version', b.version, 'created_by', b.created_by, 'updated_by', b.updated_by,
				'created_at', b.created_at, 'updated_at', b.updated_at,
				'total', b.total_cnt
			) AS payload
		FROM (
			SELECT id, workspace_id, page_id, parent_block_id, type, props, plain_text,
				order_key, depth, version, created_by, updated_by, created_at, updated_at,
				COUNT(*) OVER () AS total_cnt
			FROM block
			WHERE page_id = ? AND deleted_at IS NULL
			ORDER BY depth ASC, parent_block_id ASC, order_key ASC, id ASC
			LIMIT ?
		) b
		UNION ALL
		SELECT 'ups',
			json_object('page_id', ups.page_id, 'last_opened_at', ups.last_opened_at, 'favorited_at', ups.favorited_at)
		FROM user_page_state ups
		WHERE ups.workspace_id = ? AND ups.user_id = ?
		  AND (ups.favorited_at IS NOT NULL OR ups.last_opened_at IS NOT NULL)
		UNION ALL
		SELECT 'unread',
			json_object('cnt', COUNT(*))
		FROM notification n
		LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
		WHERE n.workspace_id = ? AND n.user_id = ? AND n.read_at IS NULL
		  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL))
		UNION ALL
		SELECT 'thread',
			json_object(
				'id', t.id, 'workspace_id', t.workspace_id, 'page_id', t.page_id,
				'block_id', t.block_id, 'anchor', t.anchor, 'status', t.status,
				'resolved_by', t.resolved_by, 'resolved_at', t.resolved_at,
				'created_by', t.created_by, 'created_at', t.created_at, 'updated_at', t.updated_at
			)
		FROM thread t
		WHERE t.workspace_id = ? AND t.page_id = ? AND t.deleted_at IS NULL
		UNION ALL
		SELECT 'comment',
			json_object(
				'id', c.id, 'workspace_id', c.workspace_id, 'thread_id', c.thread_id,
				'page_id', c.page_id, 'author_id', c.author_id,
				'author_name', COALESCE(u.display_name, 'Member'),
				'author_color', COALESCE(u.avatar_color, 'av-l'),
				'body', c.body, 'body_text', c.body_text, 'client_op_id', c.client_op_id,
				'created_at', c.created_at, 'edited_at', c.edited_at, 'deleted_at', c.deleted_at
			)
		FROM comment c
		LEFT JOIN app_user u ON u.id = c.author_id
		WHERE c.workspace_id = ? AND c.page_id = ?
		UNION ALL
		SELECT 'backlink',
			json_object(
				'source_page_id', pl.source_page_id, 'source_title', p.title, 'source_slug', p.slug,
				'block_id', COALESCE(pl.block_id, ''), 'snippet', COALESCE(b.plain_text, ''),
				'created_at', pl.created_at
			)
		FROM page_link pl
		JOIN page p ON p.workspace_id = pl.workspace_id AND p.id = pl.source_page_id
		LEFT JOIN block b ON b.id = pl.block_id AND b.deleted_at IS NULL
		WHERE pl.workspace_id = ? AND pl.target_page_id = ? AND p.deleted_at IS NULL
		UNION ALL
		SELECT 'acl',
			json_object(
				'id', pa.id, 'workspace_id', pa.workspace_id, 'page_id', pa.page_id,
				'user_id', pa.user_id, 'role', pa.role, 'created_by', pa.created_by,
				'user_email', u.email, 'user_display_name', u.display_name, 'user_avatar_color', u.avatar_color,
				'created_at', pa.created_at, 'updated_at', pa.updated_at
			)
		FROM page_acl pa
		JOIN app_user u ON u.id = pa.user_id
		WHERE ? = 1 AND pa.workspace_id = ? AND pa.page_id = ?
		UNION ALL
		SELECT 'share_link',
			json_object(
				'id', sl.id, 'workspace_id', sl.workspace_id, 'page_id', sl.page_id,
				'kind', sl.kind, 'slug', sl.slug, 'token_hash', sl.token_hash, 'role', sl.role,
				'password_hash', sl.password_hash, 'allow_index', sl.allow_index,
				'max_uses', sl.max_uses, 'use_count', sl.use_count,
				'expires_at', sl.expires_at, 'revoked_at', sl.revoked_at,
				'created_by', sl.created_by, 'created_at', sl.created_at, 'last_used_at', sl.last_used_at
			)
		FROM share_link sl
		WHERE ? = 1 AND sl.workspace_id = ? AND sl.page_id = ?
		UNION ALL
		SELECT 'member',
			json_object(
				'membership_id', m.id, 'workspace_id', m.workspace_id, 'user_id', m.user_id,
				'email', u.email, 'display_name', u.display_name, 'avatar_color', u.avatar_color,
				'role', m.role, 'created_at', m.created_at, 'updated_at', m.updated_at
			)
		FROM membership m
		JOIN app_user u ON u.id = m.user_id
		WHERE ? = 1 AND m.workspace_id = ? AND u.deactivated_at IS NULL
		UNION ALL
		SELECT 'lease',
			json_object(
				'id', l.id, 'block_id', l.block_id, 'field', l.field,
				'holder_id', l.holder_id, 'holder_name', COALESCE(u.display_name, ''),
				'expires_at', l.expires_at
			)
		FROM lease l
		LEFT JOIN app_user u ON u.id = l.holder_id
		WHERE l.page_id = ? AND l.expires_at > ?
		UNION ALL
		SELECT 'reaction',
			json_object(
				'id', cr.id, 'workspace_id', cr.workspace_id, 'page_id', cr.page_id,
				'comment_id', cr.comment_id, 'user_id', cr.user_id,
				'user_name', COALESCE(u.display_name, ''),
				'emoji', cr.emoji, 'created_at', cr.created_at
			)
		FROM comment_reaction cr
		LEFT JOIN app_user u ON u.id = cr.user_id
		WHERE cr.workspace_id = ? AND cr.page_id = ?;`

	rows, err := s.reader.QueryContext(ctx, q,
		pageID, blockLimit+1,
		workspaceID, userID,
		workspaceID, userID,
		workspaceID, pageID,
		workspaceID, pageID,
		workspaceID, pageID,
		shareFlag, workspaceID, pageID,
		shareFlag, workspaceID, pageID,
		shareFlag, workspaceID,
		pageID, nowStr,
		workspaceID, pageID,
	)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer rows.Close()

	bundle := PageRenderBundle{
		FavoriteIDs:      make(map[string]time.Time),
		CommentReactions: make(map[string][]CommentReaction),
	}

	for rows.Next() {
		var kind, payload string
		if err := rows.Scan(&kind, &payload); err != nil {
			return PageRenderBundle{}, err
		}
		switch kind {
		case "blk":
			var rec struct {
				ID            string  `json:"id"`
				WorkspaceID   string  `json:"workspace_id"`
				PageID        string  `json:"page_id"`
				ParentBlockID *string `json:"parent_block_id"`
				Type          string  `json:"type"`
				Props         string  `json:"props"`
				PlainText     string  `json:"plain_text"`
				OrderKey      string  `json:"order_key"`
				Depth         int     `json:"depth"`
				Version       int64   `json:"version"`
				CreatedBy     string  `json:"created_by"`
				UpdatedBy     string  `json:"updated_by"`
				CreatedAt     string  `json:"created_at"`
				UpdatedAt     string  `json:"updated_at"`
				Total         int     `json:"total"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err != nil {
				return PageRenderBundle{}, err
			}
			b := Block{
				ID:            rec.ID,
				WorkspaceID:   rec.WorkspaceID,
				PageID:        rec.PageID,
				ParentBlockID: rec.ParentBlockID,
				Type:          rec.Type,
				Props:         rec.Props,
				PlainText:     rec.PlainText,
				OrderKey:      rec.OrderKey,
				Depth:         rec.Depth,
				Version:       rec.Version,
				CreatedBy:     rec.CreatedBy,
				UpdatedBy:     rec.UpdatedBy,
			}
			if t, perr := parseTime(rec.CreatedAt); perr == nil {
				b.CreatedAt = t
			}
			if t, perr := parseTime(rec.UpdatedAt); perr == nil {
				b.UpdatedAt = t
			}
			bundle.Blocks = append(bundle.Blocks, b)
			if rec.Total > bundle.TotalBlocks {
				bundle.TotalBlocks = rec.Total
			}
		case "ups":
			var rec struct {
				PageID       string  `json:"page_id"`
				LastOpenedAt *string `json:"last_opened_at"`
				FavoritedAt  *string `json:"favorited_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil && rec.PageID != "" {
				if rec.FavoritedAt != nil {
					if t, perr := parseTime(*rec.FavoritedAt); perr == nil {
						bundle.FavoriteIDs[rec.PageID] = t
					}
				}
				if rec.LastOpenedAt != nil {
					if t, perr := parseTime(*rec.LastOpenedAt); perr == nil {
						bundle.RecentStates = append(bundle.RecentStates, RecentPageState{
							PageID:       rec.PageID,
							LastOpenedAt: t,
						})
					}
				}
			}
		case "unread":
			var rec struct {
				Cnt int `json:"cnt"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				bundle.UnreadCount = rec.Cnt
			}
		case "thread":
			var rec struct {
				ID          string  `json:"id"`
				WorkspaceID string  `json:"workspace_id"`
				PageID      string  `json:"page_id"`
				BlockID     *string `json:"block_id"`
				Anchor      string  `json:"anchor"`
				Status      string  `json:"status"`
				ResolvedBy  *string `json:"resolved_by"`
				ResolvedAt  *string `json:"resolved_at"`
				CreatedBy   string  `json:"created_by"`
				CreatedAt   string  `json:"created_at"`
				UpdatedAt   string  `json:"updated_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				th := Thread{
					ID:          rec.ID,
					WorkspaceID: rec.WorkspaceID,
					PageID:      rec.PageID,
					BlockID:     rec.BlockID,
					Anchor:      rec.Anchor,
					Status:      rec.Status,
					ResolvedBy:  rec.ResolvedBy,
					CreatedBy:   rec.CreatedBy,
				}
				if rec.ResolvedAt != nil {
					if t, perr := parseTime(*rec.ResolvedAt); perr == nil {
						th.ResolvedAt = &t
					}
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					th.CreatedAt = t
				}
				if t, perr := parseTime(rec.UpdatedAt); perr == nil {
					th.UpdatedAt = t
				}
				bundle.Threads = append(bundle.Threads, th)
			}
		case "comment":
			var rec struct {
				ID          string  `json:"id"`
				WorkspaceID string  `json:"workspace_id"`
				ThreadID    string  `json:"thread_id"`
				PageID      string  `json:"page_id"`
				AuthorID    string  `json:"author_id"`
				AuthorName  string  `json:"author_name"`
				AuthorColor string  `json:"author_color"`
				Body        string  `json:"body"`
				BodyText    string  `json:"body_text"`
				ClientOpID  *string `json:"client_op_id"`
				CreatedAt   string  `json:"created_at"`
				EditedAt    *string `json:"edited_at"`
				DeletedAt   *string `json:"deleted_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				cm := Comment{
					ID:          rec.ID,
					WorkspaceID: rec.WorkspaceID,
					ThreadID:    rec.ThreadID,
					PageID:      rec.PageID,
					AuthorID:    rec.AuthorID,
					AuthorName:  rec.AuthorName,
					AuthorColor: rec.AuthorColor,
					Body:        rec.Body,
					BodyText:    rec.BodyText,
					ClientOpID:  rec.ClientOpID,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					cm.CreatedAt = t
				}
				if rec.EditedAt != nil {
					if t, perr := parseTime(*rec.EditedAt); perr == nil {
						cm.EditedAt = &t
					}
				}
				if rec.DeletedAt != nil {
					if t, perr := parseTime(*rec.DeletedAt); perr == nil {
						cm.DeletedAt = &t
					}
				}
				bundle.Comments = append(bundle.Comments, cm)
			}
		case "backlink":
			var rec struct {
				SourcePageID string `json:"source_page_id"`
				SourceTitle  string `json:"source_title"`
				SourceSlug   string `json:"source_slug"`
				BlockID      string `json:"block_id"`
				Snippet      string `json:"snippet"`
				CreatedAt    string `json:"created_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				bl := Backlink{
					SourcePageID: rec.SourcePageID,
					SourceTitle:  rec.SourceTitle,
					SourceSlug:   rec.SourceSlug,
					BlockID:      rec.BlockID,
					Snippet:      rec.Snippet,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					bl.UpdatedAt = t
				}
				bundle.Backlinks = append(bundle.Backlinks, bl)
			}
		case "acl":
			var rec struct {
				ID              string  `json:"id"`
				WorkspaceID     string  `json:"workspace_id"`
				PageID          string  `json:"page_id"`
				UserID          string  `json:"user_id"`
				Role            string  `json:"role"`
				CreatedBy       *string `json:"created_by"`
				UserEmail       string  `json:"user_email"`
				UserDisplayName string  `json:"user_display_name"`
				UserAvatarColor string  `json:"user_avatar_color"`
				CreatedAt       string  `json:"created_at"`
				UpdatedAt       string  `json:"updated_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				g := PageACL{
					ID:              rec.ID,
					WorkspaceID:     rec.WorkspaceID,
					PageID:          rec.PageID,
					UserID:          rec.UserID,
					Role:            rec.Role,
					CreatedBy:       rec.CreatedBy,
					UserEmail:       rec.UserEmail,
					UserDisplayName: rec.UserDisplayName,
					UserAvatarColor: rec.UserAvatarColor,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					g.CreatedAt = t
				}
				if t, perr := parseTime(rec.UpdatedAt); perr == nil {
					g.UpdatedAt = t
				}
				bundle.PageACLs = append(bundle.PageACLs, g)
			}
		case "share_link":
			var rec struct {
				ID           string  `json:"id"`
				WorkspaceID  string  `json:"workspace_id"`
				PageID       *string `json:"page_id"`
				Kind         string  `json:"kind"`
				Slug         string  `json:"slug"`
				TokenHash    *string `json:"token_hash"`
				Role         string  `json:"role"`
				PasswordHash *string `json:"password_hash"`
				AllowIndex   int     `json:"allow_index"`
				MaxUses      *int    `json:"max_uses"`
				UseCount     int     `json:"use_count"`
				ExpiresAt    *string `json:"expires_at"`
				RevokedAt    *string `json:"revoked_at"`
				CreatedBy    string  `json:"created_by"`
				CreatedAt    string  `json:"created_at"`
				LastUsedAt   *string `json:"last_used_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				sl := ShareLink{
					ID:           rec.ID,
					WorkspaceID:  rec.WorkspaceID,
					PageID:       rec.PageID,
					Kind:         rec.Kind,
					Slug:         rec.Slug,
					TokenHash:    rec.TokenHash,
					Role:         rec.Role,
					PasswordHash: rec.PasswordHash,
					AllowIndex:   rec.AllowIndex == 1,
					MaxUses:      rec.MaxUses,
					UseCount:     rec.UseCount,
					CreatedBy:    rec.CreatedBy,
				}
				if rec.ExpiresAt != nil {
					if t, perr := parseTime(*rec.ExpiresAt); perr == nil {
						sl.ExpiresAt = &t
					}
				}
				if rec.RevokedAt != nil {
					if t, perr := parseTime(*rec.RevokedAt); perr == nil {
						sl.RevokedAt = &t
					}
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					sl.CreatedAt = t
				}
				if rec.LastUsedAt != nil {
					if t, perr := parseTime(*rec.LastUsedAt); perr == nil {
						sl.LastUsedAt = &t
					}
				}
				bundle.ShareLinks = append(bundle.ShareLinks, sl)
			}
		case "member":
			var rec struct {
				MembershipID string `json:"membership_id"`
				WorkspaceID  string `json:"workspace_id"`
				UserID       string `json:"user_id"`
				Email        string `json:"email"`
				DisplayName  string `json:"display_name"`
				AvatarColor  string `json:"avatar_color"`
				Role         string `json:"role"`
				CreatedAt    string `json:"created_at"`
				UpdatedAt    string `json:"updated_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				m := WorkspaceMember{
					MembershipID: rec.MembershipID,
					WorkspaceID:  rec.WorkspaceID,
					UserID:       rec.UserID,
					Email:        rec.Email,
					DisplayName:  rec.DisplayName,
					AvatarColor:  rec.AvatarColor,
					Role:         rec.Role,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					m.CreatedAt = t
				}
				if t, perr := parseTime(rec.UpdatedAt); perr == nil {
					m.UpdatedAt = t
				}
				bundle.Members = append(bundle.Members, m)
			}
		case "lease":
			var rec struct {
				ID         string `json:"id"`
				BlockID    string `json:"block_id"`
				Field      string `json:"field"`
				HolderID   string `json:"holder_id"`
				HolderName string `json:"holder_name"`
				ExpiresAt  string `json:"expires_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil {
				lr := ActiveLeaseRecord{
					ID:         rec.ID,
					BlockID:    rec.BlockID,
					Field:      rec.Field,
					HolderID:   rec.HolderID,
					HolderName: rec.HolderName,
				}
				if t, perr := parseTime(rec.ExpiresAt); perr == nil {
					lr.ExpiresAt = t
				}
				bundle.Leases = append(bundle.Leases, lr)
			}
		case "reaction":
			var rec struct {
				ID          string `json:"id"`
				WorkspaceID string `json:"workspace_id"`
				PageID      string `json:"page_id"`
				CommentID   string `json:"comment_id"`
				UserID      string `json:"user_id"`
				UserName    string `json:"user_name"`
				Emoji       string `json:"emoji"`
				CreatedAt   string `json:"created_at"`
			}
			if err := json.Unmarshal([]byte(payload), &rec); err == nil && rec.CommentID != "" {
				r := CommentReaction{
					ID:          rec.ID,
					WorkspaceID: rec.WorkspaceID,
					PageID:      rec.PageID,
					CommentID:   rec.CommentID,
					UserID:      rec.UserID,
					UserName:    rec.UserName,
					Emoji:       rec.Emoji,
				}
				if t, perr := parseTime(rec.CreatedAt); perr == nil {
					r.CreatedAt = t
				}
				bundle.CommentReactions[r.CommentID] = append(bundle.CommentReactions[r.CommentID], r)
			}
		}
	}
	if err := rows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	finalizePageRenderBundle(&bundle, blockLimit)
	return bundle, nil
}

func finalizePageRenderBundle(bundle *PageRenderBundle, blockLimit int) {
	if len(bundle.Blocks) > blockLimit {
		bundle.HasMore = true
		bundle.Blocks = bundle.Blocks[:blockLimit]
	}
	if bundle.TotalBlocks < len(bundle.Blocks) {
		bundle.TotalBlocks = len(bundle.Blocks)
	}

	sort.Slice(bundle.RecentStates, func(i, j int) bool {
		return bundle.RecentStates[i].LastOpenedAt.After(bundle.RecentStates[j].LastOpenedAt)
	})
	sort.Slice(bundle.Threads, func(i, j int) bool {
		if bundle.Threads[i].Status != bundle.Threads[j].Status {
			return bundle.Threads[i].Status == "open"
		}
		if bundle.Threads[i].CreatedAt.Equal(bundle.Threads[j].CreatedAt) {
			return bundle.Threads[i].ID < bundle.Threads[j].ID
		}
		return bundle.Threads[i].CreatedAt.Before(bundle.Threads[j].CreatedAt)
	})
	sort.Slice(bundle.Comments, func(i, j int) bool {
		if bundle.Comments[i].CreatedAt.Equal(bundle.Comments[j].CreatedAt) {
			return bundle.Comments[i].ID < bundle.Comments[j].ID
		}
		return bundle.Comments[i].CreatedAt.Before(bundle.Comments[j].CreatedAt)
	})
	sort.Slice(bundle.Backlinks, func(i, j int) bool {
		if bundle.Backlinks[i].UpdatedAt.Equal(bundle.Backlinks[j].UpdatedAt) {
			return bundle.Backlinks[i].SourcePageID < bundle.Backlinks[j].SourcePageID
		}
		return bundle.Backlinks[i].UpdatedAt.After(bundle.Backlinks[j].UpdatedAt)
	})
	sort.Slice(bundle.ShareLinks, func(i, j int) bool {
		return bundle.ShareLinks[i].CreatedAt.After(bundle.ShareLinks[j].CreatedAt)
	})
	for cid, reactions := range bundle.CommentReactions {
		sort.Slice(reactions, func(i, j int) bool {
			if reactions[i].CreatedAt.Equal(reactions[j].CreatedAt) {
				return reactions[i].ID < reactions[j].ID
			}
			return reactions[i].CreatedAt.Before(reactions[j].CreatedAt)
		})
		bundle.CommentReactions[cid] = reactions
	}
}

func (s *Store) loadPageRenderBundlePostgres(ctx context.Context, workspaceID, userID, pageID string, blockLimit int, includeShare bool, now time.Time) (PageRenderBundle, error) {
	bundle := PageRenderBundle{
		FavoriteIDs:      make(map[string]time.Time),
		CommentReactions: make(map[string][]CommentReaction),
	}

	blkRows, err := s.reader.QueryContext(ctx, `
		SELECT id, workspace_id, page_id, parent_block_id, type, props::text, plain_text,
			order_key, depth, version, created_by, updated_by, created_at, updated_at,
			COUNT(*) OVER () AS total_cnt
		FROM block
		WHERE page_id = ? AND deleted_at IS NULL
		ORDER BY depth ASC, parent_block_id ASC NULLS FIRST, order_key ASC, id ASC
		LIMIT ?;`, pageID, blockLimit+1)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer blkRows.Close()
	for blkRows.Next() {
		var b Block
		var parentID sql.NullString
		var createdAt, updatedAt SQLTime
		var total int
		if err := blkRows.Scan(
			&b.ID, &b.WorkspaceID, &b.PageID, &parentID, &b.Type, &b.Props, &b.PlainText,
			&b.OrderKey, &b.Depth, &b.Version, &b.CreatedBy, &b.UpdatedBy, &createdAt, &updatedAt,
			&total,
		); err != nil {
			return PageRenderBundle{}, err
		}
		if parentID.Valid {
			v := parentID.String
			b.ParentBlockID = &v
		}
		b.CreatedAt = createdAt.Time()
		b.UpdatedAt = updatedAt.Time()
		bundle.Blocks = append(bundle.Blocks, b)
		if total > bundle.TotalBlocks {
			bundle.TotalBlocks = total
		}
	}
	if err := blkRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	upsRows, err := s.reader.QueryContext(ctx, `
		SELECT page_id, last_opened_at, favorited_at
		FROM user_page_state
		WHERE workspace_id = ? AND user_id = ?
			AND (favorited_at IS NOT NULL OR last_opened_at IS NOT NULL);`, workspaceID, userID)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer upsRows.Close()
	for upsRows.Next() {
		var pID string
		var lastOpened, favorited SQLNullTime
		if err := upsRows.Scan(&pID, &lastOpened, &favorited); err != nil {
			return PageRenderBundle{}, err
		}
		if pID == "" {
			continue
		}
		if favorited.Valid {
			bundle.FavoriteIDs[pID] = favorited.Time
		}
		if lastOpened.Valid {
			bundle.RecentStates = append(bundle.RecentStates, RecentPageState{
				PageID:       pID,
				LastOpenedAt: lastOpened.Time,
			})
		}
	}
	if err := upsRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	if err := s.reader.QueryRowContext(ctx, `
		SELECT COUNT(*)
		FROM notification n
		LEFT JOIN page p ON p.id = n.page_id AND p.workspace_id = n.workspace_id
		WHERE n.workspace_id = ? AND n.user_id = ? AND n.read_at IS NULL
		  AND (n.page_id IS NULL OR (p.id IS NOT NULL AND p.deleted_at IS NULL));`, workspaceID, userID).Scan(&bundle.UnreadCount); err != nil {
		return PageRenderBundle{}, err
	}

	thRows, err := s.reader.QueryContext(ctx, `
		SELECT id, workspace_id, page_id, block_id, anchor::text, status,
			resolved_by, resolved_at, created_by, created_at, updated_at
		FROM thread
		WHERE workspace_id = ? AND page_id = ? AND deleted_at IS NULL;`, workspaceID, pageID)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer thRows.Close()
	for thRows.Next() {
		var th Thread
		var blockID, resolvedBy sql.NullString
		var resolvedAt SQLNullTime
		var createdAt, updatedAt SQLTime
		if err := thRows.Scan(
			&th.ID, &th.WorkspaceID, &th.PageID, &blockID, &th.Anchor, &th.Status,
			&resolvedBy, &resolvedAt, &th.CreatedBy, &createdAt, &updatedAt,
		); err != nil {
			return PageRenderBundle{}, err
		}
		if blockID.Valid {
			v := blockID.String
			th.BlockID = &v
		}
		if resolvedBy.Valid {
			v := resolvedBy.String
			th.ResolvedBy = &v
		}
		th.ResolvedAt = resolvedAt.Ptr()
		th.CreatedAt = createdAt.Time()
		th.UpdatedAt = updatedAt.Time()
		bundle.Threads = append(bundle.Threads, th)
	}
	if err := thRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	cmRows, err := s.reader.QueryContext(ctx, `
		SELECT c.id, c.workspace_id, c.thread_id, c.page_id, c.author_id,
			COALESCE(u.display_name, 'Member'), COALESCE(u.avatar_color, 'av-l'),
			c.body::text, c.body_text, c.client_op_id, c.created_at, c.edited_at, c.deleted_at
		FROM comment c
		LEFT JOIN app_user u ON u.id = c.author_id
		WHERE c.workspace_id = ? AND c.page_id = ?;`, workspaceID, pageID)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer cmRows.Close()
	for cmRows.Next() {
		var cm Comment
		var clientOpID sql.NullString
		var createdAt SQLTime
		var editedAt, deletedAt SQLNullTime
		if err := cmRows.Scan(
			&cm.ID, &cm.WorkspaceID, &cm.ThreadID, &cm.PageID, &cm.AuthorID,
			&cm.AuthorName, &cm.AuthorColor, &cm.Body, &cm.BodyText, &clientOpID,
			&createdAt, &editedAt, &deletedAt,
		); err != nil {
			return PageRenderBundle{}, err
		}
		if clientOpID.Valid {
			v := clientOpID.String
			cm.ClientOpID = &v
		}
		cm.CreatedAt = createdAt.Time()
		cm.EditedAt = editedAt.Ptr()
		cm.DeletedAt = deletedAt.Ptr()
		bundle.Comments = append(bundle.Comments, cm)
	}
	if err := cmRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	blRows, err := s.reader.QueryContext(ctx, `
		SELECT pl.source_page_id, p.title, p.slug,
			COALESCE(pl.block_id::text, ''), COALESCE(b.plain_text, ''), pl.created_at
		FROM page_link pl
		JOIN page p ON p.workspace_id = pl.workspace_id AND p.id = pl.source_page_id
		LEFT JOIN block b ON b.id = pl.block_id AND b.deleted_at IS NULL
		WHERE pl.workspace_id = ? AND pl.target_page_id = ? AND p.deleted_at IS NULL;`, workspaceID, pageID)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer blRows.Close()
	for blRows.Next() {
		var bl Backlink
		var createdAt SQLTime
		if err := blRows.Scan(&bl.SourcePageID, &bl.SourceTitle, &bl.SourceSlug, &bl.BlockID, &bl.Snippet, &createdAt); err != nil {
			return PageRenderBundle{}, err
		}
		bl.UpdatedAt = createdAt.Time()
		bundle.Backlinks = append(bundle.Backlinks, bl)
	}
	if err := blRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	if includeShare {
		aclRows, err := s.reader.QueryContext(ctx, `
			SELECT pa.id, pa.workspace_id, pa.page_id, pa.user_id, pa.role, pa.created_by,
				u.email, u.display_name, u.avatar_color, pa.created_at, pa.updated_at
			FROM page_acl pa
			JOIN app_user u ON u.id = pa.user_id
			WHERE pa.workspace_id = ? AND pa.page_id = ?;`, workspaceID, pageID)
		if err != nil {
			return PageRenderBundle{}, err
		}
		defer aclRows.Close()
		for aclRows.Next() {
			var g PageACL
			var createdBy sql.NullString
			var createdAt, updatedAt SQLTime
			if err := aclRows.Scan(
				&g.ID, &g.WorkspaceID, &g.PageID, &g.UserID, &g.Role, &createdBy,
				&g.UserEmail, &g.UserDisplayName, &g.UserAvatarColor, &createdAt, &updatedAt,
			); err != nil {
				return PageRenderBundle{}, err
			}
			if createdBy.Valid {
				v := createdBy.String
				g.CreatedBy = &v
			}
			g.CreatedAt = createdAt.Time()
			g.UpdatedAt = updatedAt.Time()
			bundle.PageACLs = append(bundle.PageACLs, g)
		}
		if err := aclRows.Err(); err != nil {
			return PageRenderBundle{}, err
		}

		slRows, err := s.reader.QueryContext(ctx, `
			SELECT sl.id, sl.workspace_id, sl.page_id, sl.kind, sl.slug, sl.token_hash, sl.role,
				sl.password_hash, sl.allow_index, sl.max_uses, sl.use_count,
				sl.expires_at, sl.revoked_at, sl.created_by, sl.created_at, sl.last_used_at
			FROM share_link sl
			WHERE sl.workspace_id = ? AND sl.page_id = ?;`, workspaceID, pageID)
		if err != nil {
			return PageRenderBundle{}, err
		}
		defer slRows.Close()
		for slRows.Next() {
			var sl ShareLink
			var pID, tokenHash, pwHash sql.NullString
			var allowIndex SQLBool
			var maxUses sql.NullInt64
			var expiresAt, revokedAt, lastUsedAt SQLNullTime
			var createdAt SQLTime
			if err := slRows.Scan(
				&sl.ID, &sl.WorkspaceID, &pID, &sl.Kind, &sl.Slug, &tokenHash, &sl.Role,
				&pwHash, &allowIndex, &maxUses, &sl.UseCount,
				&expiresAt, &revokedAt, &sl.CreatedBy, &createdAt, &lastUsedAt,
			); err != nil {
				return PageRenderBundle{}, err
			}
			if pID.Valid {
				v := pID.String
				sl.PageID = &v
			}
			if tokenHash.Valid {
				v := tokenHash.String
				sl.TokenHash = &v
			}
			if pwHash.Valid {
				v := pwHash.String
				sl.PasswordHash = &v
			}
			sl.AllowIndex = bool(allowIndex)
			if maxUses.Valid {
				v := int(maxUses.Int64)
				sl.MaxUses = &v
			}
			sl.ExpiresAt = expiresAt.Ptr()
			sl.RevokedAt = revokedAt.Ptr()
			sl.CreatedAt = createdAt.Time()
			sl.LastUsedAt = lastUsedAt.Ptr()
			bundle.ShareLinks = append(bundle.ShareLinks, sl)
		}
		if err := slRows.Err(); err != nil {
			return PageRenderBundle{}, err
		}

		memRows, err := s.reader.QueryContext(ctx, `
			SELECT m.id, m.workspace_id, m.user_id, u.email, u.display_name, u.avatar_color,
				m.role, m.created_at, m.updated_at
			FROM membership m
			JOIN app_user u ON u.id = m.user_id
			WHERE m.workspace_id = ? AND u.deactivated_at IS NULL;`, workspaceID)
		if err != nil {
			return PageRenderBundle{}, err
		}
		defer memRows.Close()
		for memRows.Next() {
			var m WorkspaceMember
			var createdAt, updatedAt SQLTime
			if err := memRows.Scan(
				&m.MembershipID, &m.WorkspaceID, &m.UserID, &m.Email, &m.DisplayName, &m.AvatarColor,
				&m.Role, &createdAt, &updatedAt,
			); err != nil {
				return PageRenderBundle{}, err
			}
			m.CreatedAt = createdAt.Time()
			m.UpdatedAt = updatedAt.Time()
			bundle.Members = append(bundle.Members, m)
		}
		if err := memRows.Err(); err != nil {
			return PageRenderBundle{}, err
		}
	}

	leaseRows, err := s.reader.QueryContext(ctx, `
		SELECT l.id, l.block_id, l.field, l.holder_id, COALESCE(u.display_name, ''), l.expires_at
		FROM lease l
		LEFT JOIN app_user u ON u.id = l.holder_id
		WHERE l.page_id = ? AND l.expires_at > ?;`, pageID, now.UTC())
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer leaseRows.Close()
	for leaseRows.Next() {
		var lr ActiveLeaseRecord
		var expiresAt SQLTime
		if err := leaseRows.Scan(&lr.ID, &lr.BlockID, &lr.Field, &lr.HolderID, &lr.HolderName, &expiresAt); err != nil {
			return PageRenderBundle{}, err
		}
		lr.ExpiresAt = expiresAt.Time()
		bundle.Leases = append(bundle.Leases, lr)
	}
	if err := leaseRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	rxRows, err := s.reader.QueryContext(ctx, `
		SELECT cr.id, cr.workspace_id, cr.page_id, cr.comment_id, cr.user_id, COALESCE(u.display_name, ''), cr.emoji, cr.created_at
		FROM comment_reaction cr
		LEFT JOIN app_user u ON u.id = cr.user_id
		WHERE cr.workspace_id = ? AND cr.page_id = ?
		ORDER BY cr.created_at ASC, cr.id ASC;`, workspaceID, pageID)
	if err != nil {
		return PageRenderBundle{}, err
	}
	defer rxRows.Close()
	for rxRows.Next() {
		r, err := scanCommentReaction(rxRows)
		if err != nil {
			return PageRenderBundle{}, err
		}
		bundle.CommentReactions[r.CommentID] = append(bundle.CommentReactions[r.CommentID], r)
	}
	if err := rxRows.Err(); err != nil {
		return PageRenderBundle{}, err
	}

	finalizePageRenderBundle(&bundle, blockLimit)
	return bundle, nil
}
