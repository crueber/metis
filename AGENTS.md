# AGENTS.md — Metis AI Coding Agent Instructions

Metis is a local-first, offline-first personal knowledge management and note-taking system built in Go with SQLite WAL and vanilla HTML/CSS/JS islands.
Architecture, security, operations, and decision records live under `docs/plan/` (`05-architecture.md` through `13-decisions.md`) and `docs/`.

## Commands
- `make dev` — Run Wails v3 standalone desktop app (`cmd/metis-desktop`, zero listening ports).
- `make dev-server` — Run sharing server (`cmd/metis serve` with `METIS_DEV=1 METIS_MAILER=console`).
- `make fmt` / `make fmt-check` — Format Go code or fail on formatting diffs.
- `make lint` — Run `go vet` and `staticcheck` (when installed).
- `make test` — Run unit and integration tests (`go test ./...`).
- `make test-slow` — Run race-enabled tests (`go test -race ./...`).
- `make bench` — Run benchmark suite.
- `make build` / `make build-server` / `make build-desktop` — Build binaries into `dist/`.
- `make check` — Primary local and CI gate (`fmt-check`, `lint`, `test`, `repo-check`).
- `make repo-check` — Verify repository baseline files, workflows, parity, secrets, and licenses.
- `make release` — Build cross-platform server/desktop bundles, `.deb`/`.rpm` packages, and `dist/SHA256SUMS`.
- `make publish` — Dispatch mirror/release publishing on the development forge.

## Architectural & Product Answers
- Refer to `docs/plan/05-architecture.md` through `docs/plan/13-decisions.md` for full specifications.
- Dual target: standalone Wails v3 desktop (`cmd/metis-desktop`, zero-port `AssetOptions.Handler` + native events) and sharing server (`cmd/metis`, `CGO_ENABLED=0`).
- SQLite WAL storage with parameterized queries only; PostgreSQL is a future v2 scale-out target behind repository interfaces.
- Development forge is Forgejo (`tea`); public release mirror is GitHub (`gh`).

## Invariants (All 16)
1. Local-first core: all user data is stored locally in SQLite WAL.
2. Zero external JS frameworks: vanilla HTML/CSS/JS islands only.
3. Parameterized SQL only: no string concatenation in SQL queries.
4. Minimal permissive dependencies: stdlib, `modernc.org/sqlite`, `coder/websocket`, `golang.org/x/crypto`, `google/uuid`, `wails/v3` (desktop only).
5. Dual-target parity: desktop standalone and sharing server share identical core logic.
6. Fail-closed error handling and default-deny authorization.
7. Explicit concurrency and context propagation; short transactions with one SQLite writer.
8. Strict migration idempotency: applied migrations are immutable and checksum-verified.
9. No secret leaks in code, logs, exports, or error responses.
10. Reproducible builds (`CGO_ENABLED=0` for `cmd/metis`).
11. Comprehensive test coverage for core packages (100% branch in `internal/acl`).
12. Semantic versioning and changelog discipline.
13. Automated repo compliance (`make repo-check` passes on every push).
14. Secure defaults in operations and proxy configuration.
15. Clean separation of packages and DAG dependency rules (no `internal/store` or domain imports of `internal/server`/`internal/view`).
16. Documentation alignment with `docs/plan/` and `docs/`.

## Working Rules
- Read the plan before writing code; update docs and ADRs in the same change.
- Write idiomatic, well-tested Go using parameterized SQL exclusively.
- Keep dependencies strictly limited to the approved set with verified permissive licenses.
- Invoke standardized tasks only through `Makefile` targets.
- Run `make check` before concluding.

## Stop Conditions
- Stop immediately and ask before deleting/migrating production data, rotating or printing secrets, changing auth/permissions/public contracts, force-pushing/tagging/publishing releases, adding unknown/copyleft dependencies, or weakening/disabling any check.
- Stop if tests fail or `make repo-check` reports errors.

## Definition Of Done
- All code implemented, tested, formatted, and linted.
- `make check` exits 0 with `repo-check: ok`.
- Documentation, ADRs, and configuration files are current.

## Report Format
- Commits or files created/modified.
- Verification command output (what passed and what was not run).
- Any open risks or blockers.
