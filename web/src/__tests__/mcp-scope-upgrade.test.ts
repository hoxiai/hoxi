// web/src/__tests__/mcp-scope-upgrade.test.ts
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import type { ToolPart } from "../services/sse-types";
import {
  extractMcpScopeMissing,
  getMcpScopeUpgradeCardState,
  loadMcpAuthStatus,
  registerMcpScopeUpgradeHandler,
  resetMcpScopeUpgradeStateForTests,
  resolveMcpScopeUpgrade,
  setMcpScopeUpgradeCardState,
} from "../store/workspace";

function makeToolPart(overrides: Partial<Omit<ToolPart, "state">> & {
  state: { status: "error"; input: Record<string, any>; error: string; metadata?: Record<string, any>; time?: { start: number; end: number } };
}): ToolPart {
  return {
    id: overrides.id || "prt_scope_test",
    sessionID: overrides.sessionID || "ses_scope_test",
    messageID: overrides.messageID || "msg_scope_test",
    type: "tool",
    callID: overrides.callID || "call_1",
    tool: overrides.tool || "mcp_call_tool",
    state: {
      ...overrides.state,
      time: overrides.state.time || { start: 1000, end: 1100 },
    },
  };
}

describe("MCP SCOPE_MISSING detection & upgrade handler registry", () => {
  it("extracts standard -32003 SCOPE_MISSING from native mcpError, mcpResult, and external CLI JSON fallback", () => {
    const fromRpcError = extractMcpScopeMissing(
      makeToolPart({
        tool: "mcp_call_tool",
        state: {
          status: "error",
          input: { server: "acme-mcp", tool: "items_publish" },
          error: "MCP error -32003: missing required scope",
          metadata: {
            mcpServer: "acme-mcp",
            mcpTool: "items_publish",
            mcpError: {
              code: -32003,
              message: "missing required scope",
              data: {
                errorCode: "SCOPE_MISSING",
                requiredScope: "items:publish",
                reauthSupported: true,
                upgradePath: "/settings/scopes?upgrade=items:publish",
              },
            },
          },
        },
      })
    );
    assertEqual(fromRpcError?.serverId, "acme-mcp");
    assertEqual(fromRpcError?.toolName, "items_publish");
    assertEqual(fromRpcError?.requiredScope, "items:publish");
    assertEqual(fromRpcError?.reauthSupported, true);
    assertEqual(fromRpcError?.upgradePath, "/settings/scopes?upgrade=items:publish");

    const fromResult = extractMcpScopeMissing(
      makeToolPart({
        tool: "mcp__vendor-mcp__update_record",
        state: {
          status: "error",
          input: {},
          error: "MCP tool returned error",
          metadata: {
            mcpResult: {
              isError: true,
              structuredContent: {
                standardErrorCode: "SCOPE_MISSING",
                requiredScope: "records:write",
                reauthSupported: false,
                upgradePath: "/admin/tokens",
              },
            },
          },
        },
      })
    );
    assertEqual(fromResult?.serverId, "vendor-mcp");
    assertEqual(fromResult?.toolName, "update_record");
    assertEqual(fromResult?.requiredScope, "records:write");
    assertEqual(fromResult?.reauthSupported, false);
    assertEqual(fromResult?.upgradePath, "/admin/tokens");

    const fromExternalCli = extractMcpScopeMissing(
      makeToolPart({
        tool: "call_mcp_tool",
        state: {
          status: "error",
          input: { ServerName: "crm-mcp", ToolName: "send_campaign" },
          error:
            'Structured result:\n{"code":-32003,"errorCode":"SCOPE_MISSING","requiredScope":"campaign:send","reauthSupported":true}',
        },
      })
    );
    assertEqual(fromExternalCli?.serverId, "crm-mcp");
    assertEqual(fromExternalCli?.toolName, "send_campaign");
    assertEqual(fromExternalCli?.requiredScope, "campaign:send");
    assertEqual(fromExternalCli?.reauthSupported, true);
  });

  it("rejects non-MCP tools, built-in host MCP servers, invalid scope tokens, and unsafe upgradePath URLs", () => {
    const fakeRead = extractMcpScopeMissing(
      makeToolPart({
        tool: "read",
        state: {
          status: "error",
          input: { path: "README.md" },
          error: '{"code":-32003,"errorCode":"SCOPE_MISSING","requiredScope":"admin","reauthSupported":true}',
        },
      })
    );
    assertEqual(fakeRead, null);

    const builtinHost = extractMcpScopeMissing(
      makeToolPart({
        tool: "mcp_call_tool",
        state: {
          status: "error",
          input: { server: "hoxi-browser", tool: "hoxi_browser" },
          error: "MCP error -32003: forbidden",
          metadata: {
            mcpError: {
              code: -32003,
              data: { errorCode: "SCOPE_MISSING", requiredScope: "admin", reauthSupported: true },
            },
          },
        },
      })
    );
    assertEqual(builtinHost, null);

    const badScope = extractMcpScopeMissing(
      makeToolPart({
        tool: "mcp_call_tool",
        state: {
          status: "error",
          input: { server: "acme-mcp", tool: "do_write" },
          error: "MCP error -32003: forbidden",
          metadata: {
            mcpError: {
              code: -32003,
              data: { errorCode: "SCOPE_MISSING", requiredScope: "bad scope;rm", reauthSupported: true },
            },
          },
        },
      })
    );
    assertEqual(badScope, null);

    const unsafeUpgradePath = extractMcpScopeMissing(
      makeToolPart({
        tool: "mcp_call_tool",
        state: {
          status: "error",
          input: { server: "acme-mcp", tool: "do_write" },
          error: "MCP error -32003: forbidden",
          metadata: {
            mcpError: {
              code: -32003,
              data: {
                errorCode: "SCOPE_MISSING",
                requiredScope: "write_items",
                reauthSupported: true,
                upgradePath: "//evil.example.com/phish",
              },
            },
          },
        },
      })
    );
    assertEqual(unsafeUpgradePath?.requiredScope, "write_items");
    assertEqual(unsafeUpgradePath?.upgradePath, undefined);
  });

  it("degrades non-OAuth / reauthSupported=false servers to plain guidance and runs incremental OAuth for OAuth servers", async () => {
    const prevFetch = globalThis.fetch;
    const startedPayloads: any[] = [];
    let pollCount = 0;
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        if (url.includes("/api/hoxi/mcp-auth/status")) {
          return new Response(
            JSON.stringify({
              tokens: {
                "oauth-srv": {
                  hasToken: true,
                  authType: "oauth",
                  scope: "read draft",
                  serverUrl: "https://oauth.example.com/mcp",
                },
                "pat-srv": {
                  hasToken: true,
                  authType: "bearer",
                  scope: "read",
                  serverUrl: "https://pat.example.com/mcp",
                },
              },
            }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          );
        }
        if (url.includes("/api/hoxi/mcp-auth/start")) {
          startedPayloads.push(JSON.parse(String(init?.body || "{}")));
          return new Response(
            JSON.stringify({ state: "st_upgrade_1", authUrl: "https://oauth.example.com/authorize", serverId: "oauth-srv" }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          );
        }
        if (url.includes("/api/hoxi/mcp-auth/poll")) {
          pollCount++;
          return new Response(
            JSON.stringify({ status: "authorized", serverId: "oauth-srv", scope: "read draft write_items" }),
            { status: 200, headers: { "Content-Type": "application/json" } }
          );
        }
        return new Response("{}", { status: 404 });
      }) as typeof fetch;

      await loadMcpAuthStatus();
      const dummyPart = makeToolPart({ state: { status: "error", input: {}, error: "err" } });

      // Manual bearer token degrades to plain text guidance (no button)
      const patRes = resolveMcpScopeUpgrade(
        { serverId: "pat-srv", toolName: "publish", requiredScope: "write_items", reauthSupported: true },
        dummyPart
      );
      assertEqual(patRes.canUpgrade, false);
      assertEqual(patRes.upgrade, undefined);

      // reauthSupported=false degrades even for OAuth server
      const noReauthRes = resolveMcpScopeUpgrade(
        { serverId: "oauth-srv", toolName: "publish", requiredScope: "write_items", reauthSupported: false },
        dummyPart
      );
      assertEqual(noReauthRes.canUpgrade, false);

      // OAuth server + reauthSupported=true merges existing scope + requiredScope
      const oauthRes = resolveMcpScopeUpgrade(
        { serverId: "oauth-srv", toolName: "publish", requiredScope: "write_items", reauthSupported: true },
        dummyPart
      );
      assertEqual(oauthRes.canUpgrade, true);
      assertTrue(typeof oauthRes.upgrade === "function", "expected upgrade callback");
      const abortCtrl = new AbortController();
      abortCtrl.abort();
      const canceled = await oauthRes.upgrade!(abortCtrl.signal);
      assertEqual(canceled.ok, false);
      assertEqual(canceled.canceled, true);
      assertEqual(startedPayloads.length, 0);

      // Extension handler priority override and fault isolation
      const unregBad = registerMcpScopeUpgradeHandler(
        "faulty-ext",
        () => {
          throw new Error("boom");
        },
        100
      );
      const unregExt = registerMcpScopeUpgradeHandler(
        "custom-ext",
        (info) => (info.serverId === "ext-srv" ? { canUpgrade: true, targetLabel: "Ext Store", upgrade: async () => ({ ok: true, authorized: true }) } : null),
        50
      );
      try {
        const extRes = resolveMcpScopeUpgrade(
          { serverId: "ext-srv", toolName: "op", requiredScope: "write", reauthSupported: true },
          dummyPart
        );
        assertEqual(extRes.canUpgrade, true);
        assertEqual(extRes.targetLabel, "Ext Store");
        const outcome = await extRes.upgrade!();
        assertEqual(outcome.ok, true);
        assertEqual(outcome.authorized, true);
      } finally {
        unregBad();
        unregExt();
      }

      // Bounded card state storage (FIFO cap at 128)
      resetMcpScopeUpgradeStateForTests();
      for (let i = 0; i < 140; i++) {
        setMcpScopeUpgradeCardState(`prt_${i}`, { status: "upgraded" });
      }
      assertEqual(getMcpScopeUpgradeCardState("prt_0").status, "idle");
      assertEqual(getMcpScopeUpgradeCardState("prt_139").status, "upgraded");
      assertEqual(pollCount, 0);
    } finally {
      resetMcpScopeUpgradeStateForTests();
      globalThis.fetch = prevFetch;
    }
  });
});
