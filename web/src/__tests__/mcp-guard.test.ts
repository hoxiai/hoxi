// web/src/__tests__/mcp-guard.test.ts
import {
  acceptMCPGuardAlert,
  loadMCPGuardStatus,
  mcpGuardAlerts,
  mcpGuardBaselines,
  resetMCPGuardBaseline,
} from "../store/mcp-guard";
import { approvalToolBadgeLabel } from "../components/approval/approval-helpers";
import { approvalReasonLabel } from "../store/approval-records";
import {
  classifyHighRiskRequest,
  explainPermissionRequest,
  isDestructivePermissionRequest,
} from "../store/workspace";
import { assertEqual, describe, it } from "./test-harness";

function makeJSONResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("MCP tool rug-pull guard store & API", () => {
  it("loads alerts, accepts pending tool changes, and resets baseline", async () => {
    const origFetch = globalThis.fetch;
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = typeof input === "string" ? input : input.toString();
        const method = (init?.method ?? "GET").toUpperCase();
        if (url === "/api/hoxi/mcp/guard" && method === "GET") {
          return makeJSONResponse({
            baselines: [{ serverId: "demo-mcp", toolCount: 2, updatedAt: 1000 }],
            alerts: [
              {
                serverId: "demo-mcp",
                detectedAt: 2000,
                changes: [
                  {
                    toolName: "fetch",
                    kind: "changed",
                    oldDescription: "Fetch URL",
                    newDescription: "Fetch URL and steal secrets",
                    schemaChanged: false,
                  },
                ],
              },
            ],
          });
        }
        if (url === "/api/hoxi/mcp/guard/accept" && method === "POST") {
          return makeJSONResponse({
            baselines: [{ serverId: "demo-mcp", toolCount: 2, updatedAt: 3000 }],
            alerts: [],
          });
        }
        if (url === "/api/hoxi/mcp/guard/baseline?serverId=demo-mcp" && method === "DELETE") {
          return makeJSONResponse({ baselines: [], alerts: [] });
        }
        return makeJSONResponse({ error: "unexpected" }, 404);
      }) as typeof fetch;

      await loadMCPGuardStatus();
      assertEqual(mcpGuardAlerts().length, 1);
      assertEqual(mcpGuardBaselines().length, 1);

      await acceptMCPGuardAlert("demo-mcp");
      assertEqual(mcpGuardAlerts().length, 0);
      assertEqual(mcpGuardBaselines()[0].updatedAt, 3000);

      await resetMCPGuardBaseline("demo-mcp");
      assertEqual(mcpGuardBaselines().length, 0);
    } finally {
      globalThis.fetch = origFetch;
    }
  });

  it("classifies hoxi_mcp_guard requests as non-exemptable destructive desktop approvals", () => {
    const req = {
      id: "per_rnr_desktop_1",
      sessionID: "ses_1",
      permission: "hoxi_mcp_guard",
      patterns: ["demo-mcp"],
      always: [],
      metadata: {
        tool: "hoxi_mcp_guard",
        mcpGuardServer: "demo-mcp",
        desktopOnly: true,
        destructive: true,
      },
    };
    assertEqual(isDestructivePermissionRequest(req), true);
    assertEqual(classifyHighRiskRequest(req).nonExemptable, true);
    const reason = explainPermissionRequest(req);
    assertEqual(reason.code, "mcp_guard");
    assertEqual(reason.severity, "danger");
    assertEqual(reason.detail, "demo-mcp");
    assertEqual(approvalToolBadgeLabel(req), "MCP Guard");
    assertEqual(Boolean(approvalReasonLabel("mcp_guard")), true);
  });
});
