# 01 — Requirements

Requirement IDs are stable; never renumber, supersede with a new ID. Priority: **P0** = v1 launch blocker, **P1** = v1 if the milestone holds, **P2** = explicitly deferred within v1. Every FR traces to a wireframe surface or is marked as a platform prerequisite.

## Functional requirements

### Workspace & navigation

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-001 | Create a workspace; the creator becomes its Owner and lands on Home | [wf: workspace switcher] | P0 | Creating a workspace yields a workspace row, an Owner membership, and a rendered Home screen. |
| FR-002 | Switch between workspaces from the sidebar footer; remember the last-used workspace per member | [wf: workspace switcher] | P0 | Reloading after a switch returns to the same workspace and screen. |
| FR-003 | Sidebar exposes Quick Find, Inbox, Home, Favorites, Teamspaces, and Private; section collapse state persists per member | [wf: sidebar] | P0 | Collapsing a section and reloading preserves the collapsed state. |
| FR-004 | Inbox nav item shows unread count and hides the badge at zero | [wf: sidebar] | P0 | Badge equals the unread notification count and is absent when that count is 0. |
| FR-005 | "New page" creates an untitled page in the current context (teamspace or Private) and opens it | [wf: sidebar: new page] | P0 | After creation the page exists, is focused in the title field, and is reachable from the sidebar. |
| FR-006 | Breadcrumbs render the full ancestry from workspace to current page; every ancestor segment is a link | [wf: topbar] | P0 | Breadcrumb text equals the page ancestry and clicking a segment navigates to that ancestor. |
| FR-007 | Browser back/forward restores the previous screen, page, and scroll offset | [wf: topbar] | P1 | Back after scrolling returns to the same page at the previous offset. |
| FR-008 | Favorite/unfavorite a page or teamspace; favorites appear in the sidebar and on Home | [wf: sidebar: favorites], [wf: home] | P0 | Toggling favorite updates both the sidebar section and the Home favorites list without reload. |
| FR-009 | Pin a page into a teamspace's navigation list independent of its tree depth | [wf: sidebar: teamspaces] | P1 | A pinned nested page appears as a teamspace nav row and its breadcrumb still shows full ancestry. |
| FR-010 | Toggle Light Paper / Warm Dark; persist per member across sessions | [wf: workspace footer: theme] | P1 | Reloading preserves the chosen theme with no flash of the other theme. |
| FR-011 | Toggle Compact / Tight density; persist per member | [wf: workspace footer: density] | P2 | Density change applies within one frame and survives reload. |
| FR-012 | Below 1024px, the sidebar collapses to an overlay opened by the top-bar menu button | [wf: topbar: menu] | P1 | At 900px the sidebar is hidden until the menu button is pressed, and Esc closes it. |

### Pages & blocks

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-013 | Create a page with a title and empty body in a teamspace or Private space | [wf: sidebar], [wf: page editor] | P0 | A created page has a unique ID, an owner, a parent container, and an empty editable body. |
| FR-014 | Rename a page inline from the title; the title updates everywhere without reload | [wf: page editor: title] | P0 | Renaming updates the sidebar row, breadcrumb, and page document title after save. |
| FR-015 | Canonical page URLs use the opaque page ID (`/w/{workspace_slug}/p/{page_id}`); the human-readable slug is cosmetic and a legacy `/p/{slug}` 301s to canonical | [wf: share: copy link] | P0 | Opening a pre-rename `/p/{slug}` URL resolves to the page via 301 and the canonical URL is unchanged by the rename. |
| FR-016 | Create a subpage from the page menu and from the `/` menu; page nesting is capped at 10 levels | [wf: breadcrumb ancestry] | P1 | A subpage's breadcrumb includes its parent, permissions default to inherited, and an 11th level returns 422. |
| FR-017 | Page body is an ordered block stack; order persists across reload and clients | [wf: page editor: block stack] | P0 | Reordering blocks and reloading yields the identical order on a second client. |
| FR-018 | Insert a block from the add-block row or by typing `/` at the start of an empty block | [wf: slash menu] | P0 | Both entry points open the same menu and insert at the caret position. |
| FR-019 | Slash menu filters by typed text and supports ↑/↓/Enter/Esc | [wf: slash menu] | P0 | Typing "co" narrows to code/callout and Enter inserts the highlighted item. |
| FR-020 | Reorder blocks by drag handle and by keyboard (⌥↑/⌥↓); the move persists | [wf: page editor] | P0 | A keyboard move survives reload and emits exactly one structural transaction. |
| FR-021 | Indent/outdent a block with Tab/Shift+Tab, capped at 5 levels (0–4) | [wf: page editor] | P1 | Indenting a block nests it under its predecessor; a sixth indent is rejected with a toast. |
| FR-022 | Enter splits a block at the caret; Backspace at block start merges into the previous block | [wf: page editor] | P0 | Split-then-merge restores the original text exactly. |
| FR-023 | Delete a block from its handle menu; undo restores it in place | [wf: page editor] | P0 | Deleted block disappears immediately and ⌘Z restores it at the same index. |
| FR-024 | To-do blocks toggle done state; done items render struck through and muted | [wf: page editor: checklist] | P0 | Toggling persists the boolean and the visual state survives reload. |
| FR-025 | Code blocks record a language, render highlighted, and offer Copy | [wf: page editor: code block] | P0 | Copy places the exact block text on the clipboard and shows a confirmation toast. |
| FR-026 | Callout blocks render an icon, an emphasis rule, and rich inline content | [wf: page editor: callout] | P1 | A callout keeps its icon and body after reload and prints without the rule bleeding. |
| FR-027 | Page header shows last-updated relative time, owning teamspace, version, and sync state | [wf: page meta] | P0 | The pill reads `v{n} · synced` after a successful save and `v{n} · saving` while pending. |
| FR-028 | Undo/redo covers text, block, and formatting actions within the session; property and comment undo are deferred | [wf: page editor] | P1 | ⌘Z after a formatting change restores the prior spans; redo reapplies it. |

