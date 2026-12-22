# 09 — Editor

**Status:** Draft v1 for implementation · **Owner:** Editor · **Depends on:** 05 architecture, 06 data model, 08 permissions, 10 quality

The editor is a server-rendered document with one vanilla-JS island. Blocks are structured data; text is a span array, not HTML. The browser never owns canonical formatting, ordering, versions, or permissions.

## 1. Design stance and assumptions

- **A1.** One block owns at most one primary text region. Table cells are the only sub-regions.
- **A2.** `contenteditable="plaintext-only"` is the input primitive. Rich structure is rendered by the server and by a client projection, never authored as free HTML.
- **A3.** Browser offline is read-only: reads come from the last rendered snapshot, and a lost connection permits only a transient retry of at most 100 ops held in memory/`sessionStorage` for 5 minutes. There is no IndexedDB or other durable offline queue and no service worker in v1 (ADR-007); the 24-hour durable outbox belongs to the future desktop shell (ADR-008).
- **A4.** A page has at most 5,000 live blocks, ≤100 KB serialized per block, ≤64 KB of props, and ≤10,000 spans; larger pages lazy-load siblings in 200-block windows. These are the 05/06 limits.
- **A5.** Collaboration is lease-based, not CRDT-based. Concurrent editing of one region is prevented, not merged.
- **A6.** The hub is in-process. Leases and presence live in memory; a database fallback row exists only for reconnect, and losing the hub never loses content.

## 2. Block model

### 2.1 Record shape

```go
type Block struct {
    ID        uuid.UUID       `json:"id"`              // UUIDv7
    Workspace uuid.UUID       `json:"workspace_id"`
    PageID    uuid.UUID       `json:"page_id"`
    ParentID  *uuid.UUID      `json:"parent_block_id"` // nil at page root
    Depth     int             `json:"depth"`           // 0..4
    Type      string          `json:"type"`            // registry key
    Props     json.RawMessage `json:"props"`           // validated, <= 64 KiB
    PlainText string          `json:"plain_text"`      // projection for FTS
    OrderKey  string          `json:"order_key"`       // base62, <= 48 bytes
    Version   int64           `json:"version"`         // monotonic per block
    DeletedAt *time.Time      `json:"deleted_at"`      // soft delete, 30-day trash
}
```

Text lives inside `props.text` as a span array (§2.5); there is no parallel `spans` column. `plain_text` is recomputed in the same transaction as any text change. `parent_block_id` plus `order_key` defines the tree; the page is the only root. Unknown or forward-versioned types are preserved and rendered read-only, never dropped.

### 2.2 Type registry

`internal/block/registry.go` maps a type to `{Validate, Render, PlainText, SchemaVersion}`. Registration is explicit at startup. Nineteen core block types ship:

