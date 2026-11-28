# Metis audit — plan vs build

Date: 2026-11-27. Build: `a466f60` + 60 uncommitted files (dirty tree), `metis a466f60-dirty`.
Method: five independent audits — backend FR coverage, frontend/screens, security &
architecture, quality/operations, and black-box runtime probing. 190 findings total
(14 S1, 78 S2, 98 S3). Full evidence in this directory.

## Verdict

The build is real and unusually complete for a v1: the full surface exists, the ACL engine is
deeply tested, golden rendering is strong, the desktop target is genuinely zero-port, and
basic security controls hold under probing. It is **not ready for a multi-user deployment**.
Three classes of defect block that: authorization is enforced per handler with no safety net
and several handlers get it wrong; the JSON wire contract for snapshots breaks live editing;
and the operational story (backup retention/manifests, production mailer, packaging) is unsafe.
Standalone desktop is materially lower risk because it runs one local owner with no socket.

## Plan coverage

| Measure | Result |
|---|---|
| P0 requirements | 46 implemented, 30 partial, 1 missing (77 total) |
| Screens | 11/11 render; 6 wireframe states match structurally |
| ACL matrix | 546 + 42 cells, 500 real HTTP authz cases, 100% statement coverage |
| Golden block rendering | 120/120 cases |
| E2E | 2 monolithic tests, Chromium-only, not in CI |
| Release gates (11-delivery §9) | 3 pass, 3 partial, 6 fail |
| CI vs plan | fmt/vet/unit/server-build only; no race, E2E, coverage, scanners, desktop/docker |

## Blocking defects (S1)

1. **Third and later accounts cannot enter a fresh instance** — fallback workspace slug uses the
   UUIDv7 timestamp prefix, collides, returns a persistent 500. `RUN-01`
2. **Page `edit` can delete the page** (and teamspace `editor` too). Delete is in the edit
   capability set, contradicting the published matrix. `SEC-01`, `BE-06`, `RUN-02`
3. **Snapshot JSON is in Go field casing** (`{"ID":…,"Props":"…"}`), so every realtime resync,
   reload-after-invalidate and load-more silently fails and can append `id=undefined` blocks.
   `BE-01`, `RUN-03`
4. **Collection ACL gaps**: embedded databases render without the host page ACL; restricted
   hosts do not cap rows; rows survive host trash and stay searchable. `BE-03/05`, `SEC-02`
5. **Owners cannot edit rows of a private collection** — rows do not inherit host ownership.
   `BE-04`
6. **No presence producer** — FR-105 avatar stack cannot work; `UpdatePresence` has no caller.
   `BE-02`
7. **Media on share/public pages 403s** — `/f/{id}` is session-only, so shared pages render
   broken images/files. `BE-22`, `RUN-04`
8. **Backups are unsafe**: prune prefix never matches (`metis-` vs `metis-backup-`), one
   overwritten manifest makes older snapshots unrestorable, nothing is encrypted or shipped
   off-host. `OPS-01/02`, `SEC-12`
9. **Visibility can be widened without `share`** — a page editor can move private content into
   any teamspace; a page `full` grantee can invite outsiders as workspace members.
   `SEC-03/04`
10. **Frontend**: root font 14px shrinks every rem token; focus rings are removed on all
    editable surfaces; no-JS pages present unsaveable editable controls; Quick Find sends a
    teamspace name where the API expects a slug. `FE-01`, `FE-A1`, `FE-02`, `FE-03`

## Cross-cutting themes

**Authorization is handler-by-handler.** The route table declares capabilities but the
middleware only checks that a session exists (`ARCH-01`). Every leak above is a handler that
forgot a check. Fix the pattern (middleware + resolved-resource assertion), not just the sites.

**Wire contracts are untested.** Snapshot, collection-row and share-grant payloads expose Go
struct names; no browser-level test asserts their shape. Add JSON-shaped API tests and one
realtime E2E.

**Rows are second-class records.** Collection rows do not inherit host ownership, restriction,
trash, or teamspace moves. Treat rows as pages in every lifecycle path.

**The editor's optimistic paths outrun the server.** Lease bypass by same-user tabs, `op_id`
not deduped across batches, `block_version:0` accepted, 422 leaving text "synced", structural
undo missing. The protocol needs one conformance test per invariant.

**Operations are aspirational.** Backups, retention, off-host shipping, production SMTP,
package user/dirs, SBOM/signing and restore drills are documented but not implemented or not
enforced by CI.

## Release readiness

| Gate | Status |
|---|---|
| Preflight (fmt/lint/repo-check) | Partial — staticcheck not installed in CI |
| Build (server/desktop/OCI) | Fail — CI builds server only |
| Unit + race + coverage | Fail — 11 packages below 80%, no gate |
| Golden rendering | Pass — 120/120 |
| HTTP integration | Partial — 7 handlers never exercised |
| Permission matrix | Pass with caveat — statements, not branch |
| Protocol/replay | Partial — no recorded fixtures/migration replay |
| E2E smoke | Fail — 2 tests, not in CI, Chromium only |
| Security scans | Fail — none configured |
| Load/soak | Fail — one search benchmark |
| Packaging/SBOM/signing | Fail |
| Backup/restore drill | Fail |
| Accessibility (AA) | Partial — axe local only; focus/contrast defects |
| Migration/N−1 | Fail |
| Docs/versioning | Fail — README claims complete; no tags |

## Suggested sequence

**Now (block multi-user):** onboarding 500, page-delete capability, snapshot JSON, embedded/
row ACLs, private-row editing, share/public media, backups, visibility-change authorization,
frontend S1s.

**Next (correctness):** lease/op-id/version invariants, trash-restore-FTS, pagination,
share-link CSRF, WS revocation/replay, notifications, rate limits, SMTP requirement, search
ACL ordering, editor rollback/undo.

**Then (release engineering):** E2E in CI and split, coverage gate + route negative matrix,
race/scanners, packaging user/dirs, SBOM/signing, Windows build, commit `web/src`, asset check.

**Finally (polish):** S3 batches, missing settings/row-panel affordances, docs/observability.

## Reports

- [backend.md](backend.md) — 77-row P0 matrix, 40 findings
- [frontend.md](frontend.md) — screens, 32 findings, 10 accessibility
- [architecture-security.md](architecture-security.md) — 16 invariants, 26 security + 6 architecture
- [quality-ops.md](quality-ops.md) — tests, CI, packaging, 10 + 10 findings
- [runtime.md](runtime.md) — 17 reproduced runtime defects
