-- Migration 0008: Add page_watch subscriptions for watched-page edit notifiers (ADR-034 Phase 3).

CREATE TABLE IF NOT EXISTS page_watch (
  workspace_id UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  page_id      UUID NOT NULL REFERENCES page(id) ON DELETE CASCADE,
  user_id      UUID NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  created_at   TIMESTAMPTZ NOT NULL DEFAULT now(),
  PRIMARY KEY (workspace_id, page_id, user_id)
);

CREATE INDEX IF NOT EXISTS idx_page_watch_user ON page_watch(user_id, workspace_id);
