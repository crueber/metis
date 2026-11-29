# ADR-0002: Permissive-Only Dependencies & the Accessibility Engine

## Status
Accepted (owner decision: MPL-2.0 is not approved, including dev-only test tooling)

## Context
The E2E suite must produce automated WCAG 2.2 A/AA evidence for the screens it drives. That evidence previously came from `@axe-core/playwright` and its transitive `axe-core`, both MPL-2.0 (file-level copyleft). The owner rejects MPL-2.0 even as a dev-only dependency, so the accessibility engine had to be replaced and every dependency re-audited.

Two constraints shaped the replacement: the E2E harness runs under Playwright, and the engine must not transitively bundle `axe-core` (which would reintroduce MPL-2.0). Siteimprove Alfa is MIT, mature, and its Playwright integration (`@siteimprove/alfa-playwright`) is independent of axe.

## Decision
1. **Permissive-only policy.** Go modules compiled into `cmd/metis` or `cmd/metis-desktop` and every npm package in `e2e/package-lock.json` must carry a permissive license: MIT, ISC, Apache-2.0, BSD-2-Clause, BSD-3-Clause, 0BSD, CC0-1.0, Unlicense, or Python-2.0. MPL, LGPL, GPL, AGPL, EPL, CDDL, SSPL, BUSL, and unknown licenses are rejected. `scripts/check-licenses.sh` enforces the Go allow-list and the npm lockfile allow-list with no exception table.
2. **Engine.** The E2E accessibility audit uses Siteimprove Alfa: `@siteimprove/alfa-act`, `@siteimprove/alfa-rules`, `@siteimprove/alfa-playwright`, and `@siteimprove/alfa-device`, all MIT.
3. **Contract.** `e2e/tests/helpers.mjs` exports `expectNoA11yViolations(page, label)`, called from the smoke, audit, usability, and deep-UX specs. It serializes the live document with `Playwright.toPage(await page.evaluateHandle(() => document))`, evaluates Alfa's stable rule set filtered to rules whose WCAG criterion is level A or AA in WCAG 2.2, and fails the test with a JSON summary (rule id, rule URI, WCAG criteria, target path, diagnostic messages) when any `Outcome.Failed` is produced. Otherwise the audit passes, and an empty rule set throws instead of silently passing.
4. **No severity filter.** Alfa does not assign axe-style impact levels, so the gate fails on every WCAG 2.2 A/AA failure rather than only axe's critical/serious subset. `CantTell` outcomes are not failures; they remain manual-review items, matching axe's "incomplete" handling.

## Consequences
- The npm tree contains no MPL-2.0 package; `@axe-core/playwright` and `axe-core` are gone from `package.json` and `package-lock.json`.
- The audit is stricter than before: a moderate or minor WCAG 2.2 A/AA failure that axe would have classified below "serious" now fails the test. Rule-level triage belongs in the app code, not in the helper.
- Alfa rule ids are `sia-rN` URIs, not axe rule ids, so failure summaries and any future suppressions must use Alfa identifiers.
- Full Go module graph audited (159 modules). Every module compiled into `cmd/metis` or `cmd/metis-desktop` (15) is permissive (MIT/BSD-3/ISC). Three graph-only requirements are not imported or linked (verified with `go list -deps` on both entry points): `github.com/hashicorp/golang-lru/v2` (MPL-2.0, required by `modernc.org/libc`'s `go.mod`; removing it requires an upstream change), `github.com/cyphar/filepath-securejoin` (dual MPL-2.0/BSD-3-Clause; the BSD-3 option is the one relied on), and `github.com/mattn/go-localereader` (no upstream license file; Wails tooling only). Re-audit if any becomes imported.
- Future accessibility engines must repeat this audit: permissive license, no transitive MPL, and a Playwright-compatible integration.
