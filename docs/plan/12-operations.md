# 12 — Operations

How Metis v1 is deployed, configured, backed up, observed, and recovered. Scope: the single-binary topology that ships at GA. The scale-out path is documented but not built until a trigger in §3 fires. Owner: Platform; on-call rotation covers the `metis` service and its backup job.

## 1. Service summary

| Item | Value |
|---|---|
| Service | `metis` (`cmd/metis`, `CGO_ENABLED=0`) — self-hosted multi-user sharing server & CLI; and `metis-desktop` (`cmd/metis-desktop`, Wails v3) — zero-port in-process standalone desktop app built from the **exact same `internal/*` + `web/*` codebase** (ADR-025) |
| Tenancy | One workspace per host is canonical; multi-workspace supported but not optimized |
| System of record | SQLite WAL at `data/metis.db`; blobs at `data/blobs` |
| Availability objective | 99.5% monthly for v1 single-node (10 §7); 99.9% after HA |
| RPO / RTO | **15 min / 60 min** (RTO 30 min is a goal, not the commitment) |
| Critical journeys | Sign-in, page read, page edit + save, search, comment, share/invite, inbox |
| Change freeze | Fridays 15:00 UTC through Monday 08:00 UTC; security fixes exempt |
| Escalation | On-call → platform lead → eng manager (§9.9) |

## 2. Deployment topology (v1)

```mermaid
flowchart LR
  U["Browser"] -->|"HTTPS 443"| P["TLS proxy<br/>Caddy or nginx"]
  P -->|"HTTP 127.0.0.1:8080"| A["metis serve"]
  A --> DB[("data/metis.db<br/>WAL")]
  A --> BL[("data/blobs<br/>sha256 paths")]
  A --> J["in-process jobs<br/>backup, purge, gc"]
  J --> ST["data/backups<br/>staging only"]
  ST -->|"age + restic/S3"| OFF[("Off-host object store<br/>versioned, object-lock")]
  M["Prometheus"] -->|"scrape 127.0.0.1:9090"| A
  L["Log shipper"] -->|"stdout JSON"| A
  S["SMTP relay"] <-->|"invites, verify, reset"| A
```

| Component | Responsibility | Bound to | Notes |
|---|---|---|---|
| TLS proxy | TLS 1.2+, HSTS, redirect, body cap 26 MiB, WS upgrade, request ID | `:443`, `:80` | Only public listener; no app port exposure |
| `metis serve` | HTTP, SSR, JSON, WS, jobs, blob I/O | `127.0.0.1:8080` | Owns the SQLite writer lock via `data/metis.lock` |
| Admin listener | `/metrics`, `/debug/pprof` | `127.0.0.1:9090` | Never routed by the proxy; firewall denies external |
| SQLite | System of record | `data/metis.db` | WAL, `synchronous=FULL`, one writer, reader pool |
| Blob dir | Content-addressed files | `data/blobs/aa/bb/<sha256>` | 25 MiB/file, 10 GiB/workspace default |
| Backup job | Snapshot + manifest + ship | `data/backups` → off-host | 15-minute cadence; off-host within 5 min |
| SMTP relay | Verification, reset, invite only | Outbound 587 | No content notifications in v1 |
| Upload scanner | Not in v1 | — | MIME sniff, allowlist, image re-encode are the controls (ADR-017); ClamAV is a post-v1 trigger |

**Filesystem layout.** One `data/` root, mode `0700`, owned by the service user; `ReadWritePaths=data` only. `metis.lock` prevents a second `serve` on the same directory. `tmp/` and `backups/` are on the same volume so `VACUUM INTO` is atomic; the off-host copy is the disaster-recovery artifact.

**Proxy contract.** Terminate TLS; set HSTS `max-age=63072000; includeSubDomains; preload`; cap request bodies at 26 MiB (25 MiB upload + multipart overhead); disable buffering for `/api/v1/ws`; timeouts 30s read/write, 120s idle; pass `X-Forwarded-For`/`Proto` only from the proxy; block `/metrics`, `/debug`, and `data/`; add `X-Request-Id` if absent. The app trusts forwarded headers only with `METIS_TRUST_PROXY=1`.

