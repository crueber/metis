# Metis — Quality, Testing & Operations Audit

**Scope:** test pyramid vs `docs/plan/10-quality.md`, delivery gates vs `11-delivery.md`, deploy/backup/runbooks vs `12-operations.md`, CI/repo hygiene, performance budgets, docs drift. Audit only; no code or plan changes.
**Commit:** `a466f602bb4f5494c67a558e70caac4845f7f197` + 60 modified files (dirty); untracked `web/src/` (12 files) and `scripts/minify_js.go`.
**Commands run:** `make check` (pass, `repo-check: ok`); `go test ./internal/... -cover[profile]`; `go test ./internal/view -run TestBlockRenderGolden120 -v` (120/120); `go test ./internal/acl -run 'TestPermissionMatrix|Test60ACL' -v`; `go test ./internal/search -bench . -benchtime=100x`; `npx playwright test --list` (2 tests); `go mod tidy -diff`; `docker compose config`; asset regeneration in a temp copy; `staticcheck`/scanner availability probe. E2E was not re-run (writes screenshots outside the repo).

## Verdict

The Go core is substantially better tested than a typical v1: real golden rendering, a 546-cell ACL matrix plus a 500-request HTTP authz matrix, 200 forced lease overlaps, idempotency/replay, ticket/lease/fanout tests, and desktop in-process tests. But the repository is **not release-ready against its own plan**. The E2E layer is two monolithic local-only Chromium tests, CI runs only format/vet/tests/server-build, coverage thresholds are unmet in 11 internal packages (and both `cmd` binaries), there is no load/soak or security-scanner gate, backups never prune or leave the host, older snapshots cannot be restored, Linux packages cannot start, and the release workflows publish artifacts that never ran `make check`. `README.md`'s "v1 implementation complete" claim is not supported by the plan's gates.

## Test inventory

| Category (plan §2) | Files / location | Count | Assessment |
|---|---|---|---|
| Unit (all packages) | 45 `*_test.go`, 14,446 LOC | 127 `Test*` funcs (122 internal + 5 cmd), table-driven | Broad but coverage is uneven (see below); 118 internal functions at 0% in the package profile |
| Golden block rendering | `internal/view/golden_test.go`, `testdata/` | 120 cases (90 golden files + 30 malformed negatives) | **Strong.** All 10 types × empty/typical/max/malformed × view/comment/edit; malformed must emit no HTML. `golden_test.go:209-283` |
| HTTP / route | `internal/server/*_test.go` (7 files, 4,339 LOC) | 19 funcs, ~600 requests (incl. 500-case matrix), 90 routes | Strong authz/negative cases, but 7 registered handlers are at 0% and no per-route 401/403/CSRF/415/413/429 table exists |
| Permission matrix | `internal/acl/matrix_test.go`, `internal/server/share_matrix_test.go` | 546 + 42 guest cells, 60 property cases, 500 real HTTP cases | **Strong.** v1 matrix asserts allow/deny + source; 500-case suite is real HTTP authz, not synthetic |
| Protocol / replay | `internal/realtime/realtime_test.go`, `internal/page/page_test.go` | 5 + 11 funcs incl. `TestLeaseOverlap200` | Tickets, origin, TTL, single-use, leases, idempotent replay, snapshot/resync, backpressure. No recorded frame fixtures, no migration replay |
| E2E browser | `e2e/tests/*.spec.js` (2 files) | **2 tests**, 16 `test.step` journeys, 14 axe calls, 10 screenshots | Journeys are real and assertions are mostly meaningful, but monolithic (one failure aborts J1–J10), Chromium-only, no visual assertions, and not run in CI |
| Load | `internal/search/bench_test.go`, `realtime_test.go` | 1 benchmark + 2 latency assertions | Search p95 4.37 ms on this M4 Max; no k6, no throughput/soak/upload/headroom scenarios |
| Fuzz | 4 targets (`acl`, `order_key`, `spans`, `url`) | 4 | Targets exist but are never executed by any CI/nightly workflow |

**Coverage thresholds (§2.1: block ≥90, ACL 100% branch, view ≥85, all else ≥80):** block 90.7, view 86.5, ACL 100.0 **statements**, auth 85.6, audit 84.1, search 83.8, notify 83.6, blob 80.5, ids 87.5 pass. **Fail:** store 60.3, mailer 48.8, app 66.4, config 67.4, page 67.3, server 67.6, jobs 69.9, dbview 71.5, comment 75.2, realtime 79.2, metrics 79.9, `cmd/metis` 62.0, `cmd/metis-desktop` 64.3. No coverage gate exists in `make check` or CI.

