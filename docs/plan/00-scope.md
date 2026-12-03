# 00 — Scope

## Product definition

Metis is a compact, server-rendered workspace for individuals and small product/engineering teams: long-form pages composed of blocks, lightweight databases embedded in those pages, threaded comments, and an inbox that turns mentions, replies, and access requests into a single review queue. It runs both as a **standalone Wails v3 desktop application** (completely in-process with **no listening port**, zero backend sharing server, and zero SMTP dependency) and as a **self-hosted multi-user sharing server** for teams of roughly 5–100 people running the **exact same Go codebase** anywhere (bare binary, `.deb`/`.rpm` package, or Docker Compose). One Go codebase, one SQLite file, and a blob directory constitute a complete deployment.

## Who it is for

| Segment | Size | Primary job | Why Metis fits |
|---|---|---|---|
| Product/engineering teams | 5–100 | Write specs, track decisions, review work | Pages and databases share one editor; comments anchor to blocks |
| Founders and technical leads | 2–20 | Keep decisions and roadmap in one place | Single-binary deployment, no integration tax |
| Editorial/design teams | 3–30 | Long-form documents with review cycles | Serif reading surface, compact chrome, comment threads |
| Self-hosted/regulated teams | 10–250 | Own their data, no SaaS dependency | SQLite + files on disk, exportable; no external services except an SMTP relay for account email |

## The v1 promise

A new member can complete this path on day one without documentation:

1. **Workspace** — sign in, land on Home, see recently visited pages, assigned tasks, and favorites `[wf: home]`.
2. **Page** — create a page from the sidebar, give it a title, and see it appear in the workspace Pages tree (or Private space) `[wf: sidebar]`.
3. **Blocks** — write paragraphs, headings, to-dos, callouts, and code; insert anything from the `/` menu or the add-block row `[wf: slash menu]`.
4. **Database** — embed a collection in the page, switch between Table, Board, and List, filter, sort, and edit cells inline `[wf: task tracker]`.
5. **Comments** — open the drawer, reply to a block-anchored thread, resolve it, and jump to a page that links back `[wf: comment drawer]`.
6. **Sharing** — invite a teammate at a specific access level, change general access, copy the page link, or publish a read-only public copy `[wf: share modal]`.
7. **Search** — press ⌘K, filter by scope (all/title), type, recency, or author, and open a result with the keyboard `[wf: quick find]`.
8. **Inbox** — review mentions, replies, and access requests; approve or decline a request without leaving the inbox `[wf: inbox]`.

## Personas

| Persona | Representative | Goals | Frustrations Metis must avoid | Key surfaces |
|---|---|---|---|---|
| **Author** | Maya, product engineer | Draft a spec quickly, embed the task database, get review, publish | Slow editor, layout jumps, losing text on a bad connection | Page editor, slash menu, region lease, share/publish |
| **Reviewer / teammate** | Leo, staff engineer | Read without noise, comment on the exact block, see what changed | Hunting for context, comment threads detached from content | Comment drawer, backlinks, inbox, presence |
| **Workspace admin** | Elena, engineering lead | Control access, keep workspace pages tidy, answer access requests | Permission ambiguity, silent over-sharing, orphaned content | Share modal, general access, inbox requests, settings |
| **Occasional reader** | Sam, adjacent team | Open a link, read, request edit access | Being forced into a full account or a dead end | Public page, access request, inbox approval |

## Product principles

