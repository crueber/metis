# 07 — API and Sync

Status: decision draft for v1. Canonical base: `https://{host}`. Related: [05-architecture](05-architecture.md), [06-data-model](06-data-model.md).

Labels: **Decision**, **Proposal**, **Assumption**.

## 1. Conventions

- **D1** HTML routes and JSON endpoints are separate namespaces. HTML lives at human paths; JSON lives under `/api/v1`. No content negotiation on HTML routes except the fragment `Accept` behavior below.
- **D2** All mutation endpoints require `Content-Type: application/json` (except file upload) and the `X-CSRF-Token` header. HTML form posts use the double-submit cookie instead.
- **D3** Timestamps are ISO-8601 UTC with milliseconds. IDs are UUIDv7 strings. Version numbers are integers.
- **D4** Every response carries `X-Request-Id`; errors use the envelope in §6.1.
- **D5** Auth column: `P` public, `S` session, `M` workspace member, `V` page viewer, `C` page commenter or higher, `E` page editor or higher, `F` page full, `A` workspace admin/owner, `L` valid share token. `V/C/E/F` imply `S`; `L` is anonymous or session.
- **D6** Fragment routes (`/comments`, `/backlinks`, `/d/...`) return HTML. When `Accept: application/json` is sent they return the same data as JSON; the island uses the HTML path so the server remains the renderer.

## 2. Route table

### 2.1 HTML routes (29)

| ID | Method | Path | Auth | Purpose | Response |
|---|---|---|---|---|---|
| H1 | GET | `/` | S | resolve default workspace | `303 /w/{workspace_slug}/home` |
| H2 | GET | `/login` | P | login form, `next` sanitized | HTML |
| H3 | POST | `/login` | P | verify argon2id, rotate session | `303 next` or HTML error |
| H4 | POST | `/logout` | S | revoke session, clear cookie | `303 /login` |
| H5 | GET | `/w/{workspace_slug}/home` | M | greeting, recent, my tasks, favorites (wireframe `02-home.png`) | HTML |
| H6 | GET | `/w/{workspace_slug}/inbox` | M | two-pane inbox, `?item={id}&filter=all\|unread\|mentions`; Approve/Decline (`03-inbox.png`) | HTML |
| H7 | GET | `/w/{workspace_slug}/p/{page_id}` | V | canonical page editor: blocks, DB embed, drawer shell, `?panel=share\|search`; page meta `v14 · synced` | HTML |
| H8 | GET | `/w/{workspace_slug}/p/{page_id}/comments` | V | comments drawer fragment; `?thread=`; "Comments (2)" | HTML fragment |
| H9 | GET | `/w/{workspace_slug}/p/{page_id}/backlinks` | V | backlinks tab, "Backlinks (3)" | HTML fragment |
| H10 | GET | `/w/{workspace_slug}/d/{collectionSlug}?view={viewSlug}` | V | `301` to `/w/{workspace_slug}/p/{page_id}?view={viewSlug}`; collections have no separate canonical URL | `301` |
| H11 | GET | `/w/{workspace_slug}/search` | M | full search page, Quick Find `⌘K` fallback | HTML |
| H12 | GET | `/p/{slug}` | P | legacy short link; resolves workspace then | `301` canonical `/w/{workspace_slug}/p/{page_id}` |
| H13 | GET | `/pub/{workspace_slug}/{slug}` (legacy `/pub/{slug}`, site child `/pub/{ws}/{slug}/{subPageID}`) | L/P | published read-only page/site with OG SEO & optional nav sidebar, strips app chrome | HTML |
| H14 | GET | `/healthz` | P | liveness only | `200 text/plain` |
| H15 | GET | `/readyz` | P | DB + FTS + migrations ready | `200`/`503` JSON |
| H16 | GET | `/signup` | P | account signup form | HTML |
| H17 | POST | `/signup` | P | create unverified account, send verification email | `303 /login?verify=sent` |
| H18 | GET | `/verify-email?token={token}` | P | single-use email verification | `303 /login` or HTML error |
| H19 | GET | `/password-reset` | P | reset request form | HTML |
| H20 | POST | `/password-reset` | P | send single-use reset link (30 min TTL) | `303 /login?reset=sent` |
| H21 | GET/POST | `/password-reset/confirm?token={token}` | P | set new password, invalidate old sessions | `303 /login` |
| H22 | GET/POST | `/invites/{token}` | P | accept invite: sign in, verify, or create account; lands on the invited page | `303 /w/{workspace_slug}/p/{page_id}` |
| H23 | GET | `/s/{token}` | L | render share link read-only; never creates a session | HTML |
| H24 | GET | `/w/{workspace_slug}/settings/members` | A | workspace members, invites, and roles (FR-092) | HTML |
| H25 | GET | `/w/{workspace_slug}/settings` | M | settings shell; redirects to `/settings/account` | `302` |
| H26 | GET/POST | `/w/{workspace_slug}/settings/account` | S | profile, password, sessions, sign-out-all, MFA (P1, flag) (FR-093/096) | HTML / `303` |
| H27 | GET/POST | `/w/{workspace_slug}/settings/appearance` | S | theme and density preferences | HTML / `303` |
| H28 | GET/POST | `/w/{workspace_slug}/settings/workspace` | A | workspace name, domain, defaults, danger zone | HTML / `303` |
| H29 | GET/POST | `/w/{workspace_slug}/settings/remotes`, `/settings/mcp` | A/M | Hosted Servers (cross-host OAuth 2.1 federation) and MCP settings (teamspace routes removed per ADR-033) | HTML / `303` |
| H30 | GET | `/w/{workspace_slug}/settings/audit` | A | Owner/Manager Audit Log screen (chain integrity badge, filters, CSV/JSON export) | HTML |

