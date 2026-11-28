# Backend audit — Metis v1 P0

Scope: Go backend (`internal/server`, `store`, `page`, `block`, `dbview`, `comment`, `notify`, `search`, `realtime`, `jobs`, `acl`, `blob`, `audit`, `auth`) against `docs/plan/01,06,07,08,09,11`. Read-only audit; no code/test/plan changes.

Commit: `a466f60` (2026-11-27) with a dirty working tree (60 files, +1577/−5046, including modified handlers, ops, stores and templates). Commands: `git rev-parse HEAD`, `git status --short`, `git diff --stat`, `go test ./internal/...` (all packages pass), `grep`/route and test inventory, manual trace of every P0 route. `make check` was not rerun; results below are from the working tree, not a clean checkout.

## Verdict

The D0–D5 backend is substantially built: auth, sessions, leases, the op/idempotency protocol, the 8-type collection schema, FTS indexing and the 500-case share matrix all exist and pass unit/HTTP tests. However, 30 of 77 P0 requirements are only partial and one (FR-105 presence) is missing, with several S1 defects in the seams the plan calls out: the snapshot JSON wire format is unusable by the editor, embedded collections bypass ACLs, private-collection owners cannot edit their own rows, and restricted collection hosts do not cap their rows. Trash/restore silently loses search index content, reply notifications are never created, and realtime replay/seq semantics are inconsistent with the client. The plan's own acceptance gates (≤6 queries per page render, presence in 5s, FTS p95 with real ACL filtering, off-host backup) are not met or not verified. Not GA-ready.

## P0 coverage

77 P0 from `11-delivery.md` §3: **46 implemented, 30 partial, 1 missing.** D0 3/1/0; D1 7/4/0; D2 14/4/0; D3 4/5/0; D4 8/5/0; D5 9/10/0; D6 1/1/1.