**Per-node limits.** Rate limits are in-process token buckets (07 §6.2, 08 §5.3): login 10/min/IP, reads 300/min/session, mutations 120/min/session, op batches 120/min/page/user, search 60/min/session, uploads 20/min/session, WS connects 10/min/user (5 concurrent). They reset on restart and are per instance; no shared counter exists in v1.

**Supervision.** systemd unit (`deploy/systemd/metis.service`): `User=metis`, `WorkingDirectory=/srv/metis`, `ExecStart=/usr/local/bin/metis serve --mode=server`, `Restart=on-failure`, `RestartSec=2`, `LimitNOFILE=65535`, `MemoryMax=4G` (raise only with a correspondingly larger host tier, §10), `NoNewPrivileges=true`, `ProtectSystem=strict`, `ProtectHome=true`. Startup order is config → lock → DB → migrate (unless `--no-migrate`) → FTS5 check → hub → jobs → listeners → ready. Readiness fails until migrations and FTS are verified.

### 2.1 Standalone Wails desktop mode, Docker Compose, and server packages

- **Standalone desktop mode (`cmd/metis-desktop`, Wails v3.1.0, `make dev-desktop`).** Zero listening TCP ports and zero external services: Wails `AssetOptions.Handler` invokes `internal/server.Handler` directly in-process over `wails://`, and `internal/realtime.Hub` bridges frames over Wails' native in-process event bus (`app.Event.Emit`). On first launch it initializes SQLite WAL + blobs in the OS app data directory (`~/Library/Application Support/Metis`, `$XDG_DATA_HOME/metis`, `%AppData%\Metis`, or `METIS_DATA_DIR`), auto-bootstraps a local Owner + workspace, injects the local Owner principal in-process, and requires no SMTP relay or network socket. The resulting `data/` directory is byte-compatible with `cmd/metis serve` if later moved to a sharing server.
- **Docker Compose (`Dockerfile` + `compose.yaml`).** Ships in the repository root and in every server release bundle so anyone can deploy a sharing server anywhere:
  - `metis` service: `cmd/metis serve` (`METIS_MODE=server`), persistent `/data` volume, healthcheck on `/readyz`, configured via `.env` (from `.env.example`).
  - `caddy` profile (`--profile tls`): uses `deploy/proxy/Caddyfile` for automatic TLS, HSTS, WebSocket upgrade, 26 MiB body cap, and external blocking of `/metrics`/`/debug`.
  - `mailpit` profile (`--profile dev-mail`): local SMTP capture + web inbox for end-to-end verification/reset/invite testing without an external SMTP relay.
- **Distribution packages (`make release`, ADR-026).** Built from git tags on both Forgejo (development forge via `tea`, OCI image `git.packden.us/crueber/metis`) and GitHub (public release mirror via `gh`, OCI image `ghcr.io/crueber/metis`):
  - Standalone Wails v3 desktop bundles (`metis-desktop-<ver>-<os>-<arch>`).
  - Multi-arch sharing-server bundles (`metis-server-<ver>-<os>-<arch>.tar.gz`) containing `metis`, `compose.yaml`, `.env.example`, systemd unit, Caddy/nginx configs, `LICENSE`, `NOTICE`, and `README.md`.
  - Linux server packages (`.deb`, `.rpm` via `deploy/nfpm.yaml`) installing `/usr/local/bin/metis`, systemd service, and `/etc/metis/metis.env.example`.
  - Verified `dist/SHA256SUMS` published with every release.

## 3. Scale-out path

v1 is single-node. The stages below are the documented exit path; Postgres is a v2 destination, not a v1 deliverable (ADR-002).