### Rich text

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-029 | Inline bold, italic, strikethrough, inline code, and links via shortcuts and a selection toolbar | [wf: page editor: paragraph] | P0 | Each mark round-trips through save/reload and renders in exported HTML. |
| FR-030 | Markdown input rules: `#`, `##`, `-`, `[]`, `>`, triple backtick, and `---` convert on space/Enter | [wf: slash menu hints] | P0 | Typing `## ` at block start converts to a heading without opening the menu. |
| FR-031 | `@` mentions search workspace members and insert an inline chip that notifies the person | [wf: inbox: mention] | P0 | Mentioning a member creates a mention notification within 2s and renders the name as a chip. |
| FR-032 | Insert a link to another page with the link picker; the target page lists the source under Backlinks | [wf: comment drawer: backlinks] | P1 | Linking page A from page B adds B to A's backlink list with a snippet. |
| FR-033 | Paste sanitizes HTML to the allowed mark set; pasting Markdown converts to blocks | [wf: page editor] | P0 | Pasting a script-bearing HTML fragment inserts text and no executable markup. |
| FR-034 | Selection toolbar appears within 200ms on non-empty selection and hides on scroll | [wf: page editor] | P1 | Selecting text shows bold/italic/strike/code/link and Esc dismisses it. |
| FR-035 | Focusing a text region acquires a 15s single-writer lease; typing renews it and blur/idle releases it | [wf: page editor: lease pill] | P0 | A second client cannot commit to a leased region and sees the lease holder's name. |
| FR-036 | A held region displays the collaborator's pill inline without shifting text layout | [wf: page editor: lease pill] | P0 | The pill overlays the region and the paragraph's line count does not change. |
| FR-037 | A rejected write due to an expired lease (taken over only after expiry plus 3s grace) surfaces a conflict toast and reloads the region | [wf: page editor] | P0 | Forcing a lease race yields one winner, one toast, and no lost text on either client; no client can steal a live lease. |

