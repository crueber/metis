# Metis — Design System

Status: implementation-ready draft. Every token value below is transcribed from `docs/plan/wireframes/metis_compact_editorial_paper_ui_wireframe.html` unless marked as an accessibility correction. **assumption** marks a decision the wireframe does not make; **proposal** marks a remaining corrective value that needs design sign-off. Accessibility prescriptions in §5, §6, and §9 are normative (ADR-019). Type ships in rem at a 16px root; the px figures are the 16px-root equivalents used to compare against the wireframe. Tokens are copy-ready CSS custom properties for `web/static/app.css`.

The product is an editorial reading surface with a compact, instrument-like chrome: serif for titles and document headings, sans for UI, mono for identifiers and code. Two palettes: **Editorial Paper** (light, warm off-white) and **Evening Study** (warm dark, never blue-black). Accent is a single terracotta; green, slate, and amber carry state.

## 1. Principles

| # | Principle | Consequence |
|---|---|---|
| 1 | Paper, not glass | Warm neutrals, hairline borders, shadows only for floating layers |
| 2 | Compact by default | 38px header, 26px nav rows, 25px buttons, 30px table rows |
| 3 | Serif earns attention | `--font-serif` only for H1/H2 and the brand mark |
| 4 | One accent | Terracotta marks action, selection, and the current tab; never decoration |
| 5 | Density is a setting | Compact/tight change dimensions, never type families or hue |
| 6 | Borders before shadows | 1px `--border` separates planes; elevation is reserved for popovers and dialogs |

## 2. Tokens

60 base tokens, 33 dark overrides, 12 tight-density overrides. Naming is unchanged from the wireframe except that grouping comments are tightened. `--accent-ink`, `--on-accent`, and `--hit-min` are new accessibility tokens (ADR-019).

