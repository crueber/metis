-- Migration 0015: Database parity (PostgreSQL).
-- 1) Expand property.type CHECK constraint to all 20 property types.
-- 2) Expand view.kind CHECK constraint to all 6 view kinds.
-- 3) Add view_config.aggregations and view_config.view_options JSONB columns.
-- 4) Create row_relation join table for 1-way and 2-way relation properties.
-- 5) Create collection_template table for per-database row templates.

DO $$
DECLARE
  cname text;
BEGIN
  SELECT c.conname INTO cname
  FROM pg_constraint c
  JOIN pg_class t ON c.conrelid = t.oid
  JOIN pg_namespace n ON n.oid = t.relnamespace
  WHERE t.relname = 'property'
    AND n.nspname = current_schema()
    AND c.contype = 'c'
    AND pg_get_constraintdef(c.oid) LIKE '%type%';
  IF cname IS NOT NULL THEN
    EXECUTE format('ALTER TABLE property DROP CONSTRAINT %I', cname);
  END IF;
END $$;

ALTER TABLE property ADD CONSTRAINT property_type_check CHECK (type IN (
  'title','text','number','select','status','date','person','checkbox',
  'multi_select','url','email','phone','files',
  'created_time','created_by','last_edited_time','last_edited_by',
  'relation','rollup','formula'
));

DO $$
DECLARE
  cname text;
BEGIN
  SELECT c.conname INTO cname
  FROM pg_constraint c
  JOIN pg_class t ON c.conrelid = t.oid
  JOIN pg_namespace n ON n.oid = t.relnamespace
  WHERE t.relname = 'view'
    AND n.nspname = current_schema()
    AND c.contype = 'c'
    AND pg_get_constraintdef(c.oid) LIKE '%kind%';
  IF cname IS NOT NULL THEN
    EXECUTE format('ALTER TABLE view DROP CONSTRAINT %I', cname);
  END IF;
END $$;

ALTER TABLE view ADD CONSTRAINT view_kind_check CHECK (kind IN ('table','board','list','calendar','gallery','timeline'));

ALTER TABLE view_config ADD COLUMN IF NOT EXISTS aggregations jsonb NOT NULL DEFAULT '{}'::jsonb;
ALTER TABLE view_config ADD COLUMN IF NOT EXISTS view_options jsonb NOT NULL DEFAULT '{}'::jsonb;

CREATE TABLE IF NOT EXISTS row_relation (
  workspace_id uuid NOT NULL,
  source_row_page_id uuid NOT NULL,
  property_id uuid NOT NULL,
  target_row_page_id uuid NOT NULL,
  position integer NOT NULL DEFAULT 0,
  created_at timestamptz NOT NULL DEFAULT now(),
  PRIMARY KEY (source_row_page_id, property_id, target_row_page_id),
  FOREIGN KEY (workspace_id, source_row_page_id) REFERENCES page(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (workspace_id, property_id) REFERENCES property(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED,
  FOREIGN KEY (workspace_id, target_row_page_id) REFERENCES page(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS row_relation_target_idx ON row_relation (workspace_id, target_row_page_id, property_id);
CREATE INDEX IF NOT EXISTS row_relation_prop_idx ON row_relation (workspace_id, property_id, source_row_page_id);

CREATE TABLE IF NOT EXISTS collection_template (
  id uuid PRIMARY KEY,
  workspace_id uuid NOT NULL,
  collection_id uuid NOT NULL,
  name text NOT NULL,
  icon text NOT NULL DEFAULT '',
  default_values jsonb NOT NULL DEFAULT '{}'::jsonb,
  blocks_json jsonb NOT NULL DEFAULT '[]'::jsonb,
  is_default boolean NOT NULL DEFAULT false,
  position text COLLATE "C" NOT NULL DEFAULT 'V',
  created_by uuid REFERENCES app_user(id),
  created_at timestamptz NOT NULL DEFAULT now(),
  updated_at timestamptz NOT NULL DEFAULT now(),
  deleted_at timestamptz,
  UNIQUE (workspace_id, id),
  FOREIGN KEY (workspace_id, collection_id) REFERENCES collection(workspace_id, id) ON DELETE CASCADE DEFERRABLE INITIALLY DEFERRED
);
CREATE INDEX IF NOT EXISTS collection_template_coll_idx ON collection_template (collection_id, position) WHERE deleted_at IS NULL;
