# Metis runtime audit

- Binary: `dist/metis` → `metis a466f60-dirty (a466f60)`, commit `a466f602bb4f5494c67a558e70caac4845f7f197`; binary (22:17) is newer than the working tree, so no rebuild was needed.
- Environment: macOS arm64, free ports, throwaway SQLite data dir. Started with:
  `METIS_DEV=1 METIS_MAILER=console METIS_MODE=server METIS_ADDR=127.0.0.1:51157 METIS_ADMIN_ADDR=127.0.0.1:51158 METIS_BASE_URL=http://127.0.0.1:51157 METIS_DATA_DIR=<tmp> METIS_DB_URL=<tmp>/metis.db METIS_LOG_LEVEL=debug ./dist/metis serve`
- `METIS_TRUST_PROXY=1` was set only so each probe got its own `X-Forwarded-For` rate-limit bucket; the default is off. Server stopped and temp data removed after the run.

## Verdict

The security baseline is mostly sound: session rotation, CSRF on session APIs, login/reset throttling and account lockout, cross-workspace IDOR (page/collection/file/comment/notification), upload sniffing, and share-link/publish session isolation all held. However this build is not ready for multi-user use: a page `edit` grantee can delete the entire page (S1), and the third and later accounts on an instance cannot enter the app (persistent 500) (S1). Snapshot/collection/share JSON uses Go field names and stringified props, which visibly corrupts the live editor, and page restore loses descendants and search indexing.

## Repro log

| ID | Sev | Area | Request / flow | Expected | Actual (status/body) | Evidence |
|---|---|---|---|---|---|---|
| RUN-01 | S1 | Onboarding | Sign up users 1,2,3; each `GET /` after login | All reach `/w/{slug}/home` | User 2 → `/w/personal-01a220/home`; users 3+ → 500 “Unable to initialize default workspace.” Retries keep failing while the timestamp prefix is unchanged | `server.log`: `GET /{$}` 500; body contains that detail. Clean-DB repro twice |
| RUN-02 | S1 | Sharing/ACL | Grant Bob page role `edit`; Bob `DELETE /api/v1/pages/{id}` | 403 (docs: edit cannot delete a page) | 204 No Content; owner had to `POST …/restore` (200) | `DELETE /api/v1/pages/{pageID}` 204; grant `edit` 201 |
| RUN-03 | S2 | API/editor | `GET /api/v1/pages/{id}/snapshot`; then external edit while page open | Lowercase `id,title,version,props` object; live editor applies update | Snapshot 200 with `page.ID`, `blocks[].ID`, `blocks[].Props` (JSON string), `properties[].ID`, `grants[].GrantID`. Browser shows `v3 · synced` but old text and appends `<div class="block" id="b-undefined">` | API body; Playwright DOM after WS `inv` v3; phantom node |
| RUN-04 | S2 | Sharing | Share/publish a page with an image and file block; anonymous `GET /f/{fileID}` | Media loads for share/public visitor | 200 share/public HTML contains `<img src="/f/…">`; anonymous fetch → 403 | `shareMediaFetch 403`, `publicMedia.fetchStatus 403` |
| RUN-05 | S2 | Pages | Delete parent page (child exists), restore parent only | Subtree restored, or trash UI exposes child | Parent 200 restored; child snapshot stays 410. Child restores only if its ID is known | `cascadeChildAfterParentRestore: 410`; no trash route/UI |
| RUN-06 | S2 | Search | Page with block text `ZebraUnicornToken`; delete page, restore, search | Block content searchable again | 0 results after restore; `scope=title` still finds page. Block FTS was deleted and not rebuilt | `searchAfterPageRestore.n=0`; pre-delete `n=1` |
| RUN-07 | S2 | Leases | Tab A acquires block lease; tab B (same user) `update_text` with no `lease_id`; merge with no lease | 409 `lease_required`/`lease_held` | Tab B update → 200 and text replaced; merge → 200. Acquire correctly returned 409 for tab B | `secondTabUpdateNoLeaseID 200`; `mergeWithoutLease 200` |
| RUN-08 | S2 | Collections | 6 numbered rows + 1 no-number row; `?sort={numberProp}&dir=desc&limit=2` + cursors | Global desc order `∅,5,5,4,3,2,1` | Per-page slices: `[∅,5] [2,1] [4,3] [5]`. Sort is applied after cursor slicing | `paginatedSort` output; single page `sortDesc` is correct |
| RUN-09 | S2 | Sharing/CSRF | `POST /s/{commentToken}` with `Origin: https://evil.example.com`; anonymous and logged-in Bob | 403 CSRF, or neutral visitor identity | 200 “Comment posted.” Bob’s comment stored with Bob’s `author_id`; anonymous comment stored with link creator’s `author_id`. No CSRF token/origin check on `/s/` POST | `shareLinkCommentEvilOrigin 200`; persisted author IDs |
| RUN-10 | S2 | Notifications | Owner mentions Bob in a private page Bob cannot view | No notification, or title redacted/access request | Bob inbox shows unread mention with `page_title: "Notif Private Secrets"`; page and snapshot return 403 | `bobNotifications.unread=2`; private page 403 |
| RUN-11 | S2 | Editor ops | Successfully apply `update_text` with `op_id=X`; reuse `op_id=X` in a later batch | Deduped or 409 (docs promise op-level dedupe) | Second batch 200 and new text persisted | `opReuseSecond 200 applied:1`; `opReusePersisted:true` |
| RUN-12 | S2 | Editor ops | `convert` paragraph “B” → heading with `props:{level:2}` only | Text preserved (or 422 requiring full props) | 200; resulting heading text is `""` (silent loss) | `convertHeading.text:""` |
| RUN-13 | S3 | Comments | Create thread with random, other-page, or deleted block ID | 404/422 | 201; thread is marked `orphaned:true` later | `commentBogusAnchor 201`; cross-page 201 |
| RUN-14 | S3 | Pages | `PATCH`/`DELETE` on a trashed page | 410 during 30-day trash window | 403 `forbidden`; snapshot/web/ops/comments correctly return 410 | `trashedPatch/trashedDelete 403` |
| RUN-15 | S3 | Validation | Create page `kind:"bogus"`; create property `name:"  "` | 422 | Both 500: “Unable to create page.” / “Unable to create property.” | `invalidKindCreate 500`, `emptyPropertyName 500` |
| RUN-16 | S3 | Input limits | Create/rename page with 200,000/100,000-char title | 413/422 with a title cap | 201 and 200; oversized title stored | `createHugeTitle 201`, `renameHuge 200` |
| RUN-17 | S3 | Realtime | Open a page; WS startup sends two `sub` frames | One subscription, no error | Second frame → `{"type":"error","code":"rate_limited","message":"sub rate limit exceeded"}`; first sub succeeded | Playwright WebSocket frames |