### 2.2 JSON and WebSocket endpoints (42)

| ID | Method | Path | Auth | Purpose | Shape sketch |
|---|---|---|---|---|---|
| A1 | POST | `/api/v1/pages` | E/M | create page or database row | `{page:{id,version,slug}}` |
| A2 | PATCH | `/api/v1/pages/{pageID}` | E | rename, icon, move, publish fields | `{page:{id,version,title}}` |
| A3 | DELETE | `/api/v1/pages/{pageID}` | E | move page subtree to trash | `204` |
| A4 | POST | `/api/v1/pages/{pageID}/restore` | E/A | restore from trash | `{page:{...}}` |
| A5 | GET | `/api/v1/pages/{pageID}/snapshot` | V | blocks + versions + leases + threads count; `?since=` for deltas | `{page,blocks,leases,page_version}` |
| A6 | POST | `/api/v1/pages/{pageID}/ops` | E | idempotent edit batch, `atomic` defaults true | `{page_version,applied,rejected}` |
| A7 | POST | `/api/v1/pages/{pageID}/leases` | E | acquire/renew text lease | `{lease:{id,block_id,field,expires_at,holder}}` |
| A8 | DELETE | `/api/v1/pages/{pageID}/leases/{blockID}` | E | release lease | `204` |
| A9 | GET | `/api/v1/pages/{pageID}/threads` | V | threads + comments, cursor | `{threads:[...],next_cursor}` |
| A10 | POST | `/api/v1/pages/{pageID}/threads` | C | create thread with anchor | `{thread:{id,status}}` |
| A11 | POST | `/api/v1/threads/{threadID}/comments` | C | reply; `client_op_id` | `{comment:{id,created_at}}` |
| A12 | PATCH | `/api/v1/threads/{threadID}` | C | resolve or reopen | `{thread:{status}}` |
| A13 | PATCH | `/api/v1/comments/{commentID}` | author/E | edit/delete own comment | `{comment:{...}}` |
| A14 | GET | `/api/v1/collections/{collectionID}/rows` | V | rows for view, cursor, filter/sort | `{rows:[{page,values}],next_cursor}` |
| A15 | POST | `/api/v1/collections/{collectionID}/rows` | E | create row + initial values | `{row:{page_id,values}}` |
| A16 | PATCH | `/api/v1/rows/{pageID}/values` | E | set cells, per-property versions | `{row:{page_id,version,values}}` |
| A17 | POST | `/api/v1/collections/{collectionID}/views` | E | create table/board/list/calendar/gallery/timeline view | `{view:{id,slug,kind}}` |
| A18 | PATCH | `/api/v1/views/{viewID}` | E | filters, sorts, group, visible props, aggregations, view options | `{view:{id,version}}` |
| A19 | POST | `/api/v1/collections/{collectionID}/properties` | E | add typed property (20 types post-`0015`) | `{property:{id,type}}` |
| A20 | PATCH | `/api/v1/properties/{propertyID}` | E | rename/configure/delete property | `{property:{...}}` |
| A20a | GET/POST | `/api/v1/collections/{collectionID}/templates` | V/E | list or create collection row templates | `{templates}` / `{template}` |
| A20b | PATCH/DELETE | `/api/v1/collections/{collectionID}/templates/{templateID}` | E | update, set default, or delete row template | `{template}` / `204` |
| A20c | POST | `/api/v1/collections/{collectionID}/formula-preview` | V | preview formula AST expression without saving | `{result,ok,error}` |
| A20d | GET | `/api/v1/collections/{collectionID}/export.csv` | V | RFC 4180 formula-safe CSV export | `text/csv` |
| A20e | POST | `/api/v1/collections/import-csv` | M | create new database or import rows from CSV (<= 3 MiB) | `{collection,created_rows}` |
| A21 | GET | `/api/v1/search?q=&scope=&by=&since=&type=&limit=` | M | Quick Find (`⌘K`, FTS5/tsvector, 30 ms p95 at 100k); `scope` (all\|title), `by` author, `since` window, `type` page\|database\|row | `{results:[{page,block,snippet}],took_ms}` |
| A22 | GET | `/api/v1/notifications` | S | inbox, cursor, type filter (mention/reply/access_request/system) | `{items:[...],unread,next_cursor}` |
| A23 | PATCH | `/api/v1/notifications/{id}` | S | set read/unread | `{notification:{id,read_at}}` |
| A24 | POST | `/api/v1/notifications/read-all` | S | clear badge | `{updated}` |
| A25 | POST | `/api/v1/access-requests/{id}/decide` | F/A | approve/decline, create page_acl grant | `{request:{status},grant}` |
| A26 | GET | `/api/v1/pages/{pageID}/share` | E/F/A | people, inherited rows, general access, links; read-only for page Edit | `{grants,links,publish}` |
| A27 | POST | `/api/v1/pages/{pageID}/share/links` | F/A | create share or publish link (`/s/...`, `/pub/...`) | `{link:{url,kind,role,expires_at}}` |
| A28 | DELETE | `/api/v1/share-links/{linkID}` | F/A | revoke link | `204` |
| A29 | PATCH | `/api/v1/pages/{pageID}/share` | F/A | general access, publish, indexing | `{page:{acl_epoch,publish}}` |
| A30 | POST | `/api/v1/pages/{pageID}/invite` | F/A | grant an existing workspace member at a page role (page full or workspace owner/manager); an unknown email creates a pending workspace invite carrying that page grant (A40) | `{grant:{user_id,role}}` or `{invite:{email,role,status}}` |
| A31 | POST | `/api/v1/files` | E | multipart upload, 25 MiB cap | `201 {file:{id,url,sha256}}` |
| A32 | GET | `/api/v1/files/{fileID}` (alias: `/f/{fileID}`) | V | authorized bytes, ETag | binary |
| A33 | POST | `/api/v1/ws-ticket` | S | mint single-use 60 s WebSocket ticket | `{ticket,expires_at}` |
| A34 | GET | `/api/v1/ws?ticket={ticket}&since={seq}` | S | WebSocket upgrade with ticket; cookie-only upgrades rejected | `101` |
| A35 | POST | `/api/v1/workspaces` | S | create workspace; caller becomes Owner (FR-001) | `{workspace:{id,slug}}` |
| A36 | POST | `/api/v1/session/workspace` | S | switch active workspace (FR-002) | `204` |
| A37 | PATCH | `/api/v1/me/preferences` | S | sidebar collapse, theme, density (FR-003/010/011) | `{prefs}` |
| A38 | PATCH | `/api/v1/pages/{pageID}/state` | S | favorite/recent state (FR-008) | `{page:{favorited_at}}` |
| A39 | POST | `/api/v1/pages/{pageID}/access-requests` | S | request access at view/comment/edit (FR-088) | `{request:{id,status}}` |
| A40 | POST | `/api/v1/workspaces/{workspaceID}/invites` | A | invite a member by email at a workspace role, optionally carrying `page_id` + `page_level` for a pending page grant | `{invite:{email,role,status}}` |
| A41 | PATCH | `/api/v1/memberships/{membershipID}` | A | change or remove a workspace member (FR-092; Owner immutable) | `{membership:{id,role}}` |
| A42 | PATCH | `/api/v1/pages/{pageID}/share/grants/{grantID}` | F/A | change or remove a direct page grant; `role:null` removes (FR-079) | `{grant:{id,user_id,role}}` |
| A43 | GET | `/api/v1/pages/{pageID}/mentionables` | V | workspace member mention autocomplete candidates (zero emails leaked) | `{users:[{id,name,initials,color}]}` |
| A44 | POST/DELETE | `/api/v1/comments/{commentID}/reactions` | C | add/remove emoji reaction and publish realtime comment invalidation | `{comment_id,reactions}` |
| A45 | GET | `/api/v1/workspaces/{workspaceID}/audit` | A | Owner/Manager cursor-paginated audit events, chain verification, CSV/JSON export | `{events,has_more,next_cursor,chain}` |
| A46 | GET/POST/DELETE | `/api/v1/remotes/{connID}/outbox{,/flush,/{seq}/retry,/{seq}}` | S | inspect, flush, resolve conflicts, or discard durable remote offline outbox items | `{counts,items}` / `{flushed,...}` |
| A47 | POST | `/api/v1/workspaces/{workspaceID}/import/{notion,markdown}` | A | Notion/Obsidian `.zip` importer with `dry_run=1` preview, hierarchy, CSV DBs, & media | `{preview\|imported_pages,...}` |
| A48 | GET | `/api/v1/pages/{pageID}/export` | V | single-page `.md`/`.html` or ACL-pruned subtree `.zip` with media (`include_subpages=1`) | file / ZIP |
| A49 | GET/POST/PATCH/DELETE | `/api/v1/workspaces/{workspaceID}/templates{,/{templateID}}` | M | workspace reusable page templates (`Save as template` + Template Gallery CRUD) | `{template}` / `{templates}` |
| A50 | POST | `/api/v1/pub/duplicate` | S | clone `allow_duplicate` published page into caller's workspace (`RedirectURL`) | `{page,redirect_url}` |
| H31 | GET | `/robots.txt`, `/sitemap.xml` | P | crawler directives & active `allow_index=1` published page/site XML sitemap | text / XML |