| Type | Props (validated) | Template | Semantics |
|---|---|---|---|
| `paragraph` | `{"text":[span…],"color?":"","bg?":"","props_schema_version":1}` | `blocks/paragraph.html` | `<p>` |
| `heading` | `{"level":1..3,"text":[span…],"toggleable?":false,"open?":false,"color?":"","bg?":""}` | `blocks/heading.html` | `<h2>`–`<h4>` (or semantic headings) + optional `<button data-toggle-btn>`; page title owns `<h1>` |
| `bullet_list` | `{"items":[{"text":[span…],"depth":0..4}]}` | `blocks/bullet_list.html` | `<ul role="list">` multi-item engine |
| `numbered_list` | `{"start":1..9999,"items":[{"text":[span…],"depth":0..4}]}` | `blocks/numbered_list.html` | `<ol role="list">` multi-item engine |
| `todo` | `{"checked":false,"text":[span…],"items?":[…]}` | `blocks/todo.html` | `<ul role="list">`, checkbox labelled by text |
| `callout` | `{"icon":"info","tone":"neutral","text":[span…],"color?":"","bg?":""}` | `blocks/callout.html` | `<aside role="note">` |
| `toggle` | `{"text":[span…],"open":false,"color?":"","bg?":""}` | `blocks/toggle.html` | `<button data-toggle-btn>` + collapsible `.block-children` |
| `blockquote` | `{"text":[span…],"color?":"","bg?":""}` | `blocks/blockquote.html` | `<blockquote role="note">` with optional child blocks |
| `column_list` | `{"props_schema_version":1}` | `blocks/column_list.html` | Flex row container of `column` blocks (stacks on `< 720px`) |
| `column` | `{"width":0\|10..90}` | `blocks/column.html` | Proportional flex column container (`2`–`4` columns + drag resize handles) |
| `equation` | `{"expression":"…"}` (`<= 4096` runes) | `blocks/equation.html` | Pure-Go LaTeX math SSR (`internal/block/math.go`) |
| `toc` | `{"props_schema_version":1}` | `blocks/toc.html` | `<nav aria-label="Table of contents">` auto-populated from page headings |
| `bookmark` | `{"url":"https://…","title":"…","description":"…","site_name":"…"}` | `blocks/bookmark.html` | `<a rel="noopener noreferrer nofollow ugc">` card unfurled via SSRF-hardened `POST /api/v1/bookmarks/unfurl` |
| `code` | `{"language":"go","caption":"path · go","code":"…"}` | `blocks/code.html` | `<pre><code>` with language label |
| `divider` | `{}` | `blocks/divider.html` | `<hr role="separator">` |
| `image` | `{"file_id":"uuid","caption":"…","width":800,"height":450}` | `blocks/image.html` | `<figure><img><figcaption>` |
| `database` | `{"collection_id":"uuid","view_id":"uuid"}` | `blocks/database.html` | `<section aria-label>` with a server-rendered table/board/list |
| `table` | `{"rows":[[span…]],"row_versions":[…],"header":true}` | `blocks/table.html` | `<table><th scope="col">`; static, not a collection |
| `file` | `{"file_id":"uuid","name":"q4-plan.pdf","size_bytes":48213}` | `blocks/file.html` | `<a download>` with name, size, and type icon; ACL-checked `GET /f/{id}` route (FR-100) |

The slash menu renders a 2-column grid mapped to Basic Blocks (`paragraph`, `heading`, `bullet_list`, `numbered_list`, `todo`, `toggle`, `blockquote`, `callout`, `code`, `divider`), Media & Embeds (`image`, `file`, `bookmark`, `equation`), and Advanced (`table`, `database`, `embed-db`, `subpage`, `toc`, `2col`/`3col`/`4col`), with ranked live filtering as the user types after `/`; `image` and `file` also insert directly from drag-and-drop uploads onto the editor canvas. Inserting non-text blocks (`image`, `file`, `divider`, `database`, `equation`) automatically ensures a trailing editable `paragraph` below (coalesced into the same debounced batch) and places focus predictably so the user can continue typing without touching the mouse. `database` rows are fetched with the requester's ACL applied; the embedded view never leaks rows the viewer cannot read. `props_schema_version` lets `Normalize` upgrade old props on read and persist the upgrade on the next edit. Secondary editor popovers, Find & Replace, Markdown/HTML clipboard conversion, math DOM preview/editing, and editor styles are code-split lazily into `web/src/blocks/{math,editor}/` so eager core bundles stay within gzip budgets (`TestAssetGzipBudgets`).

### 2.3 Children, nesting, and indentation

Any block may have children. Nesting is created by indent/outdent and capped at depth 4 (five levels, 0–4) with ≤200 live children per parent. A move that would exceed depth or create a cycle returns `422 invalid_move`; cycle detection walks ancestors with a recursive CTE capped at depth 5. Children inherit the page ACL, not the parent's lease.

### 2.4 Ordering

`order_key` is a base62 fractional index scoped to `(page_id, parent_block_id)`.

- Alphabet: `0123456789ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz`, ascending in ASCII. Comparison is byte order, never a locale collation.
- A key denotes the fraction `0.d1d2…` in base 62; empty string is the lower sentinel 0, `~` is the upper sentinel 1.
- `KeyBetween(lo, hi)` walks the common prefix, chooses a digit strictly between the first differing digits, and appends a middle digit (`V`, value 31) when digits are adjacent. Examples: `between("","")="V"`, `between("V","")="l"`, `between("a","b")="aV"`.
- The client sends `after_id` (or null), never an index or key. The server derives neighbors inside the write transaction, so replay is idempotent even if siblings changed.
- A unique partial sibling index rejects duplicate keys; the server re-reads neighbors and retries up to 3 times.
- Rebalance when a key exceeds 48 bytes or adjacent keys share a prefix >40 chars: lock the parent's children, assign evenly spaced 4-digit keys (`0001`, `0002`, …; 62⁴ ≈ 14.7M siblings), bump `page.version`, and write an audit event only for operator-triggered runs. Rebalance writes no revisions or notifications.

