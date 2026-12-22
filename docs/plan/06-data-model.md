# 06 — Data Model

Status: decision draft for v1. Canonical DDL is SQLite, the v1 runtime. Postgres is the v2/scale dialect behind the same repositories; its deltas are in §9, and the paired migrations are prepared but not a GA gate. Related: [05-architecture](05-architecture.md), [07-api-and-sync](07-api-and-sync.md).

Labels: **Decision**, **Proposal**, **Assumption**.

## 1. Modeling decisions

- **D1** UUIDv7 primary keys, generated in Go. Time-ordered keys keep B-tree inserts local and make cursors stable. No database extensions, no sequences.
- **D2** `workspace_id` on every tenant-owned table, including join tables. Composite foreign keys carry it where a cross-workspace reference would be a security bug.
- **D3** A database row is a `page` with `kind='row'` and `collection_id` set. Rows inherit page permissions, comments, files, and sharing instead of becoming a second content type.
- **D4** Pages and blocks are separate trees. A page tree (`parent_page_id`) drives the sidebar; a block tree (`parent_block_id`) drives document structure. Both use fractional order keys.
- **D5** Block content lives in typed `props` JSON (SQLite `text`, Postgres `jsonb`); the block type registry validates it. The schema is not a column per block type.
- **D6** Rich text is a span array, never HTML. Plain text is projected into a column for search.
- **D7** Revisions are append-only and carry `before`/`after`; there is no mutable "history" table.
- **D8** Soft delete (`deleted_at`) for user content, hard purge by job after 30 days. Security and sharing events are append-only.
- **D9** All timestamps are UTC. The database stores instants; the UI renders relative times ("12m ago").
- **D10** No cross-page block moves in v1. Move is within a page; duplicating across pages copies blocks with new ids.
- **D11** Workspace roles live in `membership`; direct page grants live in `page_acl`; `page.restricted` caps a subtree with its explicit page ACL (teamspaces were removed in Migration `0006_drop_teamspaces` per ADR-033). Page depth is capped at 10.

## 2. Entity-relationship diagram

```mermaid
erDiagram
  WORKSPACE ||--o{ MEMBERSHIP : grants
  APP_USER ||--o{ MEMBERSHIP : holds
  PAGE ||--o{ PAGE : parents
  WORKSPACE ||--o{ PAGE : owns
  PAGE ||--o{ BLOCK : renders
  BLOCK ||--o{ BLOCK_REVISION : logs
  PAGE ||--o{ COLLECTION : hosts
  COLLECTION ||--o{ PROPERTY : defines
  COLLECTION ||--o{ VIEW : saves
  VIEW ||--|| VIEW_CONFIG : configures
  PAGE ||--o{ ROW_VALUES : row
  PROPERTY ||--o{ ROW_VALUES : value
  PAGE ||--o{ THREAD : anchors
  THREAD ||--o{ COMMENT : contains
  APP_USER ||--o{ COMMENT : writes
  PAGE ||--o{ SHARE_LINK : exposes
  PAGE ||--o{ PAGE_ACL : grants
  PAGE ||--o{ LEASE : leases
  APP_USER ||--o{ LEASE : holds
  APP_USER ||--o{ NOTIFICATION : receives
  PAGE ||--o{ FILE : attaches
  PAGE ||--o{ PAGE_LINK : links
  PAGE ||--o{ USER_PAGE_STATE : visits
  WORKSPACE ||--o{ AUDIT_EVENT : records
```

`membership` carries workspace roles (`owner`/`admin`/`member`/`guest`) since Migration `0006_drop_teamspaces` (ADR-033). Direct page grants live in `page_acl` (the most-specific ACL layer); `page.restricted` caps every descendant with the page's explicit ACL. `ACCESS_REQUEST`, `JOB`, and `LEASE` are operational and omitted from the diagram except for the lease relationship.

## 3. Canonical DDL (v1 baseline; see Migrations `0005`–`0017` for current schema)

