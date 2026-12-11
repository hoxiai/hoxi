// web/src/__tests__/convoy-edge-order.browser.tsx
// Browser regression tests covering all 7 event-ordering / cache-pressure findings:
// 1. [P1] restoreSessionAI default fallback does not override real background model arriving later via sidebar list.
// 2. [P2] Incomplete provider-only turn does not override complete cached parent provider+model pair.
// 3. [P2] Reopening editor (Edit -> Done without Start) after live draft eviction keeps forced manual confirmation.
// 4. [P2] Unarchived session.updated overrides stale archived sidebar list cache so new turns auto-start.
// 5. [P2] refreshWorktreeStatus confirming background worktree directory resumes paused autoStart.
// 6. [P2 Perf] Refreshing 500 unchanged sessions performs 0 linear workspace.sessions scans.
// 7. [P3] Out-of-order fetchConvoyPlan (slow 200 resolving after newer 404) does not resurrect deleted plan in shared cache.
import { render } from "solid-js/web";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  autoStartLiveTurnConvoyPlans,
  clearBoundInlineConvoyPlan,
  clearInlineSubtaskCardDraft,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  createProjectSessionLists,
  fetchConvoyPlan,
  getCachedConvoyPlan,
  indexSession,
  indexSessions,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  refreshWorktreeStatus,
  restoreSessionAI,
  setCachedProjectSessions,
  setWorkspace,
  updateInlineSubtaskCardDraft,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionA = "ses_eo_fg_a";
  const sessionB = "ses_eo_bg_b";
  const sessionPartial = "ses_eo_partial_c";
  const sessionUnarch = "ses_eo_unarch";
  const sessionWt = "ses_eo_wt_bg";
  const dirA = "/tmp/eo-project-a";
  const dirB = "/tmp/eo-project-b";
  const dirPartial = "/tmp/eo-project-partial";
  const dirUnarch = "/tmp/eo-project-unarch";
  const dirWt = "/tmp/eo-project-wt/.hoxi/worktrees/ses_eo_wt_bg";
  const originalFetch = window.fetch;

  const createdRequests: Array<Record<string, unknown>> = [];
  const planGetHooks = new Map<string, () => Promise<Response>>();
  let planCounter = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/sessions") && method === "GET") {
      if (url.includes(encodeURIComponent(dirB)) || url.includes(dirB)) {
        return Response.json([
          {
            id: sessionB,
            title: "Project B Session",
            directory: dirB,
            projectID: "proj_b",
            providerID: "prov-b",
            modelID: "model-b",
            time: { created: 1, updated: 3 },
          },
        ]);
      }
      return Response.json([]);
    }

    if (url.includes("/api/hoxi/worktree/status") && method === "GET") {
      if (url.includes(sessionWt)) {
        return Response.json({
          sessionID: sessionWt,
          isolated: true,
          directory: dirWt,
          branch: `hoxi/${sessionWt}`,
          dirty: false,
          changedFiles: 0,
        });
      }
      return Response.json({ isolated: false, directory: dirA, dirty: false, changedFiles: 0 });
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planCounter++;
      return Response.json({
        id: `plan_eo_${planCounter}`,
        parentSessionID: String(body.parentSessionID || sessionA),
        title: String(body.title || "Convoy"),
        directory: String(body.directory || dirA),
        concurrency: Number(body.concurrency || 1),
        isolated: true,
        status: "running",
        createdAt: 1000,
        updatedAt: 2000,
        tasks: Array.isArray(body.tasks)
          ? body.tasks.map((item: Record<string, unknown>) => ({ ...item, status: "running" }))
          : [],
      });
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && method === "GET") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const hook = planGetHooks.get(id);
      if (hook) return hook();
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionA,
    activeProjectID: "proj_a",
    rootDir: dirA,
    defaultAI: { agent: "build", model: { providerID: "prov-a", modelID: "model-a" }, effort: "" },
    sessions: [
      { id: sessionA, title: "Project A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } },
    ],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. [P1] restoreSessionAI fills global default A when B's history has no model, then sidebar loads B's real provider-b/model-b.
    const planBJson = JSON.stringify({
      title: "BG Real Model B",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "b1", prompt: "Use real B model" }],
    });
    const keyB = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(planBJson)!, sessionB, "msg_eob:prt_eob:b0");
    cleanupKeys.push(keyB);
    clearBoundInlineConvoyPlan(keyB);
    clearSessionInterrupted(sessionB);
    clearSessionLiveStreamedMessages(sessionB);
    setWorkspace("sessionIndex", sessionB, { projectID: "proj_b", managed: true, updated: 1 });
    const turnsB = [
      {
        info: { id: "msg_eob", sessionID: sessionB, role: "assistant" as const, finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_eob", sessionID: sessionB, messageID: "msg_eob", type: "text" as const, text: "```hoxi-subtasks\n" + planBJson + "\n```" }],
      },
    ];
    setWorkspace("messagesBySession", sessionB, turnsB);
    restoreSessionAI(sessionB, turnsB);
    markLiveStreamedAssistantMessage(sessionB, "msg_eob");
    setWorkspace("statusBySession", sessionB, { type: "idle" });

    const beforeB = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionB);
    await flush(3);
    assertEqual(createdRequests.length, beforeB, "session B pauses before directory is known");

    const lists = createProjectSessionLists();
    try {
      await lists.load(dirB);
      await flush(5);
      assertEqual(createdRequests.length, beforeB + 1, "sidebar REST list resumes session B");
      const reqB = createdRequests[createdRequests.length - 1];
      assertEqual(reqB.directory, dirB, "uses project B directory");
      assertEqual(reqB.providerID, "prov-b", "uses real provider-b instead of default-restored prov-a");
      assertEqual(reqB.model, "model-b", "uses real model-b instead of default-restored model-a");
    } finally {
      lists.dispose();
    }

    // 2. [P2] Latest turn with incomplete provider-c only does not override cached parent prov-b/model-b.
    const partialJson = JSON.stringify({
      title: "Partial Record Guard",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "p1", prompt: "Do not mix provider-c with model-b" }],
    });
    const keyPartial = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(partialJson)!, sessionPartial, "msg_eop:prt_eop:b0");
    cleanupKeys.push(keyPartial);
    clearBoundInlineConvoyPlan(keyPartial);
    setCachedProjectSessions(dirPartial, [
      { id: sessionPartial, title: "Partial", directory: dirPartial, providerID: "prov-b", modelID: "model-b", time: { created: 1, updated: 2 } },
    ]);
    setWorkspace("sessionIndex", sessionPartial, { directory: dirPartial, projectID: "proj_p", managed: true, updated: 2 });
    setWorkspace("messagesBySession", sessionPartial, [
      {
        info: { id: "msg_eop", sessionID: sessionPartial, role: "assistant", providerID: "prov-c", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_eop", sessionID: sessionPartial, messageID: "msg_eop", type: "text", text: "```hoxi-subtasks\n" + partialJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionPartial, "msg_eop");
    setWorkspace("statusBySession", sessionPartial, { type: "idle" });
    const beforePartial = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionPartial);
    await flush(5);
    assertEqual(createdRequests.length, beforePartial + 1, "partial-turn session auto-starts");
    assertEqual(createdRequests[createdRequests.length - 1].providerID, "prov-b", "uses complete cached provider-b");
    assertEqual(createdRequests[createdRequests.length - 1].model, "model-b", "uses complete cached model-b");

    // 3. [P2] Evicted live card reopened -> Edit -> Done (without Start) MUST NOT autoStart with autoMerge=true.
    const reopenJson = JSON.stringify({
      title: "Reopen After Evict",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "r1", prompt: "Keep manual confirmation after reopen" }],
    });
    const parsedReopen = parseSubtaskPlanBlock(reopenJson)!;
    const reopenKey = computeSubtaskPlanCardKey(parsedReopen, sessionA, "msg_reopen:prt_reopen:b0");
    cleanupKeys.push(reopenKey);
    clearBoundInlineConvoyPlan(reopenKey);
    clearInlineSubtaskCardDraft(reopenKey);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_reopen", sessionID: sessionA, role: "assistant", time: { created: 100 } },
        parts: [{ id: "prt_reopen", sessionID: sessionA, messageID: "msg_reopen", type: "text", text: "```hoxi-subtasks\n" + reopenJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_reopen");
    setWorkspace("statusBySession", sessionA, { type: "busy" });
    updateInlineSubtaskCardDraft(reopenKey, parsedReopen, (prev) => ({ ...prev, autoReport: false }));
    const churnKeys: string[] = [];
    for (let i = 0; i < 205; i++) {
      const m = `msg_eo_churn_${i}`;
      markLiveStreamedAssistantMessage(sessionA, m);
      const k = `${sessionA}::${m}:prt_1:b0::Reopen After Evict::r1:::eoc${i}`;
      churnKeys.push(k);
      updateInlineSubtaskCardDraft(k, parsedReopen, (prev) => ({ ...prev, autoReport: false }));
    }

    const beforeReopen = createdRequests.length;
    const disposeReopen = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + reopenJson + "\n```")}
          blockScopeKey="msg_reopen:prt_reopen"
        />
      ),
      host
    );
    try {
      await flush(3);
      // Click Edit then Done WITHOUT clicking Start
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksEditBtn")))!
        .click();
      await flush(2);
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksDoneEditBtn")))!
        .click();
      await flush(2);

      // Turn finishes -> autoStart MUST STILL BE BLOCKED (0 requests)
      setWorkspace("messagesBySession", sessionA, [
        {
          info: { id: "msg_reopen", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 100, completed: 150 } },
          parts: [{ id: "prt_reopen", sessionID: sessionA, messageID: "msg_reopen", type: "text", text: "```hoxi-subtasks\n" + reopenJson + "\n```" }],
        },
      ]);
      setWorkspace("statusBySession", sessionA, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionA, { messageID: "msg_reopen" });
      await flush(5);
      assertEqual(
        createdRequests.length,
        beforeReopen,
        "reopening editor and clicking Done without Start must NOT re-enable autoStart with autoMerge=true"
      );

      // Explicit manual Start works
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 1 })))!
        .click();
      await flush(5);
      assertEqual(createdRequests.length, beforeReopen + 1, "explicit manual Start succeeds");
    } finally {
      disposeReopen();
      for (const k of churnKeys) clearInlineSubtaskCardDraft(k);
      clearSessionLiveStreamedMessages(sessionA);
      host.innerHTML = "";
    }

    // 4. [P2] Unarchived session.updated overrides stale archived sidebar cache so new turn auto-starts.
    const unarchJson = JSON.stringify({
      title: "Unarchived Turn Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "u1", prompt: "Run after unarchive" }],
    });
    const unarchKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(unarchJson)!, sessionUnarch, "msg_unarch:prt_unarch:b0");
    cleanupKeys.push(unarchKey);
    clearBoundInlineConvoyPlan(unarchKey);
    setCachedProjectSessions(dirUnarch, [
      { id: sessionUnarch, title: "Old Archived", directory: dirUnarch, time: { created: 1, updated: 2, archived: 100 } },
    ]);
    indexSession({ id: sessionUnarch, title: "Old Archived", directory: dirUnarch, time: { created: 1, updated: 2, archived: 100 } });
    // SSE unarchive arrives (sidebar cache still holds archived: 100)
    indexSession({ id: sessionUnarch, title: "Unarchived", directory: dirUnarch, time: { created: 1, updated: 5 } });
    setWorkspace("messagesBySession", sessionUnarch, [
      {
        info: { id: "msg_unarch", sessionID: sessionUnarch, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_unarch", sessionID: sessionUnarch, messageID: "msg_unarch", type: "text", text: "```hoxi-subtasks\n" + unarchJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionUnarch, "msg_unarch");
    setWorkspace("statusBySession", sessionUnarch, { type: "idle" });
    const beforeUnarch = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionUnarch);
    await flush(5);
    assertEqual(createdRequests.length, beforeUnarch + 1, "unarchived session auto-starts despite stale archived sidebar cache");

    // 5. [P2] Worktree status confirming directory resumes paused autoStart.
    const wtJson = JSON.stringify({
      title: "Worktree Status Resume",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "w1", prompt: "Resume via worktree/status" }],
    });
    const wtKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(wtJson)!, sessionWt, "msg_eowt:prt_eowt:b0");
    cleanupKeys.push(wtKey);
    clearBoundInlineConvoyPlan(wtKey);
    setWorkspace("sessionIndex", sessionWt, { projectID: "proj_wt", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionWt, [
      {
        info: { id: "msg_eowt", sessionID: sessionWt, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_eowt", sessionID: sessionWt, messageID: "msg_eowt", type: "text", text: "```hoxi-subtasks\n" + wtJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionWt, "msg_eowt");
    setWorkspace("statusBySession", sessionWt, { type: "idle" });
    const beforeWt = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionWt);
    await flush(3);
    assertEqual(createdRequests.length, beforeWt, "worktree session pauses before worktree/status returns");
    await refreshWorktreeStatus(sessionWt, { statusOnly: true });
    await flush(5);
    assertEqual(createdRequests.length, beforeWt + 1, "refreshWorktreeStatus resumes paused autoStart");
    assertEqual(createdRequests[createdRequests.length - 1].directory, dirWt, "resumed plan uses worktree directory");

    // 6. [P2 Perf] Refreshing 500 unchanged sessions performs 0 linear scans of workspace.sessions.
    clearSessionLiveStreamedMessages(sessionB);
    clearSessionLiveStreamedMessages(sessionPartial);
    clearSessionLiveStreamedMessages(sessionUnarch);
    clearSessionLiveStreamedMessages(sessionWt);
    const list500 = Array.from({ length: 500 }, (_, i) => ({
      id: `ses_eoperf_${i}`,
      title: `Perf ${i}`,
      directory: "/tmp/eo-perf",
      time: { created: 1, updated: 1 },
    }));
    indexSessions(list500);
    let sessionIdReads = 0;
    setWorkspace(
      "sessions",
      list500.map((s) =>
        new Proxy(s, {
          get(target, prop, receiver) {
            if (prop === "id") sessionIdReads++;
            return Reflect.get(target, prop, receiver);
          },
        })
      )
    );
    sessionIdReads = 0;
    indexSessions(list500);
    assertEqual(sessionIdReads, 0, "refreshing 500 unchanged sessions performs 0 workspace.sessions scans");

    // 7. [P3] Out-of-order fetchConvoyPlan: slow 200 resolving after newer 404 does not repopulate shared cache.
    let resolveSlow200!: (res: Response) => void;
    let calls = 0;
    planGetHooks.set("plan_eo_ooo_404", async () => {
      calls++;
      if (calls === 1) {
        return new Promise<Response>((resolve) => {
          resolveSlow200 = resolve;
        });
      }
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    });
    const slowPromise = fetchConvoyPlan("plan_eo_ooo_404");
    let saw404 = false;
    try {
      await fetchConvoyPlan("plan_eo_ooo_404");
    } catch {
      saw404 = true;
    }
    assertTrue(saw404, "second fetch observes HTTP 404");
    assertEqual(getCachedConvoyPlan("plan_eo_ooo_404"), undefined, "404 clears shared cache");
    resolveSlow200(
      Response.json({
        id: "plan_eo_ooo_404",
        parentSessionID: sessionA,
        title: "Stale Running",
        directory: dirA,
        concurrency: 1,
        status: "running",
        createdAt: 1,
        updatedAt: 1,
        tasks: [],
      })
    );
    let staleRejected404 = false;
    try {
      await slowPromise;
    } catch (err) {
      staleRejected404 = String(err).includes("HTTP 404");
    }
    assertTrue(staleRejected404, "late 200 after 404 must be discarded with 404 before returning");
    assertEqual(
      getCachedConvoyPlan("plan_eo_ooo_404"),
      undefined,
      "late 200 after 404 must not restore deleted plan into shared cache"
    );

    return [
      "Default-restored model isolation, incomplete provider-only skip, manual-confirm persistence across editor reopen, unarchive over stale cache, worktree/status paused resume, O(1) 500-session refresh, and versioned fetchConvoyPlan cache verified",
    ];
  } finally {
    for (const key of cleanupKeys) {
      clearBoundInlineConvoyPlan(key);
      clearInlineSubtaskCardDraft(key);
    }
    clearSessionLiveStreamedMessages(sessionA);
    clearSessionLiveStreamedMessages(sessionB);
    clearSessionLiveStreamedMessages(sessionPartial);
    clearSessionLiveStreamedMessages(sessionUnarch);
    clearSessionLiveStreamedMessages(sessionWt);
    host.remove();
    window.fetch = originalFetch;
  }
}
