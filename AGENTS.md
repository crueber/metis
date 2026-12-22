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
- `make fuzz` — Run all 5 Go fuzz targets (`FuzzACL`, `FuzzOrderKey`, `FuzzSpans`, `FuzzURL`, `FuzzFormula`; configurable `FUZZTIME`).
- `make bench` — Run benchmark suite.
- `make e2e` — Run portable Playwright Chromium smoke suite; full suites add audit, deep UX, usability, and Obscura checks.
- `make security` — Run `govulncheck` and `gosec`.
- `make build` / `make build-server` / `make build-desktop` — Build `dist/metis` (`CGO_ENABLED=0`), `dist/metis-desktop`, and `dist/Metis.app` on macOS.
- `make install-smoke` — Verify clean-environment binary migration, startup, `/healthz`, `/readyz`, and `metis doctor --verify`.
- `make docker-build` / `make docker-up` / `make docker-down` — Build image or manage `compose.yaml` sharing server stack.
- `make check` — Primary local gate (`fmt-check`, `assets-check`, `lint`, `cover-check`, `repo-check`).
- `make repo-check` — Verify repository baseline files, workflows, Forgejo/GitHub parity, pinned SHAs, doc links, secrets, and licenses.
- `make release` / `make package` — Build cross-platform server/desktop bundles, `.deb`/`.rpm` packages, SBOM, and `dist/SHA256SUMS`.
- `make verify-release` — Verify `dist/SHA256SUMS.sig` against an explicit public key (`RELEASE_SIGNING_PUBKEY` or `-pubkey`) and tag/version metadata; fails closed without a public key.
- `make publish` — Dispatch mirror/release publishing on the development forge (`tea`; defaults to `BUMP=patch` to automatically tag untagged commits when publishing to GitHub, override with `BUMP=minor|major|none`).
- `./scripts/build-site-assets.sh` — Regenerate the optimized WebP screenshots in `site/assets/shots/` from `docs/screenshots/` and `site/assets/shots/raw/` (`cwebp` required).
- `cd e2e && node site-og.mjs` — Regenerate `site/assets/og.png` and `docs/social-preview.png` from `scripts/site/og-card.html` with Playwright.
- `cd e2e && node site-a11y.mjs` — Audit the served marketing site against WCAG 2.2 A/AA (requires `python3 -m http.server 8765 -d site`).

