# AGENTS.md — Metis AI Coding Agent Instructions

Metis is a local-first, offline-first personal knowledge management and note-taking system built in Go with SQLite WAL and vanilla HTML/CSS/JS islands.
Architecture, security, operations, and decision records live under `docs/plan/` (`05-architecture.md` through `13-decisions.md`) and `docs/`.

## Commands
- `make dev` / `make dev-desktop` — Run Wails v3 standalone desktop app (`cmd/metis-desktop`, zero listening ports).
- `make dev-server` — Run sharing server (`cmd/metis serve` with `METIS_DEV=1 METIS_MAILER=console`).
- `make assets` / `make assets-check` — Minify `web/src/` JS into embedded `web/static/` (`scripts/minify_js.go`) or fail if stale.
- `make fmt` / `make fmt-check` — Format Go code or fail on formatting diffs.
- `make lint` — Run `go vet` and `staticcheck` (required when `REQUIRE_STATICCHECK=1`).
- `make test` — Run unit and integration tests (`go test ./...`).
- `make test-slow` — Run race-enabled tests (`go test -race -count=1 ./...`).
- `make cover-check` — Enforce per-package statement coverage ratchet floors (`scripts/check-coverage.sh`, ADR-029).
- `make fuzz` — Run all 4 Go fuzz targets (`FuzzACL`, `FuzzOrderKey`, `FuzzSpans`, `FuzzURL`; configurable `FUZZTIME`).
- `make bench` — Run benchmark suite.
- `make e2e` — Run portable Playwright Chromium smoke suite (`e2e/tests/smoke.spec.js`, 12 journeys); full suites also include `s1_audit.spec.js`, `deep_ux.spec.js`, `usability.spec.js`, and `e2e/obscura-check.mjs`.
- `make security` — Run `govulncheck` and `gosec`.
- `make build` / `make build-server` / `make build-desktop` — Build `dist/metis` (`CGO_ENABLED=0`), `dist/metis-desktop`, and `dist/Metis.app` on macOS.
- `make install-smoke` — Verify clean-environment binary migration, startup, `/healthz`, `/readyz`, and `metis doctor --verify`.
- `make docker-build` / `make docker-up` / `make docker-down` — Build image or manage `compose.yaml` sharing server stack.
- `make check` — Primary local and CI gate (`fmt-check`, `assets-check`, `lint`, `test`, `repo-check`).
- `make repo-check` — Verify repository baseline files, workflows, Forgejo/GitHub parity, pinned SHAs, doc links, secrets, and licenses.
- `make release` / `make package` — Build cross-platform server/desktop bundles, `.deb`/`.rpm` packages, SBOM, and `dist/SHA256SUMS`.
- `make publish` — Dispatch mirror/release publishing on the development forge (`tea`).

## Architectural & Product Answers
- Refer to `docs/plan/05-architecture.md` through `docs/plan/13-decisions.md` (currently through ADR-029) and `docs/` for full specifications.
- Dual target: standalone Wails v3 desktop (`cmd/metis-desktop`, zero-port `AssetOptions.Handler` over `wails://` + native events + CSRF-protected `/_desktop/*` bridges) and sharing server + CLI (`cmd/metis`, `CGO_ENABLED=0`, supporting `serve`, `migrate`, `backup`, `restore`, `user`, `doctor`, `version`, `auth`, `workspaces`, `pages`, `search`, `db`, `comment`, and `--skill`).
- Frontend assets: edit vanilla ES module sources under `web/src/` (never hand-edit `web/static/**/*.js`), then run `make assets` to regenerate minified `web/static/`. Strict gzip budgets enforced in `TestAssetGzipBudgets` (`<= 45 KiB` total JS, `<= 18 KiB` `app.css`).
- SQLite WAL storage with parameterized queries only (`internal/archtest` enforces zero raw SQL outside `internal/store`); PostgreSQL is a future v2 scale-out target behind repository interfaces.
- Development forge is Forgejo (`tea`); public release mirror is GitHub (`gh`).

## Invariants (All 16)
1. Local-first core: all user data is stored locally in SQLite WAL.
2. Zero external JS frameworks: vanilla HTML/CSS/JS islands only, kept fresh via `make assets-check` and within strict gzip budgets (`<= 45 KiB` JS, `<= 18 KiB` CSS).
3. Parameterized SQL only: no string concatenation in SQL queries, and no raw SQL outside `internal/store`.
4. Minimal permissive dependencies: stdlib, `modernc.org/sqlite`, `coder/websocket`, `golang.org/x/crypto`, `google/uuid`, `wails/v3` (desktop only).
5. Dual-target parity: desktop standalone and sharing server share identical core logic.
6. Fail-closed error handling, default-deny route capability authorization, and uniform CSRF/413/415 enforcement.
7. Explicit concurrency and context propagation; short transactions with one SQLite writer.
8. Strict migration idempotency: applied migrations are immutable and checksum-verified; append-only `audit_event` triggers are never dropped.
9. No secret leaks in code, logs, exports, or error responses.
10. Reproducible builds (`CGO_ENABLED=0` for `cmd/metis`).
11. Comprehensive test coverage for core packages (`100%` in `internal/acl` and ADR-029 tiered per-package ratchet floors via `make cover-check`).
12. Semantic versioning and changelog discipline.
13. Automated repo compliance (`make repo-check` passes on every push, including Forgejo/GitHub workflow parity and SHA-pinned actions).
14. Secure defaults in operations, encrypted backups (`METIS_BACKUP_ENCRYPTION_KEY`), and proxy configuration.
15. Clean separation of packages and DAG dependency rules (enforced by `internal/archtest`: no `internal/store` or domain imports of `internal/server`/`internal/view`).
16. Documentation alignment with `docs/plan/` and `docs/`.

## Working Rules
- Read the plan before writing code; update docs, `CHANGELOG.md`, and ADRs in the same change.
- Write idiomatic, well-tested Go using parameterized SQL exclusively.
- For frontend JS changes, edit `web/src/` and run `make assets`; verify `TestAssetGzipBudgets` stays green.
- Keep dependencies strictly limited to the approved set with verified permissive licenses.
- Invoke standardized tasks only through `Makefile` targets.
- Run `make check` (and `make cover-check` when changing Go packages) before concluding.

## Stop Conditions
- Stop immediately and ask before deleting/migrating production data, rotating or printing secrets, changing auth/permissions/public contracts, force-pushing/tagging/publishing releases, adding unknown/copyleft dependencies, or weakening/disabling any check.
- Stop if tests fail, `make cover-check` regresses, or `make repo-check` reports errors.

## Definition Of Done
- All code implemented, tested, formatted, and linted.
- `make check` exits 0 with `repo-check: ok` (and `make cover-check` exits 0 with `coverage-check: ok` for Go changes).
- Documentation, ADRs, and configuration files are current.

## Report Format
- Commits or files created/modified.
- Verification command output (what passed and what was not run).
- Any open risks or blockers.
