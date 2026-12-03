# 14 — Pre-GA Dual-Mode Scale Architecture (ADR-034)

**Status:** Accepted (ADR-034)
**Target collaborator profile:** 1,000+ concurrent collaborators comfortably, scaling horizontally to 10,000+ in hosted deployments, with zero functional or operational regression for offline-first standalone desktop (`cmd/metis-desktop`) and small single-node installs (`cmd/metis serve`).

---

## 1. Two Clean Topologies, One Codebase

Metis deliberately avoids a third "per-workspace SQLite shard" topology (which fragments foreign keys, complicates cross-workspace `MovePageToWorkspace`, requires N-file backup orchestration, and still bottlenecks large shared workspaces on one SQLite writer lock).

```mermaid
flowchart LR
  subgraph Local ["Topology 1: Local Desktop / Small Single-Node"]
    D["Metis Desktop or Single-Node Server"] --> SQL["Single SQLite WAL (metis.db)"]
    D --> LFS["LocalFS blob.Backend (data/blobs + variants/)"]
    D --> IH["In-Process realtime.Hub"]
  end

  subgraph Hosted ["Topology 2: Scaled Hosted Cluster (1,000 - 10,000+)"]
    RP["Reverse Proxy (nginx / Caddy)"] --> N1["Metis Node 1"]
    RP --> N2["Metis Node N"]
    RP -- "X-Accel-Redirect / internal proxy" --> RFS["Private RustFS (S3-compatible)"]
    N1 --> PG["PostgreSQL (workspace_id leading keys)"]
    N2 --> PG
    N1 --> VK["Valkey 8 (Pub/Sub, Leases, Watch Notifiers, Rate Limits)"]
    N2 --> VK
    N1 -. "SigV4 S3 API" .-> RFS
    N2 -. "SigV4 S3 API" .-> RFS
  end
```

---

## 2. Rollout Phases

### Phase 0 — App-Layer Scale Foundation (Complete)
- **Async batched visits:** `visit_tracker` coalesces `RecordPageVisit` writes off `GET /w/{ws}/p/{pageID}` into batched `RecordPageVisitsBatch` transactions and drains cleanly on shutdown before WAL checkpoints.
- **Pluggable blobs & image renditions:** `blob.Backend` interface (`LocalFSBackend`), pure-Go bilinear `?size=thumb|preview` caching under `variants/<size>/...`, and `?size=` serving on `GET /f/{fileID}`.
- **Scoped/bounded realtime presence:** `MaxPresencePerTopic = 50`, accurate `Frame.TotalUsers`, 500 ms leading/trailing broadcast coalescing, per-client presence coalescing, and `MaxWorkspacePresenceClients = 100` cap keeping `page:<id>` presence active.
- **Lazy/windowed sidebar & narrow ETags:** `ResolveWorkspaceBundle` inline cap (`DefaultSidebarInlineLimit = 200`), `ListSidebarChildPages` (`has_children` + pagination), `ListSidebarWindow` (roots + active ancestor branch), extended `GET /api/v1/pages?parent_id=...`, lazy expand UI (`web/src/blocks/federation/index.js`), and narrower `computePageRenderETag`.
- **Streaming exports & batched revision pruning:** Uncompressed `zip.Store` binary media, `media-manifest.json`, `include_media=false` manifest-only exports, and `PruneBlockRevisionsBatched`.

### Phase 1 — S3 / RustFS `blob.Backend` & Reverse-Proxy Offload (Complete)
- **Pure-stdlib SigV4 S3 backend (`internal/blob/s3.go`):** Zero third-party SDK dependencies; path-style (RustFS/MinIO default) and virtual-hosted style support over `AWS4-HMAC-SHA256`, key prefix scoping, and safe `ReadSeekCloser` range streaming.
- **Configuration (`METIS_BLOB_*`):**
  - `METIS_BLOB_BACKEND` (`local` default | `s3`)
  - `METIS_BLOB_S3_ENDPOINT`, `METIS_BLOB_S3_BUCKET`, `METIS_BLOB_S3_REGION`, `METIS_BLOB_S3_PREFIX`, `METIS_BLOB_S3_PATH_STYLE`
  - `METIS_BLOB_S3_ACCESS_KEY`, `METIS_BLOB_S3_SECRET_KEY` (write-only, redacted in `metis doctor`)
  - `METIS_BLOB_ACCEL_HEADER` (e.g., `X-Accel-Redirect`), `METIS_BLOB_ACCEL_PREFIX` (e.g., `/_internal_blobs`)