### 2.5 Rich-text span format

Spans are a flat, ordered array. There are no nested spans, offsets, or HTML strings.

```json
[
  {"t":"text","v":"Ordering is stored per child as a base-62 fractional "},
  {"t":"code","v":"order_key"},
  {"t":"text","v":" rather than rewriting a parent array. "},
  {"t":"mention","id":"3f2c…","v":"@Maya"},
  {"t":"link","href":"/w/acme-metis/p/8f1c…","v":"Q4 Architecture Spec","m":["b"]}
]
```

| Span / mark | Data | Rules | Render |
|---|---|---|---|
| `text` | `v`; optional `m`, `c`, `bg` | Marks `b`, `i`, `s`, `u` (no duplicates); allowlisted color tokens (`muted`, `red`, `orange`, `yellow`, `green`, `blue`, `purple`, `pink`) | `<b>/<i>/<s>/<u>` and `.txt-*`/`.bg-*` spans around escaped text (zero inline `style=`) |
| `code` | `v` | Atomic; no marks; no links inside | `<code>` |
| `math` | `v` | Inline LaTeX expression `<= 512` chars; atomic; no marks/colors | `<span class="math-inline" data-math="…">` with pure-Go SSR HTML (`RenderMathHTML`) |
| `mention` | `k` (`""\|"user"\|"page"\|"date"`), `id?`, `href?`, `v` label | Atomic; user/page label ≤80 chars, date ≤40 chars; page mentions populate `page_link` backlinks without user notifications | `<span data-mention>` or `<a data-mention="page">` |
| `link` | `href`, `v` label; optional `m`, `c`, `bg` | `https`, `mailto`, or workspace path; ≤2048 chars; no nested links | `<a rel="noopener noreferrer nofollow ugc">` |
| `text.m` | `b` bold, `i` italic, `s` strike, `u` underline | Apply to text or a link label; never to `code`/`math`/`mention` | Allowlisted tags only |

Canonicalization: drop empty spans, merge adjacent text spans with identical marks and color tokens, sort marks in the order `b,i,s,u`, reject invalid UTF-8 and control characters except `\n`/`\t`, and cap at 10,000 spans and 100 KB serialized. `plain_text` concatenates `v` with a space between entity spans. Typing at a span boundary inherits the preceding text marks but never extends a link, math, or mention implicitly. Both the floating `#format-toolbar` and inline Markdown auto-formatting (`**bold**`, `*italic*`, `~~strike~~`, `` `code` ``, `$math$`, `[label](https://…)` links) emit canonical spans reconciled server-side.

### 2.6 Mentions

A mention is an atomic entity span. Backspace or Delete adjacent to it removes the whole span in one operation; the caret cannot enter it. Validation requires the mentioned user to have `view` on the page at creation; otherwise `422 mention_not_visible`. If access is later revoked, the mention renders as `@label` with no link and no notification. Creating a mention emits `mention.created` only when the target currently has `view`. A mention never exposes an email address or a user not visible to the page audience.

### 2.7 Links and page links

External links allow `https` and `mailto` only (plain `http` is rejected in the editor; legacy content is preserved and rendered with a warning), reject embedded credentials, and are capped at 2048 characters. Internal links are workspace-relative paths (`/w/{workspace}/p/{id}`), so renaming or moving a page does not break stored text; the renderer resolves the current title. A missing or unauthorized target renders the label as plain text plus "Page unavailable". A link applied over a selection containing a mention is rejected rather than dropping the mention.

## 3. Editing operations

### 3.1 Operation envelope

All edits are batched into one request. Batches are atomic by default: `atomic` defaults to `true`, so any rejected op returns `409` with no writes. `atomic:false` exists only for bulk import tooling and is never sent by the editor ([07](07-api-and-sync.md) §3.4).

```http
POST /api/v1/pages/{page_id}/ops
Idempotency-Key: 018f…            (client UUIDv7; 24 h replay window)
Content-Type: application/json

{"base_version": 14, "atomic": true, "ops": [{"op_id":"…","op":"update_text","block_id":"…","block_version":14,"text":[…]}]}
```

