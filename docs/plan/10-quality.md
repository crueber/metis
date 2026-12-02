# 10 — Quality

**Status:** Draft v1 for implementation · **Owner:** Quality · **Depends on:** 08 permissions, 09 editor

This document defines how Metis is verified: the test layers, CI gates, performance budgets, accessibility conformance, browser support, observability, and release/rollback rules. Budgets are release gates, not aspirations.

## 1. Quality bar and assumptions

- **A1.** One production region, single-node Go binary, SQLite WAL, in-process WebSocket hub. Numbers assume the reference host: 2 vCPU / 4 GB RAM with local NVMe.
- **A2.** Product targets: 50 requests/s at launch, 50 concurrent editors per workspace, and 1,000,000 blocks per workspace. Load-test headroom is 250 concurrent editors and 1,000 rps per node. These are capacity gates, not the launch promise.
- **A3.** CI runs on Linux amd64; the release binary is `CGO_ENABLED=0`; SQLite is built with FTS5.
- **A4.** "Green" means every required gate passed on the exact commit being deployed; a later commit invalidates the result.
- **A5.** Test data is synthetic or anonymized. Production PII never enters CI, fixtures, traces, or screenshots.

## 2. Test pyramid

| # | Layer | Scope | Tooling | Cases / runtime | Required |
|---|---|---|---|---|---|
| 1 | Unit | Pure functions: block registry, order keys, span canonicalization, URL validation, ACL expansion, rate limiter | `go test`, table tests, 4 native fuzz targets | ~1,100 cases / ≤45 s | Every PR |
| 2 | Golden-file rendering | Every block type and state rendered to canonical HTML | `go test` + `testdata/*.golden.html`, HTML normalizer | 10 types × 4 states × 3 permission modes = 120 goldens / ≤60 s | Every PR |
| 3 | HTTP/route | Status, headers, cookies, CSRF, content types, redirects, caching, method handling | `httptest`, temp SQLite, migration fixture | ~280 tests / ≤90 s | Every PR |
| 4 | Permission matrix | Effective decision for every role × action × resource context | Generated table tests, property tests | 13 × 7 × 6 = 546 + 60 properties / ≤30 s | Every PR |
| 5 | Protocol/replay | WS tickets, lease lifecycle, invalidation order, idempotent transaction replay, migration replay | Deterministic clock, recorded frame fixtures | ~80 fixtures / ≤60 s | Every PR |
| 6 | E2E browser | Real journeys in a headless browser, including a11y scans and visual snapshots | Playwright (Chromium, Firefox, WebKit) | 45 journeys: Chromium nightly; all 3 engines weekly + release; 12 smoke on PR / ≤10 min | PR smoke; nightly; weekly |
| 7 | Load | Throughput, latency, soak, fanout, search, upload | k6 + hub benchmark | 7 scenarios / 30 min nightly; 4 h soak weekly | Nightly; pre-release |

Total PR wall-clock target: **≤25 minutes**; nightly **≤45 minutes**; weekly soak **≤5 hours**. The PR target covers stages 1–11 and assumes stage 2 fans out to parallel stage groups; stages 12–13 are the deploy path after merge, not PR gates. The earlier 14-minute target was not achievable with a 10-minute E2E smoke stage.

### 2.1 Unit tests

Table-driven tests live beside each package and are gated by `make cover-check` (`scripts/check-coverage.sh`) using the tiered per-package ratchet policy defined in **ADR-029**:

- **Strict critical/pure floors**: `internal/acl` **100%**, `internal/block` ≥90%, `internal/view` ≥85%, `internal/mailer` ≥85%, and `internal/audit`, `internal/auth`, `internal/ids`, `internal/metrics`, `internal/search` ≥80%.
- **Tiered I/O, HTTP, orchestration & entrypoint ratchet floors**: `internal/blob` ≥78%, `internal/comment` ≥75%, `internal/jobs` ≥72%, `internal/server` ≥70%, `internal/notify` ≥68%, `internal/app` ≥67%, `internal/config` ≥67%, `internal/realtime` ≥65%, `cmd/metis` ≥65%, `cmd/metis-desktop` ≥64%, `internal/page` ≥63.5%, `internal/dbview` ≥63%, `internal/store` ≥54%. Floors may be ratcheted upward as suites grow and must never be lowered without a superseding ADR.

