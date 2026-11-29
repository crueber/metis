# 11 — Delivery

Executable plan for v1. Phases are sequential value slices: each ends in a deployable staging build, a scripted demo, and a hard acceptance gate. Estimates are **person-weeks (pw)** of focused effort, excluding holidays and review latency. `1 pw = 5 working days`.

## 1. Delivery model

| Input | Assumption |
|---|---|
| Team | 2 backend Go, 1 frontend/SSR+islands, 0.5 designer, 0.5 QA, 0.25 ops |
| Effort | **39.5 pw** total across D0–D6 (+0.5 pw for the SMTP mailer), plus 15% contingency held by the eng manager |
| Calendar | **≈20 weeks** from D0 start to GA, with D3 and D4 overlapping |
| Cadence | One phase in flight; scope frozen at phase start; new work goes to the cut list or next phase |
| Deployability | Every phase ships to staging behind flags; `main` is always migratable and restorable |
| Definition of "done" | Acceptance gate green on the exact commit, demo recorded, runbook updated |

Effort counts planned feature work. Reviews, on-call, unplanned defects, and P1 stretch draw on the 15% contingency and the remaining team capacity; they are not additive to the phase totals.

**Scope delta from the final reconciliation:** D0 gains the SMTP mailer (+0.5 pw, total 39.5); D1 absorbs the settings shell and account sections at no estimate change (it replaces the standalone members page); D2 states the five-level indent cap; D4 and every search gate now use the **100k-block** benchmark corpus. Row detail (FR-047), inbox cursor pagination (FR-068), and publish/indexing (FR-084–086) remain P1 stretch.

```mermaid
flowchart LR
  D0["D0 Skeleton<br/>3.5 pw"] --> D1["D1 Shell<br/>5 pw"] --> D2["D2 Editor<br/>8 pw"]
  D2 --> D3["D3 Collections<br/>5 pw"]
  D2 --> D4["D4 Review<br/>5 pw"]
  D3 --> D5["D5 Sharing<br/>7 pw"]
  D4 --> D5 --> D6["D6 Launch<br/>6 pw"]
```

## 2. Phases

### D0 — Repo baseline, dual-mode walking skeleton, and identity

| Field | Detail |
|---|---|
| Goal | A harnessed repository (`make check` & `make repo-check` green on Forgejo + GitHub workflows) whose shared Go codebase builds both `cmd/metis-desktop` (Wails v3 standalone app running 100% in-process with **no listening port** and zero external backend) and `cmd/metis` (`CGO_ENABLED=0` sharing server & CLI with auth, backups, and health). |
| Scope (P0) | FR-089, FR-091, FR-094, FR-095 |
| Deliverables | Full `REPO-BASELINE.md` tree (`LICENSE` MIT, `CODE_OF_CONDUCT.md`, `AGENTS.md`, `CONTRIBUTING.md`, `SECURITY.md`, `CHANGELOG.md`, `NOTICE`, `.env.example`, `.editorconfig`, `.gitattributes`, `.dockerignore`, `docs/{ARCHITECTURE,OPERATIONS,DECISIONS/0001-*.md}`, `Makefile` sole entry point, `scripts/check-repo.sh`, `scripts/release.sh`, `.forgejo/workflows/{ci,nightly,release,publish-github}.yml`, `.github/workflows/{ci,nightly,release,docker-image}.yml`, PR/issue templates, `CODEOWNERS`, `dependabot.yml`); `Dockerfile`, `compose.yaml` (sharing server + optional `caddy` TLS & `mailpit` dev-mail profiles), `deploy/nfpm.yaml`, systemd unit + Caddy/nginx proxy configs; `cmd/metis` (`serve`, `migrate`, `backup`, `restore`, `doctor`, `user`) + `cmd/metis-desktop` (Wails v3.1.0 wiring `internal/server.Handler` into `AssetOptions.Handler` + in-process event bus with **zero TCP port**); config precedence and redacted dump; numbered migrations + checksum ledger; UUIDv7; slog JSON + RED metrics + `/healthz`/`/readyz`; argon2id; signup/verify/login/logout; reset tokens; session cookie + CSRF; login/reset/invite rate limits; SMTP mailer + verification/reset/invite templates, console/no-op mailer in dev & standalone (production server mode refuses to start unconfigured) |
| Acceptance gate | `make check` (`fmt-check`, `lint`, `test`, `repo-check`) green; `docker compose config` valid. Standalone desktop smoke: `cmd/metis-desktop` boots on a fresh data dir via Wails v3 `AssetOptions.Handler` with **zero listening TCP ports** and zero SMTP/backend dependency, rendering the authenticated shell in-process. Server smoke: `cmd/metis` migrate → serve → signup → verify (console mailer) → login → logout. Cookie is `__Host-metis_session` with `Secure; HttpOnly; SameSite=Lax`. Used or expired reset token returns 410. 11th failed sign-in in a minute returns 429 + `Retry-After`. Verification and reset mail render from the console mailer with working links; the invite template renders a signed token (acceptance is D5). `go test -race ./...` green; backup produces a snapshot that `doctor --verify` accepts. |
| Depends on | — |
| Estimate | **3.5 pw** |
| Stretch (P1) | FR-093 sign-out-all-devices |
| Demo | Run `make check`; start standalone with zero config; start server mode on a fresh data dir, create an account, reset a password, show audit rows and a verified backup. |

