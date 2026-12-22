package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

type PageSummary struct {
	ID           string
	WorkspaceID  string
	Kind         string
	Title        string
	Icon         *string
	Slug         string
	Version      int
	UpdatedAt    time.Time
	LastOpenedAt *time.Time
	FavoritedAt  *time.Time
}

var validThemes = map[string]bool{
	"system":   true,
	"light":    true,
	"linen":    true,
	"chalk":    true,
	"papyrus":  true,
	"dusk":     true,
	"sage":     true,
	"rose":     true,
	"twilight": true,
	"ash":      true,
	"slate":    true,
	"dark":     true,
	"blackout": true,
	"forest":   true,
	"midnight": true,
}

var darkThemes = map[string]bool{
	"twilight": true,
	"ash":      true,
	"slate":    true,
	"dark":     true,
	"blackout": true,
	"forest":   true,
	"midnight": true,
}

// IsValidTheme reports whether name is a supported UI color theme identifier.
func IsValidTheme(name string) bool {
	return validThemes[name]
}

// IsDarkTheme reports whether name belongs to the dark theme tone family.
func IsDarkTheme(name string) bool {
	return darkThemes[name]
}

// ThemeTone returns "dark", "light", or "system" for a theme identifier.
func ThemeTone(name string) string {
	if name == "" || name == "system" {
		return "system"
	}
	if IsDarkTheme(name) {
		return "dark"
	}
	return "light"
}

type UserPreferences struct {
	Theme               string          `json:"theme"`
	Density             string          `json:"density"`
	Width               string          `json:"width"`
	CollapsedSections   map[string]bool `json:"collapsed_sections,omitempty"`
	LastWorkspaceSlug   string          `json:"last_workspace_slug,omitempty"`
	LastWorkspaceConnID string          `json:"last_workspace_conn_id,omitempty"`
	Extra               map[string]any  `json:"-"`
}

// PageVisit represents a page view timestamp to persist to user_page_state.
type PageVisit struct {
	UserID      string
	WorkspaceID string
	PageID      string
	VisitedAt   time.Time
}

