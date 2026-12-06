# Operations Runbook

Metis ships as a zero-port Wails v3 desktop application (`cmd/metis-desktop`) and a single-binary self-hosted sharing server (`cmd/metis`, `CGO_ENABLED=0`). For full SLOs, alert thresholds, capacity tables, and quarterly drill procedures, refer to [docs/plan/12-operations.md](plan/12-operations.md).

## Installation Options

1. **Docker Compose (`compose.yaml`)**:
   - Copy `.env.example` to `.env`, set `METIS_BASE_URL`, `METIS_SECRET_KEY` (32+ bytes), and SMTP settings for production, then run `make docker-up` (or `docker compose --profile tls up -d` for automatic TLS via Caddy).
   - Use `docker compose --profile dev-mail up -d` to include local Mailpit SMTP testing.
2. **Linux Packages / systemd (`deploy/nfpm.yaml`, `deploy/systemd/metis.service`)**:
   - `.deb` and `.rpm` packages install `/usr/local/bin/metis`, `/etc/systemd/system/metis.service`, and `/etc/metis/metis.env.example`.
   - Service runs as unprivileged `metis:metis` with `WorkingDirectory=/srv/metis`, `ProtectSystem=strict`, `NoNewPrivileges=true`, `LimitNOFILE=65535`, and `MemoryMax=4G`.
3. **Reverse Proxy (`deploy/proxy/Caddyfile`, `deploy/proxy/nginx.conf`)**:
   - Terminates TLS 1.2+, enforces HSTS, caps bodies at 26 MiB, disables buffering on `/api/v1/ws`, and blocks external access to `/metrics`, `/debug`, and `data/`.

## Configuration

- Precedence: CLI flags > environment variables > `metis.env` > built-in defaults. Unknown keys in `metis.env` fail startup.
- Production server mode (`METIS_MODE=server`, `METIS_DEV=0`) requires `METIS_BASE_URL`, `METIS_DATA_DIR`, `METIS_DB_URL`, `METIS_SECRET_KEY` (>=32 bytes), and `METIS_SMTP_ADDR`/`METIS_SMTP_FROM` when `METIS_MAILER=smtp`.
- Run `metis doctor` to print redacted effective configuration and verify system health.

## Backup, Restore & Migrations

- **Backups**: Every 15 minutes in server mode (or every 1 hour in standalone desktop mode, skipping duplicate snapshots when `ContentFingerprint` confirms user/content/ACL tables are unchanged), Metis creates an atomic `VACUUM INTO` snapshot (`metis-<timestamp>.db`) in `data/backups/`, immediately runs `PRAGMA quick_check;` before touching prior backups, computes SHA-256 checksums, writes a per-snapshot blob manifest (`metis-<timestamp>.manifest.json` plus latest `manifest.json`, excluding derived `blobs/variants/` caches), compacts older local `.db` snapshots into shift-immune gzip-compressed `METISRD2` reverse differentials (`<base>.rdelta.gz`), and prunes tiered retention (`DefaultRetentionPolicy`: `48` quarter-hour, `14` daily, `8` weekly, `12` monthly on servers; `DesktopRetentionPolicy`: `1` newest full + `7` daily reverse deltas on desktop, re-parenting deltas automatically when intermediate snapshots are pruned) alongside `prunePreMigrateBackups` (at most 1 newest `pre-migrate-*.db`, expired after 7 days once a newer verified snapshot exists). When `METIS_BACKUP_TARGET` is configured (local directory, `file://` path, or `http://`/`https://` PUT endpoint), snapshots are gzip-compressed and encrypted via the `age` CLI (`METIS_BACKUP_AGE_RECIPIENT`) or built-in `METISENC2` XChaCha20-Poly1305 AEAD (`METIS_BACKUP_KEY` or `METIS_BACKUP_ENCRYPTION_KEY`, with 8-byte HKDF `kid` and canonical manifest JSON bound in AEAD AAD — **never** falling back to `METIS_SECRET_KEY`), shipped with their manifests, and removed from the local backup directory. Manual encrypted snapshots can also be created with `metis backup --dest <dir> --encrypt`. Daily maintenance also runs `Store.CompactSQLite` (`incremental_vacuum(500)`, `wal_checkpoint(TRUNCATE)`, `PRAGMA optimize`, FTS5 `'merge'`) and prunes stale OAuth codes/tokens, expired slug aliases, orphaned SQL leases, and >24h empty `insert`-only page revisions. See [Restore Drill Record](runbooks/restore-drill-record.md) for the latest signed verification evidence.
- **Restore**: Run `metis restore --db <snapshot> --blobs <dir> --target <dir>` (accepting full `.db`, compacted `.rdelta.gz` or original `.db` names backed by `.rdelta.gz`, `.db.enc` with `--decrypt --key-file <file>` or `METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY`, or `.db.age` with `--decrypt --age-identity <identity-file>`). `metis restore` reconstructs any reverse-delta chain with SHA-256 pre-verification, verifies `encrypted_sha256`, `METISENC2` `kid` + manifest AAD, plaintext DB SHA-256/size, and every blob's SHA-256/size in staging (rejecting missing, corrupt, or unmanifested blobs) before atomically swapping into `--target`, then runs `metis doctor --verify` (target `RTO <= 60m`). See [Restore Drill Runbook](runbooks/restore-drill.md) for the step-by-step verification checklist.
- **Migrations**: Forward-only numbered SQL files embedded in the binary with SHA-256 checksum verification and automatic pre-migration `VACUUM INTO` backups.