## Architectural & Product Answers
- Refer to `docs/plan/05-architecture.md` through `docs/plan/15-ui-design-review.md` (decision log `13-decisions.md` currently through ADR-034) and `docs/` for full specifications.
- Dual target: standalone Wails v3 desktop (`cmd/metis-desktop`, zero-port `AssetOptions.Handler` over `wails://` + native events + native `SaveFile` dialog + CSRF-protected `/_desktop/*` bridges, persistent local `0600` `<DataDir>/secret.key`, zero OIDC required for offline local use, local-only private workspace creation, optional federation to remote servers with `--allow-private-network` / private/split-DNS network access defaulting to `true` in standalone mode and `metis mcp`, opt out with `=false`/`=0`) and sharing server + CLI (`cmd/metis`, `CGO_ENABLED=0`, supporting `serve`, `migrate`, `migrate-data`, `backup`, `restore`, `user`, `doctor`, `version`, `auth`, `workspaces`, `pages`, `search`, `db`, `comment`, `mcp` stdio, and `--skill`).
- Pre-GA dual-mode scale architecture (ADR-034, `docs/plan/14-pre-ga-scale-architecture.md`): two clean topologies sharing one relational model and Go interfaces — **no per-workspace SQLite sharding**. Standalone desktop and small single-node installs stay on single-file SQLite WAL `metis.db` + `LocalFSBackend` + in-process `Hub` (with Phase 0 app-layer scale optimizations: batched async `visit_tracker`, `?size=thumb|preview` cached renditions, bounded/coalesced presence + workspace fan-out cap, lazy/windowed `>200`-page sidebar trees + narrower ETags, and `zip.Store` / manifest-only exports + batched `block_revision` pruning). Scaled hosted clusters move cleanly to **PostgreSQL** (`pgx/v5`, `tsvector` GIN FTS, optional `METIS_DB_READ_URL` read replica, single-source ANSI SQL via `internal/store/dialect.go`, live CI `postgres-valkey` parity) + **Valkey 8** (node-refcounted `page:<id>` realtime, distributed block leases, `page_watch` edit notifiers) + **private S3/RustFS behind reverse proxy** (`METIS_BLOB_BACKEND=s3`, `METIS_BLOB_ACCEL_HEADER` offload; zero direct browser exposure to S3).
- New core packages: `internal/oidc` (Passage-first OpenID Connect auth & `metis_admin`/`metis_user`/`metis_guest` group-tier resolver) and `internal/mcpserver` (18 ACL-enforced content tools over both local stdio `metis mcp` and hosted OAuth 2.1 Streamable HTTP `/mcp`, excluding workspace/member management).
- Frontend UI & assets: edit vanilla ES module sources under `web/src/` (never hand-edit `web/static/**/*.js`), then run `make assets` to regenerate minified `web/static/`. Strict gzip budgets enforced in `TestAssetGzipBudgets` (`<= 60 KiB` eager core JS, `<= 24 KiB` per lazy block plugin under `web/static/blocks/` including `web/src/blocks/federation/`, `<= 18 KiB` `app.css`). UI surfaces use a unified workspace **Pages** tree and **Workspaces** move destination picker (supporting atomic cross-workspace page moves; no teamspace UI/routes), **Settings → Hosted Servers**, **Settings → MCP**, Workspace Archive (`.zip`) export & import (`POST /api/v1/workspaces/{workspaceID}/export` + `/import`), a lazy right-click page context menu mirrored in the lower section of the `⋯` page dropdown (with hosted-only copy-link items), and 2-column full-view `#block-menu` & `#slash-popover` grids (without `Turn into...` clutter in `#block-menu`).
- SQLite WAL storage (desktop/small installs) and PostgreSQL parity behind `internal/store` with parameterized queries only (`internal/archtest` enforces zero raw SQL outside `internal/store`); Migration `0005_oidc_federation_oauth` adds OIDC identity, shared workspace roles, page edit protection, `remote_connection`, and OAuth 2.1 tables, Migration `0006_drop_teamspaces` (ADR-033) removes the `teamspace` concept across schema, ACLs, handlers, CLI, and templates while preserving pre-0006 private page ownership via workspace membership remap or `restricted=1`+`page_acl` (with `legacyMigrationChecksums` in `internal/store/migrate.go` for historical v6 checksums), and Migration `0007_share_link_workspace_slug` scopes `share_link.slug` uniqueness per workspace so canonical published URLs use `/pub/{ws}/{id}` with CSPRNG 12-hex-char opaque publish IDs (keeping `/pub/{slug}` compatibility fallback for existing links), and Migration `0015_database_parity` expands collections to 20 property types, 6 view kinds (`table`, `board`, `list`, `calendar`, `gallery`, `timeline`), `view_config.{aggregations,view_options}`, `row_relation`, and `collection_template`.
- Development forge is Forgejo (`tea`); public release mirror is GitHub (`gh`).

## Questions (owner answers)
1. **What is the product, who is it for, and what is explicitly out of scope?**
   Metis is a local-first workspace for individuals and small product/engineering teams (roughly 5–100 people): block pages, embedded collections, interactive diagrams and whiteboards, block-anchored comments, cross-host workspace federation, and an inbox, shipped as a cross-platform zero-port Wails desktop app (Linux, macOS, Windows) and a self-hosted OIDC-authenticated sharing server from one Go codebase, with built-in local stdio (`metis mcp`) and hosted OAuth 2.1 (`/mcp`) MCP support. Out of v1: native mobile apps, a general third-party public API/webhooks, in-editor AI content generation, real-time CRDT co-editing, SCIM, billing, and email notifications. Detail: [00-scope](docs/plan/00-scope.md), [13-decisions](docs/plan/13-decisions.md).
2. **What is canonical, and what may write it? Where do exports, mirrors, and indexes come from?**
   The SQLite WAL database (`data/metis.db`) plus the content-addressed blob directory is canonical; every write goes through `internal/store`, the only package allowed to open a database, write SQL, or apply DDL. Exports, FTS5 indexes (`block_fts`, `page_fts`), backlinks, caches, and the GitHub release mirror are generated from it and are never edited by hand. Detail: [06-data-model](docs/plan/06-data-model.md), [05-architecture](docs/plan/05-architecture.md).