A10/A11/A12 intentionally allow commenters (`C` = comment, edit, or full). Share and access-request decisions are limited to a page `full` grant or workspace `owner`/`admin`; page `edit` cannot share, publish, or change general access. `A` is workspace owner/admin and may always act.

| Sharing action | Page Full | Page Edit | Workspace owner/admin | Others |
|---|---|---|---|---|
| View people/inherited access | yes | yes | yes | no |
| Invite or change page access | yes | no | yes | no |
| Change general access, publish, indexing | yes | no | yes | no |
| Create/revoke share or publish links | yes | no | yes | no |
| Approve/decline access requests | yes | no | yes | no |

Route total: 71 (29 HTML + 42 JSON/WS). Every P0 FR in 01 maps to a route in §2.4 or is served by server-rendered middleware (session, CSRF, ACL epoch).

### 2.4 P0 requirement coverage

| FR group | Route or mechanism |
|---|---|
| FR-001/002/003 | A35 create workspace, A36 switch, A37 preferences (sidebar/theme/density) |
| FR-004/059–067 | A22–A24 notifications, A25 decide, H6 inbox with `?item=&filter=` |
| FR-005/013/014/015/017–037 | A1 create, A2 rename, A5 snapshot, A6 ops, A7/A8 leases, H7 canonical page, H12 301 legacy slug |
| FR-006/007 | Server-rendered breadcrumbs and page shell; browser history is native |
| FR-008 | A38 page state (favorite) |
| FR-038–046 | A14–A20e collections/properties/views/templates/formula/CSV, H10 view slug; row IDs use `row_id_prefix` + `row_seq`; MCP `metis_update_database_row` + CLI `metis db {update-row,export-csv,import-csv}` |
| FR-051–057 | A9–A13 threads/comments, H8 drawer fragment |
| FR-069–076 | A21 search, H11 search page; 30 ms p95 at 100k blocks |
| FR-077–082/087 | A26–A30 and A42 sharing, H7 canonical copy-link URL, H24 members; ACL epoch middleware re-evaluates every request |
| FR-088 | A39 request access, A25 decide |
| FR-089–095 | H3 login, H4 logout, H16–H22 signup/verify/reset/invite; rate-limit middleware |
| FR-098/100 | A31 upload, A32 authorized file bytes; `file` block type |
| FR-102–105/108 | A6 ops, A5 snapshot, A7/A8 leases, A34 WebSocket, H7 sync pill |

