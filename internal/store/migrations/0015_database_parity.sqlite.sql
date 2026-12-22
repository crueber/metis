-- Migration 0015: Database parity (SQLite).
-- 1) Expand property.type CHECK constraint to all 20 property types.
-- 2) Expand view.kind CHECK constraint to all 6 view kinds.
-- 3) Add view_config.aggregations and view_config.view_options JSON columns.
-- 4) Create row_relation join table for 1-way and 2-way relation properties.
-- 5) Create collection_template table for per-database row templates.

-- 1. Rebuild property with expanded type CHECK constraint.
CREATE TABLE property_new (
  id text primary key,
  workspace_id text not null,
  collection_id text not null,
  name text not null,
  type text not null check (type in (
    'title','text','number','select','status','date','person','checkbox',
    'multi_select','url','email','phone','files',
    'created_time','created_by','last_edited_time','last_edited_by',
    'relation','rollup','formula'
  )),
  config text not null default '{}' check (json_valid(config)),
  position text not null,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
INSERT INTO property_new (id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at)
  SELECT id, workspace_id, collection_id, name, type, config, position, created_at, updated_at, deleted_at
  FROM property;
DROP TABLE property;
ALTER TABLE property_new RENAME TO property;
CREATE UNIQUE INDEX property_name_uq ON property (collection_id, lower(name)) WHERE deleted_at IS NULL;
CREATE UNIQUE INDEX property_title_uq ON property (collection_id) WHERE type = 'title' AND deleted_at IS NULL;

-- 2. Rebuild view with expanded kind CHECK constraint.
CREATE TABLE view_new (
  id text primary key,
  workspace_id text not null,
  collection_id text not null,
  name text not null,
  slug text not null,
  kind text not null check (kind in ('table','board','list','calendar','gallery','timeline')),
  position text not null,
  created_by text not null references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
INSERT INTO view_new (id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at, deleted_at)
  SELECT id, workspace_id, collection_id, name, slug, kind, position, created_by, created_at, updated_at, deleted_at
  FROM view;
DROP TABLE view;
ALTER TABLE view_new RENAME TO view;
CREATE UNIQUE INDEX view_slug_uq ON view (collection_id, slug) WHERE deleted_at IS NULL;

-- 3. Add aggregations and view_options to view_config.
ALTER TABLE view_config ADD COLUMN aggregations text not null default '{}' check (json_valid(aggregations));
ALTER TABLE view_config ADD COLUMN view_options text not null default '{}' check (json_valid(view_options));

-- 4. Create row_relation table after property rebuild so all foreign keys resolve cleanly.
CREATE TABLE IF NOT EXISTS row_relation (
  workspace_id text not null,
  source_row_page_id text not null,
  property_id text not null,
  target_row_page_id text not null,
  position integer not null default 0,
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  primary key (source_row_page_id, property_id, target_row_page_id),
  foreign key (workspace_id, source_row_page_id) references page(workspace_id, id) on delete cascade,
  foreign key (workspace_id, property_id) references property(workspace_id, id) on delete cascade,
  foreign key (workspace_id, target_row_page_id) references page(workspace_id, id) on delete cascade
);
CREATE INDEX IF NOT EXISTS row_relation_target_idx ON row_relation (workspace_id, target_row_page_id, property_id);
CREATE INDEX IF NOT EXISTS row_relation_prop_idx ON row_relation (workspace_id, property_id, source_row_page_id);

-- 5. Create collection_template table.
CREATE TABLE IF NOT EXISTS collection_template (
  id text primary key,
  workspace_id text not null,
  collection_id text not null,
  name text not null,
  icon text not null default '',
  default_values text not null default '{}' check (json_valid(default_values)),
  blocks_json text not null default '[]' check (json_valid(blocks_json)),
  is_default integer not null default 0 check (is_default in (0,1)),
  position text not null default 'V',
  created_by text references app_user(id),
  created_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  updated_at text not null default (strftime('%Y-%m-%dT%H:%M:%fZ','now')),
  deleted_at text,
  unique (workspace_id, id),
  foreign key (workspace_id, collection_id) references collection(workspace_id, id) on delete cascade
);
CREATE INDEX IF NOT EXISTS collection_template_coll_idx ON collection_template (collection_id, position) WHERE deleted_at IS NULL;
