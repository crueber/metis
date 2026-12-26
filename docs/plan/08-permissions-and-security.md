# 08 — Permissions and Security

**Status:** Draft v1 for implementation · **Owner:** Platform · **Depends on:** 05 architecture, 06 data model, 09 editor

This document specifies the principal model, authorization evaluation, the role/action matrix, and the security controls for a single-binary Go deployment backed by SQLite in WAL mode. It is the normative source for route middleware, WebSocket authorization, and the permission test matrix in [10-quality.md](10-quality.md).

## 1. Scope and assumptions

- **A1.** One workspace is one tenant and one SQLite database. Cross-workspace sharing does not exist in v1.
- **A2.** Identity is email + password in v1. OIDC is designed for but not shipped; the principal model must not assume a local password exists.
- **A3.** IDs are UUIDv7 and are treated as opaque, but authorization never relies on unguessability.
- **A4.** The browser client is untrusted. Every action is re-authorized server-side; hidden UI is a usability affordance, not a control.
- **A5.** v1 has no concurrent editing of the same text region; the 15-second lease in [09-editor.md](09-editor.md) is an authorization-adjacent control and is enforced by the hub, not the client.
- **A6.** Audit retention is 400 days; page revision retention is 90 days.
- **A7.** Dual-mode boundary (ADR-025): in standalone desktop mode (`cmd/metis-desktop`, Wails v3), the application runs **100% in-process with zero listening TCP port** via Wails `AssetOptions.Handler` + native Wails events, and injects the auto-bootstrapped local Owner principal at the in-process transport boundary (no network exposure, no reliance on custom-scheme cookie flags, zero external backend or SMTP). In sharing server mode (`cmd/metis serve`), all production authentication, `__Host-` cookie, CSRF, rate-limit, SMTP, and 5-layer ACL controls apply without exception. Canonical Go package name for authorization is `internal/acl`.

## 2. Principal model

| Principal | Credential | Scope | Lifetime | Revocation |
|---|---|---|---|---|
| **User** | Email + password (argon2id), optional TOTP | Global identity; one membership per workspace | Account until deleted | Deactivate user; bump `session_version` |
| **Session** | 256-bit random token in `__Host-metis_session`; SHA-256 stored | One user, one workspace selection, one device | 30 d absolute, 7 d idle | Logout, logout-all, password reset, role change |
| **Share link** | `mts_shr_` + 20 random bytes in URL; SHA-256 stored | One page subtree, `view` or `comment` | 1 h–90 d, default 7 d | Revoke, expire, max-uses, password rotate |
| **Guest** (future; `guest_access` off) | User credential, page-scoped `guest` grant | Only explicitly granted pages/collections; flag-gated | Grant or flag lifetime | Revoke grant; disable `guest_access` |

**Users.** A user row is global; a `membership` row carries the workspace role (`owner`/`admin`/`member`/`guest`); page-scoped grants live in `page_acl`. Guests (`guest` workspace role / `metis_guest` OIDC tier) are strictly view-only and see only shared workspaces/pages explicitly granted to them.

**Sessions.** The cookie is `__Host-metis_session` with `Secure; HttpOnly; SameSite=Lax; Path=/` and no `Domain`, so the `__Host-` prefix is valid. Maximum 10 concurrent sessions per user. Successful login rotates the session ID. Password reset, TOTP change, and removal from a workspace bump `users.session_version`, invalidating every session on next request. IP and user-agent are stored for audit only and are never used as sole authentication factors.

**API tokens.** Not in v1. There are no personal access tokens and no public API in v1 (ADR-011); `/api/v1` is internal to the SSR islands. Tokens are deferred with the public API (13 §4) and must not appear in v1 routes, scopes, settings, or tests.

**Share links.** Links are bearer capabilities, never identities. They grant at most the link role on the target subtree, cannot be re-shared, cannot call the JSON API, cannot upload, and cannot be converted into a session. Optional controls: argon2id password, email-domain allowlist, maximum uses, and expiry. Link validation is never cached for more than 5 seconds.

**Guests.** Guest grants are page or collection entries only. A guest who is mentioned in a comment on a granted page may read that thread but not the rest of the page's workspace context. A guest identity is created only by a workspace admin through the share dialog, is listed in the admin audit view, and is revoked when the page grant or the flag is removed. Enabling `guest_access` requires a workspace setting and a re-run of the permission matrix including the guest row.

