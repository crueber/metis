# Metis — plan

The end-to-end plan for building Metis: what it is, what it must do, how it looks, how it
is built, and how it ships.

## Status

| Phase | Documents | State |
|---|---|---|
| Define | 00 scope, 01 requirements | complete |
| Design | 02 IA, 03 screens, 04 design system | complete |
| Engineer | 05 architecture, 06 data model, 07 API and sync | complete |
| Assure | 08 permissions, 09 editor, 10 quality | complete |
| Deliver | 11 delivery, 12 operations, 13 decisions | complete |

## Reading paths

**Product / design review:** 00 → 01 → 02 → 03 → 04.

**Engineering kickoff:** 00 → 01 → 02 → 05 → 06 → 07 → 08 → 09 → 10.

**Delivery planning:** 01 → 11 → 12 → 13.

## Documents

| # | Document | Answers |
|---|---|---|
| 00 | [Scope](00-scope.md) | What are we building, for whom, and what is out? |
| 01 | [Requirements](01-requirements.md) | What must it do, with testable acceptance criteria? |
| 02 | [Information architecture](02-information-architecture.md) | What are the objects and how do users navigate them? |
| 03 | [Screen specifications](03-screen-specifications.md) | What exactly is on each screen and how does it behave? |
| 04 | [Design system](04-design-system.md) | What are the tokens, components and rules? |
| 05 | [Architecture](05-architecture.md) | How is the Go application structured and deployed? |
| 06 | [Data model](06-data-model.md) | How is content stored, ordered and versioned? |
| 07 | [API and sync](07-api-and-sync.md) | What are the routes, edit protocol, realtime and offline rules? |
| 08 | [Permissions and security](08-permissions-and-security.md) | Who can do what, and how is it enforced? |
| 09 | [Editor](09-editor.md) | How does editing work, down to caret and IME? |
| 10 | [Quality](10-quality.md) | How is it tested, measured and kept accessible? |
| 11 | [Delivery](11-delivery.md) | What ships in which phase, and what proves it? |
| 12 | [Operations](12-operations.md) | How is it run, backed up and observed? |
| 13 | [Decisions](13-decisions.md) | Why were the consequential choices made? |
| 14 | [Pre-GA scale architecture](14-pre-ga-scale-architecture.md) | Dual-mode SQLite / Postgres + Valkey 8 + RustFS rollout (ADR-034) |
| 15 | [UI design review](15-ui-design-review.md) | Critique, skinnable token contract, and [redesign prototypes](prototypes/index.html) |
| 16 | [UI density design](16-ui-density-design.md) | 4-tier density token ladder (`tight`–`spacious`) and [interactive density preview](prototypes/density-round.html) |

## Wireframes

`wireframes/` contains the interactive HTML prototype and its rendered states:

| Image | State |
|---|---|
| [01-page-editor.png](wireframes/01-page-editor.png) | Page editor, comments drawer, database table view |
| [02-home.png](wireframes/02-home.png) | Home dashboard |
| [03-inbox.png](wireframes/03-inbox.png) | Inbox with access request and activity |
| [04-page-dark.png](wireframes/04-page-dark.png) | Page editor, warm dark theme |
| [05-board-view.png](wireframes/05-board-view.png) | Database board view |
| [06-list-view.png](wireframes/06-list-view.png) | Database list view |

The HTML file is the authoritative source for layout, copy and interaction. Screenshots
are generated from it and are illustrative, not pixel contracts.

## Conventions

- Requirement IDs: `FR-###` functional, `NFR-###` non-functional.
- Priorities: **P0** required for v1, **P1** important, **P2** later.
- Every claim about behaviour is either **decided**, **assumption**, or an **open question**.
- Diagrams are Mermaid and render in GFM.
