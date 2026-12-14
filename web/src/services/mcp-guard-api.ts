// web/src/services/mcp-guard-api.ts
import { requestJSON } from "./http";

export interface MCPToolChangeDiff {
  toolName: string;
  kind: "added" | "changed" | "removed";
  oldDescription?: string;
  newDescription?: string;
  schemaChanged: boolean;
  oldFingerprint?: string;
  newFingerprint?: string;
}

export interface MCPGuardPendingAlert {
  serverId: string;
  detectedAt: number;
  changes: MCPToolChangeDiff[];
}

export interface MCPGuardBaselineSummary {
  serverId: string;
  toolCount: number;
  updatedAt: number;
}

export interface MCPGuardStatusResponse {
  baselines: MCPGuardBaselineSummary[];
  alerts: MCPGuardPendingAlert[];
}

export const mcpGuardAPI = {
  async getStatus(): Promise<MCPGuardStatusResponse> {
    const res = await requestJSON<MCPGuardStatusResponse>("/api/hoxi/mcp/guard");
    return {
      baselines: Array.isArray(res?.baselines) ? res.baselines : [],
      alerts: Array.isArray(res?.alerts) ? res.alerts : [],
    };
  },

  async acceptAlert(serverId: string): Promise<MCPGuardStatusResponse> {
    const res = await requestJSON<MCPGuardStatusResponse>("/api/hoxi/mcp/guard/accept", {
      method: "POST",
      body: JSON.stringify({ serverId }),
    });
    return {
      baselines: Array.isArray(res?.baselines) ? res.baselines : [],
      alerts: Array.isArray(res?.alerts) ? res.alerts : [],
    };
  },

  async resetBaseline(serverId: string): Promise<MCPGuardStatusResponse> {
    const res = await requestJSON<MCPGuardStatusResponse>(
      `/api/hoxi/mcp/guard/baseline?serverId=${encodeURIComponent(serverId)}`,
      { method: "DELETE" },
    );
    return {
      baselines: Array.isArray(res?.baselines) ? res.baselines : [],
      alerts: Array.isArray(res?.alerts) ? res.alerts : [],
    };
  },
};
