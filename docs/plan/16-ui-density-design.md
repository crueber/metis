# 16 — UI Density Design Round (4-Tier Scale)

**Status:** Implemented (4 tiers: `tight`, `compact` default, `comfortable`, `spacious`; sidebar footer 4-option popover picker)  
**Skin Compatibility:** Atelier Press (`data-skin="atelier-press"`, Light & Dark)  
**Interactive Prototype:** [density-round.html](prototypes/density-round.html)

---

## 1. Why Expand Beyond Two Densities?

Today Metis only exposes two density states (`tight` and `compact` in `internal/store/prefs_repo.go`, `internal/server/shell.go`, `web/static/app.css`). Because both live at the compressed end of the spectrum (`13.25px` and `14px` body copy), users who spend hours reading long briefs, reviewing tables on high-DPI external monitors, or preferring calmer whitespace have no airy/comfortable rung without zooming the browser. Conversely, high-information triaging in databases and dense sidebars still benefits from `tight` and `compact`.

Expanding `data-density` cleanly to **four balanced tiers** (`tight`, `compact`, `comfortable`, `spacious`) lets every user pick their ergonomic sweet spot while keeping zero database schema migrations (stored in existing `app_user.preferences` JSON under `"density"`).

---

## 2. Four-Tier Token Ladder

All measurements derive from CSS custom properties on `html[data-density="..."]` (`rem` typography anchored at `16px` root to satisfy accessibility audit rules; layout geometry scaled consistently across chrome, tree navigation, editor rhythm, and database rows):

| Token / Dimension | **1. Tight** (`tight`) | **2. Compact** (`compact`, current default) | **3. Comfortable** (`comfortable`) | **4. Spacious** (`spacious`) |
|---|---|---|---|---|
| **Intent / Persona** | Power users, dense triage, smaller laptop viewports | Balanced default for notes + structured work | Extended writing, external HiDPI displays, relaxed focus | Long-form editorial reading, touch/pointer comfort, accessibility |
| `--fs-body` (Body copy) | `0.8125rem` (`13px`) | `0.875rem` (`14px`) | `0.9375rem` (`15px`) | `1.0rem` (`16px`) |
| `--lh-body` (Body line-height) | `1.42` | `1.50` | `1.60` | `1.68` |
| `--fs-chrome` (UI labels / nav) | `0.75rem` (`12px`) | `0.78125rem` (`12.5px`) | `0.8125rem` (`13px`) | `0.875rem` (`14px`) |
| `--fs-h1` (Page display title) | `1.4375rem` (`23px`) | `1.625rem` (`26px`) | `1.8125rem` (`29px`) | `2.0rem` (`32px`) |
| `--fs-h2` (Section headings) | `0.96875rem` (`15.5px`) | `1.125rem` (`18px`) | `1.21875rem` (`19.5px`) | `1.3125rem` (`21px`) |
| `--topbar-h` (Top header height) | `38px` | `44px` | `48px` | `52px` |
| `--sidebar-w` (Left sidebar width) | `220px` | `240px` | `256px` | `272px` |
| `--drawer-w` (Comments / inspector) | `264px` | `344px` | `360px` | `380px` |
| `--nav-row-h` (Sidebar row height) | `24px` | `27px` | `31px` | `36px` |
| `--nav-gap` (Gap between nav rows) | `1px` | `2px` | `3px` | `4px` |
| `--table-row-h` (Database / table row) | `27px` | `32px` | `38px` | `44px` |
| `--btn-h` (Standard control height) | `24px` | `26px` | `30px` | `34px` |
| `--block-gap` (Vertical block stack) | `5px` | `8px` | `12px` | `16px` |
| `--page-pad-y` × `--page-pad-x` | `20px × 28px` | `28px × 40px` | `36px × 48px` | `44px × 56px` |
| `--measure-w` (Fixed reading width) | `720px` | `720px` | `740px` | `760px` |

### Key Scaling Rules
1. **WCAG 2.2 AA Minimum Hit Targets (`>= 24px`):** Even in **Tight**, `--nav-row-h: 24px` and `--btn-h: 24px` maintain a `24px` vertical hit floor (`hit-min: 24px`), avoiding cramped `18–20px` micro-targets. Small icon actions get transparent hit-padding where needed.
2. **Proportional Canvas Breathing Room:** Adding `--page-pad-y`, `--page-pad-x`, and `--measure-w` ensures **Comfortable** and **Spacious** do not feel like oversized text stuck in a tight frame — outer margins and fixed measure scale together.
3. **Sub-Budget CSS Footprint:** Defining 3 override blocks (`[data-density="tight"]`, `[data-density="comfortable"]`, `[data-density="spacious"]` over `:root` default `compact`) plus migrating hardcoded canvas padding/measure rules to `var(--page-pad-*)` / `var(--measure-w)` adds an estimated **~120–150 bytes gzipped** to `web/static/app.css` (currently `17,748 B` vs `18,432 B` budget).

---

## 3. Control Surface & Migration Impact

### Where Users Switch Density
1. **Sidebar Footer (`web/templates/partials/sidebar.html`):**
   - *Option A (Simple Cycle Button):* Keep the compact footer micro-toggle `#toggle-density`, clicking cycles `Tight → Compact → Comfortable → Spacious` (zero visual clutter, `+0` height).
   - *Option B (Recommended — Segmented / Popover Stepper):* Clicking the `#toggle-density` pill (`Density: Compact`) opens a compact 4-option radio menu above the footer (matching `#ws-menu` ergonomics so users jump directly to any tier in 1 click without cycling through unwanted states).
2. **Settings → Appearance (`web/templates/screens/settings_account.html`):**
   - Replace the 2-option `<select id="pref_density">` with all 4 labeled options (`Tight`, `Compact (Default)`, `Comfortable`, `Spacious`) + concise descriptions of px/line-height scale.

### Backend & Contract Impact (Once Approved)
- Zero database migration needed (`app_user.preferences` JSON stores `"density"` string cleanly).
- Allowlist extension (`"tight"`, `"compact"`, `"comfortable"`, `"spacious"`) in:
  - `internal/store/prefs_repo.go` (`PatchUserPreferences`)
  - `internal/server/shell.go` (`buildShellViewData`)
  - `internal/server/handlers_d1_pages.go` (`PATCH /api/v1/me/preferences`)
  - `internal/server/handlers_d1_settings.go` (`POST /w/{ws}/settings/appearance`)
- Update SSR template defaults, `web/src/islands/chrome.js`, and E2E/server preference tests.

---

## 4. Open Questions for Review

Before implementing the 4-tier density system across Go, CSS, and templates:
1. **Tier Spacing:** Do these 4 tiers (**Tight / Compact / Comfortable / Spacious**) feel right in [density-round.html](prototypes/density-round.html), or should Tight be slightly tighter / Spacious even roomier?
2. **Sidebar Control UX:** Prefer the **popover 4-option picker** (`Option B`, jump directly in 1 click) or the **1-click cycle micro-toggle** (`Option A`) in the sidebar footer?
3. **Default for Existing / New Users:** Keep **`compact`** as default (`Compact`) so nothing changes unexpectedly on upgrade, or shift new-user default to **`comfortable`**?