Deferral notes: FR-078 covers existing members and pending email invites that carry a page grant; group principals are not in v1 (guests/groups deferred, ADR-013/08-Q1); email invites are in v1. FR-105 carries block-level presence only, no cursors. P1/P2 FRs without a row above reuse these routes or are deferred per [13-decisions](13-decisions.md).

## 3. Edit protocol

### 3.1 Request

```http
POST /api/v1/pages/8f1c.../ops HTTP/1.1
Content-Type: application/json
X-CSRF-Token: <session-bound token>
Idempotency-Key: 0193f0c4-7a2e-7c31-9d0a-2b6f5e8a1c44
```

```json
{
  "base_version": 14,
  "atomic": true,
  "client_id": "0193f0c4-2b7a-7c31-9d0a-000000000001",
  "ops": [
    {"op_id":"0193f0c4-...-01","kind":"update_text","block_id":"b1","block_version":7,
     "field":"text","spans":[{"t":"text","v":"Ordering is stored per child."}],"lease_id":"..."},
    {"op_id":"0193f0c4-...-02","kind":"insert_block","block_id":"0193f0c4-...-03",
     "parent_id":null,"after_id":"b1","type":"todo","props":{"checked":false,"text":[]}},
    {"op_id":"0193f0c4-...-04","kind":"move_block","block_id":"b2","parent_id":"b1","after_id":null}
  ]
}
```

