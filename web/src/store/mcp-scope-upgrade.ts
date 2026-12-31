// web/src/store/mcp-scope-upgrade.ts
// Protocol-neutral MCP SCOPE_MISSING (-32003) detection, bounded card state,
// and pluggable incremental OAuth upgrade handler registry.
// Zero business-app or surface-specific logic belongs here.
import { createSignal } from "solid-js";
import type { ToolPart } from "../services/sse-types";
import {
  findMcpAuthStatus,
  loadMcpAuthStatus,
  mcpAuthStatus,
  pollRemoteMcpOAuth,
  startRemoteMcpOAuth,
} from "./mcp-auth";

const SCOPE_TOKEN_RE = /^[A-Za-z0-9_.:/-]{1,128}$/;
const MAX_SCOPES = 32;
const MAX_CARD_STATE_ENTRIES = 128;
const MAX_ERROR_PARSE_CHARS = 32 * 1024;
const OAUTH_POLL_INTERVAL_MS = 1500;
const OAUTH_POLL_TIMEOUT_MS = 180_000;

const BUILTIN_HOST_MCP_SERVERS = new Set([
  "hoxi-browser",
  "hoxi-computer",
  "hoxi-media",
  "hoxi-workflow",
  "hoxi-work-apps",
]);

export interface McpScopeMissingInfo {
  serverId: string;
  toolName: string;
  requiredScope: string;
  scopes?: string[];
  reauthSupported: boolean;
  upgradePath?: string;
  message?: string;
}

export interface McpScopeUpgradeOutcome {
  ok: boolean;
  authorized: boolean;
  canceled?: boolean;
  error?: string;
}

export interface McpScopeUpgradeResolution {
  canUpgrade: boolean;
  targetLabel?: string;
  upgrade?: (signal?: AbortSignal) => Promise<McpScopeUpgradeOutcome>;
}

export type McpScopeUpgradeHandler = (
  info: McpScopeMissingInfo,
  part: ToolPart
) => McpScopeUpgradeResolution | null;

export interface McpScopeUpgradeCardState {
  status: "idle" | "upgrading" | "upgraded" | "canceled" | "error";
  error?: string;
}

interface RegisteredUpgradeHandler {
  id: string;
  priority: number;
  resolve: McpScopeUpgradeHandler;
}

const handlers: RegisteredUpgradeHandler[] = [];
const [cardStateByPart, setCardStateByPart] = createSignal<
  Record<string, McpScopeUpgradeCardState>
>({});
const cardStateOrder: string[] = [];
let mcpAuthStatusRequested = false;

function isRecord(val: unknown): val is Record<string, unknown> {
  return Boolean(val && typeof val === "object" && !Array.isArray(val));
}

function asTrimmed(val: unknown): string {
  return typeof val === "string" && val.trim() ? val.trim() : "";
}

function parseValidScopeToken(raw: unknown): string | null {
  const tok = asTrimmed(raw);
  if (!tok || !SCOPE_TOKEN_RE.test(tok)) return null;
  return tok;
}

function parseValidScopeList(raw: unknown): string[] | undefined {
  let items: string[] = [];
  if (typeof raw === "string") {
    items = raw.trim() ? raw.trim().split(/\s+/) : [];
  } else if (Array.isArray(raw)) {
    for (const entry of raw) {
      if (typeof entry !== "string") return undefined;
      const t = entry.trim();
      if (!t || /\s/.test(t)) return undefined;
      items.push(t);
    }
  } else {
    return undefined;
  }
  if (items.length === 0 || items.length > MAX_SCOPES) return undefined;
  const out: string[] = [];
  const seen = new Set<string>();
  for (const tok of items) {
    if (!SCOPE_TOKEN_RE.test(tok)) return undefined;
    if (!seen.has(tok)) {
      seen.add(tok);
      out.push(tok);
    }
  }
  return out.length > 0 ? out : undefined;
}

function parseSafeRelativeUpgradePath(raw: unknown): string | undefined {
  const s = asTrimmed(raw);
  if (!s || s.length > 256) return undefined;
  if (!s.startsWith("/") || s.startsWith("//")) return undefined;
  if (/[\u0000-\u001f\u007f\s]/.test(s)) return undefined;
  return s;
}

