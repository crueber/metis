# Metis — Screen Specifications

Status: implementation-ready draft. Source of truth: `docs/plan/wireframes/metis_compact_editorial_paper_ui_wireframe.html` (markup, CSS, interaction JS) plus six embedded captures: 01 page editor, 02 home, 03 inbox, 04 page editor in warm dark, 05 board view, and 06 list view. Values in `code` are quoted CSS properties or literal copy. **assumption** marks behaviour with no wireframe evidence. Names, counts, and times below are sample data, not literals.

Accessibility note: where a wireframe transcription below says `--ink-muted` for text, implementation uses `--ink-secondary`; `--ink-muted` is decoration only. Accent text uses `--accent-ink`, and accent fills/labels follow `--accent-ink` / `--on-accent` (04 §5).

Canvas 1280 × 720. Desktop-first, usable to 360px.

## 1. Surfaces and flow

| # | Surface | Entry point | Job |
|---|---|---|---|
| S1 | Page editor | default screen, sidebar, Home cards, Inbox | Read and edit one document |
| S2 | Database views | page body, Table/Board/List tabs | Inspect and filter tasks |
| S3 | Comments & backlinks drawer | topbar "Comments (n)" | Discuss an anchor, resolve, inspect backlinks |
| S4 | Home | sidebar "Home" | Recents, my tasks, favorites |
| S5 | Inbox | sidebar "Inbox" | Triage mentions, replies, access requests |
| S6 | Quick Find | sidebar trigger, ⌘K / Ctrl+K | Jump to a page from anywhere |
| S7 | Share & permissions | topbar "Share" | Invite, set access, publish |
| S8 | Settings | sidebar footer toggles; `/settings` | Theme, density, profile, security, members, danger zone |
| S9 | System states | any fetch or action | Empty, loading, error, toast |
| S10 | Row detail | row title, board card, or list row | Full-page row at the canonical page URL; optional side panel |

```mermaid
flowchart LR
  QF["S6 Quick Find ⌘K"] -->|Enter on result| P["S1 Page editor"]
  H["S4 Home"] -->|recent card / favorite| P
  H --> I["S5 Inbox"]
  P <--> H
  P <--> I
  P -->|Comments| D["S3 Drawer"]
  P -->|Share| SH["S7 Share dialog"]
  P --> DB["S2 Table / Board / List"]
  DB --> P
  DB -->|Row title| R["S10 Row detail"]
  R --> P
  D -->|Resolve / reply / backlink| P
  I -->|Approve / Decline| I
  I -->|Open page| P
  QF -->|Esc| P
  SH -->|Done / copy link| P
  S["S8 Settings"] --> P
```

## 2. App shell

| Region | Spec |
|---|---|
| Sidebar | `width: var(--sidebar-w)` 224px; `border-right: 1px solid var(--border)`; `background: var(--bg-sidebar)`; inner nav scrolls only |
| Brand + Quick Find | `height: var(--header-h)` 38px, `padding: 0 10px 0 12px`; 19px serif mark, new-page icon; trigger 26px `--bg-canvas` `--r-sm`, label + `.kbd` "⌘K" |
| Nav header | `font-size: var(--fs-micro)` 10px, uppercase, `letter-spacing: 0.06em`; chevron `-90deg` when collapsed |
| Nav item | `height: var(--nav-row-h)` 26px, `padding: 0 7px`, `gap: var(--nav-gap)` 2px; label ellipsis |
| Sidebar footer | `border-top: 1px solid var(--border)`, `padding: 6px 8px`; workspace switcher + two 22px toggles, each in a 24px hit target |
| Topbar | `height: var(--header-h)` 38px, `padding: 0 14px`; breadcrumbs left (12.5px, `gap: 5px`, single line, ellipsis, "/" separator 11px `--ink-muted`); avatars / Share / Comments right |
| Content scroll | Page `padding: 24px 36px 56px`, measure `max-width: 720px`; Home `24px 36px 48px`, `max-width: 900px` |

| Breakpoint | Declared behaviour |
|---|---|
| ≥1081 | Drawer docked; recents 4-up; home `1.85fr / minmax(220px, 1fr)` |
| 1025–1080 | `.right-drawer` absolute overlay + `--shadow-popover`; recents 2-up; home columns stack |
| ≤1024 | Sidebar fixed off-canvas + hamburger; recents 2-up; home columns stack; padding `18px 16px 48px`; board 1 column; inbox list full width, preview `display: none` |

**Assumption:** the ≤1080 drawer overlay and the ≤1024 sidebar have no scrim, no click-outside dismissal, and no `Esc` handler; add all three.

| Shortcut | Scope | Action |
|---|---|---|
| `⌘K` / `Ctrl+K` | Global | Toggle Quick Find |
| `↑` / `↓` | Quick Find | Move the focused result, wrapping |
| `↵` | Quick Find | Open the focused result |
| `Esc` | Global | Close popover, overlay drawer, or dialog |
| `/` | Page editor | Open the block menu when the editor has focus |
| `Tab` / `Shift+Tab` | Global | Move focus in DOM order |