Limits: 100 ops and 256 KB per request; 5 s handler deadline. Structural ops require `base_version == page.version`; text ops require `block_version` match and a lease held by the caller. Success returns `applied[]` and the new page version; a rejected op in an atomic batch returns `409` with `rejected[]` and no writes. A hard structural conflict returns `409` with the current version and no writes; validation is `422`; authorization is `403`; replay with a different body is `409 idempotency_key_reused`. The same key and body replays the stored response with `Idempotent-Replayed: true`.

### 3.2 Operations

| # | Operation | Payload | Preconditions | Server validation |
|---|---|---|---|---|
| 1 | `insert` | `type`, `after_id`, `props?`, `client_block_id?` | Parent editable; `create` on page | Registry type; depth; props schema; client ID unused |
| 2 | `split` | `block_id`, `offset` | Text region leased; offset ≤len | Offset on grapheme boundary; both halves valid; new key between |
| 3 | `merge` | `block_id`, `into_id` | Both editable; adjacent siblings | Merge-compatible types or explicit convert; combined spans ≤ caps |
| 4 | `indent` | `block_id` | Edit on block; previous sibling exists | Depth <4; previous sibling becomes parent; key recomputed |
| 5 | `outdent` | `block_id` | Edit on block; parent is not page root | New parent is grandparent; depth ≥0; key recomputed |
| 6 | `move` | `block_id`, `after_id`, `parent_id?` | Edit on source and destination | No cycle; depth ≤4; capacity; key recomputed |
| 7 | `convert` | `block_id`, `type`, `props?` | Edit on block | Registry allows conversion; text preserved; incompatible props rejected |
| 8 | `delete` | `block_id` | `delete` capability | Soft delete subtree; lease invalidated; tombstone for comments |
| 9 | `restore` | `block_id` | `delete` capability; parent live | Parent live; key/slug collision resolved or `409` |
| 10 | `update_text` | `block_id`, `block_version`, `text:[span…]` | Region leased; text ops | 100 KB/10k spans; canonical spans; mention/link ACL |
| 11 | `update_props` | `block_id`, `props` patch, `row_version?` for table cells | Edit on block | Per-type schema; immutable keys rejected; ≤64 KB; row version must match for cell writes |

Formatting is `update_text` with a new span array, not a separate mark op. Table cell edits use `update_props` with a cell address, guarded by the row version plus the table block's `block_version`; there is no per-cell lease. `split` and `merge` are the only ops that change block count implicitly. `delete` on a parent deletes descendants and returns their IDs so clients can drop local state.

### 3.3 Invariants

- **I1.** Every block belongs to one page; the page is the only root; depth is 0–4; no cycles.
- **I2.** `order_key` is unique and strictly increasing among live siblings; rebalance at 48 bytes.
- **I3.** The type exists in the registry; props validate; unknown props are rejected, not ignored; unknown stored types render read-only.
- **I4.** Text ≤100 KB serialized, ≤10,000 spans; props ≤64 KB; page ≤5,000 live blocks; ≤200 children per parent.
- **I5.** `block.version` increases by exactly one per touched block; each touched table row increments `row_version` once; `page.version` increases by exactly one per accepted batch. Table edits are guarded by `row_version` + `block_version`, never a per-cell lease.
- **I6.** Every accepted batch appends one `block_revision` per touched block; `(block_id, block_version)` is unique; revisions stay hot 90 days.
- **I7.** Authorization is checked per operation: `create` for insert, `edit_content` for 2–7 and 10–11, `delete` for 8–9, plus destination edit for 6.
- **I8.** A batch is atomic by default (`atomic` defaults to `true`): any rejected op rolls back the batch and returns `409`; `atomic:false` is reserved for bulk import tooling. The page version compare-and-swap is the final write; no hub or file I/O occurs inside the transaction.
- **I9.** Delete is soft for 30 days and cascades; restoring a block requires its parent to be live, otherwise the restore returns `409`.
- **I10.** No block may reference a page, parent, file, collection, or mention across workspaces.
- **I11.** Structural ops are server-ordered; clients never choose keys. Client-generated block IDs are UUIDv7 and are rejected if already used.
- **I12.** No op may mutate a trashed page, or a page whose ACL epoch changed under the request.

### 3.4 Validation pipeline