### 2.1 Post-v1 principals (not implemented in v1)

**API tokens.** Deferred with the public API (ADR-011, 13 §4). Trigger: the internal `/api/v1` operation format is stable for two releases and a design partner commits to the integration. When enabled: scopes `pages:read`, `pages:write`, `comments:write`, `search:read`, `admin:read`; `mts_pat_` + 32 random bytes, SHA-256 stored, shown once, `last_used_at`; 90 d default, 365 d max, maximum 20 active per user. A token would inherit the creating user's live permissions, could never change passwords, email, MFA, roles, or billing, and would attenuate immediately when the user's role is reduced.

**Guest accounts.** Deferred behind the `guest_access` flag (13 §4); the principal model and the matrix row are specified so enabling it is a configuration change, not an ACL redesign.

## 3. Authorization model

### 3.1 Capabilities

Seven capabilities back the seven actions: `view`, `comment`, `edit_content`, `create`, `share`, `delete`, `administer`. Capabilities are expanded from a role at evaluation time; they are never stored on the session.

- `view` — read page metadata, blocks, comments, and backlinks the principal is allowed to see.
- `comment` — create, edit, and delete own comments; resolve/reopen threads; react.
- `edit_content` — change title, blocks, marks, and page properties.
- `create` — create pages, subpages, collections, and uploads in the authorized parent.
- `share` — invite principals, change general access, create/revoke share links, publish.
- `delete` — delete pages/collections into trash, delete blocks, delete any comment (moderation).
- `administer` — workspace settings, members, roles, audit, retention; page settings at page scope.

Sharing authority is deliberately narrow: only a page `full` grant or a workspace owner/admin (`manager`) holds `share` for a page. Page `edit` can change content and create subpages but cannot invite, change the ACL, change general access, or create/revoke share links (ADR-005, 08-Q2).

### 3.2 Roles

| Scope | Role | Capability summary |
|---|---|---|
| Workspace | `owner` | All seven; transfer ownership; delete workspace. Exactly one immutable owner; never booted or edit-restricted. |
| Workspace | `admin` (UI: Manager) | All seven except ownership transfer, workspace deletion, or restricting/removing the Owner (respects `protect_managers` on `edit_protected` pages). Content access is audited as `admin_override`. |
| Workspace | `member` (UI: User) | Default RW on non-protected workspace pages (`view`, `comment`, `edit_content`, `create`) and `full` on own private pages (`owner_member_id`); blocked from editing `edit_protected` pages. |
| Workspace | `guest` (UI: Guest) | Strictly view-only (`view`) on explicitly shared workspaces/pages; no private workspace or workspace creation. |
| Page/collection | `full` | All seven at page scope, including page settings and sharing within the grantor's ceiling. |
| Page/collection | `edit` | `view`, `comment`, `edit_content`, `create` subpages; block delete; no `share`. |
| Page/collection | `comment` | `view`, `comment` (comment-only access). |
| Page/collection | `view` | `view` only. |
| Share link | `view` / `comment` | `view` / `view` + `comment`; nothing else. |

### 3.3 Inheritance and override rules (ADR-033)

