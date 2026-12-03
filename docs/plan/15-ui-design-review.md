# 15 — UI Design Review & Skinnable Theme Architecture

**Status:** Review & Prototype Specification (Pre-Implementation)
**Scope:** Visual, structural, and token-architecture audit of Metis's current UI (`web/static/app.css` + `web/templates/`), screen-by-screen critique of **Home**, **Inbox**, and **Content Page**, a budget-conscious **Skinnable Token Contract**, and three interactive offline HTML prototypes under [`docs/plan/prototypes/`](prototypes/index.html).

---

## 1. Executive Summary & Grounded Audit

Metis's current interface—codified in [04-design-system.md](04-design-system.md) and implemented in [`web/static/app.css`](../../web/static/app.css) (`96,388 B` raw / **`17,105 bytes` gzipped** against the `18 KiB` / `18,432 B` `TestAssetGzipBudgets` ceiling)—successfully avoids heavy-framework bloat and establishes solid accessibility fundamentals (`--hit-min: 24px`, explicit focus rings, `data-theme="light|dark|system"`, `data-density="compact|tight"`).

However, inspecting the live templates (`sidebar.html`, `topbar.html`, `home.html`, `inbox.html`, `page.html`, `drawer.html`) alongside `app.css` reveals why the UI currently feels **overly restrained, utilitarian, and structurally rigid**:

1. **Flat card & plane hierarchy:** Every container across Home (`.recent-card`, `.todo-card`, `.fav-links-card`), Inbox (`.notif-item`), and Page (`.doc-callout`, `.denied-panel`) relies on nearly identical `1px solid var(--border)` outlines on `--bg-elevated` with zero tonal depth, leading-edge elevation, or typographic contrast to separate *primary action*, *reading surface*, and *ambient reference*.
2. **Muted brand craft in sidebar & topbar:**
   - `.sidebar` (`224px`) and `.topbar` (`38px`) treat workspace identity and navigation identically—`Inbox`, `Home`, and `Trash` share the same row geometry as leaf pages, while the `.brand-mark` (`web/static/app.css:721`) hardcodes `background-color: #faf8f5` and inline SVG fills (`#0F4C81`, `#EA580C` in `sidebar.html:31`) that ignore theme and accent tokens.
   - `topbar.html` exposes `#topbar-presence-stack` and page controls, yet lacks a crisp visual home for workspace context vs. active collaboration state.
3. **Dense, passive Inbox triage:** `inbox.html` splits into a `310px` `.inbox-list-pane` and `.inbox-preview-pane`, but items use minimal visual type differentiation (mentions, block comments, watched-page edits, and workspace access requests look almost identical except for inline buttons on `access_request`), and the preview pane has no inline reply/resolve composer—forcing a context switch to the full page.
4. **Uniform Page canvas without document rhythm or live-edit clarity:** `page.html` jumps straight from a tight `.page-header` (`24×24` icon box + `25px` H1 + `.page-meta` pill) into `.block-stack`. Live collaboration features introduced in [14-pre-ga-scale-architecture.md](14-pre-ga-scale-architecture.md) (block leases, `page_watch` edit notifiers, bounded presence) currently surface as plain `.editor-status-banner` text or hidden chrome rather than calm, tactile editor affordances.
5. **Token coupling & CSS budget pressure:**
   - `web/static/app.css` duplicates the full 40-line dark palette twice (`[data-theme="dark"]` at lines 86–127 and `@media (prefers-color-scheme: dark) { [data-theme="system"] { ... } }` at lines 130–172).
   - Font tokens reference `'Inter'`, `'Newsreader'`, and `'JetBrains Mono'`, which are not bundled locally in `web/static/` (falling back silently to OS defaults), while `--font-serif` is coupled directly to H1/H2 without a `--font-display` abstraction.
   - Radii (`--r-sm: 4px`, `--r-md: 6px`), shadows, and border hairlines are hardcoded across component selectors rather than routed through semantic skin tokens, leaving only **~1.30 KiB** of gzip headroom before hitting `18 KiB`.

---

## 2. Screen-by-Screen Critique & Redesign Goals

### 2.1 Home (`web/templates/screens/home.html`)

