// web/src/store/mcp-auth.ts
import { createSignal } from "solid-js";
import {
  mcpAuthAPI,
  type MCPAuthDiscoveryResult,
  type MCPAuthPollResponse,
  type MCPAuthStartRequest,
  type MCPAuthStartResponse,
  type MCPTokenStatus,
} from "../services/mcp-auth-api";

const [mcpAuthStatus, setMcpAuthStatus] = createSignal<Record<string, MCPTokenStatus>>({});

export { mcpAuthStatus };

export function findMcpAuthStatus(
  id: string,
  map: Record<string, MCPTokenStatus> = mcpAuthStatus(),
): MCPTokenStatus | undefined {
  if (!id) return undefined;
  if (map[id]) return map[id];
  const lower = id.toLowerCase();
  for (const [k, v] of Object.entries(map)) {
    if (k.toLowerCase() === lower) return v;
  }
  return undefined;
}

export function parseCustomHeadersInput(raw: string): Record<string, string> {
  const trimmed = raw.trim();
  if (!trimmed) return {};
  if (trimmed.startsWith("{")) {
    let parsed: unknown;
    try {
      parsed = JSON.parse(trimmed);
    } catch {
      throw new Error("Custom headers JSON is invalid");
    }
    if (!parsed || typeof parsed !== "object" || Array.isArray(parsed)) {
      throw new Error("Custom headers must be a JSON object or Key: Value lines");
    }
    const out: Record<string, string> = {};
    for (const [k, v] of Object.entries(parsed as Record<string, unknown>)) {
      const key = k.trim();
      const val = typeof v === "string" ? v.trim() : String(v ?? "").trim();
      if (key && val) out[key] = val;
    }
    return out;
  }

  const out: Record<string, string> = {};
  for (const line of trimmed.split(/\r?\n/)) {
    const clean = line.trim();
    if (!clean) continue;
    const colon = clean.indexOf(":");
    if (colon <= 0) {
      throw new Error(`Invalid header line: ${clean}`);
    }
    const key = clean.slice(0, colon).trim();
    const val = clean.slice(colon + 1).trim();
    if (!key || !val) {
      throw new Error(`Invalid header line: ${clean}`);
    }
    out[key] = val;
  }
  return out;
}

export function buildRemoteMcpServerEntry(params: {
  url: string;
  headers?: Record<string, string>;
}): Record<string, unknown> {
  const entry: Record<string, unknown> = {
    type: "remote",
    url: params.url.trim(),
    enabled: true,
  };
  if (params.headers && Object.keys(params.headers).length > 0) {
    // Strip Authorization from plain config when callers pass it through secure auth.json storage.
    const safeHeaders: Record<string, string> = {};
    for (const [k, v] of Object.entries(params.headers)) {
      if (k.trim() && v.trim() && k.trim().toLowerCase() !== "authorization") {
        safeHeaders[k.trim()] = v.trim();
      }
    }
    if (Object.keys(safeHeaders).length > 0) {
      entry.headers = safeHeaders;
    }
  }
  return entry;
}

let authStatusSeq = 0;

export async function loadMcpAuthStatus(): Promise<Record<string, MCPTokenStatus>> {
  const seq = ++authStatusSeq;
  const map = await mcpAuthAPI.getStatus();
  if (seq === authStatusSeq) {
    setMcpAuthStatus(map);
  }
  return map;
}

export function discoverRemoteMcpAuth(serverUrl: string): Promise<MCPAuthDiscoveryResult> {
  return mcpAuthAPI.discover(serverUrl);
}

export function startRemoteMcpOAuth(req: MCPAuthStartRequest): Promise<MCPAuthStartResponse> {
  return mcpAuthAPI.startOAuth(req);
}

export async function pollRemoteMcpOAuth(state: string): Promise<MCPAuthPollResponse> {
  const res = await mcpAuthAPI.pollOAuth(state);
  if (res.status === "authorized") {
    void loadMcpAuthStatus().catch(() => {});
  }
  return res;
}

export async function saveRemoteMcpToken(payload: {
  serverId: string;
  serverUrl?: string;
  accessToken: string;
  scope?: string;
}): Promise<void> {
  authStatusSeq++;
  await mcpAuthAPI.saveToken(payload);
  await loadMcpAuthStatus();
}

export async function deleteRemoteMcpToken(id: string): Promise<void> {
  authStatusSeq++;
  await mcpAuthAPI.deleteToken(id);
  const lower = id.toLowerCase();
  setMcpAuthStatus((prev) => {
    const next = { ...prev };
    for (const k of Object.keys(next)) {
      if (k.toLowerCase() === lower) {
        delete next[k];
      }
    }
    return next;
  });
}
