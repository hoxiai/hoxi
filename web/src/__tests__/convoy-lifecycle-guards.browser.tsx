// web/src/__tests__/convoy-lifecycle-guards.browser.tsx
// Browser regression tests covering all 7 follow-up lifecycle/guard findings:
// 1. [P1] Background session uses its own provider/model (never foreground session A's) or omits when unknown.
// 2. [P1] Archived session.updated carrying directory revokes paused autoStart (0 creates).
// 3. [P2] Sidebar REST list confirming directory immediately resumes paused autoStart (no stuck plan).
// 4. [P2] Editing an unrelated task does NOT bypass task-2's dependsOn: [null] validation error.
// 5. [P2] Pending live card's autoReport=false survives 205 non-live draft updates; forced live eviction downgrades to manual confirm.
// 6. [P2] Polling a cached running plan that returns HTTP 404 clears snapshot & binding and restores working Start; 503 keeps running.
// 7. [P3] Deleting parent session while create is in flight prevents late HTTP 200 from writing binding or session plans.
import { render } from "solid-js/web";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearInlineSubtaskCardDraft,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  createProjectSessionLists,
  getBoundInlineConvoyPlanID,
  getCachedConvoyPlan,
  getSessionSpawnedConvoyPlans,
  indexSession,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  recordSessionConvoyPlan,
  removeSessionFromStore,
  setWorkspace,
  startInlineConvoyPlan,
  updateInlineSubtaskCardDraft,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 5): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 12));
  }
}

function setInputValue(el: HTMLInputElement | HTMLTextAreaElement, value: string): void {
  el.value = value;
  el.dispatchEvent(new Event("input", { bubbles: true }));
}