```css
:root {
  /* Type families */
  --font-sans: 'Inter', -apple-system, BlinkMacSystemFont, 'Segoe UI', sans-serif;
  --font-serif: 'Newsreader', Georgia, 'Times New Roman', serif;
  --font-mono: 'JetBrains Mono', ui-monospace, SFMono-Regular, Menlo, monospace;

  /* Type scale — compact desktop; rem at 16px root (wireframe px in comments) */
  --fs-chrome: 0.78125rem; /* 12.5px */
  --lh-chrome: 1.25;
  --fs-body: 0.875rem; /* 14px */
  --lh-body: 1.48;
  --fs-h1: 1.5625rem; /* 25px */
  --lh-h1: 1.2;
  --fs-h2: 1.0625rem; /* 17px */
  --lh-h2: 1.25;
  --fs-mono: 0.71875rem; /* 11.5px */
  --fs-micro: 0.625rem; /* 10px */

  /* Layout */
  --header-h: 38px;
  --sidebar-w: 224px;
  --drawer-w: 272px;
  --nav-row-h: 26px;
  --nav-gap: 2px;
  --table-row-h: 30px;
  --pill-h: 19px;
  --btn-h: 25px;
  --block-gap: 8px;
  --hit-min: 24px;

  /* Radii */
  --r-sm: 4px;
  --r-md: 6px;
  --r-lg: 8px;
  --r-pill: 999px;

  /* Editorial Paper — surfaces */
  --bg-canvas: #FAF8F5;
  --bg-sidebar: #F2EFEA;
  --bg-elevated: #FFFFFF;
  --bg-card: #FCFBF9;
  --bg-hover: #E9E4DC;
  --bg-active: #E4DDD3;
  --bg-code: #F4F1EC;
  --bg-callout: #F7F1EB;
  --border: #E4DFD7;
  --border-strong: #D5CEC3;

  /* Ink — --ink-muted is decoration only, never text */
  --ink-primary: #1F1E1C;
  --ink-secondary: #6B665E;
  --ink-muted: #969086;

  /* Accent */
  --accent: #C25934;
  --accent-hover: #8F3D20; /* changed from #A84A28; 7.35:1 with --on-accent */
  --accent-ink: #A84A28; /* accent text and light primary fill; 5.39:1 on canvas */
  --accent-tint: #F6E6DF;
  --accent-border: #E7C3B5;
  --on-accent: #FFFFFF; /* 5.71:1 on --accent-ink */

  /* State hues */
  --sage: #3F6E56;
  --sage-tint: #E5EFE9;
  --slate: #5B6068;
  --slate-tint: #EAECEF;
  --amber: #8C6226;
  --amber-tint: #F5ECE0;

  /* Syntax */
  --syn-kw: #A84A28;
  --syn-type: #2E6455;
  --syn-str: #6D5D2E;
  --syn-tag: #7A5477;
  --syn-muted: #8C867C;

  /* Elevation */
  --shadow-popover: 0 6px 20px rgba(31, 30, 28, 0.08), 0 1px 3px rgba(31, 30, 28, 0.05);
  --shadow-dialog: 0 18px 48px rgba(31, 30, 28, 0.16), 0 2px 6px rgba(31, 30, 28, 0.06);
  --backdrop: rgba(31, 30, 28, 0.32);
}

[data-theme="dark"] {
  --bg-canvas: #191816;
  --bg-sidebar: #201E1B;
  --bg-elevated: #24221F;
  --bg-card: #22201D;
  --bg-hover: #2C2925;
  --bg-active: #34302B;
  --bg-code: #211F1C;
  --bg-callout: #26211D;
  --border: #322F2A;
  --border-strong: #433E37;

  --ink-primary: #EDE8E0;
  --ink-secondary: #A39D93;
  --ink-muted: #767067; /* decoration only */

  --accent: #D46A43;
  --accent-hover: #E17C56;
  --accent-ink: #E08260; /* accent text; 6.36:1 on canvas */
  --accent-tint: #35231C;
  --accent-border: #5C3729;
  --on-accent: #191816; /* 5.02:1 on --accent, 6.36:1 on --accent-ink */

  --sage: #6EA889;
  --sage-tint: #1E2E26;
  --slate: #9CA3AF;
  --slate-tint: #272A30;
  --amber: #D2A35B;
  --amber-tint: #31281B;

  --syn-kw: #E08260;
  --syn-type: #78B79B;
  --syn-str: #D3B878;
  --syn-tag: #B794C0;
  --syn-muted: #7C766D;

  --shadow-popover: 0 8px 24px rgba(0, 0, 0, 0.38), 0 1px 3px rgba(0, 0, 0, 0.28);
  --shadow-dialog: 0 20px 56px rgba(0, 0, 0, 0.55), 0 2px 8px rgba(0, 0, 0, 0.35);
  --backdrop: rgba(10, 9, 8, 0.58);
}

[data-density="tight"] {
  --fs-chrome: 0.75rem; /* 12px */
  --fs-body: 0.828125rem; /* 13.25px */
  --lh-body: 1.42;
  --fs-h1: 1.4375rem; /* 23px */
  --fs-h2: 0.96875rem; /* 15.5px */
  --header-h: 34px;
  --sidebar-w: 212px;
  --drawer-w: 256px;
  --nav-row-h: 24px;
  --table-row-h: 27px;
  --btn-h: 23px;
  --block-gap: 6px;
}
```

## 3. Typography

| Token | Size (px at 16px root) | Line height | Weight | Family | Use |
|---|---|---|---|---|---|
| `--fs-h1` | 25px | `--lh-h1` 1.2 | 500 | serif | Page title; 23px override on Home greeting |
| `--fs-h2` | 17px | `--lh-h2` 1.25 | 500 | serif | Document section, database title, inbox preview title (18px inline) |
| `--fs-body` | 14px | `--lh-body` 1.48 | 400 | sans | Document paragraphs, to-do text |
| `--fs-chrome` | 12.5px | `--lh-chrome` 1.25 | 400/500 | sans | Body default, nav, table cells, drawer copy |
| `--fs-mono` | 11.5px | 1.5 | 400 | mono | Code blocks, numeric IDs |
| `--fs-micro` | 10px | `--lh-chrome` | 600 | sans | Uppercase section labels, group labels |

**Off-ramp sizes in the wireframe:** 9, 10, 10.5, 11, 11.5, 12, 12.5, 13, 13.5, 18, 23px — 11 raw values across 60+ declarations, in addition to the six tokens. This is intentional micro-tuning for a compact UI, but it means the ramp is descriptive, not prescriptive. **Normative:** the ramp ships in rem at a 16px root; the px list is the reference for design comparison, and no new px type sizes are added.

