-- Prepared Postgres v2 delta migration pair matching docs/plan/06-data-model.md §3 and §9.

create table workspace (
  id uuid primary key,
  slug text not null unique
    check (length(slug) between 2 and 39 and slug ~ '^[a-z0-9][a-z0-9-]*$'),
  name text not null,
  plan text not null default 'standard',
  acl_epoch bigint not null default 1,
  tree_version bigint not null default 1,
  settings jsonb not null default '{}'::jsonb,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz
);

create table app_user (
  id uuid primary key,
  email text not null,
  password_hash text,
  email_verified_at timestamptz,
  display_name text not null,
  avatar_color text not null default '#5B6068',
  timezone text not null default 'UTC',
  preferences jsonb not null default '{}'::jsonb,
  is_instance_admin boolean not null default false,
  session_version bigint not null default 1,
  last_seen_at timestamptz,
  created_at timestamptz not null default now(),
  deactivated_at timestamptz
);
create unique index app_user_email_uq on app_user (lower(email));

create table session (
  id uuid primary key,
  user_id uuid not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  active_workspace_id uuid references workspace(id),
  session_version bigint not null default 1,
  user_agent text,
  ip text,
  created_at timestamptz not null default now(),
  last_seen_at timestamptz not null default now(),
  expires_at timestamptz not null,
  revoked_at timestamptz
);
create index session_user_idx on session (user_id, expires_at desc);

create table teamspace (
  id uuid primary key,
  workspace_id uuid not null references workspace(id) on delete cascade,
  slug text not null,
  name text not null,
  color text not null default '#C25934',
  icon text,
  default_role text not null default 'viewer' check (default_role in ('editor','commenter','viewer')),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  archived_at timestamptz,
  deleted_at timestamptz,
  unique (workspace_id, slug),
  unique (workspace_id, id)
);

create table membership (
  id uuid primary key,
  workspace_id uuid not null references workspace(id) on delete cascade,
  teamspace_id uuid,
  user_id uuid not null references app_user(id) on delete cascade,
  role text not null,
  invited_by uuid references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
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
  id uuid primary key,
  workspace_id uuid not null references workspace(id) on delete cascade,
  teamspace_id uuid,
  parent_page_id uuid,
  collection_id uuid,
  owner_member_id uuid,
  general_role text check (general_role in ('view','comment','edit')),
  kind text not null default 'doc' check (kind in ('doc','collection','row')),
  title text not null default '',
  icon text,
  slug text not null,
  depth smallint not null default 0 check (depth between 0 and 9),
  restricted boolean not null default false,
  row_number bigint check (row_number is null or row_number > 0),
  order_key text collate "C" not null,
  version bigint not null default 1,
  acl_epoch bigint not null default 1,
  created_by uuid not null references app_user(id),
  updated_by uuid not null references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  archived_at timestamptz,
  deleted_at timestamptz,
  search tsvector,
  unique (workspace_id, id),
  foreign key (workspace_id, teamspace_id) references teamspace(workspace_id, id) on delete cascade,
  foreign key (workspace_id, parent_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, owner_member_id) references membership(workspace_id, id)
);
create unique index page_slug_uq on page (workspace_id, slug) where deleted_at is null;
create index page_tree_idx on page (workspace_id, parent_page_id, order_key) where deleted_at is null;
create index page_collection_idx on page (collection_id, order_key) where kind = 'row' and deleted_at is null;
create unique index page_row_number_uq on page (collection_id, row_number) where kind = 'row' and deleted_at is null;
create index page_owner_idx on page (workspace_id, owner_member_id, order_key)
  where owner_member_id is not null and deleted_at is null;
create index page_search_gin on page using gin (search);

