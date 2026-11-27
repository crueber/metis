-- Canonical v1 SQLite DDL from docs/plan/06-data-model.md §3 and §9.

create table workspace (
  id text primary key,
  slug text not null unique
    check (length(slug) between 2 and 39 and slug glob '[a-z0-9]*' and slug not glob '*[^a-z0-9-]*'),
  name text not null,
  plan text not null default 'standard',
  acl_epoch integer not null default 1,
  tree_version integer not null default 1,
  settings text not null default '{}' check (json_valid(settings)),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text
);

create table app_user (
  id text primary key,
  email text not null,
  password_hash text,
  email_verified_at text,
  display_name text not null,
  avatar_color text not null default '#5B6068',
  timezone text not null default 'UTC',
  preferences text not null default '{}' check (json_valid(preferences)),
  is_instance_admin integer not null default 0 check (is_instance_admin in (0,1)),
  session_version integer not null default 1,
  last_seen_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deactivated_at text
);
create unique index app_user_email_uq on app_user (lower(email));

create table session (
  id text primary key,
  user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  active_workspace_id text references workspace(id),
  session_version integer not null default 1,
  user_agent text,
  ip text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_seen_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null,
  revoked_at text
);
create index session_user_idx on session (user_id, expires_at desc);

create table teamspace (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  slug text not null,
  name text not null,
  color text not null default '#C25934',
  icon text,
  default_role text not null default 'viewer' check (default_role in ('editor','commenter','viewer')),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  archived_at text,
  deleted_at text,
  unique (workspace_id, slug),
  unique (workspace_id, id)
);
-- Teamspaces are flat in v1: no parent_teamspace_id.

create table membership (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  teamspace_id text,
  user_id text not null references app_user(id) on delete cascade,
  role text not null,
  invited_by text references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  check (
    (teamspace_id is null and role in ('owner','admin','member','guest'))
    or (teamspace_id is not null and role in ('admin','editor','commenter','viewer'))
  ),
  unique (workspace_id, id),
  foreign key (workspace_id, teamspace_id) references teamspace(workspace_id, id) on delete cascade
);
create unique index membership_ws_uq on membership (workspace_id, user_id) where teamspace_id is null;
create unique index membership_ts_uq on membership (teamspace_id, user_id) where teamspace_id is not null;

create table page (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  teamspace_id text,
  parent_page_id text,
  collection_id text,
  owner_member_id text,
  general_role text check (general_role in ('view','comment','edit')),
  kind text not null default 'doc' check (kind in ('doc','collection','row')),
  title text not null default '',
  icon text,
  slug text not null,
  depth smallint not null default 0 check (depth between 0 and 9),
  restricted integer not null default 0 check (restricted in (0,1)),
  row_number integer check (row_number is null or row_number > 0),
  order_key text not null,
  version integer not null default 1,
  acl_epoch integer not null default 1,
  created_by text not null references app_user(id),
  updated_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  archived_at text,
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, teamspace_id) references teamspace(workspace_id, id) on delete cascade,
  foreign key (workspace_id, parent_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, owner_member_id) references membership(workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id)
);
create unique index page_slug_uq on page (workspace_id, slug) where deleted_at is null;
create index page_tree_idx on page (workspace_id, parent_page_id, order_key) where deleted_at is null;
create index page_collection_idx on page (collection_id, order_key) where kind = 'row' and deleted_at is null;
create unique index page_row_number_uq on page (collection_id, row_number) where kind = 'row' and deleted_at is null;
create index page_owner_idx on page (workspace_id, owner_member_id, order_key)
  where owner_member_id is not null and deleted_at is null;