func (s *Store) RecordPageVisit(ctx context.Context, userID, workspaceID, pageID string, now time.Time) error {
	nowStr := formatTime(now)
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO user_page_state (user_id, page_id, workspace_id, last_opened_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, page_id) DO UPDATE SET last_opened_at = excluded.last_opened_at;`,
		userID, pageID, workspaceID, nowStr)
	return err
}

// RecordPageVisitsBatch writes a batch of page visit timestamps in a single transaction.
func (s *Store) RecordPageVisitsBatch(ctx context.Context, visits []PageVisit) error {
	if len(visits) == 0 {
		return nil
	}
	return s.WithTx(ctx, func(tx *sql.Tx) error {
		stmt, err := tx.PrepareContext(ctx, `
			INSERT INTO user_page_state (user_id, page_id, workspace_id, last_opened_at)
			VALUES (?, ?, ?, ?)
			ON CONFLICT(user_id, page_id) DO UPDATE SET last_opened_at = excluded.last_opened_at;`)
		if err != nil {
			return err
		}
		defer stmt.Close()
		for _, v := range visits {
			if _, err := stmt.ExecContext(ctx, v.UserID, v.PageID, v.WorkspaceID, formatTime(v.VisitedAt)); err != nil {
				return err
			}
		}
		return nil
	})
}

func (s *Store) SetPageFavorite(ctx context.Context, userID, workspaceID, pageID string, favorite bool, now time.Time) (*time.Time, error) {
	var favAt *time.Time
	var favVal any
	if favorite {
		t := now.UTC()
		favAt = &t
		favVal = formatTime(t)
	}
	_, err := s.writer.ExecContext(ctx, `
		INSERT INTO user_page_state (user_id, page_id, workspace_id, favorited_at)
		VALUES (?, ?, ?, ?)
		ON CONFLICT(user_id, page_id) DO UPDATE SET favorited_at = excluded.favorited_at;`,
		userID, pageID, workspaceID, favVal)
	if err != nil {
		return nil, err
	}
	return favAt, nil
}

func (s *Store) IsPageFavorited(ctx context.Context, userID, pageID string) (bool, error) {
	var favAt sql.NullString
	err := s.reader.QueryRowContext(ctx, `SELECT favorited_at FROM user_page_state WHERE user_id = ? AND page_id = ?;`, userID, pageID).Scan(&favAt)
	if errors.Is(err, sql.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return favAt.Valid, nil
}

func (s *Store) ListRecentPages(ctx context.Context, userID, workspaceID string, limit int) ([]PageSummary, error) {
	if limit <= 0 {
		limit = 8
	}
	query := `
		SELECT p.id, p.workspace_id, p.kind, p.title, p.icon, p.slug, p.version, p.updated_at, ups.last_opened_at, ups.favorited_at
		FROM user_page_state ups
		JOIN page p ON p.id = ups.page_id AND p.workspace_id = ups.workspace_id
		WHERE ups.user_id = ? AND ups.workspace_id = ? AND ups.last_opened_at IS NOT NULL
			AND p.deleted_at IS NULL AND p.archived_at IS NULL
		ORDER BY ups.last_opened_at DESC
		LIMIT ?;`
	return s.queryPageSummaries(ctx, query, userID, workspaceID, limit)
}

func (s *Store) ListFavoritePages(ctx context.Context, userID, workspaceID string, limit int) ([]PageSummary, error) {
	if limit <= 0 {
		limit = 50
	}
	query := `
		SELECT p.id, p.workspace_id, p.kind, p.title, p.icon, p.slug, p.version, p.updated_at, ups.last_opened_at, ups.favorited_at
		FROM user_page_state ups
		JOIN page p ON p.id = ups.page_id AND p.workspace_id = ups.workspace_id
		WHERE ups.user_id = ? AND ups.workspace_id = ? AND ups.favorited_at IS NOT NULL
			AND p.deleted_at IS NULL AND p.archived_at IS NULL
		ORDER BY ups.favorited_at DESC
		LIMIT ?;`
	return s.queryPageSummaries(ctx, query, userID, workspaceID, limit)
}

func (s *Store) queryPageSummaries(ctx context.Context, query, userID, workspaceID string, limit int) ([]PageSummary, error) {
	rows, err := s.reader.QueryContext(ctx, query, userID, workspaceID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var items []PageSummary
	for rows.Next() {
		var ps PageSummary
		var icon sql.NullString
		var updatedAt SQLTime
		var lastOpened, favorited SQLNullTime
		if err := rows.Scan(&ps.ID, &ps.WorkspaceID, &ps.Kind, &ps.Title, &icon, &ps.Slug, &ps.Version, &updatedAt, &lastOpened, &favorited); err != nil {
			return nil, err
		}
		if icon.Valid {
			v := icon.String
			ps.Icon = &v
		}
		ps.UpdatedAt = updatedAt.Time()
		ps.LastOpenedAt = lastOpened.Ptr()
		ps.FavoritedAt = favorited.Ptr()
		items = append(items, ps)
	}
	return items, rows.Err()
}

func (s *Store) GetUserPreferences(ctx context.Context, userID string) (UserPreferences, error) {
	var raw string
	err := s.reader.QueryRowContext(ctx, `SELECT preferences FROM app_user WHERE id = ?;`, userID).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return UserPreferences{}, ErrNotFound
	}
	if err != nil {
		return UserPreferences{}, err
	}
	return decodePreferences(raw), nil
}

// IsValidDensity reports whether v is a supported UI density tier.
func IsValidDensity(v string) bool {
	switch v {
	case "tight", "compact", "comfortable", "spacious":
		return true
	default:
		return false
	}
}

// IsValidWorkspaceSlugSegment reports whether slug is a safe single URL path segment for workspace resume.
func IsValidWorkspaceSlugSegment(slug string) bool {
	if slug == "" || len(slug) > 128 || slug == "." || slug == ".." {
		return false
	}
	for i := 0; i < len(slug); i++ {
		c := slug[i]
		isAlphaNum := (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z') || (c >= '0' && c <= '9')
		if !isAlphaNum && c != '.' && c != '_' && c != '-' {
			return false
		}
	}
	return true
}

// SetLastWorkspace persists the user's last visited local or federated workspace
// in app_user.preferences, skipping the write when the stored values already match.
func (s *Store) SetLastWorkspace(ctx context.Context, userID, connID, slug string) error {
	if !IsValidWorkspaceSlugSegment(slug) {
		return fmt.Errorf("invalid workspace slug %q", slug)
	}
	if connID != "" && !ids.IsValid(connID) {
		return fmt.Errorf("invalid remote connection id %q", connID)
	}
	prefs, err := s.GetUserPreferences(ctx, userID)
	if err == nil && prefs.LastWorkspaceConnID == connID && prefs.LastWorkspaceSlug == slug {
		return nil
	}
	_, err = s.PatchUserPreferences(ctx, userID, map[string]any{
		"last_workspace_conn_id": connID,
		"last_workspace_slug":    slug,
	})
	return err
}

// PatchUserPreferences merges top-level preference keys (theme, density, collapsed_sections, etc.) into app_user.preferences.
func (s *Store) PatchUserPreferences(ctx context.Context, userID string, patch map[string]any) (UserPreferences, error) {
	var prefs UserPreferences
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		var raw string
		err := tx.QueryRowContext(ctx, `SELECT preferences FROM app_user WHERE id = ?;`, userID).Scan(&raw)
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}

		merged := make(map[string]any)
		if strings.TrimSpace(raw) != "" {
			_ = json.Unmarshal([]byte(raw), &merged)
		}

		for k, v := range patch {
			if v == nil {
				delete(merged, k)
				continue
			}
			switch k {
			case "theme":
				str, ok := v.(string)
				if !ok || !IsValidTheme(str) {
					return fmt.Errorf("invalid theme %v", v)
				}
			case "density":
				str, ok := v.(string)
				if !ok || !IsValidDensity(str) {
					return fmt.Errorf("invalid density %v", v)
				}
			case "width":
				str, ok := v.(string)
				if !ok || (str != "fixed" && str != "fluid") {
					return fmt.Errorf("invalid width %v", v)
				}
			case "last_workspace_slug":
				str, ok := v.(string)
				if !ok || !IsValidWorkspaceSlugSegment(str) {
					return fmt.Errorf("invalid last_workspace_slug %v", v)
				}
			case "last_workspace_conn_id":
				str, ok := v.(string)
				if !ok || (str != "" && !ids.IsValid(str)) {
					return fmt.Errorf("invalid last_workspace_conn_id %v", v)
				}
			}
			merged[k] = v
		}

		encoded, err := json.Marshal(merged)
		if err != nil {
			return err
		}
		if _, err := tx.ExecContext(ctx, `UPDATE app_user SET preferences = ? WHERE id = ?;`, string(encoded), userID); err != nil {
			return err
		}
		prefs = decodePreferences(string(encoded))
		return nil
	})
	return prefs, err
}

func (s *Store) UpdateUserProfile(ctx context.Context, userID, displayName, timezone, avatarColor string) (User, error) {
	var updated User
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanUser(tx.QueryRowContext(ctx, `SELECT `+userColumns+`
			FROM app_user WHERE id = ?;`, userID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if strings.TrimSpace(displayName) != "" {
			cur.DisplayName = strings.TrimSpace(displayName)
		}
		if strings.TrimSpace(timezone) != "" {
			cur.Timezone = strings.TrimSpace(timezone)
		}
		if strings.TrimSpace(avatarColor) != "" {
			cur.AvatarColor = strings.TrimSpace(avatarColor)
		}

		if _, err := tx.ExecContext(ctx, `UPDATE app_user SET display_name = ?, timezone = ?, avatar_color = ? WHERE id = ?;`,
			cur.DisplayName, cur.Timezone, cur.AvatarColor, userID); err != nil {
			return err
		}
		updated = cur
		return nil
	})
	return updated, err
}

func decodePreferences(raw string) UserPreferences {
	prefs := UserPreferences{
		Theme:             "system",
		Density:           "compact",
		Width:             "fixed",
		CollapsedSections: make(map[string]bool),
		Extra:             make(map[string]any),
	}
	if strings.TrimSpace(raw) == "" {
		return prefs
	}
	var m map[string]any
	if err := json.Unmarshal([]byte(raw), &m); err != nil {
		return prefs
	}
	for k, v := range m {
		switch k {
		case "theme":
			if s, ok := v.(string); ok && IsValidTheme(s) {
				prefs.Theme = s
			}
		case "density":
			if s, ok := v.(string); ok && IsValidDensity(s) {
				prefs.Density = s
			}
		case "width":
			if s, ok := v.(string); ok && (s == "fixed" || s == "fluid") {
				prefs.Width = s
			}
		case "collapsed_sections":
			if cm, ok := v.(map[string]any); ok {
				for sk, sv := range cm {
					if b, ok := sv.(bool); ok {
						prefs.CollapsedSections[sk] = b
					}
				}
			}
		case "last_workspace_slug":
			if s, ok := v.(string); ok && IsValidWorkspaceSlugSegment(s) {
				prefs.LastWorkspaceSlug = s
			}
		case "last_workspace_conn_id":
			if s, ok := v.(string); ok && (s == "" || ids.IsValid(s)) {
				prefs.LastWorkspaceConnID = s
			}
		default:
			prefs.Extra[k] = v
		}
	}
	return prefs
}
