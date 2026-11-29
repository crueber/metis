# Metis

A local-first, offline-first personal knowledge management and workspace product: pages made of structured blocks, collections with Table/Board/List views, anchored comments, backlinks, version history, FTS5 search, sharing, and an inbox. Built in Go with SQLite WAL and server-rendered HTML progressively enhanced by vanilla ES module islands, compiled from **one shared codebase** into two thin targets:

- **Standalone desktop app (`cmd/metis-desktop`, Go + Wails v3)**: runs completely in-process with **zero listening TCP ports** (`AssetOptions.Handler` over `wails://` + Wails native event bus), zero external backend, and zero SMTP dependency.
- **Self-hosted sharing server & CLI (`cmd/metis`, `CGO_ENABLED=0`)**: runs the exact same handlers, SQLite WAL + FTS5 store, 5-layer ACL engine, durable job runner, and SSR+islands UI anywhere as a static binary, `.deb`/`.rpm` systemd service, or Docker Compose stack (`compose.yaml`), plus an agent-friendly CLI (`metis --skill`, `auth`, `workspaces`, `pages`, `search`, `db`, `comment`, `backup`, `restore`, `doctor`).

**Status:** v1 pre-release — core D0–D6 features, security/audit remediations, and encrypted backup/restore drills implemented; see [CHANGELOG.md](CHANGELOG.md) and `docs/audit/` for gate tracking.

## Quickstart

### Run locally
- **Standalone desktop (zero TCP ports):** `make dev` (or `make dev-desktop`)
- **Sharing server (dev mode + console mailer):** `make dev-server`
- **Docker Compose sharing server:**
  ```sh
  cp .env.example .env
  make docker-up
  ```
  Optional profiles: `docker compose --profile tls up -d` (Caddy TLS proxy) and `docker compose --profile dev-mail up -d` (Mailpit SMTP capture).
- **CLI / AI agent guide:** `dist/metis --skill` (after `make build-server`)

### Verify & build
- **Full quality & baseline gate:** `make check` (`fmt-check`, `assets-check`, `lint`, `test`, `repo-check`)
- **Rebuild minified JS assets (`web/src` → `web/static`):** `make assets`
- **Coverage ratchet gate & race tests:** `make cover-check` and `make test-slow`
- **Portable Playwright E2E smoke (12 journeys):** `make e2e`
- **Fuzz targets, security scanners & benchmarks:** `make fuzz`, `make security`, and `make bench`
- **Clean-environment install smoke test:** `make install-smoke`
- **Build binaries (`dist/metis`, `dist/metis-desktop`, and `dist/Metis.app` on macOS):** `make build`
- **Build release bundles, `.deb`/`.rpm`, SBOM & `dist/SHA256SUMS`:** `make release`
- **List all Makefile targets:** `make help`

## Clean room

This repository is a clean-room design. It contains no third-party source code, assets, copy or competitor documentation, and it describes no other product. Everything here is derived from the wireframes in `docs/plan/wireframes/` and from first-principles engineering decisions recorded in the plan. Third-party dependency names (Go modules, Postgres, Wails, browsers) are references to tools we use, not to products we studied.

## Documentation & Plan

- [Architecture Summary](docs/ARCHITECTURE.md) — dual-target topology, trust boundaries, storage, and package DAG
- [Operations Runbook](docs/OPERATIONS.md) — deployment, configuration, encrypted backups/restore, upgrades, and monitoring
- [Restore Drill Runbook](docs/runbooks/restore-drill.md) & [Latest Drill Record](docs/runbooks/restore-drill-record.md) — verified encrypted backup/restore drill
- [ADR-0001](docs/DECISIONS/0001-stack-and-dual-target.md) — stack and dual-target decision record
- [Engineering Plan Index](docs/plan/README.md) — full product, security, data model, quality, and operations specifications (`00-scope.md` through `13-decisions.md`, ADR-001 through ADR-029)

## Repository layout

```text
cmd/metis/            CGO_ENABLED=0 sharing server & CLI (serve, migrate, backup, restore, user, doctor, auth, workspaces, pages, search, db, comment)
cmd/metis-desktop/    Zero-port Wails v3 standalone desktop wrapper
internal/             Shared core packages (acl, app, archtest, audit, auth, blob, block, comment, config, dbview, ids, jobs, mailer, metrics, notify, page, realtime, search, server, store, view)
web/                  Embedded HTML templates, CSS design tokens, vanilla ES module sources (web/src/), and minified embedded assets (web/static/)
e2e/                  Playwright E2E journeys (smoke, audit, deep UX, usability/a11y) and Obscura headless verification
build/                Wails v3 desktop build configuration and macOS app bundle icons/Info.plist
deploy/               systemd unit, nfpm (.deb/.rpm) packaging, Caddy & nginx reverse-proxy configs
scripts/              Repository compliance, coverage ratchet, JS minifier, license verification, install-smoke, and release scripts
.semgrep/             Vendored offline Semgrep rules used by CI
.gitleaks.toml        Secret-scan allowlist for deterministic test/E2E fixtures
docs/                 Architecture, operations, restore runbooks, audit reports, ADRs, and full engineering plan
```