| Op kind | Required fields | Concurrency check |
|---|---|---|
| `insert_block` | `block_id` (client UUIDv7), `parent_id`, `after_id`, `type`, `props` | page `base_version` |
| `split` | `block_id`, `offset` | leased text region; block version |
| `merge` | `block_id`, `into_id` | both blocks editable; page `base_version` |
| `indent` | `block_id` | page `base_version`; previous sibling becomes parent |
| `outdent` | `block_id` | page `base_version`; parent becomes grandparent |
| `convert` | `block_id`, `type`, `props` | block version; registry must allow conversion |
| `update_text` | `block_id`, `block_version`, `field`, `spans`, `lease_id` | block version + lease |
| `update_props` | `block_id`, `block_version`, `row_id`?, `row_version`?, `patch` (top-level keys) | block version; when `row_id` is present, row version too |
| `move_block` | `block_id`, `parent_id`, `after_id` | page `base_version` |
| `delete_block` | `block_id`, `mode` (`subtree` or `block`) | page `base_version` |
| `restore_block` | `block_id` | page `base_version` |
| `set_row_value` | `row_page_id`, `property_id`, `value`, `value_version` | row value version |

`update_props` merges top-level keys; `null` removes a key. `update_text` replaces the whole span array for one field. There is no OT/CRDT in v1; the lease is the text merge policy.

### 3.2 Transaction

1. Validate envelope: ≤100 ops, ≤256 KB, unique `op_id`, known kinds, UUIDs, props limits. Reject with `422` before touching the database.
2. Resolve page and require `editor`. Reject with `403` (or `404` if the caller cannot see the page).
3. `BEGIN IMMEDIATE` (SQLite) / `SERIALIZABLE` (Postgres); look up `(workspace, actor, key)` in `idempotency_key`. Same key + same `request_hash` returns the stored response; different hash returns `409 idempotency_key_reused`.
4. If any structural op is present, require `base_version == page.version`; otherwise `409 stale_page` with no writes. If only text/props ops are present, page version may be older, but every block version must match.
5. Verify leases for text ops. Under the default `atomic: true`, a missing or foreign lease rejects the whole batch (`lease_required` / `lease_held`) with no writes; under `atomic:false` (bulk import only) it rejects that op only. Structural ops do not need a lease.
6. Compute order keys from `after_id` inside the transaction. Apply accepted ops in request order. Bump each touched `block.version`; append `block_revision` rows.
7. Recompute `plain_text`, update FTS rows, row-value projections, and page links in the same transaction. Bump `page.version` once.
8. Store the response against the idempotency key, commit, then publish invalidations and enqueue notifications. Commit failure rolls back everything.

### 3.3 Idempotency and retries

- Keys are UUIDv7 strings generated per batch, stored 24 hours. The response body and status are stored verbatim; replay adds `Idempotent-Replayed: true`.
- The request hash covers method, path, actor, `base_version`, and the canonical JSON body. Whitespace and key order are normalized before hashing.
- Op-level `op_id` dedupe protects a client that splits a batch after a timeout; `unique(block_id, block_version)` is the last line of defense.
- Retry policy: retry `408`, `425`, `429`, `500`, `502`, `503`, `504`, and network errors with the same key; exponential backoff 250 ms → 8 s with full jitter, max 6 attempts. Never retry `400`, `403`, `404`, `409`, `410`, `413`, `422`.
- A `409 stale_page` is resolved by `GET /snapshot`, rebasing non-conflicting ops, and issuing a new batch with a new key. The client must not reuse the old key with a different body.

### 3.4 Atomicity and partial failure

Batches are atomic by default: `atomic` defaults to `true`. Every op in the batch commits, or none does; any rejected op — version, ACL, or lease — returns `409` with no writes, while envelope/schema validation returns `422` before the transaction. The editor batches only regions whose leases it already holds, so a lost lease rejects the batch cleanly and the client refreshes lease state before resending. `"atomic": false` exists only for bulk-import tooling; it is not exposed in the UI and the editor never sends it.

```json
{
  "page_version": 15,
  "partial": false,
  "applied": [
    {"op_id":"...-01","block_id":"b1","block_version":8,"order_key":"V"},
    {"op_id":"...-02","block_id":"b2","block_version":3,"order_key":"l"}
  ],
  "rejected": [],
  "server_time": "2026-11-27T14:03:12.481Z"
}
```