### D1 — Workspace shell and navigation

| Field | Detail |
|---|---|
| Goal | A member can create a workspace, navigate teamspaces and pages, and land on a populated Home. |
| Scope (P0) | FR-001, FR-002, FR-003, FR-004, FR-005, FR-006, FR-008, FR-013, FR-014, FR-015, FR-092 |
| Deliverables | Workspace creation + owner membership; teamspace CRUD with default role; private space; 224px sidebar with persisted collapse; breadcrumbs; page create/rename with slug alias and 301; favorites in sidebar and Home; Home recents + my-tasks shell; settings shell (`/settings` → `/settings/account`: account and password; session list is the FR-093 stretch) with members/roles, workspace, and teamspaces sections (03 §10); workspace switcher; 900px sidebar overlay with Esc |
| Acceptance gate | FR-001–006, 008, 013–015, 092 acceptance criteria pass. Rename updates sidebar, breadcrumb, and `<title>` after save; pre-rename URL 301s. Collapse and favorite state survive reload. A Member gets 403 on `/settings/members`. Page render issues ≤6 SQL queries and no per-block queries. |
| Depends on | D0 |
| Estimate | **5 pw** |
| Stretch (P1) | FR-007 history + scroll restoration; FR-009 pinned pages; FR-010 theme toggle; FR-012 responsive sidebar |
| Demo | Create a workspace, two teamspaces, nest pages three deep, rename one and open the old URL, favorite a page, reload, show both. |

### D2 — Editor and write protocol

| Field | Detail |
|---|---|
| Goal | One or two people can write, restructure, and save a page without silent overwrite. |
| Scope (P0) | FR-017, FR-018, FR-019, FR-020, FR-022, FR-023, FR-024, FR-025, FR-027, FR-029, FR-030, FR-031, FR-033, FR-035, FR-036, FR-037, FR-102, FR-103 |
| Deliverables | Block registry (paragraph, heading, todo, callout, code, divider, static table); rich-text spans with bold/italic/strike/code/link/mention; markdown input rules; slash menu; block handles, drag + Alt+Arrow move; split/merge/indent (5 levels, 0–4)/delete/restore; server op batches with idempotency and monotonic page version; 15s leases + heartbeat + pill; paste sanitizer; local undo/redo; version pill `v{n} · synced/saving`; mention notification rows |
| Acceptance gate | SC-3: 200 forced overlaps produce zero silent overwrites, one winner, one toast. Split→merge restores text exactly; delete→⌘Z restores the same index; a keyboard move emits one structural transaction; a sixth indent is rejected with a toast and writes no row. Replaying a batch commits once and returns the stored body. Pasting a script-bearing fragment inserts text only. Lease pill changes no line count. Page version never regresses. |
| Depends on | D1 |
| Estimate | **8 pw** |
| Stretch (P1) | FR-016 subpages; FR-021 indent/cap UX; FR-026 callout tones; FR-028 text/block/format undo (property/comment deferred); FR-032 page link picker; FR-034 selection toolbar |
| Demo | Two browsers on one paragraph: B sees "Maya is editing"; A types; forced lease race yields one winner and a conflict toast; reload preserves order and version. |

### D3 — Collections and views

| Field | Detail |
|---|---|
| Goal | A page can host a structured tracker that is usable as a table, board, and list. |
| Scope (P0) | FR-038, FR-039, FR-040, FR-041, FR-042, FR-043, FR-044, FR-045, FR-046 |
| Deliverables | Collection page + embed block sharing one record; 8 property types (title, text, select, status, person, date, number, checkbox); SSR table/board/list; view tabs with per-member last view; filter cycle All/Active/Done; sort with stable ID tiebreak; inline cell edit; row creation with `MET-###`; sort projections (`sort_text`, `sort_num`, `sort_ts`) |
| Acceptance gate | FR-038–046 pass. Embedded and standalone render the same rows and views. Each property type round-trips and rejects invalid input at the cell boundary. Board columns match options with counts; empty column reads "No items". Two concurrent row creations get distinct sequential IDs. Filtering mutates no data; sort is deterministic across reloads; the six hottest queries use indexes. |
| Depends on | D2 |
| Estimate | **5 pw** |
| Stretch (P1) | FR-047 row detail (canonical full page; side panel is an enhancement); FR-048 saved views; FR-049 board drag; FR-050 property CRUD |
| Demo | Create a tracker, add 20 rows, switch Table→Board→List, filter Active, sort by status, reload and land on the same view. |

### D4 — Comments, backlinks, and search