1. Decode with a 256 KB body cap; reject unknown fields and duplicate `op_id`s.
2. Check `Idempotency-Key`; return the stored response on replay.
3. Resolve page, ACL, `acl_epoch`, and lease ownership; authorize every op.
4. Validate registry, props, spans, links, mentions, and size caps.
5. Validate depth/capacity and compute keys; rebalance if needed.
6. Apply ops in order; bump block versions and `page.version` once; update `plain_text` and FTS in the same transaction; append revisions.
7. Commit; enqueue invalidation, presence, and notification jobs after commit, never before.

## 4. Client editing model

### 4.1 Regions and DOM contract

Each text block renders one region:

```html
<div data-block-id="0193…" data-block-version="14" data-field="text"
     contenteditable="plaintext-only" role="textbox" aria-multiline="true"
     aria-label="Paragraph">…</div>
```

Allowed children are text nodes and the allowlisted mark elements (`b`, `i`, `s`, `u`, `code`, `a`, mention span); a mention is `contenteditable="false"`. There are no user styles, classes, or event attributes. `spellcheck` is `false` by default because browser spellcheck can transmit page text to a third party; prose can opt in per workspace.

Input uses one delegated listener on `[data-island="editor"]`, not per-block listeners. `beforeinput` intercepts structural intent; `input` queues ops and flushes on 250 ms idle, 100 queued ops, blur, or `visibilitychange`, with a 2 s ceiling during continuous typing. The client keeps an optimistic block map keyed by `block_id`; the server response replaces it. Client budgets are keystroke-to-paint p95 ≤50 ms and edit acknowledgement p95 ≤400 ms ([10](10-quality.md) §4).

### 4.2 Caret and selection mapping

Selection is `{anchor: {block_id, offset}, focus: {block_id, offset}}` in UTF-16 code units, matching JavaScript and the Go validator (which counts UTF-16 explicitly). A mention counts as one unit; an emoji outside the BMP counts as two. Caret movement and deletion snap to grapheme boundaries using `Intl.Segmenter` where available. DOM→offset walks text nodes with a `TreeWalker`; offset→DOM walks the same order and clamps at region end. If a remote update shortens the block, the caret clamps and an `aria-live` message announces the adjustment.

The native selection is used within one region. A selection spanning blocks is a custom model (§5.1); the browser selection is collapsed to avoid inconsistent native behavior, and the range is painted by an overlay.

### 4.3 Input, IME, and composition

`compositionstart` sets `data-composing="true"`; no op is sent and no remote re-render is allowed until `compositionend`. The final composition string is diffed against the pre-composition text and committed as one `update_text`. `beforeinput` events with `isComposing` are ignored except for the final commit. Pending remote invalidations queue and apply after composition. This is required for Japanese, Chinese, Korean, and Vietnamese input; at least one IME per script is tested.

| Input type | Behaviour |
|---|---|
| `insertText` | Local insert; inherits marks per §2.5; debounce flush |
| `insertParagraph` | Prevent default; `split` at caret |
| `insertLineBreak` | Insert `\n` inside the block (Shift+Enter) |
| `deleteContentBackward/Forward` | Grapheme delete; at boundary merge or convert |
| `insertFromPaste` | Prevent default; normalized paste (§4.4) |
| `formatBold/Italic/Underline` | Bold/italic/underline map to marks; unsupported formats ignored |
| `historyUndo/Redo` | Prevent native history; use the model stack (§4.5) |
| `insertFromDrop` | Prevent default; block move or file upload |

### 4.4 Paste and drop normalization

Paste takes `text/plain` when present; otherwise it parses `text/html` in an inert `DOMParser` document and maps `h1`–`h3`, `p`, `br`, `ul/ol/li`, `blockquote`, `pre`, and `table` to blocks. Scripts, styles, images, iframes, and event attributes are dropped before mapping. Input is capped at 256 KB; longer pastes are truncated with a notice. CRLF, NBSP, zero-width characters, and trailing whitespace are normalized; smart quotes are preserved.

Plain-text pastes of 20 lines or fewer are checked for Markdown-ish prefixes (`# `, `- `, `1. `, `[] `, triple backtick) and converted when unambiguous. A bare URL becomes one link span, not a page-wide autolink. File drops go through the upload flow in [08-permissions-and-security.md](08-permissions-and-security.md); images are never inlined as data URLs.

### 4.5 Undo and redo