The DDL below shows the v1 initial baseline (`0001`); later forward-only migrations add OIDC/OAuth/edit-protection (`0005`), drop `teamspace` and `teamspace_id`/`teamspace_role` (`0006_drop_teamspaces`, ADR-033), scope `share_link.slug` per workspace (`0007`), add Postgres `tsvector` + `page_watch` (`0008`–`0010`), expand collections in `0015_database_parity` to 20 `property.type` values, 6 `view.kind` values (`table`, `board`, `list`, `calendar`, `gallery`, `timeline`), `view_config.{aggregations,view_options}`, `row_relation`, and `collection_template`, add `0016_collab_parity` (`comment_reaction`, `page_meta_revision`, `remote_outbox`), and add `0017_sites_templates` (`page_template` and `share_link.{include_subpages,custom_slug,allow_duplicate}`). SQLite runs with `PRAGMA foreign_keys=ON`. IDs are 36-character UUIDv7 text; timestamps are ISO-8601 UTC text with milliseconds; JSON is text validated by `json_valid`; booleans are integer 0/1. §9 gives the Postgres delta. SQLite has no `alter table ... add constraint`, so the page→collection FK is inline and resolves the forward reference; parents are inserted before children.

```sql
create table workspace (
  id text primary key, slug text not null unique
    check (length(slug) between 2 and 39 and slug glob '[a-z0-9]*' and slug not glob '*[^a-z0-9-]*'),
  name text not null, plan text not null default 'standard',
  acl_epoch integer not null default 1,
  tree_version integer not null default 1,
  settings text not null default '{}' check (json_valid(settings)),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text
);
create table app_user (
  id text primary key, email text not null, password_hash text,
  email_verified_at text,
  display_name text not null, avatar_color text not null default '#5B6068',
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
  id text primary key, user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique, active_workspace_id text references workspace(id),
  session_version integer not null default 1,
  user_agent text, ip text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_seen_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null, revoked_at text
);
create index session_user_idx on session (user_id, expires_at desc);
create table teamspace (
  id text primary key, workspace_id text not null references workspace(id) on delete cascade,
  slug text not null, name text not null, color text not null default '#C25934', icon text,
  default_role text not null default 'viewer' check (default_role in ('editor','commenter','viewer')),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  archived_at text, deleted_at text, unique (workspace_id, slug), unique (workspace_id, id)
);
-- Teamspaces are flat in v1: no parent_teamspace_id.
create table membership (
  id text primary key, workspace_id text not null references workspace(id) on delete cascade,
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
  id text primary key, workspace_id text not null references workspace(id) on delete cascade,
  teamspace_id text, parent_page_id text, collection_id text,
  owner_member_id text,
  general_role text check (general_role in ('view','comment','edit')),
  kind text not null default 'doc' check (kind in ('doc','collection','row')),
  title text not null default '', icon text, slug text not null,
  depth smallint not null default 0 check (depth between 0 and 9),
  restricted integer not null default 0 check (restricted in (0,1)),
  row_number integer check (row_number is null or row_number > 0),
  order_key text not null, version integer not null default 1,
  acl_epoch integer not null default 1,
  created_by text not null references app_user(id), updated_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  archived_at text, deleted_at text,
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
  id text primary key, workspace_id text not null, page_id text not null,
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
  id text primary key, workspace_id text not null, page_id text not null,
  parent_block_id text,
  depth smallint not null default 0 check (depth between 0 and 4),
  order_key text not null, type text not null,
  props text not null default '{}' check (json_valid(props)),
  plain_text text not null default '',
  version integer not null default 1,
  created_by text not null references app_user(id), updated_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text, unique (workspace_id, id), unique (page_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, parent_block_id) references block(page_id, id) on delete cascade
);
create unique index block_sibling_uq on block
  (page_id, coalesce(parent_block_id, '00000000-0000-0000-0000-000000000000'), order_key)
  where deleted_at is null;
create index block_page_idx on block (page_id, parent_block_id, order_key) where deleted_at is null;
create table block_revision (
  id text primary key, workspace_id text not null, page_id text not null, block_id text not null,
  page_version integer not null, block_version integer not null,
  op text not null check (op in ('insert','update_text','update_props','move','delete','restore','split','merge','indent','outdent','convert')),
  op_id text, batch_id text not null, actor_id text not null,
  before text check (before is null or json_valid(before)),
  after text check (after is null or json_valid(after)),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (block_id, block_version),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index block_rev_page_idx on block_revision (page_id, page_version desc);
create table collection (
  id text primary key, workspace_id text not null, page_id text not null,
  name text not null, schema_version integer not null default 1,
  row_id_prefix text not null default 'MET' check (length(row_id_prefix) between 2 and 6),
  row_seq integer not null default 0,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text, unique (workspace_id, id),
  foreign key (workspace_id, page_id) references page(workspace_id, id)
);
-- row_id_prefix + page.row_number form the human row ID, e.g. MET-042.
create table property (
  id text primary key, workspace_id text not null, collection_id text not null,
  name text not null,
  type text not null check (type in ('title','text','number','select','status','date','person','checkbox')),
  config text not null default '{}' check (json_valid(config)), position text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text, unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index property_name_uq on property (collection_id, lower(name)) where deleted_at is null;
create unique index property_title_uq on property (collection_id) where type = 'title' and deleted_at is null;
create table view (
  id text primary key, workspace_id text not null, collection_id text not null,
  name text not null, slug text not null,
  kind text not null check (kind in ('table','board','list')),
  position text not null, created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text, unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
create unique index view_slug_uq on view (collection_id, slug) where deleted_at is null;
create table view_config (
  view_id text primary key references view(id) on delete cascade, workspace_id text not null,
  filters text not null default '[]' check (json_valid(filters)),
  sorts text not null default '[]' check (json_valid(sorts)),
  group_by_property_id text, visible_property_ids text not null default '[]' check (json_valid(visible_property_ids)),
  cover_property_id text, row_height text not null default 'compact',
  version integer not null default 1,
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
create table row_values (
  workspace_id text not null, row_page_id text not null, property_id text not null,
  value text not null default 'null' check (json_valid(value)),
  sort_text text, sort_num numeric, sort_ts text,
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
  id text primary key, workspace_id text not null, page_id text not null, block_id text,
  anchor text not null default '{}' check (json_valid(anchor)),
  status text not null default 'open' check (status in ('open','resolved')),
  resolved_by text references app_user(id), resolved_at text,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create index thread_page_idx on thread (page_id, status, created_at) where deleted_at is null;
create table comment (
  id text primary key, workspace_id text not null, thread_id text not null references thread(id) on delete cascade,
  page_id text not null, author_id text not null references app_user(id),
  body text not null check (json_valid(body)), body_text text not null, client_op_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  edited_at text, deleted_at text,
  unique (thread_id, client_op_id)
);
create index comment_thread_idx on comment (thread_id, created_at) where deleted_at is null;
create table access_request (
  id text primary key, workspace_id text not null, page_id text not null,
  requester_id text not null references app_user(id),
  desired_role text not null check (desired_role in ('view','comment','edit')),
  status text not null default 'pending' check (status in ('pending','approved','declined','withdrawn')),
  decided_by text references app_user(id), decided_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create unique index access_request_open_uq on access_request (page_id, requester_id) where status = 'pending';
create table notification (
  id text primary key, workspace_id text not null, user_id text not null references app_user(id) on delete cascade,
  type text not null check (type in ('mention','reply','access_request','system')),
  actor_id text references app_user(id), page_id text, thread_id text, comment_id text,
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
  id text primary key, workspace_id text not null, page_id text, block_id text,
  uploader_id text not null references app_user(id), name text not null, mime text not null,
  size_bytes integer not null check (size_bytes >= 0),
  sha256 text not null check (length(sha256) = 64 and sha256 not glob '*[^0-9a-f]*'),
  storage_key text not null,
  width integer, height integer,
  status text not null default 'pending' check (status in ('pending','ready','quarantined','deleted')),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text
);
create index file_page_idx on file (page_id) where deleted_at is null;
create index file_hash_idx on file (workspace_id, sha256);
create table share_link (
  id text primary key, workspace_id text not null, page_id text,
  kind text not null check (kind in ('page','publish')), slug text not null unique,
  token_hash text unique, role text not null default 'view' check (role in ('view','comment')),
  password_hash text, allow_index integer not null default 0 check (allow_index in (0,1)),
  max_uses integer check (max_uses is null or max_uses > 0),
  use_count integer not null default 0 check (use_count >= 0),
  expires_at text, revoked_at text,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  last_used_at text,
  foreign key (page_id) references page(id) on delete set null
);
create table audit_event (
  id text primary key, workspace_id text not null, actor_id text references app_user(id),
  actor_kind text not null default 'user' check (actor_kind in ('user','system','share_link','anonymous')),
  action text not null, target_type text not null, target_id text,
  outcome text not null default 'allow' check (outcome in ('allow','deny','error')),
  request_id text,
  metadata text not null default '{}' check (json_valid(metadata)), ip text, user_agent text,
  prev_hash text, hash text not null unique,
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
  id text primary key, user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique, expires_at text not null, used_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
create table password_reset_token (
  id text primary key, user_id text not null references app_user(id) on delete cascade,
  token_hash text not null unique, expires_at text not null, used_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
create table workspace_invite (
  id text primary key, workspace_id text not null references workspace(id) on delete cascade,
  email text not null, workspace_role text not null default 'member' check (workspace_role in ('admin','member')),
  teamspace_id text, teamspace_role text check (teamspace_role in ('admin','editor','commenter','viewer')),
  page_id text, page_role text check (page_role in ('full','edit','comment','view')),
  token_hash text not null unique, invited_by text not null references app_user(id),
  expires_at text not null, accepted_at text, revoked_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
create index workspace_invite_email_idx on workspace_invite (workspace_id, lower(email)) where accepted_at is null and revoked_at is null;
create table page_slug_alias (
  id text primary key, workspace_id text not null references workspace(id) on delete cascade,
  slug text not null, page_id text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null,
  unique (workspace_id, slug),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
create table page_link (
  id text primary key, workspace_id text not null, source_page_id text not null,
  target_page_id text, target_title text, block_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  foreign key (workspace_id, source_page_id) references page(workspace_id, id) on delete cascade
);
create index page_link_target_idx on page_link (target_page_id, source_page_id);
create table user_page_state (
  user_id text not null references app_user(id) on delete cascade,
  page_id text not null references page(id) on delete cascade,
  workspace_id text not null, last_opened_at text, favorited_at text,
  primary key (user_id, page_id)
);
create index user_page_recent_idx on user_page_state (user_id, last_opened_at desc);
create index user_page_fav_idx on user_page_state (user_id, favorited_at desc) where favorited_at is not null;
create table idempotency_key (
  workspace_id text not null, actor_id text not null, key text not null,
  request_hash text not null, status integer not null, response text check (response is null or json_valid(response)),
  resource_id text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  expires_at text not null,
  primary key (workspace_id, actor_id, key)
);
create index idempotency_expiry_idx on idempotency_key (expires_at);
create table job (
  id text primary key, workspace_id text, kind text not null,
  payload text not null default '{}' check (json_valid(payload)),
  status text not null default 'pending' check (status in ('pending','running','done','failed','dead')),
  run_after text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  attempts integer not null default 0, max_attempts integer not null default 5,
  locked_by text, locked_until text, last_error text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')), finished_at text
);
create index job_ready_idx on job (run_after) where status = 'pending';
create table lease (
  id text primary key, workspace_id text not null, page_id text not null, block_id text not null,
  field text not null default 'text' check (length(field) > 0),
  holder_id text not null references app_user(id) on delete cascade,
  conn_id text, expires_at text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (page_id, block_id, field),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade,
  foreign key (page_id, block_id) references block(page_id, id) on delete cascade
);
-- Hub fast path; this row is the fallback for reconnect and hub restart, not a per-op lock.
create index lease_expiry_idx on lease (expires_at);
create table schema_migration (
  version integer primary key, name text not null, checksum text not null,
  applied_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);
```

