# Metis

Metis is a local-first workspace for writing, visual diagramming, whiteboarding, tracking databases, and reviewing work with your team. Pages are built from blocks, lightweight databases live inside pages, diagrams and whiteboards render inline, and comments attach to the exact block they refer to.

It runs as:
- A **cross-platform desktop app** (`Metis`) for **Linux, macOS, and Windows** with no listening TCP port, offline-first SQLite storage, and zero OIDC setup required for local work.
- A **self-hosted workspace server & web UI** (`metis serve` / Docker Compose) using **OIDC-only authentication** (built first for [Passage](https://github.com/crueber/passage), compatible with Authentik and Keycloak), group-tiered access control, shared workspaces, and page-level edit protection.
- A **federated multi-host client**: connect your desktop app *or* hosted web UI to shared workspaces hosted on other Metis servers over OAuth 2.1.
- A **built-in MCP server** for AI agents: `metis mcp` over local stdio (zero listening ports, routing through local and connected remote hosts) and OAuth 2.1 Streamable HTTP `/mcp` on hosted servers.

**Highlights**

- Rich blocks including nested lists, to-dos, code, callouts, tables, PDF embeds, interactive Mermaid-backed **Diagrams**, HTML5 `<canvas>` **Whiteboards**, whole-page PNG export (`Export as PNG`), 2-column slash & block handle menus, and a right-click page context menu.
- Clean unified workspace **Pages** tree, **Workspace Archive (`.zip`) export & import**, and Collections with Table, Board, and List views and eight property types.
- Block-anchored comment threads, `@mentions`, resolve/reopen, and backlinks.
- Quick Find (`⌘K`) and full-text SQLite FTS5 search across pages, blocks, and database rows.
- Group-tiered OIDC access (`metis_admin`, `metis_user`, `metis_guest`), shared workspace roles (`owner`, `manager`, `user`, `guest`), immutable owners, and per-page edit protection (`edit_protected` + owner-controlled `protect_managers`).
- Cross-host federation (`/api/v1/remotes*` and `/r/{connID}/...`) with XChaCha20-Poly1305 encrypted OAuth tokens.
- Built-in ACL-enforced MCP (`metis mcp` stdio + OAuth 2.1 `/mcp`).
- Encrypted off-host backups, an append-only audit hash chain, and a full data/ops CLI (`metis --skill`).

Metis is pre-1.0. See [Status](#status) before relying on it in high-stakes environments.

---

## Architecture at a glance

| Target | Auth & Storage | Networking |
|---|---|---|
| **Desktop App (`cmd/metis-desktop`)** | Offline-first SQLite WAL + blobs in local config dir; auto-bootstraps local `Owner`; **zero OIDC required** | Opens **no TCP ports**; connects outbound only to hosted Metis servers you explicitly link |
| **Hosted Server & Web UI (`cmd/metis serve`)** | Single static binary / Docker container; SQLite WAL (small) or PostgreSQL + Valkey 8 + private RustFS (scaled, ADR-034); **OIDC-only** (`metis_admin`, `metis_user`, `metis_guest`) | Serves SSR HTML + vanilla JS web UI, shared workspaces, `/oauth/*` OAuth 2.1 AS, `/mcp`, `/r/{connID}/...`, and optional reverse-proxy media offload |
| **Local MCP (`metis mcp`)** | Reads local SQLite + `<DataDir>/secret.key` (`0600`) concurrently with Desktop (`NoLock`/`NoScheduler`) | **Stdio JSON-RPC only** (no HTTP listener); accesses local workspaces and forwards remote calls via saved OAuth tokens |

---

## Ways to get Metis

| Path | Best for | Start here |
|---|---|---|
| Desktop app (Linux, macOS, Windows) | Offline private workspaces + connecting to hosted servers | [Desktop app setup](#desktop-app-linux-macos-windows) |
| Hosted server (Docker Compose) | Fastest hosted workspace & web UI deployment | [Docker Compose setup](#docker-compose) |
| Hosted server (binary / systemd) | Linux bare-metal or VM deployment | [Single binary & Linux packages](#single-binary--linux-packages) |
| AI Agent MCP | Claude Desktop, Cursor, or IDE agents | [MCP integration](#mcp-for-ai-agents) |

---

## Hosted Workspace Server & Web UI Setup

A hosted Metis server acts as both a team's shared workspace hub and an optional hosted Web UI where users get their own default private workspace (`metis_admin` / `metis_user`) and can also connect cross-host to other Metis instances.

> **Important:** Production server mode (`METIS_MODE=server`, `METIS_DEV=0`) requires OIDC (`METIS_OIDC_ISSUER` and `METIS_OIDC_CLIENT_ID`). Email/password login and self-signup are completely removed in hosted server mode.

### 1. Docker Compose

```sh
cp .env.example .env
```

Generate a 32-byte secret key and configure OIDC in `.env`:

```dotenv
METIS_BASE_URL=https://notes.example.com
METIS_DOMAIN=notes.example.com
METIS_DEV=0
METIS_SECRET_KEY=<output of: openssl rand -hex 32>

# Passage OIDC (or Authentik / Keycloak)
METIS_OIDC_ISSUER=https://auth.example.com
METIS_OIDC_CLIENT_ID=metis-hosted
METIS_OIDC_CLIENT_SECRET=<your-client-secret>
METIS_OIDC_SCOPES="openid profile email groups"
METIS_OIDC_GROUPS_CLAIM=groups
METIS_OIDC_GROUP_ADMIN=metis_admin
METIS_OIDC_GROUP_USER=metis_user
METIS_OIDC_GROUP_GUEST=metis_guest

# Optional: set to 1 only if connecting cross-host to private/LAN Metis servers
METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0

# SMTP / SMTPS / STARTTLS (required in production METIS_DEV=0)
METIS_MAILER=smtp
METIS_SMTP_ADDR=smtp.example.com:465
METIS_SMTP_FROM="Metis <noreply@example.com>"
METIS_SMTP_USERNAME=noreply@example.com
METIS_SMTP_PASSWORD=<your-smtp-password>
METIS_SMTP_TLS=auto
```

Start with Caddy automatic HTTPS (`--profile tls`):

```sh
docker compose --profile tls up -d
```

For local/LAN testing without Caddy TLS (listening on `127.0.0.1:8080`):

```sh
docker compose up -d --build
curl -fsS http://127.0.0.1:8080/readyz
```

#### SMTP (SMTPS & STARTTLS)

Production server mode (`METIS_DEV=0`) uses `METIS_MAILER=smtp`. Control transport TLS with `METIS_SMTP_TLS`:

- **`auto` (default):** Dials **implicit TLS (`SMTPS`)** automatically when `METIS_SMTP_ADDR` uses port `465`, and upgrades via **`STARTTLS`** when advertised on port `587` or other ports.
- **`implicit`** (aliases: `tls`, `smtps`): Forces implicit TLS on connect for any port (use this for implicit-TLS submission servers running on non-465 ports).
- **`starttls`**: Connects over TCP and requires `STARTTLS` before authentication or sending (fails closed if `STARTTLS` is not advertised).
- **`none`** (alias: `plain`): Disables TLS (only for trusted local development relays such as Mailpit).

All TLS modes enforce TLS 1.2+ with certificate verification, and authentication supports both `AUTH PLAIN` and `AUTH LOGIN`.

#### Prebuilt container images

Prebuilt Linux server images are built in CI and published directly to this repository host's container package registry (under the repository's **Packages** tab — GitHub Container Registry on GitHub, or the Forgejo host's container registry on a Forgejo host). Images are tagged with `latest`, the commit SHA, and release tags (`vX.Y.Z` / `X.Y.Z`).

Using GitHub Container Registry (`ghcr.io`) as an example:

```sh
docker pull ghcr.io/crueber/metis:latest
```

When pulling from another repository host (such as a Forgejo instance), substitute that repository host's registry hostname (`<repo-host>/crueber/metis:latest`). With `compose.yaml` pointing at the published image (or your own registry override), you can also deploy without building locally:

```sh
docker compose pull && docker compose --profile tls up -d
```

### 2. Single binary & Linux packages

Build `dist/metis` (`CGO_ENABLED=0`) or install the `.deb`/`.rpm` package (which installs `/usr/local/bin/metis`, systemd unit [`deploy/systemd/metis.service`](deploy/systemd/metis.service), and `/etc/metis/metis.env`):

```sh
make build-server
cp .env.example metis.env
# Edit metis.env with METIS_BASE_URL, METIS_SECRET_KEY, and METIS_OIDC_*
./dist/metis serve --config ./metis.env
```

Or on Linux packages:

```sh
sudo dpkg -i metis_*.deb    # or: sudo rpm -i metis-*.rpm
# Edit /etc/metis/metis.env with METIS_BASE_URL, METIS_SECRET_KEY, METIS_OIDC_*
sudo systemctl enable --now metis
```

---

## Connecting OIDC (Passage, Authentik, Keycloak)

Metis uses standard OpenID Connect (`Authorization Code` + PKCE `S256`) and reads group memberships from your IdP ID token / UserInfo claims. **[Passage](https://github.com/crueber/passage)** is the primary supported IdP; **Authentik** and **Keycloak** work with the same OIDC configuration.

### 1. Create an OIDC Client in Passage (or Authentik/Keycloak)

Configure a confidential or public OIDC client in your IdP with:

- **Redirect URI / Callback URL:**
  `https://<your-metis-host>/auth/oidc/callback`
  *(Example for local test: `http://localhost:8080/auth/oidc/callback`)*
- **Grant Type:** `authorization_code` (with PKCE `S256`)
- **Scopes:** `openid profile email groups`
- **Groups Claim:** Include group names in the `groups` claim (or set `METIS_OIDC_GROUPS_CLAIM` to match your custom claim name).

### 2. Create and Assign OIDC Groups

Create these three groups in Passage / your IdP (customizable via `METIS_OIDC_GROUP_ADMIN`, `METIS_OIDC_GROUP_USER`, `METIS_OIDC_GROUP_GUEST`):

| OIDC Group | Default Private Workspace? | Can Create Shared Workspaces? | Effective Access |
|---|---|---|---|
| `metis_admin` | Yes | Yes | Full user capabilities + admin privileges across hosted workspaces |
| `metis_user` | Yes | Yes | Private workspace + can create shared workspaces and collaborate |
| `metis_guest` | **No** | **No** | **Strictly view-only**; sees only shared workspaces/pages explicitly granted to them |

Users not in any recognized Metis group are **denied access** (fail-closed) when signing in.

#### Notes for Authentik / Keycloak
- **Passage:** Exposes standard OIDC discovery at `<issuer>/.well-known/openid-configuration` and emits group slugs in `groups` when the `groups` scope is requested.
- **Authentik:** Create an OAuth2/OpenID Provider, attach a Property Mapping or use the built-in `scope-groups` (`groups` claim), and set `METIS_OIDC_ISSUER=https://auth.example.com/application/o/<slug>/`.
- **Keycloak:** Add a Group Membership protocol mapper on the client with Token Claim Name `groups` and Full Group Path **OFF** (so group names match `metis_admin`, `metis_user`, `metis_guest`), then set `METIS_OIDC_ISSUER=https://kc.example.com/realms/<realm>`.

### 3. Shared Workspaces, Member Restriction & Page Edit Protection

Inside the Metis UI:

1. **Create a Shared Workspace:** Users in `metis_admin` or `metis_user` open the bottom-left workspace switcher (`+ New workspace`) or **Settings → Hosted Servers** on a hosted server and select **Shared workspace**. *(Standalone local desktop only creates private workspaces locally unless targeting a connected hosted server.)*
2. **Restrict & Assign Members:** Open **Settings → Members** (shown on hosted shared workspaces). Pick signed-in OIDC users from the directory and assign their workspace role:
   - **Owner:** Full control; **cannot be booted/removed** and **cannot be restricted from editing** any page in the workspace.
   - **Manager:** Admin controls over workspace settings, pages, and members; can remove other Managers, Users, and Guests (never the Owner).
   - **User:** Full read/write access across open pages and collections by default.
   - **Guest:** Strictly **view-only** on explicitly shared workspaces/pages.
3. **Page Edit Protection:** Any Owner or Manager can toggle **Protect from user edits** (`edit_protected`) on an individual page (via the top-bar badge/menu) so `User` members cannot modify it. Only the workspace **Owner** can toggle **Restrict Managers** (`protect_managers`) on a protected page to also lock out `Manager` editors.

---

## Desktop App (Linux, macOS, Windows)

The standalone desktop app embeds the full Metis UI in a native window with **no listening ports** and **no OIDC requirement** for offline local workspaces.

Default data directories:
- **Linux:** `~/.config/Metis`
- **macOS:** `~/Library/Application Support/Metis`
- **Windows:** `%AppData%\Metis`
*(Override anywhere via `METIS_DATA_DIR`.)*

On first launch, Metis initializes your local SQLite WAL database and creates a `0600` key file at `<DataDir>/secret.key` to seal any remote host credentials you add.

### Installing Desktop Builds

Priority platforms supported: **Linux**, **macOS**, and **Windows**.
*(Desktop bundles in pre-1.0 releases are unsigned / unnotarized.)*

**Linux** (requires GTK 4 and WebKitGTK 6.0 runtime libraries):

```sh
tar -xzf metis-desktop-*-linux-*.tar.gz
./metis-desktop-*/metis-desktop
```

**macOS** (11 or later):

```sh
tar -xzf metis-desktop-*-darwin-*.tar.gz
open metis-desktop-*/Metis.app
# Drag Metis.app into /Applications (use Open Anyway if Gatekeeper prompts)
```

**Windows:** Extract the `.tar.gz`/zip archive and run `metis-desktop.exe`.

To build locally from source:

```sh
make build-desktop    # writes dist/metis-desktop (and dist/Metis.app on macOS)
make dev              # launches desktop app directly in dev mode
```

### Connecting Desktop & Hosted Web UI to Hosted Workspaces

You can link any remote Metis server from **either** the Desktop app or the Hosted Web UI:

1. Open the **Workspace Switcher** (bottom-left of the sidebar) and click **+ Connect remote server**, or open **Settings → Hosted Servers**.
2. Enter the server URL (e.g., `https://notes.example.com`) and an optional friendly label (e.g., `Team Host`).
3. Leave the OAuth token blank for **OIDC sign-in (Recommended)** — Metis performs RFC 8414 discovery + Dynamic Client Registration, redirects through your server's OIDC login with PKCE `S256`, and seals an auto-refreshing `mts_at_` / `mts_rt_` token pair with XChaCha20-Poly1305 — or paste an `mts_at_...` OAuth Bearer token directly.
4. Connected remote servers and all shared/private workspaces you can access on them appear directly inside your switcher and **Settings → Hosted Servers**, and open seamlessly via `/r/<connID>/...`.

> **Self-hosted LAN/Docker testing:** Outbound federation in hosted `ModeServer` blocks loopback/RFC1918/link-local targets by default to prevent SSRF (set `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=1` only if you intentionally link private/LAN hosts). Standalone desktop (`metis-desktop`) and `metis mcp` default `--allow-private-network` to `true` so local/split-DNS servers work out of the box (opt out with `--allow-private-network=false` or `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0`).

### Workspace Archive Export & Import

From **Settings → Workspace → Data export & import**, workspace owners/managers can:
- **Export workspace (.zip):** Download a portable archive of all pages, Markdown files, and uploaded blobs (`Metis.app` opens a native OS Save dialog; web browsers download directly). Passwords, sessions, and secrets are excluded.
- **Import workspace (.zip):** Upload a Metis export archive (`.zip`) to restore pages (preserving parent/child hierarchy), validated blocks, and uploaded attachments into the current workspace.

---

## MCP for AI Agents

Metis exposes the same **17 ACL-enforced content tools** across both transports (workspaces list, pages list/get/create/update/delete, FTS5 search, blocks list/create/update/delete including **Diagrams** & **Whiteboards**, file attachments, databases list/query/add-row, and block comments list/add). Workspace creation and member/role management are intentionally excluded from MCP so agents cannot escalate privileges or modify team rosters.

### Option 1: Local Workstation (`metis mcp` over stdio)

Local desktop users do **not** configure OIDC or open any local TCP port. Run `metis mcp` over stdio; it shares `<DataDir>/metis.db` and `<DataDir>/secret.key` safely alongside the running desktop app and automatically exposes **both** your local workspaces **and** every remote hosted workspace you have connected (`remote:<connID>:<workspaceID>`), forwarding remote tool calls with your saved OAuth Bearer token.

Example MCP client configuration (`claude_desktop_config.json`, Cursor, Zed, etc.):

```json
{
  "mcpServers": {
    "metis": {
      "command": "/usr/local/bin/metis",
      "args": ["mcp"]
    }
  }
}
```

Pass `--data-dir /custom/path` if using a non-default data directory. Outbound federation from `metis mcp` and the standalone desktop app defaults `--allow-private-network` to `true` so local/LAN/split-DNS hosted servers work out of the box (opt out with `--allow-private-network=false` or `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0`). Logs go strictly to `stderr`; `stdout` carries JSON-RPC only.

### Option 2: Hosted Server (`/mcp` over OAuth 2.1 Streamable HTTP)

Every hosted Metis server exposes Streamable HTTP MCP at:

```text
https://notes.example.com/mcp
```

Unauthenticated requests return `401 Unauthorized` with an RFC 9728 `WWW-Authenticate: Bearer resource_metadata="..."` challenge. Compliant MCP clients automatically discover:
- `/.well-known/oauth-protected-resource`
- `/.well-known/oauth-authorization-server`
- Dynamic Client Registration (`POST /oauth/register`)
- PKCE `S256` Authorization (`GET /oauth/authorize` -> Passage OIDC login) -> Bearer tokens (`POST /oauth/token`)

Every `/mcp` call executes under the authenticated user's live OIDC tier and workspace/page ACLs (e.g., `metis_guest` is strictly read-only, `user` respects `edit_protected`, and `manager` respects `protect_managers`).

---

## Command-line interface

The `metis` binary provides server operations, offline/remote data workflows, and the stdio MCP bridge.

| Command | Purpose | Common flags |
|---|---|---|
| `metis serve` | Start hosted web UI, API, OAuth 2.1 AS, and `/mcp` listeners | `--config`, `--addr`, `--admin-addr`, `--no-migrate` |
| `metis mcp` | Run local stdio MCP server (local + connected remote hosts) | `--data-dir`, `--db`, `--allow-private-network` (defaults `true`; opt out `=false`) |
| `metis migrate` | Apply pending database migrations and verify search indexes | `--data-dir`, `--db-url`, `--config` |
| `metis migrate-data` | Migrate SQLite/local blobs to PostgreSQL and S3/RustFS with row/hash verification | `--from-db`, `--to-db`, `--from-blobs`, `--to-s3-*`, `--dry-run`, `--verify` |
| `metis backup` | Create `VACUUM INTO` snapshot + blob manifest (`METISENC2` when encrypted) | `--dest`, `--encrypt`, `--key-file`, `--key-env` |
| `metis restore` | Verify manifest, decrypt, check blob SHA-256s, restore DB + blobs, and verify | `--db`, `--target`, `--blobs`, `--decrypt`, `--key`, `--key-file`, `--key-env`, `--age-identity` |
| `metis user` | Create/manage local standalone users | `create`, `--email`, `--name`, `--password-stdin`, `--admin` |
| `metis doctor` | Print redacted config (`--verify` checks integrity, schema, FTS5, audit hash chain) | `--verify`, `--data-dir`, `--db-url` |
| `metis version` | Print build version and commit | none |
| `metis auth` | Store/inspect OAuth Bearer token (`--token-stdin`), status, logout | `--url`, `--token-stdin`, `--workspace`, `--json` |
| `metis workspaces` | List accessible workspaces | `--json`, `--workspace` |
| `metis pages` | Read, create, append, update, or delete pages | `ls`, `get`, `create`, `append`, `update`, `delete` |
| `metis search` | Full-text search across pages and blocks | `--scope`, `--type`, `--limit`, `--workspace` |
| `metis db` | List collections, query rows, and add rows | `ls`, `rows`, `add-row` |
| `metis comment` | List or create block-anchored comments | `ls`, `add` |
| `metis --skill` | Print the complete Markdown manual for scripts & agents | none |

---

## Operating Metis

### Data directory

```text
data/
  metis.db, metis.db-wal, metis.db-shm
  metis.lock             single-instance advisory lock (operational commands; skipped by `metis mcp`)
  secret.key             mode 0600 local encryption key (auto-created in standalone desktop mode)
  blobs/aa/bb/<sha256>   content-addressed uploads
  backups/               snapshots, manifests, pre-migration copies
  exports/, tmp/           generated ZIPs; upload scratch
```

The directory is created with mode `0700`. Back up `metis.db`, `blobs/`, and `secret.key` cleanly (keep backup encryption keys off-host).

### TLS, proxies, and monitoring

Run `metis serve` on `127.0.0.1:8080` and terminate TLS in front of it. Reference configs are in [`deploy/proxy/Caddyfile`](deploy/proxy/Caddyfile) and [`deploy/proxy/nginx.conf`](deploy/proxy/nginx.conf). Set `METIS_TRUST_PROXY=1`, restrict `METIS_TRUSTED_PROXY_CIDRS` to your reverse proxy, and set `METIS_BASE_URL` to your exact public HTTPS origin so OIDC redirect URLs, CSRF Origin checks, and OAuth metadata match.

- `/healthz` reports liveness and `/readyz` verifies SQLite, migrations, and FTS5.
- Admin telemetry (`http://127.0.0.1:9090/metrics` and `/debug/pprof/`) stays bound to loopback.
- **Private S3 / RustFS object storage & reverse-proxy offload:** Set `METIS_BLOB_BACKEND=s3` with `METIS_BLOB_S3_ENDPOINT`, `METIS_BLOB_S3_BUCKET`, `METIS_BLOB_S3_REGION`, `METIS_BLOB_S3_ACCESS_KEY`, `METIS_BLOB_S3_SECRET_KEY`, and `METIS_BLOB_S3_PATH_STYLE=true` to store uploads and derived `?size=thumb|preview` image variants on private RustFS/S3 without adding any SDK dependencies. Pair with `METIS_BLOB_ACCEL_HEADER=X-Accel-Redirect` and `METIS_BLOB_ACCEL_PREFIX=/_internal_blobs` so Metis authorizes `/f/{fileID}` and lets your reverse proxy stream bytes directly from private RustFS (zero public S3 exposure).

### Backups & restore drills

The server snapshots every 15 minutes with `VACUUM INTO` plus a SHA-256 blob manifest and supports encrypted off-host shipping (`METIS_BACKUP_TARGET` + `METIS_BACKUP_AGE_RECIPIENT` or dedicated `METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY` using `METISENC2` manifest-authenticated XChaCha20-Poly1305; never falls back to `METIS_SECRET_KEY`). See [`docs/OPERATIONS.md`](docs/OPERATIONS.md), [`docs/runbooks/restore-drill.md`](docs/runbooks/restore-drill.md), and [`docs/runbooks/restore-drill-record.md`](docs/runbooks/restore-drill-record.md).

---

## Security model

- **Local-first & zero-port desktop:** Standalone desktop opens no sockets and stores data locally; outbound connections happen only when you explicitly link a remote Metis host.
- **Zero third-party JS:** SSR HTML with vanilla ES module islands under strict CSP (`default-src 'none'`, same-origin assets only).
- **OIDC-only hosted identity + OAuth 2.1 PKCE:** Passwords and unauthenticated signups are removed from server mode; OAuth Bearer tokens validate SHA-256 hashes with refresh rotation; federated remote tokens are sealed at rest with XChaCha20-Poly1305 and protected by default-deny SSRF IP/loopback filtering.
- **Deny-by-default routing & append-only audit:** Every route declares an explicit capability wrapper and mutating browser requests require HMAC session-bound CSRF + Origin validation; auth/ACL/federation events write to an append-only hash-chained `audit_event` table.

Report vulnerabilities privately via [SECURITY.md](SECURITY.md).

---

## Development

Prerequisites: Go 1.27+, platform GUI dependencies for Wails v3 desktop builds, and Node/Playwright for E2E checks. See [CONTRIBUTING.md](CONTRIBUTING.md).

| Command | What it checks |
|---|---|
| `make check` | `fmt-check`, `assets-check`, `lint`, `cover-check` (`100%` in `internal/acl`), `repo-check` |
| `make test-slow` | Full `go test -race -count=1 ./...` |
| `make build` | Build `dist/metis` (`CGO_ENABLED=0`), `dist/metis-desktop`, and `dist/Metis.app` (macOS) |
| `make install-smoke` | Clean-environment migration, `/healthz`, `/readyz`, and `metis doctor --verify` |
| `make e2e` | Portable Playwright Chromium smoke checks |
| `make fuzz` | Fuzz targets (`FuzzACL`, `FuzzOrderKey`, `FuzzSpans`, `FuzzURL`) |
| `make security` | `govulncheck` and `gosec` |

Further reading: [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md), [`docs/OPERATIONS.md`](docs/OPERATIONS.md), and [`docs/plan/README.md`](docs/plan/README.md).

## Status

Metis is **pre-1.0** (`0.1.0-dev`). Core features are backed by automated unit, integration, race, coverage, fuzz, Obscura, and Playwright checks, while macOS/Windows desktop builds remain unsigned/unnotarized. Single-node deployments default to SQLite WAL + local disk blobs, while pre-GA horizontal scaling (PostgreSQL + Valkey 8 + private S3/RustFS behind a reverse proxy, already including app-layer batching, scoped presence, lazy sidebar trees, and pure-stdlib S3 `blob.Backend` / `X-Accel-Redirect` offload) is specified in [`docs/plan/14-pre-ga-scale-architecture.md`](docs/plan/14-pre-ga-scale-architecture.md) and **ADR-034**.

## License

MIT License — Copyright © 2026 Christopher Rueber. See [LICENSE](LICENSE), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md), and [CHANGELOG.md](CHANGELOG.md).
