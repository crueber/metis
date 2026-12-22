package store

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"strings"
	"time"

	"git.packden.us/crueber/metis/internal/ids"
)

// PageTemplate stores a reusable workspace page template snapshot (blocks + metadata).
type PageTemplate struct {
	ID          string    `json:"id"`
	WorkspaceID string    `json:"workspace_id"`
	Name        string    `json:"name"`
	Description string    `json:"description"`
	Icon        *string   `json:"icon,omitempty"`
	Cover       *string   `json:"cover,omitempty"`
	BlocksJSON  string    `json:"blocks_json"`
	CreatedBy   string    `json:"created_by"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// CreatePageTemplateInput configures creating a workspace page template.
type CreatePageTemplateInput struct {
	WorkspaceID string
	Name        string
	Description string
	Icon        *string
	Cover       *string
	BlocksJSON  string
	CreatedBy   string
	Now         time.Time
}

// UpdatePageTemplateInput configures updating an existing workspace page template.
type UpdatePageTemplateInput struct {
	Name        *string
	Description *string
	Icon        *string
	ClearIcon   bool
	Cover       *string
	ClearCover  bool
	BlocksJSON  *string
	Now         time.Time
}

const selectPageTemplateCols = `SELECT id, workspace_id, name, description, icon, cover, blocks_json, created_by, created_at, updated_at FROM page_template`

func scanPageTemplate(row rowScanner) (PageTemplate, error) {
	var pt PageTemplate
	var icon, cover sql.NullString
	var createdAt, updatedAt SQLTime
	if err := row.Scan(
		&pt.ID, &pt.WorkspaceID, &pt.Name, &pt.Description,
		&icon, &cover, &pt.BlocksJSON, &pt.CreatedBy,
		&createdAt, &updatedAt,
	); err != nil {
		return PageTemplate{}, err
	}
	if icon.Valid && icon.String != "" {
		v := icon.String
		pt.Icon = &v
	}
	if cover.Valid && cover.String != "" {
		v := cover.String
		pt.Cover = &v
	}
	pt.CreatedAt = createdAt.Time()
	pt.UpdatedAt = updatedAt.Time()
	return pt, nil
}

func trimOptionalPtr(v *string) *string {
	if v == nil {
		return nil
	}
	s := strings.TrimSpace(*v)
	if s == "" {
		return nil
	}
	return &s
}

func normalizeTemplateBlocksJSON(raw string) (string, error) {
	s := strings.TrimSpace(raw)
	if s == "" {
		return "[]", nil
	}
	if !json.Valid([]byte(s)) {
		return "", errors.New("invalid blocks_json JSON")
	}
	return s, nil
}

// CreatePageTemplate inserts a new page template inside workspaceID.
func (s *Store) CreatePageTemplate(ctx context.Context, in CreatePageTemplateInput) (PageTemplate, error) {
	if strings.TrimSpace(in.WorkspaceID) == "" || strings.TrimSpace(in.CreatedBy) == "" {
		return PageTemplate{}, errors.New("workspace_id and created_by are required")
	}
	name := strings.TrimSpace(in.Name)
	if name == "" {
		return PageTemplate{}, errors.New("template name is required")
	}
	blocksJSON, err := normalizeTemplateBlocksJSON(in.BlocksJSON)
	if err != nil {
		return PageTemplate{}, err
	}
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	pt := PageTemplate{
		ID:          ids.New(),
		WorkspaceID: in.WorkspaceID,
		Name:        name,
		Description: strings.TrimSpace(in.Description),
		Icon:        trimOptionalPtr(in.Icon),
		Cover:       trimOptionalPtr(in.Cover),
		BlocksJSON:  blocksJSON,
		CreatedBy:   in.CreatedBy,
		CreatedAt:   now,
		UpdatedAt:   now,
	}

	if _, err := s.writer.ExecContext(ctx, s.rebind(`
		INSERT INTO page_template (
			id, workspace_id, name, description, icon, cover, blocks_json, created_by, created_at, updated_at
		) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?);`),
		pt.ID, pt.WorkspaceID, pt.Name, pt.Description,
		nullStringPtr(pt.Icon), nullStringPtr(pt.Cover), pt.BlocksJSON,
		pt.CreatedBy, nowStr, nowStr,
	); err != nil {
		return PageTemplate{}, err
	}
	return pt, nil
}

// GetPageTemplateByID loads a single page template by workspace and template ID.
func (s *Store) GetPageTemplateByID(ctx context.Context, workspaceID, templateID string) (PageTemplate, error) {
	pt, err := scanPageTemplate(s.reader.QueryRowContext(ctx, s.rebind(selectPageTemplateCols+`
		WHERE workspace_id = ? AND id = ?;`), workspaceID, templateID))
	if errors.Is(err, sql.ErrNoRows) {
		return PageTemplate{}, ErrNotFound
	}
	return pt, err
}

// ListPageTemplates lists all page templates for workspaceID ordered newest-updated first.
func (s *Store) ListPageTemplates(ctx context.Context, workspaceID string) ([]PageTemplate, error) {
	rows, err := s.reader.QueryContext(ctx, s.rebind(selectPageTemplateCols+`
		WHERE workspace_id = ?
		ORDER BY updated_at DESC, id ASC;`), workspaceID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()

	var out []PageTemplate
	for rows.Next() {
		pt, serr := scanPageTemplate(rows)
		if serr != nil {
			return nil, serr
		}
		out = append(out, pt)
	}
	return out, rows.Err()
}

// UpdatePageTemplate updates mutable metadata and block snapshot JSON for a page template.
func (s *Store) UpdatePageTemplate(ctx context.Context, workspaceID, templateID string, in UpdatePageTemplateInput) (PageTemplate, error) {
	now := in.Now.UTC()
	if now.IsZero() {
		now = time.Now().UTC()
	}
	nowStr := formatTime(now)

	var out PageTemplate
	err := s.WithTx(ctx, func(tx *sql.Tx) error {
		cur, err := scanPageTemplate(tx.QueryRowContext(ctx, s.rebind(selectPageTemplateCols+`
			WHERE workspace_id = ? AND id = ?;`), workspaceID, templateID))
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		if in.Name != nil {
			name := strings.TrimSpace(*in.Name)
			if name == "" {
				return errors.New("template name is required")
			}
			cur.Name = name
		}
		if in.Description != nil {
			cur.Description = strings.TrimSpace(*in.Description)
		}
		if in.ClearIcon {
			cur.Icon = nil
		} else if in.Icon != nil {
			cur.Icon = trimOptionalPtr(in.Icon)
		}
		if in.ClearCover {
			cur.Cover = nil
		} else if in.Cover != nil {
			cur.Cover = trimOptionalPtr(in.Cover)
		}
		if in.BlocksJSON != nil {
			bj, berr := normalizeTemplateBlocksJSON(*in.BlocksJSON)
			if berr != nil {
				return berr
			}
			cur.BlocksJSON = bj
		}
		cur.UpdatedAt = now

		if _, err := tx.ExecContext(ctx, s.rebind(`
			UPDATE page_template
			SET name = ?, description = ?, icon = ?, cover = ?, blocks_json = ?, updated_at = ?
			WHERE workspace_id = ? AND id = ?;`),
			cur.Name, cur.Description, nullStringPtr(cur.Icon), nullStringPtr(cur.Cover),
			cur.BlocksJSON, nowStr, workspaceID, templateID,
		); err != nil {
			return err
		}
		out = cur
		return nil
	})
	return out, err
}

// DeletePageTemplate permanently deletes a page template from workspaceID.
func (s *Store) DeletePageTemplate(ctx context.Context, workspaceID, templateID string) error {
	res, err := s.writer.ExecContext(ctx, s.rebind(`
		DELETE FROM page_template WHERE workspace_id = ? AND id = ?;`),
		workspaceID, templateID)
	if err != nil {
		return err
	}
	n, err := res.RowsAffected()
	if err != nil {
		return err
	}
	if n == 0 {
		return ErrNotFound
	}
	return nil
}