No shortcut exists for Home, Inbox, database views, or settings; **assumption**: add `G H`, `G I`, `G P` later without conflicting with the above.

**Acceptance checks**
- [ ] Header is 38px and never wraps at 1280px.
- [ ] Sidebar is 224px and its scroll region never scrolls the body.
- [ ] Breadcrumbs truncate without pushing the avatar stack; 1024px brings the hamburger.

## 3. S1 — Page editor

![Page editor](wireframes/01-page-editor.png)

Read, edit, and discuss one document in place; the drawer stays visible beside the text.

![Page editor in warm dark theme](wireframes/04-page-dark.png)

*The same editor in the warm dark theme; the comments drawer, version pill and lease marker are unchanged.*

| Region | Components and spec |
|---|---|
| Title block | Page icon 24px, editable H1, meta row. H1 `--font-serif` `--fs-h1` 25px / `--lh-h1` 1.2, weight 500, `letter-spacing: -0.02em`; meta 11.5px muted, `padding-left: 33px`, reading "Updated 12m ago" · "Engineering Teamspace" · pill "v14 · synced" (`--r-pill`, 1px 6px, 11px) |
| Blocks | Callout, to-do list, paragraph with lease, code block; stack `gap: var(--block-gap)` 8px, body 14px / 1.48 |
| Database + add | S2 at `border-top`, `padding-top: 12px`, `margin-top: 8px`; ghost trigger "Add block or press `/`" + 220px popover opening upward |
| Drawer | S3; `width: var(--drawer-w)` 272px |
| Topbar | Comments count mirrors the thread; hidden on Home and Inbox |

| Content rule | Specification |
|---|---|
| H1 | `contenteditable="plaintext-only"`, one per page, no markup; empty title → "Untitled" **assumption** |
| Callout | Icon + optional bold lead-in + inline text; `border-left: 2.5px solid var(--accent)`; `padding: 9px 12px` |
| To-do | One line per item; 14px checkbox; done = strike-through + `--ink-secondary` |
| Paragraph | One block per paragraph; inline `code` 12px mono; never exceeds 720px measure |
| Lease | Inline span around the contended range; pill "<Name> is editing" 17px tall, 10px text |
| Code | Header "path · language" + Copy; `--fs-mono` 11.5px / 1.5; horizontal scroll, never wrap; copy excludes header |
| Slash menu | Items: Text `⌘⌥0`, Heading 1 `#`, To-do list `[]`, Callout `/cal`, Code block ` ``` `, Table `/tbl` |

**Interactions:** contenteditable H1 focuses to `--bg-hover` (no ring); checkbox toggles `.done` optimistically; Copy writes `<pre>` text and toasts "Copied Go struct to clipboard"; slash items append a block and toast "Inserted *<name>* block"; outside click closes; Resolve toggles to accent "Reopen", dims the thread to `opacity: 0.52`, and decrements the topbar open count; Reopen increments it (FR-053); reply appends "Just now" and increments the topbar count.

| Shortcut | Action |
|---|---|
| `/` | Open block menu (editor focus) |
| `⌘K` / `Ctrl+K` | Toggle Quick Find |
| `Esc` | Close popover or dialog |

| State | Specification |
|---|---|
| Empty | "Untitled", one empty paragraph, add-block visible; no scaffold **assumption** |
| Loading | Title/meta placeholders at 60%, 3 shimmer lines, 2 drawer skeletons **assumption** |
| Error | Banner above blocks: "Couldn't load this page." + Retry; cached title stays **assumption** |
| Offline | Version pill reads "v14 · offline"; content is read-only from the last successful snapshot, writes and add-block are disabled, and only transient request retries run. No queued offline edits, no IndexedDB, no service worker (ADR-007) |
| Read-only | No contenteditable, add-block hidden; reply allowed with `Can comment` **assumption** |

**Acceptance checks**
- [ ] H1 is Newsreader 25px/1.2 and the meta row aligns at 33px.
- [ ] Checked to-do shows an accent box, `--on-accent` tick, and `--ink-secondary` strike-through.
- [ ] Lease range has `--accent-tint` fill, 1.5px accent underline, inline pill.
- [ ] Resolving shows an accent "Reopen" and a dimmed thread, plus a toast.

## 4. S2 — Embedded database

A structured collection embedded in the page. The collection owns its saved views; each embed stores a `view_id` that selects which view that embed renders. The tabs switch the embed's selection and never create or mutate collection-level views.

![Board view](wireframes/05-board-view.png)

*Board view: three status columns with cards carrying priority and owner.*

![List view](wireframes/06-list-view.png)

*List view: the same rows as compact lines with title, priority, status and owner.*

| Region | Spec |
|---|---|
| Header + tools | `flex-wrap: wrap`, `gap: 8px`; serif H2 `--fs-h2` 17px / 1.25 beside tabs; two `.btn-xs` cycles "Filter: All", "Sort: ID" |
| View tabs | Container `padding: 2px`, `--bg-sidebar`, `--r-sm`; tab `height: 20px` visual (24px hit), `padding: 0 7px`, 11.5px; active `--bg-elevated` + `0 1px 2px` |
| Table | Head 28px `--bg-card` 11px muted; rows `var(--table-row-h)` 30px, 12.5px; 1px right and bottom cell rules |
| Board | `repeat(3, minmax(0, 1fr))`, `gap: 10px`; column `--bg-sidebar`, `padding: 7px`, cards `gap: 6px` |
| List | Rows 30px, `padding: 0 10px`; title left, priority / status / avatar right |

| Field | Content rule |
|---|---|
| ID | Mono 11px muted, `MET-###`, never truncated |
| Task | Weight 500, `max-width: 260px`, single-line ellipsis in table |
| Status | `To Do`, `In Progress`, `Done`; 19px pill with 5px dot |
| Priority | `P0` (accent tint + border) or `P1` (neutral) |
| Owner | 17px initials avatar + name in table; avatar only in board/list with `title` |
| Count | Board column header, mono 10.5px muted |

