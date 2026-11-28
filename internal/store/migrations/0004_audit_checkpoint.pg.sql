-- Add immutable audit_checkpoint table and pii_digest commitment column on audit_event (F7/F8).
create table if not exists audit_checkpoint (
  id uuid primary key,
  pruned_before timestamptz not null,
  pruned_count bigint not null check (pruned_count >= 0),
  last_pruned_id uuid not null,
  last_pruned_hash text not null,
  first_kept_id uuid,
  first_kept_prev_hash text,
  created_at timestamptz not null default now()
);

create trigger audit_checkpoint_no_update before update on audit_checkpoint
  for each row execute function audit_event_reject_mutation();
create trigger audit_checkpoint_no_delete before delete on audit_checkpoint
  for each row execute function audit_event_reject_mutation();

alter table audit_event add column if not exists pii_digest text;
alter table audit_event drop constraint if exists audit_event_prev_hash_fkey;