## 4. Table reference

| Table | Purpose | Key columns |
|---|---|---|
| `workspace` | tenant root, slug and ACL epoch | `id`, `slug`, `acl_epoch` |
| `app_user` | global identity (`user` is reserved in Postgres; 08 calls it `users`) | `id`, `email`, `password_hash`, `session_version` |
| `session` | hashed login sessions; version checked against `app_user` | `token_hash`, `user_id`, `expires_at`, `session_version` |
| `teamspace` | *(removed in Migration `0006_drop_teamspaces`, ADR-033)* | `—` |
| `membership` | workspace roles only (since Migration `0006`) | `workspace_id`, `user_id`, `role` (`owner`/`admin`/`member`/`guest`) |
| `page` | doc, collection host, or row; private pages carry `owner_member_id` | `workspace_id`, `parent_page_id`, `collection_id`, `general_role`, `owner_member_id`, `restricted`, `row_number`, `version` |
| `page_acl` | direct page grants (the most-specific ACL layer) | `page_id`, `user_id`, `role` |
| `page_template` | reusable workspace starter page templates (`0017_sites_templates`) | `workspace_id`, `name`, `blocks_json`, `created_by` |
| `block` | one document block | `page_id`, `parent_block_id`, `order_key`, `type`, `version` |
| `block_revision` | append-only before/after log | `block_id`, `block_version`, `page_version` |
| `page_meta_revision` | page title/icon/cover history snapshot (`0016_collab_parity`) | `page_id`, `page_version`, `before_*`, `after_*` |
| `collection` | database schema attached to a page | `page_id`, `name`, `row_id_prefix`, `row_seq` |
| `property` | typed column; 8 v1 baseline types expanded to 20 in `0015` | `collection_id`, `type`, `config` |
| `view` | saved table/board/list/calendar/gallery/timeline (`0015`) | `collection_id`, `slug`, `kind`, `position` |
| `view_config` | compound filters, multi-sorts, grouping, aggregations, view options | `view_id`, `filters`, `sorts`, `aggregations`, `view_options` |
| `row_values` | cell value plus sort projections | `row_page_id`, `property_id`, `value` |
| `row_relation` | indexed directed/2-way row links (`0015_database_parity`) | `property_id`, `source_row_page_id`, `target_row_page_id` |
| `collection_template` | reusable database row starter templates (`0015_database_parity`) | `collection_id`, `name`, `default_values`, `starter_blocks`, `is_default` |
| `thread` | comment thread anchored to a block/selection | `page_id`, `block_id`, `anchor`, `status` |
| `comment` | rich-span message in a thread | `thread_id`, `author_id`, `body` |
| `comment_reaction` | emoji reactions on comments (`0016_collab_parity`) | `comment_id`, `user_id`, `emoji` |
| `remote_outbox` | durable federated offline sync queue (`0016_collab_parity`) | `device_seq`, `conn_id`, `page_id`, `state`, `body` |
| `notification` | inbox item | `user_id`, `type`, `read_at` |
| `access_request` | approve/decline page access | `page_id`, `requester_id`, `status` |
| `file` | uploaded blob metadata | `sha256`, `storage_key`, `page_id` |
| `share_link` | page/publish links | `slug`, `token_hash`, `role`, `expires_at` |
| `audit_event` | security and sharing trail; hash-chained | `action`, `target_type`, `target_id`, `prev_hash`, `hash` |
| `page_link` | backlink index | `source_page_id`, `target_page_id` |
| `user_page_state` | recent and favorites | `user_id`, `page_id`, `last_opened_at` |
| `idempotency_key` | replay-safe mutations | `(workspace_id, actor_id, key)` |
| `job` | durable background work | `kind`, `status`, `run_after` |
| `lease` | hub fallback for text leases | `page_id`, `block_id`, `field`, `holder_id`, `expires_at` |
| `schema_migration` | applied DDL ledger | `version`, `checksum` |