- **R1 — Hard deny first.** A disabled user, suspended workspace, expired/revoked link, or trashed page terminates evaluation with `deny`, regardless of other grants.
- **R2 — Specificity wins.** Evaluation layers, highest first and exactly: direct page grant (`page_acl`) → direct collection grant → own private page (`owner_member_id == caller`) → explicit `general_role` (`general_access`) → workspace baseline role (`IsWorkspacePage`, with `edit_protected`/`protect_managers` caps). The first layer that names the principal supplies the decision; lower layers are not merged.
- **R3 — Private-page isolation.** Private pages (`owner_member_id IS NOT NULL`) ignore workspace baseline roles for non-owners; non-owners require an explicit `page_acl` or `general_role` grant. On workspace pages (`owner_member_id IS NULL`), explicit `general_role` (`"view"`, `"comment"`, `"edit"`) governs non-manager `member`s above the `IsWorkspacePage` baseline (preserving `R6`, `R7`, `R9`, and `EditProtected`).
- **R4 — Overrides may reduce.** A page entry of `comment` for a workspace `member` yields comment-only. A page entry of `none` blocks all lower layers for that principal. There are no explicit deny entries in v1; `none` is the deny.
- **R5 — No escalation on grant.** A grantor cannot grant a capability they do not hold at that resource, cannot grant `owner`, and cannot add a principal to a workspace without `administer` at workspace scope. Only an owner can transfer ownership. Only a page `full` grant or a workspace owner/admin may invite or change ACL/share links; page `edit` cannot.
- **R6 — Ceiling by principal class.** A `guest` cannot exceed `view`; a share link cannot exceed `comment`.
- **R7 — Admin bypass is explicit and audited.** Workspace owners/admins short-circuit content ACLs with `admin_override` (subject to `protect_managers` for non-owner `admin`s); the audit event records the target page and reason. Admins cannot impersonate a user or read another user's private credentials.
- **R8 — Comment-only is a cap, not a role.** Applying comment-only strips `edit_content`, `create`, `share`, `delete`, and `administer` while preserving `view` and `comment`, regardless of source role.
- **R9 — Page restriction caps the subtree.** A page marked `restricted` intersects every descendant grant with the page's explicit ACL. A child cannot be more open than a restricted ancestor.
- **R10 — Link attenuation.** A link's effective role is `min(link role, creator's current role at creation time and now)`. If the creator loses access, the link is revoked within one ACL epoch. Link creation is itself a `share` action and is audited.

The four layers in R2 are exhaustive; there is no implicit merge and no allow-overrides-deny. `none` at the first layer naming the principal denies. A page grant may reduce inherited access but can never escalate beyond the grantor's role.

`06-data-model.md` §11 states the same most-specific-first principle; this document is the normative specification of evaluation order, attenuation and cache invalidation. A page-level `Can comment` must be able to downgrade a workspace member, which the share dialog requires, so a simple “maximum role” rule is not sufficient.

### 3.4 Evaluation order

```go
func Authorize(p Principal, pageID uuid.UUID, action Action) Decision {
    if hardDeny(p, pageID) { return deny("hard_deny") }          // R1
    if p.Kind == ShareLink { return linkDecision(p, pageID, action) } // R6, R10
    if p.WorkspaceRole == Owner || p.WorkspaceRole == Admin {
        return allow("admin_override")                             // R7 (respects protect_managers for Admin)
    }
    if !p.IsWorkspaceMember { return deny("not_member") }
    role, source := resolve(pageID, p)   // R2–R4: page → collection → own private → general_role → workspace baseline
    caps := expand(role)
    caps = intersect(caps, classCeiling(p), pageRestriction(pageID), commentOnly(pageID, p))
    return decide(caps, action, source)  // R5, R8, R9
}
```

`resolve` walks ancestors from the page to the workspace root and memoizes per request. A page with no matching layer and no general access denies.

### 3.5 Worked examples

| Scenario | Result | Why |
|---|---|---|
| Workspace `member`; page entry `comment` for Maya | Comment only | R2, R4: page layer is more specific |
| Workspace `member`; workspace page with explicit `general_role = "view"` (or `"comment"`) | View only (or comment only) | R2, R3: explicit `general_role` governs non-manager `member`s above `IsWorkspacePage` baseline (`edit` via `general_role` grants `view`/`comment`/`edit_content`/`create` without `delete`/`share`) |
| Workspace `member`; workspace page with `general_role = "edit"` AND `edit_protected = true` | View/comment only (no edit) | `EditProtected` strips edit/create/delete for `member`s even when `general_role = "edit"` |
| `guest` (`metis_guest`) in shared workspace; `general_role = "edit"` | View-only on granted pages; no edits or workspace creation | R6: guest ceiling is `view` |
| Workspace `admin` (Manager); workspace page with `general_role = "view"` | Full access, audited `admin_override` | R7: manager/owner override supersedes `general_role` (respecting `protect_managers` on `edit_protected`) |
| Share link `comment`, creator demoted to `view` | Link becomes `view`; existing comments stay readable | R10 attenuation |
| Page `edit` grant; attempt to invite or change ACL | Denied | R5: `share` requires page `full` or workspace owner/admin |
| Workspace `member` on `edit_protected` page | View/comment only (no edit) | Edit protection caps `User` edits while leaving `Owner` unaffected |
| Workspace admin opens a private page | Allowed, audited `admin_override` (unless restricted) | R7 |
| Page entry `none` on an open workspace page | Denied | R4: `none` blocks lower layers |

### 3.6 Caching and invalidation

| Cache | Key | TTL | Invalidation |
|---|---|---|---|
| Request memo | `(principal, page)` | request | — |
| Process LRU (10k entries) | `(user_id, page_id, acl_epoch)`; epoch = max(workspace, page) | 60 s | Epoch bump makes entries unreachable; async sweep |
| Link validation | `sha256(token)` | 5 s | Revoke/expiry checked at DB on every miss |
| Client permission snapshot | `(page, acl_epoch, user_version)` | page lifetime | WS `acl.changed` frame; refetch before next mutation |
| Route capability map | route template | process | Deploy only; deny-by-default registration test |

Every ACL mutation (`membership`, `page_acl`, `share_link`, `page.restricted`, `edit_protected`, `protect_managers`) increments `workspaces.acl_epoch` and the affected `pages.acl_epoch` in the same transaction. The hub broadcasts `acl.changed {epoch}` to the workspace; clients with an older epoch refetch and drop unauthorized subscriptions. HTTP requests are re-evaluated on the next request. Live-socket revocation target is **≤5 s**; HTTP target is **≤1 request**. Role changes also bump `users.session_version`, forcing session revalidation.

## 4. Permission matrix

Legend: **✓** allowed · **◐** partial/scoped (footnote) · **○** own resources only · **—** denied. Rows are scopes, not access levels: 4 workspace roles, 4 page levels, and 2 share-link variants (teamspaces removed per ADR-033). Page levels are Full access (`full`), Can edit (`edit`), Can comment (`comment`), and Can view (`view`).

| Scope | Role / level | View | Comment | Edit content | Create | Share | Delete | Administer |
|---|---|:--:|:--:|:--:|:--:|:--:|:--:|:--:|
| Workspace | owner | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ |
| Workspace | admin (manager) | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ◐¹ |
| Workspace | member (user) | ◐² | ✓³ | ◐⁴ | ◐⁴ | ○⁵ | ○⁵ | — |
| Workspace | guest | ◐⁶ | — | — | — | — | — | — |
| Page | full | ✓ | ✓ | ✓ | ✓ | ✓ | ✓ | ◐⁷ |
| Page | edit | ✓ | ✓ | ✓ | ✓ | — | ◐⁸ | — |
| Page | comment | ✓ | ✓ | — | — | — | — | — |
| Page | view | ✓ | — | — | — | — | — | — |
| Share link | view | ✓ | — | — | — | — | — | — |
| Share link | comment | ✓ | ✓ | — | — | — | — | — |

¹ No ownership transfer, workspace deletion, or owner-role change; respects `protect_managers` on `edit_protected` pages. ² Workspace pages, own private pages, explicit grants; private pages of others are invisible unless granted via `page_acl` or `general_role`. ³ Where `view` is held. ⁴ Workspace pages (except `edit_protected`) and own private pages. ⁵ Own private pages only. ⁶ Explicitly shared workspaces/pages only; strictly view-only. ⁷ Page settings and general access, within the grantor's ceiling; no workspace administration. ⁸ Blocks and comments; deleting a page/collection requires page `full` or workspace `owner`/`admin`.

### 4.1 Action → route enforcement

| Action | Middleware | Representative routes |
|---|---|---|
| `view` | `requirePage(view)` | `GET /w/{ws}/p/{id}`, `GET /api/v1/pages/{id}`, `GET /w/{ws}/p/{id}/comments`, export |
| `comment` | `requirePage(comment)` + CSRF | `POST /api/v1/pages/{id}/threads`, replies, resolve, `POST/DELETE /api/v1/comments/{id}/reactions` |
| `edit_content` | `requirePage(edit_content)` + CSRF + lease for text | `POST /api/v1/pages/{id}/ops`, title PATCH |
| `create` | `requireParent(create)` | `POST /api/v1/pages`, `POST /api/v1/files`, subpage create |
| `share` | `requirePage(share)` + step-up if link policy changed | `POST /api/v1/pages/{id}/share-links`, invite, general access; page `full` or workspace owner/admin only |
| `delete` | `requirePage(delete)` + CSRF | `DELETE /api/v1/pages/{id}`, block delete, comment moderation |
| `administer` | `requireWorkspace(admin)` | settings, members, `/settings/audit` + `GET /api/v1/workspaces/{id}/audit`, retention |

Routes are registered through a wrapper that requires an explicit capability; a route registered without one fails startup in development and returns `500` in production. This is the deny-by-default guard against IDOR/BOLA regressions.

## 5. Security controls

### 5.1 Passwords

Argon2id with `m=64 MiB, t=3, p=2`, 16-byte random salt, 32-byte output; target 200–300 ms on the reference host; rehash on successful login if parameters are below current policy. Maximum 5 concurrent hashes to bound memory. Password length 12–128 characters, NFKC-normalized, no composition rules, checked against a bundled 10k common-password list. Unknown emails run a dummy hash to equalize timing. Reset tokens: 32 bytes, SHA-256 stored, 30-minute expiry, single use; reset revokes all sessions. TOTP is optional at launch (FR-096) and recommended for owners/admins; 10 single-use recovery codes, argon2id-hashed.

**Email.** SMTP is required in v1 for address verification, password reset, and workspace invites. Development and tests use a console mailer that logs the message instead of sending it. There is no notification email in v1; the Inbox owns notifications (13 §4).

### 5.2 Sessions, CSRF, and WebSocket tickets

- Login rate limit: 10/min/IP (burst 5); the 11th attempt in a minute returns `429` with `Retry-After` (FR-095). After 10 failures for one account within 15 minutes, the account is locked for 15 minutes with unlock by email or timeout. Failures are generic and delayed 1 s → 30 s.
- CSRF: double-submit. A readable `__Host-metis_csrf` cookie carries a 32-byte token bound to the session; unsafe requests must echo it in `X-CSRF-Token`, and `Origin`/`Referer` must match the configured origin. `SameSite=Lax`; no state change on GET. Share-link comment forms carry a link-scoped token.
- WebSocket handshake: `POST /api/v1/ws-ticket` issues a 60-second, single-use HMAC ticket bound to `(session_id, user_id, workspace_id, origin)`. The `GET /api/v1/ws?ticket=<ticket>` handshake consumes the ticket atomically, validates `Origin`, and rejects cookie-only upgrades. Max 5 connections per user. Ping 30 s; idle close 90 s. This prevents cross-site WebSocket hijacking and limits replay.

### 5.3 Rate limits

| Surface | Limit | Burst | Key |
|---|---|---|---|
| Login | 10/min | 5 | IP |
| Password reset | 3/h | 3 | Email + IP |
| Invite | 50/day | 10 | Workspace |
| Comment/reply | 30/min | 10 | User |
| Page transaction | 120/min | 30 | User + page |
| Upload | 20/min | 5 | Session |
| Search | 60/min | 20 | User |
| Share-link password | 10/min, 50/day; 15-min lock after 10 failures | 5 | IP + link |
| Public page | 120/min | 40 | IP |

Limits are enforced in-process with a token bucket; 429 responses include `Retry-After`. Limits are per node; A1 makes this exact. Auth and share-link counters are also written to the audit log for anomaly review. API-token limits are post-v1 and do not exist in v1 (§2.1).

### 5.4 Upload validation

| Control | Rule |
|---|---|
| Size | 25 MiB/file; 10 GiB/workspace; streaming `MaxBytesReader` |
| Type allowlist | PNG, JPEG, WebP, GIF (static), PDF, `text/plain`, `text/markdown` |
| Sniffing | Magic bytes + `http.DetectContentType`; declared MIME must match; mismatch → 415 |
| Images | Decode, reject >40 MP or >8192 px/side, re-encode to strip EXIF/GPS/ICC scripts; GIF re-encoded to first frame |
| SVG/HTML | Rejected outright; never served inline |
| Malware | No AV scanner in v1. ClamAV is deliberately not a dependency (ADR-017); the residual risk is documented in §6 row 8. Controls are the MIME allowlist, magic-byte sniff, image re-encode, `attachment` disposition, and no active HTML render. Trigger for a scanner: an operator requirement or a sharing surface that serves untrusted binaries. |
| Storage | Content-addressed `data/blobs/<aa>/<bb>/<sha256>`; no user filename in the path; volume encrypted at rest; blob GC 30 days after the last reference |
| Serving | App route `GET /f/{id}` re-checks page ACL on every request; no public blob URL; `Content-Disposition: attachment` for PDF/text, `X-Content-Type-Options: nosniff`; file responses are never rendered as HTML |

### 5.5 SSRF and outbound requests

Except for the explicitly permitted surfaces below, v1 performs no background server-side fetch of user-supplied URLs: no remote image import, no webhooks, and uploads remain the only binary ingress. The egress firewall denies all unconfigured outbound traffic.

**Explicit user-triggered web bookmark metadata unfurling (`POST /api/v1/bookmarks/unfurl`):** invoked only by explicit user action (never fetched in the background), requiring authenticated non-guest workspace membership (`CapMember`), CSRF validation, and per-user rate limiting (`PolicySearch`). Unfurling enforces SSRF controls **unconditionally** — never bypassed by `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK` / `FederationAllowPrivateNetwork`: it allows `http`/`https` URLs only (no userinfo, max 2048 bytes, no whitespace/control chars), blocks `localhost`, `*.localhost`, `*.internal` (including `metadata.google.internal`), loopback, RFC1918 private, link-local (including `169.254.169.254`), multicast, unspecified, ULA (`fc00::/7`), CGNAT (`100.64.0.0/10`), and reserved prefixes (unmapping IPv4-mapped IPv6 first), resolves DNS once and pins the validated IP(s) directly at dial time with `Proxy: nil` and TLS `>= 1.2`, disallows redirects (`http.ErrUseLastResponse`), enforces a 2 MiB body cap and 5 s timeout, parses HTML metadata (`<title>`, `og:title`, `og:description`, `description`, `og:site_name`) with stdlib only, and returns a graceful `200 OK` host-fallback payload (`unfurled: false`) on DNS, SSRF, network, redirect, or non-HTML failures so internal network state is never disclosed.

For local installs only (standalone desktop and explicit operator CLI `metis update`, ADR-035), the stdlib-only updater (`internal/updater`) supports explicit CLI checks (`metis update`) and an opt-outable once-daily GitHub release-metadata check on standalone `cmd/metis-desktop` (disabled via **Settings → Account** or `METIS_DISABLE_AUTO_UPDATE_CHECK=1`; never auto-downloads or auto-installs, and `GET /api/v1/updates/status` performs zero network I/O). Downloads and verified installs run exclusively on explicit user action (from the snoozable `#update-toast`, **Settings → Account**, or `metis update`, with detached `PostShutdown` relaunch via `/_desktop/updates/restart`), pin requests to HTTPS GitHub Releases (`api.github.com`, `github.com`, `*.githubusercontent.com`) for `crueber/metis`, block private/loopback/link-local/multicast IPs at dial time, enforce Ed25519 `metis-release-v2` signature verification over `SHA256SUMS` (failing closed if no public key is embedded or configured via `METIS_UPDATE_PUBKEY`/`--pubkey`) plus SHA-256 verification of the downloaded artifact, reject tar-slip traversal and symlinks, and stay 100% network-disabled (`403 updates_disabled`) in hosted `ModeServer`.

