# Contributing to Metis

Thank you for contributing to Metis! Please follow these guidelines so changes stay reviewable, reproducible, and aligned with the plan.

## Prerequisites
- Go 1.27+ (pinned in [go.mod](go.mod))
- Wails v3 CLI (for desktop builds in `cmd/metis-desktop`)
- Node 20 (pinned in `.nvmrc`) for the Playwright suite in `e2e/`
- Docker & Docker Compose (for containerized sharing-server verification)

## Setup & Local Gate
1. Copy `.env.example` to `metis.env` (or `.env` for Docker Compose) when running locally.
2. Run `make check` before opening or updating a pull request. It is the gate: `fmt-check`, `assets-check`, `lint`, `cover-check`, and `repo-check`, in that order.
3. CI also runs `make cover-check` (tests plus the ADR-029 coverage floors) along with `build-server`, `build-desktop`, `install-smoke`, `e2e`, and `security`. Run `make cover-check` yourself when changing Go packages.
4. All standardized actions must be invoked through `Makefile` targets (`make help` lists every target).

## Commit & Merge Rules
- Branch per phase or vertical slice from `main`; merge `main` in rather than rebasing shared history.
- Conventional-commit prefixes are allowed (`feat:`, `fix:`, `docs:`, …), with a changelog-style subject and no WIP, fixup, or attribution trailers.
- The sole maintainer may commit directly to `main`. Other contributors use pull requests, and pull requests use **merge commits** to preserve history-as-changelog — no squash or rebase merges.
- Branch protection requires the five CI jobs: `check`, `race`, `security`, `build-desktop`, and `e2e`.
- Update relevant documentation and ADRs in the same change as code or configuration updates.

## Review Expectations
- All five CI jobs must pass before merge.
- Changes to ACLs, authentication, routes, or migrations require an explicit security review.
- Keep diffs focused on the task; avoid drive-by refactors.

## Forgejo & GitHub Flow
- Primary development and CI/nightly/release-candidate workflows run on Forgejo (`git.packden.us/crueber/metis`), managed via `tea`.
- The GitHub repository (`github.com/crueber/metis`, managed via `gh`) is a public release mirror; do not open direct human changes there.

## Architecture Decision Records (ADRs)
- Architectural decisions are recorded under `docs/DECISIONS/` and indexed in [docs/plan/13-decisions.md](docs/plan/13-decisions.md).
- Propose new architectural changes with an ADR before diverging from the plan.