## Crash/500 list

- `RUN-01` — `GET /{$}` after login for account 3+ → **500** (`Unable to initialize default workspace.`). Repro: fresh DB, create 3 verified users; user 1 gets `personal`, user 2 gets `personal-01a220`, user 3+ 500. The fallback slug is evidently not unique for users created in the same time window.
- `RUN-15` — `POST /api/v1/pages` with unknown `kind` → **500** `internal` / “Unable to create page.”
- `RUN-15` — `POST /api/v1/collections/{id}/properties` with whitespace-only `name` → **500** `internal` / “Unable to create property.”
- No panics observed; the process stayed up through all probes.

## Data-integrity checks

- Pass — restarted the same data dir (SIGTERM/restart): session, page + block props/version, collection + row, thread/comment, share link, file bytes all survived; exact idempotency replay returned 200 + `Idempotent-Replayed: true` with no duplicate block.
- Pass — `atomic:true` batch with valid insert + invalid op: 409, page version unchanged, insert absent. `atomic:false`: 200 `partial:true`, valid insert kept, invalid op rejected.
- Pass — lease expiry/takeover (19 s > 15 s TTL + 3 s grace): second connection acquired; wrong-connection release 409.
- Pass — session rotation on re-login; old session rejected. Wrong-password login, missing/wrong CSRF, bad Origin, and reused verification/reset tokens behaved correctly.
- Pass — files: `../../evil.txt` stored as `evil.txt`; HTML-as-PNG, SVG, MIME mismatch 415; 26 MiB 413; zero-byte 415; page delete hides file (404).
- Pass — invalid collection cells (select/status/date/person/number/checkbox/title) all 422 and row count unchanged; lossy property change 409 then 200 with `confirm_lossy`.
- Fail — cascade restore (RUN-05), block FTS restore (RUN-06), op-id dedupe (RUN-11), convert text preservation (RUN-12).
- Fail — cursor pagination returns globally unsorted results when a sort is requested (RUN-08).

## Top 10 bugs

1. RUN-01 — third+ signup cannot enter the app (persistent 500); multi-user onboarding is broken.
2. RUN-02 — `edit` grantee can delete the whole page (documented as full/admin-only).
3. RUN-03 — snapshot/collection/share JSON serialization breaks live editing and leaks internal fields.
4. RUN-04 — images/files are 403 on share and public pages, so shared media is broken.
5. RUN-05 — restoring a deleted parent leaves the whole subtree in trash with no UI to recover it.
6. RUN-06 — restoring a page permanently drops block-content search indexing.
7. RUN-07 — lease enforcement can be bypassed by same-user tabs omitting `lease_id`, and merge is not lease-gated.
8. RUN-08 — sorted collection pagination returns per-page rather than global order.
9. RUN-09 — `/s/{token}` accepts cross-origin POSTs and can attribute comments to a logged-in victim or the link creator.
10. RUN-11 — `op_id` is not deduped across batches, so retries can apply an edit twice.

## Not covered

- Wall-clock share-link/invite expiry (revocation and `max_uses` were tested), SMTP delivery, production TLS/cookie flags, password-reset expiry.
- Desktop binary, PostgreSQL, export/download, teamspaces, guest identities, admin `pprof` beyond localhost binding, backup/doctor.
- High-concurrency/race testing, WebSocket topic ACL fuzzing, full browser E2E/accessibility re-run, very large collections/pages near capacity limits.