### 5.6 XSS and content sanitization

User content is stored as structured JSON blocks ([09-editor.md](09-editor.md)), never as trusted HTML. Rendering uses `html/template` contextual escaping; no `template.HTML` is constructed from user input. The span allowlist is `text`, `code`, `mention`, `link` with marks `b`, `i`, `s`, `u`; links allow `https`, `mailto`, and workspace-relative paths only. Comments use the same span format. Pasted HTML is parsed in an inert document, allowlisted to block structure, and sanitized again server-side; `script`, `style`, `iframe`, `object`, `svg`, event handlers, and `javascript:`/`data:` URLs are dropped. Uploads are never rendered as active HTML: images appear only through `<img>` on the ACL-checked `/f/{id}` route, and PDF/text files are downloads. The editor never assigns user text with `innerHTML`; text nodes and `textContent` only.

### 5.7 CSP and headers

```
Content-Security-Policy:
  default-src 'none'; script-src 'self'; style-src 'self'; img-src 'self' data:; font-src 'self';
  connect-src 'self'; frame-ancestors 'none' (authenticated `page`/`row_detail` editor views scope `frame-src 'self'; object-src 'self'; frame-ancestors 'self'`, and authenticated `GET /f/{id}?inline=1` serves `application/pdf` with `Content-Disposition: inline` and `CSP: default-src 'none'; frame-ancestors 'self'` while keeping `GET /f/{id}` `Content-Disposition: attachment` and `frame-ancestors 'none'` everywhere else)
```