Fuzz targets: `order_key` (monotonicity, uniqueness, 48-byte cap), `spans` (canonicalization idempotence, no panic on arbitrary UTF-8), `url` (scheme allowlist, credential rejection), and `acl` (no escalation from random grant sets). Fuzz runs 60 s per target nightly via `make fuzz`; a crash or invariant failure is a P1.

### 2.2 Golden-file block rendering

Each block type is rendered from a fixture covering empty, typical, maximum-size, and malformed input. Malformed input must produce a validation error, never partial HTML. Goldens are normalized for attribute order and insignificant whitespace, diffed byte-for-byte, and regenerated only with `-update` plus a reviewed diff. The suite also renders each block in `view`, `comment`, and `edit` modes to catch permission leakage in templates. A template change that alters output without a golden update fails CI.

### 2.3 HTTP and route tests

Every route is exercised for success, unauthenticated, wrong-role, stale CSRF, bad content type, oversized body, and rate-limited responses. Header assertions cover CSP, HSTS, `X-Content-Type-Options`, `Referrer-Policy`, `Permissions-Policy`, and `Cache-Control`. A registry test fails if a route is mounted without an explicit capability wrapper ([08](08-permissions-and-security.md) §4.1). Cookie tests assert `__Host-` attributes and rotation on login. Rate-limit tests assert login 10/min/IP and upload 20/min/session; upload quota tests cover 25 MiB/file and 10 GiB/workspace.

### 2.4 Permission matrix tests

The matrix is generated from the same role/capability table used by production code, so a role change cannot silently diverge from tests. Resource contexts: workspace baseline, teamspace, page grant (all four levels: Full, Edit, Comment, View), collection, share link, and guest. The guest row is generated only when `guest_access` is on and is excluded from the 546-cell v1 run; enabling the flag adds 42 cells. Each cell asserts allow/deny and the decision source (`direct`, `teamspace`, `workspace`, `link`, `admin_override`). Property tests assert three invariants: a grantor can never grant above their own role, a share link never exceeds its creator's current role, and `none` at a more specific layer always wins. Any change to `internal/acl` must keep 100% branch coverage and pass the full 546-cell v1 matrix.

### 2.5 Protocol and replay tests

Recorded fixtures capture WebSocket frames and HTTP transaction batches from a seeded reference run. Replay asserts: ticket single-use and 60 s expiry, origin rejection, lease grant/heartbeat/expiry/takeover, invalidation ordering after commit, duplicate idempotency keys returning the stored response, and reconnection resync from a page version. The clock is injectable; no test sleeps for real lease TTLs. Migration replay applies every migration to a production-shaped anonymized snapshot and asserts row counts, ACL epochs, and FTS index integrity.

### 2.6 End-to-end browser tests

Playwright drives the real binary with a seeded database and no external network. The 45 journeys cover: login/logout, open page, edit/save/reload, conflict, comment/reply/resolve, mention, share/invite/revoke, publish/unpublish, access request approve/decline, search, inbox, offline read-only degradation and the 5-minute transient retry, lease contention (two contexts), keyboard-only edit, and upload. PR runs 12 Chromium smoke journeys; Chromium runs all 45 nightly; Firefox and WebKit run all 45 weekly and on release. WebKit approximates Safari, so a manual Safari smoke is still required per release (§5). Visual snapshots cover the five core screens at 1440×900 and 390×844 with a 0.1% pixel tolerance.

### 2.7 Load tests

