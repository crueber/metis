# 02 — Information Architecture

## Model at a glance

Metis has one tenancy boundary (workspace), one content primitive (block), and one unified navigation tree (pages, per ADR-033). Workspaces own pages directly; pages own blocks; collections own properties and views; threads own comments. Everything else — notifications, files, share links, sessions — is a scoped sidecar that points at content and inherits its access rules. There is no second content type: a database is a page with `kind = collection` plus a collection record, and the same collection can be embedded inside another page as a block.

```mermaid
flowchart TD
  WS[Workspace] -->|has many| MEM[Member]
  WS -->|contains| PG[Page]
  WS -->|has many| FIL[File]
  WS -->|has many| SL[Share link]
  WS -->|has many| NOT[Notification]
  MEM -->|holds| SES[Session]
  MEM -->|owns| PP[Private space]
  PP -->|contains| PG
  PG -->|parent of| PG
  PG -->|composed of| BL[Block]
  BL -->|embeds| COL[Collection]
  PG -->|kind = collection| COL
  COL -->|defines| PROP[Property]
  COL -->|has| VIEW[View]
  COL -->|rows are| PG
  PG -->|anchors| TH[Thread]
  TH -->|contains| CM[Comment]
  BL -->|anchors| TH
  BL -->|references| FIL
  NOT -->|points at| PG
  NOT -->|points at| TH
  SL -->|grants access to| PG
  SL -->|grants access to| COL
```

## Core objects

| Object | Identity | Owner / scope | Container? | Key fields | Notes |
|---|---|---|---|---|---|
| **Workspace** | `ws_` + UUIDv7, unique `slug` | root | Yes | name, slug, plan, `acl_epoch`, timezone, created_by | Tenancy and billing boundary; every row elsewhere carries `workspace_id` |
| **Member** | `(workspace_id, user_id)`, role | workspace | No | user_id, role (`owner`/`admin`/`member`/`guest`), status, joined_at | A user may belong to several workspaces; profile is global, role is per workspace |
| **Private space** | implicit per member | member | Yes | — | Not a separate table; lists pages whose `owner_member_id` is the member |
| **Page** | `pg_` + UUID, unique `(workspace_id, slug)` | workspace or private space | Yes | title, slug, icon, kind (`doc`/`collection`/`row`), parent_page_id, owner_member_id, edit_protected, protect_managers, version, archived_at, deleted_at | The only navigable content node; `owner_member_id` is set only on private pages (null on shared workspace pages); can contain pages, blocks, threads |
| **Block** | `bl_` + UUID | page | Sometimes | page_id, parent_block_id, order_key (base-62), type, props (JSON), version | Leaf for text/media; container for list items; depth capped at five levels (0–4) |
| **Collection** | `cl_` + UUID | page (`kind=collection`) | Yes | page_id, name, schema_version, row_id_prefix | Schema + rows; rows are pages of `kind=row` linked via `collection_id`; views belong to the collection, never to an embed block |
| **Property** | `pr_` + UUID | collection | No | name, type, config, order_key, required | Exactly eight v1 types: title, text, number, select, status, date, person, checkbox; others reserved and not exposed |
| **View** | `vw_` + UUID, unique `(collection_id, slug)` | collection | No | name, type (`table`/`board`/`list`), filter, sort, group_by, visible_properties, order | Saved configuration owned by the collection; an embed block renders views but owns none |
| **Thread** | `th_` + UUID | page | Yes | page_id, block_id (nullable), status (`open`/`resolved`), resolved_by, resolved_at | `block_id = NULL` means a page-level discussion |
| **Comment** | `cm_` + UUID | thread | No | thread_id, author_id, body, edited_at, deleted_at | Plain text + mentions only in v1; no attachments |
| **Notification** | `nt_` + UUID | member | No | recipient_id, type, actor_id, page_id, thread_id, read_at, status | Types: mention, reply, access_request, system |
| **File** | `fl_` + UUID | workspace | No | blob_key, name, mime, size, checksum, uploader_id, ref_count | Bytes live outside SQLite; metadata and references inside |
| **Share link** | `sl_` + UUID, `token_hash` | workspace | No | target_page_id, level, expires_at, revoked_at, created_by | View/comment only; token shown once, only the hash stored; never creates or upgrades a session |
| **Session** | `se_` + UUID | member | No | user_id, device_label, ip_hash, user_agent, last_seen_at, expires_at | Server-side revocable; 30-day absolute / 7-day idle; cookie holds an opaque ID |

