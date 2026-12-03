# 05 — Architecture

Status: decision draft for v1. Related: [06-data-model](06-data-model.md), [07-api-and-sync](07-api-and-sync.md), and the UI contract in `wireframes/metis_compact_editorial_paper_ui_wireframe.html`.

Labels used throughout: **Decision** (committed for v1), **Proposal** (recommended, not committed), **Assumption** (unverified input).

## 1. Scope, constraints, assumptions

Metis is a hosted workspace: pages made of blocks, embedded databases, comments, an inbox, search, sharing, and a page tree. v1 is one Go binary and one database. The desktop shell arrives later and speaks the same HTTP and WebSocket contract.

- **D1 (Decision)** One shared Go codebase (`internal/*` + embedded `web/*`) with two thin entry points (ADR-025):
  - `cmd/metis` (`CGO_ENABLED=0` static sharing server & CLI with `serve`, `migrate`, `backup`, `restore`, `user`, `doctor`): deployable anywhere as a bare binary, `.deb`/`.rpm` server package, or Docker Compose stack.
  - `cmd/metis-desktop` (Wails v3 standalone desktop app): embeds the **exact same `internal/app` + `internal/server` (`http.Handler`) directly in-process** via Wails `AssetOptions.Handler` (`wails://`) and bridges `internal/realtime.Hub` over Wails' native in-process event bus — **binding zero TCP ports**, requiring zero external sharing server and zero SMTP relay.
  No sidecars, no broker, no cache server.
- **D2 (Decision)** Server-rendered HTML via `html/template`; routes and authorization live on the server. The browser receives a complete document before any script runs.
- **D3 (Decision)** Small hand-written ES modules ("islands"). No framework, no bundler, no transpiler, no node in the build.
- **D4 (Decision)** SQLite in WAL mode is the v1 system of record and ships the canonical DDL. Postgres is the v2/scale path behind the same repository interfaces; paired migrations are prepared but are not a GA gate (ADR-002).
- **D5 (Decision)** Minimal dependency set: stdlib router, `modernc.org/sqlite` (pure Go, FTS5), `github.com/coder/websocket`, `golang.org/x/crypto` (argon2id), `github.com/google/uuid` (UUIDv7), plus `github.com/wailsapp/wails/v3` imported **exclusively** by `cmd/metis-desktop` (so `cmd/metis` stays `CGO_ENABLED=0` with zero GUI dependency). Everything else is stdlib.
- **A1 (Assumption)** One region, TLS terminated by a reverse proxy. The binary trusts `X-Forwarded-*` only when `METIS_TRUST_PROXY=1`.
- **A2 (Assumption)** Reference host: 2 vCPU / 4 GB. Product targets: 50 concurrent editors, 1,000,000 blocks per workspace, 50 read requests/second at launch, 99.5% availability. The 250-editor / 1,000 rps figures are load-test headroom, not launch commitments. The 5k-blocks-per-page render cap is unchanged; the 100k-block corpus is the search benchmark.
- **A3 (Assumption)** Multi-workspace schema, usually one workspace per deployment. `workspace_id` is present on every tenant row from day one.
- **A4 (Assumption)** No object storage for content and no Redis in v1. Local disk and a durable `job` table carry those duties until a trigger in §5.3 fires; backups still ship to an off-host versioned object store as a GA gate (ADR-020). Email is in v1 for verification, password reset, and invites via an SMTP mailer (console mailer in dev).

**Non-goals for v1:** real-time character-by-character co-editing (CRDT/OT), anonymous editing, cross-workspace search, mobile native apps, plugin execution, audit export UI, and multi-region replication. Comments, presence, and leases are in scope; simultaneous character merging is not.

### 1.1 Stack choices, rationale, cost

| Choice | Rationale | Cost accepted |
|---|---|---|
| One Go binary | simplest deploy, backup, and desktop reuse; no service discovery | one process is a single failure domain until Postgres cutover |
| `net/http` + `ServeMux` patterns | Go 1.22 method/path patterns cover all routes; no router dependency | hand-written middleware and route grouping |
| `html/template` | contextual auto-escaping, no client renderer, templates are the component model | no typed props in templates; view models must be explicit |
| `modernc.org/sqlite` | pure Go, static cross-compilation, FTS5, no CGO for the server | slower than the CGO binding on write-heavy paths; must verify FTS5 at startup |
| `coder/websocket` | context-aware, one dependency, no transitive tree | fewer ecosystem examples than older libraries |
| Vanilla ES modules | no build step, no hydration mismatch, tiny payload | manual DOM updates; discipline required to avoid innerHTML |
| UUIDv7 generated in Go | time-ordered keys, index locality, no DB extension | 36-byte text keys in SQLite; app must never use random v4 for rows |
| Local content-addressed blobs | dedupe, immutable backups, no cloud dependency | no CDN; disk capacity is the operator's problem |
| Durable `job` table | backup/purge survive restarts without a broker | polling latency up to 1 s; at-least-once handlers |
| Hand-rolled metrics | 12 instruments, no dependency, trivial exposition | no exemplars, native histograms, or OTel export |

