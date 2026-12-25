import { hoxiAPI } from "../services/api";
import {
  appendTaskToRunningSession,
  canAppendInTurn,
  findAppendableSessionConvoyPlan,
  forgetPromptQueueState,
  forgetSessionConvoyPlans,
  isConvoyPlanAppendable,
  recordSessionConvoyPlan,
  setWorkspace,
  spawnBackgroundSubtask,
  workspace,
  type ConvoyPlan,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function makePlan(overrides: Partial<ConvoyPlan> = {}): ConvoyPlan {
  return {
    id: overrides.id ?? "plan_active_1",
    parentSessionID: overrides.parentSessionID ?? "ses_append_parent",
    title: overrides.title ?? "Active convoy",
    directory: overrides.directory ?? "/repo",
    mode: overrides.mode ?? "build",
    concurrency: overrides.concurrency ?? 1,
    isolated: overrides.isolated ?? true,
    autoFinalize: overrides.autoFinalize ?? true,
    autoMerge: overrides.autoMerge ?? true,
    status: overrides.status ?? "running",
    finalizeStatus: overrides.finalizeStatus ?? "",
    tasks: overrides.tasks ?? [{ id: "subtask-1", prompt: "first", status: "running" }],
    createdAt: overrides.createdAt ?? 1000,
    updatedAt: overrides.updatedAt ?? 1000,
    ...overrides,
  };
}

describe("In-task non-interrupting task append & dynamic Convoy reuse", () => {
  it("classifies Convoy plan appendability accurately", () => {
    assertEqual(isConvoyPlanAppendable(makePlan({ status: "running" })), true);
    assertEqual(
      isConvoyPlanAppendable(makePlan({ status: "succeeded", finalizeStatus: "pending" })),
      true
    );
    assertEqual(
      isConvoyPlanAppendable(makePlan({ status: "succeeded", finalizeStatus: "dispatched" })),
      false
    );
    assertEqual(
      isConvoyPlanAppendable(makePlan({ status: "running", mergedAt: 12345 })),
      false
    );
    assertEqual(
      isConvoyPlanAppendable(makePlan({ status: "cancelled" })),
      false
    );
    const fullTasks = Array.from({ length: 20 }, (_, i) => ({
      id: `t${i + 1}`,
      prompt: "p",
      status: "queued" as const,
    }));
    assertEqual(
      isConvoyPlanAppendable(makePlan({ status: "running", tasks: fullTasks })),
      false
    );
  });

  it("appends into an active session Convoy plan and falls back to create on 409", async () => {
    const sid = "ses_dynamic_convoy_append";
    forgetSessionConvoyPlans(sid);
    recordSessionConvoyPlan(
      sid,
      makePlan({
        id: "plan_live_42",
        parentSessionID: sid,
        directory: "/repo",
        concurrency: 1,
        status: "running",
      })
    );
    assertEqual(findAppendableSessionConvoyPlan(sid, "/repo")?.id, "plan_live_42");

    const originalFetch = globalThis.fetch;
    const requests: Array<{ url: string; body: Record<string, unknown> }> = [];
    let failAppendWith409 = false;

    globalThis.fetch = (async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = typeof input === "string" ? input : input instanceof URL ? input.href : input.url;
      const body = init?.body && typeof init.body === "string" ? JSON.parse(init.body) : {};
      requests.push({ url, body });

      if (url.endsWith("/plans/plan_live_42/tasks")) {
        if (failAppendWith409) {
          return new Response(JSON.stringify({ error: "incompatible isolation" }), {
            status: 409,
            headers: { "Content-Type": "application/json" },
          });
        }
        return Response.json(
          makePlan({
            id: "plan_live_42",
            parentSessionID: sid,
            directory: "/repo",
            concurrency: 3,
            status: "running",
            updatedAt: 2000,
            tasks: [
              { id: "subtask-1", prompt: "first", status: "running" },
              { id: "subtask-2", prompt: "add unit tests", status: "queued", dependsOn: ["subtask-1"] },
            ],
          })
        );
      }

      return Response.json(
        makePlan({
          id: "plan_fresh_fallback",
          parentSessionID: sid,
          directory: "/repo",
          concurrency: 3,
          status: "running",
          updatedAt: 3000,
          tasks: [{ id: "subtask-1", prompt: "nested repo task", status: "queued" }],
        })
      );
    }) as typeof fetch;

    try {
      const appended = await spawnBackgroundSubtask("add unit tests", sid, "/repo", null, {
        dependsOn: ["subtask-1"],
      });
      assertEqual(appended.id, "plan_live_42");
      assertEqual(appended.tasks.length, 2);
      assertTrue(
        requests[0].url.endsWith("/api/hoxi/orchestration/plans/plan_live_42/tasks"),
        `expected append endpoint, got ${requests[0].url}`
      );
      assertEqual(requests[0].body.concurrency, 3);
      assertDeepEqual((requests[0].body.tasks as Array<Record<string, unknown>>)[0].dependsOn, [
        "subtask-1",
      ]);

      // On 409 Conflict (e.g. plan settled or nested repo isolation mismatch), fall back to create.
      failAppendWith409 = true;
      const fallback = await spawnBackgroundSubtask("nested repo task", sid, "/repo");
      assertEqual(fallback.id, "plan_fresh_fallback");
      assertTrue(
        requests[requests.length - 1].url.endsWith("/api/hoxi/orchestration/plans"),
        "expected fallback to createConvoyPlan on 409"
      );
      assertEqual(requests[requests.length - 1].body.concurrency, 3);
    } finally {
      globalThis.fetch = originalFetch;
      forgetSessionConvoyPlans(sid);
    }
  });

  it("gates step-boundary append to Native runtime and dispatches steerMode=append without interrupting", async () => {
    const nativeID = "ses_native_append";
    const claudeID = "ses_claude_append";
    const prevRootDir = workspace.rootDir;
    const prevSessions = workspace.sessions;
    const prevProviders = workspace.providers;
    const prevSendPromptAsync = hoxiAPI.sendPromptAsync;
    const sentCalls: Array<{ sessionID: string; text: string; options: Record<string, unknown> }> = [];

    setWorkspace({
      rootDir: "/repo",
      providers: [
        {
          id: "openai",
          name: "OpenAI",
          models: { "gpt-5": { id: "gpt-5", name: "GPT-5" } },
        },
        {
          id: "claude-code",
          name: "Claude Code",
          source: "runner",
          models: { sonnet: { id: "sonnet", name: "Sonnet" } },
        },
      ],
      sessions: [
        ...prevSessions,
        { id: nativeID, title: "Native", directory: "/repo", runtime: "native", time: { created: 1, updated: 1 } },
        { id: claudeID, title: "Claude", directory: "/repo", runtime: "claude-code", time: { created: 1, updated: 1 } },
      ],
    });
    setWorkspace("aiBySession", nativeID, {
      model: { providerID: "openai", modelID: "gpt-5" },
      agent: "build",
      effort: "",
    });
    setWorkspace("aiBySession", claudeID, {
      model: { providerID: "claude-code", modelID: "sonnet" },
      agent: "build",
      effort: "",
    });
    setWorkspace("statusBySession", nativeID, { type: "busy" });
    setWorkspace("statusBySession", claudeID, { type: "busy" });

    hoxiAPI.sendPromptAsync = (async (sessionID: string, text: string, options?: Record<string, unknown>) => {
      sentCalls.push({ sessionID, text, options: options ?? {} });
    }) as typeof hoxiAPI.sendPromptAsync;

    try {
      assertEqual(canAppendInTurn(nativeID, { providerID: "openai", modelID: "gpt-5" }), true);
      assertEqual(canAppendInTurn(nativeID, { providerID: "claude-code", modelID: "sonnet" }), false);
      assertEqual(canAppendInTurn(claudeID, { providerID: "claude-code", modelID: "sonnet" }), false);

      // Native busy session sends steerMode="append" directly without queueing behind turn end.
      await appendTaskToRunningSession("also update changelog", nativeID, { directory: "/repo" });
      assertEqual(sentCalls.length, 1);
      assertEqual(sentCalls[0].sessionID, nativeID);
      assertEqual(sentCalls[0].options.steerMode, "append");
      assertEqual((workspace.queuedPromptsBySession[nativeID] ?? []).length, 0);

      // Non-native busy session falls back cleanly to non-interrupting turn-end queue.
      await appendTaskToRunningSession("follow up on claude", claudeID, { directory: "/repo" });
      assertEqual(sentCalls.length, 1);
      assertEqual((workspace.queuedPromptsBySession[claudeID] ?? []).length, 1);
      assertEqual(workspace.queuedPromptsBySession[claudeID][0].text, "follow up on claude");
    } finally {
      hoxiAPI.sendPromptAsync = prevSendPromptAsync;
      forgetPromptQueueState([nativeID, claudeID]);
      setWorkspace("statusBySession", nativeID, { type: "idle" });
      setWorkspace("statusBySession", claudeID, { type: "idle" });
      setWorkspace("aiBySession", nativeID, undefined as any);
      setWorkspace("aiBySession", claudeID, undefined as any);
      setWorkspace({ rootDir: prevRootDir, sessions: prevSessions, providers: prevProviders });
    }
  });
});
