-- Migration 0013: Compact block_revision to backwards deltas (PostgreSQL parity).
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