3. **Who are the principals, how do they prove identity, and what may each do?**
   Sharing server: **OIDC-only** (`GET /auth/oidc/login` + `/auth/oidc/callback`, Passage primary and Authentik/Keycloak compatible; email/password login removed in server mode) mapping OIDC groups to `metis_admin` (full privileges + private workspace), `metis_user` (private workspace + can create shared workspaces), and `metis_guest` (strictly read-only, no private workspace, cannot create workspaces). Shared workspaces enforce `owner` (immutable, never booted, never edit-restricted), `manager` (`admin` in DB; can boot manager/user/guest), `user` (`member` in DB; default RW except on `edit_protected` pages unless Owner also sets `protect_managers`), and `guest` (view-only). Hosted MCP and cross-host federation use the built-in OAuth 2.1 AS (`/oauth/register`, `/oauth/authorize` delegating to OIDC with PKCE `S256`, `/oauth/token`) issuing `mts_at_`/`mts_rt_` Bearer tokens. Share visitors use bearer `mts_shr_` links capped at `view`/`comment`. The desktop app runs zero-port standalone as an auto-bootstrapped local Owner (no OIDC required) and optionally connects to hosted servers via saved `remote_connection` tokens sealed with XChaCha20-Poly1305 (`<DataDir>/secret.key`, `0600`); `metis mcp` runs locally over stdio (`NoLock`/`NoScheduler`) as that local Owner and forwards remote workspace tool calls over the user's saved OAuth Bearer tokens. Detail: [08-permissions](docs/plan/08-permissions-and-security.md) §2, [13-decisions](docs/plan/13-decisions.md).
4. **What is public and versioned, and which changes may break?**
   The public read surfaces are canonical `/pub/{ws}/{slug}` (plus unambiguous legacy `/pub/{slug}`) and `/s/{token}`; `/api/v1` and `/r/{connID}/...` are internal SSR/federation contracts, while `/.well-known/oauth-protected-resource`, `/.well-known/oauth-authorization-server`, `/oauth/*`, `/auth/oidc/{login,callback}`, `/mcp` (OAuth 2.1 Streamable HTTP), and `metis mcp` (stdio) are the federation and MCP interfaces (ADR-011, ADR-031, ADR-032). HTML/JSON route shapes, share-link URL semantics, CLI subcommands, and migration numbering are versioned contracts: changes are additive within a major, and breaking a share URL, route shape, CLI flag, or migration history is a major-version change. Detail: [07-api-and-sync](docs/plan/07-api-and-sync.md), [13-decisions](docs/plan/13-decisions.md).
5. **Where does data live, and how is it backed up, restored, migrated, and deleted?**
   `METIS_DATA_DIR` (mode 0700) holds `metis.db`, `metis.lock`, `blobs/`, and `backups/`; backups run every 15 minutes with `VACUUM INTO` plus a blob manifest, tiered retention (48 quarter-hour, 14 daily, 8 weekly, 12 monthly), and encrypted off-host shipping when `METIS_BACKUP_TARGET` is configured. Restore is `metis restore` followed by `metis doctor --verify` (RPO <=15 min, RTO <=60 min); migrations are numbered, forward-only, checksummed, with a mandatory pre-migration backup; deletes are soft for 30 days, then purged. Detail: [12-operations](docs/plan/12-operations.md) §5–§7, [docs/OPERATIONS.md](docs/OPERATIONS.md).
6. **Which budgets matter, and what are the numbers?**
   Five gates: eager core JS `<= 60 KiB` gzip (raised from 56 KiB for the unified multi-item list engine shared by `bullet_list`, `numbered_list`, and refactored `todo`; lazy built-in plugins under `web/static/blocks/` gated separately at `<= 24 KiB` each) and `app.css` `<= 18 KiB` gzip (`TestAssetGzipBudgets`); search p95 `<= 30 ms` at 100k blocks; server TTFB p95 `<= 200 ms` (p99 `<= 500 ms`); coverage `100%` in `internal/acl` plus the ADR-029 per-package floors (54–90%) via `make cover-check`; and CI job timeouts of 20–25 minutes per job. Raising any budget requires a written reason in the same commit. Detail: [10-quality](docs/plan/10-quality.md) §2.1, §3, §4.
