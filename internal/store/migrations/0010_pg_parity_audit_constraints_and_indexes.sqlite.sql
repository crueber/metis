-- Migration 0010: Replace unused 0008/0009 indexes with query-aligned block_revision indexes.
-- (PostgreSQL counterpart also marks composite FKs deferrable and updates audit_event triggers.)

DROP INDEX IF EXISTS block_revision_ws_block_idx;
DROP INDEX IF EXISTS block_revision_ws_page_idx;
DROP INDEX IF EXISTS idx_page_watch_user;

CREATE INDEX IF NOT EXISTS block_revision_created_at_idx ON block_revision (created_at, id);
CREATE INDEX IF NOT EXISTS block_revision_ws_page_ver_idx ON block_revision (workspace_id, page_id, page_version ASC, block_version ASC, id ASC);