- **Zero-trust reverse-proxy offload:** RustFS never accepts public browser traffic directly. Metis validates ACLs/share tokens on `GET /f/{fileID}` (including materializing derived `?size=thumb|preview` variants), emits cache headers / `304`, and sets the configured internal accel header so nginx/Caddy streams the object directly from private RustFS, keeping `img-src 'self' data:` CSP intact.

### Phase 2 — Single-Source ANSI SQL & PostgreSQL Runtime (Complete)
- **Phase 2a (Dialect Prep):**
  - `internal/store/dialect.go`: `DialectSQLite` / `DialectPostgres`, string/comment-aware `Rebind` (`?` → `$1..$N`), unified `SQLBool` / `SQLTime` / `SQLNullTime` scanners, ANSI `ON CONFLICT DO NOTHING` in place of SQLite `INSERT OR IGNORE`, and PostgreSQL `SQLSTATE 23505` / `23503` constraint matching.
- **Phase 2b (Runtime Driver & Tooling):**
  - Wired `github.com/jackc/pgx/v5` (`database/sql` stdlib driver) when `METIS_DB_URL` uses `postgres://` / `postgresql://`.
  - Added dialect-isolated Postgres `tsvector` + GIN FTS (`ORDER BY ts_rank`) and pipelined bundle queries for `ResolveWorkspaceBundle` / `LoadPageRenderBundle`.
  - Verified the `internal/store` suite against both SQLite and PostgreSQL (`METIS_TEST_PG_DSN` via `make test-pg`).
  - Added `metis migrate-data` for offline one-shot SQLite → PostgreSQL and LocalFS → S3/RustFS migration with hash verification.

### Phase 3 — Valkey 8 Realtime, Block Leases, Watch Notifiers, & `compose.scale.yaml` (Complete)
- **Node-refcounted page realtime (`page:<pageID>`):** App nodes `SUBSCRIBE` in Valkey 8 only while ≥1 local client watches `<pageID>` (`O(nodes with viewers)`), keeping cross-node presence (`Frame.TotalUsers`) and live page/comment invalidations sub-10 ms.
- **Distributed block leases in Valkey:** Moved 15s/30s single-writer block edit leases to atomic `SET metis:lease:<page>:<block> <payload> NX EX <ttl>` with LUA/CAS renewal & release so keystroke lease heartbeats never hit Postgres.
- **Watched-page edit notifiers (`page_watch` + `user:<userID>`):**
  - Added Migration `0008_page_watch` (`workspace_id, page_id, user_id, created_at`) and `/api/v1/pages/{pageID}/watch` subscriptions.
  - Edits publish 30s-debounced `page_edited` notifier frames to active watchers via `Broker.AllowWatchNotify`.
- **3-service scaled ops stack:** Shipped [`compose.scale.yaml`](../../compose.scale.yaml) + [`deploy/proxy/nginx.scale.conf`](../../deploy/proxy/nginx.scale.conf) wiring Metis stateless replicas + PostgreSQL + Valkey 8 + private RustFS.

### Phase 4 — 10k-User Load Verification & Read/Partition Readiness (Complete)
- **Optional PostgreSQL read-replica routing (`METIS_DB_READ_URL` / `--db-read-url`):** `internal/config` validates and redacts `DBReadURL`; `internal/store/postgres.go` opens a dedicated `s.reader` pool (`pgReadMaxOpenConns = 50`, `pgReadMaxIdleConns = 15`) closed cleanly alongside `s.writer`, keeping `SQLite` desktop/single-node setups single-pool.
- **Declarative partitioning readiness (`Migration 0009` + `TestPostgresPartitioningReadiness`):** Added leading `workspace_id` composite indexes on `block_revision`, `thread`, `comment`, and `notification` in `0009_workspace_partition_indexes.{sqlite,pg}.sql`, and enforced via `TestPostgresPartitioningReadiness` that all 9 high-volume tables (`page`, `block`, `block_revision`, `thread`, `comment`, `file`, `audit_event`, `page_watch`, `notification`) carry `workspace_id uuid not null` and a leading `workspace_id` index/key ready for `PARTITION BY HASH (workspace_id)`.
- **Scale benchmark suite (`make bench-scale`):** Added `BenchmarkHubPresence1000Clients`, `BenchmarkWatchNotifyDebounce10k`, `BenchmarkWindowedSidebarRender500Pages`, and `BenchmarkVisitTrackerCoalesce10k` alongside `BenchmarkHTTPWorkspaceSearch100kACL`.