Status is `200` when the whole batch committed; `409` when an atomic batch was refused (including a lease loss or structural precondition) or when a replay reuses a key with a different body; `422` when validation rejects the batch before the transaction. A `409` body carries `rejected[]` with the failing `op_id` and reason, and the client leaves the affected blocks at their server state. Under bulk-import `atomic:false`, `partial` is `true`, applied ops commit, and rejected ops are reported individually.

## 4. Realtime

### 4.1 Handshake and subscriptions

In **sharing server mode (`cmd/metis serve`)**, realtime runs over WebSocket:

1. The page calls `POST /api/v1/ws-ticket` with the session and CSRF header. The server returns a single-use HMAC ticket valid for 60 s, bound to `(session_id, user_id, workspace_id, origin)`.
2. The client opens `GET /api/v1/ws?ticket={ticket}&since={seq}`. The server consumes the ticket atomically, checks `Origin` against `METIS_BASE_URL` (plus configured dev origins), requires `Sec-WebSocket-Protocol: metis.v1`, caps 5 connections per user, and upgrades with `coder/websocket`. Cookie-only upgrades are rejected.

In **standalone desktop mode (`cmd/metis-desktop`, Wails v3)**, zero TCP port is opened: all HTML and `/api/v1/*` HTTP requests dispatch directly in-process via Wails `AssetOptions.Handler` (`ServeHTTP`), and `internal/realtime.Hub` emits the identical JSON frames (`inv`, `lease`, `presence`, `acl.changed`) directly over Wails' native in-process event bus (`app.Event.Emit`), consumed by the client's transport adapter when running inside the Wails webview.
3. Server sends `hello` with `conn_id`, `epoch` (random per process), current `seq`, and `heartbeat_ms=30000`.
4. Client sends `sub` within 5 s with topics: `page:<pageID>`, `inbox:<userID>`, `tree:<workspaceID>`, `presence:<workspaceID>`. Each topic is authorized against ACL; unauthorized topics are omitted and reported in `subscribed.denied`.
5. Server replies `subscribed` with current page versions and the sequence at subscription. Missing the first `sub` closes with `4408`.
6. The client sends `sub`/`unsub` as the visible page changes. No document bodies are pushed by default.

### 4.2 Frames

| Type | Direction | Payload | Notes |
|---|---|---|---|
| `hello` | S→C | `{conn_id,epoch,seq,heartbeat_ms,user}` | first frame |
| `sub` | C→S | `{topics:[...],since:seq}` | idempotent; replaces topic set |
| `subscribed` | S→C | `{topics,denied,versions:{topic:version},seq}` | versions allow immediate reconciliation |
| `inv` | S→C | `{seq,topic,version,parts:["blocks","comments","acl"],origin_conn}` | no content; client refetches |
| `presence` | S→C | `{topic,users:[{id,name,color,block_id,ts}]}` | coalesced, every ≤2 s |
| `lease` | S→C | `{topic,block_id,field,holder,expires_at,state}` | `granted`/`released`/`expired` |
| `resync` | S→C | `{reason,snapshot_url}` | cursor too old or epoch changed |
| `error` | S→C | `{code,message,retryable}` | protocol error, connection may stay |
| ping/pong | both | WebSocket control frames | 30 s ping, 90 s idle close |

`parts` lets a client refetch only comments or ACL when only those changed. `origin_conn` allows the originating tab to skip a redundant refetch but still reconcile its optimistic state.

### 4.3 Resume and ordering

- `seq` is a per-workspace monotonic counter in the hub. Cursors are `(epoch, seq)`; a process restart changes `epoch`, forcing `resync`.
- The hub retains the last 4096 invalidation frames or 5 minutes per workspace, whichever is smaller. A `since` older than the buffer gets `resync` with the snapshot URL; no silent gaps.
- Invalidation is coalesced per `(topic, parts)`: only the highest version is delivered. A client that sees version 18 after 15 may fetch once.
- If the client has unsaved ops and the version gap exceeds 50, it shows "Updated elsewhere · Reload", preserves its buffer in `sessionStorage`, and does not swap the DOM underneath the caret.
- Ordering guarantee is per topic, not global. Presence and lease frames are ephemeral and may be dropped without affecting content.

### 4.4 Presence and leases

- Presence is advisory: `{user, block_id}` refreshed every 3 s while the page is focused; TTL is 10 s. The avatar stack in the top bar uses a workspace-level presence topic, not per-page.
- Text leases are authoritative for the edit protocol: TTL 15 s, heartbeat every 5 s while the region is focused, released on blur. After expiry a new holder may acquire only after a 3 s grace; no client can steal a live lease.
- One lease per `(page, block, field)`. Structural ops ignore leases. A disconnect releases the lease; a crashed client's lease expires by TTL plus grace. The hub is the fast path and the `lease` row is the fallback after reconnect or hub restart.
- The server includes current leases in the page render and snapshot so the pill is correct before the WebSocket connects.
- Lease steal is not allowed in v1. The holder releases or expires; the waiting editor sees "Maya is editing" and a disabled region.