The local stack holds 200 entries. Typing coalesces within 750 ms in the same block; structural operations are single entries. Undo sends the inverse op with the current `block_version`/`base_version`; it is not a local-only DOM undo. A remote change clears the redo branch but not the undo history. If an inverse op conflicts, the client stops, keeps the local text in a recovery buffer, and offers "Copy my text" or "Reload block" rather than forcing the undo. Native browser undo is disabled so the model and DOM cannot disagree.

v1 undo covers text, block structure, and inline formatting only. Property changes (including table cells), comment actions, and database row edits are not undoable in v1; property/comment undo is deferred with the version-history UI (ADR-016).

### 4.6 Keyboard map

`Mod` = Cmd on macOS, Ctrl elsewhere. Shortcuts are ignored while a menu/dialog owns focus unless noted.

| Keys | Action |
|---|---|
| `Enter` | Split block (`todo` continues as a new unchecked `todo`, empty `todo`/`callout` converts to paragraph or outdents, end-of-callout exits to paragraph; in image caption/alt jumps to paragraph below; in last table row adds row or exits if empty) |
| `Mod+Enter` | Toggle `todo` checkbox; exit `code` block or static `table` to paragraph below |
| `Shift+Enter` | Soft line break within the block |
| `Backspace` at offset 0 | Merge with previous block or convert to paragraph (and deletes focused `divider`/`file` block) |
| `Delete` at end | Merge next block into this one |
| `Tab` / `Shift+Tab` | Indent/outdent up to depth 4; insert/remove 2 spaces in `code`; next/previous table cell (auto-appending a row on the last cell) |
| `Mod+B` / `Mod+I` / `Mod+U` | Bold / italic / underline |
| `Mod+E` | Inline code |
| `Mod+F` | Find & Replace bar across blocks (`Mod+F`, `Esc` to close) |
| `Mod+K` | Insert or edit link via inline link popover (when text selected); Quick Find otherwise |
| `Mod+Z` / `Mod+Shift+Z` | Undo / redo |
| `Mod+D` | Duplicate block below |
| `Mod+Shift+Backspace` | Delete block |
| `Alt+Up` / `Alt+Down` | Move block up/down (keyboard alternative to drag) |
| `Mod+Alt+0/1/2/3` | Paragraph / heading 1 / heading 2 / heading 3 |
| `Mod+Shift+M` | Open comments drawer & focus composer |
| `Mod+A` | Select block; again selects the page |
| `Mod+C` / `Mod+X` / `Mod+V` | Block clipboard / cut / paste-normalize |
| `/` | Slash menu at an empty block or after whitespace |
| `@` | Live-filtered mention menu with `↑`/`↓`/`Enter`/`Esc` |
| `Esc` | Close menu/popover/drawer; exit table or embedded database to paragraph below |
| `ArrowUp` at start / `ArrowDown` at end | Move focus across blocks (including `image`, `file`, `divider`, `table`, `database`; auto-creating a trailing paragraph below non-text bottom blocks) |
| `Shift+Arrow` across boundary | Extend multi-block selection |

## 5. Selection, handles, menus, toolbar

### 5.1 Multi-block selection

Anchor and focus are block/offset pairs. Shift+click, gutter drag, and Shift+Arrow at a boundary create a block range; selected blocks get `data-selected="true"` and a 2 px accent inset. Copy serializes blocks to `text/html` (server-equivalent markup) and `text/plain` with blank lines between blocks; cut deletes the range in one batch. Typing over a range is allowed only if every block is editable and the actor holds every text lease; the range is replaced by one paragraph. Otherwise a dialog explains which block is read-only. The selection size is announced via `aria-live="polite"` ("3 blocks selected"). `Esc` collapses to the focus block.

### 5.2 Block handles

A 24×24 px handle appears in the left gutter on hover or keyboard focus, with `aria-label="Block menu"`. Click opens: Turn into, Duplicate, Move up, Move down, Copy link, Delete. Drag reorders with a 2 px drop indicator and edge auto-scroll; the drop is validated by `move` and rejected with a reason if invalid. Cross-page drag is not supported. Every drag action has a menu and keyboard equivalent, satisfying WCAG 2.2 SC 2.5.7.

### 5.3 Slash menu