| Header | Value |
|---|---|
| `Strict-Transport-Security` | `max-age=63072000; includeSubDomains; preload` |
| `X-Content-Type-Options` | `nosniff` |
| `Referrer-Policy` | `strict-origin-when-cross-origin`; `no-referrer` on `/pub/` and `/s/` |
| `Permissions-Policy` | `camera=(), microphone=(), geolocation=(), payment=(), usb=()` |
| `Cross-Origin-Opener-Policy` | `same-origin` |
| `Cross-Origin-Resource-Policy` | `same-origin` |
| `Cache-Control` | `no-store` for authenticated HTML; immutable hashed assets |
| `Clear-Site-Data` | `"cache", "cookies", "storage"` on logout |

Fonts are self-hosted; the wireframe's font CDN is replaced at build time. Inline scripts/styles in templates are extracted at build time; no `unsafe-inline` and no nonce are used. Public share and publish pages use the same CSP, ship no editor bundle, and set `Referrer-Policy: no-referrer`.

### 5.8 Audit log

`audit_event` is append-only (SQLite triggers reject `UPDATE`/`DELETE`), with `id`, `ts`, `workspace_id`, `actor_id`, `actor_kind`, `action`, `resource_type`, `resource_id`, `outcome`, `ip_prefix` (/24), `user_agent`, `request_id`, `metadata_json`, `prev_hash`, `hash`. The hash chain covers the prior row; a daily digest is written to a separate sink. Events: login success/failure, logout, password/MFA change, role/grant change, share create/revoke/access, admin override, export, delete/restore, upload accepted/rejected, permission denial (sampled 10%), rate-limit lockout. Retention 400 days; actor identifiers are pseudonymized at 90 days; privacy deletion replaces actor PII with a pseudonym but preserves the action chain.