## 2. Deployment and runtime context

```mermaid
flowchart LR
  subgraph A["metis — one Go binary"]
    direction TB
    H["net/http ServeMux<br/>middleware + handlers"]
    V["html/template renderer<br/>block registry"]
    S["static assets<br/>CSS + ES modules"]
    W["WebSocket hub<br/>topics, presence, leases"]
    J["job workers<br/>backup, purge, email"]
    ST["store<br/>writer + reader pools"]
    BL["blob store<br/>sha256 paths"]
  end
  B["Browser<br/>SSR + six JS islands"] --> P["TLS reverse proxy"]
  P --> A
  DW["cmd/metis-desktop (Wails v3)<br/>In-process AssetOptions.Handler<br/>Zero TCP port"] -. "direct in-process ServeHTTP + events" .-> H
  H --> V
  H --> S
  H --> W
  H --> ST
  H --> BL
  J --> ST
  ST --> DB[("SQLite WAL<br/>data/metis.db")]
  ST -. "v2 cutover only" .-> PG[("Postgres")]
  BL --> FS[("data/blobs")]
  J --> SMTP["SMTP relay<br/>console mailer in dev"]
  A --> LOG["stdout JSON logs"]
  A --> MET["admin listener<br/>127.0.0.1:9090/metrics"]
```

One process owns the SQLite writer lock, the job queue, and the invalidation hub. A `flock` on `data/metis.lock` prevents a second `serve` process from opening the same data directory; the error message names the lock holder's PID. The admin listener is separate from the public listener so `/metrics` and `/debug/pprof` are never exposed by the app router.

### 2.1 Page render lifecycle

A request for `GET /w/acme-metis/p/8f1c...` (wireframe screen `01-page-editor.png`):

1. Proxy adds `X-Request-Id` if absent; `server` middleware assigns a UUIDv7, starts a timer, installs panic recovery and security headers.
2. Session middleware reads the `__Host-metis_session` cookie, hashes it, loads `session` + `app_user` in one query, and rejects expired or revoked sessions with `303 /login?next=...`.
3. Workspace middleware resolves `{workspace_slug}` and loads the caller's workspace role. Unknown workspace and non-member both return `404` to avoid leaking existence.
4. The page handler loads the page row and calls `acl.EffectiveRole(user, page)`. ACL evaluation walks page grant → collection (host page) → workspace role → general access (teamspaces removed per ADR-033), checks `acl_epoch`, and returns `403` or a role. The first layer naming the principal decides; `none` denies.
5. One query loads every live block for the page ordered by `(parent_block_id, order_key)`. Go builds the tree by parent map in O(n); depth is capped at 5 by the data model.
6. Auxiliary reads are bounded: comment count and open-thread summaries (one query), backlink count (one query), collection embeds on the page (at most 8, each with one properties/views query and the first 200 rows of the selected view). No per-block queries.
7. The view model is assembled and rendered: block partial per `type`, then the page screen, then the layout. Rendering goes to a pooled `bytes.Buffer`; a render error yields a 500 page, never a half-written document.
8. The response carries `ETag: "p<page.version>"`, `Cache-Control: private, no-cache`, and the CSP from §4.2. Gzip is applied above 1 KB.
9. The layout emits a non-executable `<script type="application/json" id="page-bootstrap">` payload (page id, version, leases, island config). Islands mount on the existing DOM; the WebSocket connects with a single-use 60 s ticket from `POST /api/v1/ws-ticket` to `GET /api/v1/ws?ticket=...`, pings every 30 s, closes at 90 s idle, and subscribes to `page:<id>`, `inbox:<user>`, `tree:<workspace>`, and `presence:<workspace>`.

### 2.2 Edit lifecycle

An edit batch from the editor island (wireframe: paragraph editing, todo checkbox, slash menu):