Typing `/` at an empty block or after whitespace opens a `role="listbox"` anchored to the caret. The region keeps focus and exposes `aria-activedescendant`; Arrow keys move, Enter inserts, Esc closes. Items are filtered by label and alias, grouped Basic / Media / Advanced, and capped at 8 visible rows. The six primary items match the wireframe: Text, Heading 1, To-do, Callout, Code block, Table. Inserting replaces the slash text and, for a container, places the caret in its first child.

### 5.4 Formatting toolbar

A floating `role="toolbar"` appears 200 ms after a non-empty selection within one region, positioned above the selection and never covering it. Buttons: Bold, Italic, Strikethrough, Code, Link; each is `aria-pressed` where stateful and has a visible focus ring. Link opens a small dialog with URL validation and a "Remove link" action. The toolbar is reachable with `Alt+F10` and arrow keys. On touch devices it docks above the virtual keyboard. Marks are applied by rewriting the span array server-side, so `execCommand` is never authoritative.

## 6. Collaboration in v1

### 6.1 Per-region single-writer lease

| Property | Value |
|---|---|
| Scope | `(page_id, block_id, field)`; `text` only. Table edits are not leased. |
| TTL | 15 s |
| Heartbeat | 5 s |
| Acquire | `POST /api/v1/pages/{id}/leases` on focus/first keystroke; one RTT; region read-only until granted |
| Release | Blur, 10 s idle, disconnect, or explicit release |
| Takeover | Only after expiry + 3 s grace; server clock only; no steal while the holder is live |
| Storage | In-memory hub is the fast path; the DB `lease` row is the fallback for reconnect/restart; clients re-acquire |
| Same user, second tab | Denied; banner "Editing in another tab" |

Structural operations do not require the lease. A block can be moved while leased; the holder receives `block.moved` and keeps editing at the new location. If the leased block is deleted, the holder gets `block.deleted`, local text moves to a recovery buffer, and the region becomes read-only. Formatting requires the text lease because it mutates the same spans. Table edits take no per-cell lease; they are serialized by the table block version plus the row version, and a cell write must match both.

### 6.2 Presence

Presence frames are `{user_id, block_id, field}`, refreshed every 3 s and coalesced to 100 ms. They carry no offset or selection; presence expires after 10 s without a refresh. The UI shows the avatar stack in the top bar (update within 5 s, remove within 10 s) and a "Maya is editing" pill on the leased region, as in the wireframe. Remote carets inside a region are deliberately not rendered because they would imply merge guarantees the system does not provide.

### 6.3 Remote invalidation

The hub sends `inv {page_id, version, block_ids, actor_id}` after commit. The client refetches changed blocks via `GET /api/v1/pages/{id}/blocks?ids=…`, swaps only blocks that are not locally dirty, and preserves focus and scroll. A dirty block is not overwritten; it enters the conflict flow in §8. `acl.changed` forces a permission snapshot refresh and closes unauthorized streams. Invalidation is at-least-once and idempotent by `(block_id, version)`.

### 6.4 Deliberately not supported in v1

- Concurrent edits to the same region; there is no OT or CRDT merge.
- Remote carets or selections; only block-level presence.
- Offline writes beyond the 5-minute transient retry; the v1 browser is read-only offline and has no durable queue.
- Cross-page block drag, multi-user undo, live comment re-anchoring, and simultaneous table-cell editing.
- Concurrent editing of the same table block; table edits are serialized by block version + row version, with no per-cell lease.

## 7. Rendering contract

### 7.1 Server output

`GET /w/{ws}/p/{id}` renders the full page with `html/template`. Every block emits a stable wrapper:

```html
<div class="block" data-block-id="0193…" data-block-type="paragraph" data-block-version="14" id="b-0193…">
  <p data-field="text" contenteditable="plaintext-only" role="textbox" aria-multiline="true">…</p>
</div>
```

Templates receive a sanitized view model, not raw `Props`. Text is inserted as text nodes or via contextual escaping; the renderer emits only `b`, `i`, `s`, `u`, `code`, `a`, and the mention span. There are no inline `style` or `on*` attributes and no user classes. Comments are rendered as spans with mention entities. Trashed, unauthorized, or missing blocks render nothing, never a redacted placeholder that reveals existence. Unknown types render a read-only JSON-preserving fallback.

### 7.2 Hydration

