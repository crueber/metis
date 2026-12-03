-- Migration 0006: Remove Teamspaces completely in favor of flat Workspaces.

-- First remap pages owned by a teamspace-scoped membership to the same user's
-- workspace-level membership (when one exists) rather than widening visibility.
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

-- For any remaining page whose former teamspace owner has no workspace-level
-- membership, lock the page down (restricted=true + explicit 'full' grant)
-- instead of clearing owner_member_id and widening access to the workspace.
INSERT INTO page_acl (id, workspace_id, page_id, user_id, role, created_by)
  SELECT
    md5(p.id::text || ':' || m.user_id::text)::uuid,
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
  SET restricted = true,
      owner_member_id = NULL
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