## 5. Block tree and order keys

**Decision.** Sibling order is a base-62 fractional key stored on each child. No parent row holds an array, so inserting or moving one block updates one row.

- Alphabet: `0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz`, which is ascending in ASCII. Keys are compared as bytes: SQLite `BINARY`, Postgres `COLLATE "C"`. Locale collations are never used for `order_key`.
- A key denotes the fraction `0.d1d2...` in base 62. The empty string is the lower sentinel `0`, and `"~"` (ASCII 126) is the upper sentinel `1`.
- `KeyBetween(lo, hi)` walks the common prefix, then chooses a digit strictly between the first differing digits. If the digits are adjacent, it emits the lower digit and recurses into the lower suffix, appending a middle digit (`V`, value 31) where needed. It always returns `lo < key < hi`.
- Examples: `between("", "") = "V"`; `between("V", "") = "l"`; `between("V", "l") = "i"`; `between("a", "b") = "aV"`; `between("a", "aV") = "aG"`.
- Append is `between(last, "")`; prepend is `between("", first)`; move is `between(newPrev, newNext)`. The client sends `after_id` (or null), never an integer index. The server derives neighbors inside the write transaction, which makes replay idempotent even if siblings changed.
- Concurrency: the unique sibling index rejects a duplicate key. On conflict the server re-reads neighbors and retries up to 3 times. This is cheap because only one row changes.
- **Rebalance.** A background-maintained guard triggers when any key exceeds 48 bytes or adjacent siblings share a common prefix longer than 40 characters (the wireframe comment names the 48-byte threshold). The server locks the parent's children, assigns evenly spaced 4-digit keys (`0001`, `0002`, ...; 62⁴ ≈ 14.7M siblings), updates them in one transaction, and bumps `page.version`. Rebalance is layout maintenance: it writes no `block_revision` rows and no notifications, only an audit event if it was operator-triggered.
- Block depth is capped at 5 (0–4). A move that would exceed depth or create a cycle is rejected with `422 invalid_move`; cycle detection walks ancestors with a recursive CTE capped at 5.
- Page nesting is capped at 10 (depth 0–9, `page.depth`). A create or move that would make depth 10 is rejected with `422 invalid_depth`. Teamspaces are flat; they do not nest.
- Deleting a block marks the subtree `deleted_at` in one statement using a recursive CTE; restoring uses the same subtree and checks that the parent is live.

