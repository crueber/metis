-- Migration 0016: Collaboration parity (PostgreSQL).
-- 1) Ensure comment has a composite unique constraint (workspace_id, id) for workspace-scoped reactions.
-- 2) Create comment_reaction table with DEFERRABLE INITIALLY DEFERRED composite FKs.
-- 3) Create page_meta_revision table for title/icon/cover revision history.
-- 4) Create remote_outbox table for durable federated offline write queueing.

DO $$
BEGIN
  IF NOT EXISTS (
    SELECT 1
    FROM pg_constraint c
    JOIN pg_class t ON c.conrelid = t.oid
    JOIN pg_namespace n ON n.oid = t.relnamespace
    WHERE t.relname = 'comment'
      AND n.nspname = current_schema()
      AND c.conname = 'comment_ws_id_uq'
  ) THEN
    ALTER TABLE comment ADD CONSTRAINT comment_ws_id_uq UNIQUE (workspace_id, id);
  END IF;
END $$;

CREATE TABLE IF NOT EXISTS comment_reaction (
  id uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  page_id uuid NOT NULL,
  comment_id uuid NOT NULL,
  user_id uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  emoji text NOT NULL CHECK (length(emoji) > 0),
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  UNIQUE (comment_id, user_id, emoji),
  FOREIGN KEY (workspace_id, comment_id) REFERENCES comment(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (workspace_id, page_id) REFERENCES page(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS comment_reaction_ws_page_idx ON comment_reaction (workspace_id, page_id, comment_id);
CREATE INDEX IF NOT EXISTS comment_reaction_comment_idx ON comment_reaction (comment_id, created_at);

CREATE TABLE IF NOT EXISTS page_meta_revision (
  id uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  page_id uuid NOT NULL,
  page_version bigint NOT NULL,
  actor_id uuid,
  before_title text,
  before_icon text,
  before_cover text,
  after_title text,
  after_icon text,
  after_cover text,
  created_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id, page_id) REFERENCES page(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS page_meta_revision_ws_page_ver_idx ON page_meta_revision (workspace_id, page_id, page_version DESC);

CREATE TABLE IF NOT EXISTS remote_outbox (
  device_seq bigserial PRIMARY KEY,
  user_id uuid NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  conn_id uuid NOT NULL REFERENCES remote_connection(id) ON DELETE CASCADE,
  batch_id text NOT NULL,
  page_id text NOT NULL DEFAULT '',
  page_title text NOT NULL DEFAULT '',
  method text NOT NULL DEFAULT 'POST',
  path text NOT NULL,
  base_version bigint NOT NULL DEFAULT 0,
  body jsonb NOT NULL DEFAULT '{}'::jsonb,
  state text NOT NULL DEFAULT 'pending' CHECK (state IN ('pending','sending','acked','conflict','dead')),
  attempts integer NOT NULL DEFAULT 0,
  last_error text NOT NULL DEFAULT '',
  conflict_snapshot text,
  next_retry_at timestamptz,
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  UNIQUE (conn_id, batch_id)
);
CREATE INDEX IF NOT EXISTS remote_outbox_conn_state_seq_idx ON remote_outbox (conn_id, state, device_seq);
CREATE INDEX IF NOT EXISTS remote_outbox_conn_page_seq_idx ON remote_outbox (conn_id, page_id, device_seq);
