# Changelog

All notable changes to Metis will be documented in this file.

The format is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/),
and this project adheres to Semantic Versioning.

## [Unreleased]
- **Repository Baseline & Packaging (D0/D6)**: MIT `LICENSE`, `CODE_OF_CONDUCT.md`, `AGENTS.md`, `CONTRIBUTING.md`, `SECURITY.md`, `NOTICE`, `Makefile`, `scripts/{check-repo,check-licenses,release}.sh`, dual-forge Forgejo & GitHub CI/nightly/release/mirror workflows, multi-stage non-root `Dockerfile`, `compose.yaml` (`tls` Caddy + `dev-mail` Mailpit profiles), `deploy/{nfpm.yaml,systemd/metis.service,proxy/{Caddyfile,nginx.conf}}`, and Wails v3 `build/config.yml`.
- **Dual-Target Core & Auth (D0)**: `cmd/metis` CLI (`serve`, `migrate`, `backup`, `restore`, `user`, `doctor`), zero-port Wails v3 `cmd/metis-desktop`, SQLite WAL + `flock` + checksum-verified migrations + `VACUUM INTO` backups, argon2id + `__Host-` session/CSRF cookies + token-bucket rate limits + SHA-256 hash-chained `audit_event` + `internal/archtest`.
- **Workspace Shell, Editor & Collections (D1–D3)**: Workspaces/teamspaces/pages with slug aliases, Editorial Paper & Evening Study CSS + vanilla islands, 10-type block registry + base-62 order keys + idempotent atomic op batches + 15s text leases, and collections with Table/Board/List views + `MET-###` rows.
- **Comments, Search, Sharing & Realtime (D4–D6)**: Block-anchored comment threads, ACL-filtered backlinks, FTS5 Quick Find, 5-layer ACL engine (`internal/acl`), share/publish isolation, two-pane Inbox, EXIF-stripped content-addressed blobs, WebSocket + Wails in-process event bus (`metis:realtime`), workspace ZIP export, and scheduled retention jobs.
