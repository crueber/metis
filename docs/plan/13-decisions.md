# 13 — Decisions

Decision log for Metis (`v1` / pre-GA). Each ADR is immutable once accepted; a reversal is a new ADR that supersedes it. Status: **accepted** (committed), **proposed** (needs sign-off before the owning phase), **deferred** (out of v1, with a trigger). ADR-001–022 are the original set; ADR-023–024 close the final reconciliation; ADR-025–034 cover dual-mode standalone/server runtime, coverage ratchets, plugins, OIDC/OAuth/MCP/federation, teamspace removal, and pre-GA dual-mode hosted scale. Every open question in docs 00–10 is resolved in §3, either decided or deferred with a trigger and owner role. §5 is the single source for frozen numeric targets.

## 1. Architecture decision records

### ADR-001 — Go monolith with server rendering and vanilla islands

**Status:** Accepted
**Context:** Small self-hosted teams, a dense editorial UI, and a requirement for one binary with no Node toolchain.
**Options:** (a) Go + `html/template` + hand-written ES modules; (b) SPA + JSON API; (c) SSR with a hydration framework.
**Decision:** (a). The server renders the full document; six islands (`editor`, `comments`, `quickfind`, `dbview`, `inbox`, `chrome`) upgrade it. No bundler, transpiler, or node in the build. Eager core JS ≤60 KiB gzip (raised from 56 KiB for the unified multi-item list engine shared by `bullet_list`, `numbered_list`, and refactored `todo`; per-island budgets including `editor.js` ≤14 KiB remain unchanged, and lazy built-in plugins under `static/blocks/` are gated separately at ≤24 KiB each).
**Consequences:** Server owns routes and authorization; no client router; manual DOM updates; editing needs JS but reading does not; smallest deploy and test surface.
**Refs:** 05 §1.1, §4; 10 §4.

### ADR-002 — SQLite WAL first, Postgres behind interfaces

**Status:** Accepted
**Context:** Reference workspace is ≤250 members and 1M blocks; one region; a single writer is acceptable at launch.
**Options:** SQLite WAL; Postgres from day one; embedded KV; MySQL.
**Decision:** SQLite WAL with `synchronous=FULL`, one writer and a reader pool; Postgres sits behind the same repositories with paired migrations and cutover triggers.
**Consequences:** Simplest backup/restore and deploy; write serialization is the ceiling; no long transactions; `SQLITE_BUSY` is a first-class metric. `synchronous=FULL` supersedes 05 §5.1's `NORMAL`.
**Refs:** 05 §5, 06 §9, 12 §3, 12 §10.

### ADR-003 — Block tree with fractional base-62 order keys

**Status:** Accepted
**Context:** Blocks need stable order, cheap moves, concurrent inserts, and idempotent replay.
**Options:** Integer position; parent array; fractional key; linked list.
**Decision:** A base-62 fractional `order_key` per `(page, parent)`, compared as bytes; the client sends `after_id`, never an index or key; the server computes neighbors in the transaction. Rebalance at 48 bytes or a 40-char shared prefix. A workspace `tree_version` covers sidebar moves.
**Consequences:** One-row moves; replay is valid against a changed tree; rebalance is rare maintenance; no cross-page block moves in v1; keys ≤48 bytes.
**Refs:** 06 §5, 09 §2.4, 07 §4.

### ADR-004 — No CRDT or OT; 15-second single-writer leases

**Status:** Accepted
**Context:** Two editors can reach one paragraph; the product forbids silent overwrite but not concurrent editing of different blocks.
**Options:** CRDT; OT; per-region leases; last-write-wins.
**Decision:** A 15s lease per `(page, block, field)` with a 5s heartbeat, 3s takeover grace, and no steal. Structural ops are serialized by page version. A rejected text write returns a conflict toast and keeps the local draft.
**Consequences:** Zero silent overwrite; one editor per region; no live cursors or selections; CRDT is v2, gated on conflict telemetry.
**Refs:** 09 §6, 07 §4.4, SC-3.

### ADR-005 — Layered ACL with most-specific-wins and capability expansion

**Status:** Accepted
**Context:** Four share levels, teamspace inheritance, private pages, admin override, and a page that must be able to downgrade inherited access.
**Options:** Flat ACL; pure RBAC; layered most-specific-wins; ReBAC.
**Decision:** Evaluate page → collection → teamspace → workspace → general access; the first layer naming the principal decides; `none` denies; capabilities expand at evaluation; grants cannot exceed the grantor's role; admin override is explicit and audited. Cache keyed by `(user, page, max(workspace_epoch, page_epoch))`.
**Consequences:** A page `comment` grant can reduce a teamspace `editor`; 546-cell matrix; epoch bumps within 5s; no explicit deny entries.
**Refs:** 08 §3, 02 access resolution, 06 §11.

### ADR-006 — Publishing uses a separate renderer; share links are read-only

**Status:** Accepted
**Context:** Published pages are anonymous and indexable; share links are capabilities; neither may leak workspace metadata.
**Options:** Reuse the app renderer with flags; a separate public renderer; static export.
**Decision:** `/pub/{slug}` uses a separate template set and an allowlisted view model with no chrome, comments, or member data. Share links cap at `view`/`comment`, cannot become sessions, and can be revoked or expired. Unpublish is immediate.
**Consequences:** Duplicate templates to maintain; a strong leak boundary; indexing is isolated; public traffic shares the process until a trigger fires.
**Refs:** 02 URL model, 08 §2, FR-083–086.

### ADR-007 — Offline: browser degrades, desktop queues

**Status:** Accepted
**Context:** An earlier FR-106 draft promised 24h queued writes; 07 forbids a service worker; 09 had mentioned IndexedDB. These cannot all hold.
**Options:** Service worker + IndexedDB; in-memory queue; desktop-only durable outbox.
**Decision:** Browser offline is read-only plus ≤100 ops in memory/`sessionStorage` for 5 minutes. The 24h durable queue belongs to the future desktop shell. No service worker in v1.
**Consequences:** A refresh may lose pending edits; no stale authenticated HTML; aligns with 07 §5 and supersedes 09 §8's IndexedDB line.
**Refs:** 07 §5, 09 §8, ADR-008.

### ADR-008 — Standalone Wails desktop and durable remote offline sync outbox (implemented via Migration `0016`)

