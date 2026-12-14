// web/src/store/mcp-guard.ts
import { createSignal } from "solid-js";
import {
  mcpGuardAPI,
  type MCPGuardBaselineSummary,
  type MCPGuardPendingAlert,
  type MCPGuardStatusResponse,
} from "../services/mcp-guard-api";

const [mcpGuardBaselines, setMCPGuardBaselines] = createSignal<MCPGuardBaselineSummary[]>([]);
const [mcpGuardAlerts, setMCPGuardAlerts] = createSignal<MCPGuardPendingAlert[]>([]);

export { mcpGuardAlerts, mcpGuardBaselines };

function applyGuardStatus(res: MCPGuardStatusResponse): MCPGuardStatusResponse {
  setMCPGuardBaselines(res.baselines);
  setMCPGuardAlerts(res.alerts);
  return res;
}

export async function loadMCPGuardStatus(): Promise<MCPGuardStatusResponse> {
  return applyGuardStatus(await mcpGuardAPI.getStatus());
}

export async function acceptMCPGuardAlert(serverId: string): Promise<MCPGuardStatusResponse> {
  return applyGuardStatus(await mcpGuardAPI.acceptAlert(serverId));
}

export async function resetMCPGuardBaseline(serverId: string): Promise<MCPGuardStatusResponse> {
  return applyGuardStatus(await mcpGuardAPI.resetBaseline(serverId));
}
