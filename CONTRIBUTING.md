# Contributing to Metis

Thank you for contributing to Metis! Please follow these guidelines so changes stay reviewable, reproducible, and aligned with the plan.

## Prerequisites
- Go 1.27+ (pinned in [go.mod](go.mod))
- Wails v3 CLI (for desktop builds in `cmd/metis-desktop`)
- Docker & Docker Compose (for containerized sharing-server verification)

## Setup & Local Gate
1. Copy `.env.example` to `metis.env` (or `.env` for Docker Compose) when running locally.
2. Run `make check` before opening or updating a pull request. It runs `fmt-check`, `lint`, `test`, and `repo-check` in order — the same gate CI runs.
3. All standardized actions must be invoked through `Makefile` targets (`make help` lists every target).

## Commit & Merge Rules
- Branch per phase or vertical slice from `main`; merge `main` in rather than rebasing shared history.
- Use clear, changelog-style commit subjects (no WIP, fixup, type prefixes, or attribution trailers).
- Pull requests use **merge commits** to preserve history-as-changelog.
- Update relevant documentation and ADRs in the same change as code or configuration updates.

## Review Expectations
- All CI checks (`make check` and `make build-server`) must pass before merge.
- Changes to ACLs, authentication, routes, or migrations require an explicit security review.
- Keep diffs focused on the task; avoid drive-by refactors.

## Forgejo & GitHub Flow
- Primary development and CI/nightly/release-candidate workflows run on Forgejo (`git.packden.us/crueber/metis`), managed via `tea`.
- The GitHub repository (`github.com/crueber/metis`, managed via `gh`) is a public release mirror; do not open direct human changes there.

## Architecture Decision Records (ADRs)
- Architectural decisions are recorded under `docs/DECISIONS/` and indexed in [docs/plan/13-decisions.md](docs/plan/13-decisions.md).
- Propose new architectural changes with an ADR before diverging from the plan.