**Status:** Accepted (standalone shell per ADR-025; durable remote sync outbox implemented in Migration `0016_collab_parity` while preserving ADR-007's browser no-Service-Worker rule)
**Context:** Standalone desktop execution via Wails v3 with zero listening ports is required in v1 (ADR-025), and federated desktop-to-hosted editing benefits from a durable local outbox when remote upstream connections are temporarily unreachable.
**Options:** Wails standalone + remote sync now; Wails standalone in v1 + remote sync outbox later; browser only.
**Decision:** Standalone zero-port Wails v3 desktop (`cmd/metis-desktop`) runs over the shared `internal/*` + `web/*` codebase (ADR-025), and Migration `0016_collab_parity` adds `remote_outbox` (`device_seq`, per-page FIFO claim, coalesced text ops, `202` proxy queueing on upstream failure/5xx, `409` conflict capture + retry/discard, and background replay ticker) per `07-api-and-sync.md` §5.2. Browser offline mode remains bounded to 5-minute `sessionStorage` retry without Service Workers or IndexedDB (ADR-007).
**Consequences:** Standalone desktop works offline with zero ports and queues unreachable remote `/ops` batches cleanly until reconnected without relaxing browser offline constraints.
**Refs:** 00 non-goals, 05 §2, 07 §5.2, ADR-007, ADR-025.

### ADR-009 — Search is SQLite FTS5, written in the content transaction

**Status:** Accepted
**Context:** 30ms p95 at 100k blocks (the benchmark corpus; 1M is the design target), permission-filtered, no external service.
**Options:** External search engine; Postgres FTS; SQLite FTS5; client-side search.
**Decision:** FTS5 with `unicode61 remove_diacritics 2` and prefix `2 3`; two ranked queries (titles, block text) merged and deduped per page; the index is written in the same transaction as content; titles + block plain text only.
**Consequences:** No stemming; comments and cells are not searchable; reindex job on corruption; Postgres `tsvector` at S1.
**Refs:** 05 §6.2, 06 §9, 10 §2.7.

### ADR-010 — Deployment shape: one binary, one database, one blob directory

**Status:** Accepted
**Context:** Self-hosted operators need a small, auditable surface and a restore they can perform.
**Options:** Kubernetes; multi-service; single binary; serverless.
**Decision:** One binary with `serve`, `migrate`, `backup`, `restore`, `doctor`, `user`; SQLite + blob dir under `data/`; TLS at a proxy; admin listener on loopback; `flock` prevents a second instance.
**Consequences:** Simple backup and upgrade; single failure domain; scale-out is a planned project, not a config flag.
**Refs:** 05 §2, 12 §2.

### ADR-011 — No public API in v1

**Status:** Accepted
**Context:** `/api/v1` exists for islands but there is no external contract to version yet.
**Options:** Public REST + webhooks; GraphQL; internal JSON only.
**Decision:** `/api/v1` is internal to the SSR islands. No tokens, webhooks, or public compatibility promise in v1; the desktop shell later reuses it under an explicit compatibility policy.
**Consequences:** No integrations; endpoints may change between minors with asset versioning; API tokens and webhooks are deferred.
**Refs:** 00 non-goals, 07 §2, 08 §2.

### ADR-012 — English-only launch, externalized and RTL-ready

**Status:** Accepted
**Context:** The product is English at launch but content is Unicode and a second locale is likely.
**Options:** Hard-code English; externalize now; full i18n framework.
**Decision:** Externalize all UI strings in one catalog; UTF-8 end to end; CSS logical properties; tolerate 30% string expansion; no locale switcher in v1.
**Consequences:** Translation is mechanical later; no pluralization engine until a second locale; slight template indirection.
**Refs:** 00 A5, NFR-014, 04 §3.

### ADR-013 — Local identity: email + password, server sessions, no SSO or guests

**Status:** Accepted
**Context:** Invites are email links; enterprise identity is out of scope; the browser is untrusted.
**Options:** Magic link; SSO-only; email + password; passwordless.
**Decision:** Email + password with argon2id and verification before invite acceptance; server-side sessions with 30d absolute / 7d idle; cookie `__Host-metis_session`; CSRF double-submit via `X-CSRF-Token`; guests exist in the model behind a flag that is off.
**Consequences:** Email deliverability is a dependency; no SSO; cookie and header names supersede the variants in 05 and 08.
**Refs:** 08 §2/§5, FR-089–095.

### ADR-014 — Collections are page-backed and embeddable; rows are pages

**Status:** Accepted
**Context:** A database must be a standalone page and an embedded block, with one set of permissions and one URL space.
**Options:** Embed only; page only; two objects; one page-backed collection.
**Decision:** One collection object hosted by a page (`kind=collection`); an embed block references it; rows are pages (`kind=row`) with their own URL and inherited ACL.
**Consequences:** Permissions, comments, and files are reused; the page table is hotter; deleting a host requires detach or an explicit cascade.
**Refs:** 02, 06 D3, FR-038/047.

### ADR-015 — Block depth is five levels (0–4)

**Status:** Accepted
**Context:** An earlier FR-021 draft asked for six indent levels; 06 and 09 cap depth at 0–4.
**Options:** Six; five; unlimited.
**Decision:** Five levels. FR-021 is fixed at five (0–4); a sixth level is rejected with a toast.
**Consequences:** Simpler CTEs and rendering; the P1 requirement is satisfied at five; supersession is recorded in §2.
**Refs:** 06 §5, 09 §2.3.

### ADR-016 — Version history is storage-only in v1

**Status:** Accepted
**Context:** Revisions are required for conflict recovery and undo, but no screen specifies a history browser.
**Options:** Full history UI; storage-only; no revisions.
**Decision:** Append-only `block_revision`, 90 days hot, newest per block kept; no browse/diff/restore UI; used by undo, conflicts, and audit.
**Consequences:** Storage cost; no user-facing restore; the UI is deferred until conflict telemetry justifies it.
**Refs:** 06 §8/§12, FR-028.

### ADR-017 — Files are content-addressed local blobs, delivered through an ACL check

**Status:** Accepted
**Context:** Uploads must be backup-paired, permission-checked, and safe to serve.
**Options:** DB blobs; local content-addressed; S3 only; base64.
**Decision:** sha256 paths, 25 MiB cap, MIME allowlist, image re-encode, no public blob URL, ACL-checked route, GC 30 days after the last reference.
**Consequences:** No CDN; backups pair DB + manifest; the operator owns disk capacity; S3 at S2.
**Refs:** 05 §6.3, 08 §5.4, FR-097–101.

### ADR-018 — Realtime is invalidation-only

**Status:** Accepted
**Context:** Clients need to know a page changed, not to receive a merge stream the server cannot audit.
**Options:** Text patches over WebSocket; invalidation-only; polling; SSE.
**Decision:** WebSocket with tickets, topics, `inv`/`resync` frames; presence is coarse `{user, block}`; leases travel over the socket; no text patches.
**Consequences:** Clients refetch changed blocks; simpler correctness; no live cursors or selections.
**Refs:** 07 §4, 09 §6.

### ADR-019 — Accessibility is a release gate with token remediation

**Status:** Accepted
**Context:** Several wireframe token pairs fail WCAG 2.2 AA, and compact density increases the risk.
**Options:** Ship the wireframe as-is; raise all type sizes; remediate tokens and gate releases.
**Decision:** WCAG 2.2 AA is a gate. Add `--accent-ink` and `--on-accent`; restrict `--ink-muted`; expand hit areas to 24px; use a rem scale; require a visible focus ring.
**Consequences:** Visual drift from the wireframe; audit cost; an inclusive product.
**Refs:** 04 §5/§9, 10 §5.

### ADR-020 — Backup: 15-minute snapshots, off-host before GA

**Status:** Accepted
**Context:** Single-node SQLite has no point-in-time recovery; same-disk backups are not disaster recovery.
**Options:** Same-disk snapshots; off-host snapshots; replication; managed DB.
**Decision:** `VACUUM INTO` every 15 minutes plus a blob manifest; 48 quarter-hour / 14 daily / 8 weekly / 12 monthly; `age` encryption; off-host versioned object store with 30-day object lock; quarterly restore drill. RPO 15 min / RTO 60 min (30 min goal).
**Consequences:** ≤15 min loss; whole-workspace restore only; off-host shipping is a GA gate.
**Refs:** NFR-007/008, 05 §5.2, 12 §7.

### ADR-021 — Audit log is append-only with a hash chain

**Status:** Accepted
**Context:** Privilege changes, exports, restores, and deletions need tamper-evident accountability.
**Options:** Plain table; hash chain; external SIEM only.
**Decision:** `audit_event` rejects updates/deletes via triggers, carries `prev_hash`/`hash`, ships a daily digest off-host, retains events 400 days, and pseudonymizes actor identifiers at 90 days.
**Consequences:** Tamper evidence; storage cost; a broken chain stops writes.
**Refs:** 08 §5.8, NFR-020.

### ADR-022 — Flat teamspaces, page nesting capped at 10

**Status:** Accepted
**Context:** Nested teamspaces and unbounded page depth complicate inheritance, breadcrumbs, and recursive queries.
**Options:** Nested teamspaces; flat; unlimited pages; capped depth.
**Decision:** Teamspaces are flat; the page tree is capped at 10; breadcrumbs collapse the middle beyond four segments; a private→teamspace move requires an access-change confirmation.
**Consequences:** Simpler ACL and sidebar; deep trees rely on search/jump; depth 11 returns 422.
**Refs:** 02 hierarchy, 01-Q6.

### ADR-023 — Canonical URLs and share-link isolation

**Status:** Accepted
**Context:** Renames must not break links; inbox and search state must be deep-linkable; public copies and share links must never be confused with authenticated sessions.
**Options:** Slug-canonical URLs; ID-canonical with cosmetic slug; opaque session-scoped links.
**Decision:** Canonical page URL is `/w/{workspace_slug}/p/{page_id}`; the slug is cosmetic and a legacy `/p/{slug}` 301s to canonical. Inbox state lives in `?item={id}&filter=all|unread|mentions`; search filters live in the query string. `/pub/{slug}` serves the public copy and `/s/{token}` serves a share link; neither creates or upgrades a session, both are excluded from search, and link roles cap at view/comment. The workspace resolves from the host or the `/w/{ws}` path segment, never a mutable query parameter.
**Consequences:** Bookmarks survive renames; one redirect layer for legacy slugs; share-link handling stays outside the session middleware; public routes carry `noindex` unless indexing is enabled.
**Refs:** 02 URL model, 07 H7/H12/H13/H23, ADR-006, FR-015/082–084.

### ADR-024 — Transactional email is a v1 dependency (server mode)

**Status:** Accepted
**Context:** Verification, password reset, and workspace invites all require delivery in multi-user sharing-server deployments; without them signup and sharing dead-end. Notification email is out of scope, and standalone local users must not need an SMTP server.
**Options:** No email (invite codes only); SMTP from day one; hosted email API.
**Decision:** An SMTP mailer ships in v1 for exactly three messages in `--mode=server`: address verification, password reset, and workspace invite. Development, tests, and `--mode=standalone` use a console/no-op mailer that requires no external relay. Production `--mode=server` refuses to start without SMTP configuration. Sends run through the durable `send_email` job with retries; templates are externalized. There are no notification, digest, or marketing emails.
**Consequences:** An SMTP relay is part of the production sharing-server contract (with an optional Mailpit profile in `compose.yaml` for local testing), while standalone mode remains zero-dependency; a failed send retries and alerts on job failures but never blocks a committed write.
**Refs:** 05 §6.3, 08 §5.1, 07 H16–H22, ADR-013, ADR-025.

### ADR-025 — Dual-target shared codebase: zero-port Wails v3 standalone desktop and self-hosted sharing server

**Status:** Accepted (supersedes ADR-008 for standalone desktop shell)
**Context:** Metis must be fully runnable standalone without connecting to any backend sharing server and **without binding any network port**, using Wails' standard in-process architecture — while using the **exact same Go codebase** so anyone can run a multi-user sharing server anywhere.
**Options:** Separate local vs. server codebases; loopback HTTP server for standalone; two thin entry points (`cmd/metis-desktop` Wails v3 + `cmd/metis` static server) over one shared `internal/*` + `web/*` codebase.
**Decision:** Build two thin entry points from one shared codebase:
1. `cmd/metis-desktop` (Wails v3.1.0): mounts `internal/server.Handler` (`http.Handler`) directly into Wails `AssetOptions.Handler` (`wails://`) and bridges `internal/realtime.Hub` onto Wails' native in-process event bus (`app.Event.Emit`) — **zero TCP ports opened**, zero external backend, zero SMTP relay. Auto-bootstraps a local Owner + workspace in the OS user data dir and injects the local Owner principal at the in-process transport boundary.
2. `cmd/metis` (`CGO_ENABLED=0` static sharing server & CLI): runs the exact same handlers, SQLite WAL + FTS5 store, 5-layer ACL, and SSR+islands UI anywhere via bare binary, `.deb`/`.rpm` package, or Docker Compose.
A standalone `data/` directory is directly compatible with server mode. `github.com/wailsapp/wails/v3` is imported exclusively under `cmd/metis-desktop` so `cmd/metis` stays pure Go (`CGO_ENABLED=0`).
**Consequences:** Zero code fork between standalone and server; zero open ports in standalone mode; clean static cross-compilation for server packages and Docker containers.
**Refs:** 00, 01 NFR-016, 05 D1/D5/§6.3, 07 §4.1, 08 A7, 12 §2.1.

### ADR-026 — Repository baseline, server packaging, and dual-forge CI/CD

**Status:** Accepted
**Context:** Development occurs on Forgejo (`git.packden.us/crueber/metis`, via `tea`) while public releases publish on GitHub (`github.com/crueber/metis`, via `gh`), and the repository must stay self-checking and reproducibly packaged for standalone and sharing-server deployments.
**Options:** Ad-hoc scripts per forge; standard `REPO-BASELINE.md` harness with `Makefile` single entry point and dual-forge parity checks.
**Decision:** Adopt the `REPO-BASELINE.md` standard from D0: MIT `LICENSE` (Copyright 2026 Christopher Rueber), standard `CODE_OF_CONDUCT.md`, `AGENTS.md`, `CONTRIBUTING.md`, `SECURITY.md`, `CHANGELOG.md`, `NOTICE`, `Makefile` as the sole entry point (`check`, `repo-check`, `dev`, `serve`, `release`, etc.), and `scripts/check-repo.sh` verifying baseline files, workflow parsing/parity, pinned action SHAs, doc links, and dependency licenses. Ship `Dockerfile`, `compose.yaml` (with optional `caddy` TLS and `mailpit` profiles), `deploy/nfpm.yaml` (`.deb`/`.rpm`), standalone + server `.tar.gz` bundles, and `SHA256SUMS` from both `.forgejo/workflows/` and `.github/workflows/`.
**Consequences:** Local `make check` matches CI identically across both forges; anyone can run a sharing server via `docker compose up` or native server packages; release artifacts are reproducible from tags.
**Refs:** 10 §3, 11 D0/D6, 12 §2.1.

### ADR-027 — Decouple internal sync sequence from user-facing sync status and grouped edit sessions

**Status:** Accepted
**Context:** Exposing the raw `page.version` commit sequence in the page header (`v14 · synced`) coupled autosave/realtime durability with user-perceived version numbers, causing short typing bursts to visibly jump several versions.
**Options:** Long client debounce (risks data loss and slow realtime); mutating `block_revision` in place (breaks append-only invariant); decouple internal sync sequence from calm sync status while coalescing in-flight text ops and grouping `block_revision` rows into logical edit sessions at read time.
**Decision:** Keep `page.version` strictly as the internal sync/ETag/concurrency sequence (retained on `data-page-version` for diagnostics and clients), render calm sync state (`Saved`, `Saving…`, `Offline`, `Conflict`, `Not saved`) in `#page-version-pill`, coalesce consecutive in-flight text/code ops per block in `editor.js` with a 1.5 s idle / 10 s ceiling flush and immediate `sessionStorage` backup, and collapse consecutive `block_revision` rows by the same actor within a 5-minute window into logical edit sessions (`page.GroupRevisionSessions` / `Service.ListRevisionSessions`).
**Consequences:** Zero data-loss regression, intact append-only `block_revision` invariant (ADR-016), drastically fewer per-keystroke ops/revisions, and a calm writing UI.
**Refs:** 05 §2.2, 06 §8, ADR-016.

### ADR-028 — Session-grouped page version history drawer with preview and non-destructive restore

**Status:** Accepted (supersedes ADR-016 UI deferral)
**Context:** Users need direct access to page revision history to inspect past edits and recover content without leaving the page editor.
**Options:** Separate full-screen history route; side-by-side diff app; lightweight History tab in `#right-drawer` reachable from the `...` Page actions menu, backed by session-grouped `block_revision` reconstruction and non-destructive forward restore.
**Decision:** Expose `GET /api/v1/pages/{pageID}/history` (`CapPageEdit`), `GET /api/v1/pages/{pageID}/history/{version}` (`CapPageEdit`), and `POST /api/v1/pages/{pageID}/history/{version}/restore` (`CapPageEdit` + CSRF) so view-only/comment-only users cannot read prior deleted/redacted revisions. Add `Version history` to the topbar `...` menu and a `History` tab to `#right-drawer` showing 5-minute same-actor edit sessions, inline read-only block previews, and non-destructive restore (appending new forward `block_revision` rows, updating FTS5, publishing WS invalidation, and recording an audit event).
**Consequences:** Full revision visibility and safe recovery for editors in both desktop and sharing server modes while keeping `block_revision` strictly append-only, preventing historical-draft disclosure to viewers, and respecting zero-framework JS budgets.
**Refs:** 06 §8, ADR-016, ADR-027.

### ADR-029 — Tiered per-package coverage ratchet thresholds (`make cover-check`)

**Status:** Accepted (amends 10 §2.1 flat 80% floor for integration-heavy packages)
**Context:** Document `10-quality.md` §2.1 originally specified a flat ≥80% statement-coverage floor for every package outside `internal/acl` (100%), `internal/block` (≥90%), and `internal/view` (≥85%). In practice, Go's per-package `-coverprofile` attributes SQLite persistence (`internal/store`), HTTP handler dispatch (`internal/server`), domain orchestration (`internal/page`, `internal/dbview`, `internal/realtime`, `internal/app`, `internal/notify`, `internal/jobs`, `internal/comment`, `internal/blob`, `internal/config`), and CLI/desktop entrypoints (`cmd/metis`, `cmd/metis-desktop`) with many defensive error-handling branches (transaction rollback, I/O errors, OS signals, Wails runtime bindings) whose statement counts sit naturally in the 55–78% range even with thorough behavioral, E2E, and negative-matrix testing. Leaving a mismatch between the plan document and `scripts/check-coverage.sh` obscures what CI actually enforces.
**Options:** Artificially mock SQLite/OS errors to chase 80% in `internal/store` and `cmd/*`; drop per-package gates altogether; keep strict high floors on pure security/rendering/core packages and codify a tiered per-package ratchet policy in both `10-quality.md` §2.1 and `scripts/check-coverage.sh` where floors may only move upward.
**Decision:** Retain strict high floors on security-critical and pure core packages (`internal/acl` 100%, `internal/block` ≥90%, `internal/view` ≥85%, `internal/mailer` ≥85%, and `internal/audit`, `internal/auth`, `internal/ids`, `internal/metrics`, `internal/search` ≥80%) and enforce explicit tiered ratchet floors in `scripts/check-coverage.sh` (`make cover-check`) for I/O-heavy, HTTP, orchestration, and CLI/desktop packages (`internal/blob` ≥78%, `internal/comment` ≥75%, `internal/jobs` ≥72%, `internal/server` ≥70%, `internal/notify` ≥68%, `internal/app` ≥67%, `internal/config` ≥67%, `internal/realtime` ≥65%, `internal/page` ≥63.5%, `internal/dbview` ≥63%, `cmd/metis` ≥65%, `cmd/metis-desktop` ≥64%, `internal/store` ≥54%). Floors are ratcheted upward as new tests land and must never be lowered without a superseding ADR.
**Consequences:** `docs/plan/10-quality.md` §2.1 and `scripts/check-coverage.sh` are 100% aligned, CI fails immediately on any coverage regression, and security-critical packages keep their original 80–100% gates.
**Refs:** 10 §2.1, 10 §2.3, `scripts/check-coverage.sh`.

### ADR-030 — Frontend Block Plugin Interface (Zero-Go-Per-Block Extensibility)

**Status:** Accepted
**Context:** Metis will add many rich interactive block types over time (`Whiteboard`, `Diagram`, `PDF`, and future extensions). Adding each block type by wiring Go structs, view-model fields, templates, and hardcoded JS switches across 15+ sites does not scale and prevents local/operator block plugins.
**Options:** Keep registering every block type in Go + templates + JS; require full Go plugins/WASM; build a one-time generic Go Plugin Host paired with a vanilla-JS `BlockPlugin` component contract so new blocks require zero Go code.
**Decision:**
1. **Core vs. Plugin split:** Keep the 10 v1 core blocks native in Go/JS; all new self-contained/interactive blocks register purely as frontend JS plugins (`manifest.json` + ES module + optional CSS) with zero per-block Go code.
2. **Both discovery tiers:** Support built-in zero-Go plugins auto-discovered from embedded `web/src/blocks/<type>/` (minified into `web/static/blocks/<type>/`) **and** operator/desktop-installed on-disk plugins in `$METIS_DATA_DIR/plugins/<id>/` served same-origin at `/plugins/<id>/*` under strict path/extension allow-lists and existing CSP (`script-src 'self'; style-src 'self'`).
3. **Generic Go props envelope & zero-JS fallback:** For non-core block types, Go validates JSON bounds (`<= 64 KiB` props, depth `<= 8`, UTF-8) and recognizes optional reserved keys (`_schema_version`, `_search_text`, `_markdown`, `_preview_file_id`, `_file_ids`) to feed FTS5 search, Markdown/ZIP export, blob ACL/GC, and a single generic `blocks/plugin.html` SSR template (rendering static `_preview_file_id` or `_markdown` on zero-JS `/pub/{slug}` and missing-plugin views).
4. **Large binary/scene payloads:** Retain the `64 KiB` props cap; large block payloads (e.g., complex `Whiteboard` scenes or `PDF` binaries) store content-addressed blobs via `ctx.files.upload()` + `_file_ids`.
5. **Trust model (v1) & deferred sandboxing:** v1 plugins run as `"trusted"` same-origin ES modules (built-in or host-operator installed only; never user-uploaded via web UI). `<iframe sandbox="allow-scripts">` + `postMessage` isolation for untrusted third-party plugins is deferred (tracked in §4 Deferred register and Weave `Frozen` card `01a236a1c636000000fa82274ea409`).
6. **Lazy loading & JS budgets:** Plugins lazy-load only when present on a page or inserted via `/`. Eager core-island JS stays tightly controlled while raising the gate as needed for the plugin host, with lazy block plugins budgeted independently so unused blocks cost zero runtime bytes.
7. **First-class paste & drop recognition:** Plugin manifests declare zero-load `paste` matchers (`priority`, `mime_types`, `file_extensions`, `code_fences`, `html_selectors`, `url_patterns`, `markdown_prefixes`) evaluated during mixed HTML/Markdown/file paste (e.g. from Slack, Word, Google Docs, or Markdown). Only matched plugins lazy-load to run `fromPaste(input, helpers)` against the inert, sanitized `DOMParser` tree, emitting mixed core + plugin blocks in exact order in one atomic batch and undo entry, with transparent fallback to core blocks on decline.
**Consequences:** New blocks (`Whiteboard`, `Diagram`, `PDF`, etc.) ship without modifying Go code or Go templates, while preserving FTS5 search, export, ACL/GC, undo/redo, first-class external paste (Slack/Word/Markdown/files), multi-section copy/paste, CSP, and zero-JS `/pub/{slug}` guarantees.
**Refs:** 05 §7, 08 §5, 09 §2, ADR-001, ADR-006.

### ADR-031 — Passage-first OIDC-only hosted authentication, shared workspace roles, and page edit protection

**Status:** Accepted
**Context:** Metis separates offline standalone desktop usage (zero configuration, local auto-bootstrapped owner) from hosted multi-user servers deployed in Docker on arbitrary domains or IPs. Rather than maintaining hybrid email/password auth alongside an external identity provider, hosted Metis must delegate identity exclusively to OIDC (primarily `github.com/crueber/passage`, with Authentik/Keycloak compatibility) and govern shared workspaces cleanly.
**Options:** Keep hybrid password + OIDC login; enforce OIDC-only in hosted `ModeServer` using standard discovery, PKCE `S256`, `/oauth/userinfo` claim fallback, and group-mapped instance tiers (`metis_admin`, `metis_user`, `metis_guest`).
**Decision:**
1. **OIDC-only hosted identity (`internal/oidc`):** Hosted `ModeServer` authenticates users exclusively via OIDC (no email/password login or registration), while standalone Wails desktop launches require zero OIDC setup for local workspaces. Group claims default to `groups` (configurable via `METIS_OIDC_GROUPS_CLAIM`) mapping onto three instance tiers (`metis_admin`, `metis_user`, `metis_guest`) with fail-closed rejection when none matches.
2. **Tier & workspace creation semantics:** `metis_admin` and `metis_user` receive a default `private` workspace and may create `shared` workspaces; `metis_guest` receives no private workspace, cannot create shared workspaces, and is view-only in shared workspaces.
3. **Shared workspace roles & protection:** Shared workspaces expose four roles (`owner`, `manager` stored as `admin`, `user` stored as `member`, `guest`). `owner` can never be booted or restricted from editing. `manager` can boot `manager`/`user`/`guest` (never `owner`) and edits protected pages by default unless the `owner` explicitly enables `protect_managers` on an `edit_protected` page. `user` has default read/write access on shared workspace pages except on `edit_protected` pages.
**Consequences:** Single-source-of-truth identity and RBAC with 100% unit-verified decision rules in `internal/acl`, backed by additive schema Migration `0005`.
**Refs:** 06 §3, 08 §2–§3, ADR-005, ADR-025.

### ADR-032 — Cross-host federation and built-in MCP via local stdio and hosted OAuth 2.1 Streamable HTTP

**Status:** Accepted
**Context:** Both local desktop and hosted web/desktop users need seamless switching across local workspaces, their primary hosted server, and shared workspaces on remote Metis instances, plus native AI-agent access via MCP (without allowing agents to manage workspaces or memberships).
**Options:** Direct unproxied cross-origin browser calls; separate MCP daemons with static API keys; unified `/r/{connID}/...` federation plus dual-transport built-in MCP (`metis mcp` stdio locally, OAuth 2.1 + Streamable HTTP `/mcp` on hosted servers).
**Decision:**
1. **Cross-host federation:** Users store authenticated remote server links in `remote_connection` (encrypted tokens) and access remote workspaces seamlessly alongside local/private/shared workspaces, subject to explicit SSRF rules (`METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0` by default in production).
2. **Hosted OAuth 2.1 + MCP:** Hosted Metis acts as an OAuth 2.1 Authorization Server (RFC 9728 protected-resource metadata, RFC 8414 server metadata, DCR, PKCE `S256` delegating login to OIDC) guarding Streamable HTTP `/mcp` (`github.com/modelcontextprotocol/go-sdk/mcp`).
3. **Local stdio MCP (`metis mcp`):** Local installs expose `metis mcp` over stdin/stdout (zero loopback HTTP listener), enforcing full ACLs across local workspaces and forwarding federated operations via the local user's authenticated remote OAuth tokens. MCP intentionally excludes workspace creation/deletion and member management.
**Consequences:** Agents reuse one shared ACL-enforced `internal/mcpserver` surface across local and hosted deployments without bypassing workspace/page/OIDC controls.
**Refs:** 05 §6–§7, 07 §4, ADR-011, ADR-031.

### ADR-033 — Removal of Teamspaces and Cross-Workspace Page Moves

**Status:** Accepted (amends ADR-005, ADR-022, and ADR-031)
**Context:** With unified workspace **Pages** trees, shared vs. private workspaces, per-page ACLs, and edit protection (ADR-031), maintaining a parallel intermediate `teamspace` hierarchy created confusing UI surfaces (such as the Move Page destination picker listing `"Teamspace: General"`), duplicate membership/role scopes, and unnecessary join/query complexity across store, ACL, search, CLI, and templates.
**Options:** Hide teamspace UI while leaving backend tables/columns intact; drop the `teamspace` domain concept end-to-end via forward-only migration and replace container moves with direct writable **Workspaces**.
**Decision:**
1. **Schema migration (`0006_drop_teamspaces`):** Leave immutable migrations `0001`–`0005` untouched and apply forward-only Migration `0006` to drop teamspace-scoped `membership` rows, rebuild `membership`, `page`, and `workspace_invite` without `teamspace_id`/`teamspace_role` while preserving all existing pages and `0005` columns (`edit_protected`, `protect_managers`), and drop the `teamspace` table. To preserve pre-0006 private-page isolation, Migration `0006` first remaps `page.owner_member_id` pointing to a teamspace-scoped membership to that user's workspace-level membership (`teamspace_id IS NULL`) when present, and otherwise inserts a `'full'` `page_acl` grant for that user and sets `restricted = 1, owner_member_id = NULL` rather than exposing the page; `internal/store/migrate.go` retains `legacyMigrationChecksums` for historical pre-privacy-fix v6 digests so already-migrated databases continue to pass checksum verification while unapplied pre-0006 databases execute the privacy-preserving remap.
2. **Unified Workspace + Page ACLs (`internal/acl`, `internal/server`):** Remove `ScopeTeamspace` and `RoleTeamspace*` from `internal/acl`, replacing teamspace inheritance with `IsWorkspacePage` (`owner_member_id IS NULL`) while enforcing fail-closed private-page isolation (`owner_member_id != caller` requires an explicit `page_acl` or `general_role` grant even inside `shared` workspaces). Remove `/w/{ws}/settings/teamspaces*` routes, templates, and CLI `--teamspace`/`--in` flags.
3. **Cross-Workspace Page Moves (`MovePageToWorkspace`, `PATCH /api/v1/pages/{pageID}`):** Update the Move Page modal (`#move-page-modal`) to list writable **Workspaces** alongside **Nest under page**. Moving a page across workspaces checks source share permission + F11 restricted-ancestor rules, target workspace membership (`404` if non-member, `403` if read-only `guest`), and atomically migrates the subtree (pages, blocks, collections/rows, comments, files, share links, and FTS5 entries) while clearing cross-workspace ACLs and links.
**Consequences:** One canonical workspace + page model from SQLite schema to UI/CLI/MCP, simpler ACL reasoning with 100% unit test coverage in `internal/acl`, and direct cross-workspace page portability.
**Refs:** 06 §3, 08 §3, ADR-005, ADR-022, ADR-031.

### ADR-034 — Pre-GA Dual-Mode Scale Architecture: Single-DB SQLite (Local/Small) and Horizontally Scalable Hosted Stack (PostgreSQL, Valkey 8, Private RustFS)

**Status:** Accepted (amends ADR-002, ADR-004, ADR-009, ADR-010, and ADR-018 for pre-GA hosted scale)
**Context:** Pre-GA hosted deployments must comfortably support large workspaces (thousands of pages, heavy file/image media) and 1,000+ collaborators—scaling horizontally to 10,000+—with a clean operations story, live same-page awareness, and watched-page edit notifiers, while guaranteeing zero functional or operational regression for offline-first standalone desktop (`cmd/metis-desktop`) and small single-node installs (`cmd/metis serve`).
**Options:**
- (a) Vertical single-node SQLite only (write-lock ceiling around 500–1,000 active users and local disk media);
- (b) Control-plane SQLite + per-workspace SQLite files alongside PostgreSQL (three storage topologies; breaks atomic cross-workspace page moves and SQL foreign keys, complicates N-file migrations/backups, and still serializes any single large shared workspace on SQLite's writer lock);
- (c) Two topologies sharing one relational model and Go interfaces: single `metis.db` SQLite WAL + local disk blobs + in-process `Hub` for local/desktop/small single-node installs, and PostgreSQL + Valkey 8 + private S3-compatible RustFS behind the reverse proxy for scaled hosted clusters.
**Decision:** Adopt **(c)** pre-GA across six pillars:
1. **Two topologies, one relational model (no per-workspace SQLite sharding):** Keep offline desktop (`cmd/metis-desktop`) and small single-node installs on one SQLite WAL `metis.db` (zero offline regression, atomic cross-workspace `MovePageToWorkspace`, full foreign-key enforcement, single-file `VACUUM INTO` backups). Scaled hosted clusters run against one logical PostgreSQL database with `workspace_id` as the leading key so native Postgres table partitioning can be enabled later with zero application changes.
2. **Single-source ANSI SQL & dual-driver CI parity (`internal/store`):** Keep ~90% of store queries shared ANSI SQL (`?` placeholders rewritten via a thin `rebind()` helper to `$1..$N`, shared `sqlBool`/`sqlTime` scanners, standard `ON CONFLICT (...) DO UPDATE / DO NOTHING`), isolating only genuine dialect differences (SQLite `FTS5` vs. Postgres `tsvector` + GIN, SQLite `UNION ALL json_object(...)` bundles vs. pipelined Postgres queries, backup/maintenance helpers, and unique-violation matching) behind internal dialect methods. Execute the full `internal/store` conformance suite against both SQLite and PostgreSQL (`METIS_TEST_PG_DSN`) in CI before merge.
3. **Private object storage behind the reverse proxy (`internal/blob` + RustFS/S3):** Implement an S3-compatible `blob.Backend` (targeting RustFS or any S3-compatible store) alongside `LocalFSBackend` for original uploads and derived `?size=thumb|preview` renditions. Object storage stays strictly private—never exposed directly to browsers: Metis authorizes `GET /f/{fileID}` (session or `?st=` share token) and offloads streaming through the reverse proxy (`X-Accel-Redirect` / internal proxy subrequest), preserving `img-src 'self' data:` CSP and immediate ACL revocation.
4. **Valkey 8 for cross-node realtime, live editor leases, & watched-page edit notifiers (`internal/realtime`):** Keep the in-process `Hub` for standalone/single-node mode and add a Valkey 8 broker for multi-node hosted deployments:
   - *Same-page awareness & live leases (`page:<pageID>`):* Nodes track local topic refcounts and subscribe (`SUBSCRIBE`/`SSUBSCRIBE`) in Valkey only while ≥1 local viewer is connected (`O(nodes with viewers)`), propagating bounded/coalesced presence (`MaxPresencePerTopic = 50`, `TotalUsers`, 500 ms coalesced frames), live page/comment invalidations, and short-TTL block edit leases (`SET ... NX EX 30` offloaded from Postgres).
   - *Watched-page edit notifiers (`user:<userID>`):* Connected clients subscribe to one personal notification channel; edits resolve explicit page watchers (`page_watch(page_id, user_id)` / opt-in favorites) and gate delivery via a per-`(page_id, user_id)` Valkey debounce TTL (30–60 s) so lightweight `page_edited` notifications fan out in `O(watchers)` without workspace-wide `O(N²)` storms.
   - *Distributed coordination:* Use Valkey for cluster rate limiting and background job coordination.
5. **App-layer scale foundation (Phase 0 complete):** Async batched `RecordPageVisit` tracker (`visit_tracker`), `blob.Backend` + `?size=thumb|preview` cached renditions, bounded/coalesced presence + workspace fan-out cap, lazy/windowed sidebar tree loading (`> 200` pages) + paginated `GET /api/v1/pages?parent_id=...` + narrower `computePageRenderETag`, and `zip.Store` / `media-manifest.json` exports + batched `block_revision` pruning.
6. **Minimal ops stack & phased pre-GA rollout:** One Go binary (`cmd/metis`) + 3-service scaled Compose profile (`compose.scale.yaml`: PostgreSQL, Valkey 8, private RustFS behind nginx/Caddy) + `metis migrate-data` (SQLite → Postgres and LocalFS → S3/RustFS). Rollout sequence: Phase 1 (S3/RustFS `blob.Backend` + proxy offload), Phase 2 (Postgres `pgx` runtime driver + dual-driver CI + `metis migrate-data`), Phase 3 (Valkey 8 `realtime.Broker` + distributed leases + `page_watch` edit notifiers + `compose.scale.yaml`), Phase 4 (10k-user load benchmarks & Postgres read-replica/partitioning readiness). Any third-party storage/broker drivers (`pgx/v5`, Valkey/S3 client) require Invariant #10 license and version-pinning approval before implementation lands.
**Consequences:** Scales hosted Metis cleanly to 1,000–10,000+ collaborators with a compact 3-service ops footprint, realtime same-page editing and watched-page notifiers, and private media behind the reverse proxy; keeps desktop and small single-node installs zero-dependency with zero regression; avoids maintaining three storage topologies; introduces dual-driver CI parity and vetted infrastructure drivers across Phases 1–3.
**Refs:** 05 §1–§6, 06 §9, 07 §4, 08 §5, 12 §3, 12 §10, ADR-002, ADR-004, ADR-009, ADR-010, ADR-018, ADR-025.

### ADR-035 — Signed Auto-Updater for Local Installs (`internal/updater`, `metis update`, Standalone Desktop)

**Status:** Accepted
**Context:** Users running local `cmd/metis` binaries and the standalone `cmd/metis-desktop` Wails application need a safe way to discover, verify, and install new Metis releases without manually downloading tarballs, while strictly preserving Invariant #7 (zero unconfigured/background downloads or server egress), Invariant #10 (zero new third-party dependencies), fail-closed cryptographic verification, and hosted `ModeServer` isolation.
**Options:**
- (a) Unbounded background auto-download/auto-install with third-party updater frameworks (violates zero-new-dependency policy and installs binaries without user consent);
- (b) Manual-only tarball replacement or manual-only UI checks with no in-app discovery;
- (c) Stdlib-only `internal/updater` package enforcing manual CLI checks (`metis update`), an opt-outable 24-hour desktop release-metadata check (never auto-downloading or auto-installing), pinned GitHub Releases (`crueber/metis`) HTTPS + SSRF validation, Ed25519 `metis-release-v2` signature verification over `SHA256SUMS`, per-artifact SHA-256 verification before staging, safe tar-slip/symlink-rejecting extraction, atomic `.bak`/`.old` swap across macOS `.app` bundles, Linux binaries, and Windows `.exe` executables, snoozable toast UI, and detached `PostShutdown` relaunch.
**Decision:** Adopt **(c)**:
1. **Explicit CLI checks + opt-outable daily desktop metadata check (never auto-download/install):** `cmd/metis update` runs strictly on explicit CLI invocation. In standalone `cmd/metis-desktop`, a lightweight daily release-check scheduler (24-hour cadence) queries only GitHub release metadata unless disabled in **Settings → Account** (`POST /api/v1/updates/preferences` `{ auto_check_disabled }`) or via `METIS_DISABLE_AUTO_UPDATE_CHECK=1`. `GET /api/v1/updates/status` makes zero outbound requests, and downloads/installations never run without an explicit user click.
2. **Snoozable toast UI & detached `PostShutdown` auto-restart:** When a newer release is available (`should_notify`), the desktop shell surfaces a non-focus-stealing `#update-toast` (from startup status and live `metis:update-available` Wails/DOM events) with **Update & Restart** (or **Details** when read-only/unsigned) and **Snooze** (`POST /api/v1/updates/snooze`, suppressing notifications for that version until the next daily check). On standalone desktop, `POST /_desktop/updates/restart` schedules a detached `PostShutdown` relaunch of the updated app/binary (retaining `/_desktop/updates/quit` as fallback).
3. **Disabled in hosted `ModeServer` web UI/HTTP:** Hosted multi-user sharing servers do not render `#updater-panel`, never run scheduled update checks, and return `403 updates_disabled` (`403 Forbidden`) on all `/api/v1/updates/*` endpoints.
4. **All release artifacts checksummed & signed (`SHA256SUMS` + `SHA256SUMS.sig`):** GitHub's `publish` release job merges all three desktop bundles (`metis-desktop-<tag>-<os>-<arch>.tar.gz`) into `dist/SHA256SUMS` alongside server archives, `.deb`/`.rpm` packages, and SBOM, and re-signs `dist/SHA256SUMS.sig` using the version-bound `metis-release-v2` Ed25519 envelope before publishing.
5. **Fail-closed verification & atomic platform swap:** Release builds embed `internal/updater.DefaultReleasePubKey` via `-ldflags` when `RELEASE_SIGNING_PUBKEY` is provided (overridable via `METIS_UPDATE_PUBKEY` or CLI `--pubkey`); if no public key is present or `SHA256SUMS.sig` / SHA-256 verification fails, `Apply` fails closed before touching the installed target. Staging happens in a `0700` directory on the target's filesystem, rejecting tar path traversal and symlinks, swapping atomically with `.bak` rollback (or `.old` rename + startup `CleanupStaleBackup` on Windows).
**Consequences:** Desktop users receive timely, non-intrusive, snoozable release notifications with one-click verified **Update & Restart**, CLI users retain explicit `metis update`, zero new dependencies are introduced, and hosted `ModeServer` deployments remain 100% network-disabled for updates.
**Refs:** [08-permissions-and-security.md](08-permissions-and-security.md) §5.5/§6, [DESKTOP-AND-FEDERATION.md](../DESKTOP-AND-FEDERATION.md), [OPERATIONS.md](../OPERATIONS.md), ADR-025.

## 2. Supersessions and conflict resolutions

| # | Conflict | Resolution | Reference |
|---|---|---|---|
| 1 | FR-021 six indent levels vs 06/09 depth 0–4 | Five levels; FR-021 fixed at five | ADR-015 |
| 2 | Earlier FR-106 24h browser queue vs 07 no service worker vs 09 IndexedDB | Browser 5 min `sessionStorage`; 24h desktop only | ADR-007 |
| 3 | NFR-006 `synchronous=FULL` vs 05 §5.1 `NORMAL` | `FULL` in v1; measure commit p95 | ADR-002 |
| 4 | Cookie `__Host-metis_sid` (05) vs `__Host-metis_session` (08) | `__Host-metis_session` | ADR-013 |
| 5 | CSRF `X-CSRF-Token` (05/07) vs `X-Metis-CSRF` (08) | `X-CSRF-Token` | ADR-013 |
| 6 | Search corpus 100k blocks (05 A2/NFR-004) vs 1M design target (00 A4/SC-10) | 1M design target; 100k is the benchmark corpus | ADR-002/009 |
| 7 | Concurrent editors 50 (00 A4/NFR-017) vs 250 (05/10) | 50 product target; 250 load-test headroom | 12 §10 |
| 8 | RTO 30 min goal (05 §5.2) vs 60 min commitment (NFR-008/SC-5) | 60 min commitment; 30 min goal | ADR-020 |
| 9 | SLO 99.9% (NFR-005) vs 99.5% (10 §7) | 99.5% for v1; 99.9% after HA | ADR-010 |
| 10 | Session 30d sliding (FR-091) vs 30d absolute/7d idle (08) | 30d absolute + 7d idle | ADR-013 |
| 11 | Search comments/cells (05-Q5) vs titles/blocks (02) | Titles + block text only | ADR-009 |
| 12 | Page URL `/p/{slug}` (02) vs `/w/{ws}/p/{pageID}` (07) | Opaque ID canonical; slug 301s; share links never sessions | ADR-023 |
| 13 | Audit 12 months (NFR-019) vs 400 days (08) | 400 days | ADR-021 |
| 14 | Collection types include relation/rollup/formula (06 DDL) vs 8 v1 types (FR-039) | v1 ships 8; others reserved, not exposed | ADR-014 |
| 15 | Teamspace hierarchy + roles (`02`, `06`, `07`, `08`, ADR-005/022) vs unified Workspaces + Pages | Teamspaces removed end-to-end in Migration `0006_drop_teamspaces`; Move Page targets writable Workspaces or parent pages | ADR-033 |
| 16 | Single-node SQLite + in-process Hub + disk blobs (ADR-002/004/009/010/018) vs pre-GA horizontal hosted scale | Single-DB SQLite + local FS retained for desktop/small installs; PostgreSQL + Valkey 8 + private RustFS behind reverse proxy for scaled hosted clusters (no per-workspace SQLite sharding) | ADR-034 |

Where a later document is silent, the earlier normative document wins. Where both are normative and disagree, this table is the tiebreak and the losing text is superseded for v1.

## 3. Open questions resolved

64 questions were found across docs 00–10. **54 are decided; 10 are deferred** with a trigger and owner role.

| ID | Question | Resolution | Status | Ref |
|---|---|---|---|---|
| 00-Q1 | Native desktop shell in v1? | Yes: zero-port Wails v3 standalone app (`cmd/metis-desktop`) ships in v1 over the shared codebase; desktop-to-remote-server durable offline sync outbox deferred to v2 | Decided | ADR-025 / ADR-008 |
| 00-Q2 | Guest accounts outside the workspace? | No; share links + public pages only; guest model flag off | Deferred | ADR-013 |
| 00-Q3 | Task Tracker: page, embed, or both? | Both; one page-backed collection object | Decided | ADR-014 |
| 00-Q4 | Version history UI in v1? | No; storage-only for recovery | Deferred | ADR-016 |
| 00-Q5 | Canonical deployment mode? | One workspace per host; multi-workspace supported, not optimized | Decided | ADR-010 |
| 00-Q6 | Data residency controls? | No; self-hosting is the control. Trigger: regulated region pinning | Deferred | ADR-010 |
| 01-Q1 | Version history UI? | Same as 00-Q4: storage-only | Deferred | ADR-016 |
| 01-Q2 | Comment attachments? | Text + mentions only. Trigger: top-5 external-review request | Deferred | 06 §3 |
| 01-Q3 | Email digest for mentions? | No; Inbox only. Email is invites/verify/reset | Deferred | ADR-013 |
| 01-Q4 | Share link editable? | No; view/comment only | Decided | ADR-006 |
| 01-Q5 | Share outside workspace without a guest? | Link or public page only; no external member | Decided | ADR-006 |
| 01-Q6 | Page nesting cap? | Hard cap 10; breadcrumbs collapse beyond 4 | Decided | ADR-022 |
| 02-Q1 | Is "Docs" a breadcrumb container? | No; section label. The teamspace is the container | Decided | ADR-022 |
| 02-Q2 | Teamspaces nest? | Flat | Decided | ADR-022 |
| 02-Q3 | Private→teamspace without review? | Confirmation dialog lists the access change; no approval workflow | Decided | ADR-022 |
| 02-Q4 | Row detail URL or panel? | `/p/{slug}` row URL; panel is an enhancement | Decided | ADR-014 |
| 02-Q5 | Archived pages in search? | No; excluded until restored | Decided | ADR-009 |
| 02-Q6 | Public route host? | Same workspace host in v1; separate origin on trigger | Decided | ADR-006 |
| 03-Q1 | Favorites duplicate a teamspace row? | Both; favorites is a shortcut list | Decided | 02 §Navigation |
| 03-Q2 | Filter/sort menus? | Cycle buttons at ≤3 options; popover above 3 | Decided | 03 §4 |
| 03-Q3 | Reply author and comment edit/delete? | Session user always; authors edit/delete own, admins any; tombstone | Decided | FR-058 |
| 03-Q4 | Inbox at ≤1024px? | Full-screen detail with back; preview hidden | Decided | 03 §7 |
| 03-Q5 | Backlinks permission-filtered? | Yes; count equals the filtered set | Decided | ADR-005 |
| 04-Q1 | 12.5px chrome at 200% zoom? | rem scale, 200% test; compact floor 12px | Decided | ADR-019 |
| 04-Q2 | `--ink-muted` as text? | Decoration only; microcopy uses `--ink-secondary` | Decided | ADR-019 |
| 04-Q3 | Adopt `--on-accent`? | Yes | Decided | ADR-019 |
| 04-Q4 | Tight density supported? | Behind a flag, default off; revisit with usage data | Deferred | ADR-019 |
| 04-Q5 | Canonical tab pattern? | Underline for text tabs; pill for the view switcher | Decided | ADR-019 |
| 05-Q1 | Second instance for availability? | No; single node, 99.5%, RTO 60 | Decided | ADR-010 |
| 05-Q2 | Publish in-process or separate origin? | Same process v1; separate origin if anonymous >10% or abuse | Decided | ADR-006 |
| 05-Q3 | 5k blocks/page hard limit? | Yes; render 500 + 200-block windows | Decided | ADR-003 |
| 05-Q4 | Self-host fonts? | Yes; subset woff2, no CDN | Decided | ADR-001 |
| 05-Q5 | Index comments/cells? | No; titles + block text only | Decided | ADR-009 |
| 05-Q6 | `acl_epoch` granularity? | Workspace + page; teamspace changes bump workspace | Decided | ADR-005 |
| 06-Q1 | Sidebar tree version? | Add `workspace.tree_version`; bump on page mutations | Decided | ADR-003 |
| 06-Q2 | Rows as pages or own table? | Pages | Decided | ADR-014 |
| 06-Q3 | `page_grant` history table? | No; `audit_event` suffices | Decided | ADR-021 |
| 06-Q4 | Rebalance at 48 or 32 bytes? | 48 bytes | Decided | ADR-003 |
| 06-Q5 | Revision before: snapshot or patch? | Full snapshot | Decided | ADR-016 |
| 06-Q6 | Per-property encryption? | No; disk + backup encryption. Trigger: field-level compliance | Deferred | 08 §7 |
| 07-Q1 | Commenters create threads? | Yes; `comment` includes thread creation and reply | Decided | ADR-005 |
| 07-Q2 | `snapshot?since` change log? | Full snapshot <200 KB; `since` delta from revisions | Decided | ADR-018 |
| 07-Q3 | WebSocket text patches? | No; invalidation-only | Decided | ADR-018 |
| 07-Q4 | Adaptive lease TTL? | No; fixed 15s / 5s heartbeat | Decided | ADR-004 |
| 07-Q5 | Tree topic granularity? | Workspace `tree_version` only; client refetches | Decided | ADR-003 |
| 07-Q6 | Browser queue via IndexedDB? | No; `sessionStorage` 5 min; desktop 24h | Decided | ADR-007 |
| 08-Q1 | `guest_access` at GA? | No; flag off. Trigger: external review demand | Deferred | ADR-013 |
| 08-Q2 | Teamspace editors may share? | No; page Full, teamspace admin, or workspace admin; page Edit cannot share | Decided | ADR-005 |
| 08-Q3 | SQLCipher required? | No; optional. Host + backup encryption is mandatory | Decided | 08 §7 |
| 08-Q4 | Same email member + guest across workspaces? | Allowed; identity is global, grant is per workspace | Decided | ADR-013 |
| 08-Q5 | Audit 400d vs deletion? | 400d events; actor pseudonymized at 90d | Decided | ADR-021 |
| 08-Q6 | Scanner fail-closed scope? | PDF/binary docs fail closed; images re-encoded; text allowed | Decided | ADR-017 |
| 09-Q1 | Depth six or five? | Five (0–4); FR-021 amended | Decided | ADR-015 |
| 09-Q2 | Callout child blocks? | Leaf with inline text only | Decided | 06 §6 |
| 09-Q3 | Marks live during typing? | Local DOM immediately; server reconciles | Decided | 09 §4.3 |
| 09-Q4 | Firefox fallback? | FF 136+ `plaintext-only`; no fallback; read-only below | Decided | ADR-001 |
| 09-Q5 | Table cell lease scope? | Whole table block is one lease in v1 | Decided | ADR-004 |
| 09-Q6 | Offline queue encryption? | `sessionStorage` only; cleared on logout | Decided | ADR-007 |
| 10-Q1 | Launch load target? | 50 rps / 50 editors at launch; 1,000 rps / 250 editors is load-test headroom | Decided | 12 §10 |
| 10-Q2 | Self-hosted RUM? | Lab-only gates; RUM opt-in later | Decided | 10 §4 |
| 10-Q3 | Contractual browsers? | Chrome/Edge 120, FF 136, Safari 17.4; older read-only | Decided | 10 §6 |
| 10-Q4 | 99.9% or 99.5% SLO? | 99.5% v1; 99.9% after HA | Decided | ADR-010 |
| 10-Q5 | Scanner scope? | Same as 08-Q6 | Decided | ADR-017 |
| 10-Q6 | E2E cadence? | Chromium nightly; three engines weekly + release | Decided | 10 §2.6 |

## 4. Deferred register

| Item | Why deferred | Trigger | Owner role |
|---|---|---|---|
| Desktop-to-server durable sync outbox | Standalone zero-port Wails v3 desktop ships in v1 (ADR-025); multi-device offline sync against a remote sharing server adds conflict/outbox complexity | Two stable releases and measured multi-device offline sync demand | Product lead |
| Guest accounts / `guest_access` | Review flow is link/public only at launch | External review in the top-3 requests for two quarters | Product lead + Security lead |
| Version-history UI | Storage and recovery exist; no screen specified | Conflict rate >0.5% of batches, or restore requests >5/month | Editor lead |
| Data residency controls | Self-hosting is the v1 control | A regulated customer requires region pinning | Ops lead |
| Comment attachments | Text + mentions cover review | Top-5 request in two consecutive quarters | Product lead |
| Email digests / notification email | Inbox owns triage; deliverability is a new surface | Weekly unread >50 per member or churn attributed to missed mentions | Product lead |
| Tight density by default | Compact is the designed default; tight is unproven | ≥10% of members enable it behind the flag | Design lead |
| Per-property encryption | Disk + backup encryption covers the threat model | Field-level compliance requirement | Security lead |
| Public API / tokens / webhooks | No stable external contract; would become permanent | Internal op format stable for two releases, plus a design partner | Platform lead |
| Sandboxed third-party block plugins (`iframe` + `postMessage`) | v1 plugins are built-in or host-operator installed (`"trusted"` same-origin ES modules, ADR-030); iframe bridge adds complexity before community plugins exist | Untrusted third-party / community block plugin distribution (Weave Frozen card `01a236a1c636000000fa82274ea409`) | Editor lead + Security lead |

## 5. Canonical values (frozen)

These are the only committed numbers for v1. A document that quotes a different value is wrong; a change here requires a new ADR and edits to every consumer.

| Value | Canonical | Consumers |
|---|---|---|
| Concurrent editors | **50** at launch; **250** load-test headroom | 00 A4, NFR-017, 05 A2, 10 §1 |
| Blocks per workspace | **1M** design target; **100k** search benchmark corpus | 00 SC-10, 05 §6.2, 10 §2.7/§2.8 |
| Read throughput | **50 rps** at launch; **1,000 rps** headroom | 05 A2, 10 §1/§2.7 |
| TTFB (server) | p95 **200 ms**, p99 **500 ms** | NFR-001, 10 §4 |
| Edit acknowledgement | p95 **400 ms** | NFR-003, 10 §4 |
| Keystroke to paint | p95 **50 ms** | NFR-002, 10 §4 |
| SSR render | p95 **50 ms** | 05 §7, 10 §4 |
| Search | p95 **30 ms** at **100k blocks**; index freshness ≤2 s | NFR-004, FR-076 |
| Reference host | **2 vCPU / 4 GB** | NFR-016, 10 §1 |
| Availability | **99.5%** monthly v1; 99.9% post-HA | NFR-005, 10 §7 |
| RTO | **60 min** commitment; **30 min** goal | NFR-008, SC-5 |
| RPO | **15 min** | NFR-008, SC-5 |
| Audit retention | **400 days**; actor pseudonymized at 90 days | NFR-019/020, ADR-021 |
| Backup retention | **48 quarter-hour + 14 daily + 8 weekly + 12 monthly** | ADR-020, 12 §7 |
| Upload cap | **25 MiB**/file; 10 GiB/workspace | FR-097, 05 §6.3, 08 §5.4 |
| Sessions | **30 days absolute + 7 days idle** | FR-091, ADR-013 |
| Restore drill | **Quarterly**, signed | NFR-008, 12 §7 |