**Interactions:** tabs swap between the collection's saved views without refetching and maintain `aria-selected`; the embed persists its own `view_id`, so two embeds of one collection may show different views; filter cycles `All → Active → Done` (Active excludes Done); sort cycles `ID → Status → Priority` with status order `To Do 0, In Progress 1, Done 2` and priority string-ascending; table/list rows are static in the wireframe — **assumption**: click opens a peek, board cards drag between columns; empty column shows "No items" 11px muted.

| State | Specification |
|---|---|
| Empty (filter) | "No items" per empty column; one centred 12px muted line in table/list **assumption** |
| Empty (collection) | Header and tabs stay; "No tasks yet" + "New task" **assumption** |
| Loading | 5 skeleton rows at 30px; tabs remain interactive **assumption** |
| Error | Toolbar stays; "Couldn't load this database." + Retry **assumption** |

**Acceptance checks**
- [ ] All tabs render the same 5 records in a different arrangement; Active hides MET-103 only, Done shows it alone.
- [ ] Board DOM order is To Do, In Progress, Done; no row exceeds 30px and an empty column reads "No items".
- [ ] Switching tabs changes only the current embed's `view_id`; reopening the page restores that selection and leaves other embeds unchanged.

### 4.1 S10 — Row detail

A database row is a page (`kind=row`) with its own canonical URL, `/w/{workspace_slug}/p/{page_id}`. The full page is the primary target for FR-047; the side panel is a progressive enhancement at ≥1081px, not a second content type.

| Region | Spec |
|---|---|
| Full page | Same shell as S1. The H1 is the title property; breadcrumbs end at the host collection; Comments and Share behave as on a document page |
| Properties | Two-column grid, `max-width: 720px`; label `--fs-micro` uppercase `--ink-secondary`, value spans the right column; "Add property" plus a row menu for rename, reorder, and delete (FR-050) |
| Body | Block editor below the properties; no Table/Board/List tabs inside the row |
| Side panel | `width: 420px`, `--bg-card`, `border-left`, `--shadow-popover`; header carries the title and "Open full page ↗"; same property and body editors; `Esc` closes and returns focus to the invoking row |
| Row menu | Duplicate, move to collection, and delete; delete requires confirmation and is soft-delete for 30 days |

**Content rules:** v1 property editors are text, number, select, status, date, person, and checkbox; title is required and empty falls back to "Untitled". Property values save on blur or `Enter` as optimistic row edits; the row version and block version travel with the batch. A stale write returns 409 and shows "This row changed. Reload to see the latest." plus Reload; validation errors stay inline and never close the panel. Changing a property type warns when existing values cannot be converted losslessly (FR-050). Read-only users see values as text and no add-property control.

| State | Specification |
|---|---|
| Loading | Title, property grid, and body skeleton at final height **assumption** |
| Error | "Couldn't load this row." + Retry; the host page remains usable **assumption** |
| Save / conflict | Optimistic value with a 400ms ack target; failed save rolls back and announces the inline error; 409 offers Reload, never silent overwrite |
| Empty | New row titled "Untitled" with the collection's required properties visible |
| Read-only / offline | No editable controls; offline is the shared last-snapshot, writes-disabled state from §3 |

**Acceptance checks**
- [ ] Reloading the canonical URL returns the same row, title, and property values.
- [ ] Editing a value and reloading shows the saved value; a forced 409 rolls the field back and shows the conflict notice.
- [ ] The side panel edits the same record as the full page; closing it leaves the host page's scroll and URL unchanged.
- [ ] A Member with only View access sees no add, rename, or delete property controls.