| Stage | Topology | Trigger |
|---|---|---|
| S0 | One binary, SQLite, local blobs (v1) | Default |
| S1 | Postgres, same binary, one app instance | DB >20 GB, backup >90s, op commit p95 >40 ms for 10 min, `SQLITE_BUSY` >0.1% of writes, FTS p95 >33 ms on the 100k corpus after optimize, or sustained >50 concurrent editors / <20% headroom on the 250-editor test |
| S2 | S3-compatible object store for blobs | Blob volume >500 GB, or backup pairing exceeds the 15-min window |
| S3 | 2–3 app replicas behind the proxy, workspaces pinned by consistent hash | Sustained >250 concurrent editors |
| S4 | Multi-region | Not planned; would require cross-region replication and residency work |

**Pinning rule.** The hub, leases, and presence are in-process. At S3, route each workspace to exactly one replica (hash of `workspace_id`), so one workspace never has two writers. A replica failure re-pins the workspace; leases expire by TTL and clients re-acquire. Invalidation crosses replicas through Postgres `LISTEN/NOTIFY` on a `metis_inv` channel; no Redis.

**Cutover procedure (planned 30–60-minute freeze).** (1) Announce freeze; stop writes via maintenance flag. (2) Final `VACUUM INTO` + blob manifest. (3) Copy rows in FK order with `pgloader`-equivalent SQL; verify per-table counts and checksums. (4) Switch `METIS_DB_URL` and `METIS_BLOB_URL`; run `metis doctor --verify`. (5) Smoke: login, read, edit, search, comment, share. (6) Re-open writes. (7) Keep SQLite read-only for 7 days as rollback. Rollback is the reverse switch plus replay of the Postgres write-ahead export.

## 4. Environments

| Environment | Purpose | Data | TLS | Email | Scanner | Backup | Access |
|---|---|---|---|---|---|---|---|
| Local | Development, islands, migrations | `testdata/seed.sql`, deterministic | None (`localhost`) | Console mailer (log) | None | Off | Developer |
| Staging | Release rehearsal, load, drills | Production-shaped synthetic snapshot, refreshed monthly | Real cert, staging host | Sandbox relay | None | On, separate bucket | Eng + QA |
| Production | Customers | Real | Real cert, HSTS | Production relay | None | On, off-host, object-lock | Ops + on-call |

Staging runs the exact artifact and migration set as production, at 10% data scale, with `METIS_DEV=0`. Feature flags default off in both staging and production; enabling a flag is a deploy-time change recorded in the release log. No production PII enters staging, CI, fixtures, traces, or screenshots.

## 5. Configuration and secrets

**Precedence:** flag > environment > `metis.env` file > default. Unknown keys fail startup. `metis doctor` prints the effective config with secrets redacted and exits non-zero on invalid combinations.

| Variable | Default | Required in prod | Notes |
|---|---|---|---|
| `METIS_MODE` | `server` | No | `standalone` (Wails v3 in-process desktop, zero TCP port, zero SMTP) or `server` (multi-user sharing server) |
| `METIS_BASE_URL` | — | Yes (server) | Canonical origin; drives cookies, CSRF origin, links, WS origin (unused in zero-port standalone desktop) |
| `METIS_DATA_DIR` | `./data` | Yes | Must be writable, `0700`, single filesystem |
| `METIS_DB_URL` | `sqlite:data/metis.db` | Yes | Postgres DSN at S1 |
| `METIS_ADDR` | `127.0.0.1:8080` | No | Never bind public |
| `METIS_ADMIN_ADDR` | `127.0.0.1:9090` | No | Metrics/pprof only |
| `METIS_TRUST_PROXY` | `0` | Yes (`1` behind proxy) | Enables forwarded-header trust |
| `METIS_LOG_LEVEL` | `info` | No | `debug` never in prod except incident |
| `METIS_MAX_UPLOAD_BYTES` | `26214400` | No | 25 MiB |
| `METIS_WORKSPACE_QUOTA_BYTES` | `10737418240` | No | 10 GiB blobs |
| `METIS_SESSION_IDLE` | `168h` | No | 7 days |
| `METIS_SESSION_ABSOLUTE` | `720h` | No | 30 days |
| `METIS_SECRET_KEY` | — | Yes | 32 bytes; HMAC tickets/CSRF |
| `METIS_SMTP_ADDR` | — | Yes | Relay host:port; verify/reset/invite only |
| `METIS_SMTP_FROM` | — | Yes | Envelope/From address |
| `METIS_SMTP_USERNAME` / `_PASSWORD` | — | No | Relay auth when required |
| `METIS_MAILER` | `smtp` | No | `console` in dev/tests writes messages to the log |
| `METIS_CLAMAV_ADDR` | — | No | Reserved; no scanner in v1 (ADR-017) |
| `METIS_BACKUP_TARGET` | — | Yes | Local dir, `file://`, or `http(s)://` PUT sink |
| `METIS_BACKUP_KEY` | — | Yes (when encrypting) | Separate XChaCha20-Poly1305 key (`METIS_BACKUP_ENCRYPTION_KEY` alias; never falls back to `METIS_SECRET_KEY`) |
| `METIS_BACKUP_AGE_RECIPIENT` | — | No | Optional `age` public recipient (`age1...`) for `.db.age` off-host snapshots |
| `METIS_DEV` | `0` | Yes (`0`) | Enables console mailer default and relaxed CSP only locally |