| Field | Detail |
|---|---|
| Goal | Readers can discuss an exact block and find any page or block from the keyboard. |
| Scope (P0) | FR-051, FR-052, FR-053, FR-054, FR-055, FR-056, FR-057, FR-069, FR-070, FR-071, FR-072, FR-074, FR-076 |
| Deliverables | Threads anchored to page or block; flat chronological comments; resolve/reopen; top-bar open count; backlink index + drawer tab with snippets; FTS5 `block_fts`/`page_fts` written in the content transaction; Quick Find dialog with chips, highlight, wrap, Esc; ACL-filtered results; `/search` fallback page |
| Acceptance gate | A thread survives block reordering and reads `Anchored on block {id}`. Resolve decrements the top-bar count; an empty reply is rejected. Backlinks match the filtered set. A term only in body text returns its page with a snippet; private pages are absent for other members. ⌘K → ↑/↓ → Enter opens a result with no pointer. FTS p95 ≤30 ms at 100k blocks; index freshness ≤2 s. |
| Depends on | D2 |
| Estimate | **5 pw** |
| Stretch (P1) | FR-058 comment edit/delete; FR-073 Recent group; FR-075 `/search` pagination and URL replay |
| Demo | Comment on a block, move the block, show the thread still anchored; resolve it; open ⌘K, search a body-only term, open with Enter; show a private page absent for the second user. |

### D5 — Sharing, access, files, and inbox

| Field | Detail |
|---|---|
| Goal | Access is explicit and revocable; requests, invites, and files flow without leaving the app. |
| Scope (P0) | FR-059, FR-060, FR-061, FR-062, FR-063, FR-064, FR-065, FR-066, FR-067, FR-077, FR-078, FR-079, FR-080, FR-081, FR-082, FR-087, FR-088, FR-090, FR-098 |
| Deliverables | Four levels (Full/Edit/Comment/View) with capability expansion; invite by person or email; people list; read-only inherited rows; general access; copy link; `acl_epoch` bump + 5s cache invalidation; request-access flow; two-pane Inbox with All/Unread/Mentions, mark-all-read, per-item read, preview cards, deep link to block; approve/decline exactly once; invite acceptance; permission-checked file upload/serve (25 MiB) |
| Acceptance gate | 500-case share/publish matrix yields zero unauthorized fetches (publish cases run when FR-084–086 are enabled). Each level permits exactly its capability set. Invite → accept lands on the invited page at the granted level, not Home. Inherited row links to the teamspace dialog and cannot exceed it. Revocation blocks the next request within 5s. Approval grants the requested level, marks read, and notifies once. Badge refreshes across clients within 5s (2s polling in D5; WS push replaces it in D6). A file URL without a session returns 403; an oversized upload leaves no partial file. |
| Depends on | D2, D4 |
| Estimate | **7 pw** |
| Stretch (P1) | FR-068 inbox cursor pagination (50/page "Load more"); FR-083 expiring share links; FR-084–086 publish + indexing + unpublish |
| Demo | Invite an email, accept in a private window, show the inherited read-only row; request access as a member, approve in Inbox, page opens; copy a file URL into a logged-out window → 403. |

### D6 — Realtime, hardening, and launch

| Field | Detail |
|---|---|
| Goal | Multi-client state is honest, the product passes its audits, and it can be run and restored. |
| Scope (P0) | FR-104, FR-105, FR-108 |
| Deliverables | WS tickets + hub + Wails v3 in-process event bus adapter (zero port in desktop); `inv` frames and `resync`; page presence + avatar stack; lease frames; stale-client "Updated elsewhere · Reload" with buffer preserved; four sync states (`synced/saving/offline/conflict`) with `aria-live`; browser offline read-only + 5-minute transient retry (no service worker); CSP/Trusted Types; security review fixes; accessibility remediation; performance tuning; off-host backup shipping; restore drill; N→N+1 upgrade and N−1 rollback rehearsal; finalized `Dockerfile`, `compose.yaml` end-to-end sharing server verification, `make release` multi-arch Wails desktop standalone bundles + server `.tar.gz`/`.deb`/`.rpm` packages + `SHA256SUMS`, Forgejo + GitHub release workflow verification |
| Acceptance gate | Presence adds ≤5s and removes ≤10s. Invalidation fanout p95 ≤150ms. All four pill states are reachable in a harness and announced. CSP has no `unsafe-inline`; Trusted Types enforced. WCAG 2.2 AA audit has zero critical/serious issues and 10 keyboard paths pass. Budgets hold at the 250-editor / 1,000-rps headroom on 2 vCPU / 4 GB. Off-host backup + quarterly restore drill meets RPO ≤15 min / RTO ≤60 min and is signed. Upgrade and rollback rehearsed in staging. `make check`, `make release` checksums, Wails zero-port standalone smoke, and `docker compose` sharing-server smoke all pass. |
| Depends on | D5 |
| Estimate | **6 pw** |
| Stretch (P1) | FR-097 upload UI; FR-099 image alt/caption; FR-100 file block; FR-106 offline read-only + 5-minute transient retry; FR-107 conflict card |
| Demo | Two browsers: presence stack, remote invalidation, stale reload prompt; pull the network and show `offline`; restore last night's backup into a scratch dir and run `doctor --verify`. |

### Phase exit artifacts