export async function runBrowserTest(): Promise<string[]> {
  const sessionA = "ses_lc_fg_a";
  const sessionB = "ses_lc_bg_b";
  const sessionC = "ses_lc_bg_c";
  const sessionArch = "ses_lc_bg_arch";
  const sessionDel = "ses_lc_del_parent";
  const dirA = "/tmp/lc-project-a";
  const dirB = "/tmp/lc-project-b";
  const dirC = "/tmp/lc-project-c";
  const dirArch = "/tmp/lc-project-arch";
  const originalFetch = window.fetch;

  const createdRequests: Array<Record<string, unknown>> = [];
  const planStubs = new Map<string, Record<string, unknown>>();
  const planGetHooks = new Map<string, () => Promise<Response>>();
  let createHook: ((body: Record<string, unknown>) => Promise<Response>) | null = null;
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
            time: { created: 1, updated: 2 },
          },
        ]);
      }
      return Response.json([]);
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      if (createHook) return createHook(body);
      planCounter++;
      const plan = {
        id: `plan_lc_${planCounter}`,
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
      };
      planStubs.set(plan.id, plan);
      return Response.json(plan);
    }

    if (url.includes("/api/hoxi/orchestration/plans/") && method === "GET") {
      const id = url.split("/api/hoxi/orchestration/plans/")[1].split("?")[0];
      const hook = planGetHooks.get(id);
      if (hook) return hook();
      const stub = planStubs.get(id);
      if (stub) return Response.json(stub);
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    }

    return Response.json([]);
  };

  setWorkspace({
    activeSessionID: sessionA,
    activeProjectID: "proj_a",
    rootDir: dirA,
    defaultAI: { agent: "build", model: { providerID: "prov-default", modelID: "model-default" }, effort: "" },
    sessions: [
      { id: sessionA, title: "Project A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } },
    ],
  });
  setWorkspace("aiBySession", sessionA, {
    agent: "build",
    model: { providerID: "prov-a", modelID: "model-a" },
    effort: "",
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1 & 3. [P1 + P2] Background session B pauses without directory, resumes via sidebar REST list,
    //        and uses B's own provider/model (never foreground A's); session C with no local model omits provider/model.
    const bgBBlock = JSON.stringify({
      title: "BG Model B Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "b1", prompt: "Execute in project B" }],
    });
    const bgBKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(bgBBlock)!, sessionB, "msg_bgb:prt_bgb:b0");
    cleanupKeys.push(bgBKey);
    clearBoundInlineConvoyPlan(bgBKey);
    clearSessionInterrupted(sessionB);
    clearSessionLiveStreamedMessages(sessionB);
    setWorkspace("sessionIndex", sessionB, { projectID: "proj_b", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionB, [
      {
        info: {
          id: "msg_bgb",
          sessionID: sessionB,
          role: "assistant",
          providerID: "prov-b",
          modelID: "model-b",
          finish: "stop",
          time: { created: 10, completed: 20 },
        },
        parts: [
          {
            id: "prt_bgb",
            sessionID: sessionB,
            messageID: "msg_bgb",
            type: "text",
            text: "```hoxi-subtasks\n" + bgBBlock + "\n```",
          },
        ],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionB, "msg_bgb");
    setWorkspace("statusBySession", sessionB, { type: "idle" });

    const beforeB = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionB);
    await flush(3);
    assertEqual(createdRequests.length, beforeB, "session B pauses while directory is unknown");

    const lists = createProjectSessionLists();
    try {
      await lists.load(dirB);
      await flush(5);
      assertEqual(createdRequests.length, beforeB + 1, "sidebar REST list confirming directory resumes paused plan");
      const reqB = createdRequests[createdRequests.length - 1];
      assertEqual(reqB.directory, dirB, "resumed plan uses project B directory");
      assertEqual(reqB.providerID, "prov-b", "resumed plan uses session B provider (never foreground A)");
      assertEqual(reqB.model, "model-b", "resumed plan uses session B model (never foreground A)");
    } finally {
      lists.dispose();
    }

    // Session C has confirmed directory but no local model -> must omit providerID/model so backend inherits parent
    const bgCBlock = JSON.stringify({
      title: "BG Inherit C Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "c1", prompt: "Inherit backend parent model" }],
    });
    const bgCKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(bgCBlock)!, sessionC, "msg_bgc:prt_bgc:b0");
    cleanupKeys.push(bgCKey);
    clearBoundInlineConvoyPlan(bgCKey);
    setWorkspace("sessionIndex", sessionC, { directory: dirC, projectID: "proj_c", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionC, [
      {
        info: { id: "msg_bgc", sessionID: sessionC, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_bgc", sessionID: sessionC, messageID: "msg_bgc", type: "text", text: "```hoxi-subtasks\n" + bgCBlock + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionC, "msg_bgc");
    setWorkspace("statusBySession", sessionC, { type: "idle" });
    const beforeC = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionC);
    await flush(5);
    assertEqual(createdRequests.length, beforeC + 1, "session C auto-starts");
    const reqC = createdRequests[createdRequests.length - 1];
    assertEqual(reqC.providerID, undefined, "unknown background session model omits providerID");
    assertEqual(reqC.model, undefined, "unknown background session model omits model");

    // 2. [P1] Archived session.updated carrying directory revokes paused autoStart (0 creates).
    const archBlock = JSON.stringify({
      title: "Archived BG Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "a1", prompt: "Must not run when archived" }],
    });
    setWorkspace("sessionIndex", sessionArch, { projectID: "proj_arch", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionArch, [
      {
        info: { id: "msg_arch", sessionID: sessionArch, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_arch", sessionID: sessionArch, messageID: "msg_arch", type: "text", text: "```hoxi-subtasks\n" + archBlock + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionArch, "msg_arch");
    setWorkspace("statusBySession", sessionArch, { type: "idle" });
    const beforeArch = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionArch);
    await flush(3);
    assertEqual(createdRequests.length, beforeArch, "archived candidate pauses without directory");
    indexSession({
      id: sessionArch,
      title: "Archived Session",
      directory: dirArch,
      projectID: "proj_arch",
      time: { created: 10, updated: 20, archived: 5000 },
    });
    await flush(4);
    assertEqual(createdRequests.length, beforeArch, "archived session update with directory emits 0 create requests");

    // 4. [P2] Editing unrelated task-1 does NOT bypass task-2's dependsOn: [null] error; editing task-2's depends fixes it.
    const nullDepBlock = JSON.stringify({
      title: "Null Dep Guard",
      autoStart: true,
      concurrency: 1,
      tasks: [
        { id: "build", prompt: "Build project" },
        { id: "deploy", prompt: "Deploy project", dependsOn: [null] },
      ],
    });
    const nullDepKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(nullDepBlock)!,
      sessionA,
      "msg_nulldep:prt_nulldep:b0"
    );
    cleanupKeys.push(nullDepKey);
    clearBoundInlineConvoyPlan(nullDepKey);
    clearInlineSubtaskCardDraft(nullDepKey);
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_nulldep", sessionID: sessionA, role: "assistant", time: { created: 100 } },
        parts: [{ id: "prt_nulldep", sessionID: sessionA, messageID: "msg_nulldep", type: "text", text: "```hoxi-subtasks\n" + nullDepBlock + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_nulldep");
    setWorkspace("statusBySession", sessionA, { type: "busy" });

    const beforeNullDep = createdRequests.length;
    const disposeNullDep = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + nullDepBlock + "\n```")}
          blockScopeKey="msg_nulldep:prt_nulldep"
        />
      ),
      host
    );
    try {
      await flush(3);
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksEditBtn")))!
        .click();
      await flush(2);
      // Edit ONLY unrelated task-0's prompt, then click Done
      const textareas = host.querySelectorAll<HTMLTextAreaElement>("textarea");
      setInputValue(textareas[0], "Edited build task only");
      await flush(2);
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksDoneEditBtn")))!
        .click();
      await flush(2);

      // Settle turn normally: autoStart MUST STILL BE BLOCKED
      setWorkspace("messagesBySession", sessionA, [
        {
          info: { id: "msg_nulldep", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 100, completed: 150 } },
          parts: [{ id: "prt_nulldep", sessionID: sessionA, messageID: "msg_nulldep", type: "text", text: "```hoxi-subtasks\n" + nullDepBlock + "\n```" }],
        },
      ]);
      setWorkspace("statusBySession", sessionA, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sessionA);
      await flush(5);
      assertEqual(createdRequests.length, beforeNullDep, "editing unrelated task must NOT allow [null] dependsOn to autoStart");
      assertTrue(
        Boolean(host.textContent?.includes(t("timeline.convoyInvalidDependencies", { id: "deploy" }))),
        "invalid dependency error remains visible after unrelated task edit"
      );

      // Manual Start is also blocked until task-1's depends field is edited
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 2 });
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(startLabel))!
        .click();
      await flush(3);
      assertEqual(createdRequests.length, beforeNullDep, "manual Start still blocked until broken depends field is edited");

      // Now edit task-1's depends field to "build" and start
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(t("timeline.inlineSubtasksEditBtn")))!
        .click();
      await flush(2);
      const depInputs = host.querySelectorAll<HTMLInputElement>(
        `input[placeholder="${t("timeline.convoyDependsPlaceholder")}"]`
      );
      setInputValue(depInputs[1], "build");
      await flush(2);
      Array.from(host.querySelectorAll("button"))
        .find((btn) => btn.textContent?.includes(startLabel))!
        .click();
      await flush(5);
      assertEqual(createdRequests.length, beforeNullDep + 1, "fixing task-1 depends field unlocks Start");
    } finally {
      disposeNullDep();
      clearSessionLiveStreamedMessages(sessionA);
      host.innerHTML = "";
    }

    // 5. [P2] Pending live card's autoReport=false survives 205 historical draft updates;
    //        forced live-draft eviction downgrades to manual confirmation (0 autoStart creates).
    const evictBlock = JSON.stringify({
      title: "Evict Guard Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "ev-1", prompt: "Keep autoMerge=false under draft churn" }],
    });
    const parsedEvict = parseSubtaskPlanBlock(evictBlock)!;
    const evictKey1 = computeSubtaskPlanCardKey(parsedEvict, sessionA, "msg_ev1:prt_ev1:b0");
    const evictKey2 = computeSubtaskPlanCardKey(parsedEvict, sessionA, "msg_ev2:prt_ev2:b0");
    cleanupKeys.push(evictKey1, evictKey2);
    clearBoundInlineConvoyPlan(evictKey1);
    clearBoundInlineConvoyPlan(evictKey2);

    // 5a: 205 historical draft updates do NOT evict live pending card's autoReport=false
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_ev1", sessionID: sessionA, role: "assistant", time: { created: 200 } },
        parts: [{ id: "prt_ev1", sessionID: sessionA, messageID: "msg_ev1", type: "text", text: "```hoxi-subtasks\n" + evictBlock + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_ev1");
    setWorkspace("statusBySession", sessionA, { type: "busy" });
    updateInlineSubtaskCardDraft(evictKey1, parsedEvict, (prev) => ({ ...prev, autoReport: false }));
    const histChurn: string[] = [];
    for (let i = 0; i < 205; i++) {
      const k = `ses_other_${i}::msg_h_${i}:prt_1:b0::Plan::ev-1:::h${i}`;
      histChurn.push(k);
      updateInlineSubtaskCardDraft(k, parsedEvict, (prev) => ({ ...prev, title: `H${i}` }));
    }
    const beforeEv1 = createdRequests.length;
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_ev1", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 200, completed: 250 } },
        parts: [{ id: "prt_ev1", sessionID: sessionA, messageID: "msg_ev1", type: "text", text: "```hoxi-subtasks\n" + evictBlock + "\n```" }],
      },
    ]);
    setWorkspace("statusBySession", sessionA, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionA);
    await flush(5);
    assertEqual(createdRequests.length, beforeEv1 + 1, "live card still launches after 205 non-live draft updates");
    assertEqual(createdRequests[createdRequests.length - 1].autoMerge, false, "autoMerge=false preserved across 205 non-live drafts");
    assertEqual(createdRequests[createdRequests.length - 1].autoFinalize, false, "autoFinalize=false preserved across 205 non-live drafts");
    for (const k of histChurn) clearInlineSubtaskCardDraft(k);
    clearSessionLiveStreamedMessages(sessionA);

    // 5b: >200 simultaneous LIVE drafts forcing eviction downgrades evicted card to manual confirmation
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_ev2", sessionID: sessionA, role: "assistant", time: { created: 300 } },
        parts: [{ id: "prt_ev2", sessionID: sessionA, messageID: "msg_ev2", type: "text", text: "```hoxi-subtasks\n" + evictBlock + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionA, "msg_ev2");
    setWorkspace("statusBySession", sessionA, { type: "busy" });
    updateInlineSubtaskCardDraft(evictKey2, parsedEvict, (prev) => ({ ...prev, autoReport: false }));
    const liveChurn: string[] = [];
    for (let i = 0; i < 205; i++) {
      const m = `msg_live_fill_${i}`;
      markLiveStreamedAssistantMessage(sessionA, m);
      const k = `${sessionA}::${m}:prt_1:b0::Plan::ev-1:::lf${i}`;
      liveChurn.push(k);
      updateInlineSubtaskCardDraft(k, parsedEvict, (prev) => ({ ...prev, autoReport: false }));
    }
    const beforeEv2 = createdRequests.length;
    setWorkspace("messagesBySession", sessionA, [
      {
        info: { id: "msg_ev2", sessionID: sessionA, role: "assistant", finish: "stop", time: { created: 300, completed: 350 } },
        parts: [{ id: "prt_ev2", sessionID: sessionA, messageID: "msg_ev2", type: "text", text: "```hoxi-subtasks\n" + evictBlock + "\n```" }],
      },
    ]);
    setWorkspace("statusBySession", sessionA, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionA, { messageID: "msg_ev2" });
    await flush(5);
    assertEqual(createdRequests.length, beforeEv2, "evicted live draft must NOT silently autoStart with autoMerge=true");
    for (const k of liveChurn) clearInlineSubtaskCardDraft(k);
    clearSessionLiveStreamedMessages(sessionA);

    // 6. [P2] Cached running plan polling receives 503 (keeps running) then 404 (clears binding/snapshot & restores Start).
    const pollBlock = JSON.stringify({
      title: "Cached Running Poll 404",
      concurrency: 1,
      tasks: [{ id: "p1", prompt: "Watch cached running plan" }],
    });
    const pollKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(pollBlock)!,
      sessionA,
      "msg_poll404:prt_poll404:b0"
    );
    cleanupKeys.push(pollKey);
    const cachedRunningPlan = {
      id: "plan_cached_poll_404",
      parentSessionID: sessionA,
      title: "Cached Running Poll 404",
      directory: dirA,
      concurrency: 1,
      isolated: true,
      status: "running" as const,
      createdAt: 1000,
      updatedAt: 1000,
      tasks: [{ id: "p1", prompt: "Watch cached running plan", status: "running" as const }],
    };
    recordSessionConvoyPlan(sessionA, cachedRunningPlan);
    bindInlineConvoyPlan(pollKey, cachedRunningPlan.id);

    let pollCount = 0;
    planGetHooks.set(cachedRunningPlan.id, async () => {
      pollCount++;
      if (pollCount === 1) {
        return new Response(JSON.stringify({ error: "temporary outage" }), { status: 503 });
      }
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    });

    const beforePollRestart = createdRequests.length;
    const disposePoll = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + pollBlock + "\n```")}
          blockScopeKey="msg_poll404:prt_poll404"
        />
      ),
      host
    );
    try {
      await flush(3);
      const startLabel = t("timeline.inlineSubtasksStartBtn", { count: 1 });
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "cached running snapshot initially displays live monitor"
      );

      // Wait for poll #1 (503) -> must stay in running view and keep binding
      await new Promise<void>((r) => setTimeout(r, 1750));
      assertTrue(pollCount >= 1, "first poll executed");
      assertEqual(getBoundInlineConvoyPlanID(pollKey), cachedRunningPlan.id, "503 poll preserves binding");
      assertEqual(
        Array.from(host.querySelectorAll("button")).some((btn) => btn.textContent?.includes(startLabel)),
        false,
        "503 poll keeps running monitor view"
      );

      // Wait for poll #2 (404) -> clears binding & cached snapshot, restores working Start button
      await new Promise<void>((r) => setTimeout(r, 1750));
      await flush(4);
      assertTrue(pollCount >= 2, "second poll executed");
      assertEqual(getBoundInlineConvoyPlanID(pollKey), undefined, "404 poll clears stale binding");
      assertEqual(getCachedConvoyPlan(cachedRunningPlan.id), undefined, "404 poll evicts stale cached snapshot");
      const restartBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(startLabel)
      )!;
      assertTrue(Boolean(restartBtn) && !restartBtn.disabled, "404 poll restores enabled Start button");
      restartBtn.click();
      await flush(5);
      assertEqual(createdRequests.length, beforePollRestart + 1, "clicking Start after polling 404 creates a new plan");
    } finally {
      planGetHooks.delete(cachedRunningPlan.id);
      disposePoll();
      host.innerHTML = "";
    }

    // 7. [P3] Deleting parent session while create is in flight stops late HTTP 200 from writing binding or session plans.
    const delBlock = JSON.stringify({
      title: "Deleted Parent Plan",
      concurrency: 1,
      tasks: [{ id: "d1", prompt: "Should not write back after parent deleted" }],
    });
    const delKey = computeSubtaskPlanCardKey(
      parseSubtaskPlanBlock(delBlock)!,
      sessionDel,
      "msg_del:prt_del:b0"
    );
    cleanupKeys.push(delKey);
    clearBoundInlineConvoyPlan(delKey);
    setWorkspace("sessions", [
      { id: sessionA, title: "Project A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } },
      { id: sessionDel, title: "Delete Me", directory: dirA, projectID: "proj_a", time: { created: 2, updated: 2 } },
    ]);
    let resolveDelPost!: (res: Response) => void;
    createHook = () =>
      new Promise<Response>((resolve) => {
        resolveDelPost = resolve;
      });
    try {
      const pendingDel = startInlineConvoyPlan(delKey, {
        directory: dirA,
        parentSessionID: sessionDel,
        concurrency: 1,
        tasks: [{ id: "d1", prompt: "Should not write back after parent deleted" }],
      });
      removeSessionFromStore(sessionDel);
      resolveDelPost(
        Response.json({
          id: "plan_deleted_parent_late",
          parentSessionID: sessionDel,
          title: "Deleted Parent Plan",
          directory: dirA,
          concurrency: 1,
          isolated: true,
          status: "running",
          createdAt: 1000,
          updatedAt: 1000,
          tasks: [{ id: "d1", prompt: "Should not write back after parent deleted", status: "running" }],
        })
      );
      await pendingDel;
      await flush(3);
      assertEqual(getBoundInlineConvoyPlanID(delKey), undefined, "deleted parent session gets 0 late bindings");
      assertEqual(getSessionSpawnedConvoyPlans(sessionDel).length, 0, "deleted parent session gets 0 late spawned plans");
      assertEqual(getCachedConvoyPlan("plan_deleted_parent_late"), undefined, "deleted parent session plan is not cached");
    } finally {
      createHook = null;
    }

    return [
      "Background model attribution/inheritance, archived-session revocation, REST list paused-plan resume, per-task [null] dependsOn guard, live draft eviction protection, polling 503->404 recovery, and deleted-session in-flight create invalidation verified",
    ];
  } finally {
    for (const key of cleanupKeys) {
      clearBoundInlineConvoyPlan(key);
      clearInlineSubtaskCardDraft(key);
    }
    clearSessionLiveStreamedMessages(sessionA);
    clearSessionLiveStreamedMessages(sessionB);
    clearSessionLiveStreamedMessages(sessionC);
    clearSessionLiveStreamedMessages(sessionArch);
    host.remove();
    window.fetch = originalFetch;
  }
}