**Assumption.** A page has at most 5k live blocks; this is a validation limit enforced by the API and editor, not a structural constraint of the schema. Beyond the initial 500 rendered blocks, siblings lazy-load in 200-block windows.

## 6. Block type registry

`internal/block/registry.go` maps a type name to `{Validate, Render, PlainText, SchemaVersion}`. Registration is explicit at startup; an unknown type is preserved and rendered read-only rather than dropped. v1 types and props:

| Type | Props (JSON) |
|---|---|
| `paragraph` | `{"text":[span...]}` |
| `heading` | `{"level":2,"text":[span...]}` (levels 2–3) |
| `todo` | `{"checked":false,"text":[span...]}` |
| `callout` | `{"icon":"info","tone":"neutral","text":[span...]}` |
| `code` | `{"language":"go","caption":"internal/block/model.go","code":"..."}` |
| `divider` | `{}` |
| `image` | `{"file_id":"uuid","caption":"...","width":800,"height":450}` |
| `file` | `{"file_id":"uuid","name":"Q4.pdf","size_bytes":184320,"mime":"application/pdf"}` |
| `database` | `{"collection_id":"uuid","view_id":"uuid"}` |
| `table` | `{"rows":[[span...]],"header":true}` (static tables; databases use `database`) |

Rules: props ≤ 64 KB, the serialized block ≤ 100 KB, and props nesting ≤ 8 levels; `text` ≤ 10k spans; no HTML strings; code blocks are plain text with a language tag. Each type has a `props_schema_version` integer in props when it changes shape; `Normalize` upgrades old props on read and writes the upgraded form on the next edit. The slash menu in the wireframe maps directly to the first six types.

