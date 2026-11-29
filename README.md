# Metis

Metis is a local-first workspace for writing, tracking work, and reviewing it with other people. Pages are built from blocks, lightweight databases live inside those pages, and comments attach to the exact block they are about. It runs as a desktop app with no network listener, or as a self-hosted server for a small team. One Go binary on the server, one SQLite database, files on disk, no third-party JavaScript, and no SaaS dependency.

It is for individuals and small product, engineering, editorial, or operations teams that want their notes and decisions in a system they can inspect, back up, and host themselves.

**Highlights**

- Pages made of ten block types, with a slash menu, nested subpages, and version history.
- Collections with Table, Board, and List views and eight property types.
- Block-anchored comment threads, mentions, resolve/reopen, and backlinks.
- Quick Find with `⌘K` plus full-text search across pages, blocks, and database rows.
- Page-level roles, expiring or password-protected share links, and read-only public pages.
- An Inbox for mentions, replies, access requests, and system notices.
- Desktop builds for macOS, Windows, and Linux; server deployment by binary, Docker, or `.deb`/`.rpm`.
- Encrypted off-host backups, an append-only audit log, and a CLI with a built-in agent skill.

Metis is pre-1.0. See [Status](#status) before relying on it.

## Ways to get Metis

| Path | Best for | Start here |
|---|---|---|
| Desktop app | One person, fully offline, no server | [Desktop app](#desktop-app) |
| Self-hosted server | A team on your own host | [Server quick start](#server-quick-start) |
| Docker Compose | Fastest team deployment | [Docker Compose](#docker-compose) |
| `.deb` / `.rpm` | Linux host with systemd | [Linux packages](#linux-packages) |
| Source build | Development or custom builds | [Development](#development) |

The release workflow produces server tarballs for Linux (amd64/arm64), macOS (amd64/arm64), and Windows (amd64); desktop tarballs for macOS, Linux, and Windows; `.deb` and `.rpm` packages for amd64 and arm64; a CycloneDX SBOM; and `SHA256SUMS`. Tagged releases also publish `ghcr.io/crueber/metis`. If no release is available yet, build from source.

## Desktop app

The desktop app runs the application in-process inside a native window. It opens **no TCP port**, needs no SMTP server, and works without a network connection. On first launch it creates a local owner and a workspace named **Personal**. Sharing, invites, share links, and publishing are disabled because there is no server; the Share dialog says so.

Data lives in SQLite WAL plus a content-addressed blob directory. Defaults: `~/Library/Application Support/Metis` (macOS), `~/.config/Metis` (Linux), `%AppData%\Metis` (Windows). Set `METIS_DATA_DIR` to override; the schema and blob layout match the server.

### Install from a release bundle

Bundles are `.tar.gz` archives. They are not signed or notarized yet, so macOS Gatekeeper or Windows SmartScreen may ask you to confirm the first launch. Pick your platform:

**macOS** (11 or later):

```sh
tar -xzf metis-desktop-*-darwin-*.tar.gz
open metis-desktop-*/Metis.app
```

Drag `Metis.app` into `/Applications` to keep it. If macOS blocks it, use Finder's **Open** context menu or **System Settings → Privacy & Security → Open Anyway**.

**Linux** (GTK 4 and WebKitGTK 6.0 runtime libraries required):

```sh
tar -xzf metis-desktop-*-linux-*.tar.gz
./metis-desktop-*/metis-desktop
```

The bundle includes a `.desktop` entry and icons under `share/`. On Windows, extract the matching archive and run `metis-desktop.exe`. From source, `make dev` runs the app; `make build-desktop` writes `dist/metis-desktop` (and `dist/Metis.app` on macOS). Desktop builds need Go 1.27+ and the platform GUI libraries; see [CONTRIBUTING.md](CONTRIBUTING.md).

## Self-hosted server

The server is a single static binary. It serves the same pages and editor to browsers and adds accounts, roles, sharing, email, real-time updates, and scheduled maintenance. The built-in listener speaks plain HTTP; put Caddy, nginx, or another TLS terminator in front of it. A complete deployment is the binary, a data directory, and an SMTP relay for verification, password-reset, and invite email. Off-host backups are optional.

### Server quick start

```sh
make build-server
cp .env.example metis.env
```

Edit `metis.env` and set at least:

| Variable | Value |
|---|---|
| `METIS_MODE`, `METIS_DEV` | `server`, `0` in production |
| `METIS_BASE_URL` | Public origin, for example `https://notes.example.com` |
| `METIS_DATA_DIR`, `METIS_DB_URL` | Data directory and SQLite path, for example `./data` and `./data/metis.db` |
| `METIS_SECRET_KEY` | At least 32 bytes; generate with `openssl rand -hex 32` |
| `METIS_ADDR` | `127.0.0.1:8080` when behind a TLS proxy |
| `METIS_MAILER` | `smtp` in production |
| `METIS_SMTP_ADDR`, `METIS_SMTP_FROM` | Relay address and From address |

Create the first administrator and workspace, then start the server:

```sh
printf "Admin password: "; read -r -s METIS_ADMIN_PASSWORD; echo
./dist/metis user create --email admin@example.com --name "Workspace Admin" \
  --password "$METIS_ADMIN_PASSWORD" --admin --workspace general
unset METIS_ADMIN_PASSWORD

./dist/metis serve
```

`serve` reads `metis.env` from the working directory; use `--config /path/to/metis.env` elsewhere. Migrations run on startup unless you pass `--no-migrate`. Readiness is public; check it, then sign in at `/login`:

```sh
curl -fsS http://127.0.0.1:8080/readyz
```

### Docker Compose

The Compose file runs Metis on `127.0.0.1:8080` and keeps data in the `metis-data` volume. For a local evaluation with captured email:

```sh
cp .env.example .env
```

In `.env`, set `METIS_SECRET_KEY` and `METIS_SMTP_ADDR=mailpit:1025` so the container reaches Mailpit. Build the image and create the administrator **before** starting the server, because the CLI needs the database lock:

```sh
docker compose build
printf "Admin password: "; read -r -s METIS_ADMIN_PASSWORD; echo
docker compose run --rm --no-deps --entrypoint metis metis user create \
  --email admin@example.com --name "Workspace Admin" \
  --password "$METIS_ADMIN_PASSWORD" --admin --workspace general
unset METIS_ADMIN_PASSWORD

docker compose --profile dev-mail up -d
```

Open `http://localhost:8080` for Metis and `http://localhost:8025` for Mailpit.

For a public deployment, set `METIS_BASE_URL=https://notes.example.com`, `METIS_DOMAIN=notes.example.com`, a real SMTP relay, and `METIS_DEV=0`, then enable the TLS profile:

```sh
docker compose --profile tls up -d
```

Caddy obtains and renews the certificate and proxies WebSockets without buffering. Ports 80 and 443 must be reachable and the DNS name must point at the host.

### Linux packages

`.deb` and `.rpm` packages install `/usr/local/bin/metis`, a systemd unit, and `/etc/metis/metis.env`.

```sh
sudo dpkg -i metis_*.deb
# or, on an RPM distribution:
sudo rpm -i metis-*.rpm
```

Edit `/etc/metis/metis.env` with your base URL, secret key, and SMTP settings. Create the administrator as the service user, then start the service:

```sh
printf "Admin password: "; read -r -s METIS_ADMIN_PASSWORD; echo
sudo -u metis /usr/local/bin/metis user create --email admin@example.com \
  --name "Workspace Admin" --password "$METIS_ADMIN_PASSWORD" --admin \
  --workspace general --data-dir /srv/metis/data
unset METIS_ADMIN_PASSWORD

sudo systemctl enable --now metis
```

The service runs as `metis:metis` from `/srv/metis`, with `/srv/metis/data` writable and the rest of the filesystem protected. Logs are in the journal.

## What you can do

### Workspaces and teamspaces

A deployment can hold more than one workspace; each has its own members, teamspaces, pages, and search index. Teamspaces are flat containers for shared work. Pages nest inside them or inside your private space. The sidebar has Home, Inbox, Trash, favorites, teamspaces, and private pages. Home shows recent pages, tasks assigned to you, pinned pages, and favorites. Pages can be renamed, given an icon, moved, duplicated, favorited, and sent to Trash. Trashed content is recoverable for 30 days, then purged.

### Pages and the editor

Ten block types: paragraph, heading (levels 1–3), to-do, callout, code, divider, image, file, database, and table. Type `/` to insert a block, or use the add-block row. Inline formatting covers bold, italic, strikethrough, underline, inline code, links, and `@mentions`. Blocks can be converted between text types, split, indented, duplicated, moved, and reordered. Structural undo and redo work alongside text undo. The editor saves in the background and shows a version pill (`Saved`, `Saving…`, `Offline`, `Conflict`). A transient network failure keeps a local draft and retries for five minutes, then degrades to read-only. It is not a durable multi-device sync outbox. The right drawer includes version history with preview and restore. Revisions are retained for 90 days. Page templates: blank page, meeting notes, project brief, and daily note.

### Databases and collections

A collection can be its own page or embedded in another page. Eight property types: title, text, number, select, status, date, person, and checkbox. Three views: Table, Board, and List. You can add, rename, and delete views; filter and sort; group a Board by a select or status property; edit cells inline; and open a row as its own page with properties and body content.

Collection templates: blank database, task tracker, notes, and reading list.

### Comments, mentions, and backlinks

Comments are block-anchored or page-level. Threads support replies, edit, delete, resolve, and reopen. `@mentions` notify the person. The Backlinks tab shows pages that link to the current page, with a highlighted snippet. There are no reactions, attachments, or inline text-range comments.

### Search

`⌘K` opens Quick Find, searching page titles and block text with chips for title-only, current teamspace, author, and the last 30 days. Arrow keys move, Enter opens, Escape closes. The full search screen uses SQLite FTS5 across pages, blocks, and database rows, with filters for title-only, teamspace, type, author, and recency.

### Sharing and publishing

Invite people to a page at View, Comment, Edit, or Full access; set general access; create expiring share links; publish a stripped, read-only public page. See [Sharing and permissions](#sharing-and-permissions).

### Inbox and notifications

The Inbox collects mentions, replies, access requests, and system notices. Filter by All, Unread, or Mentions; preview an item without leaving the list; mark one or all as read; approve or decline an access request in place. Notifications are in-app only. There are no email digests, push notifications, or OS notifications.

### Settings and accessibility

Account settings cover display name, timezone, and appearance. In server mode they also cover password, active sessions, and sign-out-all-devices. Appearance offers Light (Editorial Paper), Dark (Evening Study), or System, plus fixed or fluid editor width and Compact or Tight density. Workspace owners and admins get members, roles, teamspaces, and export; only an owner can delete the workspace.

The interface is keyboard-first: `⌘K` for Quick Find, `/` to insert, arrows to navigate, Enter to open, Escape to dismiss. The E2E suite runs Siteimprove Alfa (MIT) checks against WCAG 2.2 AA on key screens. That is automated evidence, not a certification.

### Real-time collaboration

Metis does not use CRDT or operational transformation. Text editing uses a single-writer lease per `(page, block, field)`: 15-second lifetime, renewed while focused, released on blur, with a 3-second grace period before another editor can take over. A live pill shows who is editing. Structural writes are server-ordered and version-checked; conflicts surface in the editor instead of silently overwriting.

The WebSocket channel also carries structural invalidations, comment changes, inbox counts, presence, and permission changes. Presence is deliberately coarse: an avatar stack and lease state, not live cursors or per-keystroke typing indicators.

### Import and export

Workspace export produces a ZIP containing `workspace.json`, one Markdown file per page, and the uploaded blobs. Workspace admins can download it from workspace settings. There is no general-purpose importer for other products yet. The CLI creates and appends pages from Markdown, which covers scripted imports: headings, to-do items, callouts, fenced code, dividers, pipe tables, and paragraphs become native blocks.

## Sharing and permissions

Permissions are evaluated from the most specific grant to the least: page, collection host, teamspace, workspace, then general access. The most specific grant wins; a restricted page or ancestor still requires an explicit grant.

| Scope | Roles | What they mean |
|---|---|---|
| Workspace | Owner, Admin, Member | Owners and Admins manage workspace settings, members, teamspaces, and sharing. Members view and comment in open teamspaces and fully manage their own private pages. |
| Teamspace | Admin, Editor, Commenter, Viewer | Admin manages the teamspace; Editor writes; Commenter comments; Viewer reads. |
| Page | Full, Edit, Comment, View | Full can share and delete; Edit writes; Comment comments; View reads. |
| Share link | Can view, Can comment | Visitors need no account. Commenting visitors appear as “Share visitor.” |

There is no workspace-wide Viewer role. A Member's baseline is view and comment on open teamspaces; page access comes from teamspace or page grants. Workspace owners and admins invite people at Member or Admin level; an owner can also grant Owner. A page's Share dialog can also invite someone at Full, Edit, Comment, or View for that page, and shows access inherited from the teamspace. General access can be “Only invited,” “Can view,” “Can comment,” or “Can edit.”

Only workspace owners/admins or someone with Full access to the page can change its sharing. A page editor cannot re-share it. A person who can see a page but needs more access can request it; the request reaches the page's managers through the Inbox.

Share links use a secret `/s/{token}` URL with a **Can view** or **Can comment** role, a **24-hour / 7-day / 30-day / 90-day** expiry, and an optional password of at least 8 characters. They can be revoked at any time.

Publishing is separate. A published page is a read-only `/pub/{slug}` render with no workspace chrome, member data, comments, or application JavaScript. Search-engine indexing is off unless enabled. Unpublishing takes the page offline immediately. Permission changes apply on the next request and are broadcast to connected clients; a revoked user loses access without waiting for a session to expire.

## Command-line interface

The `metis` binary is both the server and a data CLI. In **local mode** it reads and writes a local SQLite database directly, including the desktop app's database while the app is running. It uses your filesystem permissions and bypasses server ACL and audit, so use it only for single-user or standalone data. In **remote mode** it talks to a server over HTTPS with a saved session; plain HTTP is accepted only for loopback addresses.

Common flags: `--json`, `--url`, `--data-dir`, `--db`, `--workspace`/`-w`, and `--as`.

| Command | What it does | Useful flags |
|---|---|---|
| `metis serve` | Start the server and admin listener | `--config`, `--addr`, `--admin-addr`, `--no-migrate`, plus config keys as flags |
| `metis migrate` | Apply migrations and verify checksums | `--data-dir`, `--db-url`, `--config` |
| `metis backup` | Create a `VACUUM INTO` snapshot and blob manifest | `--dest`, `--encrypt` |
| `metis restore` | Restore a database and optional blobs, then verify | `--db`, `--target`, `--blobs`, `--decrypt`, `--key`, `--key-file`, `--age-identity` |
| `metis user create` | Create a verified local user | `--email`, `--name`, `--password`, `--admin`, `--workspace`, `--data-dir`, `--db-url` |
| `metis doctor` | Print redacted config; `--verify` checks integrity, checksums, schema, FTS5, and the audit chain | `--verify` |
| `metis version` | Print the build version | none |
| `metis auth` | Log in, check status, or log out of a remote session | `--url`, `--email`, `--password-stdin`, `--workspace`, `--json` |
| `metis workspaces` | List accessible workspaces | `--json`, `--workspace` |
| `metis pages ls` | List pages, optionally by teamspace or kind | `--teamspace`, `--kind` |
| `metis pages get` | Read a page as metadata, Markdown, and blocks | `--json` |
| `metis pages create` | Create a page from Markdown or a template | `--title`, `--parent`, `--teamspace`, `--template`, `--body`, `--body-stdin` |
| `metis pages append` | Append Markdown blocks to a page | `--body`, `--body-stdin` |
| `metis pages update` | Rename, re-icon, or move a page | `--title`, `--icon`, `--parent` |
| `metis pages delete` | Move a page to Trash | `--json` |
| `metis search` | Search pages and blocks through FTS5 | `--scope`, `--in`, `--type`, `--limit` |
| `metis db ls` | List collections | `--json` |
| `metis db rows` | List rows and property schema | `--filter`, `--sort`, `--dir`, `--limit` |
| `metis db add-row` | Add a row | `--title`, `--prop Name=Value` (repeatable) |
| `metis comment ls` | List threads on a page | `--json` |
| `metis comment add` | Add a page or block comment | `--body`, `--body-stdin`, `--block-id` |
| `metis --skill` | Print the self-contained agent skill manual | none |

`metis --skill` documents every local and remote workflow for scripts and AI agents.

## Operating Metis

### Data directory

```text
data/
  metis.db, metis.db-wal, metis.db-shm
  metis.lock             single-instance lock with holder PID
  blobs/aa/bb/<sha256>   content-addressed uploads
  backups/               snapshots, manifests, pre-migration copies
  exports/, tmp/           generated ZIPs; upload scratch
```

The directory is created with mode `0700`. Back up the database and `blobs/` as a unit.

### Configuration

Precedence is **CLI flag → environment → `metis.env` → default**. Unknown keys in `metis.env` stop startup. [`.env.example`](.env.example) is the canonical key list. Put service secrets in the environment or env file rather than on the command line. The `user create` command is the exception: it takes the initial password as a flag, so run it from a trusted shell. `metis doctor` prints effective configuration with secrets and database passwords redacted.

### TLS, SMTP, and proxies

Run Metis on `127.0.0.1:8080` and terminate TLS in front of it. Examples are in [`deploy/proxy/Caddyfile`](deploy/proxy/Caddyfile) and [`deploy/proxy/nginx.conf`](deploy/proxy/nginx.conf). They enforce TLS 1.2+, HSTS, a 26 MiB body cap, block `/metrics`, `/debug`, and `/data/`, and disable buffering for `/api/v1/ws`. Behind a proxy, set `METIS_TRUST_PROXY=1`, restrict `METIS_TRUSTED_PROXY_CIDRS` to the proxy, and set `METIS_BASE_URL` to the public HTTPS origin so cookies, CSRF checks, and links are correct.

Production server mode requires SMTP (`METIS_MAILER=smtp`, `METIS_SMTP_ADDR`, `METIS_SMTP_FROM`). It is used only for verification, password reset, and invites. For local development, `METIS_DEV=1` with `METIS_MAILER=console` prints redacted messages.

### Backups

The server snapshots every 15 minutes with `VACUUM INTO`, writes a SHA-256 checksum and a per-snapshot manifest listing blob checksums, updates `manifest.json`, and prunes with 48 quarter-hourly, 14 daily, 8 weekly, and 12 monthly retention tiers.

- **The automatic database backup does not copy blob contents.** The manifest records blob hashes, but files stay in `data/blobs/`. Copy that directory on the same cadence, or use filesystem snapshots, so a restore includes uploads.
- **Operational CLI commands take the single-instance lock.** Stop the service before running `metis backup`, `metis migrate`, `metis restore`, `metis doctor --verify`, or `metis user create` against the live data directory. The scheduled backup runs in-process.

Off-host shipping is optional. Set `METIS_BACKUP_TARGET` to a local directory, a `file://` path, or an `http://`/`https://` endpoint that accepts PUT. Shipping requires `METIS_BACKUP_AGE_RECIPIENT` (with the `age` CLI installed) or `METIS_BACKUP_ENCRYPTION_KEY`, and encrypts before the snapshot leaves the host.

Manual encrypted snapshot:

```sh
test -f backup.key || openssl rand -hex 32 > backup.key
chmod 600 backup.key
METIS_BACKUP_ENCRYPTION_KEY="$(cat backup.key)" \
  ./dist/metis backup --data-dir /srv/metis/data --dest /srv/metis/backups --encrypt
```

Keep `backup.key` off-host and away from the backup destination.

### Restore and verification

Stop the service, restore into a clean directory, and verify:

```sh
SNAPSHOT=$(ls -t /srv/metis/backups/metis-*.db.enc | head -1)
./dist/metis restore --db "$SNAPSHOT" --decrypt --key-file backup.key \
  --blobs /srv/metis/data/blobs --target /srv/metis-restore

./dist/metis doctor --verify --data-dir /srv/metis-restore \
  --db-url /srv/metis-restore/metis.db
```

`doctor --verify` checks SQLite integrity, migration checksums, schema, FTS5 indexes, and the audit hash chain. It needs the database lock, so do not run it against a live server. The quarterly procedure and a recorded drill are in [`docs/runbooks/restore-drill.md`](docs/runbooks/restore-drill.md) and [`docs/runbooks/restore-drill-record.md`](docs/runbooks/restore-drill-record.md).

### Upgrades and rollback

Confirm a recent snapshot, stop the service, replace the binary, run `metis migrate` (or let `serve` migrate), start the service, and check `/readyz`. Migrations are forward-only and checksum-verified; the binary takes a pre-migration snapshot automatically. Additive migrations are compatible with the previous binary, so rollback is usually “stop the new binary and start the old one against the same data directory.” If a migration was destructive, restore the pre-migration snapshot.

### Monitoring and logs

`/healthz` is liveness and `/readyz` checks the database, migrations, and FTS5. Prometheus metrics are at `http://127.0.0.1:9090/metrics`; Go profiling is at `http://127.0.0.1:9090/debug/pprof/`. The admin listener must not be exposed publicly. Logs are structured JSON on stdout with request and trace IDs, route, status, timing, and no raw query strings, cookies, tokens, or bodies.

### systemd

The packaged unit is [`deploy/systemd/metis.service`](deploy/systemd/metis.service). It runs as `metis:metis` from `/srv/metis`, reads `/etc/metis/metis.env`, and applies `ProtectSystem=strict`, `NoNewPrivileges=true`, a 4 GB memory cap, and a high file-descriptor limit. Use `sudo systemctl restart metis` and `sudo journalctl -u metis -f`.

## Security model

- **Local-first by default.** The desktop app opens no listening socket and makes no outbound request. The server binds loopback unless you change `METIS_ADDR`; TLS is terminated by your proxy.
- **No third-party front-end code.** The UI is server-rendered HTML with six vanilla ES module islands. There is no framework, CDN, analytics SDK, or external font/script request. CSP is `default-src 'none'`, with same-origin scripts, styles, images, fonts, and connections only.
- **Session and request protection.** Server mode uses `__Host-` session cookies, double-submit CSRF tokens, Origin validation, and per-route capability checks. Routes without a declared capability fail startup. Rate limits cover login, signup, password reset, uploads, and share-link password attempts.
- **Outbound traffic is opt-in.** The only outbound paths are the SMTP relay you configure and the off-host backup target you configure.
- **Append-only audit log.** Workspace and authentication events go to an `audit_event` table protected against update and delete by triggers, with a SHA-256 hash chain verified by a daily digest job and by `metis doctor --verify`. Events are pseudonymized after 90 days and pruned after 400 days.
- **Public surfaces are separate.** `/s/{token}` and `/pub/{slug}` render through allowlisted read-only view models, outside the session flow. Published pages carry no workspace chrome, member data, comments, or application JavaScript.

Anyone who can reach `/signup` can create an account, and an account can create its own workspace. For invite-only onboarding, restrict `/signup` at the reverse proxy or keep the server inside your network boundary.

Report vulnerabilities privately as described in [SECURITY.md](SECURITY.md). Do not open a public issue.

## Limits and non-goals

Metis is a single-node, single-writer SQLite application. The design target is a team of roughly 5–100 people, up to about 250 workspace members, 10,000 pages, 1,000,000 blocks, and 50 concurrent editors per workspace. It is not a clustered or multi-region system. The web UI targets the last two stable Chrome, Edge, Firefox, and Safari; iOS Safari and Android Chrome support reading and limited editing.

Deliberately not in v1:

- Real-time co-editing with CRDT/OT, live cursors, selections, or per-keystroke typing indicators.
- Durable desktop-to-server offline sync. The editor keeps a transient local draft and retries; it does not maintain an outbox across restarts.
- Native mobile apps.
- A public REST/GraphQL API, API tokens, or webhooks. `/api/v1/*` is the application's own transport, not a supported public API.
- AI summaries, drafting, or Q&A.
- Email notifications, digests, calendars, or meeting-note integrations. Transactional account email is supported.
- Formulas, automations, relations, rollups, or Timeline/Calendar/Gallery views.
- Guest accounts, SSO/SAML, SCIM, custom domains, or billing.
- Forms, whiteboards, slides, or a plugin marketplace.
- Generic importers for Notion, Confluence, or similar products.

## Development

Prerequisites are Go 1.27 or newer and the platform GUI libraries for desktop builds. The E2E suite needs Node and Playwright. See [CONTRIBUTING.md](CONTRIBUTING.md) for setup, commit rules, and the dependency policy. `make build` produces both binaries; `make build-server` and `make build-desktop` build one.

| Command | What it checks |
|---|---|
| `make check` | Formatting, minified asset freshness, `go vet`/staticcheck, tests with coverage floors, repository baseline |
| `make cover-check` | Per-package coverage floors, including 100% statement coverage in `internal/acl` |
| `make test-slow` | Full suite with the race detector |
| `make e2e` | 12 Playwright Chromium smoke journeys |
| `make fuzz` | Four fuzz targets: ACL, order keys, spans, URLs |
| `make security` | `govulncheck` and `gosec` |
| `make verify-release` | The ed25519 signature over `dist/SHA256SUMS`, when a release ships one |
| `make repo-check` | Workflow parity, pinned actions, licenses, docs links, secrets, and baseline files |

The deeper Playwright suites (`deep_ux`, `usability`, `s1_audit`) cover editor flows, accessibility, and audit scenarios. Use `make assets` after editing `web/src/`; never hand-edit `web/static/`.

The design and engineering record lives in [`docs/plan/`](docs/plan/README.md). Start with [`docs/ARCHITECTURE.md`](docs/ARCHITECTURE.md) and [`docs/OPERATIONS.md`](docs/OPERATIONS.md).

## Status

Metis is **pre-1.0**. The default build version is `0.1.0-dev`, and no tagged release has been published yet. The feature set above is implemented and exercised by unit, integration, race, fuzz, and browser tests; the coverage gate requires 100% statement coverage in the authorization package and tiered floors elsewhere.

Be clear-eyed about what that means:

- No independent security audit and no production-support commitment.
- macOS and Windows desktop bundles are unsigned and not notarized.
- No screenshots in this README yet.
- Release cadence is not established.
- The server is single-node by design; there is no high-availability or multi-region story.

Treat this as a serious beta for a small team that can operate a Go service and its backups, not as a drop-in replacement for hosted SaaS.

## License

Metis is released under the [MIT License](LICENSE). Copyright © 2026 Christopher Rueber.

- [Contributing](CONTRIBUTING.md)
- [Security policy](SECURITY.md)
- [Code of conduct](CODE_OF_CONDUCT.md)
- [Changelog](CHANGELOG.md)
- [Engineering plan](docs/plan/README.md)
- [Architecture](docs/ARCHITECTURE.md)
- [Operations](docs/OPERATIONS.md)
