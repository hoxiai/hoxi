// web/src/services/mcp-auth-api.ts
import { requestJSON } from "./http";

export interface MCPAuthDiscoveryResult {
  serverUrl: string;
  resource?: string;
  authorizationEndpoint?: string;
  tokenEndpoint?: string;
  scopesSupported?: string[];
  pkceSupported: boolean;
  oauthSupported: boolean;
}

export interface MCPAuthStartRequest {
  serverId: string;
  serverUrl: string;
  scopes?: string[];
  clientName?: string;
}

export interface MCPAuthStartResponse {
  state: string;
  authUrl: string;
  serverId: string;
  scopes?: string[];
  redirectUri: string;
}

export interface MCPAuthPollResponse {
  status: "pending" | "authorized" | "expired" | "error";
  serverId?: string;
  scope?: string;
  error?: string;
}

export interface MCPTokenStatus {
  hasToken: boolean;
  authType?: string;
  scope?: string;
  serverUrl?: string;
  expiresAt?: number;
  expired?: boolean;
  revoked?: boolean;
}

export const mcpAuthAPI = {
  discover(serverUrl: string): Promise<MCPAuthDiscoveryResult> {
    return requestJSON<MCPAuthDiscoveryResult>("/api/hoxi/mcp-auth/discover", {
      method: "POST",
      body: JSON.stringify({ serverUrl }),
    });
  },

  startOAuth(req: MCPAuthStartRequest): Promise<MCPAuthStartResponse> {
    return requestJSON<MCPAuthStartResponse>("/api/hoxi/mcp-auth/start", {
      method: "POST",
      body: JSON.stringify(req),
    });
  },

  pollOAuth(state: string): Promise<MCPAuthPollResponse> {
    return requestJSON<MCPAuthPollResponse>(
      `/api/hoxi/mcp-auth/poll?state=${encodeURIComponent(state)}`,
    );
  },

  async getStatus(): Promise<Record<string, MCPTokenStatus>> {
    const res = await requestJSON<{ tokens?: Record<string, MCPTokenStatus> }>(
      "/api/hoxi/mcp-auth/status",
    );
    return res?.tokens && typeof res.tokens === "object" ? res.tokens : {};
  },

  saveToken(payload: {
    serverId: string;
    serverUrl?: string;
    accessToken: string;
    scope?: string;
  }): Promise<{ saved: boolean; serverId: string }> {
    return requestJSON("/api/hoxi/mcp-auth/token", {
      method: "POST",
      body: JSON.stringify(payload),
    });
  },

  deleteToken(id: string): Promise<{ removed: boolean; serverId: string }> {
    return requestJSON(`/api/hoxi/mcp-auth/token?id=${encodeURIComponent(id)}`, {
      method: "DELETE",
    });
  },
};
