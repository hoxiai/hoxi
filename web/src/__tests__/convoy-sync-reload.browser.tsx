// web/src/__tests__/convoy-sync-reload.browser.tsx
// End-to-end Chrome browser regression for the 7 extended findings:
// 1. [P1] Default-inherited model never becomes user-selected after reload or >512 restores.
// 2. [P2] Remote B1 -> B2 model switch updates background plan model (not stuck on B1).
// 3. [P2] Mounted InlineSubtaskPlanCard restore + concurrent background 404 discards stale 200 and keeps Start button.
// 4. [P2] Stale archived session.updated arriving after unarchive preserves paused autoStart.
// 5. [P2] Same-UpdatedAt stale archived sidebar list arriving after SSE unarchive does not re-archive.
// 6. [P2] Offline unarchive reconciled by fresh REST list while in-flight local archive stays protected.
// 7. [P3] >512 evicted draft records never poison new cards in the same session.
import { render } from "solid-js/web";
import { reconcile } from "solid-js/store";
import MarkdownBlocks from "../components/timeline/MarkdownBlocks";
import { parseMarkdownBlocks } from "../components/timeline/markdown-parser";
import { t } from "../i18n";
import {
  archiveSession,
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  consumeLiveStreamedAssistantMessage,
  createProjectSessionLists,
  forgetPendingSessionAI,
  forgetSessionInlineConvoyDrafts,
  getBoundInlineConvoyPlanID,
  getCachedConvoyPlan,
  getSessionSpawnedConvoyPlans,
  handleOrchestrationUpdatedEvent,
  handleSessionUpsertedEvent,
  indexSession,
  initialSessionAI,
  isSessionIDArchived,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  reloadSessionAIOriginsFromStorage,
  restoreSessionAI,
  setFastMode,
  setWorkspace,
  updateInlineSubtaskCardDraft,
  workspace,
} from "../store/workspace";
import { assertEqual, assertTrue } from "./test-harness";

async function flush(ticks = 6): Promise<void> {
  for (let i = 0; i < ticks; i++) {
    await new Promise<void>((resolve) => setTimeout(resolve, 15));
  }
}

