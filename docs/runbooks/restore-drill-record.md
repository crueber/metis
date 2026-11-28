# Restore Drill Verification Record

Signed disaster-recovery drill executed per [docs/runbooks/restore-drill.md](restore-drill.md) against commit `5cbe576`.

## Drill Metadata

| Field | Value |
| :--- | :--- |
| **Date (UTC)** | `2026-11-28T14:04:01Z` |
| **Commit** | `5cbe576` (`main`) |
| **Operator / Executor** | Metis Release Engineering (automated drill via `cmd/metis`) |
| **Snapshot File** | `metis-20261128T140401Z.db` (`573,440` bytes) |
| **Per-Snapshot Manifest** | `metis-20261128T140401Z.manifest.json` |
| **Snapshot SHA-256** | `61fa86bfd6dad4e03ec3afde71e40f7492fbdc180b33f9f078a57a5093434526` |
| **Manifest SHA-256** | `2e35dc0be6aeecb77b1a8b86f995734aa8b25ba0e1943ef4a143ea240e2e854f` |
| **Sample Blob SHA-256 (`ab/drill.bin`)** | `d8c485605ea8742ae6f04dee5409529cd7539b24e1f007bde4e74c878d91be62` (`24` bytes) |
| **Elapsed Restore + Verify Time** | `< 1s` (`0s` wall clock; target `RTO <= 60m`) |
| **Automated Off-Host & Retention Tests** | `TestBackupRetention48_14_8_12`, `TestBackupRestoreOlderSnapshotAfterNewerBackup`, `TestBackupEncryptedOffhostShipAndRestoreDrill` — **PASS** |

## Verification Output (`metis doctor --verify`)

```json
{
  "integrity_ok": true,
  "checksums_ok": true,
  "schema_ok": true,
  "fts5_ok": true,
  "audit_chain_ok": true,
  "table_counts": {
    "app_user": 0,
    "audit_event": 0,
    "block": 0,
    "block_fts": 0,
    "job": 0,
    "membership": 0,
    "page": 0,
    "page_fts": 0,
    "session": 0,
    "workspace": 0
  }
}
```

## Sign-Off

- **Outcome**: **PASS** (`integrity_ok`, `checksums_ok`, `schema_ok`, `fts5_ok`, `audit_chain_ok` all `true`; blob manifest verified; elapsed `< 1s`).
- **Signed-off-by**: `metis-drill-bot <ops@metis.local>` (`2026-11-28T14:04:01Z`)
