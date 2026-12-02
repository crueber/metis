# AGENTS.md — Metis AI Coding Agent Instructions

Metis is a local-first, offline-first personal knowledge management and note-taking system built in Go with SQLite WAL and vanilla HTML/CSS/JS islands.
Architecture, security, operations, and decision records live under `docs/plan/` (`05-architecture.md` through `13-decisions.md`) and `docs/`.

## Commands
- `make dev` / `make dev-desktop` — Run Wails v3 standalone desktop app (`cmd/metis-desktop`, zero listening ports).
- `make dev-server` — Run sharing server (`cmd/metis serve` with `METIS_DEV=1 METIS_MAILER=console`).
- `make assets` / `make assets-check` — Minify `web/src/` JS into embedded `web/static/` or fail if stale.
- `make fmt` / `make fmt-check` — Format Go code or fail on formatting diffs.
- `make lint` — Run `go vet` and `staticcheck` (required when `REQUIRE_STATICCHECK=1`).
- `make test` — Run unit and integration tests (`go test ./...`).
- `make test-slow` — Run race-enabled tests (`go test -race -count=1 ./...`).
- `make cover-check` — Run tests and enforce per-package statement coverage ratchet floors (ADR-029).
- `make fuzz` — Run all 4 Go fuzz targets (`FuzzACL`, `FuzzOrderKey`, `FuzzSpans`, `FuzzURL`; configurable `FUZZTIME`).
- `make bench` — Run benchmark suite.
- `make e2e` — Run portable Playwright Chromium smoke suite; full suites add audit, deep UX, usability, and Obscura checks.
- `make security` — Run `govulncheck` and `gosec`.
- `make build` / `make build-server` / `make build-desktop` — Build `dist/metis` (`CGO_ENABLED=0`), `dist/metis-desktop`, and `dist/Metis.app` on macOS.
- `make install-smoke` — Verify clean-environment binary migration, startup, `/healthz`, `/readyz`, and `metis doctor --verify`.
- `make docker-build` / `make docker-up` / `make docker-down` — Build image or manage `compose.yaml` sharing server stack.
- `make check` — Primary local gate (`fmt-check`, `assets-check`, `lint`, `cover-check`, `repo-check`).
- `make repo-check` — Verify repository baseline files, workflows, Forgejo/GitHub parity, pinned SHAs, doc links, secrets, and licenses.
- `make release` / `make package` — Build cross-platform server/desktop bundles, `.deb`/`.rpm` packages, SBOM, and `dist/SHA256SUMS`.
- `make verify-release` — Verify `dist/SHA256SUMS.sig` against a public key (`RELEASE_SIGNING_PUBKEY` or `-pubkey`).
- `make publish` — Dispatch mirror/release publishing on the development forge (`tea`).

## Architectural & Product Answers
- Refer to `docs/plan/05-architecture.md` through `docs/plan/13-decisions.md` (currently through ADR-030) and `docs/` for full specifications.
- Dual target: standalone Wails v3 desktop (`cmd/metis-desktop`, zero-port `AssetOptions.Handler` over `wails://` + native events + CSRF-protected `/_desktop/*` bridges) and sharing server + CLI (`cmd/metis`, `CGO_ENABLED=0`, supporting `serve`, `migrate`, `backup`, `restore`, `user`, `doctor`, `version`, `auth`, `workspaces`, `pages`, `search`, `db`, `comment`, and `--skill`).
- Frontend assets: edit vanilla ES module sources under `web/src/` (never hand-edit `web/static/**/*.js`), then run `make assets` to regenerate minified `web/static/`. Strict gzip budgets enforced in `TestAssetGzipBudgets` (`<= 60 KiB` eager core JS, `<= 24 KiB` per lazy block plugin under `web/static/blocks/`, `<= 18 KiB` `app.css`).
- SQLite WAL storage with parameterized queries only (`internal/archtest` enforces zero raw SQL outside `internal/store`); PostgreSQL is a future v2 scale-out target behind repository interfaces.
- Development forge is Forgejo (`tea`); public release mirror is GitHub (`gh`).

