# Self-Hosting, OIDC & Operations

A hosted Metis server acts as both a team's shared workspace hub and an optional hosted Web UI where users get their own default private workspace (`metis_admin` / `metis_user`) and can also connect cross-host to other Metis instances.

> **Important:** Production server mode (`METIS_MODE=server`, `METIS_DEV=0`) requires OIDC (`METIS_OIDC_ISSUER` and `METIS_OIDC_CLIENT_ID`). Email/password login and self-signup are completely removed in hosted server mode.

For operational SLOs, upgrade/rollback checklists, and scaling details, see [Operations Runbook](OPERATIONS.md) and [Architecture Summary](ARCHITECTURE.md).

---

## Hosted Workspace Server & Web UI Setup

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

Build `dist/metis` (`CGO_ENABLED=0`) or install the `.deb`/`.rpm` package (which installs `/usr/local/bin/metis`, systemd unit [`deploy/systemd/metis.service`](../deploy/systemd/metis.service), and `/etc/metis/metis.env`):

```sh
make build-server
cp .env.example metis.env
# Edit metis.env with METIS_BASE_URL, METIS_SECRET_KEY, and METIS_OIDC_*
./dist/metis serve --config ./metis.env
```

Or on Linux packages:

```sh
sudo dpkg -i metis_*.deb    # or: sudo rpm -i metis-*.rpm
# Edit /etc/metis/metis.env with METIS_BASE_URL, METIS_SECRET_KEY, and METIS_OIDC_*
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

#### Notes for Passage / Authentik / Keycloak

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

Run `metis serve` on `127.0.0.1:8080` and terminate TLS in front of it. Reference configs are in [`deploy/proxy/Caddyfile`](../deploy/proxy/Caddyfile) and [`deploy/proxy/nginx.conf`](../deploy/proxy/nginx.conf). Set `METIS_TRUST_PROXY=1`, restrict `METIS_TRUSTED_PROXY_CIDRS` to your reverse proxy, and set `METIS_BASE_URL` to your exact public HTTPS origin so OIDC redirect URLs, CSRF Origin checks, and OAuth metadata match.

- `/healthz` reports liveness and `/readyz` verifies database readiness, migrations, and search indexes.
- Admin telemetry (`http://127.0.0.1:9090/metrics` and `/debug/pprof/`) stays bound to loopback.
- **Private S3 / RustFS object storage & reverse-proxy offload:** Set `METIS_BLOB_BACKEND=s3` with `METIS_BLOB_S3_ENDPOINT`, `METIS_BLOB_S3_BUCKET`, `METIS_BLOB_S3_REGION`, `METIS_BLOB_S3_ACCESS_KEY`, `METIS_BLOB_S3_SECRET_KEY`, and `METIS_BLOB_S3_PATH_STYLE=true` to store uploads and derived `?size=thumb|preview` image variants on private RustFS/S3 without adding any SDK dependencies. Pair with `METIS_BLOB_ACCEL_HEADER=X-Accel-Redirect` and `METIS_BLOB_ACCEL_PREFIX=/_internal_blobs` so Metis authorizes `/f/{fileID}` and lets your reverse proxy stream bytes directly from private RustFS (zero public S3 exposure).

### Backups & restore drills

The server snapshots every 15 minutes (or hourly on standalone desktop with `DesktopRetentionPolicy` `1/7/0/0` and idle-skipping when `ContentFingerprint` is unchanged) with `VACUUM INTO`, `PRAGMA quick_check;` verification, a SHA-256 blob manifest, and reverse-differential local compaction (`METISRD2` `.rdelta.gz`), and supports encrypted off-host shipping (`METIS_BACKUP_TARGET` + `METIS_BACKUP_AGE_RECIPIENT` or dedicated `METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY` using `METISENC2` manifest-authenticated XChaCha20-Poly1305; never falls back to `METIS_SECRET_KEY`). See [`docs/OPERATIONS.md`](OPERATIONS.md), [`docs/runbooks/restore-drill.md`](runbooks/restore-drill.md), and [`docs/runbooks/restore-drill-record.md`](runbooks/restore-drill-record.md).