**Naming:** "member" in the UI (and in this table's prose) is one `app_user` row. Foreign keys use the `*_id` suffix (`author_id`, `recipient_id`, `uploader_id`, `user_id`); only a private page carries `owner_member_id`, which is the one place the `_member_id` suffix is retained.

**Page vs collection.** A collection is always backed by a page so it has a title, URL, permissions, comments, and a place in the tree. Embedding that collection in another page inserts a block with `type = collection_embed` and `props.collection_id`. The embedded block renders the same rows and views; editing from either entry point mutates the same records. Deleting the collection page requires deleting or detaching every embed first (or cascades with an explicit warning).

## Hierarchy and ownership rules

1. **Workspace is the hard boundary for queries/ACLs; cross-workspace page moves are atomic (`MovePageToWorkspace`, ADR-033).** Search results, notifications, and share links never cross `workspace_id`; moving a page across writable workspaces atomically migrates its subtree while clearing cross-workspace ACLs and links.
2. **Every page belongs directly to a workspace (or a member's private space via `owner_member_id`).** `parent_page_id` adds depth inside the workspace and may be null for a root page; the page tree is capped at 10 levels and depth 11 returns 422.
3. **Pages form a tree, not a graph.** Moving a page under its own descendant is rejected. Reparenting preserves the page's slug and explicit grants, and recomputes inherited access for the whole subtree.
4. **A block belongs to exactly one page.** Nested blocks (`parent_block_id`) exist for indented blocks and list items up to five levels (0–4); a sixth indent is rejected with a toast and no row is written.
5. **Ordering is per parent**, stored as a fractional base-62 `order_key` on each child. Ties are broken by `id`. A move writes one row, not a parent array `[wf: page editor]`.
6. **Collections own schema; pages own rows.** A row page may be moved between collections only if required properties can be mapped; otherwise the move is rejected with a mapping prompt.
7. **Threads anchor to a page, optionally to a block.** If the anchor block is deleted, the thread is re-anchored to the page and labelled "anchor removed" rather than deleted.
8. **Comments belong to threads only.** There are no page-level comments outside a thread; the first comment creates the thread.
9. **Files are referenced, not owned, by blocks.** `ref_count` is derived from live references; copies add references rather than duplicating bytes.
10. **Share links target one page or collection.** Workspace-wide links are not valid in v1; general access is modelled on the object, not on a link.
11. **Notifications point at content; they do not own it.** Deleting the target leaves a notification tombstone that resolves to "no longer available".
12. **Private pages are owned by a member via `owner_member_id` on the page.** Inside a shared workspace, private pages remain isolated to their owner unless granted via `page_acl` or `general_role`; moving a private page to shared workspace access clears `owner_member_id`.

## Access resolution

Access is evaluated in layer order (ADR-033); the first layer naming the principal decides, `none` denies, and a page grant may reduce inherited access but never escalate:

1. Explicit page grant (`page_acl`) for the member.
2. Collection grant for a collection page or its rows.
3. Workspace role (`owner`/`admin`/`member`/`guest`) and page edit-protection flags (`edit_protected`, `protect_managers`).
4. Page general access (Only invited / Can view / Can comment / Can edit).
5. Deny.

Rules: the most specific layer decides; a page `comment` grant can reduce an inherited workspace `member` edit capability; a grant can never exceed the grantor's own level; there are no explicit deny entries. Only page Full or a workspace owner/admin (`manager`) may invite or change access; page Edit cannot share, publish, or change general access. Every change increments `workspace.acl_epoch`, which invalidates cached decisions and open sessions' permission snapshots within 5s `[wf: inbox: acl_epoch]`. Private pages (`owner_member_id IS NOT NULL`) ignore workspace baseline roles for non-owners unless explicitly granted via `page_acl` or `general_role`.

## URL model

Canonical host is workspace-scoped: `https://{workspace-slug}.metis.example`; single-domain installs use the same `/w/{workspace_slug}` prefix. The canonical page URL is `/w/{workspace_slug}/p/{page_id}`; the page ID is authoritative and the slug is cosmetic, so renames never change the canonical URL. Legacy `/p/{slug}` URLs 301 to canonical. Slugs are lowercase kebab-case, ≤60 chars, unique per workspace; collisions get `-2`, `-3`.

| Route | Object | Notes |
|---|---|---|
| `/` | Home | Greeting, recently visited, my tasks, favorites `[wf: home]` |
| `/w/{ws}/inbox?filter={filter}` | Inbox | Defaults to All; filter and selection live in query params |
| `/w/{ws}/inbox?item={notificationId}&filter={filter}` | Inbox + preview | Deep link to one notification; 404 if not the recipient's |
| `/w/{ws}/search?q={term}&scope={scope}&by={member}&since=30d&type=page` | Search | Reproducible result set; all filters in query params |
| `/w/{ws}/p/{page_id}` | Page (doc) | Canonical page URL `[wf: share: copy link]` |
| `/p/{slug}` | Legacy page alias | 301 to `/w/{ws}/p/{page_id}`; never canonical |
| `/w/{ws}/p/{page_id}#b-{blockId}` | Block anchor | Scrolls to and flashes the block; no separate request |
| `/w/{ws}/p/{page_id}#c-{threadId}` | Comment anchor | Opens the drawer on Comments and focuses the thread |
| `/w/{ws}/p/{page_id}?view={viewSlug}` | Collection page / saved view | Same page shell; rows are pages; unknown view slug falls back to the default view with a toast |
| `/w/{ws}/favorites` | Favorites | Full list of favorited pages |
| `/w/{ws}/settings/workspace` | Settings | Name, slug, timezone, export/import, danger zone |
| `/w/{ws}/settings/members` | Settings | Invites, roles, removal, ownership transfer |
| `/w/{ws}/settings/remotes` | Settings | Hosted Servers (cross-host OAuth 2.1 federation) |
| `/w/{ws}/settings/mcp` | Settings | MCP endpoints & OAuth 2.1 metadata |
| `/w/{ws}/settings/account` | Settings | Profile, appearance, active sessions |
| `/pub/{ws}/{id}` | Public page | Canonical published URL (CSPRNG 12-hex ID); legacy unambiguous `/pub/{slug}` fallback `[wf: share modal]` |
| `/s/{token}` | Share link | Renders the target read-only at view/comment; never creates or upgrades a session |
| `/invite/{token}` | Invite acceptance | Redirects to the invited workspace/page |
| `/auth/oidc/login` | Auth | OIDC Authorization Code + PKCE login (hosted `ModeServer`) |

Rules: workspaces are resolved from the host or the `/w/{workspace_slug}` path segment, never from a query parameter that could be swapped. Unknown slugs return 404 without revealing whether a page exists elsewhere. Archived pages resolve with an "Archived" banner and a restore action for editors; deleted pages return 410 for 30 days, then 404. Public and share routes are excluded from FTS indexing and from the member-facing search corpus.

## Navigation model

| Region | Contents | Behaviour |
|---|---|---|
| **Sidebar top** | Brand, new-page (+), Quick Find trigger with `⌘K` | New page inherits the current context; Quick Find is global `[wf: sidebar]` |
| **Core** | Inbox (unread badge), Home | Exactly two rows; Inbox badge hides at zero |
| **Favorites** | Favorited pages | Collapsible; order is manual; missing targets are pruned |
| **Pages** | Unified workspace page tree | Hierarchical pages (`>200`-page trees windowed/lazy-loaded per ADR-034) `[wf: sidebar]` |
| **Private** | Member's private pages | Lists pages whose `owner_member_id` is the member; visible only to the owner (or explicit `page_acl` grantees) |
| **Footer** | Workspace switcher (local, hosted, and `/r/<connID>` remote workspaces), theme | Switching workspace reloads the shell and preserves the equivalent screen where possible |
| **Top bar** | Breadcrumbs, presence avatars, Share, Comments (n) | Comments toggle hidden on Home/Inbox; Share hidden on Inbox `[wf: topbar]` |
| **Right drawer** | Comments / Backlinks tabs, reply composer | 272px fixed; closing it widens the canvas; tab state is remembered per member |

**Breadcrumbs** are the authoritative path: workspace / …ancestor pages… / current page. Each segment is a link; the last is plain text. Home and Inbox show workspace / screen. A page opened from search or Inbox shows its true ancestry, not the navigation origin.

**Back/forward** uses real browser history entries for screen and page changes. Opening a dialog, switching drawer tabs, or expanding a sidebar section does not create a history entry. Scroll offset is restored per history entry. Modals close on Esc and on backdrop click, and return focus to their trigger.

**Deep links** resolve in this order: workspace from host or `/w/{ws}` → object by page ID (legacy `/p/{slug}` 301s to canonical) → permission check → archived/deleted state → render. An unauthorized member sees a request-access screen, not a 404, when the page exists and general access allows discovery; otherwise 404. A block anchor that no longer exists opens the page at the top with a toast.

**Keyboard map (v1)**

| Keys | Action |
|---|---|
| `⌘K` / `Ctrl+K` | Open/close Quick Find `[wf: quick find]` |
| `/` on empty block | Open the insert menu `[wf: slash menu]` |
| `↑` `↓` `↵` `Esc` | Navigate/open/dismiss menus, results, and dialogs |
| `Tab` / `Shift+Tab` | Indent/outdent a block |
| `⌥↑` / `⌥↓` | Move the focused block |
| `⌘Z` / `⌘⇧Z` | Undo/redo |
| `⌘Enter` | Send comment (when the composer is focused) |
| `⌘⇧L` | Toggle Light/Warm Dark (**assumption**) |

## Object lifecycle

| Action | Who | Effect | URL / navigation | Permission implications |
|---|---|---|---|---|
| **Create** | Any member with edit in the target workspace/parent | New page/block/collection with defaults; version 1 | Canonical page ID assigned; cosmetic slug set; opens immediately | Creator becomes `owner_member_id` on private pages; shared workspace pages inherit workspace access |
| **Rename** | Can edit | Title changes; cosmetic slug regenerates; old `/p/{slug}` 301s to canonical | Canonical ID URL is unchanged; slug aliases persist 12 months | None; audit event recorded |
| **Move** | Can edit on source and target container (or workspace member for cross-workspace move) | Reparents the subtree (or atomically moves across workspaces per ADR-033); recomputes inherited access; preserves explicit same-workspace grants | Slug unchanged; breadcrumbs change | Descendants may gain or lose access; `acl_epoch` bump; notify affected members (P1) |
| **Archive** | Can edit | Hidden from sidebar, search, and Inbox previews; read-only with banner | URL resolves with banner; restore offered | Access rows retained; no new comments |
| **Restore** | Can edit (archive) / Admin (trash) | Returns to prior parent; if parent is gone, moves to workspace root | URL resolves again | Prior explicit grants restored; inherited recomputed |
| **Delete** | Full access or Admin | Soft delete for 30 days; subtree cascades; threads and notifications tombstoned | 410, then 404 after purge | Sessions with cached access lose it at next request |
| **Duplicate** | Can view | Copies subtree, blocks, properties, views; not comments, notifications, or share links; files referenced | New canonical page ID; cosmetic slug gets `-copy` | New object owned by copier; explicit grants dropped |
| **Publish** | Full access or Admin | Creates/updates `/pub/{ws}/{id}` (legacy `/pub/{slug}` fallback); optional indexing | Public URL appears/disappears | Public access ignores workspace membership; unpublish is immediate |
| **Export** | Can view (single page) / Admin (workspace) | Workspace Archive (`.zip` with Markdown + JSON + blobs) | Download / native Save dialog | Export is audited; no permission change |
| **Transfer ownership** | Owner | Reassigns workspace Owner; old owner becomes Admin | None | Requires re-authentication and a confirmation phrase |

**Invariants.** (1) No object references an object in another workspace (cross-workspace page moves migrate the entire subtree atomically). (2) A page cannot be its own ancestor. (3) `order_key` is unique per parent and monotonic under concurrent inserts (server-assigned on conflict). (4) A collection row always belongs to the same workspace as its collection. (5) A thread's page and block belong to the same page. (6) A share link's level never exceeds the creator's level at creation time. (7) `deleted_at` implies `archived_at`. (8) A public page has no comments UI and no member metadata. (9) Deleting a file reference never deletes bytes still referenced elsewhere. (10) `acl_epoch` increases monotonically and is checked on every authorization decision.

## Open questions

1. ~~Is "Docs" in the breadcrumb a container page or a section label?~~ (Superseded by ADR-033: teamspaces removed; workspace root / ancestor pages form the breadcrumb directly.)
2. ~~Are teamspaces flat in v1, or can they nest one level?~~ (Superseded by ADR-033: teamspaces removed in Migration `0006`.)
3. ~~Can a private page be moved into a teamspace without an explicit access review step?~~ (Superseded by ADR-033: moving a private page into shared workspace access clears `owner_member_id`.)
4. Do collection rows get their own canonical URLs (`/w/{ws}/p/{page_id}`) or open in a side panel? (Assumption: row pages use the canonical page URL; the panel is an enhancement.)
5. Should archived pages remain in FTS results for members who already had access?
6. ~~Is the public route `/pub/{slug}` scoped to the workspace host, or served from a shared host?~~ (Resolved by Migration `0007`: canonical `/pub/{ws}/{id}` scopes publish IDs per workspace with `/pub/{slug}` compatibility fallback.)
