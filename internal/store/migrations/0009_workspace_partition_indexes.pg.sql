-- Migration 0009: Add leading workspace_id composite indexes for partition readiness (ADR-034 Phase 4).

CREATE INDEX IF NOT EXISTS block_revision_ws_block_idx ON block_revision (workspace_id, block_id, block_version);
CREATE INDEX IF NOT EXISTS block_revision_ws_page_idx  ON block_revision (workspace_id, page_id, created_at);
CREATE INDEX IF NOT EXISTS thread_ws_page_idx          ON thread (workspace_id, page_id, status, created_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS comment_ws_thread_idx       ON comment (workspace_id, thread_id, created_at) WHERE deleted_at IS NULL;
CREATE INDEX IF NOT EXISTS notification_ws_user_idx    ON notification (workspace_id, user_id, created_at DESC);
