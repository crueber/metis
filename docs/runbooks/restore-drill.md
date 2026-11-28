# Restore Drill Runbook

Quarterly disaster-recovery verification procedure for Metis (`RPO <= 15m`, `RTO <= 60m`).

## 1. Capture Snapshot & Manifest

```sh
metis backup --data-dir /srv/metis/data --dest /tmp/metis-drill/backups
ls -la /tmp/metis-drill/backups
```

Verify both the snapshot (`metis-<timestamp>.db`) and its paired per-snapshot manifest (`metis-<timestamp>.manifest.json`, plus the latest `manifest.json` pointer) are present. If encryption was enabled (`METIS_BACKUP_AGE_RECIPIENT` producing `.db.age` or `METIS_BACKUP_ENCRYPTION_KEY` producing `.db.enc`), decrypt the archive to a private (`0700`) staging directory before step 2 (or pass the encrypted snapshot directly to `store.DecryptBackupFile` / `age -d`).

## 2. Restore Into Clean Target Directory

```sh
mkdir -m 0700 -p /tmp/metis-drill/restored
metis restore \
  --db /tmp/metis-drill/backups/metis-<timestamp>.db \
  --blobs /srv/metis/data/blobs \
  --target /tmp/metis-drill/restored
```

## 3. Integrity & Readiness Verification

```sh
metis doctor --verify --data-dir /tmp/metis-drill/restored --db-url /tmp/metis-drill/restored/metis.db
```

Confirm all four checks report OK:
- SQLite `PRAGMA integrity_check`
- Migration SHA-256 checksums
- FTS5 index consistency (`page_fts` and `block_fts`)
- Append-only `audit_event` SHA-256 hash chain

## 4. Record Drill Evidence

Record the drill date, snapshot filename, SHA-256 checksum, elapsed restore duration (must be `<= 60m`), and row-count comparison against production in your operational change log, then clean up `/tmp/metis-drill`.
