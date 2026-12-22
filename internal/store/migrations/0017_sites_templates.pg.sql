-- Migration 0017: Published sites & page templates (PostgreSQL).
-- 1) Create page_template table for reusable workspace page templates.
-- 2) Add include_subpages, custom_slug, and allow_duplicate columns to share_link.
-- 3) Add share_link_sitemap_idx for published site/sitemap queries.

CREATE TABLE IF NOT EXISTS page_template (
  id uuid PRIMARY KEY,
  workspace_id uuid NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  name text NOT NULL,
  description text NOT NULL DEFAULT '',
  icon text,
  cover text,
  blocks_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  created_by uuid NOT NULL REFERENCES app_user(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now()
);
CREATE INDEX IF NOT EXISTS page_template_ws_idx ON page_template (workspace_id, updated_at DESC, id);

ALTER TABLE share_link ADD COLUMN IF NOT EXISTS include_subpages boolean NOT NULL DEFAULT false;
ALTER TABLE share_link ADD COLUMN IF NOT EXISTS custom_slug boolean NOT NULL DEFAULT false;
ALTER TABLE share_link ADD COLUMN IF NOT EXISTS allow_duplicate boolean NOT NULL DEFAULT false;
CREATE INDEX IF NOT EXISTS share_link_sitemap_idx ON share_link (kind, allow_index, revoked_at);