create table page_acl (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  user_id text not null references app_user(id) on delete cascade,
  role text not null check (role in ('full','edit','comment','view')),
  created_by text references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (page_id, user_id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index page_acl_user_idx on page_acl (user_id, page_id);

create table block (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  parent_block_id text,
  depth smallint not null default 0 check (depth between 0 and 4),
  order_key text not null,
  type text not null,
  props text not null default '{}' check (json_valid(props)),
  plain_text text not null default '',
  version integer not null default 1,
  created_by text not null references app_user(id),
  updated_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  unique (page_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, parent_block_id) references block(page_id, id) on delete cascade
);
create unique index block_sibling_uq on block
  (page_id, coalesce(parent_block_id, '00000000-0000-0000-0000-000000000000'), order_key)
  where deleted_at is null;
create index block_page_idx on block (page_id, parent_block_id, order_key) where deleted_at is null;

create table block_revision (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  block_id text not null,
  page_version integer not null,
  block_version integer not null,
  op text not null check (op in ('insert','update_text','update_props','move','delete','restore','split','merge','indent','outdent','convert')),
  op_id text,
  batch_id text not null,
  actor_id text not null,
  before text check (before is null or json_valid(before)),
  after text check (after is null or json_valid(after)),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (block_id, block_version),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index block_rev_page_idx on block_revision (page_id, page_version desc);

create table collection (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  name text not null,
  schema_version integer not null default 1,
  row_id_prefix text not null default 'MET' check (length(row_id_prefix) between 2 and 6),
  row_seq integer not null default 0,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id)
);
-- row_id_prefix + page.row_number form the human row ID, e.g. MET-042.

create table property (
  id text primary key,
  workspace_id text not null,
  collection_id text not null,
  name text not null,
  type text not null check (type in ('title','text','number','select','status','date','person','checkbox')),
  config text not null default '{}' check (json_valid(config)),
  position text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index property_name_uq on property (collection_id, lower(name)) where deleted_at is null;
create unique index property_title_uq on property (collection_id) where type = 'title' and deleted_at is null;

create table view (
  id text primary key,
  workspace_id text not null,
  collection_id text not null,
  name text not null,
  slug text not null,
  kind text not null check (kind in ('table','board','list')),
  position text not null,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index view_slug_uq on view (collection_id, slug) where deleted_at is null;

create table view_config (
  view_id text primary key references view(id) on delete cascade,
  workspace_id text not null,
  filters text not null default '[]' check (json_valid(filters)),
  sorts text not null default '[]' check (json_valid(sorts)),
  group_by_property_id text,
  visible_property_ids text not null default '[]' check (json_valid(visible_property_ids)),
  cover_property_id text,
  row_height text not null default 'compact',
  version integer not null default 1,
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

create table row_values (
  workspace_id text not null,
  row_page_id text not null,
  property_id text not null,
  value text not null default 'null' check (json_valid(value)),
  sort_text text,
  sort_num numeric,
  sort_ts text,
  version integer not null default 1,
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  primary key (row_page_id, property_id),
  foreign key (workspace_id, row_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, property_id) references property(workspace_id, id) on delete cascade
);
create index row_values_text_idx on row_values (property_id, sort_text) where sort_text is not null;
create index row_values_num_idx on row_values (property_id, sort_num) where sort_num is not null;
create index row_values_ts_idx on row_values (property_id, sort_ts) where sort_ts is not null;

create table thread (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  block_id text,
  anchor text not null default '{}' check (json_valid(anchor)),
  status text not null default 'open' check (status in ('open','resolved')),
  resolved_by text references app_user(id),
  resolved_at text,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index thread_page_idx on thread (page_id, status, created_at) where deleted_at is null;

create table comment (
  id text primary key,
  workspace_id text not null,
  thread_id text not null references thread(id) on delete cascade,
  page_id text not null,
  author_id text not null references app_user(id),
  body text not null check (json_valid(body)),
  body_text text not null,
  client_op_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  edited_at text,
  deleted_at text,
  unique (thread_id, client_op_id)
);
create index comment_thread_idx on comment (thread_id, created_at) where deleted_at is null;

create table access_request (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  requester_id text not null references app_user(id),
  desired_role text not null check (desired_role in ('view','comment','edit')),
  status text not null default 'pending' check (status in ('pending','approved','declined','withdrawn')),
  decided_by text references app_user(id),
  decided_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create unique index access_request_open_uq on access_request (page_id, requester_id) where status = 'pending';

create table notification (
  id text primary key,
  workspace_id text not null,
  user_id text not null references app_user(id) on delete cascade,
  type text not null check (type in ('mention','reply','access_request','system')),
  actor_id text references app_user(id),
  page_id text,
  thread_id text,
  comment_id text,
  access_request_id text references access_request(id) on delete cascade,
  is_mention integer not null default 0 check (is_mention in (0,1)),
  payload text not null default '{}' check (json_valid(payload)),
  read_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text
);
create index notification_unread_idx on notification (user_id, created_at desc) where read_at is null;
create index notification_all_idx on notification (user_id, created_at desc);

create table file (
  id text primary key,
  workspace_id text not null,
  page_id text,
  block_id text,
  uploader_id text not null references app_user(id),
  name text not null,
  mime text not null,
  size_bytes integer not null check (size_bytes >= 0),
  sha256 text not null check (length(sha256) = 64 and sha256 not glob '*[^0-9a-f]*'),
  storage_key text not null,
  width integer,
  height integer,
  status text not null default 'pending' check (status in ('pending','ready','quarantined','deleted')),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text
);
create index file_page_idx on file (page_id) where deleted_at is null;
create index file_hash_idx on file (workspace_id, sha256);

create table share_link (
  id text primary key,
  workspace_id text not null,
  page_id text,
  kind text not null check (kind in ('page','publish')),
  slug text not null unique,
  token_hash text unique,
  role text not null default 'view' check (role in ('view','comment')),
  password_hash text,
  allow_index integer not null default 0 check (allow_index in (0,1)),
  max_uses integer check (max_uses is null or max_uses > 0),
  use_count integer not null default 0 check (use_count >= 0),
  expires_at text,
  revoked_at text,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_used_at text,
  foreign key (page_id) references page(id) on delete set null
);

create table audit_event (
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
  prev_hash text,
  hash text not null unique,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  foreign key (prev_hash) references audit_event(hash)
);
-- Append-only triggers reject UPDATE/DELETE; the hash chain covers the prior row (ADR-021).
create trigger audit_event_no_update before update on audit_event begin
  select raise(abort, 'audit_event is append-only');
end;
create trigger audit_event_no_delete before delete on audit_event begin
  select raise(abort, 'audit_event is append-only');
end;
create index audit_ws_idx on audit_event (workspace_id, created_at desc);
create index audit_target_idx on audit_event (target_type, target_id, created_at desc);

create table email_verification_token (
  id text primary key,
  user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  expires_at text not null,
  used_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

create table password_reset_token (
  id text primary key,
  user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  expires_at text not null,
  used_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

create table workspace_invite (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  email text not null,
  workspace_role text not null default 'member' check (workspace_role in ('admin','member')),
  teamspace_id text,
  teamspace_role text check (teamspace_role in ('admin','editor','commenter','viewer')),
  page_id text,
  page_role text check (page_role in ('full','edit','comment','view')),
  token_hash text not null unique,
  invited_by text not null references app_user(id),
  expires_at text not null,
  accepted_at text,
  revoked_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
create index workspace_invite_email_idx on workspace_invite (workspace_id, lower(email)) where accepted_at is null and revoked_at is null;

create table page_slug_alias (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  slug text not null,
  page_id text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null,
  unique (workspace_id, slug),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);

create table page_link (
  id text primary key,
  workspace_id text not null,
  source_page_id text not null,
  target_page_id text,
  target_title text,
  block_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  foreign key (workspace_id, source_page_id) references page(workspace_id, id) on delete cascade
);
create index page_link_target_idx on page_link (target_page_id, source_page_id);

create table user_page_state (
  user_id text not null references app_user(id) on delete cascade,
  page_id text not null references page(id) on delete cascade,
  workspace_id text not null,
  last_opened_at text,
  favorited_at text,
  primary key (user_id, page_id)
);
create index user_page_recent_idx on user_page_state (user_id, last_opened_at desc);
create index user_page_fav_idx on user_page_state (user_id, favorited_at desc) where favorited_at is not null;

create table idempotency_key (
  workspace_id text not null,
  actor_id text not null,
  key text not null,
  request_hash text not null,
  status integer not null,
  response text check (response is null or json_valid(response)),
  resource_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null,
  primary key (workspace_id, actor_id, key)
);
create index idempotency_expiry_idx on idempotency_key (expires_at);

create table job (
  id text primary key,
  workspace_id text,
  kind text not null,
  payload text not null default '{}' check (json_valid(payload)),
  status text not null default 'pending' check (status in ('pending','running','done','failed','dead')),
  run_after text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  attempts integer not null default 0,
  max_attempts integer not null default 5,
  locked_by text,
  locked_until text,
  last_error text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  finished_at text
);
create index job_ready_idx on job (run_after) where status = 'pending';

create table lease (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  block_id text not null,
  field text not null default 'text' check (length(field) > 0),
  holder_id text not null references app_user(id) on delete cascade,
  conn_id text,
  expires_at text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (page_id, block_id, field),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, block_id) references block(page_id, id) on delete cascade
);
-- Hub fast path; this row is the fallback for reconnect and hub restart, not a per-op lock.
create index lease_expiry_idx on lease (expires_at);

create table if not exists schema_migration (
  version integer primary key,
  name text not null,
  checksum text not null,
  applied_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

-- SQLite FTS5, written in the same transaction as block/page changes.
create virtual table block_fts using fts5(
  block_id unindexed,
  page_id unindexed,
  workspace_id unindexed,
  title,
  body,
  tokenize = 'unicode61 remove_diacritics 2',
  prefix = '2 3'
);

create virtual table page_fts using fts5(
  page_id unindexed,
  workspace_id unindexed,
  title,
  body,
  tokenize = 'unicode61 remove_diacritics 2',
  prefix = '2 3'
);