| Phase | Immutable artifact | Stored in |
|---|---|---|
| D0 | Signed binary + schema v1 + backup/restore transcript | Release bucket + `docs/runbooks/` |
| D1 | Navigation demo recording + page-render query plan | Phase review folder |
| D2 | Op protocol spec + lease race test report (200 runs) | `docs/plan/` + CI artifacts |
| D3 | 8-property fixture + view screenshot set | Golden fixtures |
| D4 | Search benchmark at 100k blocks + backlink fixture | CI artifacts |
| D5 | 546-cell matrix report + 500-case share matrix report | Security evidence folder |
| D6 | Signed WCAG audit, perf report, restore-drill record, SBOM | GA evidence pack |

## 3. Traceability — 77 P0 requirements

One row per P0 FR in `01-requirements.md`. Phase totals: D0 4, D1 11, D2 18, D3 9, D4 13, D5 19, D6 3 = **77/77**; no P0 FR appears twice. Test layers are 10 §2 (1 unit, 2 golden, 3 HTTP, 4 authz, 5 protocol, 6 E2E, 7 load). Architecture columns cite 05–08; screen columns cite 03. P1/P2 FRs appear in each phase's Stretch row; §8 lists what is out of v1.

| FR | Requirement | Ph | Screen (03) | Architecture (05–08) | Test (10) |
|---|---|---|---|---|---|
| **Workspace & navigation** | | | | | |
| FR-001 | Create workspace; creator becomes Owner | D1 | §10, §2 | 07 A35; 06 §3 | 3 HTTP · 4 authz |
| FR-002 | Switch workspace; remember last per member | D1 | §2 footer | 07 A36 | 3 HTTP |
| FR-003 | Sidebar sections; collapse persists | D1 | §2 | 07 A37; 05 §4 | 3 HTTP · 6 E2E |
| FR-004 | Inbox badge equals unread; hidden at 0 | D1 | §2, §7 | 07 A22; 06 notification | 3 HTTP |
| FR-005 | New page in current context, title focused | D1 | §2, §3 | 07 A1/H7 | 3 HTTP · 6 E2E |
| FR-006 | Breadcrumb ancestry; every ancestor links | D1 | §2, §3 | 02 URL model; 07 H7 | 3 HTTP |
| FR-008 | Favorite page/teamspace; sidebar + Home | D1 | §6 | 07 A38 | 3 HTTP · 6 E2E |
| FR-013 | Create page with title and empty body | D1 | §3 | 07 A1; 06 §3 | 3 HTTP |
| FR-014 | Rename inline; updates sidebar, crumb, title | D1 | §3 | 07 A2 | 3 HTTP · 6 E2E |
| FR-015 | Canonical ID URL; legacy slug 301s | D1 | §9 | 02 URL model; 07 H7/H12; ADR-023 | 3 HTTP |
| FR-092 | Owner/Admin manage workspace; Member 403 | D1 | §10 | 08 §3.2; 07 H24/A41 | 4 authz · 3 HTTP |
| **Pages, blocks & rich text** | | | | | |
| FR-017 | Ordered block stack persists across clients | D2 | §3 | 06 §5; 07 §3.2 | 5 protocol · 6 E2E |
| FR-018 | Insert from slash or add-block row | D2 | §3 | 09 §5.3; 07 §3.1 | 2 golden · 6 E2E |
| FR-019 | Slash menu filters; arrows/Enter/Esc | D2 | §3 | 09 §5.3; 07 §3.1 | 6 E2E |
| FR-020 | Move block by drag and ⌥↑/⌥↓ | D2 | §3 | 06 §5; 07 `move_block` | 5 protocol |
| FR-022 | Enter splits; Backspace merges exactly | D2 | §3 | 09 §3.2; 07 `split`/`merge` | 5 protocol |
| FR-023 | Delete block; undo restores same index | D2 | §3 | 09 §3.2/§4.5; 07 delete/restore | 5 protocol |
| FR-024 | To-do toggles; done struck and muted | D2 | §3 | 09 §2.2; 06 §6 | 2 golden · 6 E2E |
| FR-025 | Code block language, highlight, Copy | D2 | §3 | 09 §2.2; 06 §6 | 2 golden · 6 E2E |
| FR-027 | Meta shows updated, teamspace, version, sync | D2 | §3 | 09 §7.3; 07 A5/H7 | 3 HTTP · 6 E2E |
| FR-029 | Bold/italic/strike/code/link round-trip | D2 | §3 | 09 §2.5; 06 §7 | 2 golden · 5 protocol |
| FR-030 | Markdown input rules convert on space/Enter | D2 | §3 | 09 §4.4 | 6 E2E |
| FR-031 | @mention searches members and notifies | D2 | §5, §7 | 09 §2.6; 07 A10/A11 | 5 protocol · 6 E2E |
| FR-033 | Paste sanitizes HTML; Markdown to blocks | D2 | §3 | 09 §4.4; 08 §5.6 | 1 unit · 6 E2E |
| FR-035 | 15s single-writer lease per text region | D2 | §3 | 09 §6.1; 07 §4.4; ADR-004 | 5 protocol |
| FR-036 | Holder pill overlays without reflow | D2 | §3 | 09 §6.2; 07 `lease` frame | 6 E2E |
| FR-037 | Expiry + 3s grace; conflict toast, no steal | D2 | §3 | 09 §6.1/§8; 07 §4.4 | 5 protocol |
| **Collections & views** | | | | | |
| FR-038 | Collection as page and as embed block | D3 | §4 | 06 D3; 07 A14/H10 | 2 golden · 6 E2E |
| FR-039 | Exactly eight property types | D3 | §4, §4.1 | 06 §3; 07 A19/A20 | 1 unit · 6 E2E |
| FR-040 | Table columns and inline cell edit | D3 | §4 | 07 A14/A16 | 3 HTTP · 6 E2E |
| FR-041 | Board groups by select/status with counts | D3 | §4 | 05 §4; 07 H10 | 2 golden |
| FR-042 | List view dense, one row per record | D3 | §4 | 07 H10 | 2 golden |
| FR-043 | Table/Board/List tabs remember last view | D3 | §4 | 06 view; 07 A18 | 3 HTTP · 6 E2E |
| FR-044 | Filter by property; All/Active/Done cycle | D3 | §4 | 07 H10 | 3 HTTP |
| FR-045 | Sort any property; stable ID tiebreak | D3 | §4 | 06 §10; 07 H10 | 1 unit · 3 HTTP |
| FR-046 | Add row inline; per-collection `MET-###` | D3 | §4, §4.1 | 06 §3; 07 A15 | 5 protocol · 6 E2E |
| **Comments & backlinks** | | | | | |
| FR-051 | Block/page thread records anchor block | D4 | §5 | 06 thread; 07 A10 | 5 protocol · 6 E2E |
| FR-052 | Author, avatar, time, chronological replies | D4 | §5 | 07 A9 | 6 E2E |
| FR-053 | Resolve/reopen; open count excludes resolved | D4 | §5 | 07 A12 | 6 E2E |
| FR-054 | Reject empty and whitespace replies | D4 | §5 | 07 A11 | 3 HTTP |
| FR-055 | Top-bar open count updates live | D4 | §2, §5 | 05 §2.1; 07 A9 | 6 E2E |
| FR-056 | Backlinks with title, path, snippet, link | D4 | §5 | 06 link; 07 H9 | 3 HTTP · 6 E2E |
| FR-057 | Comment needs Can comment; viewers read-only | D4 | §9 | 08 §3.2; 07 A10 | 4 authz |
| **Inbox & notifications** | | | | | |
| FR-059 | Newest-first list with actor, target, unread | D5 | §7 | 07 A22 | 3 HTTP · 6 E2E |
| FR-060 | All/Unread/Mentions with live counts | D5 | §7 | 07 A22 | 6 E2E |
| FR-061 | Mark all visible read in one action | D5 | §7 | 07 A24 | 3 HTTP |
| FR-062 | Toggle one notification read/unread | D5 | §7 | 07 A23 | 3 HTTP |
| FR-063 | Mention, reply, access request, system types | D5 | §7 | 06 notification; 07 A22 | 3 HTTP · 6 E2E |
| FR-064 | Preview breadcrumb, block excerpt, activity | D5 | §7 | 07 A22 | 6 E2E |
| FR-065 | Deep link scrolls and highlights block | D5 | §7 | 02 anchors; 07 A22 | 6 E2E |
| FR-066 | Approve/decline grants requested level once | D5 | §7 | 08 §3; 07 A25 | 4 authz · 6 E2E |
| FR-067 | Badge true across tabs and devices within 5s | D5 | §2, §7 | 07 §4.1 inbox topic | 5 protocol · 6 E2E |
| **Search** | | | | | |
| FR-069 | One input searches titles, blocks, paths | D4 | §8 | 05 §6.2; 07 A21 | 3 HTTP · 6 E2E |
| FR-070 | Title/teamspace/author/30-day chips combine | D4 | §8 | 07 A21/H11 | 3 HTTP |
| FR-071 | Title, path, snippet; every term highlighted | D4 | §8 | 05 §6.2; 07 A21 | 6 E2E |
| FR-072 | ↑/↓/Enter/Esc; focus trapped while open | D4 | §8 | 05 §4.1; 07 A21 | 6 E2E |
| FR-074 | Results never include unviewable objects | D4 | §8 | 08 §3; 07 A21 | 4 authz |
| FR-076 | Index ≤2s; p95 ≤30ms at 100k blocks | D4 | §8 | 05 §6.2; 07 A21 | 7 load |
| **Sharing & permissions** | | | | | |
| FR-077 | Four levels with exact capability sets | D5 | §9 | 08 §3.2/§4; 07 A26 | 4 authz |
| FR-078 | Invite person/email at level; pending visible | D5 | §9 | 07 A30/A40 | 3 HTTP · 6 E2E |
| FR-079 | Change/remove level; effective ≤5s | D5 | §9 | 07 A42; 08 §3.6 | 4 authz |
| FR-080 | Inherited row read-only, links to source | D5 | §9 | 07 A26; 08 §3.3 | 4 authz |
| FR-081 | General access: invited/view/comment/edit | D5 | §9 | 07 A29 | 4 authz |
| FR-082 | Copy link from dialog and page menu | D5 | §9 | 07 H7/A26 | 6 E2E |
| FR-087 | ACL change bumps epoch; invalidates ≤5s | D5 | §7 | 08 §3.6; 07 A29 | 5 protocol |
| FR-088 | Request access; Owner/Admin decide in Inbox | D5 | §7, §9 | 07 A39/A25 | 6 E2E |
| FR-090 | Accept invite; join or create; land on page | D5 | §9 | 07 H22; 06 user/membership | 3 HTTP · 6 E2E |
| FR-098 | File bytes only through ACL-checked route | D5 | §3 | 08 §5.4; 07 A31/A32 | 3 HTTP · 4 authz |
| **Auth & sessions** | | | | | |
| FR-089 | Email+password; verify before invite accept | D0 | §9 (invite email) | 08 §5.1; 07 H16–H18; ADR-024 | 3 HTTP · 6 E2E |
| FR-091 | `__Host` cookie; 30d absolute, 7d idle | D0 | §10 | 08 §2; 05 §6.4 | 3 HTTP |
| FR-094 | Reset token single-use, 30-minute TTL | D0 | §10 | 08 §5.1; 07 H19–H21 | 3 HTTP |
| FR-095 | Rate-limit sign-in, reset, invite | D0 | §10 | 08 §5.3; 07 §6.2 | 3 HTTP |
| **Offline & sync** | | | | | |
| FR-102 | Optimistic paint; monotonic page version | D2 | §3 | 07 §3.2; 06 page.version | 5 protocol |
| FR-103 | Idempotent batched ops with client IDs | D2 | §3 | 07 §3.3; 06 §8 | 5 protocol |
| FR-104 | WS invalidation; stale client reload prompt | D6 | §3 | 07 §4.2/§4.3 | 5 protocol |
| FR-105 | Presence avatar stack; 5s add, 10s remove | D6 | §2, §3 | 07 §4.4 | 6 E2E |
| FR-108 | Four sync states distinct and announced | D6 | §3, §11 | 07 §4; 09 §7.3 | 6 E2E |