| Secret | Purpose | Storage | Rotation | Blast radius |
|---|---|---|---|---|
| `METIS_SECRET_KEY` | WS tickets, CSRF binding, sealed `remote_connection` tokens | Env or `0600` file; never flags/logs | Manual rotation (90 days recommended) | Open tickets/CSRF invalid; remote connections require re-auth |
| `METIS_BACKUP_KEY` / `age` identity | Encrypt/decrypt off-host snapshots (`METISENC2` with 8-byte `kid`, or `.age`) | Off-host KMS/HSM; not beside ciphertext | Manual rotation; retain prior key offline until old snapshots expire | Backups unreadable without matching key |
| TLS private key | Proxy certificate | Proxy host, ACME-managed | Auto at 30 days remaining | HTTPS outage |
| SMTP credentials | Invite/system relay auth | Secret manager | 90 days | Mail delivery stops; no data loss |
| `METIS_DB_KEY` | SQLCipher (reserved) | Secret manager | Offline re-encrypt only | Database unreadable if lost |

Backups use a separate key (`METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY` or `METIS_BACKUP_AGE_RECIPIENT`) from `METIS_SECRET_KEY` (no silent fallback to `METIS_SECRET_KEY`). Losing `METIS_SECRET_KEY` invalidates in-flight WS tickets/CSRF and sealed remote tokens; losing the backup key loses the backups. Neither is stored beside the ciphertext.

## 6. Migrations and rollback

Migrations are numbered, forward-only, paired per dialect (`NNNN_name.sqlite.sql`, `NNNN_name.pg.sql`), embedded in the binary, and recorded with a checksum. Startup refuses to serve on a checksum mismatch. There are no down migrations.

| Step | Action | Failure behavior |
|---|---|---|
| 1 | Verify free space ≥3× DB size and a backup <20 min old | Abort with `doctor` hint |
| 2 | Take a pre-migration `VACUUM INTO` and fsync | Abort |
| 3 | Acquire the SQLite file lock / Postgres advisory lock | Abort; another process owns it |
| 4 | Apply each pending file in its own transaction | Roll back that file; version unchanged; refuse to serve |
| 5 | Insert checksum row in the same transaction | Roll back |
| 6 | `PRAGMA optimize` / `ANALYZE`, verify FTS5 | Refuse readiness |
| 7 | Boot smoke: `/readyz`, one page, one search | Roll back binary |

**Compatibility rule.** Every schema change must be readable by N−1 for one release (expand/contract: add nullable, dual-write, backfill in 1k batches, switch reads, drop later). A destructive change requires a major version and a restore-based rollback. SQLite DDL is transactional; Postgres `CREATE INDEX CONCURRENTLY` is a separate non-transactional migration.

| Change type | Rollback path |
|---|---|
| Code-only | Redeploy N−1; schema untouched |
| Additive migration | Redeploy N−1; it ignores new columns/tables |
| Backfill | Stop, restore pre-migration snapshot, redeploy N−1 |
| Destructive migration | Restore snapshot; N−1 only; data loss bounded by RPO |
| Failed migration | Automatic transaction rollback; restore if the file partially applied outside a tx |