1. Focus on a text region calls `POST /api/v1/pages/{id}/leases` for `(block_id, field="text")`. The hub grants a 15-second lease and renders "Maya is editing" on other clients.
2. The island coalesces consecutive text/code edits on the same block (including folding initial typing into an unflushed `insert`), backs up pending ops to `sessionStorage`, and flushes on 1.5 s idle, 10 s active typing ceiling, 100 queued ops, lease release, `visibilitychange`, or `pagehide`. Each flush sends one `POST /api/v1/pages/{id}/ops` with `Idempotency-Key` and `base_version`.
3. Middleware checks session, CSRF (`X-CSRF-Token` must match the session-bound value), origin, content type, body limit (256 KB), and the edit rate limit.
4. `acl` requires `editor` on the page. The handler validates the envelope: known op kinds, UUID syntax, unique `op_id`s, props size, and no cross-page block ids.
5. `store` opens a write transaction (`BEGIN IMMEDIATE` on SQLite; `SERIALIZABLE` on Postgres), looks up the idempotency key, and returns the stored response on replay.
6. Structural ops require `base_version == page.version`; text ops require `block.version` match and a lease held by the caller. Order keys are computed inside the transaction from `after_id`.
7. Accepted ops mutate rows, bump `block.version`, append `block_revision` rows with `before`/`after`, update the FTS row, and bump `page.version` once per batch. The batch is atomic by default (`atomic: true`): one rejected op rolls back the whole batch. `atomic:false` exists only for bulk-import tooling.
8. Commit. Only after commit does the handler publish `inv` frames to the hub and enqueue notifications (mentions, access requests) as durable jobs.
9. Response is `200` with `applied[]`, `rejected[]`, and the new page version when the batch committed. Any rejection under atomic semantics returns `409` with the current version and no writes.
10. The originating island reconciles optimistic DOM state with the server's block versions; other clients receive invalidation and refetch the affected blocks or snapshot.

### 2.3 Working-set math

| Resource | v1 target | Why it fits |
|---|---|---|
| Block rows | 1M × ~700 B including JSON and indexes | ~700 MB table + ~300 MB FTS; the 64 MB page cache holds the hot set |
| Write rate | 60 edit batches/s peak at 50 editors | 2–4 ms per batch leaves the single writer well below saturation |
| Read rate | 50 req/s at launch; 1,000 rps load-test headroom | WAL readers; page render is 3–6 queries, not per-block |
| WebSocket connections | ~60 at launch; 300 at 250-editor headroom | ~2 KB per connection plus topic sets; one goroutine per connection |
| Blobs | 10 GiB/workspace | local disk; GC is a daily job, not a request-path concern |
| Backup | ~1.2 GB database | `VACUUM INTO` on the reference host; 15-minute cadence is cheap |

The first limit to break is write serialization under long transactions. The op path therefore forbids file I/O, email, and hub calls inside the transaction; those become jobs or post-commit effects.

### 2.4 Concurrency rules

- One write transaction at a time on SQLite; readers never block it. A transaction is capped at 100 ops and 256 KB, and the handler sets a 5 s context deadline.
- Page version is the structural serialization point; block version plus lease is the text serialization point. Two batches touching disjoint blocks may commit in either order because both are declarative.
- The hub is not a lock and is not durable. Leases are held in the hub on the fast path and mirrored to the `lease` table so a reconnect or hub restart can re-acquire; losing the hub drops presence and leases, never content. Leases are 15 s TTL, renewed every 5 s, with a 3 s grace after expiry and no steal while live.
- Post-commit effects (invalidation, notification job, audit) are best-effort and idempotent; a failed publish is repaired by the client's periodic version check or reconnect snapshot.

## 3. Package layout