**Count check:** D0 = 4, D1 = 11, D2 = 18, D3 = 9, D4 = 13, D5 = 19, D6 = 3. Total **77/77**. NFR-001–022 are cross-cutting and verified by the gates in §5, not owned by a phase.

## 4. Work breakdown and critical path

| Discipline | D0 | D1 | D2 | D3 | D4 | D5 | D6 | Total |
|---|---:|---:|---:|---:|---:|---:|---:|---:|
| Backend (Go, SQL, ACL, jobs) | 2.8 | 3.0 | 5.0 | 3.0 | 3.0 | 4.0 | 3.0 | **23.8** |
| Frontend (SSR templates, islands) | 0.3 | 1.0 | 2.0 | 1.0 | 1.2 | 1.2 | 1.0 | **7.7** |
| Design / CSS | 0.1 | 0.5 | 0.4 | 0.4 | 0.2 | 0.3 | 0.4 | **2.3** |
| QA (automation, manual, audits) | 0.2 | 0.3 | 0.4 | 0.4 | 0.4 | 0.6 | 0.6 | **2.9** |
| Ops (CI, packaging, backup, drills) | 0.1 | 0.2 | 0.2 | 0.2 | 0.2 | 0.9 | 1.0 | **2.8** |
| **Phase total** | **3.5** | **5.0** | **8.0** | **5.0** | **5.0** | **7.0** | **6.0** | **39.5** |