create table page_acl (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  user_id uuid not null references app_user(id) on delete cascade,
  role text not null check (role in ('full','edit','comment','view')),
  created_by uuid references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  unique (page_id, user_id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index page_acl_user_idx on page_acl (user_id, page_id);

create table block (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  parent_block_id uuid,
  depth smallint not null default 0 check (depth between 0 and 4),
  order_key text collate "C" not null,
  type text not null,
  props jsonb not null default '{}'::jsonb,
  plain_text text not null default '',
  version bigint not null default 1,
  created_by uuid not null references app_user(id),
  updated_by uuid not null references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz,
  search tsvector,
  unique (workspace_id, id),
  unique (page_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, parent_block_id) references block(page_id, id) on delete cascade deferrable initially deferred
);
create unique index block_sibling_uq on block
  (page_id, coalesce(parent_block_id, '00000000-0000-0000-0000-000000000000'::uuid), order_key)
  where deleted_at is null;
create index block_page_idx on block (page_id, parent_block_id, order_key) where deleted_at is null;
create index block_search_gin on block using gin (search);

create table block_revision (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  block_id uuid not null,
  page_version bigint not null,
  block_version bigint not null,
  op text not null check (op in ('insert','update_text','update_props','move','delete','restore','split','merge','indent','outdent','convert')),
  op_id text,
  batch_id uuid not null,
  actor_id uuid not null,
  before jsonb,
  after jsonb,
  created_at timestamptz not null default now(),
  unique (block_id, block_version),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index block_rev_page_idx on block_revision (page_id, page_version desc);

create table collection (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  name text not null,
  schema_version bigint not null default 1,
  row_id_prefix text not null default 'MET' check (length(row_id_prefix) between 2 and 6),
  row_seq bigint not null default 0,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz,
  unique (workspace_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id)
);

alter table page add constraint page_collection_fk
  foreign key (workspace_id, collection_id) references collection(workspace_id, id);

create table property (
  id uuid primary key,
  workspace_id uuid not null,
  collection_id uuid not null,
  name text not null,
  type text not null check (type in ('title','text','number','select','status','date','person','checkbox')),
  config jsonb not null default '{}'::jsonb,
  position text collate "C" not null,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index property_name_uq on property (collection_id, lower(name)) where deleted_at is null;
create unique index property_title_uq on property (collection_id) where type = 'title' and deleted_at is null;

create table view (
  id uuid primary key,
  workspace_id uuid not null,
  collection_id uuid not null,
  name text not null,
  slug text not null,
  kind text not null check (kind in ('table','board','list')),
  position text collate "C" not null,
  created_by uuid not null references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index view_slug_uq on view (collection_id, slug) where deleted_at is null;

create table view_config (
  view_id uuid primary key references view(id) on delete cascade,
  workspace_id uuid not null,
  filters jsonb not null default '[]'::jsonb,
  sorts jsonb not null default '[]'::jsonb,
  group_by_property_id uuid,
  visible_property_ids jsonb not null default '[]'::jsonb,
  cover_property_id uuid,
  row_height text not null default 'compact',
  version bigint not null default 1,
  updated_at timestamptz not null default now()
);

create table row_values (
  workspace_id uuid not null,
  row_page_id uuid not null,
  property_id uuid not null,
  value jsonb not null default 'null'::jsonb,
  sort_text text,
  sort_num numeric,
  sort_ts timestamptz,
  version bigint not null default 1,
  updated_at timestamptz not null default now(),
  primary key (row_page_id, property_id),
  foreign key (workspace_id, row_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, property_id) references property(workspace_id, id) on delete cascade
);
create index row_values_text_idx on row_values (property_id, sort_text) where sort_text is not null;
create index row_values_num_idx on row_values (property_id, sort_num) where sort_num is not null;
create index row_values_ts_idx on row_values (property_id, sort_ts) where sort_ts is not null;

create table thread (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  block_id uuid,
  anchor jsonb not null default '{}'::jsonb,
  status text not null default 'open' check (status in ('open','resolved')),
  resolved_by uuid references app_user(id),
  resolved_at timestamptz,
  created_by uuid not null references app_user(id),
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  deleted_at timestamptz,
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index thread_page_idx on thread (page_id, status, created_at) where deleted_at is null;

create table comment (
  id uuid primary key,
  workspace_id uuid not null,
  thread_id uuid not null references thread(id) on delete cascade,
  page_id uuid not null,
  author_id uuid not null references app_user(id),
  body jsonb not null,
  body_text text not null,
  client_op_id text,
  created_at timestamptz not null default now(),
  edited_at timestamptz,
  deleted_at timestamptz,
  unique (thread_id, client_op_id)
);
create index comment_thread_idx on comment (thread_id, created_at) where deleted_at is null;

create table access_request (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  requester_id uuid not null references app_user(id),
  desired_role text not null check (desired_role in ('view','comment','edit')),
  status text not null default 'pending' check (status in ('pending','approved','declined','withdrawn')),
  decided_by uuid references app_user(id),
  decided_at timestamptz,
  created_at timestamptz not null default now(),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create unique index access_request_open_uq on access_request (page_id, requester_id) where status = 'pending';

create table notification (
  id uuid primary key,
  workspace_id uuid not null,
  user_id uuid not null references app_user(id) on delete cascade,
  type text not null check (type in ('mention','reply','access_request','system')),
  actor_id uuid references app_user(id),
  page_id uuid,
  thread_id uuid,
  comment_id uuid,
  access_request_id uuid references access_request(id) on delete cascade,
  is_mention boolean not null default false,
  payload jsonb not null default '{}'::jsonb,
  read_at timestamptz,
  created_at timestamptz not null default now(),
  expires_at timestamptz
);
create index notification_unread_idx on notification (user_id, created_at desc) where read_at is null;
create index notification_all_idx on notification (user_id, created_at desc);

create table file (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid,
  block_id uuid,
  uploader_id uuid not null references app_user(id),
  name text not null,
  mime text not null,
  size_bytes bigint not null check (size_bytes >= 0),
  sha256 text not null check (sha256 ~ '^[0-9a-f]{64}$'),
  storage_key text not null,
  width integer,
  height integer,
  status text not null default 'pending' check (status in ('pending','ready','quarantined','deleted')),
  created_at timestamptz not null default now(),
  deleted_at timestamptz
);
create index file_page_idx on file (page_id) where deleted_at is null;
create index file_hash_idx on file (workspace_id, sha256);

create table share_link (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid,
  kind text not null check (kind in ('page','publish')),
  slug text not null unique,
  token_hash text unique,
  role text not null default 'view' check (role in ('view','comment')),
  password_hash text,
  allow_index boolean not null default false,
  max_uses bigint check (max_uses is null or max_uses > 0),
  use_count bigint not null default 0 check (use_count >= 0),
  expires_at timestamptz,
  revoked_at timestamptz,
  created_by uuid not null references app_user(id),
  created_at timestamptz not null default now(),
  last_used_at timestamptz,
  foreign key (page_id) references page(id) on delete set null
);

create table audit_event (
  id uuid primary key,
  workspace_id uuid not null,
  actor_id uuid references app_user(id),
  actor_kind text not null default 'user' check (actor_kind in ('user','system','share_link','anonymous')),
  action text not null,
  target_type text not null,
  target_id text,
  outcome text not null default 'allow' check (outcome in ('allow','deny','error')),
  request_id text,
  metadata jsonb not null default '{}'::jsonb,
  ip text,
  user_agent text,
  prev_hash text,
  hash text not null unique,
  created_at timestamptz not null default now(),
  foreign key (prev_hash) references audit_event(hash)
);

create or replace function audit_event_reject_mutation() returns trigger as $$
begin
  raise exception 'audit_event is append-only';
end;
$$ language plpgsql;

create trigger audit_event_no_update before update on audit_event
  for each row execute function audit_event_reject_mutation();
create trigger audit_event_no_delete before delete on audit_event
  for each row execute function audit_event_reject_mutation();

create index audit_ws_idx on audit_event (workspace_id, created_at desc);
create index audit_target_idx on audit_event (target_type, target_id, created_at desc);

create table email_verification_token (
  id uuid primary key,
  user_id uuid not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  expires_at timestamptz not null,
  used_at timestamptz,
  created_at timestamptz not null default now()
);

create table password_reset_token (
  id uuid primary key,
  user_id uuid not null references app_user(id) on delete cascade,
  token_hash text not null unique,
  expires_at timestamptz not null,
  used_at timestamptz,
  created_at timestamptz not null default now()
);

create table workspace_invite (
  id uuid primary key,
  workspace_id uuid not null references workspace(id) on delete cascade,
  email text not null,
  workspace_role text not null default 'member' check (workspace_role in ('admin','member')),
  teamspace_id uuid,
  teamspace_role text check (teamspace_role in ('admin','editor','commenter','viewer')),
  page_id uuid,
  page_role text check (page_role in ('full','edit','comment','view')),
  token_hash text not null unique,
  invited_by uuid not null references app_user(id),
  expires_at timestamptz not null,
  accepted_at timestamptz,
  revoked_at timestamptz,
  created_at timestamptz not null default now()
);
create index workspace_invite_email_idx on workspace_invite (workspace_id, lower(email)) where accepted_at is null and revoked_at is null;

create table page_slug_alias (
  id uuid primary key,
  workspace_id uuid not null references workspace(id) on delete cascade,
  slug text not null,
  page_id uuid not null,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  unique (workspace_id, slug),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);

create table page_link (
  id uuid primary key,
  workspace_id uuid not null,
  source_page_id uuid not null,
  target_page_id uuid,
  target_title text,
  block_id uuid,
  created_at timestamptz not null default now(),
  foreign key (workspace_id, source_page_id) references page(workspace_id, id) on delete cascade
);
create index page_link_target_idx on page_link (target_page_id, source_page_id);

create table user_page_state (
  user_id uuid not null references app_user(id) on delete cascade,
  page_id uuid not null references page(id) on delete cascade,
  workspace_id uuid not null,
  last_opened_at timestamptz,
  favorited_at timestamptz,
  primary key (user_id, page_id)
);
create index user_page_recent_idx on user_page_state (user_id, last_opened_at desc);
create index user_page_fav_idx on user_page_state (user_id, favorited_at desc) where favorited_at is not null;

create table idempotency_key (
  workspace_id uuid not null,
  actor_id uuid not null,
  key text not null,
  request_hash text not null,
  status integer not null,
  response jsonb,
  resource_id uuid,
  created_at timestamptz not null default now(),
  expires_at timestamptz not null,
  primary key (workspace_id, actor_id, key)
);
create index idempotency_expiry_idx on idempotency_key (expires_at);

create table job (
  id uuid primary key,
  workspace_id uuid,
  kind text not null,
  payload jsonb not null default '{}'::jsonb,
  status text not null default 'pending' check (status in ('pending','running','done','failed','dead')),
  run_after timestamptz not null default now(),
  attempts integer not null default 0,
  max_attempts integer not null default 5,
  locked_by text,
  locked_until timestamptz,
  last_error text,
  created_at timestamptz not null default now(),
  finished_at timestamptz
);
create index job_ready_idx on job (run_after) where status = 'pending';

create table lease (
  id uuid primary key,
  workspace_id uuid not null,
  page_id uuid not null,
  block_id uuid not null,
  field text not null default 'text' check (length(field) > 0),
  holder_id uuid not null references app_user(id) on delete cascade,
  conn_id text,
  expires_at timestamptz not null,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now(),
  unique (page_id, block_id, field),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, block_id) references block(page_id, id) on delete cascade
);
create index lease_expiry_idx on lease (expires_at);

create table if not exists schema_migration (
  version bigint primary key,
  name text not null,
  checksum text not null,
  applied_at timestamptz not null default now()
);