function extractMcpServerAndTool(
  part: ToolPart
): { serverId: string; toolName: string } | null {
  const rawTool = asTrimmed(part.tool);
  const lower = rawTool.toLowerCase();
  const isWrapper = lower === "mcp_call_tool" || lower === "call_mcp_tool";
  const isPrefixed = lower.startsWith("mcp__");
  if (!isWrapper && !isPrefixed) return null;

  const meta = isRecord(part.state.metadata) ? part.state.metadata : undefined;
  const input = isRecord(part.state.input) ? part.state.input : undefined;
  let serverId = asTrimmed(meta?.mcpServer);
  let toolName = asTrimmed(meta?.mcpTool);

  if (isWrapper && input) {
    if (!serverId) {
      serverId =
        asTrimmed(input.server) ||
        asTrimmed(input.ServerName) ||
        asTrimmed(input.server_name);
    }
    if (!toolName) {
      toolName =
        asTrimmed(input.tool) ||
        asTrimmed(input.ToolName) ||
        asTrimmed(input.tool_name) ||
        asTrimmed(input.name);
    }
  } else if (isPrefixed) {
    const rest = rawTool.slice(5);
    const sep = rest.indexOf("__");
    if (sep > 0) {
      if (!serverId) serverId = rest.slice(0, sep).trim();
      if (!toolName) toolName = rest.slice(sep + 2).trim();
    }
  }

  if (!serverId || BUILTIN_HOST_MCP_SERVERS.has(serverId.toLowerCase())) {
    return null;
  }
  return { serverId, toolName: toolName || rawTool };
}

function tryParseJsonObject(text: string): Record<string, unknown> | null {
  const trimmed = text.trim();
  if (!trimmed || trimmed.length > MAX_ERROR_PARSE_CHARS) return null;
  if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
    try {
      const parsed = JSON.parse(trimmed);
      return isRecord(parsed) ? parsed : null;
    } catch {
      return null;
    }
  }
  const marker = "Structured result:\n";
  const idx = trimmed.indexOf(marker);
  if (idx >= 0) {
    const after = trimmed.slice(idx + marker.length).trim();
    const firstLineBreak = after.indexOf("\n\n");
    const candidate = (firstLineBreak > 0 ? after.slice(0, firstLineBreak) : after).trim();
    if (candidate.startsWith("{")) {
      try {
        const parsed = JSON.parse(candidate);
        return isRecord(parsed) ? parsed : null;
      } catch {
        /* try extracting balanced JSON object */
      }
      const end = candidate.lastIndexOf("}");
      if (end > 0) {
        try {
          const parsed = JSON.parse(candidate.slice(0, end + 1));
          return isRecord(parsed) ? parsed : null;
        } catch {
          return null;
        }
      }
    }
  }
  return null;
}

function extractScopeMissingFromCandidate(
  candidate: Record<string, unknown>,
  rpcCode: number | undefined,
  fromIsErrorResult: boolean,
  fallbackMessage?: string
): Omit<McpScopeMissingInfo, "serverId" | "toolName"> | null {
  const rawCode =
    asTrimmed(candidate.errorCode) || asTrimmed(candidate.standardErrorCode);
  if (rawCode.toUpperCase() !== "SCOPE_MISSING") return null;

  const candidateCode =
    typeof candidate.code === "number" ? candidate.code : rpcCode;
  if (candidateCode !== undefined && candidateCode !== -32003) {
    return null;
  }
  if (candidateCode === undefined && !fromIsErrorResult) {
    return null;
  }

  const requiredScope =
    parseValidScopeToken(candidate.requiredScope) ||
    parseValidScopeToken(candidate.required_scope);
  if (!requiredScope) return null;

  const reauthSupported = candidate.reauthSupported === true;
  const scopes =
    parseValidScopeList(candidate.scopes) ||
    parseValidScopeList(candidate.requiredScopes);
  const upgradePath = parseSafeRelativeUpgradePath(candidate.upgradePath);
  const message =
    asTrimmed(candidate.message) ||
    asTrimmed(candidate.error) ||
    asTrimmed(fallbackMessage) ||
    undefined;

  return {
    requiredScope,
    ...(scopes ? { scopes } : {}),
    reauthSupported,
    ...(upgradePath ? { upgradePath } : {}),
    ...(message ? { message } : {}),
  };
}

/**
 * Inspects a failed MCP `ToolPart` for a standard `-32003` / `SCOPE_MISSING`
 * error carrying a valid `requiredScope`. Returns `null` for non-MCP tools or
 * ordinary failures so untrusted file reads or shell outputs can never trigger
 * an authorization prompt.
 */