| Aspect | Current Implementation | Friction Observed | Redesign Target |
|---|---|---|---|
| **Header & Briefing** | `.home-greeting` with `.home-h1` (`1.4375rem`) + muted `.home-date` | Feels like a plain text header above 4 identical recent boxes; no summary pulse of unread Inbox items or active watches. | Editorial/instrument briefing header combining date, workspace context, and quick pulse chips (unread mentions, open tasks). |
| **Recently Visited** | `.recent-grid` (`repeat(4, minmax(0, 1fr))`) of uniform `.recent-card` items | Every card has equal visual weight—databases, whiteboards, and prose briefs look indistinguishable. | Distinct type badges/icons, last-editor attribution, and clear primary vs. secondary surface separation. |
| **My Tasks & Checklist** | `.todo-card` stacked above `.db-table-wrap` in left `1.85fr` column | Checklist items and Task Tracker rows feel visually disconnected; table header competes with section kickers. | Unified focus-tasks module with clean status pills, due-date emphasis, and scannable source-page links. |
| **Right Column** | `Pinned Pages` + fuzzy-pin `<select>` form + `Favorites` + optional `.doc-callout` | `Pinned Pages` and `Favorites` duplicate page lists with nearly identical `.fav-links-card` chrome; fuzzy-pin `<select>` adds visual noise at rest. | Separate high-signal **Pinned Reads / Spaces** from a calmer **Activity Timeline** or collapsible pin action. |

### 2.2 Inbox (`web/templates/screens/inbox.html`)

| Aspect | Current Implementation | Friction Observed | Redesign Target |
|---|---|---|---|
| **List Pane (`310px`)** | `.notif-item` rows with `6px` `.unread-dot`, headline, timestamp, optional `.notif-sub` | At `310px` width, headlines wrap tightly; notification category (`@mention`, `access_request`, `page_watch`, `comment`) is not scannable at a glance. | Widen slightly or tighten metadata badges (category pill + actor avatar/initials + unread accent bar) and support an explicit `Requests` / `Watched` filter cue. |
| **Triage Actions** | Inline `Approve` / `Decline` only on `access_request`; preview toolbar only has `Mark as read` and `Open page ↗` | Replying to a mention or resolving a comment thread requires leaving Inbox and loading the page. | Keep one-click `Approve / Decline` for access requests, add diff summary for watched-page edits, and include a compact **inline quick-reply & Resolve** control inside the preview pane. |
| **Mobile (`<= 900px`)** | `.inbox-shell.has-selection` hides list pane; back button returns | Functional, but needs stronger visual hierarchy in the mobile preview header so context isn't lost. | Clear sticky mobile preview bar with breadcrumb + primary action. |

### 2.3 Content Page (`web/templates/screens/page.html` + `drawer.html`)

| Aspect | Current Implementation | Friction Observed | Redesign Target |
|---|---|---|---|
| **Document Header** | `24×24` `.page-icon` + `.page-h1` + indented `.page-meta` (`UpdatedLabel` + `.meta-pill` `Saved`) | Icon feels cramped beside H1; breadcrumb lives only in topbar; watcher/collaborator state is separated from document metadata. | Generous document kicker/breadcrumb + expressive icon treatment + unified metadata strip (last editor, save/sync state, active watchers/viewers, Watch toggle). |
| **Live Collaboration** | `.editor-status-banner` (hidden by default) and `#topbar-presence-stack` | Block leases (ADR-034) and `page_watch` updates lack dedicated, non-jarring visual patterns. | Surface calm, high-craft cues: inline **block-lease indicator** on the active block (`"Maya Lin editing · Auto-saved"`) and an unobtrusive **watched-page update toast** (`"Updated by Alex Chen · View diff"`). |
| **Rich Blocks** | Prose, callout, embedded `.database`, whiteboard/SVG canvas | Callouts, embedded database snippets, and whiteboard frames blend together when spacing and surface contrast are flat. | Give callouts tonal/border distinction, frame embedded Task Tracker snippets with crisp table/board headers, and treat Whiteboard blocks as tactile visual canvases with comment counts. |
| **Inspector Drawer** | `336px` `.right-drawer` (`Comments \| Backlinks \| History`) | Clean functional structure, but `.thread-group` and `.anchor-banner` feel cramped and visually identical to page cards. | Crisp anchored block-quote headers, clear resolved vs. open states, and a docked reply composer. |