## 7. Rich-text span format

```json
[
  {"t":"text","v":"Ordering is stored per child as a base-62 fractional "}, {"t":"code","v":"order_key"},
  {"t":"text","v":" rather than rewriting a parent array. "},
  {"t":"mention","id":"3f2c...","v":"@Maya"},
  {"t":"link","href":"/w/acme-metis/p/8f1c...","v":"Q4 Architecture Spec","m":["b"]}
]
```

- Span types: `text`, `code`, `mention`, `link`. Marks on text: `b`, `i`, `s`, `u`. No nested spans, no offsets, no HTML.
- A mention carries the user id; a link carries a workspace-relative path or an external `https` URL. The renderer resolves both, so renames do not break stored text.
- `plain_text` is the concatenation of `v` with a space between entity spans; it feeds FTS and excerpts. It is recomputed in the same transaction on every text change.
- Limits: 100 KB serialized per block, 10k spans, no control characters except `\n` and `\t`. Invalid spans reject the whole op with `422 invalid_spans`.
- Comment bodies use the same format, stored in `comment.body`; `body_text` is the plain projection.
- **Decision:** the server renderer emits only allowlisted tags and escapes every `v`. `template.HTML` is never built from client input anywhere else.

## 8. Revisions, op log, and idempotency

- `page.version` is an internal commit sequence. It increments once per accepted batch, never per block, and backs ETags, `base_version`, and incremental snapshots. The page header displays calm sync state (`Saved`, `Saving…`, `Offline`, `Conflict`) rather than raw commit counts, while consecutive `block_revision` rows by the same actor within 5 minutes collapse into a single logical edit session (ADR-027).
- `block.version` increments for each block touched by an accepted op. Text ops require the client's `block_version` to match; structural ops require the page version.
- `block_revision` is append-only. Every touched block gets one row with `before` and `after` JSON, the batch id, the op id, and the actor. `unique(block_id, block_version)` makes double-apply impossible. `before` enables undo and diff; `after` enables reconstruction without replaying the whole log.
- Reconstruction at page version `v`: for each block take the newest revision with `page_version <= v`; if none, the block did not exist at `v`. Blocks are never hard-deleted before retention expires, so `delete` rows remain readable.
- Retention: 90 days hot, then a nightly job keeps the newest revision per block and deletes the rest. This bounds history storage without losing the ability to restore current state.
- Idempotency has two layers. The HTTP batch key lives in `idempotency_key` with a request hash and stored response for 24 hours; reuse with a different hash returns `409 idempotency_key_reused`. The op-level `op_id` is unique per client and batch; comments use `comment.client_op_id` with `unique(thread_id, client_op_id)`.
- Replay returns the stored status and body with `Idempotent-Replayed: true`. The write transaction is atomic, so a replay never sees half a batch.