## 7. Backup and restore

**Schedule.** Every 15 minutes the `backup` job runs `VACUUM INTO 'backups/metis-<utc>.db'`, fsyncs, records size and SHA-256, writes a blob manifest (`sha256`, size), and prunes. A shipper copies new objects off-host within 5 minutes. Blobs are immutable and content-addressed, so only new hashes move.

Retention is **48 quarter-hour (12 h) + 14 daily + 8 weekly + 12 monthly** restore points; the quarterly drill restores the newest off-host snapshot plus its manifest and is the signed RPO/RTO evidence.

| Tier | Retention | Count | Purpose |
|---|---|---|---|
| Quarter-hour | 12 hours | 48 | RPO ≤15 min |
| Daily | 14 days | 14 | Operator error, bad deploy |
| Weekly | 56 days | 8 | Slow corruption, legal |
| Monthly | 12 months | 12 | Disaster, audit |

Off-host storage is versioned with object-lock for 30 days. Encrypted snapshots use either the `age` CLI (`METIS_BACKUP_AGE_RECIPIENT`) or built-in `METISENC2` XChaCha20-Poly1305 AEAD (`METIS_BACKUP_KEY` / `METIS_BACKUP_ENCRYPTION_KEY`, never `METIS_SECRET_KEY`), prefixing `"METISENC2"` + 8-byte HKDF `kid` + 24-byte nonce and binding the canonical per-snapshot manifest JSON (`db_file`, `timestamp`, `sha256`, `size_bytes`, sorted `blobs[]`) in AEAD AAD. The encryption key is held outside the app host; backups on the same disk are **not** disaster recovery and do not satisfy the GA gate.

**RPO/RTO.** RPO ≤15 min (last quarter-hour snapshot); RTO ≤60 min from decision to serving, including download, decrypt, staged SHA-256 verification, restore, `doctor --verify`, and DNS/proxy switch. The 30-minute restore in 05 §5.2 is a goal, not the commitment.

**Drill procedure (quarterly, signed).**
1. Pick the newest off-host snapshot and its manifest; record timestamps.
2. Provision a scratch host with the same binary and no production access.
3. Download and run `metis restore --db <snapshot> --decrypt (--key-file <file> | --age-identity <file>) --blobs <dir> --target <dir>`. `metis restore` checks `encrypted_sha256`, verifies the `METISENC2` `kid` and manifest AEAD AAD, checks plaintext DB SHA-256/size, and stages and verifies the SHA-256 + byte size of every manifested blob (failing closed on missing, tampered, or unmanifested blobs) before atomically swapping into `--target`.
4. Run `metis doctor --verify` (schema checksum, integrity, FTS5, audit hash chain).
5. Compare page, block, comment, membership, and audit counts against the audit digest.
6. Open 5 random pages; run 3 searches; download 1 file and verify SHA-256.
7. Log in as a test member; confirm ACL denies a private page.
8. Record wall-clock timings for each step and total RTO.
9. File the drill record; open a ticket for every mismatch.
10. Destroy the scratch host and its copy of the key material.

**Acceptance:** snapshot age ≤15 min, total restore ≤60 min, zero count mismatch, FTS query returns, one blob checksum matches, permission spot-check denies correctly. A failed drill blocks the next release.

## 8. Observability

**Metrics** (Prometheus text on `127.0.0.1:9090`):

| Metric | Type | Labels | Use |
|---|---|---|---|
| `metis_http_requests_total` | counter | route, method, status | RED, error rate |
| `metis_http_request_duration_seconds` | histogram | route, method | TTFB |
| `metis_sqlite_busy_total` | counter | — | Writer contention |
| `metis_edit_batches_total` | counter | result | Save health |
| `metis_edit_ops_total` | counter | kind, result | Per-op health |
| `metis_lease_active` / `metis_lease_acquire_total` | gauge/counter | result | Contention |
| `metis_ws_connections` / `metis_ws_frames_dropped_total` | gauge/counter | state/reason | Hub health |
| `metis_fts_query_duration_seconds` | histogram | — | Search budget |
| `metis_job_failures_total` | counter | kind | Background work |
| `metis_backup_last_success_timestamp_seconds` | gauge | — | Durability |
| `metis_wal_size_bytes` | gauge | — | Checkpoint health |
| `metis_build_info` | gauge | version, commit | Deploy markers |