---

## 3. Skinnable Theme / Token Contract (Future Skin Architecture)

To support multiple visual identities (or user-selectable skin packs) **within Metis's `<= 18 KiB` gzip `app.css` budget**, skins MUST **not** duplicate layout or component CSS. Instead, `app.css` should define one structural stylesheet driven by a **two-axis semantic token contract** on `<html>`:

- **`data-skin="<skin-id>"`** (`atelier-press` | `studio-workbench` | `nordic-daylight`) — controls surfaces, ink hierarchy, typography pairing, radii, border weights, and elevation.
- **`data-theme="light|dark|system"`** — controls polarity within the active skin.
- *(Optional)* **`data-accent="signature|cobalt|ember"`** — swaps the 5-token accent cluster without touching layout or surface tokens.

### 3.1 Semantic CSS Custom-Property Layers

| Layer | Required Tokens | Purpose |
|---|---|---|
| **Surfaces** | `--surface-canvas`, `--surface-sidebar`, `--surface-card`, `--surface-elevated`, `--surface-subtle`, `--surface-hover`, `--surface-active` | Separates chrome (`sidebar`), reading plane (`canvas`), grouped cards (`card`), and floating/active layers (`elevated`). |
| **Ink** | `--ink-primary`, `--ink-secondary`, `--ink-muted` *(decorative only)*, `--ink-on-accent` | Guarantees WCAG AA text contrast across light/dark skins (`--ink-muted` reserved for rules/icons, never body copy). |
| **Accents** | `--accent-primary`, `--accent-secondary`, `--accent-hover`, `--accent-ink`, `--accent-tint`, `--accent-border` | Drives active nav states, focus rings, primary buttons, unread indicators, and status/category differentiation. |
| **Typography** | `--font-display`, `--font-sans`, `--font-mono` | Decouples display/document titles (`--font-display`) from UI chrome (`--font-sans`) and metadata/code (`--font-mono`) using local/OS font stacks (zero external CDN requests). |
| **Geometry & Depth** | `--radius-card`, `--radius-control`, `--radius-pill`, `--shadow-card`, `--shadow-popover`, `--border-hairline`, `--border-strong` | Lets a skin shift from hairline-flat editorial (`4px–8px`, `shadow: none`) to crisp elevated sheets (`6px–10px`, subtle `1px` + soft shadow) or expressive organic surfaces (`12px–16px`). |

### 3.2 Budget-Conscious Migration Path into `web/static/app.css`

Currently `web/static/app.css` sits at **15,941 bytes gzipped** (`18,432 B` limit). Adopting this contract fits safely inside the budget via three low-risk steps:

1. **Deduplicate `data-theme="system"` dark tokens:** Consolidating the repeated `[data-theme="dark"]` and `@media (prefers-color-scheme: dark)` blocks (or resolving `"system"` to `"dark"`/`"light"` on the early inline `<head>` script) immediately frees **~450–600 bytes gzipped**.
2. **Alias legacy token names:** Map existing `--bg-canvas` / `--bg-sidebar` / `--accent` / `--font-serif` / `--r-md` variables to the new semantic layer (`--bg-canvas: var(--surface-canvas)`, etc.) so all 4,900 lines of component rules adopt skins automatically with zero template churn.
3. **Fix hardcoded brand SVG/surface overrides:** Replace `.brand-mark { background-color: #faf8f5 }` and hardcoded inline SVG hex fills in `sidebar.html` with `var(--surface-elevated)` and `currentColor` / `var(--accent-primary)` / `var(--accent-secondary)`.
4. **Ship one winning default skin + compact override blocks:** Each additional `[data-skin="..."]` block is ~25 CSS custom properties (~350–450 bytes gzipped per light+dark pair), meaning **all three skins fit inside the existing `18 KiB` gzip ceiling** once duplicate system-dark rules are removed.

---

## 4. Comparison of the Three Design Directions

Each direction below is built as a complete, offline-ready, interactive HTML prototype covering **Home**, **Inbox**, and **Content Page**, sharing identical realistic content (`Metis Engineering`, `Q4 Architecture & Scale Brief`, `Task Tracker`, `Whiteboard: Sync Topology`, and live `Light/Dark` + `Signature/Cobalt/Ember` accent switching).

