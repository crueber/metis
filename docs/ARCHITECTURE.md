# Architecture Summary

Metis is a local-first, offline-first personal and team knowledge management system built in Go with dual-topology storage (SQLite WAL + FTS5 for standalone/small installs, or PostgreSQL + `tsvector` GIN + Valkey 8 + private S3/RustFS for scaled clusters per ADR-034) and server-rendered `html/template` views progressively enhanced by vanilla ES module islands (`editor`, `comments`, `quickfind`, `dbview`, `inbox`, `chrome`) and lazy block plugins.

For the full specification, see [docs/plan/05-architecture.md](plan/05-architecture.md), [docs/plan/06-data-model.md](plan/06-data-model.md), [docs/plan/07-api-and-sync.md](plan/07-api-and-sync.md), [docs/plan/08-permissions-and-security.md](plan/08-permissions-and-security.md), [docs/plan/13-decisions.md](plan/13-decisions.md), and [docs/plan/14-pre-ga-scale-architecture.md](plan/14-pre-ga-scale-architecture.md).

## Dual-Target Shape

Both targets compile from the exact same `internal/*` and `web/*` packages:

1. **Standalone Desktop (`cmd/metis-desktop`, Wails v3)**:
   - Mounts `internal/server.Handler` directly into Wails `AssetOptions.Handler` (`wails://`) with **zero listening TCP ports**, zero external backend, and zero OIDC/SMTP dependency for local use (`FederationAllowPrivateNetwork` defaults to `true`, opt out via `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0`, so optional remote federation can reach LAN/split-DNS servers). Single-user local edits bypass collaborative text leases via `LeaseManager.SetDisabled(true)` while federated remote tabs still participate in remote leases.
   - Bridges `internal/realtime.Hub` onto Wails' native in-process event bus across all authorized local workspaces via a wildcard local sink (`wsID == ""`).
   - Auto-bootstraps a local Owner principal, private workspace, and `0600` `<DataDir>/secret.key` in the OS user data directory, and automatically resumes the last visited local or federated workspace (`ResumeHomePath` / `GET /`).

2. **Self-Hosted Sharing Server & CLI (`cmd/metis`, `CGO_ENABLED=0`)**:
   - Single static binary providing `serve`, `migrate`, `migrate-data`, `backup`, `restore`, `user`, `doctor`, `version`, `auth`, `workspaces`, `pages`, `search`, `db`, `comment`, `mcp` (stdio), and `--skill`.
   - HTTP listener binds `127.0.0.1:8080` behind a TLS reverse proxy (Caddy or nginx); admin metrics/pprof bind `127.0.0.1:9090`.
   - Production hosted mode (`METIS_MODE=server`, `METIS_DEV=0`) uses **OIDC-only** authentication (`internal/oidc`, Passage-first with Authentik/Keycloak compatibility; email/password login removed in server mode) and enforces fail-closed SMTP TLS (`METIS_SMTP_TLS=auto` uses implicit TLS on `:465` and requires `STARTTLS` on other ports).

## Request Lifecycle & Trust Boundary

- **Edge / Proxy**: Terminates TLS 1.2+, enforces HSTS and 26 MiB body cap, strips/sets forwarded headers (`METIS_TRUST_PROXY=1`), blocks `/metrics`, `/debug`, and `data/`, disables buffering for `/api/v1/ws`, and optionally handles internal blob streaming (`METIS_BLOB_ACCEL_HEADER=X-Accel-Redirect`) against private S3/RustFS.
- **Server / Auth**: Hosted login runs via `GET /auth/oidc/login` and `/auth/oidc/callback` mapping OIDC groups (`metis_admin`, `metis_user`, `metis_guest`). Browser sessions use `__Host-metis_session`, HMAC-bound double-submit CSRF (`__Host-metis_csrf` + `X-CSRF-Token`), Origin validation, and rate limiters. Built-in OAuth 2.1 AS (`/oauth/register`, `/oauth/authorize` PKCE `S256`, `/oauth/token`) issues `mts_at_`/`mts_rt_` Bearer tokens for `/mcp` (`internal/mcpserver`) and `/r/{connID}/...` cross-host federation.
- **Authorization**: Every route declares an explicit capability in `internal/server/routes.go`; middleware enforces session/workspace membership & admin baselines while handlers enforce resource-level checks through the flat workspace + page ACL engine (`page_acl` -> collection -> workspace role -> general access, plus `edit_protected`/`protect_managers`, ADR-033), failing closed with `404`/`403`.
- **Share & Public Isolation**: `/s/{token}`, canonical `/pub/{workspace_slug}/{id}` (CSPRNG 12-hex opaque IDs on new publishes), and legacy unambiguous `/pub/{slug}` stay outside session upgrade flows, render through allowlisted read-only view models, and authorize embedded media via scoped share tokens/cookies.

