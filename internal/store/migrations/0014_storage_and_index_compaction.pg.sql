-- Migration 0014: Storage and search index compaction (PostgreSQL).
-- 1) Delete empty insert-only page revisions (pages with no non-insert revisions).
DELETE FROM block_revision
WHERE op = 'insert'
  AND NOT EXISTS (
    SELECT 1 FROM block_revision o
    WHERE o.page_id = block_revision.page_id AND o.op <> 'insert'
  );

-- 2) Add missing source index for ReplaceBlockPageLinksTx.
CREATE INDEX IF NOT EXISTS page_link_source_block_idx ON page_link (workspace_id, source_page_id, block_id);

-- 3) Rewrite page.search to title-only (body search uses block.search GIN).
UPDATE page
SET search = setweight(to_tsvector('english', coalesce(title, '')), 'A')
WHERE deleted_at IS NULL AND archived_at IS NULL;