| Path | Responsibility (one line) |
|---|---|
| `cmd/metis` | `CGO_ENABLED=0` sharing server & CLI: `main`, subcommand dispatch (`serve`, `migrate`, `backup`, `restore`, `user`, `doctor`), build version, exit codes. |
| `cmd/metis-desktop` | Wails v3 standalone desktop shell: wires `internal/app`'s `http.Handler` into Wails `AssetOptions.Handler` and `internal/realtime.Hub` into Wails events with zero TCP port. |
| `internal/app` | Wiring, startup order, listeners, signal handling, graceful shutdown. |
| `internal/config` | Env/flag parsing, defaults, validation, redacted dump. |
| `internal/server` | `http.ServeMux` routes, middleware chain, HTML and JSON handlers, problem responses. |
| `internal/view` | Template loading from `embed.FS`, layouts, view models, asset helper, security headers. |
| `internal/block` | Block type registry, props validation, rich-text span parser/renderer, order keys. |
| `internal/page` | Page CRUD, tree moves, snapshots, op validation and application. |
| `internal/dbview` | Collections, properties, views, row values, filter/sort evaluation. |
| `internal/comment` | Threads, comments, anchors, resolve/reopen. |
| `internal/notify` | Notifications, access requests, inbox queries, unread counts. |
| `internal/search` | FTS5/tsvector queries, ranking, snippets, filter predicates. |
| `internal/realtime` | WebSocket hub, topics, sequence numbers, presence, leases, backpressure. |
| `internal/auth` | Sessions, argon2id, cookies, CSRF, login throttling. |
| `internal/acl` | Effective role, inheritance order, grants, `acl_epoch` cache, escalation guard. |
| `internal/store` | DB open, dialect, pools, transaction helpers, repositories, idempotency. |
| `internal/store/migrations` | Embedded numbered SQLite DDL (canonical), plus prepared Postgres pairs; no other package writes DDL. |
| `internal/blob` | Content-addressed writes, reads, integrity checks, GC. |
| `internal/jobs` | Durable queue claim/complete, retry policy, worker pool, handlers. |
| `internal/mailer` | `Mailer` interface, SMTP implementation, console/no-op dev & standalone mailers, verification/reset/invite templates. |
| `internal/audit` | Append-only security and sharing events. |
| `internal/ids` | UUIDv7, opaque cursor encoding, request ids. |
| `internal/metrics` | Counters and histograms, Prometheus text exposition. |
| `web/templates` | Layout, screens, fragments, per-type block partials. |
| `web/static` | `app.css`, self-hosted fonts, one ES module per island. |

Handlers may call domain packages; domain packages may call `store` interfaces; `store` never imports `server` or `view`. `internal/page` does not know HTML. The reverse dependency is enforced by `go vet` plus a small `internal/archtest` test that walks imports.

## 4. Rendering strategy

The server renders the whole shell: sidebar tree, breadcrumbs, page header, block stack, database embed, drawer shell, dialogs. The browser is not a rendering runtime for first paint.

- **Block partials.** One template per registered type (`paragraph`, `heading`, `todo`, `callout`, `code`, `divider`, `image`, `file`, `database`, `table`). The registry in `internal/block` maps type → validator → template name → plain-text projector. Unknown or forward-versioned types render a read-only fallback that preserves the raw props, so old binaries do not destroy new content.
- **Rich text.** Props store span arrays, never HTML. A single renderer in `internal/block/richtext.go` escapes text and emits only `b`, `i`, `u`, `code`, `s`, and `a`. `template.HTML` is produced only there; no handler or template concatenates user strings into markup.
- **Databases.** The selected view is rendered server-side. Table, board, and list share one row projection; board grouping happens in Go from the `status` property. Tabs are links (`?view=<viewSlug>`), so the view works before JS and is shareable. The island upgrades them to in-place swaps.
- **Drawer.** Comments and backlinks are server-rendered fragments linked from tabs. The island intercepts tab clicks and fetches `.../comments` or `.../backlinks`; without JS the same URLs return a full page with the drawer open.
- **Dialogs.** Quick Find and Share are `<dialog>` elements rendered closed. `?panel=share` or `?panel=search` renders them open; submits post normal forms and redirect. The island upgrades to JSON and partial updates.

### 4.1 Islands

| Island | Mount marker | Behavior | No-JS fallback | Budget (gzip) |
|---|---|---|---|---|
| `editor` | `[data-island="editor"]` | contenteditable text regions, block selection, slash menu, leases, op batching, optimistic state | Read-only page + "editing needs JS" banner | 14 KB |
| `comments` | `[data-island="comments"]` | drawer tabs, thread render, reply, resolve/reopen | Server fragments; read-only replies | 5 KB |
| `quickfind` | `[data-island="quickfind"]` | ⌘K dialog, debounced search, keyboard navigation | `GET /w/{ws}/search` results page | 5 KB |
| `dbview` | `[data-island="dbview"]` | table/board/list swaps, filter/sort menus, inline cell edit | Links with `?view=`, `?filter=`, `?sort=` | 9 KB |
| `inbox` | `[data-island="inbox"]` | filters, select, mark read, approve/decline | Links + POST forms with 303 | 4 KB |
| `chrome` | `[data-island="chrome"]` | theme/density, sidebar collapse, share dialog, toasts | OS theme, normal links, full-page share | 4 KB |