## 5. S3 — Comments & backlinks drawer

| Region | Spec |
|---|---|
| Shell | `width: var(--drawer-w)` 272px, `--bg-card`, `border-left`, 12.5px / 1.4 |
| Header | 36px; tabs "Comments", "Backlinks (3)"; active 1.5px accent underline; 12px close icon |
| Anchor banner | `padding: 6px 8px`, `--bg-sidebar`, `--r-sm`; "Anchored on" + mono `block b1`; Resolve right |
| Thread | `gap: 10px`; card `padding-bottom: 9px`, 1px divider except last |
| Comment | 17px avatar + 12px/500 name, 10.5px time; body indented 23px, 12.5px `--ink-secondary` |
| Reply | Footer `padding: 8px 10px`; 26px input + accent "Send" 22px |
| Backlinks | Card `padding: 8px 9px`; title 12.5px/500, path 11px muted, snippet 11.5px with `<mark>` |

**Content rules:** threads are flat, oldest → newest, no nesting; timestamps "42m ago", "2h ago", "Just now", absolute beyond 24h **assumption**; resolved threads stay in place with "Reopen"; backlink snippet quotes only the linking sentence and highlights only the page title; **assumption**: Send is disabled while the field is empty.

**Interactions:** Backlinks tab hides the reply footer and comments panel; Resolve dims the thread, toggles to "Reopen", and decrements the topbar open count (FR-053); Reopen increments it; backlink click navigates to the referencing page; `Esc` closes at ≤1080 **assumption**.

| State | Specification |
|---|---|
| Empty | "No comments yet." + "Start a discussion"; "Nothing links here yet." **assumption** |
| Resolved | Thread `opacity: 0.52`; accent "Reopen" |
| Loading / error | Two skeleton cards / "Couldn't load comments." + Retry **assumption** |

**Acceptance checks**
- [ ] Drawer is 272px and opening it does not reflow the page measure.
- [ ] Active tab underline is 1.5px accent, flush with the header rule.
- [ ] Reply appends at the bottom and bumps the topbar count.

## 6. S4 — Home

![Home](wireframes/02-home.png)

Answer "what was I doing, what is mine, where do I go" on one screen.

| Region | Spec |
|---|---|
| Greeting | Serif H1 with inline `font-size: 23px`; date 12px muted, `margin-top: 2px` |
| Recents | Kicker 11px/600 uppercase `0.05em`; `repeat(4, minmax(0,1fr))`, `gap: 9px`; card `padding: 10px 11px` |
| Body | `1.85fr / minmax(220px, 1fr)`, `gap: 18px`, `align-items: start` |
| My Tasks | Kicker + ghost "Open Task Tracker →"; checklist in an elevated card; 4-column table (ID, Task, Status, Due) |
| Favorites | Elevated card of 30px rows with trailing →; then a callout with a "+" icon |

| Content rule | Specification |
|---|---|
| Greeting | Sample "Good morning, Maya"; **assumption**: time-of-day aware, else "Welcome back, <first name>" |
| Date | Weekday, month day, year, "·", workspace name |
| Recent card | Title 12.5px/500 + icon; meta 11px muted: "<space> · Edited 12m ago", "Opened 3h ago", "Opened yesterday", "Opened Nov 24" |
| Tasks | 3 checklist items max, overflow via "Open Task Tracker →"; table is the compact variant (no Owner or Priority), Due muted |
| Favorites | One 30px row each; page icon leads each row |
| Callout | Same component, plus icon instead of info icon |

**Interactions:** recents, favorites, and "Open Task Tracker →" navigate to the page in the wireframe; real targets differ per item; checkboxes toggle optimistically; table is read-only on Home.

**Responsive:** 4 → 2 recents at ≤1080; columns stack at ≤1080; padding `18px 16px 48px` at ≤1024.

| State | Specification |
|---|---|
| First run / empty | Recents: "Nothing visited yet" + Quick Find prompt; tasks: "You're clear." + Task Tracker link **assumption** |
| Loading / error | Height-matched skeletons / banner "Couldn't load your recents." + Retry, other sections still render **assumption** |

**Acceptance checks**
- [ ] Greeting and recents share the 900px measure; cards are equal height with one truncated meta line.
- [ ] At 1080px recents go 2×2 and the right column drops below; Home shows no Comments control.

## 7. S5 — Inbox

![Inbox](wireframes/03-inbox.png)

Triage mentions, replies, and access requests; act without opening the page.

