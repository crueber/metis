# Development, Architecture & Security Overview

## Architecture at a glance

| Target | Auth & Storage | Networking |
|---|---|---|
| **Desktop App (`cmd/metis-desktop`)** | Offline-first SQLite WAL + blobs in local config dir; auto-bootstraps local `Owner`; **zero OIDC required** | Opens **no TCP ports**; connects outbound only to hosted Metis servers you explicitly link |
| **Hosted Server & Web UI (`cmd/metis serve`)** | Single static binary / Docker container; SQLite WAL (small) or PostgreSQL + Valkey 8 + private RustFS (scaled, ADR-034); **OIDC-only** (`metis_admin`, `metis_user`, `metis_guest`) | Serves SSR HTML + vanilla JS web UI, shared workspaces, `/oauth/*` OAuth 2.1 AS, `/mcp`, `/r/{connID}/...`, and optional reverse-proxy media offload |
| **Local MCP (`metis mcp`)** | Reads local SQLite + `<DataDir>/secret.key` (`0600`) concurrently with Desktop (`NoLock`/`NoScheduler`) | **Stdio JSON-RPC only** (no HTTP listener); accesses local workspaces and forwards remote calls via saved OAuth tokens |

For full architectural details, see [`docs/ARCHITECTURE.md`](ARCHITECTURE.md), [`docs/OPERATIONS.md`](OPERATIONS.md), and [`docs/plan/README.md`](plan/README.md).

---

## Security model

- **Local-first & zero-port desktop:** Standalone desktop opens no sockets and stores data locally; outbound connections happen only when you explicitly link a remote Metis host.
- **Zero third-party JS:** SSR HTML with vanilla ES module islands under strict CSP (`default-src 'none'`, same-origin assets only).
- **OIDC-only hosted identity + OAuth 2.1 PKCE:** Passwords and unauthenticated signups are removed from server mode; OAuth Bearer tokens validate SHA-256 hashes with refresh rotation; federated remote tokens are sealed at rest with XChaCha20-Poly1305 and protected by default-deny SSRF IP/loopback filtering.
- **Deny-by-default routing & append-only audit:** Every route declares an explicit capability wrapper and mutating browser requests require HMAC session-bound CSRF + Origin validation; auth/ACL/federation events write to an append-only hash-chained `audit_event` table.

Report vulnerabilities privately via [`SECURITY.md`](../SECURITY.md).

---

## Development

Prerequisites: Go 1.27+, platform GUI dependencies for Wails v3 desktop builds, and Node/Playwright for E2E checks. See [`CONTRIBUTING.md`](../CONTRIBUTING.md).

| Command | What it checks |
|---|---|
| `make check` | `fmt-check`, `assets-check`, `lint`, `cover-check` (`100%` in `internal/acl`), `repo-check` |
| `make test-slow` | Full `go test -race -count=1 ./...` |
| `make build` | Build `dist/metis` (`CGO_ENABLED=0`), `dist/metis-desktop`, and `dist/Metis.app` (macOS) |
| `make install-smoke` | Clean-environment migration, `/healthz`, `/readyz`, and `metis doctor --verify` |
| `make e2e` | Portable Playwright Chromium smoke checks |
| `make fuzz` | Fuzz targets (`FuzzACL`, `FuzzOrderKey`, `FuzzSpans`, `FuzzURL`) |
| `make security` | `govulncheck` and `gosec` |

---

## Status

Metis is **pre-1.0** (`0.1.0-dev`). Core features are backed by automated unit, integration, race, coverage, fuzz, Obscura, and Playwright checks, while macOS/Windows desktop builds remain unsigned/unnotarized. Single-node deployments default to SQLite WAL + local disk blobs, while pre-GA horizontal scaling (PostgreSQL + Valkey 8 + private S3/RustFS behind a reverse proxy, already including app-layer batching, scoped presence, lazy sidebar trees, and pure-stdlib S3 `blob.Backend` / `X-Accel-Redirect` offload) is specified in [`docs/plan/14-pre-ga-scale-architecture.md`](plan/14-pre-ga-scale-architecture.md) and **ADR-034**.