Shared modules: `api.js` (fetch, CSRF, problem parsing, retry), `dom.js` (delegation, focus, `textContent` helpers), `toast.js` (one live region), `block-registry.js` (unified `BlockPlugin` registry, lazy plugin loader, and paste/drop matcher), `core-blocks.js` (the 12 built-in core blocks including the unified multi-item list engine for `bullet_list`, `numbered_list`, and `todo`). Lazy built-in plugins under `web/src/blocks/` (`pdf`, `diagram`, `whiteboard`) are minified into `static/blocks/` and budgeted separately at ≤24 KiB gzip per JS file. Eager core JS budget: 60 KiB gzip (raised from 56 KiB for the unified multi-item list engine). Each island is loaded with `type="module"` and `defer`; only islands present in the document are requested.

### 4.2 Progressive enhancement rules

1. Every route works as a GET or form POST before JS; islands add speed, not capability.
2. The server is the only source of truth for page structure. Islands never invent block ids the server has not acknowledged, except client-generated ids in an insert op.
3. Links, not click handlers, switch views, filters, sorts, and tabs. JS upgrades by `preventDefault` and fetching the same URL with `Accept: text/html`.
4. State-changing forms use POST + 303. JS may intercept, call the JSON endpoint with the CSRF header, and update the DOM; failure falls back to the form.
5. No user content through `innerHTML`. JSON bootstrap is escaped; rich text is rendered server-side; client templates use `textContent`/`cloneNode`.
6. An island failure must leave a readable document. A global `error` listener shows a dismissible banner and reports the island name; it never blanks the page.
7. Editing is the explicit JS boundary. Without JS the editor renders read-only with the reason and a link to the desktop shell later.
8. CSP: `default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self'; connect-src 'self'; frame-ancestors 'none'` globally (and `frame-src 'self'; object-src 'self'; frame-ancestors 'self'` scoped specifically to authenticated `page`/`row_detail` editor documents, paired with authenticated `GET /f/{id}?inline=1` for `application/pdf` serving `Content-Disposition: inline` and `CSP: default-src 'none'; frame-ancestors 'self'`, so built-in plugins like `pdf` render natively in macOS `WKWebView` over `wails://` as well as Chromium/Firefox/Safari while keeping `GET /f/{id}` `Content-Disposition: attachment` and blocking all third-party framing). There is no inline executable script and no nonce; the JSON bootstrap is a non-executable `<script type="application/json">` data block.
9. No user-agent sniffing; `navigator.onLine` only toggles a banner, not capabilities.

Assets need no build. `app.css` and island modules are served with `Cache-Control: no-cache` + ETag; fonts are versioned by filename and served immutable for a year. `{{asset "app.css"}}` appends `?v={{.Build}}` for cache busting when the binary changes.

### 4.3 HTML semantics and accessibility

The compact density in the wireframe must not cost keyboard or screen-reader access.

- One `<h1>` per screen (page title or "Inbox"/"Home"); block headings are `<h2>`/`<h3>` by level, never chosen for size.
- Sidebar is a `<nav>` with a tree pattern: `aria-expanded` on section and page toggles, `aria-current="page"` on the active item, roving tabindex.
- The editor regions are `contenteditable="plaintext-only"` with `role="textbox"`, `aria-multiline`, and a visible focus ring; block type is announced via `aria-label`.
- The comments drawer is a complementary landmark with labelled tabs; reply form has a real `<label>` (visually hidden is allowed).
- Dialogs use `<dialog>` + `showModal()`; focus returns to the trigger on close; Escape closes before the global handler sees it.
- Toasts use `role="status"` and `aria-live="polite"`; errors use `role="alert"`. Status is never conveyed by color alone (the status pills carry text).
- Minimum hit target 24×24 CSS px even in "tight" density; `prefers-reduced-motion` disables drawer and toast transitions.

## 5. Storage

### 5.1 Ownership and connections

`internal/store` is the only package allowed to open a database, write SQL, or apply DDL. v1 ships canonical SQLite migrations in `internal/store/migrations/NNNN_name.sqlite.sql`, applied in version order. Postgres pairs (`NNNN_name.pg.sql`) are embedded and prepared for the v2/scale path but are not a GA gate. A `schema_migration` row records version, name, checksum, and timestamp; a checksum mismatch refuses startup.