| Region | Spec |
|---|---|
| List pane + header | `width: 310px`, `--bg-card`, `border-right`; header `padding: 12px 12px 0` on `--bg-canvas`, H2 18px + ghost "Mark all read" |
| Filter tabs | All / Unread / Mentions, 12px/500, `gap: 14px`, `padding-bottom: 7px`, active 1.5px accent |
| List | `padding: 6px`, `gap: 4px`; item `padding: 9px 10px`, `--r-md` |
| Item | 6px unread dot + 12px headline (actor and target bold) + 10.5px time; snippet 11.5px indented 12px |
| Access request | Accent "Approve" + secondary "Decline", 22px; after action a status pill replaces both |
| Detail | `padding: 18px 28px`; toolbar breadcrumb + "Mark as read"/"Mark unread" + accent "Open page ↗" |
| Cards | Referenced block: 620px, `padding: 16px 18px`, 11px kicker, serif page title, callout preview. Activity detail: `--bg-card`, `padding: 12px 14px`, uppercase label, avatar + actor + time + snippet |

| Type | Headline | Extra |
|---|---|---|
| `access_request` | "<Actor> is requesting **Can edit**" | Approve/Decline → "Approved · Can edit" / "Declined" |
| `mention` / `reply` | "<Actor> mentioned you in <Page>" / "replied in <Page>" | Quoted snippet `“ ”` |
| `system` | "<Teamspace> permissions updated" | Read-only, no actions |
| Badge | Sidebar count = unread; hidden at 0 | Recomputed after every read action |

**Interactions:** selecting a row updates the detail pane and applies `--bg-elevated` + `--border-strong`; approve/decline writes status, marks read, decrements the badge, toasts "Granted Sam Patel Can edit access" or "Declined access request"; "Mark all read" clears the badge; the detail toggle affects only the selected item; "Open page ↗" navigates to the referenced block.

**Pagination and selection (FR-068):** the list is server-driven, not a fixed sample. The first request returns 50 newest notifications plus an opaque `next_cursor`; a single "Load more" button at the end of the list appends the next 50. Cursor order is `created_at DESC, id DESC`, so pages never duplicate or skip rows. "Load more" shows a loading label while fetching, is hidden when `next_cursor` is null, and does not move the list scroll. Changing All / Unread / Mentions resets to page 1, clears the selected item, closes or empties the detail pane with "Select a notification", and writes `filter={filter}` to the query without an `item`; a selected row that disappears because of a read/approve action is cleared the same way. Selection is never retained for a row outside the current filter or unloaded page. The URL is `/w/{workspace_slug}/inbox?item={id}&filter={filter}`; an `item` not in the loaded set triggers a fresh first-page fetch and then clears if still absent.

**Responsive:** ≤1024 preview is `display: none`; **assumption**: selecting a row pushes a full-width detail view with a back control.

| State | Specification |
|---|---|
| Empty | "No notifications in this view." 12px muted, `padding: 18px 12px`; all-read state "You're all caught up." **assumption** |
| Loading / error | 4 skeleton items / "Couldn't load your inbox." + Retry **assumption** |

**Acceptance checks**
- [ ] Unread = filled accent dot; read = hollow 1px `--border-strong` dot.
- [ ] Approving removes both buttons and leaves a green pill.
- [ ] Unread filter never shows read rows; badge matches visible unread; ≤1024 shows only the list pane.
- [ ] Page 2 appends the next 50 with no duplicate or skipped row; "Load more" disappears when the cursor is exhausted.
- [ ] Changing the filter clears the selection and the detail pane; a hidden or unloaded row can never remain selected.

## 8. S6 — Quick Find

| Region | Spec |
|---|---|
| Dialog | Native `<dialog>`, 520px, `margin-top: 11vh`, `--r-lg`, `--shadow-dialog`, backdrop `--backdrop` + `blur(1.5px)` |
| Input row | 40px, `padding: 0 12px`; 14px icon, 13.5px input, `.kbd` "Esc" |
| Chips | `padding: 7px 12px` on `--bg-card`; 21px pill visual (24px hit), 11px/500; active accent tint + border |
| Results | `max-height: 310px`, `padding: 6px`; group label 10px/600 uppercase; row `padding: 6px 8px` |
| Row | Title 12.5px/500, path 11px muted, snippet 11.5px; trailing `.kbd` "↵" |
| Footer | 28px `--bg-sidebar`; "↑↓ Navigate", "↵ Open", "Esc Close"; right meta "SQLite FTS5 · <measured>" |

**Content rules:** placeholder "Search pages, blocks, or people..."; chips "Title only", "In: Engineering" (default on), "By: Maya", "Last 30 Days", independently toggled; match title + snippet + path, or title only with that chip; highlight matches with `<mark>`; group label "Results (n)"; zero results "No matching blocks found."; **normative:** the footer reports the measured latency of the latest query (server search time plus client render), updates after each query, shows "—" before the first query, and never ships a hardcoded time; the "Recent" group appears only on an empty query and is hidden while typing.