| Principle | What it means | What it forbids |
|---|---|---|
| **Editorial** | Serif for reading (Newsreader), sans for chrome (Inter), mono for code; one accent (`#C25934`); warm paper canvas; rules over boxes `[wf: design tokens]` | Dashboard cards, gradients, badges for decoration, more than one accent hue |
| **Compact** | 12.5px chrome, 224px sidebar, 26px nav rows, 30px table rows, 38px top bar; tight density is a post-v1 option `[wf: workspace footer]` | Generous whitespace that costs a screenful; nested chrome |
| **Calm** | Motion ≤160ms, no spinners for sub-200ms work, toasts instead of modals, one primary action per surface | Confetti, progress theatrics, modal stacks, auto-playing media |
| **Keyboard-first** | ⌘K opens Quick Find; `/` inserts; ↑↓ navigates; Enter opens; Esc dismisses `[wf: quick find]` | Mouse-only flows; focus traps without an escape |
| **Local-feeling editing** | Edits paint immediately, save in the background, confirm with a version pill `[wf: page meta]` | Save buttons; blocking the caret on the network |
| **Server-authoritative** | The server orders structural writes, owns versions and permissions, and can always reconstruct truth | Client-side merge that the server cannot audit; hidden divergence |
| **Quiet by default** | Presence is an avatar stack and a lease pill; notifications are batched into Inbox, not interrupts `[wf: topbar]` | Cursor trails, typing indicators per keystroke, OS notifications in v1 |

## Non-goals for v1

| Not in v1 | Rationale | Revisit when |
|---|---|---|
| Native mobile apps (iOS/Android) | Editing model and review flow are desktop-first; a phone build doubles surface area | After v1 export and read-only web usage show demand |
| Desktop-to-server durable offline sync outbox | Standalone zero-port Wails v3 desktop mode ships in v1 (ADR-025), but multi-device offline sync against a remote sharing server adds conflict/outbox complexity | After v1 standalone and server sync semantics are proven |
| Public REST/GraphQL API, API tokens, and webhooks | No external contract to version yet; every endpoint would become permanent | After the internal transaction format is stable for two releases |
| AI features (summaries, drafting, Q&A) | Not required by any screen; adds cost, latency, and a data-processing surface | After explicit opt-in and retention policy exist |
| Email notifications, digests, calendars, or meeting notes | Transactional email is limited to verification, reset, and invites; Inbox owns notification triage | Never in the core editor; integrations can come later |
| Automations, formulas, and workflow rules | The database is a lightweight tracker, not a rules engine; deferred to v2 | When saved views and filters have real usage data |
| Real-time co-editing (CRDT/OT) | v1 guarantees no silent overwrite via 15s single-writer region leases `[wf: page editor]`; structural writes are server-ordered | v2, once lease conflict data justifies the complexity |
| Live cursors, selections, and per-keystroke typing indicators | Presence is intentionally coarse `[wf: topbar]` | Alongside CRDT |
| Guest accounts and cross-workspace collaboration | Sharing is workspace-scoped plus link/public read; guests are deferred to v2 with the model flag off | When external review is a top request |
| Custom domains, SSO/SAML, SCIM | Admin surface is workspace roles only | Enterprise tier |
| Billing, plans, usage metering | Deployment is self-hosted/single-tenant in v1 | Commercial packaging |
| Version history UI and diff/restore | Versions are retained for conflict recovery; no browsing UI `[wf: page meta]` | After conflict telemetry |
| Forms, whiteboards, slides, wikis-as-products | One content primitive (blocks) is the bet | Not planned |
| Plugin/extension marketplace | No stable extension contract | After public API |

## Release shape

| Slice | Contents | Exit criterion |
|---|---|---|
| **M1 — internal** | Workspace, auth, pages, blocks, code/callout/to-do, Quick Find, comments | A team writes and reviews a real spec for one week without data loss |
| **M2 — private beta** | Collections and three views, sharing and inherited access, Inbox, publish | 10 workspaces complete the v1 promise unaided; permission matrix passes |
| **GA** | Files, offline read + transient retry, export, admin settings, accessibility audit | SC-1 through SC-10 met; restore drill and WCAG audit signed off |

## External dependencies and constraints

