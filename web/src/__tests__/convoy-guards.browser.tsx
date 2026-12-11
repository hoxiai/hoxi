// web/src/__tests__/convoy-guards.browser.tsx
import { createSignal } from "solid-js";
import { render } from "solid-js/web";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  forgetSessionHistory,
  getBoundInlineConvoyPlanID,
  markLiveStreamedAssistantMessage,
  noteSessionHistoryTail,
  parseSubtaskPlanBlock,
  setWorkspace,
  stopSessionTask,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionID = "ses_convoy_guards_browser";
  const realDir = "/tmp/real-project";
  const aliasDir = "/tmp/alias-project";
  const originalFetch = window.fetch;

  const createdRequests: Array<Record<string, unknown>> = [];
  const cancelledPlanIDs: string[] = [];
  const abortedSessions: string[] = [];
  let messageFetches = 0;
  let fullHistoryPayload: Array<Record<string, unknown>> = [];
  const planLookupHooks = new Map<string, () => Promise<Response>>();
  const planStubs = new Map<string, Record<string, unknown>>();
  let planCounter = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/orchestration/normalize-scope") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as {
        directory: string;
        tasks: Array<{ directory?: string; targetPaths?: string[] }>;
      };
      const normalize = (p: string): string => {
        const clean = p.replace(/\\/g, "/").replace(/\/+$/, "");
        if (clean.startsWith(`${aliasDir}/`)) return clean.slice(aliasDir.length + 1);
        if (clean.startsWith(`${realDir}/`)) return clean.slice(realDir.length + 1);
        return clean.replace(/^\.\//, "");
      };
      return Response.json({
        directory: realDir,
        tasks: (body.tasks || []).map((item) => ({
          ...(item.directory ? { directory: normalize(item.directory) } : {}),
          ...(item.targetPaths?.length ? { targetPaths: item.targetPaths.map(normalize) } : {}),
          valid: true,
        })),
      });
    }

    if (url.includes(`/api/hoxi/sessions/${sessionID}/abort`) && method === "POST") {
      abortedSessions.push(sessionID);
      return Response.json({ ok: true });
    }

    if (url.includes(`/api/hoxi/sessions/${sessionID}/message`) && method === "GET") {
      messageFetches++;
      return Response.json(fullHistoryPayload);
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && url.endsWith("/cancel") && method === "POST") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("/")[0];
      cancelledPlanIDs.push(id);
      const stub = planStubs.get(id) || { id, title: id, directory: realDir, concurrency: 1, tasks: [] };
      const next = { ...stub, status: "cancelled" };
      planStubs.set(id, next);
      return Response.json(next);
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      return Response.json({
        id: `plan_guard_${planCounter}`,
        parentSessionID: sessionID,
        title: String(body.title || "Convoy"),
        directory: realDir,
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "running",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: Array.isArray(body.tasks) ? body.tasks.map((t: Record<string, unknown>) => ({ ...t, status: "running" })) : [],
      });
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && method === "GET") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const hook = planLookupHooks.get(id);
      if (hook) return hook();
      const stub = planStubs.get(id);
      if (stub) return Response.json(stub);
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionID,
    rootDir: realDir,
    sessions: [{ id: sessionID, title: "Main", directory: realDir, time: { created: 1, updated: 1 } }],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. Stopping the main session while a live autoStart block is streamed sends abort and 0 create requests.
    const stopBlock = JSON.stringify({
      title: "Stop guard plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "step-1", prompt: "Should not auto-start after Stop" }],
    });
    const parsedStop = parseSubtaskPlanBlock(stopBlock)!;
    const stopKey = computeSubtaskPlanCardKey(parsedStop, sessionID, "msg_stop:prt_stop:b0");
    cleanupKeys.push(stopKey);
    clearBoundInlineConvoyPlan(stopKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    const stopTurn = {
      info: { id: "msg_stop", sessionID, role: "assistant" as const, time: { created: 1000 } },
      parts: [
        {
          id: "prt_stop",
          sessionID,
          messageID: "msg_stop",
          type: "text" as const,
          text: "```hoxi-subtasks\n" + stopBlock + "\n```",
        },
      ],
    };
    fullHistoryPayload = [
      {
        ...stopTurn,
        info: { ...stopTurn.info, finish: "aborted", time: { created: 1000, completed: 1200 } },
      },
    ];
    setWorkspace("messagesBySession", sessionID, [stopTurn]);
    markLiveStreamedAssistantMessage(sessionID, "msg_stop");
    setWorkspace("statusBySession", sessionID, { type: "busy" });

    const beforeStopCreates = createdRequests.length;
    const beforeStopAborts = abortedSessions.length;
    const disposeStop = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + stopBlock + "\n```")}
          blockScopeKey="msg_stop:prt_stop"
        />
      ),
      host
    );
    try {
      await flush(3);
      await stopSessionTask(sessionID);
      await flush(5);
      assertEqual(abortedSessions.length, beforeStopAborts + 1, "Stop issues abort request");
      assertEqual(createdRequests.length, beforeStopCreates, "Stop must NOT trigger autoStart plan creation");
    } finally {
      disposeStop();
      clearSessionInterrupted(sessionID);
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    // 2. Reused card updating from bound Plan A to bound Plan B renders Plan B and cancels Plan B (never Plan A).
    const blockA = JSON.stringify({
      title: "Plan Alpha",
      concurrency: 1,
      tasks: [{ id: "alpha", prompt: "Run Alpha" }],
    });
    const blockB = JSON.stringify({
      title: "Plan Beta",
      concurrency: 1,
      tasks: [{ id: "beta", prompt: "Run Beta" }],
    });
    const keyA = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(blockA)!, sessionID, "msg_ab:prt_ab:b0");
    const keyB = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(blockB)!, sessionID, "msg_ab:prt_ab:b0");
    cleanupKeys.push(keyA, keyB);
    bindInlineConvoyPlan(keyA, "plan_alpha");
    bindInlineConvoyPlan(keyB, "plan_beta");
    planStubs.set("plan_alpha", {
      id: "plan_alpha",
      parentSessionID: sessionID,
      title: "Plan Alpha",
      directory: realDir,
      concurrency: 1,
      isolated: true,
      status: "running",
      createdAt: 1000,
      updatedAt: 1000,
      tasks: [{ id: "alpha", prompt: "Run Alpha", status: "running" }],
    });
    planStubs.set("plan_beta", {
      id: "plan_beta",
      parentSessionID: sessionID,
      title: "Plan Beta",
      directory: realDir,
      concurrency: 1,
      isolated: true,
      status: "running",
      createdAt: 2000,
      updatedAt: 2000,
      tasks: [{ id: "beta", prompt: "Run Beta", status: "running" }],
    });
    const [activeCode, setActiveCode] = createSignal(blockA);
    const disposeAB = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + activeCode() + "\n```")}
          blockScopeKey="msg_ab:prt_ab"
        />
      ),
      host
    );
    try {
      await flush(5);
      assertTrue(Boolean(host.textContent?.includes("Plan Alpha")), "initially displays Plan Alpha");
      setActiveCode(blockB);
      await flush(6);
      assertTrue(Boolean(host.textContent?.includes("Plan Beta")), "card switches to Plan Beta after code update");
      assertEqual(Boolean(host.textContent?.includes("Plan Alpha")), false, "Plan Alpha is no longer displayed");
      const cancelBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.convoyCancel"))
      )!;
      assertTrue(Boolean(cancelBtn), "Cancel button present for running Plan Beta");
      cancelBtn.click();
      await flush(4);
      assertEqual(cancelledPlanIDs.length, 1, "exactly one cancel call issued");
      assertEqual(cancelledPlanIDs[0], "plan_beta", "Cancel targets Plan Beta, never stale Plan Alpha");
    } finally {
      disposeAB();
      host.innerHTML = "";
    }

    // 3a. Awaiting full history replaces Start with Load full history and creates 0 duplicate plans.
    const histBlock = JSON.stringify({
      title: "Deferred history plan",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Needs full history check" }],
    });
    const parsedHist = parseSubtaskPlanBlock(histBlock)!;
    const histLegacyKey = computeLegacySubtaskPlanCardKey(parsedHist, sessionID);
    const histNewKey = computeSubtaskPlanCardKey(parsedHist, sessionID, "msg_hist:prt_hist:b0");
    cleanupKeys.push(histLegacyKey, histNewKey);
    clearBoundInlineConvoyPlan(histNewKey);
    bindInlineConvoyPlan(histLegacyKey, "plan_hist_done");
    planStubs.set("plan_hist_done", {
      id: "plan_hist_done",
      parentSessionID: sessionID,
      title: "Deferred history plan",
      directory: realDir,
      concurrency: 1,
      isolated: true,
      status: "succeeded",
      finalizeStatus: "skipped",
      createdAt: 1000,
      updatedAt: 2000,
      tasks: [{ id: "task-1", prompt: "Needs full history check", status: "succeeded" }],
    });
    const histTurn = {
      info: { id: "msg_hist", sessionID, role: "assistant" as const, time: { created: 100, completed: 101 } },
      parts: [
        {
          id: "prt_hist",
          sessionID,
          messageID: "msg_hist",
          type: "text" as const,
          text: "```hoxi-subtasks\n" + histBlock + "\n```",
        },
      ],
    };
    fullHistoryPayload = [histTurn];
    setWorkspace("messagesBySession", sessionID, [histTurn]);
    noteSessionHistoryTail(sessionID, 200, 200, 0);

    const beforeHistCreates = createdRequests.length;
    const beforeHistFetches = messageFetches;
    const disposeHist = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + histBlock + "\n```")}
          blockScopeKey="msg_hist:prt_hist"
        />
      ),
      host
    );
    try {
      await flush(4);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "Start button must NOT be shown while awaiting full history"
      );
      const loadBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksLoadHistoryBtn"))
      )!;
      assertTrue(Boolean(loadBtn), "Load full history button is shown");
      loadBtn.click();
      await flush(6);
      assertTrue(messageFetches > beforeHistFetches, "clicking Load full history fetches full transcript");
      assertEqual(createdRequests.length, beforeHistCreates, "loading history creates 0 duplicate plans");
      assertEqual(
        getBoundInlineConvoyPlanID(histNewKey),
        "plan_hist_done",
        "bound plan restores automatically once full history loads"
      );
    } finally {
      forgetSessionHistory(sessionID);
      disposeHist();
      host.innerHTML = "";
    }

    // 3b. HTTP 503 on bound plan lookup blocks Start and offers Retry check.
    const err503Block = JSON.stringify({
      title: "Transient 503 plan",
      concurrency: 1,
      tasks: [{ id: "task-1", prompt: "Recover after 503" }],
    });
    const err503Key = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(err503Block)!, sessionID, "msg_503:prt_503:b0");
    cleanupKeys.push(err503Key);
    bindInlineConvoyPlan(err503Key, "plan_503");
    let attempts503 = 0;
    planLookupHooks.set("plan_503", async () => {
      attempts503++;
      if (attempts503 === 1) {
        return new Response(JSON.stringify({ error: "gateway restarting" }), { status: 503 });
      }
      return Response.json({
        id: "plan_503",
        parentSessionID: sessionID,
        title: "Transient 503 plan",
        directory: realDir,
        concurrency: 1,
        isolated: true,
        status: "succeeded",
        finalizeStatus: "skipped",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: [{ id: "task-1", prompt: "Recover after 503", status: "succeeded" }],
      });
    });
    const before503Creates = createdRequests.length;
    const dispose503 = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + err503Block + "\n```")}
          blockScopeKey="msg_503:prt_503"
        />
      ),
      host
    );
    try {
      await flush(5);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "HTTP 503 must NOT re-enable Start button"
      );
      const retryBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksRestoreRetryBtn"))
      )!;
      assertTrue(Boolean(retryBtn), "Retry check button shown after HTTP 503");
      retryBtn.click();
      await flush(6);
      assertEqual(attempts503, 2, "Retry check re-queries bound plan");
      assertEqual(createdRequests.length, before503Creates, "503 + Retry creates 0 duplicate plans");
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) =>
          btn.textContent?.includes(t("timeline.inlineSubtasksRestoreRetryBtn"))
        ),
        false,
        "plan restores cleanly after Retry succeeds"
      );
    } finally {
      planLookupHooks.delete("plan_503");
      dispose503();
      host.innerHTML = "";
    }

    // 4. AI-emitted autoStart plan with unknown dependency surfaces error and blocks autoStart & Start.
    const badDepBlock = JSON.stringify({
      title: "Invalid dep plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "deploy", prompt: "Deploy app", dependsOn: ["missing-build"] }],
    });
    const badDepKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(badDepBlock)!, sessionID, "msg_bad:prt_bad:b0");
    cleanupKeys.push(badDepKey);
    clearBoundInlineConvoyPlan(badDepKey);
    clearSessionInterrupted(sessionID);
    clearSessionLiveStreamedMessages(sessionID);
    setWorkspace("messagesBySession", sessionID, [
      {
        info: { id: "msg_bad", sessionID, role: "assistant", finish: "stop", time: { created: 1000, completed: 1500 } },
        parts: [
          {
            id: "prt_bad",
            sessionID,
            messageID: "msg_bad",
            type: "text",
            text: "```hoxi-subtasks\n" + badDepBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionID, "msg_bad");
    setWorkspace("statusBySession", sessionID, { type: "idle" });
    const beforeBadDepCreates = createdRequests.length;
    const disposeBadDep = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + badDepBlock + "\n```")}
          blockScopeKey="msg_bad:prt_bad"
        />
      ),
      host
    );
    try {
      await flush(5);
      assertEqual(createdRequests.length, beforeBadDepCreates, "invalid dependency blocks autoStart");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoyUnknownDependency", { id: "deploy", dep: "missing-build" }))),
        "card displays explicit unknown dependency error"
      );
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 1 }))
      )!;
      startBtn.click();
      await flush(3);
      assertEqual(createdRequests.length, beforeBadDepCreates, "clicking Start still rejects invalid dependency");
    } finally {
      disposeBadDep();
      clearSessionLiveStreamedMessages(sessionID);
      host.innerHTML = "";
    }

    // 5. Legacy plan opened through a symlinked project alias recovers via backend scope normalization.
    const symlinkBlock = JSON.stringify({
      title: "Symlink scope plan",
      concurrency: 1,
      tasks: [
        {
          id: "task-1",
          prompt: "Update symlinked client",
          directory: `${aliasDir}/client`,
          targetPaths: [`${aliasDir}/client/index.ts`],
        },
      ],
    });
    const parsedSym = parseSubtaskPlanBlock(symlinkBlock)!;
    const symLegacyKey = computeLegacySubtaskPlanCardKey(parsedSym, sessionID);
    const symNewKey = computeSubtaskPlanCardKey(parsedSym, sessionID, "msg_sym:prt_sym:b0");
    cleanupKeys.push(symLegacyKey, symNewKey);
    clearBoundInlineConvoyPlan(symNewKey);
    bindInlineConvoyPlan(symLegacyKey, "plan_symlink_done");
    planStubs.set("plan_symlink_done", {
      id: "plan_symlink_done",
      parentSessionID: sessionID,
      title: "Symlink scope plan",
      directory: realDir,
      concurrency: 1,
      isolated: true,
      status: "succeeded",
      finalizeStatus: "skipped",
      createdAt: 1000,
      updatedAt: 2000,
      tasks: [
        {
          id: "task-1",
          prompt: "Update symlinked client",
          directory: "client",
          targetPaths: ["client/index.ts"],
          status: "succeeded",
        },
      ],
    });
    setWorkspace("messagesBySession", sessionID, []);
    const disposeSym = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + symlinkBlock + "\n```")}
          blockScopeKey="msg_sym:prt_sym"
        />
      ),
      host
    );
    try {
      await flush(6);
      assertEqual(
        getBoundInlineConvoyPlanID(symNewKey),
        "plan_symlink_done",
        "symlinked project path recovers legacy binding via backend scope normalization"
      );
    } finally {
      disposeSym();
      host.innerHTML = "";
    }

    return [
      "Stop/error autoStart blocking, Plan A->B card switch & cancel targeting, awaiting-history/503 restore guards, invalid AI dependency blocking, and symlink legacy recovery verified",
    ];
  } finally {
    for (const key of cleanupKeys) clearBoundInlineConvoyPlan(key);
    host.remove();
    window.fetch = originalFetch;
  }
}
