-- Migration 0011: Preserve forwarding aliases for /pub/{oldWS}/{slug} URLs
-- when a published page moves across workspaces.

CREATE TABLE IF NOT EXISTS publish_slug_alias (
  id                UUID PRIMARY KEY,
  old_workspace_id  UUID NOT NULL REFERENCES workspace(id) ON DELETE CASCADE,
  old_slug          TEXT NOT NULL,
  share_link_id     UUID NOT NULL REFERENCES share_link(id) ON DELETE CASCADE,
  created_at        TIMESTAMPTZ NOT NULL DEFAULT now(),
  expires_at        TIMESTAMPTZ NOT NULL,
  UNIQUE (old_workspace_id, old_slug)
);

CREATE INDEX IF NOT EXISTS publish_slug_alias_link_idx ON publish_slug_alias (share_link_id);