### Databases, collections & views

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-038 | Create a collection as a standalone page or as an embedded block inside a page | [wf: task tracker] | P0 | An embedded collection and its standalone page render the same rows and views. |
| FR-039 | Properties support exactly eight types: title, text, number, select, status, date, person, and checkbox | [wf: task tracker: table] | P0 | Each type round-trips a value and validates input at the cell boundary; other types are reserved and not exposed. |
| FR-040 | Table view renders configured columns and supports inline cell editing | [wf: task tracker: table] | P0 | Editing a cell commits on blur/Enter and reverts on Esc. |
| FR-041 | Board view groups rows by a select/status property into columns with counts | [wf: task tracker: board] | P0 | Board columns match the property's options and each card shows title, ID, priority, owner. |
| FR-042 | List view renders a dense, single-line-per-row layout with secondary metadata | [wf: task tracker: list] | P0 | List view shows every filtered row and opens the same row detail as table view. |
| FR-043 | View tabs switch Table/Board/List and remember the last view per collection per member | [wf: task tracker: tabs] | P0 | Reloading a collection reopens the last view with the same filter and sort. |
| FR-044 | Filter rows by property values; a quick filter cycles All/Active/Done | [wf: task tracker: filter] | P0 | Filtering removes non-matching rows from every view without mutating data. |
| FR-045 | Sort by any sortable property ascending/descending, with a stable tiebreak on ID | [wf: task tracker: sort] | P0 | Sorting by status yields deterministic order across reloads. |
| FR-046 | Add a row inline; auto-assign a human-readable ID (`MET-###`) per collection | [wf: task tracker], [wf: home: table] | P0 | Two concurrent row creations receive distinct sequential IDs. |
| FR-047 | Open a row as a detail page with its properties and a block body | [wf: task tracker] | P1 | Clicking a row title opens a URL-addressable detail view with editable properties. |
| FR-048 | Save named views with their own filter, sort, visible properties, and URL | [wf: task tracker: tabs] | P1 | A saved view is shareable by URL and restores its configuration for another member. |
| FR-049 | Dragging a board card between columns updates the grouped property and records the move | [wf: task tracker: board] | P1 | Drop commits the new option, reorders the card, and survives reload. |
| FR-050 | Add, rename, reorder, and delete properties; changing a type warns about lossy conversion | [wf: task tracker] | P1 | Deleting a property removes its column from all views after confirmation. |

### Comments & backlinks

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-051 | Comment on a block or page; the thread records the anchor block ID | [wf: comment drawer] | P0 | A block comment shows `Anchored on block {id}` and survives block reordering. |
| FR-052 | Threads show author, avatar, relative time, and replies in chronological order | [wf: comment drawer] | P0 | A reply appears at the end of the thread with "Just now" and the correct author. |
| FR-053 | Resolve and reopen a thread; resolved threads are muted and excluded from the open count | [wf: comment drawer: resolve] | P0 | Resolving toggles the button to Reopen and decrements the top-bar comment count. |
| FR-054 | Reply composer rejects empty and whitespace-only submissions | [wf: comment drawer: reply] | P0 | Pressing Send with spaces sends nothing and keeps focus in the input. |
| FR-055 | Top bar shows the open comment count for the current page and updates live | [wf: topbar: comments] | P0 | Adding or resolving a thread changes the count without reload. |
| FR-056 | Backlinks tab lists referring pages with title, path, and highlighted snippet; each row navigates | [wf: comment drawer: backlinks] | P0 | The list length matches the number of pages linking to this page, and clicking opens the source. |
| FR-057 | Commenting requires Can comment or higher; viewers see threads read-only | [wf: share modal] | P0 | A viewer sees no reply input and a direct POST returns 403. |
| FR-058 | Authors can edit/delete their own comments; workspace admins can delete any comment | [wf: comment drawer] | P1 | Edited comments show an "edited" marker; deletion leaves a tombstone for replies. |

### Inbox & notifications

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-059 | Inbox lists notifications newest first with actor, action, target, time, and unread dot | [wf: inbox] | P0 | Ordering is by created_at descending and unread rows carry a visible dot. |
| FR-060 | Filter tabs All / Unread / Mentions, with counts derived from live data | [wf: inbox: tabs] | P0 | Switching tabs filters the list and preserves the selected preview when still visible. |
| FR-061 | Mark all visible notifications read in one action | [wf: inbox: mark all read] | P0 | After the action the badge is 0 and every visible row loses its unread dot. |
| FR-062 | Toggle a single notification read/unread from the preview pane | [wf: inbox: preview] | P0 | The row state and badge update in the same interaction. |
| FR-063 | Notification types: mention, thread reply, access request, and system/permission change | [wf: inbox] | P0 | Each type renders its own headline pattern and only access requests render actions. |
| FR-064 | Preview pane shows breadcrumb, referenced block excerpt, and activity detail | [wf: inbox: preview] | P0 | Selecting a row renders the target breadcrumb and its block text within 200ms. |
| FR-065 | Open page from a notification deep-links to the page and, when anchored, to the block | [wf: inbox: open page] | P0 | Opening a mention scrolls the target block into view and highlights it briefly. |
| FR-066 | Approve or decline an access request inline; approval grants the requested level | [wf: inbox: access request] | P0 | Approving grants access immediately, marks the notification read, and notifies the requester. |
| FR-067 | Unread badge reflects the true unread count across tabs and devices | [wf: sidebar: inbox badge] | P0 | Reading on one client updates the badge on another within 5s. |
| FR-068 | Notifications are retained 90 days and paginated at 50 per page | [wf: inbox] | P1 | Page 2 loads the next 50 without duplicating or skipping rows. |

