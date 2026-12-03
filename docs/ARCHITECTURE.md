# Architecture Summary

Metis is a local-first, offline-first personal knowledge management system built in Go with SQLite WAL + FTS5 and server-rendered `html/template` views progressively enhanced by six vanilla ES module islands (`editor`, `comments`, `quickfind`, `dbview`, `inbox`, `chrome`).

For the full specification, see [docs/plan/05-architecture.md](plan/05-architecture.md), [docs/plan/06-data-model.md](plan/06-data-model.md), [docs/plan/07-api-and-sync.md](plan/07-api-and-sync.md), [docs/plan/08-permissions-and-security.md](plan/08-permissions-and-security.md), and [docs/plan/13-decisions.md](plan/13-decisions.md).

## Dual-Target Shape

Both targets compile from the exact same `internal/*` and `web/*` packages:

1. **Standalone Desktop (`cmd/metis-desktop`, Wails v3)**:
   - Mounts `internal/server.Handler` directly into Wails `AssetOptions.Handler` (`wails://`) with **zero listening TCP ports**, zero external backend, and zero SMTP dependency (while defaulting `FederationAllowPrivateNetwork=true` so optional remote federation can reach LAN/split-DNS servers).
   - Bridges `internal/realtime.Hub` onto Wails' native in-process event bus.
   - Auto-bootstraps a local Owner principal and workspace in the OS user data directory.

2. **Self-Hosted Sharing Server (`cmd/metis`, `CGO_ENABLED=0`)**:
   - Single static binary providing `serve`, `migrate`, `backup`, `restore`, `doctor`, and `user` subcommands.
   - HTTP listener binds `127.0.0.1:8080` behind a TLS reverse proxy (Caddy or nginx); admin metrics/pprof bind `127.0.0.1:9090`.
   - Transactional email (`verify`, `reset`, `invite`) runs via durable jobs and SMTP in server mode (or console/noop mailer in dev and standalone mode).

## Request Lifecycle & Trust Boundary

- **Edge / Proxy**: Terminates TLS 1.2+, enforces HSTS and 26 MiB body cap, strips/sets forwarded headers (`METIS_TRUST_PROXY=1`), blocks `/metrics`, `/debug`, and `data/`, and disables buffering for `/api/v1/ws`.
- **Server / Auth**: Session cookies (`__Host-metis_session`), HMAC-bound double-submit CSRF (`__Host-metis_csrf` + `X-CSRF-Token`), Origin validation, and in-memory token-bucket rate limiters protect every mutation.
- **Authorization**: Every route declares an explicit capability in `internal/server/routes.go`; middleware enforces session/workspace membership & admin baselines while handlers enforce resource-level checks through the workspace + page ACL engine (page -> collection -> workspace -> general access, ADR-033), failing closed with `404`/`403`.
- **Share & Public Isolation**: `/s/{token}`, canonical `/pub/{workspace_slug}/{id}` (CSPRNG 12-hex opaque IDs on new publishes), and legacy unambiguous `/pub/{slug}` stay outside session upgrade flows, render through allowlisted read-only view models, and authorize embedded media via scoped share tokens/cookies.

## Storage

- **SQLite WAL (v1 core)**: `data/metis.db` with `synchronous=FULL`, `foreign_keys=ON`, `busy_timeout=5000`, one writer pool (`MaxOpenConns(1)`), and a concurrent reader pool guarded by OS file locking (`flock` on Unix, `LockFileEx` on Windows via `data/metis.lock`). PostgreSQL remains a planned v2 scale-out target.
- **FTS5**: `block_fts` and `page_fts` updated in the same transaction as content mutations.
- **Content-Addressed Blobs**: Stored under `data/blobs/aa/bb/<sha256>`, soft-deleted when unreferenced by pages/blocks, and reclaimed on trash purge / GC.
- **Audit Log**: Append-only `audit_event` table protected by `BEFORE UPDATE`/`DELETE` triggers and a SHA-256 hash chain covering both workspace events and `"system"`-scoped authentication events, verified by the scheduled `audit_digest` job.

## Dependency Direction

- `cmd/metis-desktop` is the **only** package permitted to import `github.com/wailsapp/wails/v3`.
- `internal/server` and `internal/view` sit at the HTTP/HTML boundary and depend inward on domain packages.
- `internal/store` and domain packages (`internal/auth`, `internal/audit`, `internal/ids`, `internal/config`, `internal/mailer`, `internal/metrics`, `internal/jobs`, etc.) NEVER import `internal/server` or `internal/view`.
- Enforced automatically by `internal/archtest`.