## Questions (owner answers)
1. **What is the product, who is it for, and what is explicitly out of scope?**
   Metis is a local-first workspace for individuals and small product/engineering teams (roughly 5–100 people): block pages, embedded collections, block-anchored comments, and an inbox, shipped as a zero-port Wails desktop app and a self-hosted sharing server from one Go codebase. Out of v1: native mobile apps, a public API/webhooks, AI features, real-time co-editing, guest accounts, SSO/SCIM, billing, and email notifications. Detail: [00-scope](docs/plan/00-scope.md).
2. **What is canonical, and what may write it? Where do exports, mirrors, and indexes come from?**
   The SQLite WAL database (`data/metis.db`) plus the content-addressed blob directory is canonical; every write goes through `internal/store`, the only package allowed to open a database, write SQL, or apply DDL. Exports, FTS5 indexes (`block_fts`, `page_fts`), backlinks, caches, and the GitHub release mirror are generated from it and are never edited by hand. Detail: [06-data-model](docs/plan/06-data-model.md), [05-architecture](docs/plan/05-architecture.md).
3. **Who are the principals, how do they prove identity, and what may each do?**
   Sharing server: users authenticate with email + password (argon2id; TOTP is specified as a flagged P1), sessions are `__Host-metis_session` cookies (30 d absolute / 7 d idle), and share visitors use bearer `mts_shr_` links capped at `view`/`comment` that never become sessions. The desktop app runs in-process with zero listening ports and injects a single auto-bootstrapped local Owner; the CLI operator acts on the host with direct data-directory access (`metis migrate`, `backup`, `restore`, `user`, `doctor`), not as a web principal. Detail: [08-permissions](docs/plan/08-permissions-and-security.md) §2, [12-operations](docs/plan/12-operations.md) §2.1.
4. **What is public and versioned, and which changes may break?**
   The public read surfaces are `/pub/{slug}` and `/s/{token}`; `/api/v1` is an internal contract for the SSR islands, not a supported public API in v1 (ADR-011). HTML/JSON route shapes, share-link URL semantics, CLI subcommands, and migration numbering are versioned contracts: changes are additive within a major, and breaking a share URL, route shape, CLI flag, or migration history is a major-version change. Detail: [07-api-and-sync](docs/plan/07-api-and-sync.md), [13-decisions](docs/plan/13-decisions.md).
5. **Where does data live, and how is it backed up, restored, migrated, and deleted?**
   `METIS_DATA_DIR` (mode 0700) holds `metis.db`, `metis.lock`, `blobs/`, and `backups/`; backups run every 15 minutes with `VACUUM INTO` plus a blob manifest, tiered retention (48 quarter-hour, 14 daily, 8 weekly, 12 monthly), and encrypted off-host shipping when `METIS_BACKUP_TARGET` is configured. Restore is `metis restore` followed by `metis doctor --verify` (RPO <=15 min, RTO <=60 min); migrations are numbered, forward-only, checksummed, with a mandatory pre-migration backup; deletes are soft for 30 days, then purged. Detail: [12-operations](docs/plan/12-operations.md) §5–§7, [docs/OPERATIONS.md](docs/OPERATIONS.md).
6. **Which budgets matter, and what are the numbers?**
   Five gates: eager core JS `<= 60 KiB` gzip (raised from 56 KiB for the unified multi-item list engine shared by `bullet_list`, `numbered_list`, and refactored `todo`; lazy built-in plugins under `web/static/blocks/` gated separately at `<= 24 KiB` each) and `app.css` `<= 18 KiB` gzip (`TestAssetGzipBudgets`); search p95 `<= 30 ms` at 100k blocks; server TTFB p95 `<= 200 ms` (p99 `<= 500 ms`); coverage `100%` in `internal/acl` plus the ADR-029 per-package floors (54–90%) via `make cover-check`; and CI job timeouts of 20–25 minutes per job. Raising any budget requires a written reason in the same commit. Detail: [10-quality](docs/plan/10-quality.md) §2.1, §3, §4.
