import { computerAPI, type ComputerGrant } from "../services/computer";
import { getGatewayToken, setGatewayToken } from "../services/http";
import { hoxiAPI } from "../services/api";
import type { PermissionRequest } from "../services/sse-types";
import {
  approveComputerContinuousInput, computerProjectName, computerSessionTitle,
  primaryComputerGrant, resolveElementWindowBounds,
} from "../store/computer";
import { extractDescription, isComputerTool, kiloToolIconName } from "../components/timeline/tool-card-helpers";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

describe("desktop computer transport", () => {
  it("uses the actual input owner and strips generated worktree names on both platforms", () => {
    const grant: ComputerGrant = {
      scope: { sessionID: "ses_bg", directory: "/projects/shop/.hoxi/worktrees/opaque" },
      active: true, paused: false,
      app: { id: "1", pid: 1, name: "Editor", bundleID: "test", path: "/Editor", started: "1", blocked: false },
    };
    assertEqual(computerProjectName(grant), "shop");
    assertEqual(computerSessionTitle(grant), "ses_bg");
    grant.scope.directory = "C:\\code\\beta\\.hoxi\\worktrees\\opaque";
    assertEqual(computerProjectName(grant), "beta");
    const owner = { ...grant, primary: true, projectName: "Catalog", sessionTitle: "Audit" };
    assertEqual(computerProjectName(owner), "Catalog");
    assertEqual(computerSessionTitle(owner), "Audit");
    assertEqual(primaryComputerGrant([grant, owner]), owner);
    assertEqual(primaryComputerGrant([{ ...grant, paused: true }, grant]), grant);
  });

  it("keeps app grants and observations within the selected chat and worktree", async () => {
    const previous = { fetch: globalThis.fetch, token: getGatewayToken() };
    const calls: Array<{ url: URL; init: RequestInit }> = [];
    const scope = { sessionID: "ses_computer", directory: "/repo/.hoxi/worktrees/\u4e2d\u6587 space" };
    const signal = new AbortController().signal;
    setGatewayToken("ui-token");
    globalThis.fetch = (async (url, init) => {
      calls.push({ url: new URL(String(url), "http://127.0.0.1"), init: init || {} });
      return Response.json({ grant: null });
    }) as typeof fetch;
    try {
      await computerAPI.grant(scope, "app-one", "zh-CN", signal);
      await computerAPI.observe(scope, "window-one", signal);
      await computerAPI.observe(scope, "window-one", signal, false);
      await computerAPI.pause(scope, true, signal);
      await computerAPI.setAutoApprove(scope, true, signal);
      await computerAPI.setAutoApprove(scope, true, signal, "app-one");
      await computerAPI.setExecutionMode(scope, "background", signal);
      await computerAPI.setYieldToUser(scope, false, signal);
      await computerAPI.revoke(scope, signal);
      for (const call of calls) {
        assertEqual(call.url.searchParams.get("sessionID"), scope.sessionID);
        assertEqual(call.url.searchParams.get("directory"), scope.directory);
        assertEqual(call.init.signal, signal);
        assertEqual(call.init.cache, "no-store");
        const headers = call.init.headers as Record<string, string>;
        assertEqual(headers["X-Hoxi-Computer"], "true");
        assertEqual(headers["X-Hoxi-Token"], "ui-token");
        assertEqual(headers.Authorization, undefined);
      }
      assertDeepEqual(JSON.parse(calls[0].init.body as string), { appID: "app-one", locale: "zh-CN" });
      assertDeepEqual(JSON.parse(calls[1].init.body as string), { action: "screenshot", windowID: "window-one" });
      assertDeepEqual(JSON.parse(calls[2].init.body as string), { action: "state", windowID: "window-one" });
      assertDeepEqual(JSON.parse(calls[3].init.body as string), { paused: true });
      assertDeepEqual(JSON.parse(calls[4].init.body as string), { autoApprove: true });
      assertDeepEqual(JSON.parse(calls[5].init.body as string), { autoApprove: true, appID: "app-one" });
      assertDeepEqual(JSON.parse(calls[6].init.body as string), { executionMode: "background" });
      assertDeepEqual(JSON.parse(calls[7].init.body as string), { yieldToUser: false });
      await computerAPI.active(signal);
      assertEqual(calls[9].url.pathname, "/api/hoxi/computer/active");
      assertEqual(calls[9].url.search, "");
      await computerAPI.stop(signal);
      assertEqual(calls[10].url.pathname, "/api/hoxi/computer/stop");
      assertEqual(calls[10].url.search, "");
      await computerAPI.requestPermission("reset", signal);
      assertEqual(calls[11].url.pathname, "/api/hoxi/computer/permissions");
      assertDeepEqual(JSON.parse(calls[11].init.body as string), { permission: "reset" });
      await computerAPI.requestPermission("reveal", signal);
      assertDeepEqual(JSON.parse(calls[12].init.body as string), { permission: "reveal" });
      await computerAPI.setBackgroundOnly(true, signal);
      assertEqual(calls[13].url.pathname, "/api/hoxi/computer/background-only");
      assertEqual(calls[13].url.search, "");
      assertDeepEqual(JSON.parse(calls[13].init.body as string), { enabled: true });
      await computerAPI.setExecutionMode(scope, "background", signal, "app-one");
      assertDeepEqual(JSON.parse(calls[14].init.body as string), { executionMode: "background", appID: "app-one" });
      await computerAPI.grounding(signal);
      assertEqual(calls[15].url.pathname, "/api/hoxi/computer/grounding");
      assertEqual(calls[15].init.method, "GET");
      await computerAPI.setGrounding({ enabled: true, providerID: "dashscope", modelID: "qwen2.5-vl-72b", refine: true }, signal);
      assertEqual(calls[16].url.pathname, "/api/hoxi/computer/grounding");
      assertEqual(calls[16].init.method, "PUT");
      assertDeepEqual(JSON.parse(calls[16].init.body as string), { enabled: true, providerID: "dashscope", modelID: "qwen2.5-vl-72b", refine: true });
      await computerAPI.virtualDesktopStatus(signal, scope);
      assertEqual(calls[17].url.pathname, "/api/hoxi/computer/virtual-desktop");
      assertEqual(calls[17].init.method, "GET");
      await computerAPI.startVirtualDesktop(scope, { mountWorkspace: true, workspaceReadOnly: true, autoApprove: true }, signal);
      assertEqual(calls[18].url.pathname, "/api/hoxi/computer/virtual-desktop");
      assertEqual(calls[18].init.method, "POST");
      assertDeepEqual(JSON.parse(calls[18].init.body as string), { action: "start", mountWorkspace: true, workspaceReadOnly: true, autoApprove: true });
      await computerAPI.stopVirtualDesktop(scope, signal);
      assertDeepEqual(JSON.parse(calls[19].init.body as string), { action: "stop" });
      await computerAPI.pause(scope, false, signal, "app-one");
      assertDeepEqual(JSON.parse(calls[20].init.body as string), { paused: false, appID: "app-one" });
      assertTrue(!("input" in computerAPI), "UI must not expose an input bypass");
    } finally { globalThis.fetch = previous.fetch; setGatewayToken(previous.token); }
  });

  it("propagates native consent cancellation and system permission errors", async () => {
    const previous = globalThis.fetch;
    globalThis.fetch = (async () => new Response('{"error":"app_permission_not_granted"}', { status: 403 })) as typeof fetch;
    let error: unknown;
    try {
      await computerAPI.grant({ sessionID: "ses_one", directory: "/repo" }, "one", "en-US", new AbortController().signal);
    } catch (err) { error = err; }
    finally { globalThis.fetch = previous; }
    assertTrue(error instanceof Error && error.message.includes("app_permission_not_granted"));
  });

  it("enables continuous input for the matching app before replying once, and fails closed on mismatch", async () => {
    const previousFetch = globalThis.fetch;
    const origReply = hoxiAPI.replyPermission;
    const origAudit = hoxiAPI.listApprovalAudit;
    const steps: string[] = [];
    const req: PermissionRequest = {
      id: "per_rnr_comp_1",
      sessionID: "ses_comp",
      directory: "/repo",
      permission: "hoxi_computer",
      patterns: ['Fixture {"action":"click"}'],
      always: [],
      metadata: { tool: "hoxi_computer", app: "Fixture", appID: "1:1", destructive: true },
    };
    hoxiAPI.replyPermission = async (id, mode, dir) => {
      steps.push(`reply:${id}:${mode}:${dir}`);
    };
    hoxiAPI.listApprovalAudit = async () => [];
    try {
      globalThis.fetch = (async (url, init) => {
        const parsed = new URL(String(url), "http://127.0.0.1");
        steps.push(`fetch:${parsed.pathname}:${parsed.searchParams.get("sessionID")}:${parsed.searchParams.get("directory")}:${init?.body}`);
        return Response.json({
          grant: { app: { id: "1:1", pid: 1, name: "Fixture", bundleID: "test.fixture", path: "/fixture", started: "1", blocked: false }, scope: { sessionID: "ses_comp", directory: "/repo" }, paused: false, active: true, autoApprove: true },
        });
      }) as typeof fetch;
      await approveComputerContinuousInput(req);
      assertDeepEqual(steps, [
        'fetch:/api/hoxi/computer/pause:ses_comp:/repo:{"autoApprove":true,"appID":"1:1"}',
        "reply:per_rnr_comp_1:once:/repo",
      ]);

      // Rejecting /pause (e.g. app switched, paused, or unattended mode) must NOT reply once.
      steps.length = 0;
      globalThis.fetch = (async () => new Response('{"error":"app_grant_changed_or_paused"}', { status: 409 })) as typeof fetch;
      let err: unknown;
      try {
        await approveComputerContinuousInput(req);
      } catch (e) {
        err = e;
      }
      assertTrue(err instanceof Error && err.message.includes("app_grant_changed_or_paused"));
      assertDeepEqual(steps, []);
    } finally {
      globalThis.fetch = previousFetch;
      hoxiAPI.replyPermission = origReply;
      hoxiAPI.listApprovalAudit = origAudit;
    }
  });

  it("computes window-relative element bounds and formats hoxi_computer tool descriptions", () => {
    const wb = resolveElementWindowBounds(
      { id: 2, windowID: "window-one", role: "AXButton", name: "Run", bounds: { x: 250, y: 180, width: 80, height: 32 } },
      { x: 100, y: 80, width: 800, height: 600 }
    );
    assertDeepEqual(wb, { x: 150, y: 100, width: 80, height: 32 });

    assertTrue(isComputerTool("hoxi_computer"));
    assertEqual(kiloToolIconName("hoxi_computer"), "window-cursor");
    assertEqual(
      extractDescription({
        id: "p1",
        sessionID: "s1",
        messageID: "m1",
        type: "tool",
        tool: "hoxi_computer",
        callID: "c1",
        state: { status: "running", input: { action: "click", elementID: 2, clickCount: 2 }, time: { start: 1 } },
      }),
      "click ×2 #2"
    );
    assertEqual(
      extractDescription({
        id: "p2",
        sessionID: "s1",
        messageID: "m1",
        type: "tool",
        tool: "hoxi_computer",
        callID: "c2",
        state: { status: "running", input: { action: "type", elementID: 1, text: "hello world", key: "Enter" }, time: { start: 1 } },
      }),
      'type #1 "hello world" + Enter'
    );
    assertEqual(
      extractDescription({
        id: "p3",
        sessionID: "s1",
        messageID: "m1",
        type: "tool",
        tool: "hoxi_computer",
        callID: "c3",
        state: { status: "running", input: { action: "wait", seconds: 15, screenshot: true }, time: { start: 1 } },
      }),
      "wait 15s + screenshot"
    );
  });

  it("reads and watches Dock unread badges via /api/hoxi/computer/badges{,/watch}", async () => {
    const origFetch = globalThis.fetch;
    const calls: Array<{ url: string; headers: Record<string, string> }> = [];
    try {
      globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
        const url = String(input);
        const headers = (init?.headers ?? {}) as Record<string, string>;
        calls.push({ url, headers });
        if (url.includes("/api/hoxi/computer/badges/watch")) {
          const encoder = new TextEncoder();
          const stream = new ReadableStream({
            start(controller) {
              controller.enqueue(
                encoder.encode(
                  'event: snapshot\ndata: {"badges":[{"appID":"1:1","pid":1,"name":"WeChat","bundleID":"com.tencent.xinWeChat","badge":"2"}]}\n\n' +
                    'event: badge\ndata: {"appID":"1:1","pid":1,"name":"WeChat","bundleID":"com.tencent.xinWeChat","previousBadge":"2","badge":"3","changedAt":1735470000000}\n\n'
                )
              );
              controller.close();
            },
          });
          return new Response(stream, { status: 200, headers: { "Content-Type": "text/event-stream" } });
        }
        return Response.json({
          badges: [{ appID: "1:1", pid: 1, name: "WeChat", bundleID: "com.tencent.xinWeChat", badge: "2" }],
        });
      }) as typeof fetch;

      const ac = new AbortController();
      const snap = await computerAPI.badges(ac.signal, "com.tencent.xinWeChat");
      assertEqual(snap.badges.length, 1);
      assertEqual(snap.badges[0]?.badge, "2");
      assertTrue(calls[0]?.url.includes("/api/hoxi/computer/badges?app=com.tencent.xinWeChat"), "expected app filter query");

      const seenSnapshots: number[] = [];
      const seenChanges: string[] = [];
      const controller = new AbortController();
      await computerAPI.watchBadges(
        { app: "com.tencent.xinWeChat", intervalMs: 1500 },
        {
          onSnapshot: (badges) => seenSnapshots.push(badges.length),
          onChange: (ev) => seenChanges.push(`${ev.previousBadge}->${ev.badge}`),
        },
        controller.signal
      );
      assertEqual(seenSnapshots.length, 1);
      assertEqual(seenSnapshots[0], 1);
      assertEqual(seenChanges.length, 1);
      assertEqual(seenChanges[0], "2->3");
      assertTrue(calls[1]?.url.includes("intervalMs=1500"), "expected intervalMs query");
    } finally {
      globalThis.fetch = origFetch;
    }
  });
});
