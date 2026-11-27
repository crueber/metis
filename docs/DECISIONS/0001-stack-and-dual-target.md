# ADR-0001: Go + SQLite WAL + Vanilla Islands & Dual-Target Architecture

## Status
Accepted (reconciled with [ADR-001, ADR-002, ADR-025, and ADR-026](../plan/13-decisions.md))

## Context
Metis must serve both individual local-first users on the desktop without opening any network port or running external services, and self-hosted teams via a compact sharing server — without maintaining two divergent codebases or a heavy Node/SPA build toolchain.

## Decision
1. **Go Monolith + Server-Rendered HTML + Vanilla ES Module Islands**:
   - The Go backend renders complete HTML documents via `html/template` and upgrades interactive surfaces with six zero-dependency ES module islands (`editor`, `comments`, `quickfind`, `dbview`, `inbox`, `chrome`).
   - Approved Go dependencies are strictly minimized and license-checked (`modernc.org/sqlite`, `github.com/coder/websocket`, `golang.org/x/crypto`, `github.com/google/uuid`, and `github.com/wailsapp/wails/v3` exclusively in `cmd/metis-desktop`).
2. **SQLite WAL First, Postgres Behind Repository Interfaces**:
   - SQLite in WAL mode (`synchronous=FULL`, `foreign_keys=ON`, single writer pool + concurrent reader pool, FTS5 search) is the v1 system of record.
   - Repository boundaries preserve a clean v2 scale-out path to PostgreSQL.
3. **Dual-Target Entry Points Over One Shared Core**:
   - `cmd/metis-desktop` embeds `internal/server.Handler` directly into Wails v3 `AssetOptions.Handler` (`wails://`) and bridges realtime events in-process with zero listening TCP ports.
   - `cmd/metis` compiles statically with `CGO_ENABLED=0` for bare-metal Linux/macOS, `.deb`/`.rpm` systemd packages, and Docker Compose deployments.
4. **Standardized Baseline & Dual-Forge CI/CD**:
   - `Makefile` is the sole command entry point; `make check` and `make repo-check` enforce parity across local runs, Forgejo (`.forgejo/workflows/`), and GitHub (`.github/workflows/`).

## Consequences
- Zero code fork between standalone desktop and sharing server; `data/` directories are portable between modes.
- Reproducible static server builds (`CGO_ENABLED=0`) and minimal attack surface.
- Single-node SQLite write serialization defines the v1 ceiling (250-editor headroom), with documented Postgres cutover triggers in [docs/plan/12-operations.md](../plan/12-operations.md).
