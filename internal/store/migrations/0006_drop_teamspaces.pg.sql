-- Migration 0006: Remove Teamspaces completely in favor of flat Workspaces.

UPDATE page
  SET owner_member_id = NULL
  WHERE owner_member_id IS NOT NULL
    AND EXISTS (
      SELECT 1 FROM membership m
      WHERE m.id = page.owner_member_id AND m.teamspace_id IS NOT NULL
    );

DELETE FROM membership WHERE teamspace_id IS NOT NULL;

DROP INDEX IF EXISTS membership_ts_uq;
DROP INDEX IF EXISTS membership_ws_uq;
DROP INDEX IF EXISTS membership_ws_single_owner_uq;

ALTER TABLE membership DROP COLUMN IF EXISTS teamspace_id CASCADE;
ALTER TABLE membership ADD CONSTRAINT membership_role_check CHECK (role IN ('owner','admin','member','guest'));
CREATE UNIQUE INDEX IF NOT EXISTS membership_ws_uq ON membership (workspace_id, user_id);
CREATE UNIQUE INDEX IF NOT EXISTS membership_ws_single_owner_uq ON membership (workspace_id) WHERE role = 'owner';

ALTER TABLE page DROP COLUMN IF EXISTS teamspace_id CASCADE;
ALTER TABLE workspace_invite DROP COLUMN IF EXISTS teamspace_id CASCADE;
ALTER TABLE workspace_invite DROP COLUMN IF EXISTS teamspace_role CASCADE;

DROP TABLE IF EXISTS teamspace CASCADE;
