-- Migration 0013: Compact block_revision to backwards deltas and store title-only page_fts (body indexed in block_fts).
DELETE FROM block_revision
WHERE page_version = 1
  AND op = 'insert'
  AND page_id IN (
    SELECT p.id FROM page p
    WHERE p.version <= 1
      AND NOT EXISTS (
        SELECT 1 FROM block_revision newer
        WHERE newer.page_id = p.id AND newer.page_version > 1
      )
  );

UPDATE block_revision
SET after = NULL
WHERE after IS NOT NULL
  AND (op = 'insert' OR before IS NOT NULL);

DELETE FROM page_fts;
INSERT INTO page_fts (page_id, workspace_id, title, body)
SELECT p.id, p.workspace_id, p.title, ''
FROM page p
WHERE p.deleted_at IS NULL AND p.archived_at IS NULL;

INSERT INTO page_fts(page_fts) VALUES('optimize');
INSERT INTO block_fts(block_fts) VALUES('optimize');