**Critical path:** D0 → D1 → D2 → D4 → D5 → D6 = 34.5 pw of effort. D3 runs in parallel with D4 after D2, so the calendar is gated by the 34.5 pw path plus review/QA, not the 39.5 pw sum. Design tokens and the accessibility remediation start in D1 and must land before D2 exit, or D6 absorbs rework. The first backend task in D2 is the op/idempotency protocol; the editor island is useless without it.

**Parallelization rules:** two backend engineers split by domain (editor/store vs comments/search/inbox); the frontend engineer owns the six islands and cannot start a surface before its SSR route exists; QA writes the phase's acceptance tests during the phase, not after it; ops work is front-loaded only for backup and CI.

### 4.1 Calendar shape (20 weeks)

| Week | Milestone | Gate |
|---|---|---|
| 1–2 | D0 | Binary, auth, backup, CI |
| 3–5 | D1 | Navigation + page shell |
| 6–9 | D2 | Editor + op protocol |
| 10–11 | D3 ∥ D4 start | Collections; comments/search begin |
| 12–13 | D4 close | Search + review loop |
| 14–16 | D5 | Sharing, inbox, files |
| 17–18 | D6 | Realtime, audits, restore drill, GA |

Two weeks of contingency bring the calendar to the **20 weeks** in §1. If D2 overruns by more than one week, the eng manager invokes §7 before touching D5.

## 5. Release gates

### 5.1 Definition of Ready (per phase)

