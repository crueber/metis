-- Allow explicit deny ('none') in page_acl.role per 08-permissions-and-security.md.
CREATE TABLE page_acl_new (
  id text primary key,
  workspace_id text not null,
  page_id text not null,
  user_id text not null references app_user(id) on delete cascade,
  role text not null check (role in ('full','edit','comment','view','none')),
  created_by text references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (page_id, user_id),
  foreign key (workspace_id, page_id) references page(workspace_id, id) on delete cascade
);
INSERT INTO page_acl_new (id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at)
  SELECT id, workspace_id, page_id, user_id, role, created_by, created_at, updated_at FROM page_acl;
DROP TABLE page_acl;
ALTER TABLE page_acl_new RENAME TO page_acl;
CREATE INDEX page_acl_user_idx ON page_acl (user_id, page_id);