**Interactions:** `⌘K`/`Ctrl+K` toggles from anywhere and focuses/selects the input; `↑`/`↓` move `.focused` with wrap; `↵` opens the focused result; `Esc` and backdrop click close; chips re-query immediately.

**Acceptance checks**
- [ ] Dialog is 520px and top-aligned at 11vh, never full-height.
- [ ] Arrow keys wrap; focused row uses `--bg-hover`; zero results keep input, chips, and footer visible.
- [ ] Dismissal never navigates.

## 9. S7 — Share & permissions

| Region | Spec |
|---|---|
| Dialog | 440px, `margin-top: 13vh`, `--r-lg` |
| Head | `padding: 11px 14px 0` on `--bg-card`; "Share “Q4 Architecture Spec”" 13.5px/600; tabs Share / Publish |
| Invite | 26px input + accent "Invite"; placeholder "Invite people or emails..." |
| People | 10.5px caps label; rows `gap: 7px`; 24px avatar, name 12.5px/500, sub 11px muted |
| Selects | 24px, 11.5px; Full access / Can edit / Can comment / Can view |
| General access | Bordered `--bg-card` box; "Everyone at Acme Metis" + "Workspace members can find and open"; Only invited / Can view / Can comment / Can edit |
| Publish | Two switch rows + mono URL field + "Copy URL" |
| Footer | `padding: 9px 14px` on `--bg-sidebar`; "Copy link" + accent "Done" |

**Content rules:** current user row reads "Leo (You)" with email; inherited rows read "<Teamspace> · Inherited" with the sub-line in accent; invite accepts a name or email and appends "Invited just now" at Can edit; groups are not offered in v1; publish copy "Publish read-only page" / "Public view strips workspace chrome and metadata", "Allow search-engine indexing" / "Adds `robots` index directive on public route"; URL is read-only mono; **assumption**: validate and de-duplicate invites.

**Interactions:** native dialog traps focus; `Esc` and backdrop close; tabs swap panels while the footer persists; "Copy link" writes the URL, relabels "Copied!" for 1500ms, toasts "Page link copied"; publish off dims the URL to `opacity: 0.45` — **assumption**: also disable it and its Copy; selects save immediately with a toast and revert on failure **assumption**.

**Acceptance checks**
- [ ] Dialog is 440px and never exceeds `calc(100vw - 24px)`; changing access never closes it.
- [ ] Inherited rows are visually distinct and cannot exceed the workspace/ancestor level **assumption**.
- [ ] Publish off visibly suppresses the URL and Copy URL.

## 10. S8 — Settings and account

`/settings` is the settings shell; bare `/settings` redirects to `/settings/account`. Canonical children are `/settings/account`, `/settings/members`, `/settings/workspace`, `/settings/remotes`, and `/settings/mcp` (teamspaces removed per ADR-033); appearance lives inside Account. The wireframe evidences only the sidebar footer controls, so everything below except theme and density is **assumption** required by FR-092/093/096.

| Region | Spec |
|---|---|
| Shell | App shell retained; section nav 200px on `--bg-sidebar` with 26px rows; content `max-width: 720px`, `padding: 24px 36px 56px`; at ≤1024 the section nav becomes a horizontal tab strip |
| Header | Serif H1 "Settings" 25px; section title 17px; helper text 12px `--ink-secondary` |
| Account | 24px avatar + initials, display name, email (verified badge), timezone select; Save enabled only when dirty |
| Password | Current, new, confirm inputs at 26px; 12–128 characters, no composition rules; inline mismatch and wrong-password errors; success toast "Password changed" |
| Sessions | 30px rows: device/browser, masked IP, last active, "This device"; "Sign out all devices" danger button (FR-093) |
| MFA — P1, feature-flagged | TOTP enrollment: QR + secret, 6-digit verify, 10 single-use recovery codes; enabling needs the current password; disabling needs a valid code. Flag off hides the section and every route to it (FR-096) |
| Members | Invite by email; 30px table of name, email, role select Owner/Admin/Member; remove member; ownership transfer lives in the danger zone. Only Owner/Admin may view or mutate (FR-092) |
| Workspace | Name, slug, timezone, export; changes validate slug uniqueness and show inline errors |
| Appearance (Account) | Theme Light / Dark / System (`prefers-color-scheme` for System and first run); density Compact / Tight, with Tight behind a flag and default off (ADR-019) |
| Danger zone | Leave workspace, transfer ownership, delete workspace; delete requires typing the exact workspace slug; the sole Owner cannot leave or be removed |

**Content rules:** role changes and removals save immediately with a toast and roll back on failure; the last Owner cannot be demoted; session rows are read-only except the global sign-out; MFA recovery codes are shown once and stored hashed; a Member deep-linking to a workspace-only section gets 403 with "You don't have access to workspace settings" and no member data. Theme and density also remain available from the sidebar footer: theme names the destination and density names the resulting state, standardized on "current state" in §8 of the design system.