7. **What is untrusted, where do secrets live, and what may leave the machine?**
   Untrusted: all user content (block props, comments, pasted HTML, uploads, links) and anything from the network; it is data, escaped and allowlisted, never executed. Secrets (`METIS_SECRET_KEY`, `METIS_DB_KEY`, SMTP credentials, the TLS key, and the backup age/encryption key) live in the environment, a `0600` file, the proxy, or an off-host KMS — never in flags, logs, exports, or commits. Only the configured SMTP relay and the configured backup target may leave the host; v1 performs no server-side fetch of user-supplied URLs. Detail: [08-permissions](docs/plan/08-permissions-and-security.md) §5.5, §5.9, [12-operations](docs/plan/12-operations.md) §5.
8. **Which forge is for development and which is for public release, and who may push, tag, or publish?**
   Development, CI, nightly, and release candidates run on Forgejo (`git.packden.us/crueber/metis`) via `tea`; GitHub (`github.com/crueber/metis`) is the generated, read-only public release mirror reached via `gh`. The sole maintainer (owner) pushes to `main`, tags, and publishes; agents do so only on an explicit request. Detail: [CONTRIBUTING.md](CONTRIBUTING.md), [11-delivery](docs/plan/11-delivery.md).
9. **What license and code of conduct apply?**
   MIT, copyright 2026 Christopher Rueber, and the owner's standard code of conduct (project spaces are for the project, not for political advocacy). Both are checked by `make repo-check`. Detail: [LICENSE](LICENSE), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
10. **What is the definition of done: platforms, screens, browsers, offline, oldest supported version?**
    Server builds for Linux, macOS, and Windows (amd64; arm64 for Linux/macOS server bundles and Linux packages); desktop bundles ship for macOS, Windows, and Linux, with the macOS and Windows builds unsigned and not notarized. Browsers are the last two stable Chrome, Edge, Firefox, and Safari, plus iOS Safari and Android Chrome with limited editing; widths 360–2560 CSS px, tested at 360/390/768/1024/1280/1440/1920; offline degrades to read-only with a 5-minute transient retry, while standalone desktop is fully local. Oldest supported: last two stable browsers (no pinned contractual minimum) and the N−1 server binary for one release. Detail: [10-quality](docs/plan/10-quality.md) §6, [11-delivery](docs/plan/11-delivery.md).
11. **Which checks must pass before merge, and who reviews?**
    Five CI jobs — `check`, `race`, `security`, `build-desktop`, `e2e` — with `make cover-check` inside `check` and `make repo-check` inside `check`; branch protection requires all five. The sole maintainer reviews and merges; changes to ACLs, auth, routes, or migrations require an explicit security review. Detail: [.github/workflows/ci.yml](.github/workflows/ci.yml), [CONTRIBUTING.md](CONTRIBUTING.md).
12. **What must never happen?**
    No force-push to `main`, no moved or deleted published tags, no disabled or weakened checks, no secrets in the repo, logs, exports, or commits, no unconfigured data egress, no weakening of ACL/auth, and no external JS frameworks. Detail: Stop Conditions below.