### 5.9 Secret management

`METIS_SECRET_KEY` (32 bytes, HMAC for tickets), `METIS_DB_KEY` (if SQLCipher), and SMTP credentials. Supplied via environment or a 0600 file outside the repo; never via flags, URLs, or logs. Key IDs (`kid`) allow rotation: new key signs, old key verifies for 24 h. CI uses short-lived OIDC credentials; release artifacts are signed. Backups use a separate `age` key held outside the database host. Logs redact `Authorization`, `Cookie`, `X-CSRF-Token`, `__Host-metis_csrf`, share-link secrets, and email bodies.

## 6. Threat model

| # | Threat | Vector | Mitigation | Residual risk |
|---|---|---|---|---|
| 1 | Credential stuffing | Leaked password lists | Argon2id, per-IP/account limits, lockout, generic errors, TOTP for admins | Reused strong password; phishing |
| 2 | Session theft | XSS or device compromise | HttpOnly, CSP, no user HTML, 7 d idle, rotation, logout-all | Malicious browser extension |
| 3 | CSRF | Cross-site form/fetch | Double-submit token, Origin check, SameSite=Lax, JSON content type | Same-site subdomain compromise |
| 4 | IDOR/BOLA | Guessing page/block IDs | Central `requirePage` middleware, deny-by-default routes, 100% authz branch tests | New route missing wrapper (startup guard) |
| 5 | Privilege escalation | Invite/share crafted grant | Grant ceiling, page `edit` cannot share, link attenuation, audit | Malicious workspace admin |
| 6 | Share-link leakage | Link pasted publicly | 160-bit token, hash at rest, expiry, password, max uses, noindex, no-referrer | Recipient reposts content |
| 7 | Stored XSS | Block text, marks, comments | Structured model, allowlists, contextual escaping, CSP | Sanitizer zero-day |
| 8 | Malicious upload | Polyglot/PDF/script | MIME sniff, allowlist, image re-encode, `attachment` disposition, same-origin ACL-checked route | No AV in v1; a polyglot may pass the allowlist |
| 9 | SSRF | Bookmark unfurl / federation / future URL fetch | Unconditional private/metadata/loopback/CGNAT/reserved IP block, DNS pinning, `Proxy: nil`, no redirects, 2 MiB / 5 s cap, graceful fallback, egress deny | New feature bypass |
| 10 | WebSocket hijack | CSWSH or ticket replay | 60 s single-use ticket, Origin check, no cookie upgrade, connection cap | Ticket stolen within 60 s |
| 11 | Share password brute force | Online guessing | Argon2id, 10/min + 50/day, 15 min lock, audit | Determined targeted guessing |
| 12 | DoS / exhaustion | Large bodies, hot loops | Body caps, timeouts, quotas, SQLite busy timeout, WAL checkpointing | Volumetric DDoS upstream |
| 13 | SQL injection | Dynamic SQL | Parameterized queries only, no string concatenation, `go vet`/semgrep, least-privilege DB file | SQLite zero-day |
| 14 | Audit tampering | Insider or host access | Append-only triggers, hash chain, external digest, least privilege | Root on host |
| 15 | Backup exfiltration | Stolen backup media/key | Encrypted backups, separate key custody, restore audit, 30-day object lock | Key theft |
| 16 | User/page enumeration | Search, 404, timing | ACL-filtered FTS join, uniform 404, rate limits, no directory for non-members | Timing side channels |