| State | Specification |
|---|---|
| Loading | Section skeleton at final height; section nav remains usable **assumption** |
| Error | Section-level "Couldn't load these settings." + Retry; other sections still render **assumption** |
| Saving / saved | Controls disable during submit; success toast; failure restores the previous value and shows the server message |
| Forbidden | Member and non-owner/admin views show the 403 panel, not a disabled form |
| MFA flag off | No nav item, no route, no mention in account copy |

**Acceptance checks**
- [ ] A Member cannot open Members or Workspace settings, and no role control is rendered anywhere (FR-092).
- [ ] "Sign out all devices" revokes every session: other sessions return 401 on their next request and the current browser lands on `/login` (FR-093).
- [ ] With the MFA flag off the section and route are absent; with it on, enrollment requires a valid code and each recovery code works once (FR-096, P1).
- [ ] Theme and density persist across reload; a first visit with no stored choice follows `prefers-color-scheme`.
- [ ] Danger-zone destructive actions require the exact slug, and the sole Owner cannot leave or delete the workspace.

## 11. S9 — System states

| State | Placement | Spec |
|---|---|---|
| Toast | `bottom: 14px`, `right: 16px` | `--ink-primary` bg, `--bg-canvas` text, 11.5px/500, `--shadow-popover`, fade + 6px rise, auto-hide 1900ms, `role="status"` `aria-live="polite"` |
| Empty | In place of the list | 12px `--ink-secondary`, `padding: 18px 12px`, one sentence + optional action; search variant "No matching blocks found." keeps chips |
| Loading | In place of content | Skeletons at final height; no spinner under 300ms **assumption** |
| Error | Section level | One sentence, cause-free, + "Retry"; never blocks navigation **assumption** |
| Offline | Version pill + one banner; page body | Reads render the last successful snapshot; "v14 · offline"; "Offline. Read-only until the connection returns." Writes, add-block, and property edits are disabled; only transient request retries run. No queued offline editing, no IndexedDB, no service worker (ADR-007) |
| Denied | Page body | "You don't have access to this page." + "Request access" **assumption** |

**Acceptance checks**
- [ ] Toasts never cover the reply input or Share footer actions; only one is visible at a time.
- [ ] A new message replaces the old and restarts the 1900ms timer.
- [ ] Error copy never exposes stack traces, SQL, or paths; skeletons reserve final height.
- [ ] Offline renders the last snapshot, disables every write affordance, and never claims a queued edit or a future sync.

## 12. Component inventory

