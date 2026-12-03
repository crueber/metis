-- Migration 0007: Scope share_link slug uniqueness per workspace so canonical
-- published URLs use /pub/{workspace_slug}/{slug} without cross-workspace collisions.

ALTER TABLE share_link DROP CONSTRAINT IF EXISTS share_link_slug_key;
ALTER TABLE share_link ADD CONSTRAINT share_link_workspace_slug_key UNIQUE (workspace_id, slug);
CREATE INDEX IF NOT EXISTS share_link_slug_idx ON share_link (slug);