| Scenario | Load | Pass threshold |
|---|---|---|
| Read-heavy | 50 rps, 5 min | TTFB p95 ≤200 ms, 5xx <0.1% |
| Headroom | 1,000 rps reads + 250 editors, 5 min | TTFB p95 ≤200 ms, edit ack p95 ≤400 ms, 5xx <0.1% |
| Editor | 250 concurrent, 10 batches/min each | Edit ack p95 ≤400 ms, conflict <5% |
| WebSocket fanout | 1 workspace, 100 sockets, 10 events/s | Fanout p95 ≤150 ms, 0 drops |
| Search | 20 rps over 100k blocks | p95 ≤30 ms |
| Upload | 5 files/min, 25 MiB max | p95 ≤2 s to accepted, 0 allowlist violations |
| Soak | 50% peak, 4 h weekly | No RSS growth >10%, WAL bounded, 0 leaks |

### 2.8 Test data and fixture management

`testdata/seed.sql` is deterministic: fixed UUIDv7 sequence, fixed clock, 3 teamspaces, 20 users, 500 pages, 100k blocks, 200k FTS rows, and 10 files. Golden fixtures are small hand-written JSON; load fixtures are generated. A production-shaped anonymized snapshot is refreshed monthly for migration replay and query-plan tests; it is stored encrypted, access-controlled, and never used in screenshots or traces. Browser tests fix timezone to UTC and locale to `en-US`; font rendering is disabled in visual snapshots so a host font update cannot masquerade as a UI regression. Fixtures are versioned with the schema and fail loudly when a migration changes shape without updating them. The 1M-block design target is exercised by a generated nightly fixture, not the PR seed.

### 2.9 Test-to-requirement mapping (P0 stub)

| P0 group | Primary proof | Supporting |
|---|---|---|
| Workspace | Permission matrix (owner/admin/member) | HTTP route tests |
| Pages | HTTP/route tests (create, move, trash) | E2E open/save/reload |
| Blocks | Golden rendering (10 types) | Protocol/replay + E2E edit |
| Comments | E2E comment/reply/resolve | Authz matrix (`comment` cap) |
| Collections | Golden `database` block | E2E row edit + ACL-filtered view |
| Inbox | E2E access request approve/decline | HTTP route tests |
| Search | Load search at 100k blocks | HTTP tests for permission-filtered FTS |
| Sharing | Permission matrix (`share` = page Full/admin) | E2E invite/revoke + share-link expiry |
| Auth | HTTP/route + E2E login/logout | Protocol ticket tests |
| Files | HTTP upload validation | E2E upload + allowlist/size tests |
| Offline | E2E read-only degradation | E2E 5-minute transient retry |
| Publish | HTTP public render | E2E publish/unpublish |

This is a stub; the full 77-requirement matrix is maintained with the requirement set.

## 3. CI pipeline

All local and CI gates invoke standardized `Makefile` targets (`make fmt-check`, `make lint`, `make test`, `make test-slow`, `make bench`, `make build`, `make repo-check`, `make release`) per ADR-026. Development CI, nightly, and release candidates run on Forgejo (`.forgejo/workflows/`, reached via `tea`); public releases and multi-arch GHCR images run on the generated GitHub mirror (`.github/workflows/`, reached via `gh`), with `make repo-check` enforcing parity and workflow validity.

