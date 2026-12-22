<p align="center">
  <img src="build/linux/icons/scalable/metis.svg" width="64" height="64" alt="Metis emblem">
</p>
<h1 align="center">Metis</h1>
<p align="center"><b>Your workspace, on your machine — native desktop app, self-hosted team server, and AI agents in one.</b></p>
<p align="center">
  Block pages, embedded databases, inline Mermaid diagrams, HTML5 whiteboards, and block-anchored comments.<br>
  Zero-port and offline on desktop; OIDC, cross-host federation, and MCP when you share.
</p>

<p align="center">
  <a href="https://crueber.github.io/metis/"><b>Website &amp; product tour</b></a> ·
  <a href="https://github.com/crueber/metis/releases/latest"><b>Download</b></a> ·
  <a href="https://github.com/crueber/metis">GitHub</a>
</p>

<p align="center">
  <a href="docs/DESKTOP-AND-FEDERATION.md"><img src="docs/badges/desktop.svg" alt="desktop: Linux · macOS · Windows"></a>
  <a href="docs/SELF-HOSTING.md"><img src="docs/badges/server.svg" alt="sign-in: OIDC · zero-port desktop"></a>
  <a href="docs/SELF-HOSTING.md#operating-metis"><img src="docs/badges/storage.svg" alt="storage: SQLite WAL · PostgreSQL"></a>
  <a href="docs/MCP-AND-CLI.md"><img src="docs/badges/mcp.svg" alt="AI agents: MCP stdio + OAuth 2.1"></a>
  <a href="docs/DESKTOP-AND-FEDERATION.md"><img src="docs/badges/federation.svg" alt="federation: multi-host workspaces"></a>
  <a href="docs/DEVELOPMENT.md"><img src="docs/badges/stack.svg" alt="built with: Go · zero JS frameworks"></a>
</p>

<p align="center">
  <img src="docs/screenshots/hero-dark.png" alt="Metis workspace view in dark mode: Editorial Masthead cover, sidebar page tree, callout, checklists, and code block" width="860">
</p>

## Why Metis

**Local-first and zero-port on desktop.** Run Metis natively on **Linux, macOS, or Windows** with your notes stored locally in SQLite WAL and content-addressed blobs. The desktop app opens zero listening TCP ports, requires zero OIDC setup for private work, and stays productive completely offline — while connecting to any hosted Metis servers you choose with one click.

**Pages, databases, diagrams, and whiteboards in one editor.** Write structured block pages with nested lists, to-dos, callouts, code blocks, static tables, and PDF embeds; embed **Collections** with Table, Board, and List views and eight property types; sketch inside HTML5 `<canvas>` **Whiteboards** and interactive Mermaid-backed **Diagrams**; export whole pages to PNG or entire workspaces to portable `.zip` archives; and keep feedback anchored directly to the exact block it refers to.

**Built for AI agents from the start — with real ACLs.** Metis ships the exact same **17 ACL-enforced content tools** over both local stdio (`metis mcp`, sharing `<DataDir>/metis.db` and federated OAuth tokens safely alongside Desktop) and hosted OAuth 2.1 Streamable HTTP (`/mcp` with RFC 9728 discovery and PKCE `S256`). Workspace creation and member/role management stay off-limits to MCP so agents never escalate privileges.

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

**Federate across hosts without switching apps.** Link remote Metis instances from either your desktop app or a hosted web UI via **Workspace Switcher → + Connect remote server**. Metis discovers OAuth 2.1 metadata (RFC 8414), signs in through your team's OIDC provider with PKCE `S256`, seals tokens at rest with XChaCha20-Poly1305, and surfaces remote workspaces cleanly in your unified switcher.