### 4.5 Backpressure

- One writer goroutine per connection, outbound buffer 64 frames. The hub never blocks on a slow socket.
- Coalesce invalidations by topic; drop `presence` and `lease` frames first; never drop `inv` for a newer version over an older one.
- If the buffer stays above 256 frames or the write deadline (10 s) is missed twice, close with `1013` (`try again later`). The client reconnects with `since` and gets either backlog or `resync`.
- Read limit 64 KB per frame; one `sub` per 2 s; `pong` must arrive within 90 s.
- Metrics: `metis_ws_frames_dropped_total{reason}` and `metis_ws_connections{state}`.

### 4.6 One edit round-trip

```mermaid
sequenceDiagram
  participant I as Editor island
  participant A as API
  participant S as Store
  participant H as Hub
  I->>A: POST /ops (key, base 14, 3 ops)
  A->>A: session, CSRF, ACL, validate, lease
  A->>S: BEGIN IMMEDIATE + idempotency lookup
  S->>S: apply ops, revisions, FTS, page 15
  S-->>A: committed
  A->>H: publish inv(page, 15, origin=conn)
  A-->>I: 200 applied[], rejected[], page_version 15
  H-->>I: inv (same origin, reconcile)
```

### 4.7 One remote invalidation

```mermaid
sequenceDiagram
  participant B as Editor B
  participant A as API
  participant S as Store
  participant H as Hub
  participant C as Editor C
  B->>A: POST /ops (base 15)
  A->>S: commit page 16, block b7 v9
  A->>H: publish inv(page, 16, parts=[blocks])
  H-->>C: inv(seq, page, 16, origin=B)
  C->>A: GET /snapshot?since=15
  A-->>C: changed blocks + page_version 16
  C->>C: swap DOM, keep local caret if b7 untouched
```

## 5. Offline and replay

### 5.1 Browser stance

**Decision.** No service worker in v1. The wireframe already states the product boundary: "Offline write queueing stays desktop-only for v1; browser SSR degrades to read-only." A service worker that caches authenticated HTML creates stale-permission and stale-version hazards that are not worth solving before the desktop shell exists.

- HTML responses are `Cache-Control: private, no-cache` with an ETag; static assets are immutable and may be cached by the browser. There is no service worker, no IndexedDB, and no durable browser cache of authenticated HTML.
- Offline, the browser shows its own network error; the app does not pretend to be editable. The editor disables input and shows a banner when `navigator.onLine` is false.
- A transient network failure keeps at most 100 pending ops in memory/`sessionStorage` for 5 minutes and retries with the same idempotency key. A refresh may lose them; this is explicitly not durable offline editing. Durable offline queueing is deferred to the desktop phase and is not part of v1 (see `00-scope.md` non-goals and `01-requirements.md` FR-106).
- Read-only published pages use normal HTTP caching (`s-maxage=300`) and can be served by the proxy without a session.

### 5.2 Desktop outbox (later)

The Wails shell runs the same web app against a local SQLite mirror and a durable outbox:

| Column | Purpose |
|---|---|
| `device_seq` | monotonic per device; replay order |
| `batch_id` | idempotency key sent to the server |
| `page_id` | one in-flight batch per page |
| `base_version` | page version the ops were authored against |
| `body` | canonical JSON batch |
| `state` | `pending`, `sending`, `acked`, `conflict`, `dead` |
| `attempts`, `last_error` | backoff and diagnostics |

Sync worker: one batch in flight per page, FIFO by `device_seq`; adjacent `update_text` ops for the same block are coalesced (keep the latest spans) before sending; coalescing never crosses a structural op. On `2xx`, mark `acked` and delete after the server version is reflected locally. On `409`, mark `conflict`, refresh the page snapshot, and surface a diff; on `429`/`5xx`, back off 1 s → 60 s with jitter.

### 5.3 Conflicts and exactly-once

| Situation | Policy |
|---|---|
| Text on a block changed remotely | lease prevents concurrent editing; replay after expiry with stale `block_version` is rejected (`text_conflict`), local text kept in a recovery panel |
| Structural insert/move | declarative `after_id` + client UUID makes replay valid against a changed tree; server order wins |
| Props changed remotely | merge disjoint top-level keys; overlapping keys reject the op with `props_conflict` and a field diff |
| Delete vs edit | tombstone wins; late edit rejected `block_deleted`; restore is explicit |
| Comment reply | append-only; duplicate `client_op_id` returns the original comment |
| ACL/share change | server wins; offline clients cannot change ACLs |