**Logs.** `slog` JSON to stdout: `ts`, `level`, `msg`, `request_id`, `trace_id`, `workspace_id`, `actor_id`, `route`, `status`, `duration_ms`, `error_code`. Never log page/comment text, email bodies, cookies, tokens, CSRF values, or full IPs (truncate to /24). Health checks at debug. Retain 30 days; ship to the central store with 7-day hot search. Audit events are separate (see **Audit log** below).

**Traces.** Structured span events (`trace_id`, `span_id`, `parent_span_id`, `name`, `duration_ms`) for HTTP → authz → ops → SQLite → render, and WS handshake → lease → fanout. Correlate by `trace_id`; error responses return it. OTel export is deferred; sampling would be 10% / 100% errors when enabled, with no PII attributes.

**Dashboards.** (1) Service overview: RED, SLO burn, deploy markers. (2) Editor: batches, conflicts, lease contention, ack latency. (3) Security: login failures, lockouts, authz denies, share-link access, scans. (4) Database: query latency, WAL, checkpoint, backup age, restore drill. (5) Hub: connections, fanout, drops, reconnects.

**Alerts.**

| Alert | Threshold | Sev | First action |
|---|---|---|---|
| Availability burn | 10% budget in 1h | P1 | §9.2 rollback |
| 5xx rate | >1% for 5 min | P1 | Check deploy/DB/disk |
| Save failure | >0.5% for 5 min | P1 | Check lease/DB metrics; §9.8 if data risk |
| Authz bypass signal | Any `admin_override` outside change window, or deny anomaly | P1 | §9.8 security incident |
| Audit write failure | Any for 1 min | P1 | Stop writes, fail closed |
| Backup age | >20 min | P1 | §9.3 restore runbook |
| TTFB p95 | >250 ms for 10 min | P2 | DB/CPU/GC |
| Login failures | >20/min for 5 min | P2 | Rate-limit/block source |
| WAL size | >1 GiB for 10 min | P2 | Checkpoint/readers |
| Disk usage | >80% | P2 | §9.5 disk runbook |
| Certificate expiry | <14 days | P2 | §9.7 renew |
| Lease acquire failure | >1% for 15 min | P2 | Hub latency |

**Audit log.** `audit_event` is append-only (triggers reject `UPDATE`/`DELETE`), hash-chained (`prev_hash`, `hash`), and includes actor, action, target, outcome, IP /24, user agent, request ID, and metadata. A daily digest is written to a separate off-host sink; a broken chain stops writes and pages. Retain 400 days; pseudonymize actor identifiers at 90 days while preserving the chain. Access is read-only SQL by the security owner; there is no audit UI in v1.

## 9. Runbooks

### 9.1 Deploy
1. Confirm the release commit passed CI stages 1–11 and the artifact signature verifies.
2. Confirm a backup <20 min old and N−1 boots against the migrated schema in staging.
3. Drain the proxy (stop new requests, 10s), run `metis migrate`, start the new binary.
4. Check `/readyz`, then smoke: login, read, edit, search, comment, share, `/w/{ws}/settings/members`.
5. Shift 10% traffic for 30 min; watch 5xx, save failure, TTFB, authz denies.
6. Shift 100%; record the version marker and release note. **Rollback:** §9.2.

### 9.2 Rollback
1. Trigger: 5xx >2% for 5 min, save failure >1%, TTFB p95 >500 ms for 10 min, confirmed authz bypass, or a P1 a11y regression.
2. Stop the rollout; keep the current DB (no schema downgrade).
3. Start N−1 on the same data dir; verify `/readyz` and one page read.
4. Disable new-feature flags; shift traffic back; preserve idempotency records.
5. If corruption is confirmed, stop and restore (§9.3); record the RPO decision in the incident log.