| Stage | Command / check | Timeout | Gate |
|---|---|---|---|
| 1 Preflight | `make fmt-check && make lint && make repo-check` (`gofmt`, `go vet`, `staticcheck`, license & workflow parity checks) | 3 min | No diff, no findings, baseline intact |
| 2 Build | `make build` (`CGO_ENABLED=0` static `cmd/metis` server + Wails v3 `cmd/metis-desktop`) + `make docker-build` | 3 min | Server binary, desktop binary & OCI image build cleanly |
| 3 Unit + race | `go test -race ./...`; coverage profile | 8 min | Coverage thresholds (§2.1) |
| 4 Golden | `go test ./internal/view -run Golden`; upload diffs | 3 min | Zero golden diffs |
| 5 Integration HTTP | Temp SQLite, migrations, route suite, in-process zero-port standalone handler + server mode smoke | 6 min | All pass; headers exact; zero ports opened in standalone |
| 6 Permission matrix | Generated 546-cell suite + properties | 3 min | 100% branch in `internal/acl`, zero mismatch |
| 7 Protocol/replay | WS, lease, idempotency, migration replay | 5 min | All fixtures pass |
| 8 E2E smoke | 12 Chromium journeys + Alfa WCAG 2.2 A/AA on 6 routes | 10 min | Zero WCAG 2.2 A/AA failures |
| 9 Security | `govulncheck`, `gosec`, `semgrep`, `gitleaks`, `trivy fs` | 6 min | Zero critical/high; no secrets |
| 10 Load smoke | `make bench` / k6 5 min at 50 rps + 50 editors | 8 min | Budgets in §4; no >10% regression |
| 11 Package | `make release` (standalone + server `.tar.gz`, `.deb`/`.rpm` via `nfpm`, `SHA256SUMS`, SBOM, OCI image) | 5 min | Checksums & signatures verify |
| 12 Staging | Deploy, migration dry-run, smoke, rollback rehearsal | 15 min | Smoke green; N−1 boots |
| 13 Canary | 10% traffic, 30 min, dashboards watched | 30 min | No rollback trigger (§8) |

Branch protection requires stages 1–11, one review, linear history, and no unresolved P1/P2 accessibility issue. Flaky tests are quarantined for at most 7 days with a named owner; a suite above 2% flake rate blocks release. Security scans run on a schedule as well as on PRs so new advisories surface without a code change.

## 4. Performance budgets

| Metric | Budget | Percentile | Measurement |
|---|---|---|---|
| Page TTFB (server) | ≤200 ms; p99 ≤500 ms | p95 | `metis_http_request_duration_seconds` at 50 rps |
| TTFB (end-to-end) | ≤500 ms | p95 | Synthetic probe every 5 min, 3 locations |
| SSR render | ≤50 ms | p95 | Span around template execution |
| SQLite query | ≤5 ms; p99 ≤20 ms; max 50 ms | p95 | Per-statement timing wrapper; slow-query log >50 ms |
| Keystroke to paint | ≤50 ms | p95 | Playwright `keydown` → `requestAnimationFrame` → paint mark, 200 samples |
| Edit acknowledgement | ≤400 ms | p95 | Server span from op receipt to `200`; client mark for round trip |
| WS fanout (100 sockets) | ≤150 ms; p99 ≤300 ms | p95 | Hub histogram from publish to last write |
| Search (FTS5) | ≤30 ms | p95 | `metis_fts_query_duration_seconds`; 100k-block fixture |
| Workspace scale | 1,000,000 blocks | — | Generated nightly fixture; query plans checked at 1M |
| LCP | ≤1.2 s | p75 | Lab (Playwright) + optional self-hosted RUM |
| INP | ≤200 ms | p75 | RUM; lab proxy uses long-task count |
| CLS | ≤0.1 | p75 | Lab + RUM |
| JS bundle | ≤60 KiB gzip eager core (raised from 56 KiB for unified multi-item lists); ≤24 KiB per lazy plugin | — | Build size check (core sum + per-plugin) |
| CSS bundle | ≤18 KiB gzip | — | Build size check |
| Initial HTML | ≤120 KiB gzip | — | Route snapshot at 1,000 blocks |
| Fonts | ≤120 KiB total, woff2, self-hosted | — | Build size check |
| RSS | ≤384 MiB at 250 editors | max | Process metric during load test on 2 vCPU / 4 GB |
| Error rate | <0.1% of requests | 5 min | `metis_http_requests_total{status=~"5.."}` |

