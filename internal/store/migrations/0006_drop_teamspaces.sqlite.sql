-- Migration 0006: Remove Teamspaces completely in favor of flat Workspaces.
-- Preserves all existing pages (converting any teamspace-scoped pages to normal
-- workspace pages with parent/hierarchy/blocks/comments/ACLs intact).

-- Remap pages owned by a teamspace-scoped membership to the same user's
-- workspace-level membership (when present), otherwise preserve privacy with
-- restricted=1 and an explicit page_acl full grant rather than NULLing owner.
UPDATE page
  SET owner_member_id = (
    SELECT m_ws.id
    FROM membership m_old
    JOIN membership m_ws
      ON m_ws.workspace_id = m_old.workspace_id
     AND m_ws.user_id = m_old.user_id
     AND m_ws.teamspace_id IS NULL
    WHERE m_old.id = page.owner_member_id
      AND m_old.teamspace_id IS NOT NULL
    LIMIT 1
  )
  WHERE owner_member_id IS NOT NULL
    AND EXISTS (
      SELECT 1
      FROM membership m_old
      JOIN membership m_ws
        ON m_ws.workspace_id = m_old.workspace_id
       AND m_ws.user_id = m_old.user_id
       AND m_ws.teamspace_id IS NULL
      WHERE m_old.id = page.owner_member_id
        AND m_old.teamspace_id IS NOT NULL
    );

INSERT INTO page_acl (id, workspace_id, page_id, user_id, role, created_by)
  SELECT
    lower(hex(randomblob(4)) || '-' || hex(randomblob(2)) || '-4' || substr(hex(randomblob(2)), 2) || '-' || substr('89ab', 1 + (abs(random()) % 4), 1) || substr(hex(randomblob(2)), 2) || '-' || hex(randomblob(6))),
    p.workspace_id,
    p.id,
    m.user_id,
    'full',
    m.user_id
  FROM page p
  JOIN membership m ON m.id = p.owner_member_id
  WHERE m.teamspace_id IS NOT NULL
  ON CONFLICT (page_id, user_id) DO NOTHING;

UPDATE page
  SET restricted = 1,
      owner_member_id = NULL
  WHERE owner_member_id IS NOT NULL
    AND EXISTS (
      SELECT 1 FROM membership m
      WHERE m.id = page.owner_member_id AND m.teamspace_id IS NOT NULL
    );

DELETE FROM membership WHERE teamspace_id IS NOT NULL;

-- Rebuild membership without teamspace_id, membership_ts_uq, or teamspace FK.
CREATE TABLE membership_new (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  user_id text not null references app_user(id) on delete cascade,
  role text not null check (role in ('owner','admin','member','guest')),
  invited_by text references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  unique (workspace_id, id)
);

INSERT INTO membership_new (id, workspace_id, user_id, role, invited_by, created_at, updated_at)
  SELECT id, workspace_id, user_id, role, invited_by, created_at, updated_at
  FROM membership;

DROP TABLE membership;
ALTER TABLE membership_new RENAME TO membership;
CREATE UNIQUE INDEX membership_ws_uq ON membership (workspace_id, user_id);
CREATE UNIQUE INDEX membership_ws_single_owner_uq ON membership (workspace_id) WHERE role = 'owner';

-- Rebuild page without teamspace_id or teamspace FK while preserving 0005 columns.
CREATE TABLE page_new (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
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
  edit_protected integer not null default 0 check (edit_protected in (0,1)),
  protect_managers integer not null default 0 check (protect_managers in (0,1)),
  unique (workspace_id, id),
  foreign key (workspace_id, parent_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, owner_member_id) references membership(workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id)
);

INSERT INTO page_new (
  id, workspace_id, parent_page_id, collection_id, owner_member_id,
  general_role, kind, title, icon, slug, depth, restricted, row_number,
  order_key, version, acl_epoch, created_by, updated_by, created_at,
  updated_at, archived_at, deleted_at, edit_protected, protect_managers
)
  SELECT
    id, workspace_id, parent_page_id, collection_id, owner_member_id,
    general_role, kind, title, icon, slug, depth, restricted, row_number,
    order_key, version, acl_epoch, created_by, updated_by, created_at,
    updated_at, archived_at, deleted_at, edit_protected, protect_managers
  FROM page;

DROP TABLE page;
ALTER TABLE page_new RENAME TO page;
CREATE UNIQUE INDEX page_slug_uq ON page (workspace_id, slug) WHERE deleted_at IS NULL;
CREATE INDEX page_tree_idx ON page (workspace_id, parent_page_id, order_key) WHERE deleted_at IS NULL;
CREATE INDEX page_collection_idx ON page (collection_id, order_key) WHERE kind = 'row' AND deleted_at IS NULL;
CREATE UNIQUE INDEX page_row_number_uq ON page (collection_id, row_number) WHERE kind = 'row' AND deleted_at IS NULL;
CREATE INDEX page_owner_idx ON page (workspace_id, owner_member_id, order_key)
  WHERE owner_member_id IS NOT NULL AND deleted_at IS NULL;

-- Rebuild workspace_invite without teamspace_id / teamspace_role.
CREATE TABLE workspace_invite_new (
  id text primary key,
  workspace_id text not null references workspace(id) on delete cascade,
  email text not null,
  workspace_role text not null default 'member' check (workspace_role in ('admin','member')),
  page_id text,
  page_role text check (page_role in ('full','edit','comment','view')),
  token_hash text not null unique,
  invited_by text not null references app_user(id),
  expires_at text not null,
  accepted_at text,
  revoked_at text,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now'))
);

INSERT INTO workspace_invite_new (
  id, workspace_id, email, workspace_role, page_id, page_role,
  token_hash, invited_by, expires_at, accepted_at, revoked_at, created_at
)
  SELECT
    id, workspace_id, email, workspace_role, page_id, page_role,
    token_hash, invited_by, expires_at, accepted_at, revoked_at, created_at
  FROM workspace_invite;

DROP TABLE workspace_invite;
ALTER TABLE workspace_invite_new RENAME TO workspace_invite;
CREATE INDEX workspace_invite_email_idx ON workspace_invite (workspace_id, lower(email))
  WHERE accepted_at IS NULL AND revoked_at IS NULL;

DROP TABLE IF EXISTS teamspace;