### 9.3 Restore
1. Declare the incident and freeze writes; record the chosen snapshot timestamp.
2. Provision a clean `data/` dir on a host with the matching binary version.
3. Download the snapshot (`.db`, `.db.enc`, or `.db.age`), its per-snapshot `.manifest.json`, and blobs.
4. Run `metis restore --db <file> --blobs <dir> --target <dir> [--decrypt --key-file <file> | --age-identity <file>]` (which verifies `encrypted_sha256`, `METISENC2` `kid`/AAD, DB SHA-256/size, and every blob's SHA-256/size in staging before swapping, then runs `doctor --verify`); run `metis doctor --verify` on the target dir.
5. Compare counts to the audit digest; run 3 searches and open 5 pages.
6. Switch the proxy to the restored host; re-enable writes; keep the old host read-only for 24h.
7. Record actual RPO/RTO and notify customers if the loss window exceeds 15 min.

### 9.4 Rotate secrets
1. **App secret (`METIS_SECRET_KEY`)**: Rotation is manual (there is no multi-`kid` overlap window). Generate a new >=32-byte key (`openssl rand -hex 32`), update the secret store, and restart `metis serve` (active WS/CSRF tickets invalidate and re-issue on page reload; sealed `remote_connection` tokens require re-authenticating remotes).
2. **Backup key (`METIS_BACKUP_KEY` / `METIS_BACKUP_AGE_RECIPIENT`)**: Rotation is manual. Generate a new key/recipient, update the server secret store, and trigger an immediate verified `metis backup --encrypt`. Retain the previous decryption key or `age` identity offline (labelled by `key_id` from `.manifest.json`) until all retained snapshots encrypted under it age out (or manually decrypt and re-encrypt retained snapshots offline before retiring the old key).
3. Record every key rotation in the audit log and secret inventory.

### 9.5 Disk full
1. Alert fires at 80%; identify growth: blobs, WAL, backups, logs.
2. Pause uploads with 507 and stop non-essential jobs (`export_page`, `reindex_search`); reads continue.
3. Run `gc_blobs` to reclaim unreferenced objects; move `data/backups` staging off-host and prune local copies.
4. Checkpoint the WAL (`PRAGMA wal_checkpoint(TRUNCATE)`) if WAL is the cause.
5. Expand the volume if the growth is legitimate; re-enable jobs and uploads.
6. Verify `doctor` reports free space and a fresh backup.

### 9.6 DB corruption
1. Stop `serve` immediately; do not run `VACUUM` or writes on the corrupt file.
2. Run `PRAGMA integrity_check` and `doctor --verify`; preserve the file and WAL for forensics.
3. Restore the newest verified snapshot (§9.3); accept RPO ≤15 min.
4. If the corruption is logical (bad rows, not pages), attempt a surgical export from the last good snapshot.
5. Root-cause: disk, memory, killed process during checkpoint, or a bug; file an incident with the binary version and timeline.

### 9.7 Certificate expiry
1. Alert at 14 days; confirm the proxy's ACME renewal or upload path.
2. Renew; reload the proxy without dropping connections.
3. Verify chain, HSTS, and an external TLS probe; update the expiry dashboard.
4. If renewal fails, install a short-lived certificate and open a provider ticket; never disable TLS.

### 9.8 Incident response
1. Declare severity (P1 = data loss/security/outage; P2 = degraded; P3 = cosmetic) and open an incident channel.
2. Assign incident commander, scribe, and comms; freeze deploys.
3. Contain: revoke sessions/tokens, disable a flag, block a source, or roll back.
4. Preserve evidence: logs, audit chain, DB snapshot, proxy logs; do not destroy the corrupt host.
5. Notify: customers within 24h for confirmed data exposure; regulator per jurisdiction.
6. Recover, verify, and write a blameless postmortem within 5 business days with owners and dates.

### 9.9 On-call escalation
1. Pager fires → primary acknowledges within 5 min.
2. No ack in 10 min → secondary; 20 min → platform lead; 30 min → eng manager.
3. Security incident → security lead immediately, in parallel with the incident commander.
4. Data loss or corruption → CTO/owner notified before any restore that accepts >15 min RPO.
5. Handoff at 09:00 and 21:00 UTC with open incidents, recent deploys, and backup status.

## 10. Capacity model

Assumptions per member: 40 pages, 100 blocks/page, 200 MiB blobs. The reference workspace is ≤250 members with 50 concurrent editors at launch and 250 in the headroom test, 1 request/editor/s, 1 WebSocket per editor plus inbox. Block row ≈700 B including JSON and indexes; FTS and revisions roughly double the DB.

| Tier | Members | Peak editors | HTTP rps | WS | DB | Blobs | Topology | CPU / RAM |
|---|---:|---:|---:|---:|---:|---:|---|---|
| Reference (v1 certified) | ≤250 | 50 | 50 | 60 | ~1.2 GB (1M blocks) | 10 GiB | S0 SQLite | 2 vCPU / 4 GB |
| Load headroom (gate) | ≤250 | 250 | 1,000 | 300 | ~1.2 GB | 10 GiB | S0, 5-min burst | 2 vCPU / 4 GB |
| Beyond v1 | >250 | >250 | >1,000 | >300 | >20 GB | >500 GB | S1/S3: Postgres + object store | scale out |

**What breaks first.** At launch (50 editors / 50 rps) nothing: the 15-minute backup completes inside its interval and the writer is well below saturation. At headroom (250 editors / 1,000 rps) the first limit is SQLite write serialization, then backup pairing; both are S1 triggers. Beyond 250 sustained editors, single-node SQLite and local disk are the ceiling; Postgres, object storage, and workspace pinning are the exit. Load tests run the headroom row; a tier is not certified above its row.

## 11. Upgrade strategy

| Aspect | Policy |
|---|---|
| Cadence | Patch weekly, minor monthly, major quarterly; security fixes out of band |
| Compatibility | N−1 binary supported for one release; schema expand/contract; JSON fields additive |
| Client assets | `?v={build}` cache-bust; islands and HTML from the same build; stale tab reloads on version mismatch |
| Procedure | Staging replay → backup → drain → migrate → start N+1 → smoke → 10% canary 30 min → 100% |
| Zero downtime | Proxy drain 10s + graceful shutdown (WS `1001`, WAL checkpoint); optional socket handoff |
| Rollback | N−1 binary against the same schema; flags off; restore only for destructive migrations |
| Desktop later | Same `/api/v1` contract with a `metis.v1` protocol header; server keeps one prior contract |

## 12. Data retention and deletion

| Data | Retention | Mechanism |
|---|---|---|
| Trashed pages/blocks | 30 days | `purge_trash` daily |
| Block revisions | 90 days hot; newest per block kept | `prune_revisions` nightly |
| Sessions | 30 days absolute, 7 days idle | `prune_sessions` hourly |
| Idempotency keys | 24 hours | `prune_idempotency` hourly |
| Jobs (done/dead) | 7 days | `prune_jobs` daily |
| Notifications | 90 days | `prune_notifications` daily |
| Audit events | 400 days; actor pseudonymized at 90 | Digest then prune |
| Logs | 30 days | Central store |
| Blobs | 30 days after last reference | `gc_blobs` daily, manifest-checked |
| Backups | 12h/14d/56d/12mo | Retention policy + object-lock |
| Deleted workspace | 30-day grace, then purge; restore blocked by tombstone | `purge_workspace` |

**Deletion workflow.** Page delete → soft delete, subtree hidden, 410 for 30 days, then hard purge bottom-up. Workspace delete → owner re-authentication + confirmation phrase → 30-day grace → DB and blobs purged; a tombstone ships with backups so a restore cannot resurrect it without break-glass. User delete → PII removed, audit actor replaced with `deleted-user:<hash>`, authored content attributed to "Deleted user" unless the workspace requests removal. Export requests produce a ZIP within 24h via a signed 24h link and are audited; exports exclude hashes, sessions, tokens, and audit internals.