| Dependency | Required? | Constraint |
|---|---|---|
| Transactional email | Server mode only | Invites, verification, password reset in sharing-server mode; not required in standalone mode; no content notifications in v1 |
| Blob storage | Local disk by default | S3-compatible backend is optional; backups must pair blob manifest with the DB snapshot |
| Fonts | Self-hosted | Newsreader, Inter, JetBrains Mono served from the binary; no third-party font CDN in production |
| Reverse proxy / TLS | Server mode only | Terminates TLS, sets HSTS in sharing-server mode (included as an optional Caddy profile in Docker Compose); standalone Wails desktop opens no port at all |
| External identity provider | No | Local accounts only in v1; SSO is a later tier |
| Analytics | No | First-party, privacy-preserving counters only; no third-party SDK in the page |

## Scope by surface

| Surface | In v1 | Deliberately not in v1 |
|---|---|---|
| **Home** | Greeting, recently visited, my tasks (checklist + table), favorites, one editorial callout `[wf: home]` | Widgets, configurable dashboards, charts, activity feed |
| **Sidebar** | Quick Find, Inbox, Home, Favorites, Pages, Private, workspace switcher, theme (density is post-v1) `[wf: sidebar]` | Drag-reorder of the whole sidebar, custom sections, per-user sidebar layouts |
| **Page editor** | Title, block stack, slash menu, to-dos, callouts, code, tables, embedded collections, page meta, presence `[wf: page editor]` | Synced blocks, transclusion, columns, embeds from other products, footnotes, formulas |
| **Database** | One collection type, property types title/text/number/select/status/date/person/checkbox, Table/Board/List, filter, sort, saved views, row detail `[wf: task tracker]` | Relations/rollups, formulas, timeline/calendar/gallery views, automations, charts (all v2/deferred) |
| **Comments** | Block-anchored threads, replies, resolve/reopen, backlinks `[wf: comment drawer]` | Inline text-range comments, reactions, attachments, guest commenters |
| **Inbox** | Mentions, replies, access requests, system notices, filters, preview, approve/decline `[wf: inbox]` | Email notifications, push notifications, per-page mute rules, digest scheduling |
| **Search** | FTS over titles/blocks/paths, filter dimensions, recent, keyboard navigation `[wf: quick find]` | Saved searches, semantic search, cross-workspace search, search analytics UI |
| **Sharing** | Four levels, invites, inherited rows, general access, copy link, publish, indexing; only page Full and workspace owner/admin can share `[wf: share modal]` | Page Edit sharing, domain allowlists, custom domains, per-block sharing |
| **Admin** | Workspace name/slug/timezone, members and roles, export/import, delete `[wf: workspace footer]` | Billing, audit UI, SCIM, data residency, per-page retention policies |

## Assumptions

| # | Assumption | Impact if wrong |
|---|---|---|
| A1 | One shared Go codebase builds both `cmd/metis-desktop` (Wails v3 standalone app, zero TCP port, in-process `http.Handler` + native events) and `cmd/metis` (`CGO_ENABLED=0` sharing server for browsers/Docker); native mobile apps remain out of v1 | Separating desktop and server codebases would create drift; keeping both over one `http.Handler` avoids duplication |
| A2 | Authentication is email + password with verification; invites are email links (superseded in hosted `ModeServer` by OIDC-only auth per ADR-031) | Magic-link or SSO-only auth changes onboarding and the invite flow |
| A3 | A workspace is addressed by subdomain, with a path fallback for single-domain installs | A shared host changes cookie scoping and every canonical URL |
| A4 | Reference workspace is ≤250 members, 10k pages, 1M blocks, 50 concurrent editors | Larger workspaces force sharding or a different storage engine before launch |
| A5 | English-only at launch, with externalized strings and logical CSS properties | A second locale at launch adds translation and QA to every screen |
| A6 | Collections are both standalone pages and embedded blocks, backed by one record | Embed-only would simplify URLs; page-only would simplify permissions |
| A7 | Files are capped at 25 MiB and stored beside SQLite, not inside it | Larger media forces streaming uploads and a different backup pairing |
| A8 | Version history exists in storage but has no browsing UI | A restore UI adds diffing, retention rules, and a new permission surface |
| A9 | Workspaces use a unified flat Pages hierarchy (teamspaces removed in Migration `0006` per ADR-033); page trees provide depth | Adding intermediate containers would reintroduce nested inheritance and extra sidebar routing |
| A10 | Notifications are in-app only; no email digests or OS push. Transactional email covers verification, password reset, and workspace invites | Email notifications add deliverability, unsubscribe, and template work |
| A11 | One workspace per deployment is the default, multi-workspace supported but not optimized | True multi-tenant hosting changes isolation, backups, and noisy-neighbor limits |
| A12 | Deleting content is reversible for 30 days, then purged | A shorter window raises data-loss risk; a longer one raises storage and legal exposure |

