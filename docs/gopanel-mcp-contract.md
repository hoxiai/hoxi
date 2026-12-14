# Hoxi ⇄ GoPanel Remote MCP & OAuth 2.1 Contract

> Dual-repo contract: `hoxi/docs/gopanel-mcp-contract.md` and `gopanel/docs/gopanel-mcp-contract.md` stay synchronized. Changes on either side must update both copies and their regression tests.

## 1. Purpose & Standards Alignment

This contract defines how AI coding workbenches (Hoxi, Claude Code, Cursor, Codex, and any compliant MCP client) connect to GoPanel as a structured, least-privilege operations plane alongside zero-credential SSH fallback (`internal/dataprofiles`).

| Layer | Standard | Implementation |
| --- | --- | --- |
| Tool transport & discovery | MCP Streamable HTTP (`2025-03-26`) + Tool Annotations | `POST /mcp`, `DELETE /mcp` (`GET /mcp` returns `405`, `Allow: POST, DELETE`), `Mcp-Session-Id`, `MCP-Protocol-Version` |
| Protected resource metadata | RFC 9728 | `GET /.well-known/oauth-protected-resource` |
| Authorization server metadata | RFC 8414 | `GET /.well-known/oauth-authorization-server` |
| Interactive desktop authorization | OAuth 2.1 + PKCE (`S256`, RFC 7636) + Native Loopback Redirect (RFC 8252) | `GET /oauth/authorize`, `POST /oauth/authorize/approve`, `POST /oauth/token` |
| Scoped Bearer credentials | RFC 6750 | `Authorization: Bearer gp_mcp_<token>` + Admin CRUD `/api/mcp/tokens` |
| Error envelope | RFC 9457 Problem Details | `application/problem+json` (`type`, `title`, `status`, `detail`, `required_scope`) |
| Long-running operations | Async Job ID + polling | `gopanel_trigger_pipeline` returns `recordId` immediately; poll with `gopanel_pipeline_record_status` |
| Audit trail | Structured operation logs | Every MCP tool call writes `operation_logs` with `source="mcp"`, `auth_method="mcp_token"` |

## 2. Authentication, Scopes & Entrance Boundaries

### 2.1 Scopes (Least Privilege)

| Scope | Permitted Operations |
| --- | --- |
| `gopanel:read` | Host overview, website list, container list/logs, pipeline list/record status/logs |
| `gopanel:pipeline:run` | Trigger pipeline execution (async) and stop an active pipeline record |
| `gopanel:container:operate` | Container lifecycle `start`, `stop`, `restart` only (never `remove` or `exec`) |

**Hard prohibitions (never exposed to MCP tokens):** arbitrary root shell execution, arbitrary host file write/download, database drop, firewall disable, admin password changes, or private key/secret export.

### 2.2 EntranceCode & Credential Isolation

- Public metadata (`GET /.well-known/oauth-protected-resource`, `GET /.well-known/oauth-authorization-server`), PKCE code exchange (`POST /oauth/token`), and Bearer-authenticated MCP (`POST /mcp`, `DELETE /mcp`) bypass GoPanel's `Entrance` cookie gate because they are either non-sensitive discovery documents or cryptographically authenticated by single-use PKCE codes / SHA-256-hashed Scoped Bearer tokens.
- Interactive consent (`GET /oauth/authorize`, `POST /oauth/authorize/approve`) and token management (`GET/POST/DELETE /api/mcp/tokens`) **retain** GoPanel `Entrance` and `ADMIN` JWT authentication.
- Redirect URIs on `/oauth/authorize` MUST be loopback HTTP URLs (`http://127.0.0.1:<port>/...` or `http://localhost:<port>/...`); non-loopback or non-HTTP redirect URIs are rejected to prevent open redirects.
- MCP tokens (`gp_mcp_*`) are strictly separate from GoPanel reverse-tunnel tokens (`X-GoPanel-Tunnel-Token`) and admin login JWTs.

### 2.3 RFC 9457 & `WWW-Authenticate` Responses

- Unauthenticated / invalid / expired token (`HTTP 401`):
  - Header: `WWW-Authenticate: Bearer resource_metadata="<origin>/.well-known/oauth-protected-resource"`
  - Body (`application/problem+json`): `{"type":"https://gopanel.cn/problems/unauthorized","title":"Unauthorized","status":401,"detail":"..."}`
- Insufficient scope (`HTTP 403`):
  - Header: `WWW-Authenticate: Bearer error="insufficient_scope", scope="<scope>", resource_metadata="<origin>/.well-known/oauth-protected-resource"`
  - Body (`application/problem+json`): `{"type":"https://gopanel.cn/problems/insufficient-scope","title":"Insufficient Scope","status":403,"detail":"...","required_scope":"<scope>"}`

## 3. MCP Tool Catalog

Every tool returns both human-readable `content` (`type: "text"`) and machine-readable `structuredContent` plus standard MCP `annotations`.

> **Client safety rule (Hoxi):** Per the MCP specification, server `annotations` (`readOnlyHint`, `destructiveHint`) are untrusted hints for UX and planning only; Hoxi's local approval gate remains the final enforcement boundary and never weakens write approvals based solely on remote annotations.

| Tool | Required Scope | Annotations | Notes |
| --- | --- | --- | --- |
| `gopanel_host_overview` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Host OS, CPU/memory/disk/load summary |
| `gopanel_list_websites` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Paginated lite website summary |
| `gopanel_list_containers` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Paginated container status summary |
| `gopanel_container_logs` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Bounded ANSI-stripped tail logs (max 32 KiB) |
| `gopanel_operate_container` | `gopanel:container:operate` | `readOnlyHint: false`, `destructiveHint: true` | Strictly `start`, `stop`, or `restart` |
| `gopanel_list_pipelines` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Pipeline metadata filtered by token `allowedPipelines` (credentials & build scripts redacted) |
| `gopanel_trigger_pipeline` | `gopanel:pipeline:run` | `readOnlyHint: false`, `destructiveHint: true` | Async trigger returning `recordId` immediately (enforces `allowedPipelines`) |
| `gopanel_pipeline_record_status` | `gopanel:read` | `readOnlyHint: true`, `idempotentHint: true` | Build/deploy record status + bounded ANSI-stripped tail logs (enforces `allowedPipelines`) |
| `gopanel_stop_pipeline_record` | `gopanel:pipeline:run` | `readOnlyHint: false`, `destructiveHint: true`, `idempotentHint: true` | Stops an active pipeline execution record (enforces `allowedPipelines`) |

## 4. Hoxi Desktop Auth Plane (Desktop-Only)

Hoxi mounts `/api/hoxi/mcp-auth/{discover,start,poll,status,token}` strictly for local desktop callers (`isRemoteRequest` returns `403`; never added to `internal/gateway/tunnel.go`). Access tokens are stored atomically with mode `0600` under `"mcp:<serverId>"` in `~/.hoxi/engine-data/opencode/auth.json` (`hoxipaths.EngineAuthPath()`) via `ocstate`'s shared auth lock and are never exposed in plaintext to models or remote clients.