export function extractMcpScopeMissing(
  part: ToolPart
): McpScopeMissingInfo | null {
  if (!part || part.state.status !== "error") return null;
  const target = extractMcpServerAndTool(part);
  if (!target) return null;

  const meta = isRecord(part.state.metadata) ? part.state.metadata : undefined;
  const rawErrText = typeof part.state.error === "string" ? part.state.error : "";

  // 1. Native runtime structured JSON-RPC error metadata (`metadata.mcpError`)
  if (isRecord(meta?.mcpError)) {
    const rpcErr = meta.mcpError;
    const rpcCode = typeof rpcErr.code === "number" ? rpcErr.code : undefined;
    const rpcMsg = asTrimmed(rpcErr.message);
    if (isRecord(rpcErr.data)) {
      const parsed = extractScopeMissingFromCandidate(
        rpcErr.data,
        rpcCode,
        false,
        rpcMsg
      );
      if (parsed) return { ...target, ...parsed };
    }
  }

  // 2. Native runtime MCP `tools/call` result with `isError: true` + `structuredContent`
  if (isRecord(meta?.mcpResult)) {
    const mcpRes = meta.mcpResult;
    const isErr = mcpRes.isError === true;
    if (isRecord(mcpRes.structuredContent)) {
      const parsed = extractScopeMissingFromCandidate(
        mcpRes.structuredContent,
        undefined,
        isErr,
        rawErrText
      );
      if (parsed) return { ...target, ...parsed };
    }
    if (Array.isArray(mcpRes.content)) {
      for (const item of mcpRes.content) {
        if (!isRecord(item) || item.type !== "text" || typeof item.text !== "string") continue;
        const parsedObj = tryParseJsonObject(item.text);
        if (!parsedObj) continue;
        const parsed = extractScopeMissingFromCandidate(
          parsedObj,
          undefined,
          isErr,
          rawErrText
        );
        if (parsed) return { ...target, ...parsed };
      }
    }
  }

  // 3. Fallback for external CLI runtimes that serialize structured JSON into `state.error`
  const parsedErr = tryParseJsonObject(rawErrText);
  if (parsedErr) {
    if (isRecord(parsedErr.error) && isRecord(parsedErr.error.data)) {
      const rpcCode =
        typeof parsedErr.error.code === "number" ? parsedErr.error.code : undefined;
      const parsed = extractScopeMissingFromCandidate(
        parsedErr.error.data,
        rpcCode,
        false,
        asTrimmed(parsedErr.error.message)
      );
      if (parsed) return { ...target, ...parsed };
    }
    if (isRecord(parsedErr.structuredContent)) {
      const parsed = extractScopeMissingFromCandidate(
        parsedErr.structuredContent,
        undefined,
        true,
        rawErrText
      );
      if (parsed) return { ...target, ...parsed };
    }
    if (isRecord(parsedErr.data)) {
      const parsed = extractScopeMissingFromCandidate(
        parsedErr.data,
        typeof parsedErr.code === "number" ? parsedErr.code : -32003,
        false,
        asTrimmed(parsedErr.message)
      );
      if (parsed) return { ...target, ...parsed };
    }
    const direct = extractScopeMissingFromCandidate(
      parsedErr,
      typeof parsedErr.code === "number" ? parsedErr.code : undefined,
      true,
      rawErrText
    );
    if (direct) return { ...target, ...direct };
  }

  return null;
}

/**
 * Registers an extension-provided incremental OAuth handler (higher priority
 * runs first). Returns an unregister callback for clean lifecycle/test teardown.
 */
export function registerMcpScopeUpgradeHandler(
  id: string,
  resolve: McpScopeUpgradeHandler,
  priority = 0
): () => void {
  const cleanId = id.trim();
  const idx = handlers.findIndex((h) => h.id === cleanId);
  const entry: RegisteredUpgradeHandler = { id: cleanId, priority, resolve };
  if (idx >= 0) handlers[idx] = entry;
  else handlers.push(entry);
  handlers.sort((a, b) => b.priority - a.priority);
  return () => {
    const removeIdx = handlers.findIndex(
      (h) => h.id === cleanId && h.resolve === resolve
    );
    if (removeIdx >= 0) handlers.splice(removeIdx, 1);
  };
}

export function ensureMcpAuthStatusLoaded(): void {
  if (mcpAuthStatusRequested) return;
  if (Object.keys(mcpAuthStatus()).length > 0) {
    mcpAuthStatusRequested = true;
    return;
  }
  mcpAuthStatusRequested = true;
  void loadMcpAuthStatus().catch(() => {
    mcpAuthStatusRequested = false;
  });
}