| Dimension | 01 · Atelier Press | 02 · Studio Workbench | 03 · Nordic Daylight |
|---|---|---|---|
| **Archetype** | Elevated Tactile Editorial | Architectural Precision & Pro Tool Craft | Expressive Organic Surfaces & Soft Color Blocking |
| **Primary Surfaces (Light)** | Warm archival ivory `#F7F3EB` canvas, `#EFE9DD` linen sidebar, `#FCFBF9` cards | Cool alabaster `#F1F3F6` shell framing `#FFFFFF` elevated paper sheets | Sage-mist `#E8EFEA` sidebar, warm stone `#F8F7F4` canvas, `#F2EFE8` sand tint blocks |
| **Primary Surfaces (Dark)** | Deep espresso `#171513` canvas, `#1F1C19` sidebar, `#25221E` cards | Obsidian `#0C0E12` shell framing `#14171C` crisp panels | Deep forest-slate `#121816` canvas, `#18211E` sidebar, `#1D2723` cards |
| **Display & Body Font Stack** | Editorial serif display (`New York, Charter, Georgia, serif`) + clean system sans | Crisp geometric/neo-grotesque system sans (`-apple-system, BlinkMacSystemFont, Segoe UI, sans-serif`) for both UI and precision headings | Humanist/rounded-friendly sans display + legible sans body + tabular mono |
| **Signature & Secondary Accent** | Prussian Blue `#1D4E78` + Warm Vermilion `#C25934` | Cobalt/Indigo `#2D5BFF` + Emerald `#15803D` | Deep Pine Teal `#1F5E5B` + Warm Terracotta `#C86446` |
| **Radii & Elevation** | `--radius-card: 6px`, `--radius-control: 4px`, hairline `1px` architectural rules, `shadow-card: none` | `--radius-card: 8px`, `--radius-control: 6px`, crisp `1px` slate hairlines + tight `0 1px 2px` sheet shadow | `--radius-card: 14px`, `--radius-control: 10px`, soft tonal blocking + ambient `0 4px 16px` card lift |
| **Signature Screen Craft** | Newspaper-calm masthead briefing on Home; quoted block preview + reply in Inbox; publication-grade article & watcher strip on Page | Prominent `⌘K` shell trigger; keyboard-first Inbox triage (`J/K`, inline Approve/Deny); live block-lease chip + watched-page diff toast on Page | Bento-grid Home dashboard; conversational card-grouped Inbox; visual Table/Board database toggle + floating Page inspector pill |
| **Prototype Links** | [`01-atelier-press/home.html`](prototypes/01-atelier-press/home.html) · [`inbox`](prototypes/01-atelier-press/inbox.html) · [`page`](prototypes/01-atelier-press/page.html) | [`02-studio-workbench/home.html`](prototypes/02-studio-workbench/home.html) · [`inbox`](prototypes/02-studio-workbench/inbox.html) · [`page`](prototypes/02-studio-workbench/page.html) | [`03-nordic-daylight/home.html`](prototypes/03-nordic-daylight/home.html) · [`inbox`](prototypes/03-nordic-daylight/inbox.html) · [`page`](prototypes/03-nordic-daylight/page.html) |

---

## 5. Recommended Next Steps

1. **Interactive Review:** Open [`docs/plan/prototypes/index.html`](prototypes/index.html) directly in a browser (works 100% offline via `file://`) and evaluate all three skins across **Light/Dark**, **Signature/Cobalt/Ember** accents, and **390px mobile** drawer mode.
2. **Select Primary Direction (or Multi-Skin Pack):** Decide whether to graduate **Atelier Press**, **Studio Workbench**, or **Nordic Daylight** as Metis's default `data-skin`, or ship all three as selectable presets under `Settings → Appearance`.
3. **Implement Token Refactor in `web/static/app.css`:** Deduplicate `[data-theme="system"]` dark tokens, introduce the semantic `--surface-*` / `--ink-*` / `--accent-*` / `--font-*` / `--radius-*` layer, fix hardcoded `.brand-mark` colors, and verify `TestAssetGzipBudgets` stays well under `18 KiB`.