## 7. Data protection

**In transit.** TLS 1.3 preferred, 1.2 minimum with AEAD suites; HSTS preload; HTTP redirects to HTTPS; SQLite accessed over a local socket/file only; WebSocket over `wss`.

**At rest.** Host full-disk encryption is mandatory; SQLCipher is optional for defense in depth (08-Q3). Uploads live on an encrypted volume. Backups use `age` encryption and are tested by a quarterly restore drill. Keys are never stored beside the ciphertext.

**Backups.** `VACUUM INTO` snapshots every 15 minutes plus a blob manifest; retention is 48 quarter-hour + 14 daily + 8 weekly + 12 monthly copies, `age`-encrypted and shipped off-host to a versioned object store with a 30-day object lock. RPO is 15 minutes; RTO is 60 minutes (30-minute goal). Restore drills run quarterly.

| PII | Purpose | Retention |
|---|---|---|
| Email, display name, avatar | Identity, mentions, notifications | Life of account + 30 d |
| Password hash, TOTP secret, recovery hashes | Authentication | Until changed/deleted |
| Session IP prefix, user agent | Security audit | 90 d |
| Audit actor and IP prefix | Accountability | 400 d |
| Page/comment content | Product function | Until deleted + 30 d trash; revisions 90 d |
| Uploads | Product function | Page life + 30 d; blob GC 30 d after last reference |
| Login attempts / lockouts | Abuse prevention | 90 d |