| Criterion | Evidence |
|---|---|
| Scope fixed | FR IDs listed in the phase table; no unlisted P0 work |
| Behaviour specified | Screen spec + wireframe reference for every surface touched |
| Data impact known | Tables/indexes/migrations identified; expand/contract noted if N−1 must read it |
| Security delta noted | New routes mapped to a capability; new input mapped to a validator |
| Testable acceptance | Each criterion is pass/fail without interpretation |
| Demo scripted | 5-minute path written before work starts |

### 5.2 Definition of Done (per phase)

| Criterion | Evidence |
|---|---|
| Acceptance gate | Every phase criterion green on the exact commit |
| Test layers | Unit/golden/HTTP/authz/protocol coverage at 10 §2 thresholds; 100% branch in `internal/acl` |
| Accessibility | Zero Alfa WCAG 2.2 A/AA failures on touched routes; keyboard path for each new flow |
| Performance | No p95 regression >10% against the 14-day baseline |
| Operability | Metrics/logs added; runbook delta; backup unaffected or re-verified |
| Data safety | Migration tested on a production-shaped snapshot; N−1 binary boots against it |
| Review | One code review + one security review for ACL/route changes; no open P0/P1 bug |

### 5.3 Security review

Runs at D5 exit and again before GA. Checklist: OWASP ASVS L2; 546-cell permission matrix plus 500-case share/publish matrix; deny-by-default route registry (a route without a capability wrapper fails startup); CSRF/Origin on every mutation; CSP without `unsafe-inline`; upload sniff/re-encode/quarantine; secret scan; `govulncheck`, `gosec`, `semgrep`, `gitleaks`, `trivy`; threat-model delta (08 §6) signed by the security owner. An external penetration test is required before GA if any P0 authz finding was fixed during D5.

### 5.4 Accessibility audit

WCAG 2.2 AA. Automated: Alfa on 12 routes × 3 states, zero critical/serious. Manual: the 10 keyboard-only paths in 10 §5.1; 200% zoom and 320px reflow; forced-colors; reduced-motion. Screen readers: NVDA+Firefox, VoiceOver+Safari, TalkBack+Chrome. Token remediation from 04 §5 must be merged: `--accent-ink`, `--on-accent`, `--ink-muted` restricted, 24px hit areas. Sign-off by design and QA; any P1 issue blocks release.

### 5.5 Performance budgets (release gate)

| Metric | Budget | Gate |
|---|---|---|
| Server TTFB | p95 ≤200 ms, p99 ≤500 ms | Load test 50 rps |
| E2E TTFB | p95 ≤500 ms | Synthetic probe |
| SSR render | p95 ≤50 ms | Span metric |
| Edit acknowledgement | p95 ≤400 ms | Editor load test |
| Keystroke to paint | p95 ≤50 ms | Playwright 200 samples |
| Search | p95 ≤30 ms at 100k blocks | k6 FTS scenario |
| WS fanout | p95 ≤150 ms at 100 sockets | Hub benchmark |
| LCP / INP / CLS | ≤1.2 s / ≤200 ms / ≤0.1 | Lab, p75 |
| JS / CSS / HTML | 45 / 18 / 120 KiB gzip | Build check |
| RSS | ≤384 MiB at 250 editors | 8h soak |

### 5.6 Backup and restore drill

Quarterly drill with formal sign-off. Procedure: pick the newest off-host snapshot + blob manifest → restore into a scratch dir → `metis doctor --verify` → compare page/block/comment counts against the audit log → open 5 random pages and search 3 terms → record timings and checksums. Acceptance: **RPO ≤15 min, RTO ≤60 min** (30 min goal), zero count mismatch, FTS intact, one file checksum verified. A failed drill blocks the next release until re-run.

### 5.7 Gate ownership

| Gate | Accountable | Evidence artifact | Blocks |
|---|---|---|---|
| Acceptance per phase | Eng manager | Test report + demo recording | Phase exit |
| Security review | Security lead | ASVS checklist + matrix reports | D5 exit, GA |
| Accessibility audit | Design lead + QA | Alfa report + manual checklist | GA |
| Performance | Backend lead | k6 + benchmark report | GA |
| Backup/restore | Ops lead | Drill record with timings | GA |
| Migration safety | Backend lead | Snapshot replay + N−1 boot | Every deploy |

## 6. Risks