Migration workflow: (1) take an automatic `VACUUM INTO` backup; (2) acquire the SQLite file lock or Postgres advisory lock; (3) run each pending file in its own transaction, in version order; (4) insert the checksum row in the same transaction; (5) run `PRAGMA optimize`/`ANALYZE`; (6) start serving. A failure rolls back the file, leaves the version untouched, and refuses to serve. There are no down migrations: rollback is restore-from-backup, and a rollback binary must tolerate the previous schema (expand/contract discipline for future changes).

- Two pools: `writer` (`MaxOpenConns(1)`) and `reader` (`MaxOpenConns(max(4, GOMAXPROCS))`). WAL permits readers during a write. Any read that must observe the caller's uncommitted write goes through the transaction, not the reader pool.
- SQLite PRAGMAs on every connection: `journal_mode=WAL`, `synchronous=FULL`, `foreign_keys=ON`, `busy_timeout=5000`, `temp_store=MEMORY`, `cache_size=-65536`, `wal_autocheckpoint=1000`. `FULL` fsyncs on every commit, so a committed write survives process kill and OS crash (ADR-002); device loss is still bounded by the 15-minute backup. Commit p95 is measured because the fsync is on the edit path.
- A background checkpoint runs when the WAL exceeds 64 MB or the writer has been idle for 30 seconds. `PRAGMA optimize` runs at shutdown and after migrations.
- Postgres is the v2/scale dialect, not the v1 runtime. It uses `SERIALIZABLE` for op batches and explicit `SELECT ... FOR UPDATE` where the SQLite path relies on the single writer. The dialect layer rewrites placeholders and the few divergent statements; it does not pretend the engines are identical.

### 5.2 Backups and restore

**Decision.** Every 15 minutes the `backup` job runs `VACUUM INTO 'backups/metis-<utc>.db'`, fsyncs, records size and SHA-256, and prunes according to retention (48 quarter-hour, 14 daily, 8 weekly, 12 monthly). Snapshots are `age`-encrypted and shipped off-host to a versioned object store with a 30-day object lock. A blob manifest lists `sha256` and size; because blobs are immutable and content-addressed, each snapshot only needs new objects copied or hard-linked.

Restore drills are scheduled quarterly: restore the newest database plus manifest into a scratch directory, run `metis doctor --verify`, compare page/block counts against the audit log, and report duration. Targets: RPO 15 minutes, RTO 60 minutes (30-minute goal). **Known gap:** backups on the same disk are not disaster recovery; off-host shipping is a GA gate (ADR-020).

### 5.3 Postgres cutover triggers (v2/scale path)

| Trigger | Threshold | Action |
|---|---|---|
| Horizontal scale | second app instance required | Postgres + shared invalidation bus |
| Write latency | op commit p95 > 40 ms for 10 min, or `SQLITE_BUSY` > 0.1% of writes | rehearse cutover |
| Database size | > 20 GB, or backup > 90 s | move to Postgres |
| Editors | sustained > 50 concurrent editors, or the 250-editor load test has < 20% headroom | load test, then Postgres |
| Search | FTS p95 > 33 ms on the 100k-block corpus after `optimize` (10% regression gate over the 30 ms budget) | Postgres `tsvector`/GIN |
| Reporting | read replica or analytics required | Postgres |

Cutover is a planned 30–60 minute freeze: stop writes, copy rows in FK order, verify counts and per-table checksums, switch the connection string, run smoke tests, keep SQLite read-only for seven days for rollback. The repository interfaces and prepared Postgres pairs exist from v1 so this is a deployment, not a rewrite; the Postgres pairs are not a GA gate.

## 6. Background work and services

### 6.1 Jobs

**Decision.** Durable `job` table, four workers in-process, at-least-once delivery, idempotent handlers.

- Claim: Postgres `FOR UPDATE SKIP LOCKED`; SQLite `UPDATE ... WHERE id = (SELECT ...) RETURNING`, safe because there is one writer.
- Retry: exponential backoff 1s → 5m, `max_attempts=5`, then `dead` and a metric. Handlers must be safe to run twice; they key on a natural id (backup timestamp, page id, notification id).
- Kinds: `backup`, `purge_trash`, `prune_revisions`, `prune_sessions`, `prune_idempotency`, `prune_jobs`, `gc_blobs`, `reindex_search`, `send_email` (verification, reset, invite), `export_page` (later).
- Jobs never run inside a request transaction. A handler opens its own short transaction and records outcome.