The server HTML is readable and navigable without JavaScript. The editor island attaches once to `[data-island="editor"]`; it does not attach per block. Regions are marked `data-editor-state="cold|warm|leased"`. A cold region has no listeners beyond delegation and no network state; focus warms it and requests a lease if the user has `edit_content`. Only blocks within one viewport of the visible range are prefetched. The initial render is capped at 500 blocks; older siblings lazy-load in 200-block windows, so the 5,000-block cap is the total, not the initial DOM size.

Re-rendering a block replaces its subtree, then restores selection from stored offsets. If the region is composing, the swap is deferred. If the response block version is older than the local optimistic version, the response is ignored and a refetch is scheduled. Without JS, the editor renders read-only with a "Editing needs JavaScript" banner; reads and comments still work.

### 7.3 Accessibility semantics

| Type | Markup | Required behaviour |
|---|---|---|
| Page title | `<h1>` region | Single `h1`; Enter moves to first block |
| Heading | `<h2>`/`<h3>` | Level from props; never chosen for size |
| Paragraph | `<p>` | `role="textbox"`, `aria-multiline` |
| Todo | `<ul role="list"><li>` | Checkbox has accessible name from text; done state announced |
| Callout | `<aside role="note">` | Icon `aria-hidden`; tone conveyed in text, not colour alone |
| Code | `<pre><code>` | Language label; `aria-label="Code block, Go"` |
| Divider | `<hr role="separator">` | Not focusable |
| Image | `<figure><img alt><figcaption>` | Alt required; decorative images use empty alt |
| Database | `<section aria-label>` | View switcher is a tablist; rows are a table/list |
| Table | `<table><caption><th scope>` | Header association; row/column counts announced |
| File | `<a download>` | Accessible name is the file name; size announced; never rendered inline |

Regions have `aria-label` ("Paragraph", "Heading 2") and `aria-describedby` for save/lease status. Save state uses a polite live region; conflicts and lease loss use assertive. Focus is never moved by a remote update. Reduced-motion users get no drag or menu animation.

## 8. Failure handling

| Failure | Detection | User-visible behaviour | Data handling |
|---|---|---|---|
| Offline | `navigator.onLine` + failed fetch | Banner "Offline — read-only"; version pill "offline" | Reads from the last snapshot; up to 100 ops retry in memory/`sessionStorage` for ≤5 min, then read-only; no durable queue and no service worker |
| Version conflict | `409` | Conflict card: Keep mine / Keep theirs / Open both (FR-107) | Local draft retained; "keep mine" commits exactly one version |
| Validation failure | `422` | Inline error; block reverts to last server state | Draft kept in recovery buffer |
| Permission lost | `401`/`403` | Re-auth dialog; page becomes read-only if still denied | Draft kept locally; copy/export offered |
| Lease lost | `lease_held` or expiry | "Maya is editing"; region read-only | Local text copied to recovery buffer |
| Server error | `5xx` | Toast; retry 3× at 0.5/1/2 s with jitter | Idempotency key prevents duplicates |
| WebSocket drop | Close/heartbeat miss | "Reconnecting…"; editing continues locally for ≤5 min | Backoff 1/2/4/8/15 s + jitter; resync by version; read-only after 5 min |
| Second tab | `lease_held` | "Editing in another tab" | Second tab read-only for that region |
| Server restart | Socket close | Reconnect and re-acquire leases | Leases lost; in-flight ops replay by key |
| Page deleted/moved | `410`/`404` | Notice and redirect to parent/trash | Local buffer offered for copy |
| Transient retry expired | >5 min offline or page ACL changed | Notice with "Copy unsent edits" | Buffer cleared only after explicit acknowledgement or logout |

## Open questions

All v1 questions are resolved in [13-decisions.md](13-decisions.md) §3; the answers are recorded here for traceability.

1. Block depth is five levels (0–4); a sixth is rejected with a toast (ADR-015, 09-Q1).
2. A callout is a leaf with inline text only; it does not own child blocks (09-Q2).
3. Marks render locally in the DOM immediately; the server reconciles the span array (09-Q3).
4. Firefox `plaintext-only` is required; there is no hidden-textarea fallback, and versions outside the last two stable releases are read-only (09-Q4).
5. There is no per-cell lease. Table edits use the table block version + row version; text leases remain per `(page, block, field)` (09-Q5).
6. The browser holds no 24-hour queue. A transient retry lives in `sessionStorage`, expires after 5 minutes, and is cleared on logout (09-Q6, ADR-007).
