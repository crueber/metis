-- Add immutable audit_checkpoint table and pii_digest commitment column on audit_event
-- so 90-day PII pseudonymization and 400-day checkpoint pruning never drop append-only
-- triggers or rewrite existing row hashes (F7/F8).
CREATE TABLE audit_checkpoint (
  id text primary key,
  pruned_before text not null,
  pruned_count integer not null check (pruned_count >= 0),
  last_pruned_id text not null,
  last_pruned_hash text not null,
  first_kept_id text,
  first_kept_prev_hash text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

CREATE TRIGGER audit_checkpoint_no_update BEFORE UPDATE ON audit_checkpoint BEGIN
  SELECT RAISE(ABORT, 'audit_checkpoint is append-only');
END;

CREATE TRIGGER audit_checkpoint_no_delete BEFORE DELETE ON audit_checkpoint BEGIN
  SELECT RAISE(ABORT, 'audit_checkpoint is append-only');
END;

CREATE TABLE audit_event_new (
  id text primary key,
  workspace_id text not null,
  actor_id text references app_user(id),
  actor_kind text not null default 'user' check (actor_kind in ('user','system','share_link','anonymous')),
  action text not null,
  target_type text not null,
  target_id text,
  outcome text not null default 'allow' check (outcome in ('allow','deny','error')),
  request_id text,
  metadata text not null default '{}' check (json_valid(metadata)),
  ip text,
  user_agent text,
  pii_digest text,
  prev_hash text,
  hash text not null unique,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

INSERT INTO audit_event_new (id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, pii_digest, prev_hash, hash, created_at)
  SELECT id, workspace_id, actor_id, actor_kind, action, target_type, target_id, outcome, request_id, metadata, ip, user_agent, NULL, prev_hash, hash, created_at
  FROM audit_event ORDER BY rowid ASC;

DROP TABLE audit_event;
ALTER TABLE audit_event_new RENAME TO audit_event;

CREATE TRIGGER audit_event_no_update BEFORE UPDATE ON audit_event
WHEN NOT (
  NEW.id = OLD.id
  AND NEW.workspace_id = OLD.workspace_id
  AND NEW.actor_kind = OLD.actor_kind
  AND NEW.action = OLD.action
  AND NEW.target_type = OLD.target_type
  AND NEW.outcome = OLD.outcome
  AND NEW.request_id IS OLD.request_id
  AND NEW.prev_hash IS OLD.prev_hash
  AND NEW.hash = OLD.hash
  AND NEW.pii_digest IS OLD.pii_digest
  AND NEW.created_at = OLD.created_at
  AND NEW.actor_id IS NULL
  AND NEW.ip IS NULL
  AND NEW.user_agent IS NULL
  AND json_valid(NEW.metadata)
  AND json_extract(NEW.metadata, '$.pseudonymized') = 1
)
BEGIN
  SELECT RAISE(ABORT, 'audit_event is append-only');
END;

CREATE TRIGGER audit_event_no_delete BEFORE DELETE ON audit_event
WHEN NOT EXISTS (
  SELECT 1 FROM audit_checkpoint WHERE OLD.created_at < audit_checkpoint.pruned_before
)
BEGIN
  SELECT RAISE(ABORT, 'audit_event is append-only');
END;

CREATE INDEX audit_ws_idx ON audit_event (workspace_id, created_at desc);
CREATE INDEX audit_target_idx ON audit_event (target_type, target_id, created_at desc);
