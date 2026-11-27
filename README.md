# Metis

A workspace product: pages made of blocks, databases with multiple views, comments,
sharing and an inbox. Written in Go, server-rendered, hosted on the web. A desktop shell
(Go + Wails) is planned over the same web application.

**Status:** planning. No implementation yet.

## Clean room

This repository is a clean-room design. It contains no third-party source code, assets,
copy or competitor documentation, and it describes no other product. Everything here is
derived from the wireframes in `docs/plan/wireframes/` and from first-principles
engineering decisions recorded in the plan. Third-party dependency names (Go modules,
Postgres, Wails, browsers) are references to tools we use, not to products we studied.

## Read the plan

Start at [docs/plan/README.md](docs/plan/README.md).

- [Scope](docs/plan/00-scope.md) — what the product is, who it serves, what v1 excludes
- [Requirements](docs/plan/01-requirements.md) — functional and non-functional requirements
- [Information architecture](docs/plan/02-information-architecture.md) — objects, hierarchy, URLs
- [Screen specifications](docs/plan/03-screen-specifications.md) — every screen, with wireframes
- [Design system](docs/plan/04-design-system.md) — tokens, components, density, accessibility
- [Architecture](docs/plan/05-architecture.md) — Go stack, rendering, deployment
- [Data model](docs/plan/06-data-model.md) — schema, block tree, ordering, revisions
- [API and sync](docs/plan/07-api-and-sync.md) — routes, edit protocol, realtime, offline
- [Permissions and security](docs/plan/08-permissions-and-security.md)
- [Editor](docs/plan/09-editor.md) — block model and editing semantics
- [Quality](docs/plan/10-quality.md) — testing, performance, accessibility
- [Delivery](docs/plan/11-delivery.md) — phases, gates, estimates
- [Operations](docs/plan/12-operations.md) — deploy, backup, observability
- [Decisions](docs/plan/13-decisions.md) — decision log

## Wireframes

`docs/plan/wireframes/` holds the interactive HTML wireframe and rendered screenshots of
the page editor, home, inbox, dark theme, board view and list view. The HTML is the
authoritative visual source; it is a prototype, not production code.

## Repository layout

```
docs/plan/            product and engineering plan
docs/plan/wireframes/ interactive wireframe and screenshots
```

Application code will be added under `cmd/` and `internal/` when implementation starts.