function mergeGenericOAuthScopes(
  existingScopeStr: string | undefined,
  requestedScopes: readonly string[] | undefined,
  requiredScope: string
): string[] {
  const existing = parseValidScopeList(existingScopeStr) ?? [];
  const base = requestedScopes?.length ? [...requestedScopes] : [...existing];
  if (!base.includes(requiredScope)) base.push(requiredScope);
  return Array.from(new Set(base)).slice(0, MAX_SCOPES);
}

async function runCoreRemoteMcpScopeUpgrade(
  serverId: string,
  serverUrl: string,
  scopes: string[],
  signal?: AbortSignal
): Promise<McpScopeUpgradeOutcome> {
  if (signal?.aborted) {
    return { ok: false, authorized: false, canceled: true };
  }
  const started = await startRemoteMcpOAuth({
    serverId,
    serverUrl,
    scopes,
  });
  const deadline = Date.now() + OAUTH_POLL_TIMEOUT_MS;
  while (Date.now() < deadline) {
    if (signal?.aborted) {
      return { ok: false, authorized: false, canceled: true };
    }
    await new Promise<void>((resolve) => {
      const timer = setTimeout(resolve, OAUTH_POLL_INTERVAL_MS);
      if (signal) {
        const onAbort = () => {
          clearTimeout(timer);
          resolve();
        };
        signal.addEventListener("abort", onAbort, { once: true });
      }
    });
    if (signal?.aborted) {
      return { ok: false, authorized: false, canceled: true };
    }
    const poll = await pollRemoteMcpOAuth(started.state);
    if (poll.status === "authorized") {
      return { ok: true, authorized: true };
    }
    if (poll.status === "expired" || poll.status === "error") {
      return {
        ok: false,
        authorized: false,
        error: poll.error || "OAuth authorization failed or expired",
      };
    }
  }
  return { ok: false, authorized: false, error: "OAuth authorization timed out" };
}

/**
 * Resolves how Hoxi should handle a `SCOPE_MISSING` error for a given `ToolPart`:
 * first consulting registered extension handlers (e.g. Work App OAuth), then
 * falling back to Hoxi's built-in generic remote MCP OAuth flow.
 * Non-OAuth connections and `reauthSupported !== true` always degrade to
 * `{ canUpgrade: false }` (plain-text guidance only).
 */
export function resolveMcpScopeUpgrade(
  info: McpScopeMissingInfo,
  part: ToolPart
): McpScopeUpgradeResolution {
  for (const entry of handlers) {
    try {
      const res = entry.resolve(info, part);
      if (res) return res;
    } catch {
      /* isolate faulty handlers */
    }
  }

  const auth = findMcpAuthStatus(info.serverId, mcpAuthStatus());
  if (
    !info.reauthSupported ||
    !auth ||
    auth.authType !== "oauth" ||
    !asTrimmed(auth.serverUrl)
  ) {
    return { canUpgrade: false, targetLabel: info.serverId };
  }

  const serverUrl = asTrimmed(auth.serverUrl);
  const nextScopes = mergeGenericOAuthScopes(
    auth.scope,
    info.scopes,
    info.requiredScope
  );
  return {
    canUpgrade: true,
    targetLabel: info.serverId,
    upgrade: (signal) =>
      runCoreRemoteMcpScopeUpgrade(info.serverId, serverUrl, nextScopes, signal),
  };
}

export function getMcpScopeUpgradeCardState(
  partID: string
): McpScopeUpgradeCardState {
  return cardStateByPart()[partID] ?? { status: "idle" };
}

export function setMcpScopeUpgradeCardState(
  partID: string,
  state: McpScopeUpgradeCardState
): void {
  const key = partID.trim();
  if (!key) return;
  const existingIdx = cardStateOrder.indexOf(key);
  if (existingIdx >= 0) cardStateOrder.splice(existingIdx, 1);
  cardStateOrder.push(key);
  let evicted: string | undefined;
  if (cardStateOrder.length > MAX_CARD_STATE_ENTRIES) {
    evicted = cardStateOrder.shift();
  }
  setCardStateByPart((prev) => {
    const next = { ...prev, [key]: state };
    if (evicted && evicted !== key) delete next[evicted];
    return next;
  });
}

export function resetMcpScopeUpgradeStateForTests(): void {
  cardStateOrder.length = 0;
  mcpAuthStatusRequested = false;
  setCardStateByPart({});
}