| FR | Area | Implementation evidence | Status |
|---|---|---|---|
| FR-089 | Auth | `handlers_auth.go:161` signup/verify, `:248` verify, invite gate `handlers_d5_share.go:988` | implemented |
| FR-091 | Auth | `auth/cookie.go:68` `__Host-` attrs; `auth/session.go:385` idle/absolute validation | implemented |
| FR-094 | Auth | `auth/session.go:314` 30-min single-use reset; store consume + revoke sessions | implemented |
| FR-095 | Auth | login/reset wired `handlers_auth.go:56,280`; `auth/ratelimit.go:23` PolicyInvite has no caller | partial |
| FR-001 | Workspace | `handlers_d1_pages.go:868`; `store/workspace_repo.go` CreateWorkspace owner membership | implemented |
| FR-002 | Workspace | switch `handlers_d1_pages.go:918`; re-login picks first workspace `auth/session.go:257` | partial |
| FR-003 | Shell | `handlers_d1_pages.go:966` prefs; sidebar collapse state in `buildShellData` | implemented |
| FR-004 | Inbox | unread count in `shell.go:172`; topbar/sidebar badge templates | implemented |
| FR-005 | Pages | create API works; client `web/src/islands/chrome.js:92` omits parent/teamspace context | partial |
| FR-006 | Pages | `buildPageBreadcrumbs` `handlers_d1_pages.go:492`; ancestors rendered as links | implemented |
| FR-008 | Pages | favorite API `handlers_d1_pages.go:1027`; pages only, no teamspace favorites `store/prefs_repo.go:90` | partial |
| FR-013 | Pages | `handlers_d1_pages.go:548` create with title, empty body | implemented |
| FR-014 | Pages | `handlers_d1_pages.go:697`, `store/page_repo.go:244`; updates title/slug/FTS/tree version | implemented |
| FR-015 | Pages | canonical ID URL H7; `/p/{slug}` 301 but requires session (`routes.go:170` vs H12 public) | partial |
| FR-092 | Settings | `handlers_d1_settings.go:220` members, `:752` membership; Member 403 test `d1_test.go:326` | implemented |
| FR-017 | Blocks | insert/order `page/ops.go:929`; ordered read `store/block_repo.go` | implemented |
| FR-018 | Blocks | insert op `ops.go:929`; slash/add-block island | implemented |
| FR-019 | Editor | slash filter/arrow/Enter/Esc in `web/src/islands/editor.js` | implemented |
| FR-020 | Blocks | move `ops.go:1731`; drag/Alt-arrow client emits one batch | implemented |
| FR-022 | Blocks | split `ops.go:1270`; merge `ops.go:1424`; UTF-16 offsets | implemented |
| FR-023 | Blocks | delete `ops.go:1918`; restore same key `ops.go:2004` | implemented |
| FR-024 | Blocks | todo props `ops.go:1130`; checkbox/strike templates | implemented |
| FR-025 | Blocks | lang/copy `blocks/code.html`; no syntax highlighter exists | partial |
| FR-027 | Page meta | `handlers_d1_pages.go:320` detail version/sync/teamspace; topbar template | implemented |
| FR-029 | Rich text | `block/richtext.go:297` renderer; text replace `ops.go:1042` | implemented |
| FR-030 | Editor | markdown input rules in `web/src/islands/editor.js` | implemented |
| FR-031 | Mentions | member search `handlers_d4:907`; notification rows `ops.go:384` | implemented |
| FR-033 | Editor | paste sanitizer `web/src/js/spans.js:parseHTMLToSpans`; server span validation | implemented |
| FR-035 | Leases | `page/lease.go:109` acquire/renew; 15s TTL | implemented |
| FR-036 | Leases | leases in page render; pill `web/src/js/editor-blocks.js` | implemented |
| FR-037 | Leases | TTL+3s grace `lease.go:119`; no expiry frame/sweeper `hub.go:956` | partial |
| FR-102 | Sync | one page bump per batch `ops.go:326`; snapshot wire format broken (BE-01) | partial |
| FR-103 | Sync | idempotency `ops.go:210,343`; `op_id` deduped only within a batch `ops.go:427` | partial |
| FR-038 | Collections | host page `store/collection_repo.go:122`; embed render `handlers_d3:372` but ACL bypass | partial |
| FR-039 | Collections | 8 types DB check and `dbview/types.go:131` validation | implemented |
| FR-040 | Collections | table projection `dbview/service.go:394`; private row ACL breaks edit | partial |
| FR-041 | Views | board grouping `dbview/service.go:866`; counts page-local | partial |
| FR-042 | Views | list consumes same `ProjectedView`; `dbview/service.go:515` | implemented |
| FR-043 | Views | `?view=` tabs work; no per-member last-view persistence | partial |
| FR-044 | Views | quick filter All/Active/Done `dbview/service.go:429,699` | implemented |
| FR-045 | Views | sort `dbview/service.go:711`; pre-sort pagination and non-ID tiebreak | partial |
| FR-046 | Collections | row create/seq `store/collection_repo.go:663`, `handlers_d3:866` | implemented |
| FR-051 | Comments | thread create `comment/comment.go:120`; anchor block id stored | implemented |
| FR-052 | Comments | thread list/comments `store/comment_search_repo.go:152`; drawer template | implemented |
| FR-053 | Comments | resolve/reopen `comment/comment.go:220`; count excludes resolved | implemented |
| FR-054 | Comments | whitespace-only rejected `comment/comment.go:345` | implemented |
| FR-055 | Comments | optimistic local count `comments.js:34`; no realtime drawer refresh | partial |
| FR-056 | Backlinks | `store/comment_search_repo.go:437`; path only teamspace name | partial |
| FR-057 | Comments | `canCommentPageACL` `handlers_d4:402`, `acl_eval.go:245` | implemented |
| FR-069 | Search | one endpoint `handlers_d4:805`, `search/search.go:53`; path metadata weak | partial |
| FR-070 | Search | title/teamspace/author/since parsed `handlers_d4:828`; quickfind chips | implemented |
| FR-071 | Search | title/path/snippet `handlers_d4:752`; one-term snippet highlight | partial |
| FR-072 | Search | Arrow/Enter/Esc and focus trap `web/src/islands/quickfind.js:85` | implemented |
| FR-074 | Search | post-query ACL filter `search/search.go:82` | implemented |
| FR-076 | Search | in-transaction FTS; benchmark `search/bench_test.go:153` uses canView=true | partial |
| FR-059 | Inbox | newest-first cursor list `store/share_notify_file_repo.go:803` | implemented |
| FR-060 | Inbox | All/Unread/Mentions filters `notify/notify.go:68`; only unread count returned | partial |
| FR-061 | Inbox | `notify/notify.go:138` → all unread, ignores active filter | partial |
| FR-062 | Inbox | per-item read/unread `handlers_d5_inbox_files.go:252` | implemented |
| FR-063 | Inbox | mention/access/system created; reply type never inserted `comment/comment.go:249` | partial |
| FR-064 | Inbox | preview/breadcrumb/excerpt `handlers_d5_inbox_files.go:21` | implemented |
| FR-065 | Inbox | `#b-<block>` deep link in item href and page anchors | implemented |
| FR-066 | Inbox | decide once `handlers_d5_inbox_files.go:332`; teamspace admin cannot decide | partial |
| FR-067 | Inbox | hub inbox frames on some actions; access request and block mention missing | partial |
| FR-077 | Sharing | role expansion `acl/acl.go:89`; page edit includes CapDelete | partial |
| FR-078 | Sharing | invite API `handlers_d5_share.go:504`; pending invites never listed | partial |
| FR-079 | Sharing | A42 `handlers_d5_share.go:614`; no `none` deny row | partial |
| FR-080 | Sharing | inherited block `handlers_d5_share.go:66`; only teamspace row, no ancestor grant | partial |
| FR-081 | Sharing | general access A29 `handlers_d5_share.go:345` | implemented |
| FR-082 | Sharing | canonical copy URL `chrome.js` share modal | implemented |
| FR-087 | Sharing | epoch bump `store/share_notify_file_repo.go:150` | implemented |
| FR-088 | Sharing | A39 create/A25 decide; recipient/role gaps | partial |
| FR-090 | Sharing | accept `handlers_d5_share.go:969`, grant tx `store/share_notify_file_repo.go:549` | implemented |
| FR-098 | Files | upload/serve `handlers_d5_inbox_files.go:459,564`; blob sniff/sanitize | implemented |
| FR-104 | Realtime | WS hub `realtime/hub.go:369`; replay/seq mismatch and snapshot format | partial |
| FR-105 | Realtime | `hub.go:970` UpdatePresence has no caller; client subscribes in `chrome.js:316` | missing |
| FR-108 | Sync | four pill states `web/src/islands/editor.js:75,115,225` | implemented |