## Risks

| Risk | Likelihood | Impact | Mitigation |
|---|---|---|---|
| Region leases feel restrictive to fast typists | Medium | High | 15s TTL with instant renewal, clear pill copy, takeover only after expiry plus 3s grace (never while live), telemetry on lease denials |
| SQLite write contention under 50 editors | Medium | High | Single writer, short transactions, WAL, batched structural writes, per-page version checks; benchmark at 250-editor / 1,000-rps load headroom |
| Single-node deployment becomes a ceiling | Medium | Medium | Document the ceiling, ship export/restore, keep storage behind an interface; no premature distribution |
| Publish leaks content or metadata | Low | Severe | Separate public renderer with an allowlist, no member data, no comments, automated permission matrix, immediate unpublish |
| Scope drifts into real-time co-editing | High | High | Lease model is the v1 contract; CRDT is explicitly v2 and gated on conflict telemetry |
| Block schema changes break old pages | Medium | Medium | Versioned block `props`, forward-only migrations, renderer tolerates unknown types as read-only JSON |
| Compact typography hurts accessibility | Medium | Medium | WCAG 2.2 AA contrast checks, rem-based zoom to 200%, theme options, no fixed-height text clipping |

## Success criteria (testable)

| ID | Criterion | Measurement |
|---|---|---|
| SC-1 | A new member publishes a page with an embedded database and a resolved comment thread in **≤10 minutes**, unaided | Moderated first-run test, n≥8, median time |
| SC-2 | Quick Find returns results at **p95 ≤30ms** with 100k blocks indexed | Load test, 1M queries, production-shaped corpus |
| SC-3 | Two editors on one paragraph produce **zero silent overwrites** across 200 forced overlaps | Automated two-client lease test; every conflict surfaces a toast |
| SC-4 | A revoked permission blocks the next request within **5s** | Integration test: revoke → request → 403 |
| SC-5 | Restore from backup meets **RPO ≤15 min / RTO ≤60 min** | Quarterly restore drill with DB + blobs |
| SC-6 | Every v1 flow is operable **keyboard-only** and passes WCAG 2.2 AA | Alfa + manual audit, zero WCAG 2.2 A/AA failures, documented exceptions |
| SC-7 | Page first paint **p95 ≤1.2s** on a 4G/4× CPU throttle; keystroke paint **≤50ms** | Lighthouse CI + interaction benchmark |
| SC-8 | **≥70%** of weekly active members use ⌘K or `/` at least once per week | Product telemetry, 4-week window |
| SC-9 | Share and publish never leak unshared content: **0** unauthorized fetches in a 500-case permission matrix | Automated authorization suite |
| SC-10 | A workspace of 10k pages / 1M blocks stays within **2 vCPU / 4GB** at 50 concurrent editors | Soak test, 8h |

## Open questions

1. Is a native desktop shell in v1, or strictly the browser client? (Resolved in ADR-025: zero-port Wails v3 standalone desktop shell `cmd/metis-desktop` ships in v1 over the shared codebase; multi-device remote sync outbox deferred to v2.)
2. Do guests outside the workspace ever get accounts in v1, or only share links and public pages?
3. Is the embedded "Task Tracker" a first-class database page or always an embedded block? (Assumption: both, one collection object.)
4. Is version history a v1 user-facing feature or storage-only? (Assumption: storage-only.)
5. Which deployment mode is canonical: one workspace per host, or many workspaces per host?
6. Does v1 need data residency controls, or is "self-hosted" the answer?
