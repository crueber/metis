-- Migration 0005: OIDC identity columns, shared workspaces, page edit protection,
-- cross-host federation connections, and built-in OAuth 2.1 authorization server tables.

-- 1. OIDC identity and instance tier columns on app_user.
ALTER TABLE app_user ADD COLUMN oidc_issuer TEXT;
ALTER TABLE app_user ADD COLUMN oidc_subject TEXT;
ALTER TABLE app_user ADD COLUMN oidc_tier TEXT NOT NULL DEFAULT 'metis_user'
  CHECK (oidc_tier IN ('metis_admin','metis_user','metis_guest'));
CREATE UNIQUE INDEX IF NOT EXISTS app_user_oidc_uq
  ON app_user (oidc_issuer, oidc_subject)
  WHERE oidc_issuer IS NOT NULL AND oidc_subject IS NOT NULL;

-- 2. Shared vs private workspace distinction and canonical owner reference.
ALTER TABLE workspace ADD COLUMN kind TEXT NOT NULL DEFAULT 'private'
  CHECK (kind IN ('private','shared','local'));
ALTER TABLE workspace ADD COLUMN owner_user_id TEXT REFERENCES app_user(id);

-- 3. Individual page edit-protection controls.
ALTER TABLE page ADD COLUMN edit_protected INTEGER NOT NULL DEFAULT 0
  CHECK (edit_protected IN (0,1));
ALTER TABLE page ADD COLUMN protect_managers INTEGER NOT NULL DEFAULT 0
  CHECK (protect_managers IN (0,1));

-- 4. Cross-host federated remote server connections (desktop and hosted).
CREATE TABLE IF NOT EXISTS remote_connection (
  id TEXT PRIMARY KEY,
  user_id TEXT NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  name TEXT NOT NULL,
  server_url TEXT NOT NULL,
  client_id TEXT NOT NULL DEFAULT '',
  access_token_enc BLOB,
  refresh_token_enc BLOB,
  expires_at TEXT,
  last_synced_at TEXT,
  created_at TEXT NOT NULL,
  updated_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS remote_conn_user_idx ON remote_connection (user_id, created_at ASC);

-- 5. Built-in OAuth 2.1 Authorization Server tables (delegates to OIDC, protects /mcp).
CREATE TABLE IF NOT EXISTS oauth_client (
  client_id TEXT PRIMARY KEY,
  client_name TEXT NOT NULL DEFAULT '',
  redirect_uris TEXT NOT NULL DEFAULT '[]',
  grant_types TEXT NOT NULL DEFAULT '["authorization_code","refresh_token"]',
  token_endpoint_auth_method TEXT NOT NULL DEFAULT 'none',
  created_at TEXT NOT NULL
);

CREATE TABLE IF NOT EXISTS oauth_auth_code (
  code_hash TEXT PRIMARY KEY,
  client_id TEXT NOT NULL REFERENCES oauth_client(client_id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  redirect_uri TEXT NOT NULL,
  scope TEXT NOT NULL DEFAULT '',
  resource TEXT NOT NULL DEFAULT '',
  code_challenge TEXT NOT NULL,
  code_challenge_method TEXT NOT NULL DEFAULT 'S256',
  expires_at TEXT NOT NULL,
  used_at TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_code_exp_idx ON oauth_auth_code (expires_at);

CREATE TABLE IF NOT EXISTS oauth_token (
  id TEXT PRIMARY KEY,
  client_id TEXT NOT NULL REFERENCES oauth_client(client_id) ON DELETE CASCADE,
  user_id TEXT NOT NULL REFERENCES app_user(id) ON DELETE CASCADE,
  access_token_hash TEXT NOT NULL UNIQUE,
  refresh_token_hash TEXT UNIQUE,
  scope TEXT NOT NULL DEFAULT '',
  resource TEXT NOT NULL DEFAULT '',
  access_expires_at TEXT NOT NULL,
  refresh_expires_at TEXT,
  revoked_at TEXT,
  created_at TEXT NOT NULL
);
CREATE INDEX IF NOT EXISTS oauth_token_user_idx ON oauth_token (user_id, created_at DESC);