| # | Risk | L | I | Mitigation | Owner role |
|---|---|---|---|---|---|
| R1 | Lease model feels restrictive or fails on latency | M | H | 15s TTL, 5s heartbeat, optimistic paint, 3s takeover grace, denial telemetry; single-region assumption | Editor lead |
| R2 | SQLite writer contention at 50 editors | M | H | One writer, 100-op/256 KB cap, 5s deadline, `BEGIN IMMEDIATE`, benchmark at 5× (250 editors) | Backend lead |
| R3 | Scope drifts into CRDT/co-editing | H | H | ADR-004 is the v1 contract; change board approval; v2 gated on conflict telemetry | Product lead |
| R4 | Publish or share leaks content/metadata | L | Severe | Separate public renderer, allowlist, no member data, 500-case matrix, immediate unpublish | Security lead |
| R5 | Block schema changes break old pages | M | M | Registry + `props_schema_version`, goldens, unknown-type read-only fallback | Editor lead |
| R6 | Compact UI fails WCAG | M | M | Token remediation before D2 exit, Alfa in CI, manual audit, rem scale | Design lead |
| R7 | Single node is an availability/scale ceiling | M | M | Documented ceiling, 99.5% SLO, RTO 60, rehearsed Postgres path | Ops lead |
| R8 | Editor estimate slips | H | M | D2 timeboxed at 8 pw; cut static table and multi-block selection first; protect protocol | Eng manager |
| R9 | Search misses 30 ms at 100k benchmark or the 1M design target | M | M | Benchmark at 100k early; generated 1M fixture nightly; FTS optimize; reindex job; Postgres trigger | Backend lead |
| R10 | Off-host backup not ready at GA | M | Severe | Off-host shipping is a D6 gate; no release without a signed drill | Ops lead |
| R11 | Authorization regression (IDOR/BOLA) | M | H | Generated matrix, deny-by-default routes, startup guard, security review | Security lead |
| R12 | Browser/IME divergence in `contenteditable` | H | M | Engine matrix, composition tests, FF 136/Safari 17.4 floor, read-only fallback | Frontend lead |

### 6.1 Go/no-go decision points

| Point | Question | No-go action |
|---|---|---|
| D2 exit | Does the op protocol hold at 200 forced overlaps without data loss? | Stop feature work; fix protocol before D3 |
| D3 exit | Do three views share one projection with no duplicated row logic? | Refactor before D5 adds sharing |
| D4 exit | Is FTS p95 ≤30 ms at 100k blocks? | Trigger Postgres/tsvector spike; hold the 100k corpus |
| D5 exit | Do both permission matrices report zero leaks? | Block D6; security review repeats |
| D6 entry | Is off-host backup shipping live? | Delay GA; ship beta only |
| GA | Are all 12 checks in §9 green on one commit? | Do not tag v1 |

## 7. Cut lines if effort is halved

At **50% (≈20 pw)** the release is **M1 internal**, not v1: ship D0 + D1 + D2 + comments (D4 partial). Drop collections, Inbox, sharing beyond teamspace roles, files, publishing, search filters, and realtime. Pages, blocks, comments, and Quick Find on titles/blocks remain.

At **75% (≈30 pw)** ship v1-beta: all P0 except file uploads (attachments become external links; FR-098 deferred), Inbox preview cards (list + actions only), share-link expiry/revocation UI, publish indexing toggle, and WS presence (replace with 2s polling). Leases, permissions, comments, collections, search, backup, and restore stay.

Never cut: idempotent op protocol, lease enforcement, permission matrix, `acl_epoch`, backup/restore, accessibility remediation, CSP. Cutting any of these converts a schedule problem into a data-loss or security problem.

## 8. Explicitly deferred (not in v1)

Native mobile apps; desktop-to-remote-server durable offline sync outbox (the zero-port Wails v3 standalone desktop app IS in v1); public API, tokens, webhooks; AI features; calendar and meeting-note integrations; automations, formulas, relations/rollups; CRDT, live cursors, per-keystroke presence; guest accounts (`guest_access` flag off); SSO/SAML/SCIM; billing/metering; version-history browse/diff/restore UI; forms, whiteboards, slides; plugin marketplace; notification email and digests; saved-search alerts; timeline/calendar/gallery views; comment attachments and reactions; custom domains; audit UI; per-property encryption; SQLCipher by default; tight density by default; multi-region replication; cross-workspace search or move.

P1/P2 FRs not mapped above (FR-007, 009–012, 016, 021, 026, 028, 032, 034, 047–050, 058, 068, 073, 075, 083–086, 093, 096, 097, 099–101, 106, 107) are scheduled only if the phase holds; otherwise they follow v1 in the order listed in 01 §Traceability notes.

## 9. v1 is complete when…

1. All **77 P0 FRs** pass their acceptance criteria in staging on the release commit.
2. The **546-cell** permission matrix and **500-case** share/publish matrix report zero unauthorized access.
3. SC-1: median first-run time to publish a page with an embedded database and a resolved thread is **≤10 min** (n≥8, unaided).
4. SC-2: Quick Find p95 is **≤30 ms** on the **100k-block** benchmark with freshness ≤2s.
5. SC-3: **200 forced lease overlaps** produce zero silent overwrites.
6. SC-4: a revoked permission blocks the next request within **5s**.
7. SC-5: a restore from off-host backup meets **RPO ≤15 min / RTO ≤60 min**, signed.
8. SC-6: WCAG 2.2 AA audit has zero critical/serious issues; all 10 keyboard paths pass.
9. SC-7: LCP p95 ≤1.2s on 4G/4× CPU; keystroke paint ≤50ms.
10. SC-10: 10k pages / 1M blocks / 50 editors soak 8h within 2 vCPU / 4GB.
11. Backups are off-host, encrypted, and 30 days of restore points verify; `doctor` reports green.
12. N→N+1 upgrade and N−1 rollback are rehearsed; workspace export produces a valid ZIP within 24h.
