-- Migration 0010: PostgreSQL parity fixes:
-- 1) Mark composite workspace-scoped foreign keys DEFERRABLE INITIALLY DEFERRED so
--    MovePageToWorkspace can atomically re-key workspace_id across parent/child tables.
-- 2) Update audit_event triggers so checkpoint-anchored retention pruning and PII
--    pseudonymization succeed on PostgreSQL while tampering remains rejected.
-- 3) Drop unused 0008/0009 indexes and add query-aligned block_revision indexes.

DO $$
DECLARE
  r RECORD;
BEGIN
  FOR r IN
    SELECT n.nspname, cl.relname, c.conname
    FROM pg_constraint c
    JOIN pg_class cl ON cl.oid = c.conrelid
    JOIN pg_namespace n ON n.oid = cl.relnamespace
    WHERE c.contype = 'f'
      AND n.nspname = current_schema()
      AND array_length(c.conkey, 1) >= 2
      AND cl.relname IN (
        'page', 'page_acl', 'block', 'block_revision',
        'collection', 'property', 'view', 'row_values',
        'thread', 'access_request', 'page_slug_alias', 'page_link', 'lease'
      )
  LOOP
    EXECUTE format('ALTER TABLE %I.%I ALTER CONSTRAINT %I DEFERRABLE INITIALLY DEFERRED', r.nspname, r.relname, r.conname);
  END LOOP;
END $$;

CREATE OR REPLACE FUNCTION audit_event_guard_update() RETURNS trigger AS $$
BEGIN
  IF (
    NEW.id = OLD.id
    AND NEW.workspace_id = OLD.workspace_id
    AND NEW.actor_kind = OLD.actor_kind
    AND NEW.action = OLD.action
    AND NEW.target_type = OLD.target_type
    AND NEW.outcome = OLD.outcome
    AND NEW.request_id IS NOT DISTINCT FROM OLD.request_id
    AND NEW.prev_hash IS NOT DISTINCT FROM OLD.prev_hash
    AND NEW.hash = OLD.hash
    AND NEW.pii_digest IS NOT DISTINCT FROM OLD.pii_digest
    AND NEW.created_at = OLD.created_at
    AND NEW.actor_id IS NULL
    AND NEW.ip IS NULL
    AND NEW.user_agent IS NULL
    AND jsonb_typeof(NEW.metadata) = 'object'
    AND (NEW.metadata->'pseudonymized') = '1'::jsonb
  ) THEN
    RETURN NEW;
  END IF;
  RAISE EXCEPTION 'audit_event is append-only';
END;
$$ LANGUAGE plpgsql;

CREATE OR REPLACE FUNCTION audit_event_guard_delete() RETURNS trigger AS $$
BEGIN
  IF EXISTS (
    SELECT 1 FROM audit_checkpoint WHERE OLD.created_at < audit_checkpoint.pruned_before
  ) THEN
    RETURN OLD;
  END IF;
  RAISE EXCEPTION 'audit_event is append-only';
END;
$$ LANGUAGE plpgsql;

DROP TRIGGER IF EXISTS audit_event_no_update ON audit_event;
CREATE TRIGGER audit_event_no_update BEFORE UPDATE ON audit_event
  FOR EACH ROW EXECUTE FUNCTION audit_event_guard_update();

DROP TRIGGER IF EXISTS audit_event_no_delete ON audit_event;
CREATE TRIGGER audit_event_no_delete BEFORE DELETE ON audit_event
  FOR EACH ROW EXECUTE FUNCTION audit_event_guard_delete();

DROP INDEX IF EXISTS block_revision_ws_block_idx;
DROP INDEX IF EXISTS block_revision_ws_page_idx;
DROP INDEX IF EXISTS idx_page_watch_user;

CREATE INDEX IF NOT EXISTS block_revision_created_at_idx ON block_revision (created_at, id);
CREATE INDEX IF NOT EXISTS block_revision_ws_page_ver_idx ON block_revision (workspace_id, page_id, page_version ASC, block_version ASC, id ASC);