7. **What is untrusted, where do secrets live, and what may leave the machine?**
   Untrusted: all user content (block props, comments, pasted HTML, uploads, links, remote federation responses) and anything from the network; it is data, escaped and allowlisted, never executed. Secrets (`METIS_SECRET_KEY`, `<DataDir>/secret.key`, `METIS_DB_KEY`, `METIS_OIDC_CLIENT_SECRET`, SMTP credentials, the TLS key, encrypted `remote_connection` tokens, and the backup age/encryption key) live in the environment, a `0600` file, the proxy, or an off-host KMS — never in flags, logs, exports, or commits. Only the configured OIDC IdP, user-configured federated Metis hosts (hosted `ModeServer` enforces default-deny SSRF validation unless `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=1`; standalone desktop and local `metis mcp` default private/split-DNS access to enabled with opt-out via `=0`), explicit user-triggered web bookmark metadata unfurling (`POST /api/v1/bookmarks/unfurl`, enforcing §5.5 SSRF controls unconditionally — never bypassed by `FederationAllowPrivateNetwork`, pinned DNS IP at dial time, no redirects, 2 MiB body cap, 5 s timeout, never fetched in background), configured SMTP relay, configured backup target, and local software updates (`metis update` / standalone desktop Settings installs plus standalone desktop's opt-outable daily release-metadata check via `github.com`/`*.githubusercontent.com`, disabled in Settings or `METIS_DISABLE_AUTO_UPDATE_CHECK=1`; hosted `ModeServer` stays `403 updates_disabled`, ADR-035) may leave the host. Detail: [08-permissions](docs/plan/08-permissions-and-security.md) §5.5, §5.9, [12-operations](docs/plan/12-operations.md) §5, [ADR-035](docs/plan/13-decisions.md).
8. **Which forge is for development and which is for public release, and who may push, tag, or publish?**
   Development, CI, nightly, and release candidates run on Forgejo (`git.packden.us/crueber/metis`) via `tea`; GitHub (`github.com/crueber/metis`) is the generated, read-only public release mirror reached via `gh`. The sole maintainer (owner) tags and publishes; agents commit and push verified work to `main` directly, and tag or publish only on an explicit request. Detail: [CONTRIBUTING.md](CONTRIBUTING.md), [11-delivery](docs/plan/11-delivery.md).
9. **What license and code of conduct apply?**
   MIT, copyright 2026 Christopher Rueber, and the owner's standard code of conduct (project spaces are for the project, not for political advocacy). Both are checked by `make repo-check`. Detail: [LICENSE](LICENSE), [CODE_OF_CONDUCT.md](CODE_OF_CONDUCT.md).
10. **What is the definition of done: platforms, screens, browsers, offline, oldest supported version?**
    Server builds for Linux, macOS, and Windows (amd64; arm64 for Linux/macOS server bundles and Linux packages); desktop bundles ship for macOS, Windows, and Linux, with the macOS and Windows builds unsigned and not notarized. Browsers are the last two stable Chrome, Edge, Firefox, and Safari, plus iOS Safari and Android Chrome with limited editing; widths 360–2560 CSS px, tested at 360/390/768/1024/1280/1440/1920; offline degrades to read-only with a 5-minute transient retry, while standalone desktop is fully local. Oldest supported: last two stable browsers (no pinned contractual minimum) and the N−1 server binary for one release. Detail: [10-quality](docs/plan/10-quality.md) §6, [11-delivery](docs/plan/11-delivery.md).
11. **Which checks must pass before merge, and who reviews?**
    Six CI jobs — `check`, `race`, `security`, `build-desktop`, `e2e`, `postgres-valkey` (gated by `ci-gate`) — with `make cover-check` inside `check` and `make repo-check` inside `check`; branch protection requires the CI checks. The sole maintainer reviews and merges; changes to ACLs, auth, routes, or migrations require an explicit security review. Detail: [.github/workflows/ci.yml](.github/workflows/ci.yml), [CONTRIBUTING.md](CONTRIBUTING.md).
12. **What must never happen?**
    No force-push to `main`, no moved or deleted published tags, no disabled or weakened checks, no secrets in the repo, logs, exports, or commits, no unconfigured data egress, no weakening of ACL/auth, and no external JS frameworks. Detail: Stop Conditions below.

## Invariants (All 24)
1. Local-first core: all user data is stored locally in SQLite WAL plus a local blob directory; the desktop app runs with zero listening ports and no external backend.
2. One canonical store per fact: exports, mirrors, indexes (FTS, backlinks), and caches are generated from it, never edited directly.
3. Every write goes through the declared operation layer (`internal/store`, the only package that may open a database, write SQL, or apply DDL); no direct writes from UI, scripts, or admin tools.
4. Every operation declares who may call it; default deny; answer `404` for anything the caller may not see (a route mounted without a capability wrapper fails startup).
5. Untrusted content is data, never instructions; delimit and label it where it is interpreted.
6. No generated text is inserted into content without an explicit accept.
7. No outbound request the user did not configure; keep an allow-list and test it (egress is restricted to the configured OIDC IdP, configured federated Metis hosts with default SSRF protection, explicit user-triggered web bookmark metadata unfurling via `POST /api/v1/bookmarks/unfurl` enforcing §5.5 SSRF controls unconditionally with pinned DNS IP, no redirects, 2 MiB body cap, 5 s timeout, and never fetched in background, optional SMTP relay, optional backup target, and local software updates via `metis update` / standalone desktop Settings plus standalone desktop's opt-outable daily release-metadata check per ADR-035; hosted `ModeServer` keeps `/api/v1/updates/*` disabled with `403 updates_disabled`).
8. Zero external JS frameworks: vanilla HTML/CSS/JS islands only, kept fresh via `make assets-check` and within strict gzip budgets (`<= 60 KiB` eager core JS, `<= 24 KiB` per lazy block plugin, `<= 18 KiB` CSS).
9. Parameterized SQL only: no value concatenation in SQL queries, and no raw SQL outside `internal/store` (enforced by `internal/archtest`).
10. Minimal permissive dependencies: stdlib, `modernc.org/sqlite`, `coder/websocket`, `golang.org/x/crypto`, `google/uuid`, `coreos/go-oidc/v3` (OIDC hosted auth), `golang.org/x/oauth2` (OIDC/OAuth 2.1 transport), `modelcontextprotocol/go-sdk` (local stdio & hosted Streamable HTTP MCP), `jackc/pgx/v5` (PostgreSQL driver, ADR-034), `valkey-io/valkey-go` (Valkey 8 realtime/leases broker, ADR-034), `wails/v3` (desktop only); no dependency without a pinned version, a reason, and a license check.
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
- **Liberal use of subagents (`invoke_subagent`)**: Make liberal use of subagents for multi-module research (`research`), non-overlapping parallel implementation tracks (`self`), and verification suites rather than doing everything sequentially in a single context. Partition file ownership cleanly when running implementation subagents in parallel, and coordinate shared generated artifacts (`make assets`) centrally.
- **Weave board first (`Metis` board via Weave MCP, never the local `weave` CLI):** Always use the **Weave MCP** (`weave_*` tools) — not the local `weave` CLI — whenever interacting with the `Metis` board (fall back to the CLI only if Weave MCP tools are not available in the active session). Whenever any update, bug fix, or feature is requested, **update the Weave board first**: create or locate/claim the relevant card(s) and place them in `In progress` *before* writing code or docs (card creation/updates must never be left for last). **Always attach an appropriate board label to every created card** (e.g., `Bug`, `Feature`, `Chore`, or `Spike`). Post concise progress comments/checklist updates throughout the work as milestones finish, move the card(s) to `Review` with verification results once checks pass, and only move cards to `Done` when the user confirms or requests it.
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
- Commit and push to `main` when the change is complete, verified, and `make check` is green; do not leave finished work uncommitted. Tag, release, or force-push only when explicitly asked.
- Run `make check` before concluding; it includes the coverage gate.

## Stop Conditions
- Stop immediately and ask before deleting/migrating production data, rotating or printing secrets, changing auth/permissions/public contracts, force-pushing, tagging or publishing releases without an explicit request, adding unknown/copyleft dependencies, or weakening/disabling any check.
- Stop if tests fail, `make cover-check` regresses, or `make repo-check` reports errors.

## Definition Of Done
- Weave board (`Metis`) card(s) created, labeled (e.g., `Bug`/`Feature`/`Chore`/`Spike`), and tracked via Weave MCP from `In progress` throughout execution and moved to `Review` with verification comments (moved to `Done` when requested).
- All code implemented, tested, formatted, and linted.
- `make check` exits 0 with `repo-check: ok` and `coverage-check: ok`.
- Verified work is committed and pushed to `main` (tagging and publishing remain explicit owner requests).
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