A PR that regresses any p95 by more than 10% against the rolling 14-day baseline fails stage 10 and requires a written waiver from the platform owner. Budgets are measured on the 2 vCPU / 4 GB reference host, not developer laptops. The production dashboard uses the same metric names so a CI failure and a production alert are directly comparable.

## 5. Accessibility conformance

Target: **WCAG 2.2 Level AA** for all authenticated and public routes. Conformance is verified per release, not asserted once.

| Area | Requirement | Verification |
|---|---|---|
| Automated | Zero Alfa WCAG 2.2 A/AA failures on 12 routes × 3 states (6 routes in PR smoke) | Stage 8; nightly full; fails PR |
| Contrast | 4.5:1 text, 3:1 large text and UI boundaries | Token test computes ratios; manual spot check |
| Keyboard | Every action reachable without a pointer; visible focus | 10 keyboard-only scripts (§5.1) |
| Focus | 2 px visible ring, offset 2 px; not obscured by the 38 px top bar | Manual + `scroll-padding-top` test |
| Target size | 24×24 CSS px or 24 px spacing (SC 2.5.8) | Measure all interactive elements |
| Dragging | Block move has menu and `Alt+Arrow` alternatives (SC 2.5.7) | Keyboard script + code review |
| Zoom/reflow | 200% zoom, 320 CSS px width, no 2-D scroll | Playwright viewport matrix |
| Screen reader | Editor, comments, share dialog, inbox, slash menu announced correctly | NVDA + Firefox, VoiceOver + Safari, TalkBack + Chrome |
| Reduced motion | Transitions/drag animation disabled | `prefers-reduced-motion` snapshot |
| Forced colors | Focus, selection, and borders remain visible | Windows forced-colors emulation |
| Auth | Password paste allowed; no cognitive puzzle (SC 3.3.8) | Manual login script |
| Redundant entry | Invite/share forms do not re-ask known data (SC 3.3.7) | Manual review |

### 5.1 Keyboard-only paths

1. Log in, reach the workspace, open a page from the sidebar.
2. Move focus through title and blocks; enter/exit a region; save and confirm status.
3. Create a block via the slash menu; convert it; move it with `Alt+Arrow`.
4. Select across blocks with `Shift+Arrow`; copy; paste into another page.
5. Comment on a selection, reply, resolve, and reopen.
6. Open Share, invite a person, change general access, copy a link, close via Esc.
7. Approve and decline an access request in Inbox.
8. Search with `Mod+K`, navigate results, open a page.
9. Toggle the comments drawer and the Backlinks tab.
10. Complete an upload via the file picker and confirm the image's alt text.

### 5.2 Design-token findings

The wireframe tokens are the baseline, but three fail AA as used and must be corrected before launch:

- `--accent #C25934` on `--bg-canvas #FAF8F5` is ≈4.2:1; it fails 4.5:1 for normal text. Use `--accent-ink #A84A28` (≈5.4:1) for text and keep `--accent` for graphics/large text at ≥3:1.
- `--ink-muted #969086` is ≈3.0:1, used at 10–11 px for timestamps and labels. Use `--ink-secondary #6B665E` (≈5.4:1) for microcopy, or raise the size/weight.
- The 14 px checkbox and 22 px `btn-xs` targets are below 24×24. Expand the hit area with padding or spacing without changing the visual size.
- Accent text on `--accent-tint #F6E6DF` is ≈3.7:1; status pills must use `--accent-ink` or a darker tint.

### 5.3 Screen-reader checks

Per release: (a) the editor announces "Paragraph, textbox, multiline" and the save status without interrupting typing; (b) a lease change announces "Maya is editing" once, politely; (c) the slash menu announces the active option and count; (d) the share dialog traps focus and returns it on close; (e) the inbox access-request Approve/Decline buttons are reachable in reading order; (f) images without alt text are a validation error, not an unlabeled image. Any P1 (keyboard trap, missing name, unannounced destructive action) blocks release.

## 6. Browser and device support