### 6.2 Search

FTS is updated in the same transaction as the content, not by a separate indexer, so a committed page is always searchable. SQLite uses FTS5 tables with `unicode61 remove_diacritics 2` and `prefix='2 3'`; Postgres v2 uses a stored `tsvector` with a GIN index and the `simple` configuration (predictable across languages; prefix queries cover the UI's needs, and we accept no stemming). Quick Find issues two ranked queries (page titles, block text), merges, dedupes by page, and returns the top 20 with `snippet()`. The 30 ms p95 budget on the 100k-block corpus includes both queries.

### 6.3 Files, email, configuration

- **Files.** Upload streams to `data/tmp`, hashes while writing, fsyncs, then renames to `data/blobs/<aa>/<bb>/<sha256>`. A `file` row points at the blob. Max 25 MiB per file, 10 GiB per workspace (config), 20 uploads/minute/session, MIME sniffed and allowlisted for inline display; everything else is `Content-Disposition: attachment`. Access always re-checks page ACL; there are no public blob URLs.
- **Email.** A `mailer.Mailer` interface with an SMTP implementation and a console/no-op mailer for development and standalone mode, driven by the durable `send_email` job. v1 sends address verification, password reset, and workspace invite messages in server mode. If SMTP is unconfigured in production `--mode=server` the app refuses to start; in `--mode=standalone` or dev (`METIS_MAILER=console`), no SMTP relay is required. There are no notification or digest emails in v1.
- **Configuration.** Precedence: flag > env > `metis.env` > default. Mode: `METIS_MODE` (`standalone` in `cmd/metis-desktop` with **zero TCP listener** and OS user data dir by default; `server` in `cmd/metis serve` for multi-user sharing servers). Standalone mode opens no network port, auto-bootstraps a local Owner + workspace on first run, and requires zero external services or SMTP. Required in production `server` mode: `METIS_BASE_URL`, `METIS_DATA_DIR`, `METIS_DB_URL`, `METIS_SECRET_KEY`, and SMTP (`METIS_SMTP_ADDR`, `METIS_SMTP_FROM`; optional `METIS_SMTP_USERNAME`/`METIS_SMTP_PASSWORD`). Others: `METIS_ADDR` (default `127.0.0.1:8080`, server mode only), `METIS_ADMIN_ADDR` (`127.0.0.1:9090`, server mode only), `METIS_TRUST_PROXY`, `METIS_LOG_LEVEL`, `METIS_MAX_UPLOAD_BYTES`, `METIS_SESSION_IDLE`, `METIS_SESSION_ABSOLUTE`, `METIS_MAILER` (`smtp` or `console`), `METIS_DEV`. `metis doctor` prints the effective config with secrets redacted.

### 6.4 Logging, metrics, security

- **Logs.** `log/slog` JSON to stdout. Every request logs `request_id`, `route`, `method`, `status`, `duration_ms`, `bytes`, `workspace_id`, `user_id`; never cookies, tokens, passwords, or block text. Health checks are logged at debug.
- **Metrics.** Hand-rolled counters/histograms exposed on the admin listener: `metis_http_requests_total{route,status}`, `metis_http_request_duration_seconds`, `metis_edit_batches_total{result}`, `metis_edit_ops_total{kind,result}`, `metis_ws_connections`, `metis_ws_frames_dropped_total{reason}`, `metis_sqlite_busy_total`, `metis_fts_query_duration_seconds`, `metis_job_failures_total{kind}`, `metis_backup_last_success_timestamp_seconds`, `metis_build_info`. Rationale: ~12 instruments do not justify a client library; cost: no exemplars or OTel export until a real need appears.
- **Sessions and CSRF.** 32-byte random session token, stored as SHA-256; sessions are 30 days absolute and 7 days idle. Cookie `__Host-metis_session`, `HttpOnly`, `Secure`, `SameSite=Lax`, `Path=/`. CSRF is double-submit: a readable `__Host-metis_csrf` cookie plus the `X-CSRF-Token` header, both bound to the session id; unsafe requests also require an allowed `Origin`.
- **ACL cache.** Effective role cached in a 10k-entry LRU keyed by `(user, page, max(workspace.acl_epoch, page.acl_epoch))`. Membership, page_acl, share, or restriction changes bump `workspace.acl_epoch` and the affected `page.acl_epoch`, and publish an `acl` invalidation. A role change also bumps `app_user.session_version`, forcing session revalidation. This is what the wireframe's "acl_epoch bumped to 42" notification refers to.
- **Escalation guard.** A grant may not exceed the grantor's own role. Page grants can widen access only for users already in the workspace and may reduce inherited access; there are no guest identities in v1 (model flag off). Only a page `full` grant or workspace `owner`/`admin` may invite or change access; page `edit` cannot. Share links cap at `view` or `comment` and never become a session. `owner` is singular per workspace and transferable only by the current owner.

## 7. Performance budgets

| Path | Budget | How the architecture meets it |
|---|---|---|
| HTML TTFB, cached shell | p95 200 ms / p99 500 ms | one blocks query, no ORM, prepared statements, pooled render buffers |
| Full page server render (SSR) | p95 50 ms | tree built in Go, at most 8 collection queries, template parse at startup |
| Edit acknowledgement | p95 400 ms | single write transaction with `synchronous=FULL` fsync, FTS in the same tx |
| Keystroke to paint | p95 50 ms | local DOM update before the round-trip; no client renderer |
| Remote invalidation | 150 ms after commit | in-process hub publish after commit, no polling |
| Quick Find | p95 30 ms at 100k blocks | FTS5 prefix index, two queries, top-20 merge |
| Page HTML transfer | 120 KB gzip | compact markup, no serialized state beyond bootstrap JSON |
| JS / CSS | 60 KiB eager core (24 KiB/lazy plugin) / 18 KiB gzip | six small islands, unified block & list engine, one stylesheet, fonts subset |
| LCP (p75, cable) | 1.2 s | server HTML, self-hosted fonts with `font-display: swap`, no client data waterfall |
| Cold start | 1 s | embedded templates/assets, migrations checked, no warm-up crawl |
| RSS | 384 MB at 250-editor headroom; ~200 MB at launch | bounded hubs, 64 MB SQLite cache, no per-connection document copies |

Measurement: histograms above plus Go benchmarks for render, op apply, and FTS at 100k blocks. A nightly job replays a synthetic 5k-block page through render and edit paths and fails the run if p95 regresses more than 10%. **Proposal:** add `go test -bench` thresholds to CI once the skeleton exists.

## 8. Operations and failure behavior

- **Startup order:** config validate → data dir + lock → open DB → migrate (unless `--no-migrate`) → verify FTS5 is compiled in (`PRAGMA compile_options` must contain `ENABLE_FTS5`) → start hub → start jobs → bind listeners → ready.
- **Graceful shutdown:** stop accepting, drain HTTP for 10 s, send WS close `1001`, stop job claims, checkpoint WAL, close pools, release lock.
- **DB busy:** retry the transaction up to 3 times with 10–40 ms jitter, then return `503` with `Retry-After: 1`; increment `metis_sqlite_busy_total`.
- **Disk full:** reject uploads and new jobs with `507`; backups fail loudly; the app stays readable. `doctor` reports free space and last backup age.
- **Hub slow consumer:** never blocks the writer; see 07 §4.5. The edit path commits before publishing, so a dead hub cannot lose data.
- **Migration failure:** transaction rolls back; the binary refuses to serve; the pre-migration backup path is printed. No automatic downgrade.

| Failure | Detection | User-visible behavior | Recovery |
|---|---|---|---|
| SQLite writer busy | `SQLITE_BUSY` after 5 s | 503 + `Retry-After` | retry 3×; operator checks long transaction |
| Disk full | write/upload error | 507; reads continue | free space; `doctor` shows last good backup |
| Backup fails | job error metric + log | none in UI | alert; next run retries; RPO grows until fixed |
| Hub overflow | dropped-frame counter | slow client gets `resync` | client refetches snapshot; no data loss |
| FTS missing/corrupt | startup check or query error | search 503; page reads unaffected | `reindex_search` job rebuilds from blocks |
| Migration checksum mismatch | startup | refuses to serve | restore code/schema pair; investigate |
| Lease holder vanished | TTL expiry + 3 s grace | "editing" pill disappears | next editor acquires lease; no steal while live |
| Share link leaked | audit/usage spike | operator revokes | revoke cascades to ACL epoch bump |

## Open questions

All six are resolved in [13-decisions](13-decisions.md): single node with 99.5% availability and RTO 60 (05-Q1); publish in-process (05-Q2); 5k blocks/page hard cap with 500 + 200-block windows (05-Q3); desktop auth deferred with the shell (05-Q4/ADR-008); titles and block text only (05-Q5); workspace + page `acl_epoch` (05-Q6).