## Findings

| ID | Severity | Title | Evidence | Impact | Fix sketch |
|---|---|---|---|---|---|
| BE-01 | S1 | Snapshot JSON uses Go field names, not the API contract | `page/snapshot.go:12`; `store/block_repo.go:14`; `store/page_repo.go:27`; `handlers_d1_pages.go:1074`; client `web/src/islands/editor.js:110` and `web/src/js/editor-blocks.js:388` | `GET /snapshot` returns `{"ID":...}`, `{"Blocks":...}`; JS reads `b.id`, `b.props`, `snap.page.title` and will append blocks with `id=undefined` on remote invalidation/resync/load-more. P0 FR-102/104 unusable in the browser. | Add JSON tags or dedicated DTOs for Page/Block/Snapshot; add a JS-shaped wire test; include `has_more`. |
| BE-02 | S1 | Presence is never produced | `realtime/hub.go:970` has no caller; no presence input frame in `hub.go:599`; client subscribes `web/src/islands/chrome.js:316` | FR-105 avatar stack never appears; 5s add/10s remove gates cannot pass. | Accept presence updates over WS/Wails (or REST), broadcast coalesced frames, expire+rebroadcast on a sweeper. |
| BE-03 | S1 | Embedded collection render bypasses the collection host ACL | `handlers_d3_collections.go:372` calls `buildDatabaseViewData` for any `CollectionID` without checking the collection host page; only page A is ACL-checked in `handlers_d1_pages.go:345` | A page author can insert a `database` block pointing at a private collection and expose its rows/values to any viewer of page A. P0 sharing/collections boundary broken. | After loading the embedded collection, require `canViewPageACL` on its host page (and downgrade `canEdit` accordingly). |
| BE-04 | S1 | Owners cannot access rows of a private collection | `acl/acl_eval.go:96` only loads an explicit `page_acl` for the collection host; row pages have no `owner_member_id` (`store/collection_repo.go` CreateCollectionRow) and `acl_eval.go:150` checks only the row page | In a private space the host page owner gets full caps, but PATCH `/rows/{id}/values` and row detail resolve the row page and deny; P0 FR-040 inline edit is broken for the default private container. | Inherit host ownership into row evals (or copy `owner_member_id` to row pages), and treat host owner as page full. |
| BE-05 | S1 | Restricted collection host does not cap its rows | `acl/acl_eval.go:161` calls `resolvePageRestriction` starting at the row page; `resolvePageRestriction` walks only `parent_page_id`, and rows have no parent page; host `Restricted` is never consulted | A restricted/collection page marked “Only invited” still exposes rows to any teamspace viewer through row URLs. Security hole. | Include the collection host in the row restriction chain and intersect caps with its explicit ACL. |
| BE-06 | S2 | Page Edit can delete a page; restore has no edit/delete check | `acl/acl.go:107` ExpandRole(edit) includes CapDelete; `acl_eval.go:252`; restore `handlers_d1_pages.go:852` only checks owner/admin | Anything with page Edit can trash the page and any workspace member can restore a trashed teamspace page, contrary to 08 §4 footnote 7 and A4. | Remove CapDelete from page-edit (or add a separate page-delete capability) and gate restore on CapEdit/CapDelete. |
| BE-07 | S2 | Trash/restore loses FTS and does not restore the subtree; trashed collection rows stay live | `store/page_repo.go:558` deletes `page_fts`/`block_fts` for the subtree; restore `:665` inserts only an empty `page_fts` row and does not rebuild `block_fts`; `DeletePageSoft` recurses on `parent_page_id`, but rows have no parent page (row creation in `collection_repo.go:663`) | Restoring a page makes its body unsearchable; child pages remain trashed; rows of a trashed collection remain live and title-searchable for 30 days. | Reindex all blocks on restore; restore descendants; soft-delete collection rows with the host or filter rows by host `deleted_at`. |
| BE-08 | S2 | Moving a collection leaves row pages in the old teamspace | `store/page_repo.go:517` updates descendants by `parent_page_id`; rows are not descendants; `CreateCollectionRow` copies the host teamspace into each row | After moving a collection to another teamspace/private space, its rows keep the old teamspace and ACL layer, causing leaks or lockouts. | Update row pages by `collection_id` in `MovePage`, or derive row teamspace from the host at read time. |
| BE-09 | S2 | Auth audit events are silently dropped | `handlers_auth.go:86,98,121,239,318,376` call `recordAudit` with workspace `""`; `store/audit_repo.go:48` rejects empty workspace; `recordAudit` ignores the error `handlers_auth.go:540` | Login failures, signups, email verification, password-reset requests/completions and workspace-less logins produce no audit rows, defeating D0 audit evidence. | Allow a global/system audit scope or use the user’s workspace; return/log audit errors instead of discarding. |
| BE-10 | S2 | Reply notifications are never created | `comment/comment.go:249` Reply only enqueues mentions; `handlers_d4:545` publishes inbox invalidation to `th.CreatedBy` but no reply row exists; DB permits `reply` (`06` DDL) | FR-063 reply type and FR-067 badge are broken; clients are woken to refetch an unchanged inbox. | Insert a `reply` notification to thread creator/participants (natural key) after commit; publish inbox only then. |
| BE-11 | S2 | Access requests skip teamspace admins and push no inbox frame | recipient query `store/share_notify_file_repo.go:684` only selects workspace owner/admin and page_acl full; decide requires CapShare `handlers_d5_inbox_files.go:375`; `handleAPIAccessRequestCreate` never calls `PublishInv` | Teamspace admins (who per A25 should decide) are neither notified nor authorized; badges update only on the next HTTP refetch. | Include teamspace admins in recipients; authorize via teamspace-admin role; fan out inbox invalidation to all recipients. |
| BE-12 | S2 | “Mark all read” marks every notification, not the visible filter | `notify/notify.go:138`; `store/share_notify_file_repo.go:899` updates all unread rows | Clicking mark-all while viewing Mentions or Unread clears unrelated access requests/system items; FR-061 says visible set. | Pass the active filter (and cursor/visible IDs) into the update. |
| BE-13 | S2 | Invite rate limit is defined but never enforced | `auth/ratelimit.go:23` PolicyInvite has no caller; invite paths `handlers_d5_share.go:599`, `handlers_d1_settings.go:383` | FR-095’s invite limit is absent; unlimited workspace invite/email generation. | Call `Limiter().Allow(PolicyInvite, wsID)` before creating invites. |
| BE-14 | S2 | Production server can start with console/noop mailer | `config/config.go:321` only requires SMTP when `Mailer=="smtp"`; console is accepted in non-dev | Verification/reset/invite email is silently discarded in a production install, breaking FR-089 and D0’s “refuses to start unconfigured” gate. | In non-dev require `Mailer=="smtp"` with address/from, or fail startup. |
| BE-15 | S2 | WebSocket replay contract is inconsistent; subscribed.versions always empty | client sends page version as `since` `web/src/js/realtime.js:12,21,40` and `chrome.js:316`; server interprets it as workspace seq `realtime/hub.go:843`; `server.go:186` omits `TopicVersion`; ACL publish only targets `page:<id>` `hub.go:1035` | Reconnect either gets a spurious `resync` (ignored by some islands) or misses frames; `subscribed` cannot reconcile; tree/membership changes never notify clients. | Set a real topic-seq cursor, supply `TopicVersion`, broadcast ACL on `tree:` too. |
| BE-16 | S2 | Lease expiry is never pushed; stale “X is editing” pills persist | only `granted`/`released` are published `handlers_d2_editor.go:347,393`; no `expired` frame or sweeper in `hub.go:956` | A crashed/closed editor leaves other users’ regions disabled indefinitely until reload/snapshot. FR-036/037 degraded. | Add expiry sweeper that publishes `expired` and clears rows. |
| BE-17 | S2 | `block_version:0` bypasses concurrency checks for props/split/convert | `ops.go:1148`, `:1298`, `:1852` pass `allowZero=true` to `versionMatches` | A client can silently overwrite concurrent todo/heading/table props, split/convert a changed block. Plan §3.2 requires block version equality; P0 concurrency/data-loss guarantee weakened. | Reject version 0 for existing blocks; only allow 0/1 for blocks created in this batch. |
| BE-18 | S2 | Descendant depth changes are not versioned/revisioned | `ops.go:2250` `shiftDescendantsDepthTx` updates depth only; delta snapshot uses revisions `page/snapshot.go:49` | Moving/indenting/deleting a parent changes children depth but remote clients never receive them in `?since`; indentation drifts until reload. | Bump child versions and append revisions (or emit affected IDs) when depth changes. |
| BE-19 | S2 | `op_id` is deduped only inside one batch | `ops.go:427` seenOps is local; no op-id table; plan §3.3 promises op-level dedupe | A timeout/retry that splits a batch can double-apply non-idempotent ops (moves, inserts with new ids) unless the HTTP key is reused. | Persist `(page, op_id)` or derive effect keys; replay the original result. |
| BE-20 | S2 | Collection pagination happens before filter/sort; board counts are page-local; no per-member last view | `dbview/service.go:461` fetches by order_key, then filters `:497-515` and sorts; `ListCollectionRows` cursor is order_key `collection_repo.go:812`; no last-view field | With >200 rows, sorts and filters are wrong per page, board counts/counts are incomplete, and the same view is not remembered per member (FR-043/045/041). | Sort/filter in SQL with a stable `(sort key,id)` cursor; persist last view per user. |
| BE-21 | S2 | Search filters ACL after SQL LIMIT and does N+1 ACL work; path is only teamspace | store LIMIT before ACL `store/comment_search_repo.go:500-512`; filter loop `search/search.go:82`; path label `handlers_d4:752` | Private top hits consume the result budget, so viewable matches are missing; 20 hits trigger many DB queries, risking FR-076/SC-2; FR-071 path is shallow. | Join an authorized page predicate or fetch a larger candidate set; memoize ACL per request; emit full breadcrumb path. |
| BE-22 | S2 | Public/share pages cannot load files; file rows/blobs are never GC’d for purged pages | `/f/{id}` and API file route are session-only `routes.go:224`, handler `handlers_d5_inbox_files.go:564`; purge `store/maintenance_repo.go:26` never marks file rows deleted; `HardDeleteFileRecords` has no caller | Images/attachments on `/pub` and `/s` return 403; purged pages keep file rows and blobs forever (storage leak). | Authorize files by share token or signed URL; mark file rows deleted and GC on page purge. |
| BE-23 | S2 | Page ETag ignores comment/view changes | ETag is `p<page.version>` `handlers_d1_pages.go:294`; comment resolve does not bump page version `handlers_d4:594`; view config updates do not bump it either | Reload with `If-None-Match` can return 304 after resolve or filter/view changes, showing stale comment counts/rows (FR-053/055/043). | Include comment count/view version in ETag or invalidate page version on those mutations. |
| BE-24 | S2 | Snapshot window omits `has_more`; page total is capped at 500 | `page/snapshot.go:12` has no has_more; limit branch `handlers_d2_editor.go:96`; `handlers_d1_pages.go:372` reports `TotalBlocks=len(rawBlocks)` after truncation | Client `loadMorePageBlocks` sees undefined and removes the button after one window; >700 blocks unreachable; UI total is wrong. | Add `has_more`/`total` to Snapshot and return the true live count. |
| BE-25 | S2 | “New page” ignores current context | `web/src/islands/chrome.js:100` posts only workspace_id/title | FR-005 requires creation in the current teamspace/page context; the button always creates a private root page. | Send `parent_page_id`/`teamspace_id` from bootstrap/active page. |
| BE-26 | S2 | Teamspace admins cannot manage teamspaces or decide access requests | `handlers_d1_settings.go:696` requires workspace admin; A25 decide requires CapShare, which `acl.go:98` does not grant teamspace admin | H29/A25 teamspace-admin flows fail; only workspace owner/admin can operate. | Authorize ScopeTeamspace admin in settings and access-request decisions. |
| BE-27 | S2 | Workspace can have multiple owners | `handlers_d1_settings.go:811` allows owner/admin to set `role=owner`; `handlers_d1_settings.go:532` transfer promotes before demoting; `store/workspace_repo.go:525` has no promotion guard | Violates “exactly one owner”; a failed transfer can leave two owners, and ownership invariant is no longer enforceable. | Make transfer atomic and reject promotions to owner outside a transfer. |
| BE-28 | S2 | Page render exceeds the ≤6 SQL query gate via per-page ACL N+1 | `handlers_d1_pages.go:228` calls `ListSidebarPages`; `shell.go:165` calls `canViewPageACL` for every sidebar page; `makeCanViewFunc` repeats for recents/backlinks | D1 acceptance “page render ≤6 SQL queries” fails; 20-page sidebars issue dozens of queries, threatening FR-076/SC-10. | Batch ACL projection (one query per page set) or cache page/teamspace principals per request. |
| BE-29 | S2 | `set_row_value` op bypasses the 8-type validation boundary | `ops.go:2073` accepts raw JSON; no `dbview.ValidateCellValue`; only property type is read; title update writes page/`page_fts` directly | API/import clients can store arbitrary JSON in a typed cell (e.g. number as string, unknown select option), violating FR-039 and corrupting sort projections. | Reuse `ValidateCellValue` and compute projections inside the op transaction. |
| BE-30 | S2 | Share-link comment POST has no CSRF/Origin check | `handlers_d5_share.go:1146` handles POST without `requireCSRF`; `serveShareLink` only parses form | Cross-site form posts can create comments on a known share URL; plan §5.2 requires a link-scoped token on share comment forms. | Add a link-scoped CSRF token or strict Origin check. |
| BE-31 | S2 | Block-text mentions do not fan out inbox invalidation | `ops.go:384` inserts notifications post-commit; handler `handlers_d2_editor.go:214` publishes only `page:` blocks | Mentioned users’ badges do not update within 5s; FR-031/067 degraded. | Publish `inbox:<uid>` for each new mention after commit. |
| BE-32 | S2 | Backup retention and off-host shipping miss the plan | `jobs/jobs.go:367` keeps 16 local backups (4h at 15min); scheduler `jobs/maintenance.go:32` has no off-host upload; no shipping job exists | Plan requires 48 quarter-hour backups and off-host shipping (RPO 15m); D6 gate and FR/ops evidence cannot pass. | Keep 48; add encrypted off-host upload with verification/manifest. |
| BE-33 | S3 | Legacy `/p/{slug}` requires a session | `routes.go:170` registers CapSession; H12 is public | Logged-out legacy links redirect to login instead of 301 to the canonical page. | Make the route public and let the ACL check in the handler decide. |
| BE-34 | S3 | `none` deny semantics are not representable; A42 `role:none` returns 500 | `page_acl` role check excludes none (`0001_init.sqlite.sql`), `handlers_d5_share.go:665` accepts none, `acl/acl.go:285` has no none branch | R4 “none blocks lower layers” is missing; sending none hits a DB constraint and surfaces 500. | Store a deny row or treat role none as an explicit deny layer; map to 422/delete. |
| BE-35 | S3 | Teamspace favorites are unsupported | `store/prefs_repo.go:90` only joins pages; `handlers_d1_pages.go:1027` only page state | FR-008 says page or teamspace; teamspaces cannot be favorited or shown in Home. | Add a teamspace favorite table/flag and sidebar/Home rendering. |
| BE-36 | S3 | Admin comment edit is advertised but rejected | `comment/comment.go:288` checks only author; `EditCommentInput.IsAdmin` unused; drawer marks admin CanEdit `handlers_d4:251` | Admins see an edit affordance that returns 403; inconsistent moderation. | Honor IsAdmin in EditComment or hide the affordance. |
| BE-37 | S3 | Indexing toggle is not persisted on an existing publish; republish changes slug | `handlers_d5_share.go:420-477` computes allowIdx but only writes it when creating a new publish; `ShareLink` unique slug keeps the revoked row | Toggling `allow_index` does nothing after publish; unpublish/republish yields `slug-2`. | Update the active publish link’s allow_index; reuse a revoked publish link on republish. |
| BE-38 | S3 | Search type filter and “every term highlighted” are incomplete; HTML fragments ignore Accept JSON | `handlers_d4:836` only special-cases `type=person`; `search/search.go:87` skips re-highlighting if any mark exists; `handlers_d4:306` always HTML | A21 `type=page`/`type=block` is ignored; snippets can highlight one of several terms; H8/H9 do not honor `Accept: application/json`. | Implement type filtering and always highlight all terms; branch fragment renderers on Accept. |
| BE-39 | S3 | Shell always reports email verified | `shell.go:188` hard-codes `EmailVerified: true` | Unverified users see a verified account state even though invite acceptance is blocked server-side. | Populate from `app_user.email_verified_at`. |
| BE-40 | S3 | Page create/move accepts kind and parent/teamspace combinations that violate the tree model | `CreatePage` does not validate `kind` (`store/page_repo.go:72`); `MovePage` accepts parent in teamspace A with `newTeamspaceID` B (`:427-473`); restore key collision returns 409 instead of relocating (`:302`) | Malformed row/doc pages and cross-teamspace parent links are possible; undo after key reuse can fail. | Validate kind, require parent/teamspace agreement, and relocate on restore collision as 06 §11 specifies. |