export async function runBrowserTest(): Promise<string[]> {
  const originalFetch = window.fetch;
  const sessionA = "ses_sr_fg_a";
  const sessionB = "ses_sr_bg_b";
  const sessionRemote = "ses_sr_remote_b";
  const sessionRestore = "ses_sr_card_restore";
  const sessionStaleEv = "ses_sr_stale_ev";
  const sessionSameTs = "ses_sr_same_ts";
  const sessionOffline = "ses_sr_offline_unarch";
  const sessionPendingArch = "ses_sr_pending_arch";
  const sessionOvf = "ses_sr_ovf";

  const dirA = "/tmp/sr-proj-a";
  const dirB = "/tmp/sr-proj-b";
  const dirRemote = "/tmp/sr-proj-remote";
  const dirStale = "/tmp/sr-proj-stale";
  const dirSameTs = "/tmp/sr-proj-same-ts";
  const dirOffline = "/tmp/sr-proj-offline";
  const dirOvf = "/tmp/sr-proj-ovf";

  const createdRequests: Array<Record<string, unknown>> = [];
  const sessionListHooks = new Map<string, () => Promise<Response>>();
  const planGetHooks = new Map<string, () => Promise<Response>>();
  const patchHooks = new Map<string, () => Promise<Response>>();
  let planSeq = 0;

  window.fetch = async (input, init) => {
    const url = typeof input === "string" ? input : input instanceof URL ? input.toString() : input.url;
    const method = (init?.method || "GET").toUpperCase();

    if (url.includes("/api/hoxi/sessions") && method === "GET") {
      for (const [dir, hook] of sessionListHooks.entries()) {
        if (url.includes(encodeURIComponent(dir)) || url.includes(dir)) {
          return hook();
        }
      }
      return Response.json([]);
    }

    if (url.includes("/api/hoxi/sessions/") && method === "PATCH") {
      const id = url.split("/api/hoxi/sessions/")[1].split("?")[0];
      const hook = patchHooks.get(id);
      if (hook) return hook();
      return Response.json({ id, title: "Patched", time: { created: 1, updated: 200 } });
    }

    if (url.includes("/api/hoxi/orchestration/plans") && method === "POST") {
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      createdRequests.push(body);
      planSeq++;
      return Response.json({
        id: `plan_sr_${planSeq}`,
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
    sessions: [{ id: sessionA, title: "A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } }],
  });

  const host = document.createElement("div");
  document.body.append(host);
  const cleanupKeys: string[] = [];

  try {
    // 1. [P1] Restore B with default A, toggle fastMode on another session, reload from localStorage, then load B's list.
    const planBJson = JSON.stringify({
      title: "Reload Safe B",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "b1", prompt: "Keep B provider after reload" }],
    });
    const keyB = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(planBJson)!, sessionB, "msg_srb:prt_srb:b0");
    cleanupKeys.push(keyB);
    clearBoundInlineConvoyPlan(keyB);
    const turnsB = [
      {
        info: { id: "msg_srb", sessionID: sessionB, role: "assistant" as const, finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_srb", sessionID: sessionB, messageID: "msg_srb", type: "text" as const, text: "```hoxi-subtasks\n" + planBJson + "\n```" }],
      },
    ];
    restoreSessionAI(sessionB, turnsB);
    setFastMode(true, sessionA); // triggers persistSessionAI()
    // Simulate reload
    setWorkspace("aiBySession", reconcile(initialSessionAI()));
    reloadSessionAIOriginsFromStorage();

    sessionListHooks.set(dirB, async () =>
      Response.json([
        { id: sessionB, title: "B", directory: dirB, projectID: "proj_b", providerID: "prov-b", modelID: "model-b", time: { created: 1, updated: 3 } },
      ])
    );
    setWorkspace("sessionIndex", sessionB, { projectID: "proj_b", managed: true, updated: 1 });
    setWorkspace("messagesBySession", sessionB, turnsB);
    markLiveStreamedAssistantMessage(sessionB, "msg_srb");
    setWorkspace("statusBySession", sessionB, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionB);

    const beforeB = createdRequests.length;
    const listsB = createProjectSessionLists();
    try {
      await listsB.load(dirB);
      await flush(6);
      assertEqual(createdRequests.length, beforeB + 1, "B resumes after reload and sidebar load");
      assertEqual(createdRequests[createdRequests.length - 1].providerID, "prov-b", "uses provider-b after reload");
      assertEqual(createdRequests[createdRequests.length - 1].model, "model-b", "uses model-b after reload");
    } finally {
      listsB.dispose();
    }

    // 2. [P2] Remote B1 -> B2 model switch updates background plan to B2.
    const planRemoteJson = JSON.stringify({
      title: "Remote Switch Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "r1", prompt: "Use switched B2 model" }],
    });
    const keyRemote = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(planRemoteJson)!, sessionRemote, "msg_rm2:prt_rm2:b0");
    cleanupKeys.push(keyRemote);
    clearBoundInlineConvoyPlan(keyRemote);
    const turnRm1 = {
      info: { id: "msg_rm1", sessionID: sessionRemote, role: "assistant" as const, providerID: "prov-b1", modelID: "model-b1", finish: "stop", time: { created: 10, completed: 20 } },
      parts: [{ id: "prt_rm1", sessionID: sessionRemote, messageID: "msg_rm1", type: "text" as const, text: "First turn" }],
    };
    const turnRm2 = {
      info: { id: "msg_rm2", sessionID: sessionRemote, role: "assistant" as const, providerID: "prov-b2", modelID: "model-b2", finish: "stop", time: { created: 30, completed: 40 } },
      parts: [{ id: "prt_rm2", sessionID: sessionRemote, messageID: "msg_rm2", type: "text" as const, text: "```hoxi-subtasks\n" + planRemoteJson + "\n```" }],
    };
    setWorkspace("sessionIndex", sessionRemote, { directory: dirRemote, projectID: "proj_rm", managed: true, updated: 40 });
    restoreSessionAI(sessionRemote, [turnRm1]);
    setWorkspace("messagesBySession", sessionRemote, [turnRm1, turnRm2]);
    restoreSessionAI(sessionRemote, [turnRm1, turnRm2]);
    markLiveStreamedAssistantMessage(sessionRemote, "msg_rm2");
    setWorkspace("statusBySession", sessionRemote, { type: "idle" });
    const beforeRm = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionRemote);
    await flush(5);
    assertEqual(createdRequests.length, beforeRm + 1, "remote-switched session auto-starts");
    assertEqual(createdRequests[createdRequests.length - 1].providerID, "prov-b2", "uses switched provider-b2");
    assertEqual(createdRequests[createdRequests.length - 1].model, "model-b2", "uses switched model-b2");

    // 3. [P2] Real InlineSubtaskPlanCard restore suspended GET + background 404 -> stale 200 discarded, Start button visible!
    const cardPlanJson = JSON.stringify({
      title: "Deleted On Server",
      concurrency: 1,
      tasks: [{ id: "d1", prompt: "Should stay unbound" }],
    });
    const cardKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(cardPlanJson)!, sessionRestore, "msg_card:prt_card:b0");
    cleanupKeys.push(cardKey);
    const deletedPlanID = "plan_sr_deleted_card";
    bindInlineConvoyPlan(cardKey, deletedPlanID);
    let resolveCard200!: (res: Response) => void;
    let cardGetCalls = 0;
    planGetHooks.set(deletedPlanID, async () => {
      cardGetCalls++;
      if (cardGetCalls === 1) {
        return new Promise<Response>((resolve) => { resolveCard200 = resolve; });
      }
      return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
    });

    setWorkspace({
      activeSessionID: sessionRestore,
      sessions: [
        { id: sessionA, title: "A", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 1 } },
        { id: sessionRestore, title: "Card Restore", directory: dirA, projectID: "proj_a", time: { created: 1, updated: 2 } },
      ],
    });
    const disposeCard = render(
      () => (
        <MarkdownBlocks
          blocks={parseMarkdownBlocks("```hoxi-subtasks\n" + cardPlanJson + "\n```")}
          blockScopeKey="msg_card:prt_card"
        />
      ),
      host
    );
    try {
      await flush(3);
      assertEqual(cardGetCalls, 1, "card restore issued GET #1");
      handleOrchestrationUpdatedEvent({ planID: deletedPlanID, parentSessionID: sessionRestore });
      await new Promise<void>((r) => setTimeout(r, 200));
      assertEqual(cardGetCalls, 2, "background refresh issued GET #2 and observed 404");

      resolveCard200(
        Response.json({
          id: deletedPlanID,
          parentSessionID: sessionRestore,
          title: "Deleted On Server",
          directory: dirA,
          concurrency: 1,
          status: "succeeded",
          createdAt: 1,
          updatedAt: 2,
          tasks: [{ id: "d1", prompt: "Should stay unbound", status: "succeeded" }],
        })
      );
      await flush(6);
      assertEqual(getCachedConvoyPlan(deletedPlanID), undefined, "stale 200 did not repopulate cache");
      assertEqual(getBoundInlineConvoyPlanID(cardKey), undefined, "stale card binding cleared");
      assertEqual(getSessionSpawnedConvoyPlans(sessionRestore).length, 0, "session plan list stayed empty");
      const startBtn = Array.from(host.querySelectorAll("button")).find((btn) =>
        btn.textContent?.includes(t("timeline.inlineSubtasksStartBtn", { count: 1 }))
      );
      assertTrue(Boolean(startBtn), "Start button remains visible instead of binding deleted succeeded plan");
    } finally {
      disposeCard();
      host.innerHTML = "";
      setWorkspace("activeSessionID", sessionA);
    }

    // 4. [P2] Stale archived session.updated event must not cancel paused autoStart.
    const staleJson = JSON.stringify({
      title: "Stale Event Survive",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "s1", prompt: "Survive stale archive event" }],
    });
    const keyStale = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(staleJson)!, sessionStaleEv, "msg_sev:prt_sev:b0");
    cleanupKeys.push(keyStale);
    clearBoundInlineConvoyPlan(keyStale);
    setWorkspace("sessionIndex", sessionStaleEv, { projectID: "proj_sev", archived: false, managed: true, updated: 100 });
    setWorkspace("messagesBySession", sessionStaleEv, [
      {
        info: { id: "msg_sev", sessionID: sessionStaleEv, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_sev", sessionID: sessionStaleEv, messageID: "msg_sev", type: "text", text: "```hoxi-subtasks\n" + staleJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionStaleEv, "msg_sev");
    setWorkspace("statusBySession", sessionStaleEv, { type: "idle" });
    autoStartLiveTurnConvoyPlans(sessionStaleEv);
    handleSessionUpsertedEvent({ id: sessionStaleEv, title: "Old Arch", projectID: "proj_sev", time: { created: 1, updated: 50, archived: 50 } });
    const beforeStale = createdRequests.length;
    indexSession({ id: sessionStaleEv, title: "Dir Ready", directory: dirStale, projectID: "proj_sev", time: { created: 1, updated: 101 } });
    await flush(5);
    assertEqual(createdRequests.length, beforeStale + 1, "paused plan survives stale archived event and starts on dir confirm");

    // 5. [P2] Same-UpdatedAt stale archived sidebar list arriving after SSE unarchive does not re-archive.
    const sameTsJson = JSON.stringify({
      title: "Same UpdatedAt Guard",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "st1", prompt: "Run after same-timestamp unarchive" }],
    });
    const keySameTs = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(sameTsJson)!, sessionSameTs, "msg_st:prt_st:b0");
    cleanupKeys.push(keySameTs);
    clearBoundInlineConvoyPlan(keySameTs);
    let resolveSameTs!: (res: Response) => void;
    sessionListHooks.set(dirSameTs, () => new Promise<Response>((resolve) => { resolveSameTs = resolve; }));
    indexSession({ id: sessionSameTs, title: "Auto Archived", directory: dirSameTs, time: { created: 1, updated: 100, archived: 500 } });
    const listsSameTs = createProjectSessionLists();
    try {
      const pendingLoad = listsSameTs.load(dirSameTs);
      await flush(2);
      handleSessionUpsertedEvent({ id: sessionSameTs, title: "Restored", directory: dirSameTs, time: { created: 1, updated: 100 } });
      resolveSameTs(
        Response.json([
          { id: sessionSameTs, title: "Auto Archived", directory: dirSameTs, time: { created: 1, updated: 100, archived: 500 } },
        ])
      );
      await pendingLoad;
      assertEqual(isSessionIDArchived(sessionSameTs), false, "same-timestamp stale list did not re-archive session");
      setWorkspace("messagesBySession", sessionSameTs, [
        {
          info: { id: "msg_st", sessionID: sessionSameTs, role: "assistant", finish: "stop", time: { created: 110, completed: 120 } },
          parts: [{ id: "prt_st", sessionID: sessionSameTs, messageID: "msg_st", type: "text", text: "```hoxi-subtasks\n" + sameTsJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sessionSameTs, "msg_st");
      setWorkspace("statusBySession", sessionSameTs, { type: "idle" });
      const beforeSameTs = createdRequests.length;
      autoStartLiveTurnConvoyPlans(sessionSameTs);
      await flush(5);
      assertEqual(createdRequests.length, beforeSameTs + 1, "unarchived session launches after stale same-timestamp list");
    } finally {
      listsSameTs.dispose();
    }

    // 6. [P2] Offline unarchive reconciled by fresh REST list; in-flight local archive protected.
    const offlineJson = JSON.stringify({
      title: "Offline Unarchive Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "off1", prompt: "Run after reconnect reconcile" }],
    });
    const keyOffline = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(offlineJson)!, sessionOffline, "msg_off:prt_off:b0");
    cleanupKeys.push(keyOffline);
    clearBoundInlineConvoyPlan(keyOffline);
    indexSession({ id: sessionOffline, title: "Offline", directory: dirOffline, time: { created: 1, updated: 200 } });
    await archiveSession(sessionOffline, dirOffline);
    assertEqual(isSessionIDArchived(sessionOffline), true, "locally archived first");
    sessionListHooks.set(dirOffline, async () =>
      Response.json([{ id: sessionOffline, title: "Remote Unarchived", directory: dirOffline, time: { created: 1, updated: 200 } }])
    );
    const listsOff = createProjectSessionLists();
    try {
      await listsOff.load(dirOffline);
      assertEqual(isSessionIDArchived(sessionOffline), false, "fresh REST list reconciles offline unarchive");
      setWorkspace("messagesBySession", sessionOffline, [
        {
          info: { id: "msg_off", sessionID: sessionOffline, role: "assistant", finish: "stop", time: { created: 210, completed: 220 } },
          parts: [{ id: "prt_off", sessionID: sessionOffline, messageID: "msg_off", type: "text", text: "```hoxi-subtasks\n" + offlineJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sessionOffline, "msg_off");
      setWorkspace("statusBySession", sessionOffline, { type: "idle" });
      const beforeOff = createdRequests.length;
      autoStartLiveTurnConvoyPlans(sessionOffline);
      await flush(5);
      assertEqual(createdRequests.length, beforeOff + 1, "reconciled session launches new plan");
    } finally {
      listsOff.dispose();
    }

    let releasePendingPatch!: (res: Response) => void;
    patchHooks.set(sessionPendingArch, () => new Promise<Response>((resolve) => { releasePendingPatch = resolve; }));
    indexSession({ id: sessionPendingArch, title: "Pending", directory: dirOffline, time: { created: 1, updated: 250 } });
    const pendingArchPromise = archiveSession(sessionPendingArch, dirOffline);
    sessionListHooks.set(dirOffline, async () =>
      Response.json([{ id: sessionPendingArch, title: "Pending", directory: dirOffline, time: { created: 1, updated: 250 } }])
    );
    const listsPend = createProjectSessionLists();
    try {
      await listsPend.load(dirOffline);
      assertEqual(isSessionIDArchived(sessionPendingArch), true, "in-flight local archive stays protected");
    } finally {
      listsPend.dispose();
      releasePendingPatch(Response.json({ id: sessionPendingArch, title: "Pending", directory: dirOffline, time: { created: 1, updated: 250, archived: 300 } }));
      await pendingArchPromise;
    }

    // 7. [P3] >512 draft eviction overflow in old turn never blocks new card in same session.
    clearSessionInterrupted(sessionOvf);
    clearSessionLiveStreamedMessages(sessionOvf);
    forgetSessionInlineConvoyDrafts(sessionOvf);
    setWorkspace("sessionIndex", sessionOvf, { directory: dirOvf, managed: true, updated: 1 });
    const ovfDummy = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Ovf", autoStart: true, concurrency: 1, tasks: [{ id: "x1", prompt: "Old" }] })
    )!;
    markLiveStreamedAssistantMessage(sessionOvf, "msg_ovf_old");
    for (let i = 0; i < 730; i++) {
      updateInlineSubtaskCardDraft(
        `${sessionOvf}::msg_ovf_old:prt_${i}:b0::Ovf::x1:::ovf${i}`,
        ovfDummy,
        (prev) => ({ ...prev, autoReport: false })
      );
    }
    consumeLiveStreamedAssistantMessage(sessionOvf, "msg_ovf_old");
    const freshOvfJson = JSON.stringify({
      title: "Fresh After Overflow",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "n1", prompt: "Launch cleanly" }],
    });
    const freshOvfKey = computeSubtaskPlanCardKey(parseSubtaskPlanBlock(freshOvfJson)!, sessionOvf, "msg_ovf_new:prt_new:b0");
    cleanupKeys.push(freshOvfKey);
    clearBoundInlineConvoyPlan(freshOvfKey);
    setWorkspace("messagesBySession", sessionOvf, [
      {
        info: { id: "msg_ovf_new", sessionID: sessionOvf, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
        parts: [{ id: "prt_new", sessionID: sessionOvf, messageID: "msg_ovf_new", type: "text", text: "```hoxi-subtasks\n" + freshOvfJson + "\n```" }],
      },
    ]);
    markLiveStreamedAssistantMessage(sessionOvf, "msg_ovf_new");
    setWorkspace("statusBySession", sessionOvf, { type: "idle" });
    const beforeOvf = createdRequests.length;
    autoStartLiveTurnConvoyPlans(sessionOvf);
    await flush(5);
    assertEqual(createdRequests.length, beforeOvf + 1, "new card in same session auto-starts cleanly after >512 draft overflow");

    return [
      "All 7 extended reload/sync/concurrency/archive/overflow browser regressions passed",
    ];
  } finally {
    for (const k of cleanupKeys) clearBoundInlineConvoyPlan(k);
    for (const sid of [sessionA, sessionB, sessionRemote, sessionRestore, sessionStaleEv, sessionSameTs, sessionOffline, sessionPendingArch, sessionOvf]) {
      forgetPendingSessionAI(sid);
      forgetSessionInlineConvoyDrafts(sid);
      clearSessionLiveStreamedMessages(sid);
    }
    host.remove();
    window.fetch = originalFetch;
  }
}
