// web/src/__tests__/orchestration-sync-guards.test.ts
// Regression tests for reload, cross-device sync, concurrent restore/refresh,
// stale archive ordering, same-timestamp list races, offline unarchive
// reconciliation, and high-volume draft eviction scoping.
import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import {
  archiveSession,
  autoStartLiveTurnConvoyPlans,
  bindInlineConvoyPlan,
  buildConvoyCompletionSummaryPrompt,
  buildConvoyConflictResolutionPrompt,
  canMergeConvoyPlan,
  canRetryConvoyPlan,
  clearBoundInlineConvoyPlan,
  clearInlineSubtaskCardDraft,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  consumeLiveStreamedAssistantMessage,
  createProjectSessionLists,
  fetchConvoyPlan,
  forgetPendingSessionAI,
  forgetSessionInlineConvoyDrafts,
  getBoundInlineConvoyPlanID,
  getCachedConvoyPlan,
  getSessionSpawnedConvoyPlans,
  handleOrchestrationUpdatedEvent,
  handleSessionUpsertedEvent,
  indexSession,
  indexedSession,
  initialSessionAI,
  isConvoyPlanSettled,
  isLiveStreamedAssistantMessage,
  isMoreAdvancedConvoyPlan,
  isSessionIDArchived,
  isSessionModelInheritedFromDefault,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  reloadSessionAIOriginsFromStorage,
  requiresManualConfirmForInlineCard,
  resolveConvoyModelForSession,
  restoreInlineConvoyPlan,
  restoreSessionAI,
  SESSION_AI_KEY,
  setCachedProjectSessions,
  setFastMode,
  setWorkspace,
  updateInlineSubtaskCardDraft,
  updateSessionAI,
  type ConvoyPlan,
  workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function makeMemoryStorage(): Storage {
  const map = new Map<string, string>();
  return {
    get length() { return map.size; },
    clear: () => map.clear(),
    getItem: (k) => map.get(k) ?? null,
    key: (i) => [...map.keys()][i] ?? null,
    removeItem: (k) => { map.delete(k); },
    setItem: (k, v) => { map.set(k, String(v)); },
  };
}

describe("orchestration reload, cross-device sync, stale archive, and turn-scoped eviction guards", () => {
  it("[P1] never promotes default-inherited session models to user choice across reload or >512 restores", () => {
    const saved = structuredClone(unwrap(workspace));
    const storageDescriptor = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
    const storage = makeMemoryStorage();
    Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
    const sidA = "ses_reload_fg_a";
    const sidB = "ses_reload_bg_b";
    const sidBCustom = "ses_reload_bg_b_custom";
    const sidOther = "ses_reload_other_x";
    const churnIDs: string[] = [];
    try {
      setWorkspace({
        rootDir: "/proj-a",
        activeSessionID: sidA,
        defaultAI: { agent: "build", model: { providerID: "prov-a", modelID: "model-a" }, effort: "" },
      });
      setWorkspace("aiBySession", reconcile({}));

      // 1. Restore B with empty turns (inherits default A), then toggle fastMode on an unrelated session X.
      restoreSessionAI(sidB, [
        { info: { id: "m_b0", sessionID: sidB, role: "assistant", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      assertEqual(isSessionModelInheritedFromDefault(sidB), true, "B starts with default-inherited model");
      setFastMode(true, sidOther);
      const rawPersisted = JSON.parse(storage.getItem(SESSION_AI_KEY) || "{}") as Record<string, unknown>;
      assertEqual(sidB in rawPersisted, false, "pure default-inherited B must not be written to localStorage");

      // Simulate full page reload from localStorage
      setWorkspace("aiBySession", reconcile(initialSessionAI()));
      reloadSessionAIOriginsFromStorage();
      setCachedProjectSessions("/proj-b", [
        { id: sidB, title: "B", directory: "/proj-b", providerID: "prov-b", modelID: "model-b", time: { created: 1, updated: 2 } },
      ]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b", model: "model-b" },
        "after reload, B still resolves its real provider-b/model-b instead of global default A"
      );

      // 2. Even if fastMode is toggled on B itself (must persist fastMode), reload keeps model origin as default.
      restoreSessionAI(sidBCustom, [
        { info: { id: "m_bc0", sessionID: sidBCustom, role: "assistant", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      setFastMode(true, sidBCustom);
      setWorkspace("aiBySession", reconcile(initialSessionAI()));
      reloadSessionAIOriginsFromStorage();
      assertEqual(workspace.aiBySession[sidBCustom]?.fastMode, true, "B's own fastMode survives reload");
      assertEqual(isSessionModelInheritedFromDefault(sidBCustom), true, "B's default model origin survives reload");
      setCachedProjectSessions("/proj-bc", [
        { id: sidBCustom, title: "BC", directory: "/proj-bc", providerID: "prov-bc", modelID: "model-bc", time: { created: 1, updated: 2 } },
      ]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidBCustom),
        { providerID: "prov-bc", model: "model-bc" },
        "customized-fastMode B still ignores inherited global default A after reload"
      );

      // 3. Without reload, restoring 515 additional sessions evicts B's synthetic fallback along with its origin.
      restoreSessionAI(sidB, [
        { info: { id: "m_b0", sessionID: sidB, role: "assistant", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      for (let i = 0; i < 515; i++) {
        const cid = `ses_reload_churn_${i}`;
        churnIDs.push(cid);
        restoreSessionAI(cid, []);
      }
      assertEqual(workspace.aiBySession[sidB], undefined, "evicting origin also evicts synthetic aiBySession fallback");
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b", model: "model-b" },
        "after >512 restores, B still resolves provider-b/model-b and never falls back to A"
      );
    } finally {
      for (const id of [sidA, sidB, sidBCustom, sidOther, ...churnIDs]) forgetPendingSessionAI(id);
      setWorkspace(reconcile(saved));
      if (storageDescriptor) Object.defineProperty(globalThis, "localStorage", storageDescriptor);
      else Reflect.deleteProperty(globalThis, "localStorage");
      reloadSessionAIOriginsFromStorage();
    }
  });

  it("[P2] tracks history-inferred models separately from local user choices so remote B1 -> B2 switches propagate", () => {
    const saved = structuredClone(unwrap(workspace));
    const storageDescriptor = Object.getOwnPropertyDescriptor(globalThis, "localStorage");
    const storage = makeMemoryStorage();
    Object.defineProperty(globalThis, "localStorage", { configurable: true, value: storage });
    const sidA = "ses_remote_fg_a";
    const sidB = "ses_remote_bg_b";
    try {
      setWorkspace({
        rootDir: "/proj-a",
        activeSessionID: sidA,
        defaultAI: { agent: "build", model: { providerID: "prov-a", modelID: "model-a" }, effort: "" },
      });
      setWorkspace("aiBySession", reconcile({}));

      const turnB1 = {
        info: {
          id: "msg_b_1",
          sessionID: sidB,
          role: "assistant" as const,
          providerID: "prov-b1",
          modelID: "model-b1",
          time: { created: 10, completed: 20 },
        },
        parts: [],
      };
      const turnB2 = {
        info: {
          id: "msg_b_2",
          sessionID: sidB,
          role: "assistant" as const,
          providerID: "prov-b2",
          modelID: "model-b2",
          time: { created: 30, completed: 40 },
        },
        parts: [],
      };

      // Round 1: desktop restores B1 from history (no local user pick)
      setWorkspace("messagesBySession", sidB, [turnB1]);
      restoreSessionAI(sidB, [turnB1]);
      assertDeepEqual(resolveConvoyModelForSession(sidB), { providerID: "prov-b1", model: "model-b1" });

      // Round 2: another device switches B to B2 -> live turn arrives BEFORE restoreSessionAI runs
      setWorkspace("messagesBySession", sidB, [turnB1, turnB2]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b2", model: "model-b2" },
        "latest transcript turn B2 wins immediately over history-inferred B1"
      );

      // Subsequent restoreSessionAI updates aiBySession[B] to B2 as well
      restoreSessionAI(sidB, [turnB1, turnB2]);
      assertDeepEqual(workspace.aiBySession[sidB]?.model, { providerID: "prov-b2", modelID: "model-b2" });

      // Survives reload: Round 3 switching to B3 still updates
      setWorkspace("aiBySession", reconcile(initialSessionAI()));
      reloadSessionAIOriginsFromStorage();
      const turnB3 = {
        info: {
          id: "msg_b_3",
          sessionID: sidB,
          role: "assistant" as const,
          providerID: "prov-b3",
          modelID: "model-b3",
          time: { created: 50, completed: 60 },
        },
        parts: [],
      };
      setWorkspace("messagesBySession", sidB, [turnB1, turnB2, turnB3]);
      restoreSessionAI(sidB, [turnB1, turnB2, turnB3]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b3", model: "model-b3" },
        "history origin survives reload so subsequent remote switches still propagate"
      );

      // Explicit local user choice pins the model against subsequent history restores
      updateSessionAI({ model: { providerID: "prov-local", modelID: "model-local" } }, sidB);
      const turnB4 = {
        info: {
          id: "msg_b_4",
          sessionID: sidB,
          role: "assistant" as const,
          providerID: "prov-b4",
          modelID: "model-b4",
          time: { created: 70, completed: 80 },
        },
        parts: [],
      };
      setWorkspace("messagesBySession", sidB, [turnB1, turnB2, turnB3, turnB4]);
      restoreSessionAI(sidB, [turnB1, turnB2, turnB3, turnB4]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-local", model: "model-local" },
        "explicit local user model selection is preserved"
      );
    } finally {
      forgetPendingSessionAI(sidB);
      setWorkspace(reconcile(saved));
      if (storageDescriptor) Object.defineProperty(globalThis, "localStorage", storageDescriptor);
      else Reflect.deleteProperty(globalThis, "localStorage");
      reloadSessionAIOriginsFromStorage();
    }
  });

  it("[P2] discards stale 200 during concurrent restoreInlineConvoyPlan + background 404 (both arrival orders)", async () => {
    const origFetch = globalThis.fetch;
    const sid = "ses_restore_race_404";
    const parsed = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Race Plan", concurrency: 1, tasks: [{ id: "t1", prompt: "Do work" }] })
    )!;
    const key1 = computeSubtaskPlanCardKey(parsed, sid, "msg_r1:prt_r1:b0");
    const legacy1 = computeLegacySubtaskPlanCardKey(parsed, sid);
    const key2 = computeSubtaskPlanCardKey(parsed, sid, "msg_r2:prt_r2:b0");
    const legacy2 = computeLegacySubtaskPlanCardKey(parsed, sid);

    try {
      // Order A: restore GET suspended, background refresh hits 404 first, then restore GET returns stale 200.
      let resolveOld200A!: (res: Response) => void;
      let callsA = 0;
      // Other store timers can fire during the race. Only the two GETs for
      // this plan may consume a response slot or install a deferred resolver.
      globalThis.fetch = (async (input, init) => {
        if (String(input) !== "/api/hoxi/orchestration/plans/plan_race_404_a" || (init?.method ?? "GET") !== "GET") {
          return origFetch(input, init);
        }
        callsA++;
        if (callsA === 1) return new Promise<Response>((resolve) => { resolveOld200A = resolve; });
        return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      }) as typeof fetch;

      bindInlineConvoyPlan(key1, "plan_race_404_a");
      const restorePromiseA = restoreInlineConvoyPlan(parsed, sid, key1, legacy1);
      handleOrchestrationUpdatedEvent({ planID: "plan_race_404_a", parentSessionID: sid });
      await new Promise<void>((r) => setTimeout(r, 190));
      assertEqual(callsA, 2, "restore and event refresh both fetched plan A");

      resolveOld200A(
        Response.json({
          id: "plan_race_404_a",
          parentSessionID: sid,
          title: "Race Plan",
          directory: "/repo",
          concurrency: 1,
          status: "succeeded",
          createdAt: 1,
          updatedAt: 2,
          tasks: [{ id: "t1", prompt: "Do work", status: "succeeded" }],
        })
      );
      const restoredA = await restorePromiseA;
      assertEqual(restoredA, null, "restore must return null instead of rebinding a 404-evicted plan");
      assertEqual(getBoundInlineConvoyPlanID(key1), undefined, "stale card binding is cleared");
      assertEqual(getCachedConvoyPlan("plan_race_404_a"), undefined, "deleted plan stays absent from cache");
      assertEqual(getSessionSpawnedConvoyPlans(sid).length, 0, "deleted plan stays absent from session list");

      // Order B: restore GET resolves stale 200 while newer background refresh is still in flight, then refresh gets 404.
      let resolveOld200B!: (res: Response) => void;
      let resolveNew404B!: (res: Response) => void;
      let callsB = 0;
      globalThis.fetch = (async (input, init) => {
        if (String(input) !== "/api/hoxi/orchestration/plans/plan_race_404_b" || (init?.method ?? "GET") !== "GET") {
          return origFetch(input, init);
        }
        callsB++;
        if (callsB === 1) return new Promise<Response>((resolve) => { resolveOld200B = resolve; });
        if (callsB !== 2) throw new Error("unexpected additional refresh of plan B");
        return new Promise<Response>((resolve) => { resolveNew404B = resolve; });
      }) as typeof fetch;

      bindInlineConvoyPlan(key2, "plan_race_404_b");
      const restorePromiseB = restoreInlineConvoyPlan(parsed, sid, key2, legacy2);
      const bgPromiseB = fetchConvoyPlan("plan_race_404_b").catch(() => null);
      resolveOld200B(
        Response.json({
          id: "plan_race_404_b",
          parentSessionID: sid,
          title: "Race Plan",
          directory: "/repo",
          concurrency: 1,
          status: "succeeded",
          createdAt: 1,
          updatedAt: 2,
          tasks: [],
        })
      );
      await new Promise<void>((r) => setTimeout(r, 10));
      assertEqual(callsB, 2, "only the restore and background refresh fetched plan B");
      resolveNew404B(new Response(JSON.stringify({ error: "not found" }), { status: 404 }));
      const [restoredB] = await Promise.all([restorePromiseB, bgPromiseB]);
      assertEqual(restoredB, null, "coalesced stale 200 must also discard when newer in-flight fetch gets 404");
      assertEqual(getBoundInlineConvoyPlanID(key2), undefined, "card binding cleared on coalesced 404");
      assertEqual(getCachedConvoyPlan("plan_race_404_b"), undefined, "cache stays empty");
    } finally {
      clearBoundInlineConvoyPlan(key1);
      clearBoundInlineConvoyPlan(key2);
      globalThis.fetch = origFetch;
    }
  });

  it("[P2] ignores stale archived SSE events before revoking paused autoStart, rejects same-timestamp stale archived lists, and reconciles offline unarchives while protecting in-flight local archives", async () => {
    const saved = structuredClone(unwrap(workspace));
    const origFetch = globalThis.fetch;
    const origListSessions = hoxiAPI.listSessions;
    const origArchiveSession = hoxiAPI.archiveSession;
    const created: Array<Record<string, unknown>> = [];
    const sidStaleEv = "ses_stale_arch_ev";
    const sidSameTs = "ses_same_ts_list";
    const sidOffline = "ses_offline_unarch";
    const sidPending = "ses_inflight_local_arch";

    globalThis.fetch = (async (input, init) => {
      if (init?.method !== "POST" || String(input).split("?")[0] !== "/api/hoxi/orchestration/plans") return Response.json([]);
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      created.push(body);
      return Response.json({
        id: `plan_arch_${created.length}`,
        parentSessionID: body.parentSessionID,
        title: String(body.title || "Convoy"),
        directory: String(body.directory || ""),
        concurrency: 1,
        status: "running",
        createdAt: 1,
        updatedAt: 1,
        tasks: [],
      });
    }) as typeof fetch;

    const planJson = JSON.stringify({
      title: "Archive Guard Plan",
      autoStart: true,
      concurrency: 1,
      tasks: [{ id: "a1", prompt: "Verify archive state" }],
    });

    try {
      setWorkspace({ rootDir: "/proj-fg", activeProjectID: "proj_fg", activeSessionID: "ses_fg_other" });

      // 1. [P2] Stale archived session.updated arriving after newer unarchive must NOT revoke paused plan.
      setWorkspace("sessionIndex", sidStaleEv, { projectID: "proj_se", archived: false, managed: true, updated: 100 });
      setWorkspace("messagesBySession", sidStaleEv, [
        {
          info: { id: "msg_se", sessionID: sidStaleEv, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
          parts: [{ id: "prt_se", sessionID: sidStaleEv, messageID: "msg_se", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sidStaleEv, "msg_se");
      setWorkspace("statusBySession", sidStaleEv, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sidStaleEv);
      assertEqual(created.length, 0, "pauses until directory is confirmed");

      handleSessionUpsertedEvent({
        id: sidStaleEv,
        title: "Stale Archived Event",
        projectID: "proj_se",
        time: { created: 1, updated: 50, archived: 50 },
      });
      assertEqual(isSessionIDArchived(sidStaleEv), false, "index keeps newer unarchived state");
      assertEqual(isLiveStreamedAssistantMessage(sidStaleEv, "msg_se"), true, "stale archived event must not clear live turn");

      // Directory confirmation resumes paused autoStart -> 1 request
      indexSession({
        id: sidStaleEv,
        title: "Fresh Dir",
        directory: "/proj-se",
        projectID: "proj_se",
        time: { created: 1, updated: 101 },
      });
      await new Promise<void>((r) => setTimeout(r, 15));
      assertEqual(created.length, 1, "paused plan survives stale archived event and launches when directory arrives");
      assertEqual(created[0].directory, "/proj-se");

      // 2. [P2] Same-UpdatedAt stale archived sidebar list arriving after SSE unarchive must NOT flip back to archived.
      const dirSameTs = "/proj-same-ts";
      let resolveSameTsList!: (list: any[]) => void;
      hoxiAPI.listSessions = async (dir) => {
        if (dir === dirSameTs) {
          return new Promise((resolve) => { resolveSameTsList = resolve; });
        }
        return [];
      };
      indexSession({ id: sidSameTs, title: "Auto Archived", directory: dirSameTs, time: { created: 1, updated: 100, archived: 500 } });
      const lists = createProjectSessionLists();
      try {
        const listLoad = lists.load(dirSameTs);
        await new Promise<void>((r) => setTimeout(r, 5));
        // Auto-unarchive SSE event arrives while listSessions is in flight, keeping UpdatedAt = 100!
        handleSessionUpsertedEvent({
          id: sidSameTs,
          title: "Auto Restored",
          directory: dirSameTs,
          time: { created: 1, updated: 100 },
        });
        assertEqual(isSessionIDArchived(sidSameTs), false, "SSE unarchive marks session unarchived");

        // Now the older list response with identical updated=100 and archived=500 lands
        resolveSameTsList([
          { id: sidSameTs, title: "Auto Archived", directory: dirSameTs, time: { created: 1, updated: 100, archived: 500 } },
        ]);
        await listLoad;
        assertEqual(indexedSession(sidSameTs)?.archived, false, "same-timestamp older list cannot overwrite unarchive SSE event");
        assertEqual(isSessionIDArchived(sidSameTs), false, "session remains unarchived after stale list lands");

        setWorkspace("messagesBySession", sidSameTs, [
          {
            info: { id: "msg_st", sessionID: sidSameTs, role: "assistant", finish: "stop", time: { created: 110, completed: 120 } },
            parts: [{ id: "prt_st", sessionID: sidSameTs, messageID: "msg_st", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
          },
        ]);
        markLiveStreamedAssistantMessage(sidSameTs, "msg_st");
        setWorkspace("statusBySession", sidSameTs, { type: "idle" });
        const beforeSameTs = created.length;
        autoStartLiveTurnConvoyPlans(sidSameTs);
        await new Promise<void>((r) => setTimeout(r, 15));
        assertEqual(created.length, beforeSameTs + 1, "new turn auto-starts after stale same-timestamp list");
      } finally {
        lists.dispose();
      }

      // 3. [P2] Offline unarchive by another device reconciled by fresh REST list; in-flight local archive protected.
      const dirRec = "/proj-reconcile";
      hoxiAPI.archiveSession = async (id, archived) => ({
        id,
        title: "Synced",
        directory: dirRec,
        time: { created: 1, updated: 200, ...(archived ? { archived: 200 } : {}) },
      });
      indexSession({ id: sidOffline, title: "Offline Arch", directory: dirRec, time: { created: 1, updated: 200 } });
      await archiveSession(sidOffline, dirRec);
      assertEqual(workspace.archivedSessionIDs.includes(sidOffline), true, "local archive flag recorded");
      assertEqual(isSessionIDArchived(sidOffline), true, "archived after local archiveSession");

      // Reconnect: fresh REST list says sidOffline is now unarchived (no SSE unarchive event received)
      hoxiAPI.listSessions = async () => [
        { id: sidOffline, title: "Unarchived Remotely", directory: dirRec, time: { created: 1, updated: 200 } },
      ];
      const listsRec = createProjectSessionLists();
      try {
        await listsRec.load(dirRec);
        assertEqual(indexedSession(sidOffline)?.archived, false, "fresh REST list sets index archived=false");
        assertEqual(workspace.archivedSessionIDs.includes(sidOffline), false, "fresh REST list reconciles stale local archived flag");
        assertEqual(isSessionIDArchived(sidOffline), false, "session is recognized as unarchived without SSE event");

        setWorkspace("messagesBySession", sidOffline, [
          {
            info: { id: "msg_off", sessionID: sidOffline, role: "assistant", finish: "stop", time: { created: 210, completed: 220 } },
            parts: [{ id: "prt_off", sessionID: sidOffline, messageID: "msg_off", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
          },
        ]);
        markLiveStreamedAssistantMessage(sidOffline, "msg_off");
        setWorkspace("statusBySession", sidOffline, { type: "idle" });
        const beforeOff = created.length;
        autoStartLiveTurnConvoyPlans(sidOffline);
        await new Promise<void>((r) => setTimeout(r, 15));
        assertEqual(created.length, beforeOff + 1, "reconciled session auto-starts new plan");
      } finally {
        listsRec.dispose();
      }

      // Protection for in-flight local archiveSession
      let releaseArchivePatch!: (info: any) => void;
      hoxiAPI.archiveSession = () => new Promise((resolve) => { releaseArchivePatch = resolve; });
      indexSession({ id: sidPending, title: "Pending Arch", directory: dirRec, time: { created: 1, updated: 250 } });
      const pendingArch = archiveSession(sidPending, dirRec);
      hoxiAPI.listSessions = async () => [
        { id: sidPending, title: "Still Unarchived On Server", directory: dirRec, time: { created: 1, updated: 250 } },
      ];
      const listsPending = createProjectSessionLists();
      try {
        await listsPending.load(dirRec);
        handleSessionUpsertedEvent({ id: sidPending, title: "Still Unarchived", directory: dirRec, time: { created: 1, updated: 250 } });
        assertEqual(isSessionIDArchived(sidPending), true, "in-flight local archive must not be cleared by concurrent REST list or SSE");
        assertEqual(workspace.archivedSessionIDs.includes(sidPending), true, "local archive flag preserved while PATCH is in flight");
      } finally {
        listsPending.dispose();
        releaseArchivePatch({ id: sidPending, title: "Pending Arch", directory: dirRec, time: { created: 1, updated: 250, archived: 300 } });
        await pendingArch;
      }
    } finally {
      clearSessionLiveStreamedMessages(sidStaleEv);
      clearSessionLiveStreamedMessages(sidSameTs);
      clearSessionLiveStreamedMessages(sidOffline);
      clearSessionLiveStreamedMessages(sidPending);
      hoxiAPI.listSessions = origListSessions;
      hoxiAPI.archiveSession = origArchiveSession;
      globalThis.fetch = origFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("[P3] scopes manual-confirm overflow to affected turns so new cards in the same session still auto-start", async () => {
    const saved = structuredClone(unwrap(workspace));
    const origFetch = globalThis.fetch;
    const sid = "ses_overflow_turn_scope";
    const created: Array<Record<string, unknown>> = [];
    const dummyPlan = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Overflow Plan", autoStart: true, concurrency: 1, tasks: [{ id: "o1", prompt: "Run task" }] })
    )!;

    globalThis.fetch = (async (input, init) => {
      if (init?.method !== "POST" || String(input).split("?")[0] !== "/api/hoxi/orchestration/plans") return Response.json([]);
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      created.push(body);
      return Response.json({
        id: `plan_ovf_${created.length}`,
        parentSessionID: body.parentSessionID,
        title: String(body.title || "Convoy"),
        directory: String(body.directory || ""),
        concurrency: 1,
        status: "running",
        createdAt: 1,
        updatedAt: 1,
        tasks: [],
      });
    }) as typeof fetch;

    try {
      setWorkspace({ rootDir: "/proj-ovf", activeSessionID: sid });
      setWorkspace("sessionIndex", sid, { directory: "/proj-ovf", managed: true, updated: 1 });
      clearSessionInterrupted(sid);
      clearSessionLiveStreamedMessages(sid);
      forgetSessionInlineConvoyDrafts(sid);

      // Force >512 evictions inside ONE live message `msg_overflow_old` so manualConfirmRequiredKeys overflows into turn fallback,
      // while keeping another live turn `msg_other_live` intact in inlineDraftByKey.
      const overflowMsg = "msg_overflow_old";
      const otherLiveMsg = "msg_other_live";
      markLiveStreamedAssistantMessage(sid, overflowMsg);
      markLiveStreamedAssistantMessage(sid, otherLiveMsg);
      const firstEvictedKey = `${sid}::${overflowMsg}:prt_0:b0::Overflow Plan::o1:::ov0`;
      for (let i = 0; i < 730; i++) {
        const k = `${sid}::${overflowMsg}:prt_${i}:b0::Overflow Plan::o1:::ov${i}`;
        updateInlineSubtaskCardDraft(k, dummyPlan, (prev) => ({ ...prev, autoReport: false }));
      }
      const intactSameTurnBeforeOverflow = `${sid}::${overflowMsg}:prt_600:b0::Overflow Plan::o1:::ov600`;
      const intactOtherLiveKey = `${sid}::${otherLiveMsg}:prt_keep:b0::Overflow Plan::o1:::other`;
      updateInlineSubtaskCardDraft(intactOtherLiveKey, dummyPlan, (prev) => ({ ...prev, autoReport: false }));

      assertEqual(requiresManualConfirmForInlineCard(firstEvictedKey, sid), true, "overflowed evicted card still requires manual confirm");
      // Even reopening editor on the overflowed evicted card keeps manual confirmation pinned
      updateInlineSubtaskCardDraft(firstEvictedKey, dummyPlan, (prev) => ({ ...prev, editing: true }));
      updateInlineSubtaskCardDraft(firstEvictedKey, dummyPlan, (prev) => ({ ...prev, editing: false }));
      assertEqual(requiresManualConfirmForInlineCard(firstEvictedKey, sid), true, "reopening editor on overflowed evicted card keeps manual confirm");
      assertEqual(requiresManualConfirmForInlineCard(intactSameTurnBeforeOverflow, sid), false, "intact un-evicted draft from before overflow is not blocked");
      assertEqual(requiresManualConfirmForInlineCard(intactOtherLiveKey, sid), false, "intact draft in another live turn of the same session is not blocked");

      // Finish old message, then start a brand-new message `msg_fresh_turn` in the SAME session
      consumeLiveStreamedAssistantMessage(sid, overflowMsg);
      const freshPlanJson = JSON.stringify({
        title: "Fresh Turn Plan",
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "f1", prompt: "Fresh task after overflow" }],
      });
      const freshParsed = parseSubtaskPlanBlock(freshPlanJson)!;
      const freshKey = computeSubtaskPlanCardKey(freshParsed, sid, "msg_fresh_turn:prt_fresh:b0");
      setWorkspace("messagesBySession", sid, [
        {
          info: { id: "msg_fresh_turn", sessionID: sid, role: "assistant", finish: "stop", time: { created: 10, completed: 20 } },
          parts: [{ id: "prt_fresh", sessionID: sid, messageID: "msg_fresh_turn", type: "text", text: "```hoxi-subtasks\n" + freshPlanJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sid, "msg_fresh_turn");
      setWorkspace("statusBySession", sid, { type: "idle" });
      assertEqual(requiresManualConfirmForInlineCard(freshKey, sid), false, "brand-new turn in same session is never poisoned by old turn overflow");

      autoStartLiveTurnConvoyPlans(sid);
      await new Promise<void>((r) => setTimeout(r, 15));
      assertEqual(created.length, 1, "new card in same session auto-starts cleanly after old >512 draft overflow");
      assertEqual(created[0].parentSessionID, sid);
      clearBoundInlineConvoyPlan(freshKey);
    } finally {
      forgetSessionInlineConvoyDrafts(sid);
      clearSessionLiveStreamedMessages(sid);
      globalThis.fetch = origFetch;
      setWorkspace(reconcile(saved));
    }
  });

  it("tracks finalizeTurnStatus settlement, ordering, and anti-clobber conflict prompts", () => {
    assertEqual(
      isConvoyPlanSettled({ status: "failed", finalizeStatus: "dispatched", finalizeTurnStatus: "running" }),
      false,
      "plan with running parent wrap-up turn is not yet settled"
    );
    assertEqual(
      isConvoyPlanSettled({ status: "failed", finalizeStatus: "dispatched", finalizeTurnStatus: "completed" }),
      true,
      "plan settles once parent wrap-up turn completes"
    );
    assertEqual(
      isConvoyPlanSettled({ status: "failed", finalizeStatus: "dispatched", finalizeTurnStatus: "failed" }),
      true,
      "plan settles once parent wrap-up turn fails"
    );

    const basePlan: ConvoyPlan = {
      id: "plan_turn_order",
      baseCommits: { "/tmp/haodiaoyu": "abcdef123456" },
      parentSessionID: "ses_turn_order",
      title: "Declutter",
      directory: "/tmp/haodiaoyu",
      concurrency: 2,
      isolated: true,
      status: "failed",
      finalizeStatus: "dispatched",
      finalizeTurnStatus: "running",
      finalizedAt: 1000,
      createdAt: 500,
      updatedAt: 1000,
      tasks: [
        { id: "a", prompt: "edit footer", status: "succeeded", sessionID: "ses_a" },
        { id: "b", prompt: "verify", status: "failed", error: "could not combine prerequisite changes: merge conflict" },
      ],
    };
    const completedPlan: ConvoyPlan = {
      ...basePlan,
      finalizeTurnStatus: "completed",
      finalizeCompletedAt: 1200,
    };
    assertEqual(isMoreAdvancedConvoyPlan(completedPlan, basePlan), true, "completed wrap-up turn advances over running");
    assertEqual(isMoreAdvancedConvoyPlan(basePlan, completedPlan), false, "running wrap-up turn must not regress completed");
    assertEqual(canRetryConvoyPlan(basePlan), false);
    assertEqual(canRetryConvoyPlan(completedPlan), true);
    assertEqual(canMergeConvoyPlan({ ...basePlan, status: "succeeded" }), false);
    assertEqual(canMergeConvoyPlan({ ...completedPlan, status: "succeeded" }), true);

    const summaryPrompt = buildConvoyCompletionSummaryPrompt(basePlan);
    assertTrue(summaryPrompt.includes("git -C <worktree> diff"), "unmerged isolated summary prompt warns to diff-merge");
    assertTrue(summaryPrompt.includes("Never blindly copy"), "unmerged isolated summary prompt forbids blind file copy");
    const refused = buildConvoyCompletionSummaryPrompt({ ...completedPlan, status: "succeeded", mergeError: "worktree missing" });
    assertTrue(refused.includes("Do not manually integrate") && !refused.includes("diff <base>"));

    const conflictPrompt = buildConvoyConflictResolutionPrompt(basePlan, "merge conflict: FishingFooter.vue");
    for (const prompt of [summaryPrompt, conflictPrompt]) {
      assertTrue(prompt.includes("abcdef123456") && prompt.includes("diff <base> --") && prompt.includes("ls-files --others --exclude-standard"));
    }
    assertTrue(conflictPrompt.includes("Never blindly overwrite"), "conflict prompt forbids overwriting newer workspace commits");
  });
});