### Search

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-069 | Quick Find searches page titles, block text, and paths from one input | [wf: quick find] | P0 | A term appearing only in body text returns its page with a matching snippet. |
| FR-070 | Filter chips restrict results by title-only, teamspace, author, and last 30 days | [wf: quick find: chips] | P0 | Combining "In: Engineering" and "By: Maya" returns only pages satisfying both. |
| FR-071 | Results show title, path, and snippet with every query term highlighted | [wf: quick find: results] | P0 | Each occurrence of the query is wrapped in a highlight mark, case-insensitively. |
| FR-072 | ↑/↓ move focus, Enter opens, Esc closes; focus is trapped while open | [wf: quick find: footer] | P0 | Keyboard-only users can open a result without touching the mouse. |
| FR-073 | Empty query shows a Recent group of last-opened pages | [wf: quick find: recent] | P1 | Recent order matches actual open history for the member. |
| FR-074 | Search results never include objects the requester cannot view | [wf: quick find] | P0 | A private page is absent from another member's results and from direct result URLs. |
| FR-075 | Full search page at `/w/{ws}/search` exposes the same filters, result count, and pagination | [wf: quick find] | P1 | URL query parameters reproduce the result set exactly. |
| FR-076 | Index updates within 2s of a committed write; p95 query ≤30ms at 100k blocks | [wf: quick find: footer] | P0 | Benchmark meets both budgets on the reference corpus. |

### Sharing & permissions

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-077 | Four access levels: Full access, Can edit, Can comment, Can view | [wf: share modal] | P0 | Each level permits exactly its capability set in the authorization matrix and nothing more. |
| FR-078 | Invite a person by email at a chosen page level: an existing workspace member is granted immediately, an unknown email receives a workspace invite carrying that page grant (pending until accepted). Groups are not supported in v1 | [wf: share modal: invite] | P0 | An invited email receives a join link, the pending grant is visible, and acceptance applies exactly the chosen level. |
| FR-079 | People-with-access list supports changing a level and removing access | [wf: share modal: access list] | P0 | Changing a level takes effect within 5s and removal revokes the next request. |
| FR-080 | Inherited grants render distinctly with their source; they are changed at the source, not locally | [wf: share modal: inherited row] | P0 | The inherited row is read-only and links to the teamspace share dialog. |
| FR-081 | General access: Only invited / Can view / Can comment / Can edit for workspace members | [wf: share modal: general access] | P0 | Setting "Can view" lets any workspace member open the page but not edit it. |
| FR-082 | Copy page link from the share dialog and from the page menu | [wf: share modal: copy link] | P0 | The copied URL opens the same page for a member with access and 403/404 for others. |
| FR-083 | Create a view/comment-only share link with an unguessable token, optional expiry, optional password, and optional revocation; it never creates a session | Platform prerequisite | P1 | A revoked or expired token returns 410 and is absent from search results; using the link grants no session cookie. |
| FR-084 | Publish a read-only public page that strips workspace chrome and metadata | [wf: share modal: publish] | P1 | The `/pub/{slug}` route renders content only, with no sidebar, comments, or member data. |
| FR-085 | Toggle search-engine indexing; when off, send `noindex, nofollow` | [wf: share modal: indexing] | P1 | Response headers/meta reflect the toggle immediately. |
| FR-086 | Unpublishing revokes the public URL immediately and keeps the page private | [wf: share modal: publish] | P1 | The former public URL returns 404 within 5s of unpublishing. |
| FR-087 | Any ACL change bumps the workspace `acl_epoch` and invalidates cached decisions within 5s | [wf: inbox: acl_epoch] | P0 | A revoked session cannot fetch the page on its next request. |
| FR-088 | A member denied a page can request access with a level and optional note; owners/admins approve or decline in Inbox | [wf: inbox: access request] | P0 | The request creates one notification, and approval/decline resolves it exactly once. |

