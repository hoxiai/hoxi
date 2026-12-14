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
let guardSeq = 0;

export { mcpGuardAlerts, mcpGuardBaselines };

function applyGuardStatus(seq: number, res: MCPGuardStatusResponse): MCPGuardStatusResponse {
  if (seq === guardSeq) {
    setMCPGuardBaselines(res.baselines);
    setMCPGuardAlerts(res.alerts);
  }
  return res;
}

export async function loadMCPGuardStatus(): Promise<MCPGuardStatusResponse> {
  const seq = ++guardSeq;
  return applyGuardStatus(seq, await mcpGuardAPI.getStatus());
}

export async function acceptMCPGuardAlert(serverId: string): Promise<MCPGuardStatusResponse> {
  const seq = ++guardSeq;
  return applyGuardStatus(seq, await mcpGuardAPI.acceptAlert(serverId));
}

export async function resetMCPGuardBaseline(serverId: string): Promise<MCPGuardStatusResponse> {
  const seq = ++guardSeq;
  return applyGuardStatus(seq, await mcpGuardAPI.resetBaseline(serverId));
}
