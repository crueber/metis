-- Migration 0007: Scope share_link slug uniqueness per workspace so canonical
-- published URLs use /pub/{workspace_slug}/{slug} without cross-workspace collisions.

CREATE TABLE share_link_new (
  id text primary key,
  workspace_id text not null,
  page_id text,
  kind text not null check (kind in ('page','publish')),
  slug text not null,
  token_hash text unique,
  role text not null default 'view' check (role in ('view','comment')),
  password_hash text,
  allow_index integer not null default 0 check (allow_index in (0,1)),
  max_uses integer check (max_uses is null or max_uses > 0),
  use_count integer not null default 0 check (use_count >= 0),
  expires_at text,
  revoked_at text,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_used_at text,
  unique (workspace_id, slug),
  foreign key (page_id) references page(id) on delete set null
);

INSERT INTO share_link_new (
  id, workspace_id, page_id, kind, slug, token_hash, role, password_hash,
  allow_index, max_uses, use_count, expires_at, revoked_at, created_by,
  created_at, last_used_at
)
  SELECT
    id, workspace_id, page_id, kind, slug, token_hash, role, password_hash,
    allow_index, max_uses, use_count, expires_at, revoked_at, created_by,
    created_at, last_used_at
  FROM share_link;

DROP TABLE share_link;
ALTER TABLE share_link_new RENAME TO share_link;
CREATE INDEX share_link_slug_idx ON share_link (slug);