| Platform | Minimum | Editing | Comment / read | Notes |
|---|---|---|---|---|
| Chrome (desktop) | Last 2 stable | Full | Full | Primary target; Playwright Chromium |
| Edge (desktop) | Last 2 stable | Full | Full | Chromium engine; same test path as Chrome |
| Firefox (desktop) | Last 2 stable | Full | Full | `plaintext-only` required; Playwright Firefox |
| Safari (macOS) | Last 2 stable | Full | Full | Manual smoke each release; WebKit CI approximates |
| iOS Safari | Last 2 stable | Limited (no drag) | Full | Virtual keyboard + selection tests |
| Android Chrome | Last 2 stable | Limited (no drag) | Full | TalkBack check |
| Older than last 2 stable | — | Read-only banner | Read-only | No polyfill for `plaintext-only` |

Versions are resolved at release time from each vendor's stable channel; no pinned minimum version is contractual. Supported widths: 360–2560 CSS px; tested at 360, 390, 768, 1024, 1280, 1440, 1920. DPR 1 and 2. UI is English and LTR in v1; content is Unicode with IME coverage for Japanese, Chinese, Korean, and Vietnamese. The compact and tight density tokens and both themes are included in visual snapshots.

## 7. Observability

**Logs.** Structured JSON via `slog`: `ts`, `level`, `msg`, `request_id`, `trace_id`, `workspace_id`, `actor_id`, `route`, `status`, `duration_ms`, `error_code`. Never log page text, comment text, email bodies, tokens, cookies, or CSRF values; IP is truncated to /24. Logs are retained 30 days; audit events are separate and retained 400 days ([08](08-permissions-and-security.md) §5.8).

**Metrics.** Prometheus:

| Metric | Type | Labels | Purpose |
|---|---|---|---|
| `metis_http_requests_total` | counter | route, method, status | RED, error rate |
| `metis_http_request_duration_seconds` | histogram | route, method | TTFB budget |
| `metis_sqlite_busy_total` | counter | — | Writer contention |
| `metis_edit_batches_total` | counter | result | Batch success/conflict |
| `metis_edit_ops_total` | counter | kind, result | Per-operation health |
| `metis_lease_active` / `metis_lease_acquire_total` | gauge/counter | result | Contention |
| `metis_ws_connections` / `metis_ws_frames_dropped_total` | gauge/counter | reason | Hub health |
| `metis_auth_login_total` | counter | result | Abuse detection |
| `metis_authz_denied_total` | counter | action, source | Policy anomalies |
| `metis_upload_rejected_total` | counter | reason | Allowlist/size/type rejects |
| `metis_fts_query_duration_seconds` | histogram | — | FTS budget |
| `metis_job_failures_total` | counter | kind | Background work |
| `metis_backup_last_success_timestamp_seconds` / `metis_wal_size_bytes` | gauge | — | Durability |

The names follow 05 §6.4; the lease, authz, upload, and WAL instruments are additions to its baseline set.

**Traces.** v1 writes structured trace events (`trace_id`, `span_id`, `parent_span_id`, `name`, `duration_ms`) into the same JSON log stream for HTTP → authz → ops → SQLite → render and WS handshake → ticket → lease → fanout. OTel export is deferred per 05 §6.4; when enabled, 10% head sampling and 100% of errors apply, with no PII attributes. `trace_id` is returned in error responses for support.

**Dashboards.** (1) Service overview: RED, SLO burn, deploy markers. (2) Editor: transactions, conflicts, lease contention, save latency. (3) Security: login failures, lockouts, authz denies, share-link access, upload rejects. (4) Database: query latency, WAL size, checkpoint duration, backup age, restore drill. (5) Hub: connections, fanout latency, dropped frames, reconnects.

**Alerts.**

