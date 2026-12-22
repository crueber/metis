-- Migration 0017: Published sites & page templates (SQLite).
-- 1) Create page_template table for reusable workspace page templates.
-- 2) Add include_subpages, custom_slug, and allow_duplicate columns to share_link.
-- 3) Add share_link_sitemap_idx for published site/sitemap queries.

CREATE TABLE IF NOT EXISTS page_template (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  name text not null,
  description text not null default '',
  icon text,
  cover text,
  blocks_json text not null default '[]' check (json_valid(blocks_json)),
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
CREATE INDEX IF NOT EXISTS page_template_ws_idx ON page_template (workspace_id, updated_at DESC, id);

ALTER TABLE share_link ADD COLUMN include_subpages integer not null default 0 check (include_subpages in (0,1));
ALTER TABLE share_link ADD COLUMN custom_slug integer not null default 0 check (custom_slug in (0,1));
ALTER TABLE share_link ADD COLUMN allow_duplicate integer not null default 0 check (allow_duplicate in (0,1));
CREATE INDEX IF NOT EXISTS share_link_sitemap_idx ON share_link (kind, allow_index, revoked_at);