| Role | Size / weight | Notes |
|---|---|---|
| Button label | 12px / 500 | 11.5px at `.btn-xs` |
| Table cell | 12.5px / 400; task title 500 | Header 11px / 500, no uppercase |
| Status pill | 11px / 500 | 5px dot, 19px tall |
| Priority tag | 10.5px mono | 1px border, 3px radius |
| Code header | 10.5px mono | Muted |
| Kbd | 10px mono | `padding: 2px 4px`, 3px radius |
| Comment body | 12.5px / 1.4 | Indented 23px |
| Comment time | 10.5px | `--ink-secondary` (wireframe uses `--ink-muted`) |
| Lease pill | 10px / 500 | `--on-accent` on `--accent-ink`, 17px tall |

Font loading: Inter 400/500/600, Newsreader 400/500/600 plus italic 400 (optical size 6–72), JetBrains Mono 400/500. `font-smoothing: antialiased`. Serif titles use `letter-spacing: -0.02em`; uppercase labels use `+0.05em`/`+0.06em`. **Prototype only:** the wireframe loads these families from Google Fonts; production self-hosts the same files from `/static/fonts/` with `@font-face` and `font-display: swap`. No external font CDN ships (CSP `default-src 'none'` allows no third-party font origin).

## 4. Space, radii, layout

No spacing custom properties exist. Observed values: 2, 3, 4, 5, 6, 7, 8, 9, 10, 12, 14, 16, 18, 22, 24, 36, 48, 56px.

| Value | Where |
|---|---|
| 2px | Tab container padding, nav gap, block margins |
| 4px | Popover padding, kbd horizontal padding, icon-to-label offsets |
| 5–6px | Button label gap, card gaps, sidebar footer gap |
| 7–9px | Pill horizontal padding, board padding, table cell padding |
| 10–12px | Card padding, dialog padding, drawer padding |
| 14px | Topbar horizontal padding, modal padding |
| 18–24px | Section gaps, page canvas padding |
| 36px | Desktop page gutter |
| 48–56px | Bottom scroll padding |

**Assumption:** formalize a 2px-based scale (`--space-1: 2px` … `--space-12: 24px`, plus `--space-page: 36px`) before adding new components; do not add off-scale values.

| Dimension | Value | Token |
|---|---|---|
| Header | 38px (34 tight) | `--header-h` |
| Sidebar | 224px (212 tight) | `--sidebar-w` |
| Right drawer | 272px (256 tight) | `--drawer-w` |
| Nav row | 26px (24 tight) | `--nav-row-h` |
| Table row | 30px (27 tight) | `--table-row-h` |
| Button | 25px (23 tight); xs 22px visual | `--btn-h` |
| Minimum hit target | 24×24px, independent of visual size | `--hit-min` |
| Pill | 19px | `--pill-h` |
| Block gap | 8px (6 tight) | `--block-gap` |
| Page measure | 720px max | hardcoded |
| Home measure | 900px max | hardcoded |
| Inbox list pane | 310px | hardcoded |
| Quick Find dialog | 520px, `margin-top: 11vh` | hardcoded |
| Share dialog | 440px, `margin-top: 13vh` | hardcoded |
| Preview card | 620px max | hardcoded |

