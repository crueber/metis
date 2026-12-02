-- Migration 0005: OIDC identity columns, shared workspaces, page edit protection,
-- cross-host federation connections, and built-in OAuth 2.1 authorization server tables.

alter table app_user add column if not exists oidc_issuer text;
alter table app_user add column if not exists oidc_subject text;
alter table app_user add column if not exists oidc_tier text not null default 'metis_user'
  check (oidc_tier in ('metis_admin','metis_user','metis_guest'));
create unique index if not exists app_user_oidc_uq
  on app_user (oidc_issuer, oidc_subject)
  where oidc_issuer is not null and oidc_subject is not null;

alter table workspace add column if not exists kind text not null default 'private'
  check (kind in ('private','shared','local'));
alter table workspace add column if not exists owner_user_id uuid references app_user(id);

alter table page add column if not exists edit_protected boolean not null default false;
alter table page add column if not exists protect_managers boolean not null default false;

create table if not exists remote_connection (
  id uuid primary key,
  user_id uuid not null references app_user(id) on delete cascade,
  name text not null,
  server_url text not null,
  client_id text not null default '',
  access_token_enc bytea,
  refresh_token_enc bytea,
  expires_at timestamptz,
  last_synced_at timestamptz,
  created_at timestamptz not null default now(),
  updated_at timestamptz not null default now()
);
create index if not exists remote_conn_user_idx on remote_connection (user_id, created_at asc);

create table if not exists oauth_client (
  client_id text primary key,
  client_name text not null default '',
  redirect_uris jsonb not null default '[]'::jsonb,
  grant_types jsonb not null default '["authorization_code","refresh_token"]'::jsonb,
  token_endpoint_auth_method text not null default 'none',
  created_at timestamptz not null default now()
);

create table if not exists oauth_auth_code (
  code_hash text primary key,
  client_id text not null references oauth_client(client_id) on delete cascade,
  user_id uuid not null references app_user(id) on delete cascade,
  redirect_uri text not null,
  scope text not null default '',
  resource text not null default '',
  code_challenge text not null,
  code_challenge_method text not null default 'S256',
  expires_at timestamptz not null,
  used_at timestamptz,
  created_at timestamptz not null default now()
);
create index if not exists oauth_code_exp_idx on oauth_auth_code (expires_at);

create table if not exists oauth_token (
  id uuid primary key,
  client_id text not null references oauth_client(client_id) on delete cascade,
  user_id uuid not null references app_user(id) on delete cascade,
  access_token_hash text not null unique,
  refresh_token_hash text unique,
  scope text not null default '',
  resource text not null default '',
  access_expires_at timestamptz not null,
  refresh_expires_at timestamptz,
  revoked_at timestamptz,
  created_at timestamptz not null default now()
);
create index if not exists oauth_token_user_idx on oauth_token (user_id, created_at desc);