**Self-hosted security that fails closed.** Hosted server mode (`metis serve`) removes local passwords and self-signups entirely in favor of **OIDC-only authentication** (built first for [Passage](https://github.com/crueber/passage), compatible with Authentik and Keycloak). OIDC groups map directly to `metis_admin`, `metis_user`, and `metis_guest`; shared workspaces add `owner`, `manager`, `user`, and `guest` roles plus page-level `edit_protected` and `protect_managers` locks, backed by strict CSP (`default-src 'none'`), CSRF/Origin validation, an append-only audit hash chain, and `METISENC2` encrypted backups.

**Zero JavaScript frameworks. Starts on one SQLite file, scales when you do.** Built in Go (`CGO_ENABLED=0`) with server-rendered HTML templates and vanilla ES module islands under strict gzip budgets. Standalone desktop and single-node servers run on one SQLite WAL database; larger hosted deployments scale horizontally on **PostgreSQL**, **Valkey 8** realtime/edit leases, and private **S3 / RustFS** behind reverse-proxy `X-Accel-Redirect` offload.

<p align="center">
  <img src="docs/screenshots/diagram-dark.png" alt="Interactive Mermaid-backed flowchart diagram editor inside a Metis page" width="49%">
  <img src="docs/screenshots/collection-dark.png" alt="Embedded Collection Board view with grouped cards inside a Metis page" width="49%">
</p>

<details>
<summary>More screenshots</summary>

<p align="center">
  <img src="docs/screenshots/comments-dark.png" alt="Block-anchored comment thread drawer with reply and resolve actions" width="49%">
  <img src="docs/screenshots/workspace-switcher-dark.png" alt="Unified workspace switcher grouping local and shared workspaces with quick connect" width="49%">
  <img src="docs/screenshots/whiteboard-dark.png" alt="Whiteboard block with a hand-drawn onboarding flow on an HTML5 canvas" width="49%">
  <img src="docs/screenshots/collection-light.png" alt="Embedded Collection Table view in light theme" width="49%">
</p>

</details>

## Look and feel

Light and dark themes (Atelier Press palette, saved per user with Compact/Default density), built on semantic design tokens with zero third-party UI frameworks.

| Light | Dark |
|---|---|
| <img src="docs/screenshots/hero-light.png" alt="Metis light theme showing warm cream paper canvas, masthead cover, and checklist blocks"> | <img src="docs/screenshots/hero-dark.png" alt="Metis dark theme showing deep ink canvas, masthead cover, callout, and code block"> |

## Try it in two minutes

### Self-hosted server (Docker Compose)

```sh
cp .env.example .env          # set METIS_BASE_URL, METIS_SECRET_KEY (openssl rand -hex 32), and METIS_OIDC_*
docker compose --profile tls up -d
```

For local/LAN testing without TLS, run `docker compose up -d --build` and verify `curl -fsS http://127.0.0.1:8080/readyz`. Full server, OIDC, SMTP, S3 offload, and backup setup lives in [Self-Hosting, OIDC & Operations](docs/SELF-HOSTING.md).

### Desktop app

Install prebuilt Linux/Omarchy desktop binaries into `~/.local` (adds Metis directly to Walker / app launchers):

```sh
curl -fsSL https://raw.githubusercontent.com/crueber/metis/main/scripts/install-desktop.sh | sh
```

Or build from source:

```sh
make dev                      # launches Metis Desktop locally (Linux, macOS, Windows)
make build-desktop            # builds dist/metis-desktop (and dist/Metis.app on macOS)
```

Native Arch/Omarchy (`.pkg.tar.zst`), `.deb`, `.rpm`, macOS `.dmg`, Windows bundles, and federated remote connection steps live in [Desktop App, Federation & Exports](docs/DESKTOP-AND-FEDERATION.md).

### Local or hosted MCP

- **Workstation (`stdio`):** run `metis mcp` — exposes your local workspaces alongside any federated remote workspaces connected in Desktop.
- **Hosted (`/mcp`):** point any OAuth 2.1 / RFC 9728 MCP client at `https://notes.example.com/mcp`.

Full configuration, tool coverage, and CLI commands live in [MCP for AI Agents & CLI Reference](docs/MCP-AND-CLI.md).

---

## Documentation

| Guide | What it covers |
|---|---|
| [Self-Hosting, OIDC & Operations](docs/SELF-HOSTING.md) | Docker Compose, Caddy/nginx TLS, SMTP TLS modes, prebuilt images, `.deb`/`.rpm` + systemd, Passage/Authentik/Keycloak OIDC & workspace roles, S3/RustFS offload, backups & restore drills |
| [Desktop App, Federation & Exports](docs/DESKTOP-AND-FEDERATION.md) | Data directories, Linux/macOS/Windows desktop builds, cross-host OAuth 2.1 federation, `--allow-private-network`, and Workspace Archive `.zip` export & import |
| [MCP for AI Agents & CLI Reference](docs/MCP-AND-CLI.md) | Local `metis mcp` (stdio), hosted `/mcp` (OAuth 2.1 Streamable HTTP + RFC 9728), and the complete `metis` CLI command table |
| [Development, Architecture & Security](docs/DEVELOPMENT.md) | Target matrix, security model, prerequisites, `make` verification gates (`make check`, `-race`, fuzz, Playwright), and pre-1.0 status |
| [Architecture Summary](docs/ARCHITECTURE.md) | Package boundaries (`internal/archtest`), dual-topology SQLite/PostgreSQL design, request lifecycle, and trust boundaries |
| [Operations Runbook](docs/OPERATIONS.md) | Configuration precedence, upgrade/rollback checklists, Prometheus metrics, and backup/restore SLOs |
| [Design & Decision Records](docs/plan/README.md) | Full design specifications (`00-scope` through `15-ui-design-review`) and ADRs (`001`–`034`) |
| [Marketing Site](site/README.md) | `site/` layout, screenshot and demo-video regeneration, Pages deployment, and release-asset download mapping |

Additional project docs: [Security Policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Changelog](CHANGELOG.md)

## Status

Metis is **pre-1.0** (`0.2.x`). Core features are backed by automated unit, integration, race, coverage, fuzz, Obscura, and Playwright checks, while macOS/Windows desktop bundles remain unsigned/unnotarized. See [Status & Architecture](docs/DEVELOPMENT.md#status) before deploying in high-stakes environments.

## License

[MIT](LICENSE) © 2026 Christopher Rueber

> No politics allowed — see our [Code of Conduct](CODE_OF_CONDUCT.md).