Radii: `--r-sm` 4px (buttons, inputs, nav, cards-in-columns), `--r-md` 6px (cards, callouts, code, tables, dialogs' inner blocks), `--r-lg` 8px (dialogs), `--r-pill` 999px (pills, chips, switches). Ad-hoc radii in use: 2px (lease range, team dot), 3px (kbd, checkbox, priority tag, view tab), 50% (avatars, dots). Avatars carry a 1.5px ring, not a radius.

| Breakpoint | Behaviour |
|---|---|
| ≥1081 | Sidebar and right drawer docked; recents 4-up; home `1.85fr / minmax(220px, 1fr)` |
| 1025–1080 | Sidebar docked; drawer absolute overlay + `--shadow-popover`; recents 2-up; home columns stack |
| ≤1024 | Sidebar fixed off-canvas + hamburger; recents 2-up; home columns stack; content padding `18px 16px 48px`; board 1 column; inbox preview hidden |

The 1024px sidebar breakpoint replaces the wireframe's 820px declaration (ADR-019/canon). At every width ≤1024 the sidebar is off-canvas and the hamburger is present; 1025px is the first docked width.

## 5. Color and contrast

| Role | Light | Dark | Use |
|---|---|---|---|
| Canvas | `#FAF8F5` | `#191816` | App background, topbar, page canvas |
| Sidebar | `#F2EFEA` | `#201E1B` | Navigation, board columns, toolbars |
| Elevated | `#FFFFFF` | `#24221F` | Cards, buttons, tables, menus |
| Card | `#FCFBF9` | `#22201D` | Drawer, inbox list, table headers |
| Hover / active | `#E9E4DC` / `#E4DDD3` | `#2C2925` / `#34302B` | Row and nav states |
| Border / strong | `#E4DFD7` / `#D5CEC3` | `#322F2A` / `#433E37` | Hairlines, selected outlines |
| Ink primary | `#1F1E1C` | `#EDE8E0` | Body, titles |
| Ink secondary | `#6B665E` | `#A39D93` | Supporting copy, icons |
| Ink muted | `#969086` | `#767067` | **Decoration only** — hairlines, non-text markers, disabled glyphs; never text |
| Accent | `#C25934` | `#D46A43` | Active tab underline, selection, tints and borders; not text on canvas |
| Accent ink | `#A84A28` | `#E08260` | Accent text and links; light primary fill |
| On accent | `#FFFFFF` | `#191816` | Label on accent fills only |
| Sage / slate / amber | `#3F6E56` / `#5B6068` / `#8C6226` | `#6EA889` / `#9CA3AF` / `#D2A35B` | Done / To Do / warning |

Measured WCAG 2.2 ratios (relative luminance, sRGB):

| Pair | Ratio | Verdict |
|---|---|---|
| `--ink-primary` / `--bg-canvas` | 15.71 | AA, AAA |
| `--ink-secondary` / `--bg-canvas` | 5.37 | AA |
| `--ink-muted` / `--bg-canvas` | 2.99 | Decoration only; never text |
| `--ink-muted` / `--bg-sidebar` | 2.76 | Decoration only; never text |
| `--accent` / `--bg-canvas` | 4.15 | UI boundary and large text only |
| `--accent-ink` / `--bg-canvas` | 5.39 | AA; accent text uses this |
| `--accent-ink` / `--bg-sidebar` | 4.98 | AA |
| `--on-accent` / `--accent-ink` (light) | 5.71 | AA |
| `--accent-ink` / `--accent-tint` (light) | 4.71 | AA |
| `--on-accent` / `--accent-hover` (light) | 7.35 | AAA |
| `#FFFFFF` / `--accent` (light) | 4.40 | **Unused after remediation**; falls short of 4.5 |
| `--sage` / `--sage-tint` | 4.99 | AA |
| `--slate` / `--slate-tint` | 5.35 | AA |
| `--amber` / `--amber-tint` | 4.62 | AA |
| `--border` / `--bg-canvas` | 1.25 | Decorative separator, not a control boundary |
| Dark: `--ink-muted` / `--bg-elevated` | 3.24 | Decoration only; never text |
| Dark: `--accent-ink` / `--bg-canvas` | 6.36 | AA |
| Dark: `--accent-ink` / `--accent-tint` | 5.35 | AA |
| Dark: `--on-accent` / `--accent` | 5.02 | AA |
| Dark: `--on-accent` / `--accent-hover` | 6.10 | AA |
| Dark: `#FFFFFF` / `--accent` | 3.53 | **Unused after remediation** |

**Normative remediation (ADR-019; release gate).** These values are prescribed, not proposals:
1. `--ink-muted` is decoration only. All text that the wireframe renders muted — timestamps, metadata, placeholders, 10–11.5px labels — uses `--ink-secondary` (5.37:1 light, AA dark). It is never text at any size.
2. Accent text and links use `--accent-ink`, not `--accent`; light `#A84A28` is 5.39:1 on canvas. Filled primary buttons use `--accent-ink` with `--on-accent` white in light (5.71:1), and `--accent` with `--on-accent` `#191816` in dark (5.02:1). `--accent-hover` is the fill hover; light changes from `#A84A28` to `#8F3D20` (7.35:1 with white). The raw wireframe `--accent` remains for tints, borders, selection, and the active underline where 3:1 UI contrast is sufficient.
3. Control boundaries use a 1px `--ink-secondary` border where the border is the only affordance (inputs, selects, checkboxes, switch tracks); `--border` and `--border-strong` are decorative separators (1.25:1 and 1.47:1). Do not claim 3:1 from them. This is a deliberate change from the wireframe's `--border-strong` controls.
4. The focus ring is the required non-color fallback: 2px `--accent-ink`, 2px offset, on every interactive element (§6).
5. `--on-accent` is the only label color permitted on an accent fill; do not hardcode white.

## 6. Elevation, borders, focus, motion

| Layer | Shadow | Notes |
|---|---|---|
| Flat | none | Default; separated by `1px solid var(--border)` |
| Popover / slash menu / overlay drawer | `--shadow-popover` | Light 8% + 5% layers; dark 38% + 28% |
| Dialog | `--shadow-dialog` | Light 16% + 6%; dark 55% + 35% |
| Backdrop | `--backdrop` + `backdrop-filter: blur(1.5px)` | Dialogs only |

| Motion | Duration | Easing | Applies to |
|---|---|---|---|
| Hover tint | 0.1s | default (`ease`) | Buttons, nav, rows, cards, checkboxes |
| Chevron / border | 0.12s | `ease` on transform | Nav collapse, Quick Find trigger, section header |
| Toast / switch | 0.14s | default | Opacity + 6px translate; switch background and thumb |
| Sidebar slide | 0.16s | `ease` | Off-canvas transform only |

No other durations exist. **Assumption:** motion tokens `--motion-fast: 100ms`, `--motion-base: 120ms`, `--motion-emphasis: 140ms`, `--motion-panel: 160ms` mirror these; no new durations.

**Focus:** the wireframe defines only `.input-compact:focus { border-color: var(--accent) }` and `.page-h1:focus { background: var(--bg-hover) }`. It has no `:focus-visible` rule and no visible ring on buttons, tabs, nav items, chips, or switches. This is a known wireframe gap, not the shipped behaviour.

**Normative (ADR-019; release gate):**

```css
:where(button, [role="tab"], [role="switch"], a, input, select, [contenteditable]):focus-visible {
  outline: 2px solid var(--accent-ink);
  outline-offset: 2px;
  border-radius: var(--r-sm);
}
```

- Never remove the ring. The 2px offset places it on the canvas, so keep `--accent-ink` on every control, including accent fills; do not substitute `--on-accent` for the ring.
- `input:focus-visible` keeps the `--ink-secondary` boundary and adds the ring; `:focus` alone must not be the only indicator.
- The ring is required on every interactive element, including nav items, tabs, chips, toggles, and keyboard-reachable `div` rows after they gain a role.
- Reduced motion: `@media (prefers-reduced-motion: reduce) { *, *::before, *::after { transition-duration: 0.01ms !important; animation-duration: 0.01ms !important; } }` — the sidebar, toast, and switch remain functional without movement.

## 7. Components

| Component | Spec | States |
|---|---|---|
| Button (secondary) | `height: var(--btn-h)` 25px; `padding: 0 9px`; `border-radius: var(--r-sm)`; `border: 1px solid var(--border)`; `background: var(--bg-elevated)`; 12px/500; `gap: 5px` | Hover `--bg-hover` + `--border-strong`; focus ring; disabled 45% opacity **assumption** |
| Button (primary) | Same geometry; light `background: var(--accent-ink)`, dark `background: var(--accent)`; `border-color` matches fill; label `--on-accent`; hover `--accent-hover` | See §5 remediation |
| Button (ghost) | Transparent bg and border, `--ink-secondary`; hover `--bg-hover` + `--ink-primary`; `.active` `--bg-active` | Used for Comments toggle, Mark all read |
| Button (danger) | **assumption** no error token exists; use `--accent-ink` border + text, filled only in confirm dialogs with `--on-accent` | Destructive confirms only |
| Button (xs) | 22px visual, `padding: 0 7px`, 11.5px, inside a 24×24px minimum hit target | Table tools, Send, Invite, Copy |
| Icon button | 22–26px square visual, ghost styling, 12–15px icon, `aria-label` required; 24px minimum hit target | Close, new page, mobile menu |
| Input | 26px, `padding: 0 8px`, `--r-sm`, `--bg-elevated`, 12px; `border: 1px solid var(--ink-secondary)`; focus adds the ring | Empty, filled, focus, invalid **assumption** |
| Select | 24px, `padding: 0 6px`, 11.5px, `--bg-canvas`, `1px solid var(--ink-secondary)` | Access level |
| Textarea | Not in the wireframe; **assumption** mirror input at auto height, 12.5px | Reply composer is single-line today |
| Pill (status) | 19px, `padding: 0 7px`, `--r-pill`, 11px/500, 5px dot, 5px gap | In Progress (`--accent-ink` on `--accent-tint`), To Do (slate), Done (sage) |
| Pill (meta / lease) | Meta: inline, `padding: 1px 6px`, 11px, 1px border; lease: 17px `--accent-ink` fill, 10px `--on-accent` text, 4px `--on-accent` dot | v14 · synced / "<Name> is editing" |
| Badge (count) | 15px tall, `min-width: 16px`, mono 10px/500, `--accent-ink` fill, `--on-accent`, `--r-pill`; not a pointer target | Hidden at zero |
| Tag (priority) | Mono 10.5px, `padding: 1px 5px`, 3px radius, 1px border | P0 `--accent-ink` on accent tint/border; P1 neutral |
| Nav item | 26px, `padding: 0 7px`, `--r-sm`, `--ink-secondary`; active `--bg-active` + 500 weight | Hover, active, collapsed parent |
| Tabs — view | Container 2px padding, `--bg-sidebar`, 1px border; tab 20px visual/3px radius inside a 24px hit target; active elevated + 1px shadow | Table / Board / List |
| Tabs — underline | Text 12px/500, `--ink-secondary`; active `--ink-primary` + `1.5px` accent bottom border | Drawer (height 100%), modal (7px pad-bottom), inbox (7px pad-bottom) — one underline implementation |
| Table row | 30px, `padding: 0 10px`, 12.5px, 1px right/bottom borders; header 28px on `--bg-card` | Hover `--bg-card` |
| Card | `--r-md`, 1px `--border`, `--bg-elevated`; padding 8–16px by context | Hover border-strong on interactive cards only |
| Callout | `--bg-callout`, 1px `--border`, `border-left: 2.5px solid var(--accent)`, `--r-md`, `padding: 9px 12px`, 13px/1.44 | Info (page), plus (Home), block preview (inbox) |
| Toast | Fixed `bottom: 14px`, `right: 16px`, `--ink-primary` bg, `--bg-canvas` text, 11.5px/500, `--shadow-popover`; fade + 6px rise; 1900ms | Hidden, show |
| Dialog | Native `<dialog>`, 1px `--border-strong`, `--r-lg`, `--shadow-dialog`, `max-width: calc(100vw - 24px)`; backdrop blur 1.5px | Open, closed; focus trapped |
| Drawer | 272px, `--bg-card`, left border; docked ≥1081, absolute overlay ≤1080 | Open, hidden |
| Tooltip | **assumption** — not implemented; only `title=` on avatars. Use `--bg-elevated`, 1px border, 11.5px, 4px padding, `--shadow-popover`, 400ms delay, `aria-describedby` | Icon buttons and truncations |
| Checkbox | 14px visual in a 24px hit target, `1.5px solid var(--ink-secondary)`, 3px radius, `--bg-elevated`; checked = `--accent-ink` fill + 7×4 `--on-accent` tick | Unchecked, checked, focus, disabled **assumption** |
| Switch | 30×17px, `--r-pill`, `--ink-secondary` off track; on = `--accent-ink`; 13px `--on-accent` thumb, 2px inset, 13px travel; 24px hit target | `aria-checked` true/false |
| Avatar | Circle, initials 9–10.5px/600, white or a per-swatch foreground that reaches 4.5:1; sizes 17 (owner), 20 (workspace, 4px radius), 22 (stack), 24 (access list) | Overlap −5px, ring `1.5px solid var(--bg-canvas)` |
| Kbd | Mono 10px, `padding: 2px 4px`, 3px radius, `--bg-sidebar`, 1px border, `--ink-secondary` | Inline hints |
| Highlight | `<mark>` accent tint, `--accent-ink` text, 2px radius, 500 weight | Search matches, backlink titles |

**Iconography:** inline SVG only, 9–15px, `fill="none"`, `stroke="currentColor"`, `stroke-width` 1.4–1.7, round caps and joins, `flex-shrink: 0`. No filled icons, no icon font, no third-party icon set.

## 8. Density modes

| Variable | Compact (px at 16px root) | Tight (px at 16px root) |
|---|---|---|
| `--fs-chrome` | 12.5px | 12px |
| `--fs-body` | 14px | 13.25px |
| `--lh-body` | 1.48 | 1.42 |
| `--fs-h1` | 25px | 23px |
| `--fs-h2` | 17px | 15.5px |
| `--header-h` | 38px | 34px |
| `--sidebar-w` | 224px | 212px |
| `--drawer-w` | 272px | 256px |
| `--nav-row-h` | 26px | 24px |
| `--table-row-h` | 30px | 27px |
| `--btn-h` | 25px | 23px |
| `--block-gap` | 8px | 6px |

Tight does **not** override `--pill-h` (19px), `--fs-mono`, `--fs-micro`, or `--nav-gap`; at tight density a 23px button and 19px pill converge, so keep pill text at 11px and do not shrink the pill without also shrinking the button. Radii, colors, and shadows are identical across modes. The two footer toggles disagree on label semantics: theme names the destination, density names the resulting state — standardize on "current state" for both.

## 9. Accessibility requirements

| Requirement | Rule |
|---|---|
| Contrast | Body and UI text 4.5:1; ≥24px or ≥18.66px bold 3:1; control boundaries and focus 3:1. Accent text uses `--accent-ink`; labels on fills use `--on-accent`; `--ink-muted` is decoration only and never text |
| Hit target | `--hit-min` is 24×24px for every pointer target (WCAG 2.2 AA); the visual size may stay smaller with invisible padding |
| Targets below 24px today | Checkbox 14px, view tab 20px, filter chip 21px, micro toggle 22px, xs button 22px, close icons 22px; each is wrapped to 24px (badge is not interactive) |
| Normative treatment | Wrap checkbox, tabs, chips, icon buttons, and micro toggles in a 24px min hit area via padding or `::before`; never enlarge the visible chrome |
| Type scale | rem at a 16px root; no px type sizes; body and control text floor is 12px / 0.75rem (`--fs-micro` 0.625rem is reserved for uppercase labels); 200% text zoom must pass without clipping |
| Focus | A visible `:focus-visible` ring on every interactive element (§6); `:focus` alone is not sufficient |
| Keyboard | Every interactive element reachable in DOM order; dialogs trap focus and restore it on close; `Esc` closes popovers, drawer overlay, and dialogs |
| Semantics | `role="tablist"`/`tab` with `aria-selected`; `role="switch"` with `aria-checked`; `role="status"` `aria-live="polite"` for toasts; `aria-label` on icon-only buttons |
| Motion | Respect `prefers-reduced-motion`; no parallax, no auto-playing motion |
| Zoom | Layout must survive 200% text zoom; sidebar and drawer collapse before the measure drops below 480px |
| Color alone | Status never relies on hue: pill text repeats the state; unread uses a filled vs hollow dot |

Known gaps to fix before sign-off: notification rows and backlink cards are `div`s with click handlers and no keyboard role; the unread dot is the only unread cue; placeholders inherit text color instead of `--ink-secondary`.

## 10. Gaps in the wireframe

| Gap | Consequence / resolution |
|---|---|
| No `:focus-visible` rules | Keyboard users had no reliable indicator; **resolved** by the normative ring in §6 |
| No spacing tokens | Values drift; 11 raw font sizes already exist; still open |
| No `--on-accent` or `--accent-ink` token | White-on-accent contrast could not be fixed per theme; **resolved** in §2/§5 |
| Type scale is px-only | User font scaling was ignored; **resolved** by rem tokens at a 16px root |
| No danger/error palette | Destructive actions borrow accent, which reads as "primary"; still open |
| No disabled, invalid, or loading treatments | States must be invented per screen; still open |
| WebKit-only scrollbar styling (6px, `--border-strong`, 3px radius) | Firefox and Safari differ; add `scrollbar-width`/`scrollbar-color`; still open |
| `prefers-color-scheme` never consulted | First run always light, even for dark-mode users; still open (System setting in 03 §10) |

## Resolved decisions (ADR-019)

| Former question | Decision |
|---|---|
| Is 12.5px chrome acceptable at 200% zoom? | Ship rem at a 16px root, test at 200%; body/control floor is 12px / 0.75rem |
| May `--ink-muted` remain a text color? | No; decoration only, microcopy uses `--ink-secondary` |
| Adopt `--on-accent`? | Yes; `--accent-ink` is added with it |
| Is "tight" a supported setting? | Behind a flag, default off, revisit with usage data |
| Which tab pattern is canonical? | Underline for text tabs; pill container for the Table/Board/List switcher |

The only remaining design proposal is the spacing scale in §4; it does not block accessibility sign-off.