## 9. Postgres delta and FTS

Postgres is the v2/scale dialect. The paired `NNNN_name.pg.sql` migrations are maintained from the SQLite schema below but are not a GA gate; cutover triggers are in 05 §5.3.

| v1 SQLite | Postgres v2 | Note |
|---|---|---|
| `text` | `uuid` | 36-char lowercase; app-generated UUIDv7 |
| `text` (ISO-8601) | `timestamptz` | e.g. `2026-11-27T14:03:12.481Z`; app supplies UTC |
| `text` + `json_valid` | `jsonb` | JSONB operators and GIN where useful |
| `integer` 0/1 | `boolean` | explicit conversion in the repository layer |
| `text` (BINARY) | `text collate "C"` | byte order for `order_key` |
| `integer`/`numeric` | `bigint`/`numeric` | UUIDv7 keys, no serial columns |

Additional Postgres rules: `alter table page add constraint page_collection_fk` after `collection` exists (the SQLite DDL inlines it); the block parent FK is `deferrable initially deferred`; regex checks become `~`; `create index concurrently` migrations are marked non-transactional; op batches use `SERIALIZABLE` and `SELECT ... FOR UPDATE` where SQLite relies on its single writer; FTS uses `tsvector` + GIN instead of FTS5. SQLite-specific rules remain: `PRAGMA foreign_keys=ON` on every connection, `BEGIN IMMEDIATE` for writes, and parents inserted before children. **Proposal:** declare all SQLite tables `STRICT`; cost is less flexible ad-hoc storage and more upfront mapping.

```sql
-- SQLite FTS5, written in the same transaction as block changes.
create virtual table block_fts using fts5(
  block_id unindexed, page_id unindexed, workspace_id unindexed, title, body,
  tokenize = 'unicode61 remove_diacritics 2', prefix = '2 3'
);
create virtual table page_fts using fts5(
  page_id unindexed, workspace_id unindexed, title, body,
  tokenize = 'unicode61 remove_diacritics 2', prefix = '2 3'
);
```

Postgres v2 equivalents: `block.search tsvector` and `page.search tsvector`, populated by the app in the same transaction (not generated columns, because title and body come from different rows), with GIN indexes. The `simple` text search configuration is used deliberately: predictable tokenization for mixed-language workspaces, with prefix queries covering the UI's needs. Cost: no stemming; acceptable for titles and short blocks.

## 10. Indexes, constraints, referential rules

Critical indexes beyond primary keys: sibling order (unique, partial), page tree order, page owner, row number, block page order, revision `(page_id, page_version)`, `row_values` typed sort indexes, notification unread partial index, share slug/token unique, audit target and hash, membership two partial uniques, `page_acl (page_id, user_id)`, lease `(page_id, block_id, field)`, idempotency expiry, job ready partial. Every list query must be index-ordered; `EXPLAIN QUERY PLAN` is part of the repository test for the six hottest queries.

Referential rules:
- Tenant-owned rows use composite FKs `(workspace_id, parent_id)` so a page, block, or property cannot point across workspaces. Cost: wider indexes and extra unique constraints on parents.
- Hard purge runs bottom-up in one transaction: leases → revisions → comments/threads → row values → page_acl → blocks → row pages → null `page.collection_id` → collections/properties/views → host pages. User deletes are soft; only the 30-day purge job hard-deletes.
- `thread.block_id` and `file.block_id` intentionally have no FK. A comment or attachment should survive block deletion as an orphan shown in the drawer, not disappear or block the delete.
- `share_link` and `audit_event` are never cascade-deleted with a page; they are revoked/retained for investigation. `audit_event` rejects `UPDATE`/`DELETE` via triggers and carries `prev_hash`/`hash`. A page purge anonymizes `target_id` only after the 400-day audit window.
- Check constraints encode closed vocabularies (`role`, `kind`, `op`, `status`, `type`). Adding a value is a migration, not an app-only change.

