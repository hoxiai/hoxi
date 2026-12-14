---
name: remote-ops
description: Dual-track remote server operations and deployment workflow for Hoxi — prefer structured GoPanel Remote MCP tools (OAuth 2.1 / Scoped Bearer) when available, fall back to credential-isolated GoPanel HTTP handles or read-only SSH handles (`hoxi_data` / `@profile:<id>`).
metadata:
  author: "Hoxi"
  version: "1.0.0"
---

# Remote Server Ops (GoPanel MCP + Zero-Credential SSH)

Use this workflow whenever a user asks to inspect remote servers, read container or deployment logs, trigger a GoPanel release pipeline, or run controlled host diagnostics.

## 1. Choose the Safest Execution Track

1. **GoPanel Remote MCP Server (Preferred)**:
   - Call `mcp_list_tools` (e.g. `{"server": "gopanel"}`) to discover available structured tools and schemas.
   - Use `gopanel_host_overview`, `gopanel_list_websites`, `gopanel_list_containers`, `gopanel_container_logs`, `gopanel_list_pipelines`, and `gopanel_pipeline_record_status` for read-only inspection first.
   - For deployments, call `gopanel_trigger_pipeline` (returns `recordId` asynchronously without blocking), then poll `gopanel_pipeline_record_status` until `status` reaches `success` or `failed`.
   - For container lifecycle actions, use `gopanel_operate_container` (`start` / `stop` / `restart` only).
   - If the server responds with HTTP 401 or 403 (`insufficient_scope` / `required_scope`), do not guess workarounds—tell the user which scope or OAuth re-authorization is needed in Hoxi Settings.

2. **Legacy GoPanel / Structured HTTP Handle (`hoxi_data` `http_request`)**:
   - When the user mentions `@profile:<id>` for a GoPanel or HTTP API profile and no GoPanel MCP server is attached, invoke `hoxi_data` with `action: "http_request"` and relative API endpoints.
   - Never ask the user for tokens, `EntranceCode`, origin IPs, or hidden ports—the local host injects them automatically.

3. **Zero-Credential SSH Handle (`hoxi_data` `ssh_exec`, Fallback Only)**:
   - Use SSH handles only when a host is not managed by GoPanel or when low-level host diagnostics (disk, kernel, systemd, network, panel outage) are required.
   - Keep commands short, non-interactive, and read-only first (`uptime`, `df -h`, `docker ps`, bounded `tail -n`). Never run long blocking deploys or `tail -f` over `ssh_exec`.

## 2. Security & Approval Boundaries

- Server-provided MCP `annotations` (`readOnlyHint`, `destructiveHint`) are informational hints only; never attempt to bypass Hoxi's local approval gate.
- Never print, export, or request raw SSH private keys, Bearer tokens, passwords, or `~/.hoxi/engine-data/opencode/auth.json` / `~/.hoxi/auth.json` contents.
- Before triggering any mutating deployment or container restart, verify local checks/tests are green and state the exact target pipeline or container clearly so the user can review the approval prompt.
