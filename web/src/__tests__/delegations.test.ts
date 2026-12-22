// web/src/__tests__/delegations.test.ts
import {
  availableDelegationTargets,
  bringDelegationResultBack,
  canDelegateFromSession,
  clearPendingDeepLink,
  delegationBlockReason,
  effectiveDelegationStatus,
  flushPendingDelegationComposerFill,
  forgetSessionDelegations,
  formatDelegationResultForComposer,
  getSessionDelegations,
  handleDelegationUpdatedEvent,
  loadSessionDelegations,
  openSessionDeepLink,
  resetDelegationStoreForTests,
  setWorkspace,
  submitCrossWorkspaceDelegation,
  unlinkDelegation,
  updateAppSetting,
  workspace,
  type DelegationItem,
} from "../store/workspace";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

function makeWorkspace(id: string, name: string, path: string, extra: Record<string, unknown> = {}) {
  return {
    id,
    name,
    color: "#5EA0F7",
    folders: [{ id: `fld_${id}`, path, isPrimary: true, position: 0 }],
    ...extra,
  } as any;
}

function makeDelegation(overrides: Partial<DelegationItem> = {}): DelegationItem {
  return {
    id: "del_test1234",
    sourceSessionID: "ses_a1",
    sourceProjectID: "ws_a",
    sourceWorkspaceName: "Hoxi",
    sourceWorkspaceColor: "#5EA0F7",
    sourceDirectory: "/repo/hoxi",
    sourceSessionTitle: "Design tunnel header",
    targetSessionID: "ses_b1",
    targetProjectID: "ws_b",
    targetWorkspaceName: "GoPanel",
    targetWorkspaceColor: "#34D399",
    targetDirectory: "/repo/gopanel",
    targetSessionTitle: "Forward X-Hoxi-Trace",
    title: "Forward X-Hoxi-Trace",
    prompt: "Add header forwarding in proxy.go",
    sandboxMode: "worktree",
    status: "running",
    createdAt: 1000,
    updatedAt: 1000,
    ...overrides,
  };
}