## Top 10 bugs to fix first

1. **BE-01** Add JSON tags/DTOs to snapshot Page/Block and a browser-shaped test; every remote edit currently risks corrupting the editor DOM.
2. **BE-03** Enforce the embedded collection host ACL; this is a direct read leak of private rows.
3. **BE-04** Make private-collection rows inherit host ownership; the default private container cannot edit its own tracker.
4. **BE-05** Include the host page in row restriction evaluation; restricted collections currently leak through row URLs.
5. **BE-02** Implement presence updates and expiry broadcasts; FR-105 has no server producer at all.
6. **BE-17** Reject `block_version:0` for existing blocks; it defeats the optimistic concurrency guarantee.
7. **BE-07/BE-08** Fix trash/restore and collection moves together: rows, FTS and teamspace must follow the host.
8. **BE-10** Create reply notifications and stop publishing empty inbox invalidations.
9. **BE-15** Unify the realtime cursor with hub `seq`, populate `subscribed.versions`, and broadcast ACL changes on the tree topic.
10. **BE-06** Split page-delete from page-edit and require edit/delete capability on restore.

## Gaps in verification

- No browser-level test asserts snapshot JSON casing, remote `inv` application, resync, or load-more; E2E passes without exercising BE-01/BE-24.
- The 100k FTS benchmark (`search/bench_test.go:153`) calls `canView=true`; real ACL filtering and N+1 cost are unmeasured, so FR-076/SC-2 is not actually proven.
- No two-browser presence/lease-expiry test; `TestLeaseOverlap200` covers in-process lease races, not hub frames, disconnect expiry or takeover UI.
- No real SMTP delivery test and no production startup test with `METIS_MAILER=console`; mailer behavior is only console/noop tested.
- No off-host backup/restore drill, no 48-snapshot retention test, no `doctor --verify` against a restored production-shaped snapshot.
- No 250-editor/1,000-rps soak, WS fanout benchmark, or page-render query-count assertion; the ≤6-query and ≤150ms fanout gates are unverified.
- The 500-case share matrix passes but does not cover embedded-collection ACL, restricted-host rows, or public-page file loading (BE-03/BE-05/BE-22).
- `go test ./internal/...` was run without `-race` and without `make check`/`repo-check`; the dirty tree was audited as-is (HEAD `a466f60` plus 60 modified files).