| Component | Where used | States | Notes |
|---|---|---|---|
| App shell | all | — | `100vh`, `overflow: hidden` |
| Sidebar | all | expanded, `mobile-open` | 224px (212 tight) |
| Brand + new page | sidebar | hover | 19px serif mark; toast on create |
| Quick Find trigger | sidebar | hover, focus | 26px, `.kbd` |
| Nav section header | sidebar | expanded, collapsed | 10px caps, chevron |
| Nav item + tree caret | sidebar | default, hover, active, nested | 26px; ellipsis label |
| Count badge + team dot | sidebar, favorites | value, `hidden` | 15px accent pill; 6px dot, 2px radius |
| Workspace switcher | sidebar footer | hover | Avatar + plan line |
| Micro toggle | sidebar footer | theme, density | 22px visual, 24px hit target |
| Topbar + breadcrumbs | all | default, truncated | 38px, 14px padding; "/" separators |
| Avatar stack / dot | topbar, comments | 1–4, overlapping | 22px, −5px, 1.5px canvas ring |
| Button (secondary) | many | default, hover, focus, disabled | 25px |
| Accent button | Send, Invite, Approve, Open page, Done, Save | default, hover, focus | `--on-accent` label; fill `--accent-ink` (light) / `--accent` (dark) |
| Ghost / icon button | Comments, Mark all read, closes | default, hover, `.active` | 25px; 22px xs visual in a 24px hit target |
| Danger button | destructive confirms | default, hover | **assumption** — no token |
| Page icon + H1 | page, home | rest, focus | 24px square; serif 25/1.2, 23px on Home |
| Meta pill | page | synced, offline | 19px |
| Callout | page, home, inbox | note, info, plus | 2.5px accent left rule |
| To-do list + checkbox | page, home | open, done, hover | 14px box in a 24px hit target |
| Paragraph + lease | page | rest, leased | 17px lease pill |
| Code block | page | default, copied | 26px header |
| Database toolbar | page | table, board, list | H2 + tabs 20px visual, 24px hit; Filter/Sort cycles; wraps |
| Data table | page, home | default, hover, empty | 30px rows |
| Status pill | table, board, list, inbox | In Progress, To Do, Done | 19px, 5px dot |
| Priority tag | table, board, list | P0, P1 | Mono 10.5px |
| Owner chip | table | — | 17px avatar |
| Board column / card / list row | database | 0..n, hover | Equal thirds; card 8px 9px; row 30px |
| Row detail page + properties | row detail | full page, read-only, loading, error | Canonical `/w/{ws}/p/{id}`; 720px property grid |
| Row side panel | row detail | open, closed, dirty, conflict | 420px; Esc closes; same record as full page |
| Property editor | row detail, collection schema | display, edit, invalid, saving, conflict | Text/number/select/status/date/person/checkbox; type-change warning |
| Add-block + slash menu | page | closed, open | 220px popover |
| Right drawer | page | open, hidden, overlay | 272px |
| Drawer tabs | drawer | comments, backlinks | 1.5px accent |
| Anchor banner | drawer | anchored, resolved | `block b1` |
| Comment card + reply | drawer, inbox | default, resolved | 23px indent |
| Backlink card | drawer | hover | Title / path / snippet |
| Section kicker + recent card | home | hover | 11px caps; 4→2 at 1080 |
| Favorite row | home | hover | 30px |
| Inbox list + filter tabs | inbox | all, unread, mentions; resets on change | 310px pane; selection clears when filter changes |
| Notification item + actions | inbox | unread, read, selected, hover, pending, approved, declined | 9px 10px; action buttons 22px visual, 24px hit; toast |
| Inbox pagination | inbox | idle, loading, exhausted | 50 per page, cursor-based "Load more"; no infinite scroll |
| Inbox preview + cards | inbox | populated, empty, cleared | 620px max; placeholder when no selection |
| Settings shell + section nav | settings | account, members, workspace, remotes, mcp | 200px nav; 720px content; stack at ≤1024 |
| Settings forms + session rows | settings/account | idle, dirty, saving, saved, error, forbidden | 26px inputs; 30px session rows |
| MFA panel | settings/account | flag off, enroll, verify, recovery, disabled | P1; feature-flagged |
| Member row + role select | settings/members | owner, admin, member, pending, forbidden | 24px select; Owner/Admin only |
| Danger zone | settings | idle, confirm, blocked | Exact-slug confirmation; sole Owner blocked |
| Dialog | quick find, share | open, closed | Native `<dialog>` |
| Quick Find result + chips | quick find | hover, focused, active | Trailing ↵ |
| Access row + select | share | full/edit/comment/view | 24px select |
| Switch + publish URL | share publish | on, off; enabled, suppressed | 30×17; URL `opacity: 0.45` |
| Toast | global | hidden, show | 1900ms |
| Kbd + highlight mark | sidebar, search, slash | — | Mono 10px; accent tint |
| Empty / loading / error | all | — | 12px muted; skeletons at final height **assumption** |
| Tooltip | icons, avatars | — | **assumption** — only `title=` today |

## 13. Known drift and resolution status

Items marked **Fixed** are corrected in this document; they must not reappear in implementation. The rest remain implementation notes or wireframe-only artifacts.

| # | Observation | Status |
|---|---|---|
| 1 | Two nav items carry `.active` for the same page (Favorites and Engineering) | Implementation note: duplicate active state; select by page id |
| 2 | "Heading 1" inserts `<h2 class="doc-h2">` | Implementation note: command and output level disagree |
| 3 | Close/new buttons use `.btn-ghost .btn-xs` without `.btn` | Implementation note: base button geometry bypassed |
| 4 | Replies are authored as "Maya" while the session user is "Leo (You)" | Implementation note: wrong author |
| 5 | Sam Patel reuses `.av-e`, Elena's swatch | Implementation note: avatar colour is not identity-derived |
| 6 | Quick Find's footer time and the "Recent" group are hardcoded | **Fixed** (§8: measured latency on every query; Recent shows real history only on an empty query) |
| 7 | Inbox selection survives filtering; due dates zero-pad ("Dec 02") but recents do not ("Nov 24") | **Fixed for selection** (§7: filter clears selection and detail); two date formats remain an implementation note |
| 8 | Theme toggle labels the destination, density toggle labels the current state | Implementation note: standardize on current state in 04 §8 |
| 9 | Sidebar breakpoint was declared at ≤820px | **Fixed** (§2, §6, §7, and 04 §4: off-canvas at ≤1024px) |
| 10 | Thread resolve said the topbar count does not change | **Fixed** (§3, §5: resolve decrements, reopen increments; FR-053) |
| 11 | The embedded view was described as a property of the block | **Fixed** (§4: collection owns views; the embed stores `view_id`) |

**Remaining implementation notes:** items 1–5 and 8, and date-format unification in item 7.

## Open questions

1. Does one page appear in both Favorites and the Pages tree, or does the sidebar de-duplicate?
2. Should Filter/Sort become menus once more than three values exist?
3. Is the reply author always the session user, and are comments editable or deletable?
4. Are backlinks permission-filtered, and does "Backlinks (3)" reflect the filtered set?