### Auth & sessions

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-089 | Sign up and sign in with email + password; email verification is required before invite acceptance | [wf: share modal: email] | P0 | An unverified account cannot accept an invite until the verification link is used. |
| FR-090 | Accepting an invite joins the existing account or creates one, then lands on the invited page | [wf: inbox] | P0 | A new invitee ends on the shared page with the granted level, not on a generic dashboard. |
| FR-091 | Session cookie is HttpOnly, Secure, SameSite=Lax, with a 30-day absolute expiry and a 7-day idle timeout | Platform prerequisite | P0 | The cookie is absent from `document.cookie` and expires 30 days after issue or 7 days after the last request, whichever comes first. |
| FR-092 | Workspace roles: Owner, Admin, Member; only Owner/Admin manage workspace membership and workspace settings, while page-level sharing follows FR-077–FR-081 | [wf: workspace footer] | P0 | A Member cannot open workspace settings or change another member's level. |
| FR-093 | Sign out all devices from account settings | [wf: session] | P1 | All other sessions receive 401 on their next request. |
| FR-094 | Password reset via single-use token with a 30-minute TTL | Platform prerequisite | P0 | A used or expired token cannot reset a password. |
| FR-095 | Rate-limit sign-in, reset, and invite endpoints per IP and per account | Platform prerequisite | P0 | The 11th failed sign-in in a minute returns 429 with `Retry-After`. |
| FR-096 | Optional TOTP MFA for Owners and Admins | Platform prerequisite | P2 | Enabling MFA requires a code on every new session and recovery codes are single-use. |

### Files & media

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-097 | Upload images and files by drag-drop, paste, or `/file`; default cap 25 MiB per file | [wf: page editor] | P1 | An oversized upload is rejected client-side with a size message and no partial file. |
| FR-098 | Serve files only through an ACL-checked route; signed URLs are limited to exports | [wf: page editor] | P0 | Copying a file URL into a private window without a session returns 403. |
| FR-099 | Image blocks render inline with alt text and an optional caption | [wf: page editor] | P1 | Alt text is editable and exposed to assistive technology. |
| FR-100 | File blocks show name, size, type, and a download action | [wf: page editor] | P1 | Download returns the original bytes with the correct content type. |
| FR-101 | Orphaned blobs are garbage-collected 30 days after their last reference is removed | Platform prerequisite | P2 | A blob unreferenced for 30 days is deleted; a referenced one is never collected. |

### Offline & sync

| ID | Requirement | Source | Pri | Acceptance criterion |
|---|---|---|---|---|
| FR-102 | Edits apply optimistically and are acknowledged with a monotonically increasing page version | [wf: page meta] | P0 | The pill advances by one per committed transaction and never regresses. |
| FR-103 | Writes are batched into idempotent transactions with client-generated IDs; retries never duplicate | [wf: page editor: tx queue] | P0 | Replaying the same batch twice produces one committed change. |
| FR-104 | Server pushes version invalidation over WebSocket; stale clients get a reload prompt instead of silent overwrite | [wf: page editor] | P0 | A second client sees "Updated elsewhere · Reload" and its stale buffer is preserved. |
| FR-105 | Presence shows an avatar stack of members viewing the page; updates within 5s; no cursors or selections | [wf: topbar: avatars] | P0 | Opening a page adds the member within 5s and closing removes them within 10s. |
| FR-106 | Connection loss shows a non-blocking banner; reads come from the last snapshot; in-flight edits retry for up to 5 minutes and are not durable across a refresh | [wf: page editor; wf: offline notice] | P1 | Going offline keeps the page readable; edits attempted during the outage either retry on reconnect or are explicitly discarded with a message. |
| FR-107 | A write rejected on version conflict opens a conflict card: keep mine, keep theirs, or open both | [wf: page editor] | P1 | Choosing "keep mine" commits exactly one version and clears the card. |
| FR-108 | Sync state pill exposes `synced`, `saving`, `offline`, and `conflict` distinctly | [wf: page meta] | P0 | Each state is reachable in a test harness and announced via `aria-live`. |

## Non-functional requirements