| Alert | Threshold | Severity | Runbook |
|---|---|---|---|
| Availability burn | 10% budget in 1 h | P1 | Failover/rollback |
| 5xx rate | >1% for 5 min | P1 | Check deploy, DB, disk |
| Save failure | >0.5% for 5 min | P1 | Editor runbook |
| Authz bypass signal | Any `admin_override` outside change window, or deny anomaly | P1 | Security incident |
| Audit write failure | Any for 1 min | P1 | Stop writes if chain broken |
| Backup age | >20 min | P1 | Backup runbook |
| TTFB p95 | >250 ms for 10 min | P2 | DB/CPU/GC |
| Login failures | >20/min for 5 min | P2 | Rate-limit/block source |
| WAL size | >1 GiB for 10 min | P2 | Checkpoint/readers |
| Disk usage | >80% | P2 | Expand/cleanup |
| Certificate expiry | <14 days | P2 | Renew |
| Lease acquire failure | >1% for 15 min | P2 | Hub latency |

SLO: **99.5% monthly availability** (≈3 h 39 m error budget) and **95% of requests under 200 ms TTFB**. SLO breaches freeze feature releases until the budget recovers. The 99.9% target is post-HA, not v1.

## 8. Release checklist and rollback

### 8.1 Checklist

- [ ] All required CI stages green on the exact commit; signed artifact and SBOM present.
- [ ] Migration reviewed, forward-only, tested on an anonymized production-sized snapshot; latest backup verified within 15 min.
- [ ] N−1 binary can run against the migrated schema (expand/contract) for rollback.
- [ ] Feature flags default off for sharing changes, guest access, and any editor behavior change.
- [ ] Changelog, runbook, and on-call handoff updated; dashboards show the new version marker.
- [ ] Manual Safari smoke and the 10 keyboard-only paths completed; no P1/P2 a11y issue.
- [ ] Load test at headroom (250 editors, 1,000 rps) within budget; security review done for authz/ACL changes.
- [ ] Canary at 10% for 30 min with error rate, TTFB, save failure, and authz denies watched.
- [ ] Rollback rehearsed in staging: traffic shift to N−1, flags off, no schema downgrade.
- [ ] Post-deploy: 24 h watch, error budget check, and an incident-free note in the release log.

### 8.2 Rollback criteria

| Trigger | Action |
|---|---|
| 5xx >2% for 5 min, or 2× baseline | Roll back traffic to N−1 |
| Save failure >1% for 5 min | Roll back; preserve idempotency records |
| TTFB p95 >500 ms for 10 min | Roll back; investigate DB/GC |
| Confirmed authz bypass or privilege escalation | Immediate rollback + security incident |
| Audit chain write failure | Stop writes, fail closed, restore chain |
| Migration error or data corruption | Stop, restore latest verified backup, incident |
| Canary burns 10% of monthly budget in 30 min | Halt rollout; roll back if it continues |
| P1 accessibility regression (keyboard trap, unlabeled destructive action) | Roll back or hotfix before further traffic |

Rollback shifts traffic to the retained N−1 binary and disables new-feature flags; the schema is not downgraded. The rollback objective is RTO 60 minutes (30-minute goal). If corruption is confirmed, the incident commander authorizes restore from the latest verified backup, accepts the documented RPO (≤15 min), and records the decision in the audit log.

## Open questions

All v1 questions are resolved in [13-decisions.md](13-decisions.md) §3; the answers are recorded here for traceability.

1. Launch load is 50 rps and 50 concurrent editors; 250 editors and 1,000 rps are load-test headroom, not the product target (10-Q1).
2. Quality gates are lab-only in v1; self-hosted RUM is opt-in later (10-Q2).
3. Browsers are the last 2 stable of Chrome, Firefox, Safari, and Edge; older versions are read-only (10-Q3).
4. SLO is 99.5% until replication/HA exists; 99.9% is post-HA (10-Q4).
5. There is no malware scanner in v1; allowlist, sniffing, re-encode, and attachment disposition are the controls (10-Q5, ADR-017).
6. E2E runs Chromium nightly; all three engines run weekly and on release (10-Q6).
