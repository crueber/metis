-- Enforce at most one workspace-level owner per workspace (BE-27 / SEC-14).
CREATE UNIQUE INDEX IF NOT EXISTS membership_ws_single_owner_uq
  ON membership (workspace_id)
  WHERE teamspace_id IS NULL AND role = 'owner';
