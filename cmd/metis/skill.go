package main

import "io"

const agentSkillDoc = `---
name: metis
description: Read, search, create, update, comment on, and query pages and structured databases in Metis (both local desktop/SQLite installs and remote web servers) using the metis CLI.
---

# Metis Agent Skill

Use the ` + "`metis`" + ` CLI to interact with Metis knowledge bases, documents, and structured databases.
It works seamlessly in **two modes** with identical subcommands and ` + "`--json`" + ` output:

1. **Local mode (default when no remote URL is configured)**
   - Reads and writes the local SQLite WAL database directly (zero network ports, works offline and concurrently alongside the running Metis desktop app).
   - Auto-discovers the desktop database at the platform config directory (` + "`~/Library/Application Support/Metis/metis.db`" + ` on macOS, ` + "`~/.config/Metis/metis.db`" + ` on Linux, ` + "`%AppData%\\Metis\\metis.db`" + ` on Windows), or honors ` + "`--data-dir`" + ` / ` + "`--db`" + ` / ` + "`METIS_DATA_DIR`" + ` / ` + "`METIS_DB_URL`" + `.
   - **Trust model**: Local mode operates with the caller's OS filesystem permissions on a single-user standalone SQLite database (no server ACL/audit gate). Never point local mode (` + "`--db`" + ` / ` + "`--as`" + `) at a shared multi-user production server database; always use Remote mode (` + "`https://`" + `) for multi-user deployments.
2. **Remote / Web mode**
   - Connects to a hosted Metis web server when ` + "`--url <https://...>`" + `, ` + "`METIS_URL`" + `, or a saved login session (` + "`metis auth login`" + `) is active.
   - Requires ` + "`https://`" + ` for all non-loopback hosts (plaintext ` + "`http://`" + ` is rejected except for ` + "`localhost`" + ` / ` + "`127.0.0.1`" + ` / ` + "`::1`" + `).
   - Authenticates using session + CSRF cookies saved with ` + "`0600`" + ` permissions in the user config directory (` + "`cli.json`" + `). ` + "`metis auth logout`" + ` revokes the server-side session via ` + "`POST /logout`" + ` before deleting ` + "`cli.json`" + `. Never prints credentials or session tokens.

## Mode Selection & Global Flags

Every data command accepts these flags (before or after the subcommand arguments):

- ` + "`--json`" + ` — Emit structured JSON (strongly recommended for agents).
- ` + "`--workspace <slug|id>`" + ` (or ` + "`-w`" + `, ` + "`METIS_WORKSPACE`" + `) — Target workspace by slug or UUID (defaults to the first/active workspace).
- ` + "`--url <base-url>`" + ` (or ` + "`METIS_URL`" + `) — Force remote web mode against a Metis server.
- ` + "`--data-dir <dir>`" + ` (or ` + "`METIS_DATA_DIR`" + `) — Force local mode using a specific Metis data directory.
- ` + "`--db <path>`" + ` (or ` + "`METIS_DB_URL`" + `) — Force local mode using a specific SQLite database path.
- ` + "`--as <email>`" + ` (or ` + "`METIS_USER`" + `) — Local mode only: act as a specific local user email (defaults to the standalone owner).

## Authentication (Remote / Web Mode)

Check current mode and connection status first:

` + "```sh" + `
metis auth status --json
` + "```" + `

Sign in to a web Metis server (prefer ` + "`--token-stdin`" + ` so tokens never appear in shell history):

` + "```sh" + `
printf '%s' "$METIS_TOKEN" | metis auth login \
  --url https://notes.example.com \
  --token-stdin \
  --workspace personal
` + "```" + `

Clear a saved remote session (switches back to local mode unless ` + "`--url`" + ` / ` + "`METIS_URL`" + ` is set):

` + "```sh" + `
metis auth logout
` + "```" + `

## Core Workflows

### 1. Discover workspaces and pages

` + "```sh" + `
# List workspaces
metis workspaces --json

# List pages in the workspace
metis pages ls --json
metis pages ls --workspace personal --json
metis pages ls --kind collection --json
` + "```" + `

### 2. Search across pages and blocks (FTS5)

` + "```sh" + `
metis search "deployment runbook" --json
metis search "roadmap" --scope title --limit 10 --json
metis search "migration" --type page --json
` + "```" + `

### 3. Read a page (metadata, Markdown view, and raw blocks)

` + "```sh" + `
# Accepts either a page UUID or slug
metis pages get <page-id-or-slug> --json
` + "```" + `

In ` + "`--json`" + ` mode, ` + "`pages get`" + ` returns:
- ` + "`page`" + `: ` + "`{id, title, slug, kind, version, parent_page_id, ...}`" + `
- ` + "`markdown`" + `: clean Markdown rendering of the page's blocks
- ` + "`blocks`" + `: full ordered block list with ` + "`id`" + `, ` + "`type`" + `, ` + "`props`" + `, ` + "`plain_text`" + `, and ` + "`version`" + `

### 4. Create a page (blank, from template, or with Markdown content)

` + "```sh" + `
# Create a page with inline Markdown
metis pages create \
  --title "Incident Postmortem" \
  --body $'## Summary\nEverything recovered in 4m.\n\n## Follow-ups\n- [ ] Add alert for WAL size\n' \
  --json

# Create a page reading Markdown from stdin (best for long documents)
cat notes.md | metis pages create --title "Architecture Notes" --parent <parent-page-id> --body-stdin --json

# Create from a built-in template: blank | meeting | brief | daily
metis pages create --template meeting --title "Weekly Sync" --json
` + "```" + `

Supported Markdown constructs converted into native Metis blocks:
- ` + "`#`" + `, ` + "`##`" + `, ` + "`###`" + ` -> ` + "`heading`" + ` (levels 1–3)
- ` + "`- [ ] text`" + ` / ` + "`- [x] text`" + ` -> ` + "`todo`" + `
- ` + "`> text`" + ` -> ` + "`callout`" + ` (info tone)
- Fenced code blocks (` + "```lang ... ```" + `) -> ` + "`code`" + `
- ` + "`---`" + ` -> ` + "`divider`" + `
- Pipe tables (` + "`| Col A | Col B |`" + `) -> ` + "`table`" + `
- Regular paragraphs -> ` + "`paragraph`" + `

### 5. Append content, rename/move, or trash a page

` + "```sh" + `
# Append Markdown blocks to the end of an existing page
metis pages append <page-id> --body $'## Update\nShipped v1.2.' --json
cat addendum.md | metis pages append <page-id> --body-stdin --json

# Update title, icon, or move under a new parent page
metis pages update <page-id> --title "New Title" --icon "🚀" --json
metis pages update <page-id> --parent <new-parent-page-id> --json

# Soft-delete (move to Trash — recoverable in UI)
metis pages delete <page-id> --json
` + "```" + `

### 6. Work with Databases (Collections & Rows)

` + "```sh" + `
# List databases (collections) and their IDs
metis db ls --json

# List rows and property schema for a database
metis db rows <collection-id> --json
metis db rows <collection-id> --filter "auth" --sort Status --dir asc --limit 50 --json

# Add a new row (properties match by name or UUID; status/select labels are auto-resolved)
metis db add-row <collection-id> \
  --title "Audit backup restore drill" \
  --prop "Status=In Progress" \
  --prop "Priority=P1" \
  --prop "Due=2026-12-15" \
  --json

# Update an existing row by page UUID or row code (e.g. TSK-001)
metis db update-row <collection-id> <row-page-id-or-code> \
  --title "Audit backup restore drill v2" \
  --prop "Status=Done" \
  --json

# Export a database view as RFC 4180 formula-safe CSV
metis db export-csv <collection-id> --view table --out tasks.csv

# Import CSV into a new or existing database (from file or stdin '-')
metis db import-csv --name "Imported Tasks" --file tasks.csv --json
cat more.csv | metis db import-csv --collection <collection-id> --file - --json
` + "```" + `

### 7. Read & add comments

` + "```sh" + `
# List comment threads on a page
metis comment ls <page-id> --json

# Add a page-level or block-anchored comment
metis comment add <page-id> --body "Looks great — ready to publish." --json
metis comment add <page-id> --block-id <block-id> --body "Should we clarify this step?" --json
` + "```" + `

### 8. Migrate Data to PostgreSQL & S3 (` + "`metis migrate-data`" + `)

Pass PostgreSQL DSNs and S3 credentials via files, stdin, or environment variables (` + "`METIS_TO_POSTGRES_DSN`" + `, ` + "`METIS_TO_S3_ACCESS_KEY`" + `, ` + "`METIS_TO_S3_SECRET_KEY`" + `) rather than process arguments:

` + "```sh" + `
# Dry-run SQLite (read-only) -> PostgreSQL and local blobs -> S3 migration using secret files
metis migrate-data \
  --from-sqlite /var/lib/metis/metis.db \
  --to-postgres-file /run/secrets/metis-pg-dsn \
  --from-blobs /var/lib/metis/blobs \
  --to-s3-endpoint https://s3.internal:9000 \
  --to-s3-bucket metis-blobs \
  --to-s3-access-key-file /run/secrets/s3-access-key \
  --to-s3-secret-key-file /run/secrets/s3-secret-key \
  --dry-run

# Or pass the S3 secret key via stdin / environment variables
printf '%s' "$METIS_TO_S3_SECRET_KEY" | METIS_TO_POSTGRES_DSN="$PG_DSN" metis migrate-data \
  --from-sqlite /var/lib/metis/metis.db \
  --from-blobs /var/lib/metis/blobs \
  --to-s3-endpoint https://s3.internal:9000 \
  --to-s3-bucket metis-blobs \
  --to-s3-access-key "$METIS_TO_S3_ACCESS_KEY" \
  --to-s3-secret-key-stdin
` + "```" + `

## Agent Best Practices

1. Always pass ` + "`--json`" + ` so responses are deterministic and machine-parseable.
2. Start with ` + "`metis auth status --json`" + ` and ` + "`metis pages ls --json`" + ` or ` + "`metis search <query> --json`" + ` before creating pages to avoid duplicates.
3. Use ` + "`--body-stdin`" + ` when writing multi-paragraph Markdown so shell escaping never corrupts content.
4. For ` + "`db add-row`" + `, inspect ` + "`metis db rows <collection-id> --json`" + ` first to see exact property names and allowed select/status options.
5. Prefer ` + "`pages append`" + ` over overwriting content when adding notes to an existing page.
6. Never log or echo credentials; pass remote OAuth tokens via ` + "`--token-stdin`" + `.
7. For MCP clients on a local workstation, configure ` + "`metis mcp`" + ` over stdio (zero listening ports; transparently reaches local workspaces and connected remote hosts).
`

func printSkill(w io.Writer) {
	_, _ = io.WriteString(w, agentSkillDoc)
}