Exactly-once effects: the server commits the op batch, idempotency response, revisions, and FTS in one transaction. Notifications are enqueued after commit with a natural key (`type`, `source_id`, `recipient_id`) and a unique job payload, so a retry cannot double-notify. The client marks a batch acked only after a `2xx` or an idempotent replay; a crash between commit and ack replays safely. No client generates notification or audit rows.

## 6. Errors, limits, pagination

### 6.1 Error envelope

```json
{"type":"https://metis.example/errors/stale_page","title":"Page version is stale","status":409,
 "code":"stale_page","detail":"Expected version 15, got 14.","request_id":"0193...",
 "retryable":false,"errors":[{"field":"base_version","code":"mismatch"}]}
```

| Code | HTTP | Retryable | Meaning |
|---|---|---|---|
| `unauthorized` | 401 | no | missing/expired session; re-login |
| `forbidden` | 403 | no | ACL denies; do not reveal resource |
| `not_found` | 404 | no | absent or invisible |
| `validation_failed` | 422 | no | schema/op validation; `errors[]` |
| `stale_page` | 409 | no | structural batch version mismatch |
| `text_conflict` | 409 | no | block version changed under a text op |
| `lease_held` / `lease_required` | 409 | yes | atomic batch rejected; holder included (per-op under `atomic:false`) |
| `idempotency_key_reused` | 409 | no | same key, different body |
| `payload_too_large` | 413 | no | batch or upload cap |
| `rate_limited` | 429 | yes | `Retry-After` seconds |
| `share_expired` | 410 | no | link expired/revoked |
| `internal` | 500 | yes | logged with request id |
| `page_deleted` | 410 | no | trashed page inside the 30-day window |

### 6.2 Rate limits and pagination

| Scope | Limit | Notes |
|---|---|---|
| Login | 10/min/IP | per-account lockout after 5 consecutive failures; 11th request in a minute returns 429 |
| Reads | 300/min/session | HTML and JSON share the bucket |
| Mutations | 120/min/session | excludes WS frames |
| Op batches | 120/min/page/user | 100 ops per batch, 30 burst |
| Search | 60/min/session | debounce 120 ms client-side |
| Uploads | 20/min/session | 25 MiB per file, 10 GiB/workspace |
| WS connects | 10/min/user | 5 concurrent |

Limits are in-memory token buckets per instance; Postgres cutover adds a shared counter only if abuse requires it (**Proposal**). `429` includes `Retry-After` and the bucket name.

Pagination is cursor-based: `?limit=50&cursor=<opaque>`, default 50, max 200, search max 20. Cursors encode the sort key and id (`base64url` of `{"v":1,"k":"...","id":"..."}`), are not signed (they reveal only ordering), and are invalid after 24 hours. Responses always include `has_more` and `next_cursor` (null at the end). Stable orders: comments `(created_at,id)`, notifications `(created_at desc,id desc)`, rows `(order_key,id)`, audit `(created_at desc,id desc)`.

### 6.3 Caching and versioning

- Page HTML: `ETag: "p<version>-<render_hash>"` (covering page state, `workspace.tree_version`, `acl_epoch`, sidebar, switcher workspaces, user preferences, favorites, unread count, leases, and share links), `Vary: Cookie`, `Cache-Control: private, no-cache`; `If-None-Match` returns `304`. The editor island still opens the WebSocket to learn about changes.
- Public pages: `Cache-Control: no-store`; publishing or unpublishing sends a purge hint to the proxy (`X-Metis-Purge-Tag: pub:<workspace_slug>:<slug>`). Canonical published URLs use `/pub/{workspace_slug}/{id}` with CSPRNG 12-hex-char opaque IDs for new publishes and unambiguous `/pub/{slug}` compatibility for legacy links.
- JSON: `Cache-Control: no-store`. File bytes: `ETag: sha256`, immutable per content.
- API version is the path (`/api/v1`). Additive fields are non-breaking; removals require a new version with a 90-day overlap and a `Sunset` header (**Proposal**). Clients must ignore unknown fields.

## Open questions

Resolved in [13-decisions](13-decisions.md): commenters create threads and reply (07-Q1); full snapshot under 200 KB with `since` deltas from revisions (07-Q2); invalidation-only, no text patches (07-Q3); fixed 15 s lease / 5 s heartbeat / 3 s grace (07-Q4/ADR-004); tree topic uses `workspace.tree_version` only (07-Q5); no IndexedDB and no durable browser queue — 5-minute `sessionStorage` retry only (07-Q6/ADR-007).