**E2E quality:** journeys exercise signup/verify/login, real editing, tables, uploads, embedded DB, publish isolation, inbox, settings and axe — good depth. Weaknesses: 2 tests vs 45 journeys; `retries: 0`, `workers: 1`; screenshot-only visual checks (`captureScreenshot`, no `toHaveScreenshot`); five `waitForTimeout(100)` sleeps (mostly log polling); no conflict/lease-contention, offline/5-minute-retry, presence, share-link expiry, or desktop journeys.

## Findings

| ID | Sev | Title | Evidence (file:line) | Impact | Fix sketch |
|---|---|---|---|---|---|
| QA-01 | S2 | E2E layer is two monolithic tests and never runs in CI | `e2e/tests/usability.spec.js:10`, `deep_ux.spec.js:118`; `.forgejo/workflows/ci.yml:33-46` | Any UI regression in J1–J10 or deep-UX can merge; no PR smoke evidence | Split into 12 named smoke journeys; build binary in `globalSetup`; add Playwright job to CI/nightly |
| QA-02 | S2 | E2E is non-portable and tests a prebuilt/stale binary; Chromium only | `e2e/tests/helpers.mjs:12-15,31-40`; `playwright.config.js:1-19` (no projects, no webServer) | Fails on CI/other machines (hardcoded `/Users/crueber/...`); can pass against stale `dist/metis`; no Firefox/WebKit | Use repo/temp artifact dirs; build under test; add browser projects and visual snapshots |
| QA-03 | S2 | Coverage thresholds are unenforced; 11 internal packages (plus both `cmd` binaries) miss ≥80% | `Makefile:43-45,89`; coverage output above; plan `10-quality.md:31` | Store/auth-repo/jobs/page/server paths are under-tested; regressions pass `make check` | Add `-coverprofile` + per-package threshold script to `check`; raise tests for listed packages |
| QA-04 | S3 | "100% branch" ACL claim is not measurable as written | `AGENTS.md:37`; `docs/plan/10-quality.md:31,43`; `go test ./internal/acl -cover` = 100.0% statements | Security claim overstates evidence; branch regressions can hide behind statement coverage | Re-word to statement coverage or add a branch/mutation tool; keep 546+500 matrices |
| QA-05 | S2 | Fuzz targets are never executed | `internal/acl/fuzz_test.go`, `internal/block/*_test.go`; no `-fuzz` in `.forgejo`/`.github`/Makefile | Parser/ACL panic fixes are not continuously verified (plan requires 60 s/target nightly) | Nightly matrix: 4 × `go test -fuzz=... -fuzztime=60s`; persist corpus/crashers |
| QA-06 | S2 | Seven registered handlers never execute in route tests | Coverage: `handlers_d1_settings.go:25,33,565`; `handlers_d3_collections.go:626,1154`; `handlers_d5_inbox_files.go:252`; `handlers_d5_share.go:772`; routes `routes.go:173-222` | Mutating/collection/invite/notification routes lack Go-level negative/authz coverage | Table-driven test over the 90-route registry: success, 401/403, stale CSRF, bad content type, oversized, 429 |
| QA-07 | S2 | No load/soak suite; most budgets are unenforced | `Makefile:52` runs only Go benchmarks; 1 benchmark exists; plan `10-quality.md:25,110-140` has 7 scenarios | Cannot certify 250 editors/1,000 rps, TTFB/edit-ack/keystroke, RSS, 4 h soak, 1M blocks | Add k6 scenarios + reference-runner perf job; keep `TestSearch100kBudget` as a smoke only |
| QA-08 | S3 | Search budget is a wall-clock unit assertion on arbitrary hardware | `internal/search/bench_test.go:147,153-183` (hard fail >30 ms; skips under `-race`) | Flaky on slower CI; 100k only, no 1M nightly fixture | Move threshold to benchmark job on reference host; nightly generated 1M fixture |
| QA-09 | S2 | No migration replay or N−1 compatibility evidence | `internal/store/migrations/` contains only `0001_init.{sqlite,pg}.sql`; no replay test | GA upgrade/rollback and checksum/expand-contract claims are unproven | Seed production-shaped snapshot; apply all migrations; boot N−1 in CI |
| QA-10 | S3 | README declares v1 complete; changelog/version discipline absent | `README.md:8`; `CHANGELOG.md:7-11` (only `[Unreleased]`); `git tag` = empty | Users/maintainers get a false release signal; no reproducible versioned artifact | Gate the claim on §9 criteria; add version/date sections and tags at release |
| OPS-01 | S1 | Backups never prune and never ship off-host/encrypted | `internal/jobs/jobs.go:367,379` looks for `metis-backup-` but `backup.go:38` writes `metis-<ts>.db`; `METIS_BACKUP_TARGET` parsed only (`config.go:45,250`) | 96 × DB-size snapshots/day fill the disk; no disaster recovery; GA backup gate fails | Fix prune glob; implement 48/14/8/12 retention; age-encrypt + restic/S3 ship; record backup age |
| OPS-02 | S1 | Job backups overwrite one `manifest.json`, so only the newest snapshot restores | `internal/store/backup.go:68` writes a single manifest; `backup.go:82-90` verifies any DB against it | Older quarter-hour/daily snapshots fail checksum on restore — no recovery choice if newest is corrupt | Write per-snapshot manifest (`manifest-<db>.json`) and match by DB name/hash |
| OPS-03 | S2 | Debian/RPM service cannot start: no user, group, or data directory | `deploy/nfpm.yaml` has no `scripts:`; `deploy/systemd/metis.service:9-12,24` requires `metis` and `/srv/metis/data` | Installed package restart-loops; `ProtectSystem=strict` + missing dirs blocks startup | nfpm pre/post-install: create user/group, `/srv/metis/data` mode 0700; add `StateDirectory=` |
| OPS-04 | S2 | Release publishes without tests; no SBOM/signatures; packages/desktop incomplete | `.github/workflows/release.yml:28-41` (no `make check`); `scripts/release.sh:61-81`, nfpm optional at `:73`; `10-quality.md:104` | Tagged release can ship untested code; GitHub runner lacks nfpm → no `.deb`/`.rpm`; desktop only host OS; checksums unsigned | Run full gate on tag, install nfpm, matrix desktop builds, add syft SBOM + cosign signatures |
| OPS-05 | S2 | CI omits race, coverage, E2E, desktop/docker build, and all security scanners; staticcheck silently skipped | `.forgejo/workflows/ci.yml:33-46`; `.github/workflows/ci.yml:33-46`; `Makefile:36-41`; nightly only race+bench | Plan stages 3, 8, 9 and desktop/docker parts of stage 2 are unenforced | Add jobs for race, coverage gate, Playwright, desktop/docker build, `govulncheck`/`gosec`/`gitleaks`/`trivy`; install staticcheck |
| OPS-06 | S2 | Production Compose defaults to the console mailer, logging verification/reset/invite tokens | `compose.yaml:20`; `.env.example:42`; `internal/mailer/mailer.go:139-143` logs body; config permits console when `Dev=0` (`config.go:319-345`) | Anyone with log access can complete reset/invite flows; violates "never log tokens" | Default Compose to SMTP; reject console mailer when `METIS_DEV=0` unless explicitly opted in |
| OPS-07 | S2 | Compose exposes no metrics/backup path; image healthcheck is liveness-only | `compose.yaml:17` binds admin to loopback inside the container with no port; no backup/shipper service; `Dockerfile:40-41` uses `/healthz` | Prometheus cannot scrape; no off-host backup; unhealthy DB may still report healthy | Put admin on an internal network or scrape sidecar; add backup/shipper; use `/readyz` |
| OPS-08 | S2 | No restore-drill record; ops docs claim retention/off-host behavior the code lacks | `docs/OPERATIONS.md:24`; no `docs/runbooks/`; `docs/plan/11-delivery.md:334,363-373` | RPO ≤15 m / RTO ≤60 m and "30 days restore points verify" are unproven; docs mislead operators | Execute and sign a drill; store timestamps/checksums/count comparison; align docs to code |
| OPS-09 | S2 | Asset pipeline source and minifier are untracked; drift is undetectable | `git status`: `?? web/src/`, `?? scripts/minify_js.go`; `Makefile:57-59`; `check` at `:89` omits `assets` | A commit can ship `web/static` without regenerable sources; stale JS passes CI (current temp regeneration *does* match) | Commit `web/src` + minifier; add `assets-check` that regenerates and diffs in `check`/CI |
| OPS-10 | S3 | Observability and hygiene drift | No `trace_id` in `internal/`; request log has no trace id (`middleware.go:326-334`); metric labels omit method (`:304-312`); no audit digest; `go mod tidy -diff` wants `coder/websocket` direct; plan says `make dev-desktop`, Makefile only has `dev` (`12-operations.md:55`) | Harder incident correlation; minor build/doc drift | Add trace/span fields and labels; tidy go.mod; fix docs or add alias target |

