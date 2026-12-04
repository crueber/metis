# MCP for AI Agents & Command-Line Reference

Metis exposes the same **17 ACL-enforced content tools** across both transports (workspaces list, pages list/get/create/update/delete, FTS5/full-text search, blocks list/create/update/delete including **Diagrams** & **Whiteboards**, file attachments, databases list/query/add-row, and block comments list/add). Workspace creation and member/role management are intentionally excluded from MCP so agents cannot escalate privileges or modify team rosters.

---

## MCP for AI Agents

### Option 1: Local Workstation (`metis mcp` over stdio)

Local desktop users do **not** configure OIDC or open any local TCP port. Run `metis mcp` over stdio; it shares `<DataDir>/metis.db` and `<DataDir>/secret.key` safely alongside the running desktop app (`NoLock`/`NoScheduler`) and automatically exposes **both** your local workspaces **and** every remote hosted workspace you have connected (`remote:<connID>:<workspaceID>`), forwarding remote tool calls with your saved OAuth Bearer token.

Example MCP client configuration (`claude_desktop_config.json`, Cursor, Zed, etc.):

```json
{
  "mcpServers": {
    "metis": {
      "command": "/usr/local/bin/metis",
      "args": ["mcp"]
    }
  }
}
```

Pass `--data-dir /custom/path` if using a non-default data directory. Outbound federation from `metis mcp` and the standalone desktop app defaults `--allow-private-network` to `true` so local/LAN/split-DNS hosted servers work out of the box (opt out with `--allow-private-network=false` or `METIS_FEDERATION_ALLOW_PRIVATE_NETWORK=0`). Logs go strictly to `stderr`; `stdout` carries JSON-RPC only.

### Option 2: Hosted Server (`/mcp` over OAuth 2.1 Streamable HTTP)

Every hosted Metis server exposes Streamable HTTP MCP at:

```text
https://notes.example.com/mcp
```

Unauthenticated requests return `401 Unauthorized` with an RFC 9728 `WWW-Authenticate: Bearer resource_metadata="..."` challenge. Compliant MCP clients automatically discover:

- `/.well-known/oauth-protected-resource`
- `/.well-known/oauth-authorization-server`
- Dynamic Client Registration (`POST /oauth/register`)
- PKCE `S256` Authorization (`GET /oauth/authorize` -> Passage OIDC login) -> Bearer tokens (`POST /oauth/token`)

Every `/mcp` call executes under the authenticated user's live OIDC tier and workspace/page ACLs (e.g., `metis_guest` is strictly read-only, `user` respects `edit_protected`, and `manager` respects `protect_managers`).

---

## Command-line interface

The `metis` binary provides server operations, offline/remote data workflows, and the stdio MCP bridge.

| Command | Purpose | Common flags |
|---|---|---|
| `metis serve` | Start hosted web UI, API, OAuth 2.1 AS, and `/mcp` listeners | `--config`, `--addr`, `--admin-addr`, `--no-migrate` |
| `metis mcp` | Run local stdio MCP server (local + connected remote hosts) | `--data-dir`, `--db`, `--allow-private-network` (defaults `true`; opt out `=false`) |
| `metis migrate` | Apply pending database migrations and verify search indexes | `--data-dir`, `--db-url`, `--config` |
| `metis migrate-data` | Migrate SQLite/local blobs to PostgreSQL and S3/RustFS with row/hash verification | `--from-db`, `--to-db`, `--from-blobs`, `--to-s3-*`, `--dry-run`, `--verify` |
| `metis backup` | Create `VACUUM INTO` snapshot + blob manifest (`METISENC2` when encrypted) | `--dest`, `--encrypt`, `--key-file`, `--key-env` |
| `metis restore` | Verify manifest, decrypt, check blob SHA-256s, restore DB + blobs, and verify | `--db`, `--target`, `--blobs`, `--decrypt`, `--key`, `--key-file`, `--key-env`, `--age-identity` |
| `metis user` | Create/manage local standalone users | `create`, `--email`, `--name`, `--password-stdin`, `--admin` |
| `metis doctor` | Print redacted config (`--verify` checks integrity, schema, FTS5, audit hash chain) | `--verify`, `--data-dir`, `--db-url` |
| `metis version` | Print build version and commit | none |
| `metis auth` | Store/inspect OAuth Bearer token (`--token-stdin`), status, logout | `--url`, `--token-stdin`, `--workspace`, `--json` |
| `metis workspaces` | List accessible workspaces | `--json`, `--workspace` |
| `metis pages` | Read, create, append, update, or delete pages | `ls`, `get`, `create`, `append`, `update`, `delete` |
| `metis search` | Full-text search across pages and blocks | `--scope`, `--type`, `--limit`, `--workspace` |
| `metis db` | List collections, query rows, and add rows | `ls`, `rows`, `add-row` |
| `metis comment` | List or create block-anchored comments | `ls`, `add` |
| `metis --skill` | Print the complete Markdown manual for scripts & agents | none |