| ID | Requirement | Target / acceptance |
|---|---|---|
| NFR-001 | Page TTFB | p95 ≤200ms server-side at 50 concurrent editors; p99 ≤500ms |
| NFR-002 | Interaction latency | Keystroke-to-paint ≤50ms; block insert ≤100ms; menu open ≤100ms on reference hardware |
| NFR-003 | Save acknowledgement | p95 ≤400ms; no acknowledgement before WAL fsync |
| NFR-004 | Search | p95 ≤30ms at 100k blocks; index freshness ≤2s; measured in CI benchmark |
| NFR-005 | Availability | 99.5% monthly for a single-node deployment; 99.9% after HA |
| NFR-006 | Durability | SQLite WAL with `synchronous=FULL`; committed writes survive process kill |
| NFR-007 | Backup | `VACUUM INTO` snapshot every 15 min, off-host; DB and blob manifest captured together |
| NFR-008 | Recovery | RPO ≤15 min, RTO ≤60 min; quarterly restore drill recorded with timings |
| NFR-009 | Security | OWASP ASVS L2; strict CSP with no inline script or nonce; CSRF tokens on all mutations; no secrets in logs |
| NFR-010 | Transport & secrets | TLS 1.3 preferred (1.2 minimum), HSTS, encrypted secrets at rest, hashed share tokens |
| NFR-011 | Accessibility | WCAG 2.2 AA: keyboard-only operation, visible focus, 4.5:1 text contrast, reduced-motion support, no color-only status |
| NFR-012 | Browser support | Last 2 stable versions of Chrome, Edge, Firefox, Safari; no IE; graceful read-only fallback if JS fails |
| NFR-013 | Responsive | Full editing ≥1024px; 768–1023px collapsible sidebar; <768px read-only page view (web, not a mobile app) |
| NFR-014 | Internationalization | UTF-8 end to end; all strings externalized; English at launch; layout tolerates 30% string expansion; RTL-safe CSS logical properties |
| NFR-015 | Observability | Structured JSON logs with request ID; RED metrics; p50/p95/p99 histograms; error-rate alert at 1% over 5 min |
| NFR-016 | Deployment footprint | One shared Go codebase (`internal/*` + embedded `web/*`) producing: (a) `cmd/metis-desktop` (Wails v3 standalone desktop app running 100% in-process with **no listening port** and zero external services) and (b) `cmd/metis` (`CGO_ENABLED=0` static sharing server & CLI runnable anywhere via bare binary, `.deb`/`.rpm`, or Docker Compose on 2 vCPU/4GB; SMTP relay required only in production server mode, with console mailer / Mailpit in dev) |
| NFR-017 | Scale | 1 workspace, 10k pages, 1M blocks, 250 members, 50 concurrent editors and 50 rps reads at launch per node within footprint |
| NFR-018 | Data portability | Full workspace export (Markdown + JSON + original blobs) generated within 24h of request |
| NFR-019 | Retention | Trashed content purged after 30 days; notifications after 90; audit events kept 400 days |
| NFR-020 | Auditability | Privilege changes, exports, restores, and deletions are append-only audit events with actor, target, and timestamp |
| NFR-021 | Time handling | Store UTC; render relative times and workspace-local dates; never trust client clocks for ordering |
| NFR-022 | Print/export | Any page prints with chrome removed, comments excluded, and code blocks not split across pages |

## Traceability notes

- **Platform prerequisites and inferred behavior** (no dedicated screen, required by the flow): FR-007, FR-009, FR-015, FR-021, FR-028, FR-047, FR-058, FR-068, FR-075, FR-083, FR-087, FR-091, FR-093, FR-094, FR-095, FR-096, FR-101, FR-106, FR-107.
- **Assumptions:** email+password auth with verification (FR-089); share-link expiry (FR-083); 25 MiB upload cap (FR-097); 5-level block indent cap, 0–4 (FR-021); 50-per-page inbox (FR-068). Email is limited to verification, password reset, and workspace invites. Each is a reversible product decision, not a wireframe mandate.
- **Deliberately excluded from v1:** CRDT co-editing, live cursors, public API, API tokens, webhooks, automations, relations, rollups, formulas, calendar/gallery views, AI, email notification/digest delivery, guest accounts, SSO, and durable offline editing in the browser. FR-106 covers read-only degradation plus a short transient retry only.

## Open questions

1. Is version history a v1 UI (browse/diff/restore), or storage-only for conflict recovery?
2. Do comment threads support attachments in v1, or text only?
3. Do mentions also send an email digest, or is Inbox the only channel? (Resolved: Inbox only; email is limited to verification, reset, and invites.)
4. Is a share link ever editable, or always read-only?
5. Can a page be shared with a member outside the workspace without a guest account?
6. Do we cap page nesting depth for navigation sanity, and at what number? (Resolved: hard cap 10; depth 11 returns 422.)