## 11. Tenancy, ACL, and soft delete

Authorization resolves most-specific-first (ADR-033, post-Migration `0006`): direct page grant (`page_acl`), then collection, then workspace role (with `edit_protected`/`protect_managers`), then object general access. The first layer that names the principal decides; a lower layer is not merged. A page grant may reduce inherited access (e.g. granting `Can comment` to a workspace `member`); `none` is the evaluation result when a restricted or private page denies, not a stored deny row. There are no explicit deny entries. Role vocabulary is scope-specific: workspace `owner|admin|member|guest` (UI labels: Owner, Manager, User, Guest), page `full|edit|comment|view`. Private pages (`owner_member_id IS NOT NULL`) require ownership or an explicit `page_acl`/`general_role` grant even in shared workspaces. The collection layer is the host page's explicit ACL applied to its rows, so rows inherit the collection's access without a second grant table. `page.restricted` intersects every descendant with that page's `page_acl`; a child cannot be more open than a restricted ancestor. Share links cap at `view`/`comment` and never become a session; `guest` cannot list the workspace. A grant may not exceed the grantor's own role. Only a page `full` grant or workspace `owner`/`admin` may invite or change page access; page `edit` cannot share, publish, or change general access. Only `owner`/`admin` change workspace-level roles (and `owner` is immutable). Any ACL write bumps `workspace.acl_epoch` and the affected `page.acl_epoch`, invalidating the role cache and WebSocket subscriptions.

Archive (`archived_at`) and trash (`deleted_at`) are distinct: archived pages stay readable with an "Archived" banner and disappear from navigation defaults; trashed pages return 410 for 30 days and are purged.

Soft delete semantics:

| Entity | `deleted_at` meaning | Visible to | Hard delete |
|---|---|---|---|
| `page` | trash, subtree hidden from sidebar/search | restore UI and owner/admin | 30 days |
| `block` | removed from document; subtree marked | revision/history readers | with page purge |
| `comment` | tombstone "deleted" in thread | thread participants | 30 days |
| `file` | detached; blob GC eligible | uploader/admin | blob 30 days after last reference |
| `collection`/`property`/`view` | hidden; data retained | database settings | with page purge |
| `share_link` | `revoked_at`, not deleted | audit only | retained |

Unique indexes that must ignore trash are partial (`where deleted_at is null`), so a deleted page's slug can be reused. Restoration checks the slug and sibling key first; on collision the page gets a `-2` suffix and is restored at the end of its parent.

## 12. Migration and retention

v1 migrations are numbered, forward-only, and canonical in SQLite (`0007_add_page_icon.sqlite.sql`). Postgres pairs (`0007_add_page_icon.pg.sql`) are prepared for the v2 path but are not a GA gate. Each runs in a transaction and records a checksum. The pre-migration backup is mandatory; there is no down migration. Expand/contract is required for any change that a rolling deploy might straddle: add nullable column, dual-write, backfill in batches of 1k, switch reads, drop old column in a later release. SQLite DDL is transactional; Postgres DDL is transactional except for `create index concurrently`, which is a separate migration marked non-transactional.

| Data | Retention | Mechanism |
|---|---|---|
| Trashed pages/blocks | 30 days | `purge_trash` daily |
| Block revisions | 90 days hot; newest per block kept | `prune_revisions` nightly |
| Sessions | 30 days absolute, 7 days idle | `prune_sessions` hourly |
| Idempotency keys | 24 hours | `prune_idempotency` hourly |
| Jobs (done/dead) | 7 days | `prune_jobs` daily |
| Notifications | 90 days | `prune_notifications` daily |
| Audit events | 400 days | hash-chained, daily digest off-host, then prune (ADR-021) |
| FTS rows | follow source rows | deleted in the same transaction; rebuild job on corruption |
| Blobs | 30 days after last reference | `gc_blobs` daily, manifest-checked |
| Backups | 48 quarter-hour, 14 daily, 8 weekly, 12 monthly | `backup` job + prune; RPO 15 min, RTO 60 min (30 min goal) |

## Open questions

Resolved in [13-decisions](13-decisions.md): `workspace.tree_version` (06-Q1); rows are pages (06-Q2); no `page_grant` history, `audit_event` suffices (06-Q3); 48-byte rebalance threshold (06-Q4); full-snapshot revisions (06-Q5); no groups or guest principals in v1 (08-Q1/ADR-013).
