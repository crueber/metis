-- Migration 0014: Storage and FTS5 index compaction (SQLite).
-- 1) Delete empty insert-only page revisions (pages with no non-insert revisions).
DELETE FROM block_revision
WHERE op = 'insert'
  AND NOT EXISTS (
    SELECT 1 FROM block_revision o
    WHERE o.page_id = block_revision.page_id AND o.op <> 'insert'
  );

-- 2) Add missing source index for ReplaceBlockPageLinksTx.
CREATE INDEX IF NOT EXISTS page_link_source_block_idx ON page_link (workspace_id, source_page_id, block_id);

-- 3) Replace contentful block_fts (5 columns + prefix='2 3') with external-content FTS5
--    backed by block(rowid, plain_text) and trigger-maintained live non-empty rows.
DROP TABLE IF EXISTS block_fts;

CREATE VIRTUAL TABLE block_fts USING fts5(
  plain_text,
  content='block',
  content_rowid='rowid',
  tokenize='unicode61 remove_diacritics 2',
  prefix='2'
);

CREATE TRIGGER IF NOT EXISTS block_fts_ai AFTER INSERT ON block
WHEN new.deleted_at IS NULL AND new.plain_text <> ''
BEGIN
  INSERT INTO block_fts(rowid, plain_text) VALUES (new.rowid, new.plain_text);
END;

CREATE TRIGGER IF NOT EXISTS block_fts_ad AFTER DELETE ON block
WHEN old.deleted_at IS NULL AND old.plain_text <> ''
BEGIN
  INSERT INTO block_fts(block_fts, rowid, plain_text) VALUES ('delete', old.rowid, old.plain_text);
END;

CREATE TRIGGER IF NOT EXISTS block_fts_au AFTER UPDATE OF plain_text, deleted_at ON block
BEGIN
  INSERT INTO block_fts(block_fts, rowid, plain_text)
  SELECT 'delete', old.rowid, old.plain_text
  WHERE old.deleted_at IS NULL AND old.plain_text <> '';

  INSERT INTO block_fts(rowid, plain_text)
  SELECT new.rowid, new.plain_text
  WHERE new.deleted_at IS NULL AND new.plain_text <> '';
END;

INSERT INTO block_fts(rowid, plain_text)
SELECT rowid, plain_text
FROM block
WHERE deleted_at IS NULL AND plain_text <> '';

INSERT INTO block_fts(block_fts) VALUES('optimize');