## Release readiness (gate-by-gate from `11-delivery.md` / `10-quality.md` §3)

| Gate | Status | Evidence |
|---|---|---|
| 1 Preflight (`fmt`, `lint`, `repo-check`) | **Partial** | Local `make check` passes; CI never installs staticcheck; only repo-check's regex secret scan runs (no dedicated scanners) |
| 2 Build (server + desktop + OCI) | **Fail** | CI builds server only; no desktop or docker build |
| 3 Unit + race + coverage | **Fail** | Race nightly only; thresholds unmet in 11 packages; no coverage gate |
| 4 Golden | **Pass** | 120/120 cases; 90 byte-exact fixtures + 30 malformed negatives |
| 5 Integration HTTP + zero-port | **Partial** | Suite and desktop in-process tests pass; 7 handlers at 0%; no exhaustive per-route negatives |
| 6 Permission matrix | **Pass (claim caveat)** | 546+42 cells, 60 properties, 500 real HTTP cases; ACL 100% statements, branch unmeasured |
| 7 Protocol/replay | **Partial** | Tickets/leases/idempotency/200 overlaps/reconnect pass; no recorded fixtures or migration replay |
| 8 E2E smoke (12 journeys, axe) | **Fail** | 2 tests, not in CI, Chromium only, hardcoded screenshot path |
| 9 Security scans | **Fail** | No `govulncheck`, `gosec`, `semgrep`, `gitleaks`, or `trivy` in CI |
| 10 Load smoke | **Fail** | No k6/throughput/soak; single search benchmark and two latency unit tests |
| 11 Package (`.deb`/`.rpm`, SBOM, signed) | **Fail** | nfpm optional/absent in CI; no SBOM/signature; desktop host-only; no tagged release |
| GA backup/restore (RPO ≤15 m, RTO ≤60 m, off-host) | **Fail** | No shipping/encryption; retention broken; no drill record |
| GA a11y (WCAG 2.2 AA, 10 keyboard paths, axe) | **Partial** | 14 axe scans run locally with zero serious/critical; no CI, no forced-colors/zoom/SR sign-off evidence |
| GA migration/N−1 | **Fail** | No migration replay or N−1 boot test |
| GA docs/changelog/version | **Fail** | README overclaims completion; changelog unversioned; no tags |

