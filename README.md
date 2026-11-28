# Metis

A local-first, offline-first personal knowledge management and workspace product: pages made of structured blocks, collections with Table/Board/List views, anchored comments, backlinks, FTS5 search, sharing, and an inbox. Built in Go with SQLite WAL and server-rendered HTML progressively enhanced by vanilla ES module islands, compiled from **one shared codebase** into two thin targets:

- **Standalone desktop app (`cmd/metis-desktop`, Go + Wails v3)**: runs completely in-process with **zero listening TCP ports** (`AssetOptions.Handler` over `wails://` + Wails native event bus), zero external backend, and zero SMTP dependency.
- **Self-hosted sharing server (`cmd/metis`, `CGO_ENABLED=0`)**: runs the exact same handlers, SQLite WAL + FTS5 store, 5-layer ACL engine, durable job runner, and SSR+islands UI anywhere as a static binary, `.deb`/`.rpm` systemd service, or Docker Compose stack (`compose.yaml`).

**Status:** v1 pre-release — core D0–D6 features and audit remediations implemented; see [CHANGELOG.md](CHANGELOG.md) and `docs/audit/` for gate tracking.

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

### Verify & build
- **Full quality & baseline gate:** `make check` (`fmt-check`, `assets-check`, `lint`, `test`, `repo-check`)
- **Coverage gate & race tests:** `make cover-check` and `make test-slow`
- **Portable Playwright E2E smoke (12 journeys):** `make e2e`
- **Fuzz targets & benchmarks:** `make fuzz` and `make bench`
- **Build binaries (`dist/metis`, `dist/metis-desktop`):** `make build`
- **Build release bundles, `.deb`/`.rpm`, SBOM & `dist/SHA256SUMS`:** `make release`
- **List all Makefile targets:** `make help`

## Clean room

This repository is a clean-room design. It contains no third-party source code, assets, copy or competitor documentation, and it describes no other product. Everything here is derived from the wireframes in `docs/plan/wireframes/` and from first-principles engineering decisions recorded in the plan. Third-party dependency names (Go modules, Postgres, Wails, browsers) are references to tools we use, not to products we studied.

## Documentation & Plan

- [Architecture Summary](docs/ARCHITECTURE.md) — dual-target topology, trust boundaries, storage, and package DAG
- [Operations Runbook](docs/OPERATIONS.md) — deployment, configuration, backups/restore, upgrades, and monitoring
- [ADR-0001](docs/DECISIONS/0001-stack-and-dual-target.md) — stack and dual-target decision record
- [Engineering Plan Index](docs/plan/README.md) — full product, security, data model, quality, and operations specifications (`00-scope.md` through `13-decisions.md`)

## Repository layout

```text
cmd/metis/            CGO_ENABLED=0 sharing server & CLI (serve, migrate, backup, restore, user, doctor)
cmd/metis-desktop/    Zero-port Wails v3 standalone desktop wrapper
internal/             Shared core packages (store, auth, acl, audit, block, page, dbview, comment, search, notify, blob, realtime, view, server, app)
web/                  Embedded HTML templates, CSS design tokens, and vanilla ES module islands
deploy/               systemd unit, nfpm (.deb/.rpm) packaging, Caddy & nginx reverse-proxy configs
scripts/              Repository compliance, license verification, and release packaging scripts
docs/                 Architecture, operations, ADRs, and full engineering plan
```