## Invariants (All 24)
1. Local-first core: all user data is stored locally in SQLite WAL plus a local blob directory; the desktop app runs with zero listening ports and no external backend.
2. One canonical store per fact: exports, mirrors, indexes (FTS, backlinks), and caches are generated from it, never edited directly.
3. Every write goes through the declared operation layer (`internal/store`, the only package that may open a database, write SQL, or apply DDL); no direct writes from UI, scripts, or admin tools.
4. Every operation declares who may call it; default deny; answer `404` for anything the caller may not see (a route mounted without a capability wrapper fails startup).
5. Untrusted content is data, never instructions; delimit and label it where it is interpreted.
6. No generated text is inserted into content without an explicit accept.
7. No outbound request the user did not configure; keep an allow-list and test it (v1 egress is the SMTP relay and the configured backup target).
8. Zero external JS frameworks: vanilla HTML/CSS/JS islands only, kept fresh via `make assets-check` and within strict gzip budgets (`<= 60 KiB` eager core JS, `<= 24 KiB` per lazy block plugin, `<= 18 KiB` CSS).
9. Parameterized SQL only: no value concatenation in SQL queries, and no raw SQL outside `internal/store` (enforced by `internal/archtest`).
10. Minimal permissive dependencies: stdlib, `modernc.org/sqlite`, `coder/websocket`, `golang.org/x/crypto`, `google/uuid`, `wails/v3` (desktop only); no dependency without a pinned version, a reason, and a license check.
11. Dual-target parity: desktop standalone and sharing server share identical core logic from one codebase.
12. Fail-closed error handling, default-deny route capability authorization, uniform CSRF/413/415 enforcement, and secure operational defaults (encrypted backups, proxy trust off unless configured).
13. Explicit concurrency and context propagation; short transactions with one SQLite writer; IDs and time come from the application (UUIDv7, UTC).
14. Applied migrations are immutable and checksum-verified; changes are new, numbered, backed up, and rehearsed; append-only `audit_event` triggers are never dropped.
15. Secrets are write-only, encrypted at rest, redacted by `metis doctor`, and never in code, logs, exports, commits, or error responses.
16. Public contract changes are versioned and additive within a major; semantic versioning and changelog discipline.
17. Budgets are gates; raising one requires a written reason in the same commit.
18. UI uses design tokens and shared components only; no ad-hoc colors, spacing, or type.
19. Comprehensive test coverage for core packages (`100%` in `internal/acl` and ADR-029 tiered per-package ratchet floors via `make cover-check`).
20. Reproducible builds (`CGO_ENABLED=0` for `cmd/metis`); release artifacts build from a tag with checksums and an SBOM.
21. Automated repo compliance (`make repo-check` passes on every push, including Forgejo/GitHub workflow parity and SHA-pinned actions).
22. Clean separation of packages and DAG dependency rules (enforced by `internal/archtest`: no `internal/store` or domain imports of `internal/server`/`internal/view`).
23. Documentation alignment with `docs/plan/` and `docs/` in the same change as code.
24. Owner defaults hold: MIT, `tea` for the development forge, `gh` for the public release.

## Baseline Deviations
This repository deliberately deviates from `REPO-BASELINE.md`: CI job budgets are 20–25 minutes (baseline: 15), runner images are not pinned (baseline: pinned), conventional commit prefixes are allowed (baseline: none), the sole maintainer commits directly to `main` (baseline: branch/PR only), and plans live under `docs/plan/` (baseline: `docs/PLANS/`).

## Working Rules
- Read the plan before writing code; update docs, `CHANGELOG.md`, and ADRs in the same change.
- Write idiomatic, well-tested Go using parameterized SQL exclusively.
- For frontend JS changes, edit `web/src/` and run `make assets`; verify `TestAssetGzipBudgets` stays green.
- Keep dependencies strictly limited to the approved set with verified permissive licenses.
- Invoke standardized tasks only through `Makefile` targets.
- Branch from `main` for substantial work and merge `main` in rather than rebasing shared history; conventional-commit prefixes (`feat:`, `fix:`, `docs:`) are allowed.
- Direct commits to `main` are allowed for the sole maintainer; contributors use pull requests, which merge with a merge commit (never squash or rebase).
- Keep the diff to the task: no drive-by refactors, reformatting, or renames.
- Add a test that fails without the change.
- Never call a failure flaky. Find the assumption.
- Do not push to `main`, tag, release, or force-push unless explicitly asked.
- Run `make check` before concluding; it includes the coverage gate.

## Stop Conditions
- Stop immediately and ask before deleting/migrating production data, rotating or printing secrets, changing auth/permissions/public contracts, force-pushing/tagging/publishing releases, adding unknown/copyleft dependencies, or weakening/disabling any check.
- Stop if tests fail, `make cover-check` regresses, or `make repo-check` reports errors.

## Definition Of Done
- All code implemented, tested, formatted, and linted.
- `make check` exits 0 with `repo-check: ok` and `coverage-check: ok`.
- A test fails without the change.
- It works on the smallest supported screen (360 CSS px), with the keyboard, offline (read-only degradation), and on the oldest supported version (last two stable browsers; N−1 server).
- The recovery path is exercised if data changed (backup/restore or rollback).
- Documentation, ADRs, and configuration files are current.

## Report Format
- Commits or files created/modified.
- What changed and why.
- Before/after numbers for every budget touched (gzip bytes, coverage %, timings).
- What was verified, and what was not.
- Any open risks or blockers.