## Dual-Topology Storage & Realtime (ADR-034)

- **Topology A — Single-Node / Standalone (`SQLite WAL` + `LocalFSBackend` + in-process `Hub`)**:
  - `data/metis.db` with `auto_vacuum=INCREMENTAL`, `journal_size_limit=64 MiB`, `synchronous=FULL`, `foreign_keys=ON`, `busy_timeout=5000`, one writer pool (`MaxOpenConns(1)`), a concurrent reader pool, OS file locking (`data/metis.lock`, skipped by `metis mcp`), and trigger-maintained external-content `FTS5` (`block_fts` over `block(plain_text)` + title-only `page_fts` on SQLite).
  - Page history (`block_revision`) uses compact backwards differential payloads (`"_rd":1` with key-level `props_patch`/`props_del` in `before`, derivable `plain_text` omitted, `after = NULL`) reconstructed backwards from live blocks across both SQLite and PostgreSQL, with 24-hour batched cleanup of empty insert-only pages (`skip_insert_revisions` for bulk creates).
  - Content-addressed blobs under `data/blobs/aa/bb/<sha256>` (plus excluded derived `?size=thumb|preview` renditions under `blobs/variants/`, encoding opaque PNG variants as quality-85 JPEG).
- **Topology B — Scaled Multi-Replica (`PostgreSQL` + `Valkey 8` + `S3 / RustFS`)**:
  - **PostgreSQL (`pgx/v5`)**: Single-source ANSI SQL via `internal/store/dialect.go` (`?` -> `$N` rebinding), title-only `page.search` + `block.search` `tsvector` GIN search, session advisory lock migrations (`NNNN_*.pg.sql`), and optional read-replica pool (`METIS_DB_READ_URL`). `metis migrate-data` migrates SQLite + local blobs cleanly to Postgres + S3 with row/checksum verification.
  - **Valkey 8 (`internal/realtime`)**: Node-refcounted `page:<id>` pub/sub, distributed block edit leases, cluster WS/export tickets, and debounced `page_watch` `user:<id>` edit notifiers.
  - **Private S3 / RustFS (`internal/blob`)**: Pure-stdlib AWS SigV4 `s3` backend (`METIS_BLOB_BACKEND=s3`) kept strictly private behind reverse-proxy `X-Accel-Redirect` offload.
- **Audit Log**: Append-only `audit_event` table protected by `BEFORE UPDATE`/`DELETE` triggers and a SHA-256 hash chain covering workspace and `"system"`-scoped authentication events, verified by `metis doctor --verify` and the scheduled `audit_digest` job.

## Dependency Direction

- `cmd/metis-desktop` is the **only** package permitted to import `github.com/wailsapp/wails/v3`.
- `internal/server` and `internal/view` sit at the HTTP/HTML boundary and depend inward on domain packages (`internal/oidc`, `internal/mcpserver`, `internal/acl`, `internal/page`, etc.).
- `internal/store` and domain packages (`internal/auth`, `internal/audit`, `internal/ids`, `internal/config`, `internal/mailer`, `internal/metrics`, `internal/jobs`, `internal/blob`, etc.) NEVER import `internal/server` or `internal/view`.
- Enforced automatically by `internal/archtest`.