## Upgrade & Rollback

- **Local Binary / Desktop Self-Update (`metis update`)**: For local standalone installs, CLI `metis update --check` / `metis update` queries `crueber/metis` GitHub Releases over HTTPS strictly on operator invocation. Standalone `cmd/metis-desktop` also runs an opt-outable once-daily release-metadata check (toggle in **Settings → Account** or set `METIS_DISABLE_AUTO_UPDATE_CHECK=1`; never auto-downloads or auto-installs) with a snoozable update toast and detached `PostShutdown` relaunch (`/_desktop/updates/restart`). Both verify the Ed25519 `metis-release-v2` signature (`SHA256SUMS.sig` against the embedded `DefaultReleasePubKey` or `METIS_UPDATE_PUBKEY` / `--pubkey`) plus artifact SHA-256 before atomically swapping the binary. Both server archives and all platform desktop bundles (`metis-desktop-<tag>-<os>-<arch>.tar.gz`) are covered by `dist/SHA256SUMS` and `dist/SHA256SUMS.sig`. In hosted `ModeServer`, update checks are never scheduled and `/api/v1/updates/*` stays disabled (`403 updates_disabled`).
- **Server Upgrade**: Verify a fresh backup (<20m), drain the reverse proxy (10s), run `metis migrate`, start the new binary, check `/readyz`, and run smoke checks.
- **Rollback**: Stop the new binary and start `N-1` against the same `data/` directory (additive schema changes are `N-1` compatible). For destructive migrations, restore the pre-migration snapshot.

## Monitoring

- **Health**: `/healthz` (liveness) and `/readyz` (DB + migrations + FTS5 readiness).
- **Metrics**: Prometheus text exposition at `http://127.0.0.1:9090/metrics` (`metis_http_requests_total{method,route,status}`, `metis_http_request_duration_seconds{method,route}`, `metis_sqlite_busy_total`, `metis_backup_last_success_timestamp_seconds`, `metis_wal_size_bytes`, etc.). Unmatched routes collapse to `route="not_found"` to bound label cardinality.
- **Logs**: Structured `slog` JSON to stdout with `request_id`, `trace_id`, IP truncation, and secret/URL token redaction.
- **Proxy Trust**: Set `METIS_TRUST_PROXY=1` and configure `METIS_TRUST_PROXY_CIDRS` when behind Caddy/nginx so forwarded client IPs and trace/request IDs are accepted only from trusted proxy peers.