## Top 10 to fix first

1. **Make backups real:** fix the prune prefix, per-snapshot manifests, off-host age/restic shipping, retention tiers, and a signed restore drill.
2. **Put E2E in CI:** build `dist/metis` in the job, remove `/Users/...`, split J1–J10 into 12 smoke journeys, add Chromium/Firefox/WebKit projects and visual snapshots.
3. **Enforce coverage:** add `-coverprofile` + per-package thresholds; prioritize `internal/store`, `page`, `server`, `jobs`, and `cmd`.
4. **Make CI run the plan:** race tests, staticcheck, `govulncheck`, `gosec`, `gitleaks`, `trivy`, desktop build, docker build, E2E.
5. **Gate releases:** run `make check` on tags, install nfpm, build desktop on a matrix, emit SBOM and signatures before upload.
6. **Fix Linux packaging:** create `metis` user/group and `/srv/metis/data`; add `StateDirectory`; test install on a clean VM/container.
7. **Add route negative matrix:** cover all 90 routes including the 7 unexecuted handlers for 401/403/CSRF/415/413/429.
8. **Commit `web/src` + `scripts/minify_js.go`** and add an `assets-check` diff target to `make check`/CI.
9. **Run fuzz targets nightly** with persisted corpora, and add migration replay/N−1 boot evidence.
10. **Fix ops defaults and docs:** Compose must use SMTP by default and expose metrics; align `README`, `CHANGELOG`, `docs/OPERATIONS.md`, and `make dev-desktop` with reality.

## Could not verify

- **100% ACL branch coverage:** Go's cover tool has no branch mode; only statement coverage (100.0%) was measurable. No mutation/branch tool is configured.
- **E2E runtime:** not re-executed (would write `e2e/test-results/` and `/Users/crueber/.gemini/...`); `e2e/test-results/.last-run.json` reports "passed". Test count was verified with `--list` = 2.
- **Docker image build/runtime and release packaging:** `docker compose config` parses; image build, compose smoke, nfpm, `.deb`/`.rpm`, signing, and release workflow were not executed (nfpm absent).
- **CI reality:** branch protection, Forgejo runner availability, secret configuration (`GITHUB_MIRROR_TOKEN`), and actual workflow pass/fail cannot be observed from the worktree.
- **Staging/load/restore drill:** no artifacts exist for 2 vCPU headroom, soak, 1M blocks, N−1 rollback, or RPO/RTO.
- **Reference-host performance:** search benchmark ran on an M4 Max, not the 2 vCPU / 4 GB reference host; p95 4.37 ms is indicative only.
- **Visual/a11y conformance:** axe is automated only; no Safari/VoiceOver/NVDA/forced-colors/200% zoom evidence was found.
