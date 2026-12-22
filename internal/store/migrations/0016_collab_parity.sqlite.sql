-- Migration 0016: Collaboration parity (SQLite).
-- 1) Ensure comment has a composite unique key (workspace_id, id) for workspace-scoped reactions.
-- 2) Create comment_reaction table.
-- 3) Create page_meta_revision table for title/icon/cover revision history.
-- 4) Create remote_outbox table for durable federated offline write queueing.

CREATE UNIQUE INDEX IF NOT EXISTS comment_ws_id_uq ON comment (workspace_id, id);

CREATE TABLE IF NOT EXISTS comment_reaction (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  comment_id text not null,
  user_id text not null references app_user(id) on delete cascade,
  emoji text not null check (length(emoji) > 0),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (workspace_id, id),
  unique (comment_id, user_id, emoji),
  foreign key (workspace_id, comment_id) references comment(workspace_id, id) on delete cascade,
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
CREATE INDEX IF NOT EXISTS comment_reaction_ws_page_idx ON comment_reaction (workspace_id, page_id, comment_id);
CREATE INDEX IF NOT EXISTS comment_reaction_comment_idx ON comment_reaction (comment_id, created_at);

CREATE TABLE IF NOT EXISTS page_meta_revision (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  page_version integer not null,
  actor_id text,
  before_title text,
  before_icon text,
  before_cover text,
  after_title text,
  after_icon text,
  after_cover text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (workspace_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
CREATE INDEX IF NOT EXISTS page_meta_revision_ws_page_ver_idx ON page_meta_revision (workspace_id, page_id, page_version DESC);

CREATE TABLE IF NOT EXISTS remote_outbox (
  device_seq integer primary key autoincrement,
  user_id text not null references app_user(id) on delete cascade,
  conn_id text not null references remote_connection(id) on delete cascade,
  batch_id text not null,
  page_id text not null default '',
  page_title text not null default '',
  method text not null default 'POST',
  path text not null,
  base_version integer not null default 0,
  body text not null default '{}' check (json_valid(body)),
  state text not null default 'pending' check (state in ('pending','sending','acked','conflict','dead')),
  attempts integer not null default 0,
  last_error text not null default '',
  conflict_snapshot text,
  next_retry_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (conn_id, batch_id)
);
CREATE INDEX IF NOT EXISTS remote_outbox_conn_state_seq_idx ON remote_outbox (conn_id, state, device_seq);
CREATE INDEX IF NOT EXISTS remote_outbox_conn_page_seq_idx ON remote_outbox (conn_id, page_id, device_seq);