describe("cross-workspace delegations store", () => {
  const originalFetch = globalThis.fetch;

  const setupBaseState = () => {
    resetDelegationStoreForTests();
    setWorkspace("rootDir", "/repo/hoxi");
    setWorkspace("activeProjectID", "ws_a");
    setWorkspace("activeSessionID", "ses_a1");
    updateAppSetting("approvalMode", "smart");
    setWorkspace("statusBySession", {});
    setWorkspace("savedWorkspaces", [
      makeWorkspace("ws_a", "Hoxi", "/repo/hoxi"),
      makeWorkspace("ws_b", "GoPanel", "/repo/gopanel", { color: "#34D399" }),
      makeWorkspace("ws_hidden", "Hidden", "/repo/hidden", { hidden: true }),
      makeWorkspace("ws_arch", "Archived", "/repo/archived", { archived: true }),
      makeWorkspace("ws_work", "Work", "/Users/dev/.hoxi/workspaces/default", { surface: "work" }),
    ]);
    setWorkspace("sessions", [
      {
        id: "ses_a1",
        projectID: "ws_a",
        directory: "/repo/hoxi",
        title: "Design tunnel header",
        time: { created: 100, updated: 100 },
      },
      {
        id: "ses_sub",
        projectID: "ws_a",
        parentID: "ses_a1",
        directory: "/repo/hoxi",
        title: "Subagent",
        time: { created: 101, updated: 101 },
      },
      {
        id: "ses_scoped",
        projectID: "ws_a",
        directory: "/repo/hoxi",
        title: "Scoped",
        writablePaths: ["main.go"],
        time: { created: 102, updated: 102 },
      },
    ]);
  };

  it("filters target workspaces to visible, non-archived, distinct code workspaces", () => {
    setupBaseState();
    const targets = availableDelegationTargets("ses_a1");
    assertEqual(targets.length, 1);
    assertEqual(targets[0].id, "ws_b");
    assertEqual(delegationBlockReason("ses_a1"), null);
    assertTrue(canDelegateFromSession("ses_a1"));
  });

  it("enforces unattended, restricted/subagent, and depth-1 block reasons", async () => {
    setupBaseState();
    assertEqual(delegationBlockReason("ses_sub"), "restricted");
    assertEqual(delegationBlockReason("ses_scoped"), "restricted");

    updateAppSetting("approvalMode", "unattended");
    assertEqual(delegationBlockReason("ses_a1"), "unattended");
    updateAppSetting("approvalMode", "smart");

    // Seed an incoming delegation on ses_b1 to verify depth-1 guard.
    globalThis.fetch = (async () =>
      new Response(
        JSON.stringify({
          sessionID: "ses_b1",
          incoming: makeDelegation(),
          outgoing: [],
        }),
        { status: 200, headers: { "Content-Type": "application/json" } }
      )) as typeof fetch;
    try {
      setWorkspace("sessions", (prev) => [
        ...prev,
        {
          id: "ses_b1",
          projectID: "ws_b",
          directory: "/repo/gopanel",
          title: "Forward X-Hoxi-Trace",
          time: { created: 200, updated: 200 },
        },
      ]);
      await loadSessionDelegations("ses_b1", { force: true });
      assertEqual(delegationBlockReason("ses_b1"), "nested");
      assertEqual(canDelegateFromSession("ses_b1"), false);
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  it("never marks a result sent when its source disappears before delivery", async () => {
    setupBaseState();
    setWorkspace("bootstrappingSessions", false);
    const item = makeDelegation({ status: "completed", resultSummary: "done" });
    let requests = 0;
    globalThis.fetch = async () => {
      requests++;
      return Response.json(item);
    };
    try {
      const pending = bringDelegationResultBack(item);
      setWorkspace("sessions", []);
      let appended = false;
      flushPendingDelegationComposerFill(() => { appended = true; });
      forgetSessionDelegations(item.sourceSessionID);
      await pending;
      assertEqual(appended, false);
      assertEqual(requests, 0);
    } finally {
      globalThis.fetch = originalFetch;
      resetDelegationStoreForTests();
    }
  });

  it("creates, updates via SSE, derives live status, formats composer summary, unlinks, and cleans up", async () => {
    setupBaseState();
    const createdItem = makeDelegation();
    const calls: string[] = [];

    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input.toString();
      const method = (init?.method || "GET").toUpperCase();
      calls.push(`${method} ${url}`);
      if (method === "POST" && url === "/api/hoxi/delegations") {
        return new Response(JSON.stringify(createdItem), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      if (method === "GET" && url.includes("/api/hoxi/delegations?session=ses_a1")) {
        return new Response(
          JSON.stringify({
            sessionID: "ses_a1",
            incoming: null,
            outgoing: [
              {
                ...createdItem,
                status: "completed",
                resultSummary: "Forwarded X-Hoxi-Trace and added tests.",
              },
            ],
          }),
          { status: 200, headers: { "Content-Type": "application/json" } }
        );
      }
      if (method === "DELETE" && url.endsWith(`/api/hoxi/delegations/${createdItem.id}`)) {
        return new Response(JSON.stringify({ deleted: true, id: createdItem.id }), {
          status: 200,
          headers: { "Content-Type": "application/json" },
        });
      }
      return new Response("{}", { status: 404 });
    }) as typeof fetch;

    try {
      const created = await submitCrossWorkspaceDelegation({
        sourceSessionID: "ses_a1",
        targetProjectID: "ws_b",
        prompt: "Add header forwarding in proxy.go",
      });
      assertEqual(created.id, createdItem.id);
      assertEqual(getSessionDelegations("ses_a1")?.outgoing.length, 1);
      assertEqual(getSessionDelegations("ses_b1")?.incoming?.id, createdItem.id);

      // Live pending approval takes priority over running status.
      assertEqual(
        effectiveDelegationStatus(created, new Set(["ses_b1"])),
        "approval"
      );

      // SSE update triggers active session reload and invalidates non-active cache.
      handleDelegationUpdatedEvent({
        delegationID: createdItem.id,
        sourceSessionID: "ses_a1",
        targetSessionID: "ses_b1",
        status: "completed",
      });
      await new Promise((r) => setTimeout(r, 10));
      const refreshed = getSessionDelegations("ses_a1")?.outgoing[0];
      assertEqual(refreshed?.status, "completed");
      assertTrue(Boolean(refreshed?.resultSummary?.includes("X-Hoxi-Trace")));
      assertEqual(getSessionDelegations("ses_b1"), undefined);

      const formatted = formatDelegationResultForComposer(refreshed!);
      assertTrue(formatted.includes("GoPanel"));
      assertTrue(formatted.includes("Forwarded X-Hoxi-Trace"));

      const liveOverride = formatDelegationResultForComposer(refreshed!, "Updated turn 2 reply");
      assertTrue(liveOverride.includes("Updated turn 2 reply"));
      assertEqual(liveOverride.includes("Forwarded X-Hoxi-Trace"), false);

      await unlinkDelegation(refreshed!);
      assertEqual(getSessionDelegations("ses_a1")?.outgoing.length, 0);

      forgetSessionDelegations("ses_a1");
      assertEqual(getSessionDelegations("ses_a1"), undefined);
    } finally {
      globalThis.fetch = originalFetch;
    }
  });

  it("blocks sessions with deniedTools and cancels pending return fill on redirect", async () => {
    setupBaseState();
    setWorkspace("sessions", [
      {
        id: "ses_denied",
        title: "Restricted tools",
        directory: "/ws/hoxi",
        projectID: "ws_a",
        deniedTools: ["bash"],
        time: { created: 1, updated: 1 },
      },
    ]);
    assertEqual(delegationBlockReason("ses_denied"), "restricted");

    setupBaseState();
    setWorkspace("bootstrappingSessions", false);
    const item = makeDelegation({ status: "completed", resultSummary: "done" });
    let markSentBackRequests = 0;
    globalThis.fetch = (async (input: RequestInfo | URL) => {
      const url = typeof input === "string" ? input : input.toString();
      if (url.includes("mark-sent-back")) markSentBackRequests++;
      return Response.json(item);
    }) as typeof fetch;
    try {
      const pending = bringDelegationResultBack(item);
      openSessionDeepLink({ sessionID: "ses_other_target", directory: "/ws/hoxi" });
      await pending;
      assertEqual(markSentBackRequests, 0);
    } finally {
      clearPendingDeepLink();
      globalThis.fetch = originalFetch;
      resetDelegationStoreForTests();
    }
  });
});
