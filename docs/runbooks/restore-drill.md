# Restore Drill Runbook

Quarterly disaster-recovery verification procedure for Metis (`RPO <= 15m`, `RTO <= 60m`).

## 1. Capture Snapshot & Manifest

```sh
metis backup --data-dir /srv/metis/data --dest /tmp/metis-drill/backups
# Or with built-in METISENC2 manifest-authenticated XChaCha20-Poly1305 encryption
# (requires dedicated METIS_BACKUP_KEY or METIS_BACKUP_ENCRYPTION_KEY; never falls back to METIS_SECRET_KEY):
METIS_BACKUP_KEY="<key>" metis backup --data-dir /srv/metis/data --dest /tmp/metis-drill/backups --encrypt
ls -la /tmp/metis-drill/backups
```

Verify both the snapshot (`metis-<timestamp>.db`, or `.db.enc` (`METISENC2`) / `.db.age` when encrypted) and its paired per-snapshot manifest (`metis-<timestamp>.manifest.json`, plus the latest `manifest.json` pointer) are present.

## 2. Restore Into Clean Target Directory

```sh
mkdir -m 0700 -p /tmp/metis-drill/restored
# Plaintext snapshot:
metis restore \
  --db /tmp/metis-drill/backups/metis-<timestamp>.db \
  --blobs /srv/metis/data/blobs \
  --target /tmp/metis-drill/restored

# Encrypted (.db.enc) snapshot via key file (or METIS_BACKUP_KEY / METIS_BACKUP_ENCRYPTION_KEY env):
# Verifies encrypted_sha256, METISENC2 key_id, AEAD manifest AAD, plaintext DB SHA-256/size,
# and every manifested blob's SHA-256/size in staging before swapping into target.
metis restore \
  --db /tmp/metis-drill/backups/metis-<timestamp>.db.enc \
  --decrypt --key-file /run/secrets/metis-backup.key \
  --blobs /srv/metis/data/blobs \
  --target /tmp/metis-drill/restored

# Age-encrypted (.db.age) snapshot:
metis restore \
  --db /tmp/metis-drill/backups/metis-<timestamp>.db.age \
  --decrypt --age-identity /run/secrets/metis-age.key \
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
