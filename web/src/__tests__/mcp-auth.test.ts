// web/src/__tests__/mcp-auth.test.ts
import {
  buildRemoteMcpServerEntry,
  deleteRemoteMcpToken,
  discoverRemoteMcpAuth,
  findMcpAuthStatus,
  loadMcpAuthStatus,
  mcpAuthStatus,
  parseCustomHeadersInput,
  pollRemoteMcpOAuth,
  saveRemoteMcpToken,
  startRemoteMcpOAuth,
} from "../store/mcp-auth";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function makeJSONResponse(body: unknown, status = 200): Response {
  return new Response(JSON.stringify(body), {
    status,
    headers: { "Content-Type": "application/json" },
  });
}

describe("remote MCP OAuth 2.1 and Scoped Bearer auth store", () => {
  it("parses custom headers and strips Authorization from plain remote MCP config", () => {
    const parsedLines = parseCustomHeadersInput("X-Tenant: team-a\nAuthorization: Bearer should-strip\nX-Env: prod");
    assertDeepEqual(parsedLines, {
      "X-Tenant": "team-a",
      Authorization: "Bearer should-strip",
      "X-Env": "prod",
    });

    const parsedJSON = parseCustomHeadersInput('{"X-Scope":"read-only"}');
    assertDeepEqual(parsedJSON, { "X-Scope": "read-only" });

    const entry = buildRemoteMcpServerEntry({
      url: "https://panel.example.com/mcp",
      headers: parsedLines,
    });
    assertDeepEqual(entry, {
      type: "remote",
      url: "https://panel.example.com/mcp",
      enabled: true,
      headers: {
        "X-Tenant": "team-a",
        "X-Env": "prod",
      },
    });
  });

  it("handles discover, OAuth 2.1 start/poll, and Bearer PAT save/status/delete over /api/hoxi/mcp-auth/*", async () => {
    const origFetch = globalThis.fetch;
    const stored = new Map<string, { hasToken: boolean; authType: string; scope?: string }>();
    const calls: Array<{ url: string; method: string; body?: Record<string, unknown> }> = [];

    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = String(input);
      const method = (init?.method || "GET").toUpperCase();
      const body =
        typeof init?.body === "string" && init.body
          ? (JSON.parse(init.body) as Record<string, unknown>)
          : undefined;
      calls.push({ url, method, body });

      if (url === "/api/hoxi/mcp-auth/discover" && method === "POST") {
        return makeJSONResponse({
          serverUrl: body?.serverUrl,
          resource: body?.serverUrl,
          authorizationEndpoint: "https://panel.example.com/oauth/authorize",
          tokenEndpoint: "https://panel.example.com/oauth/token",
          scopesSupported: ["gopanel:read", "gopanel:pipeline:run"],
          pkceSupported: true,
          oauthSupported: true,
        });
      }
      if (url === "/api/hoxi/mcp-auth/start" && method === "POST") {
        return makeJSONResponse({
          state: "st_mcp_1",
          authUrl: "https://panel.example.com/oauth/authorize?state=st_mcp_1",
          serverId: body?.serverId,
          redirectUri: "http://127.0.0.1:41000/callback",
        });
      }
      if (url === "/api/hoxi/mcp-auth/poll?state=st_mcp_1" && method === "GET") {
        stored.set("gopanel", { hasToken: true, authType: "oauth", scope: "gopanel:read" });
        return makeJSONResponse({ status: "authorized", serverId: "gopanel", scope: "gopanel:read" });
      }
      if (url === "/api/hoxi/mcp-auth/token" && method === "POST") {
        const sid = String(body?.serverId ?? "");
        stored.set(sid, { hasToken: true, authType: "bearer", scope: String(body?.scope ?? "") });
        return makeJSONResponse({ saved: true, serverId: sid });
      }
      if (url === "/api/hoxi/mcp-auth/status" && method === "GET") {
        return makeJSONResponse({ tokens: Object.fromEntries(stored.entries()) });
      }
      if (url.startsWith("/api/hoxi/mcp-auth/token?id=") && method === "DELETE") {
        const sid = decodeURIComponent(url.split("?id=")[1] || "");
        stored.delete(sid);
        return makeJSONResponse({ removed: true, serverId: sid });
      }
      return makeJSONResponse({ error: "not found" }, 404);
    }) as typeof fetch;

    try {
      const disc = await discoverRemoteMcpAuth("https://panel.example.com/mcp");
      assertEqual(disc.oauthSupported, true);
      assertEqual(disc.pkceSupported, true);

      const started = await startRemoteMcpOAuth({
        serverId: "gopanel",
        serverUrl: "https://panel.example.com/mcp",
      });
      assertEqual(started.state, "st_mcp_1");

      const polled = await pollRemoteMcpOAuth("st_mcp_1");
      assertEqual(polled.status, "authorized");
      await loadMcpAuthStatus();
      assertEqual(mcpAuthStatus()["gopanel"]?.authType, "oauth");

      await saveRemoteMcpToken({
        serverId: "GoPanel-Prod",
        serverUrl: "https://panel.example.com/mcp",
        accessToken: "gp_mcp_case_secret",
        scope: "gopanel:read",
      });
      assertEqual(findMcpAuthStatus("gopanel-prod")?.hasToken, true);
      assertEqual(findMcpAuthStatus("GOPANEL-PROD")?.authType, "bearer");

      await deleteRemoteMcpToken("gopanel-prod");
      assertEqual(Boolean(findMcpAuthStatus("GoPanel-Prod")), false);
      assertTrue(calls.some((c) => c.url === "/api/hoxi/mcp-auth/start"));
    } finally {
      globalThis.fetch = origFetch;
      stored.clear();
    }
  });
});
