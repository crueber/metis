# Restore Drill Verification Record

Signed encrypted disaster-recovery drill executed per [docs/runbooks/restore-drill.md](restore-drill.md) against commit `e2b24f0` (with dedicated `METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY`, `metis backup --encrypt` producing `METISENC2` manifest-authenticated archives, and `metis restore --decrypt --key-file` performing staged DB + blob SHA-256 verification).

## Drill Metadata

| Field | Value |
| :--- | :--- |
| **Date (UTC)** | `2026-11-28T19:02:14Z` |
| **Commit** | `e2b24f0` (`main`) |
| **Operator / Executor** | Metis Release Engineering (automated CLI drill via `dist/metis`) |
| **Plaintext Snapshot File** | `metis-20261128T190214Z.db` (`585,728` bytes) |
| **Encrypted Snapshot File** | `metis-20261128T190214Z.db.enc` (`METISENC2`: 8-byte HKDF `kid` + 24-byte nonce + XChaCha20-Poly1305 with canonical manifest JSON bound as AEAD AAD) |
| **Key Isolation** | Dedicated `METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY` (no fallback to `METIS_SECRET_KEY`; fail-fast `kid` check) |
| **Per-Snapshot Manifest** | `metis-20261128T190214Z.manifest.json` (includes `key_id`, `encrypted_sha256`, DB `sha256`/`size_bytes`, and `blobs[]`) |
| **Plaintext Snapshot SHA-256** | `da59116b779baeb5ebf5a50cec9ad8cf73a1dc71e8d18891b96f82249bf772f2` |
| **Encrypted Snapshot SHA-256** | `154d9b442394cf1e0edfe5f5c4255b69c6b4417e49dd25696e99370314d86eba` |
| **Manifest SHA-256** | `0508c203a8048f9a18a2a4b295745d3e72aa2a26fa2fdb6cda3c73fada2c6df7` |
| **Sample Blob SHA-256 (`ab/drill.bin`)** | `28cb30760312fcfa5e17df201d5fb9129f4b6f8bbde43f6964f7b76e28c870bc` (`25` bytes; staged SHA-256 + size verified for every manifested blob before atomic swap) |
| **Elapsed Restore + Decrypt + Verify Time** | `< 1s` (`0s` wall clock; target `RTO <= 60m`) |
| **Automated Backup & CLI Tests** | `TestBackupRetention48_14_8_12`, `TestBackupRestoreOlderSnapshotAfterNewerBackup`, `TestBackupEncryptedOffhostShipAndRestoreDrill`, `TestCLIEncryptedBackupAndRestoreDecryptFlags` — **PASS** |

## Commands Executed

```sh
METIS_BACKUP_ENCRYPTION_KEY="<ephemeral-drill-key>" ./dist/metis backup \
  --data-dir "$TMP/src" --dest "$TMP/backups" --encrypt
./dist/metis restore \
  --db "$TMP/backups/metis-20261128T190214Z.db.enc" \
  --decrypt --key-file "$TMP/backup.key" \
  --blobs "$TMP/src/blobs" --target "$TMP/restored"
./dist/metis doctor --verify \
  --data-dir "$TMP/restored" --db-url "$TMP/restored/metis.db"
```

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

- **Outcome**: **PASS** (`integrity_ok`, `checksums_ok`, `schema_ok`, `fts5_ok`, `audit_chain_ok` all `true`; encrypted snapshot decrypted via `metis restore --decrypt --key-file`, both encrypted and plaintext SHA-256 verified, blob manifest verified; elapsed `< 1s`).
- **Signed-off-by**: `metis-drill-bot <ops@metis.local>` (`2026-11-28T19:02:14Z`)