**Export & External Import.** Workspace export produces JSON block data, rendered HTML, comment threads, membership metadata, and attachments as a ZIP, delivered by a 24-hour signed link; the action is audited. Page export (`format=md|html`, optional `include_subpages=1` ZIP) is available to any principal with `view` and strictly prunes inaccessible or restricted descendant branches. Exports exclude password hashes, sessions, share-link secrets, and audit internals. Notion and Obsidian/Markdown `.zip` imports (`CapWorkspaceAdmin`) enforce upload, uncompressed byte, entry count, and path-traversal caps, skip unsafe `.svg`/active media via `blob.Service`, downgrade non-https/non-workspace link schemes to plain text, and verify imported blocks through `block.Validate`. Published Metis Sites (`include_subpages`) prune restricted or creator-unauthorized subpages top-down, attenuate child access and scoped media tokens (`?st=`) identically to single-page publishes, and exclude non-indexable or revoked sites from `/sitemap.xml`.

**Delete.** Page delete moves to trash for 30 days, then hard-deletes blocks, revisions, comments, and orphaned uploads; unreferenced blobs are garbage-collected 30 days after the last reference. Workspace delete has a 30-day grace period, then purges the database and uploads; encrypted backups age out per the 48/14/8/12 rotation, and backups are not selectively edited. User deletion anonymizes the actor in audit (`deleted-user:<hash>`) and removes PII; authored content remains attributed to "Deleted user" unless the workspace requests content removal. Data-subject requests are fulfilled within 30 days; the audit records the request without retaining the requester's free-text justification.

## Open questions

All v1 questions are resolved in [13-decisions.md](13-decisions.md) §3; the answers are recorded here for traceability.

1. `guest_access` stays off at GA; trigger: external review in the top-3 requests for two quarters (13 §4).
2. Teamspace editors cannot share. `share` is reserved for page `full` and workspace owner/admin (08-Q2).
3. SQLCipher is optional; host encryption plus encrypted off-host backups is mandatory (08-Q3).
4. A user may hold a full membership in one workspace and a guest identity with the same email in another; identity is global, grants are per workspace (08-Q4).
5. Audit events are retained 400 days; actor identifiers are pseudonymized at 90 days, preserving the chain (08-Q5).
6. There is no scanner in v1, so there is no fail-closed scanner policy. If a scanner is added post-v1, PDF/binary documents fail closed and images remain re-encoded (08-Q6, ADR-017).
