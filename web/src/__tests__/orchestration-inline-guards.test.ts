// web/src/__tests__/orchestration-inline-guards.test.ts
import {
  autoStartLiveTurnConvoyPlans,
  clearBoundInlineConvoyPlan,
  clearInlineSubtaskCardDraft,
  clearManualConfirmForInlineCard,
  clearSessionInterrupted,
  clearSessionLiveStreamedMessages,
  computeSubtaskPlanCardKey,
  extractVisibleAssistantText,
  fetchConvoyPlan,
  getBoundInlineConvoyPlanID,
  getCachedConvoyPlan,
  getInlineSubtaskCardDraft,
  getSessionSpawnedConvoyPlans,
  indexSession,
  indexSessions,
  isLiveStreamedAssistantMessage,
  isSessionIDArchived,
  isSessionModelInheritedFromDefault,
  isSubtaskPlanCodeBlockLang,
  markLiveStreamedAssistantMessage,
  parseSubtaskPlanBlock,
  prepareInlineConvoyPlanRequest,
  registerSubtaskMarkdownBlockExtractor,
  removeSessionFromStore,
  requiresManualConfirmForInlineCard,
  resolveConvoyModelForSession,
  restoreSessionAI,
  setCachedProjectSessions,
  setWorktreeMetaIfChanged,
  setWorkspace,
  startInlineConvoyPlan,
  updateInlineSubtaskCardDraft,
  updateSessionAI,
  workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, assertTrue, describe, it } from "./test-harness";

function installTestExtractor(): void {
  registerSubtaskMarkdownBlockExtractor((text, baseScope) => {
    const visible = extractVisibleAssistantText(text);
    const out: Array<{ code: string; blockScopeKey: string }> = [];
    const re = /(?:^|\n)([`~]{3,})([^\n]*)\n([\s\S]*?)\n\1(?=\n|$)/g;
    let idx = 0;
    for (const m of visible.matchAll(re)) {
      const lang = (m[2] || "").trim().split(/\s+/)[0];
      if (isSubtaskPlanCodeBlockLang(lang)) {
        out.push({ code: m[3] || "", blockScopeKey: `${baseScope}:b${idx}` });
      }
      idx++;
    }
    return out;
  });
}

describe("inline convoy model attribution, archive/list resume, per-task validation, eviction, and delete guards", () => {
  it("resolves convoy model from the owning background session and never borrows foreground selectedModel", () => {
    const prevRoot = workspace.rootDir;
    const prevActiveSid = workspace.activeSessionID;
    const prevDefaultAI = workspace.defaultAI;
    const sidA = "ses_model_fg_a";
    const sidB = "ses_model_bg_b";
    const sidC = "ses_model_bg_c";
    const sidD = "ses_model_bg_d";
    try {
      setWorkspace({
        rootDir: "/proj-a",
        activeSessionID: sidA,
        defaultAI: { agent: "build", model: { providerID: "prov-default", modelID: "model-default" }, effort: "" },
      });
      setWorkspace("aiBySession", sidA, {
        agent: "build",
        model: { providerID: "prov-a", modelID: "model-a" },
        effort: "",
      });
      // Session B has model recorded on its assistant turn, not cached in aiBySession
      setWorkspace("messagesBySession", sidB, [
        {
          info: {
            id: "msg_b1",
            sessionID: sidB,
            role: "assistant",
            providerID: "prov-b",
            modelID: "model-b",
            time: { created: 10, completed: 20 },
          },
          parts: [],
        },
      ]);
      // Session C has no local model metadata anywhere -> omit providerID/model so backend inherits parent
      setWorkspace("messagesBySession", sidC, [
        {
          info: { id: "msg_c1", sessionID: sidC, role: "assistant", time: { created: 10, completed: 20 } },
          parts: [],
        },
      ]);
      // Session D has model metadata in cached project session list
      setCachedProjectSessions("/proj-d", [
        {
          id: sidD,
          title: "D",
          directory: "/proj-d",
          providerID: "prov-d",
          modelID: "model-d",
          time: { created: 1, updated: 2 },
        },
      ]);

      assertDeepEqual(
        resolveConvoyModelForSession(sidA),
        { providerID: "prov-a", model: "model-a" },
        "foreground session A resolves its configured model"
      );
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b", model: "model-b" },
        "background session B resolves its turn provider/model instead of foreground A"
      );
      assertDeepEqual(
        resolveConvoyModelForSession(sidC),
        {},
        "background session C without local model omits providerID/model so backend inherits parent"
      );
      assertDeepEqual(
        resolveConvoyModelForSession(sidD),
        { providerID: "prov-d", model: "model-d" },
        "background session D resolves provider/model from cached session list"
      );
    } finally {
      setWorkspace({
        rootDir: prevRoot,
        activeSessionID: prevActiveSid,
        defaultAI: prevDefaultAI,
      });
    }
  });

  it("revokes paused autoStart when an archived update arrives, and resumes when REST session list confirms directory", async () => {
    const origFetch = globalThis.fetch;
    const prevRoot = workspace.rootDir;
    const prevProjectID = workspace.activeProjectID;
    const prevActiveSid = workspace.activeSessionID;
    const prevSessions = workspace.sessions;
    const sidA = "ses_resume_fg_a";
    const sidArchived = "ses_paused_archived";
    const sidRest = "ses_paused_rest_list";
    const created: Array<Record<string, unknown>> = [];

    installTestExtractor();
    globalThis.fetch = (async (input, init) => {
      if (init?.method !== "POST" || String(input).split("?")[0] !== "/api/hoxi/orchestration/plans") return Response.json([]);
      const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
      created.push(body);
      return Response.json({
        id: `plan_resume_${created.length}`,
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
      setWorkspace({
        rootDir: "/proj-a",
        activeProjectID: "proj_a",
        activeSessionID: sidA,
        sessions: [{ id: sidA, title: "A", directory: "/proj-a", projectID: "proj_a", time: { created: 1, updated: 1 } }],
      });

      const planJson = JSON.stringify({
        title: "Paused BG Plan",
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "t1", prompt: "Do background work" }],
      });

      // 1. Archived session update with directory must revoke instead of launching
      setWorkspace("sessionIndex", sidArchived, { projectID: "proj_arch", managed: true, updated: 1 });
      setWorkspace("messagesBySession", sidArchived, [
        {
          info: { id: "msg_arch", sessionID: sidArchived, role: "assistant", finish: "stop", time: { created: 1, completed: 2 } },
          parts: [{ id: "prt_arch", sessionID: sidArchived, messageID: "msg_arch", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sidArchived, "msg_arch");
      setWorkspace("statusBySession", sidArchived, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sidArchived);
      assertEqual(created.length, 0, "unconfirmed directory pauses archived candidate");

      indexSession({
        id: sidArchived,
        title: "Archived B",
        directory: "/proj-arch",
        projectID: "proj_arch",
        time: { created: 1, updated: 2, archived: 999 },
      });
      await new Promise<void>((r) => setTimeout(r, 10));
      assertEqual(created.length, 0, "archived session event with directory must emit 0 create requests");
      assertEqual(isLiveStreamedAssistantMessage(sidArchived, "msg_arch"), false, "archived session live turn is revoked");

      // 2. REST list indexing confirms directory and immediately resumes paused autoStart
      setWorkspace("sessionIndex", sidRest, { projectID: "proj_rest", managed: true, updated: 1 });
      setWorkspace("messagesBySession", sidRest, [
        {
          info: {
            id: "msg_rest",
            sessionID: sidRest,
            role: "assistant",
            providerID: "prov-rest",
            modelID: "model-rest",
            finish: "stop",
            time: { created: 1, completed: 2 },
          },
          parts: [{ id: "prt_rest", sessionID: sidRest, messageID: "msg_rest", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sidRest, "msg_rest");
      setWorkspace("statusBySession", sidRest, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sidRest);
      assertEqual(created.length, 0, "unconfirmed directory pauses REST list candidate");

      indexSessions([
        {
          id: sidRest,
          title: "Restored via list",
          directory: "/proj-rest",
          projectID: "proj_rest",
          time: { created: 1, updated: 3 },
        },
      ]);
      await new Promise<void>((r) => setTimeout(r, 15));
      assertEqual(created.length, 1, "indexSessions confirming directory immediately resumes paused autoStart");
      assertEqual(created[0].directory, "/proj-rest", "resumed plan uses confirmed directory");
      assertEqual(created[0].providerID, "prov-rest", "resumed plan uses session's own provider");
      assertEqual(created[0].model, "model-rest", "resumed plan uses session's own model");

      // Subsequent identical SSE session.updated does not duplicate
      indexSession({
        id: sidRest,
        title: "Restored via list",
        directory: "/proj-rest",
        projectID: "proj_rest",
        time: { created: 1, updated: 4 },
      });
      await new Promise<void>((r) => setTimeout(r, 10));
      assertEqual(created.length, 1, "subsequent SSE update creates 0 duplicates");
    } finally {
      clearSessionLiveStreamedMessages(sidArchived);
      clearSessionLiveStreamedMessages(sidRest);
      setWorkspace({
        rootDir: prevRoot,
        activeProjectID: prevProjectID,
        activeSessionID: prevActiveSid,
        sessions: prevSessions,
      });
      globalThis.fetch = origFetch;
    }
  });

  it("blocks invalid dependsOn ([null]) even after editing an unrelated task until that task's depends field is edited", () => {
    const raw = JSON.stringify({
      title: "Null dep plan",
      autoStart: true,
      concurrency: 1,
      tasks: [
        { id: "build", prompt: "Build app" },
        { id: "deploy", prompt: "Deploy app", dependsOn: [null] },
      ],
    });
    const parsed = parseSubtaskPlanBlock(raw)!;
    assertDeepEqual(parsed.validationError, { error: "invalid-dependencies", taskID: "deploy" });
    assertDeepEqual(parsed.tasks[1].dependsOn, ["null"], "null dependsOn entry is preserved visibly");
    assertDeepEqual(parsed.invalidDependencyTaskIndices, [1], "tracks exact invalid-dependency task index");

    const key = computeSubtaskPlanCardKey(parsed, "ses_dep_check", "msg_dep:prt_dep:b0");
    try {
      // Edit unrelated task-0 prompt (sets tasksEdited: true, leaves task-1 dependsInvalid: true)
      updateInlineSubtaskCardDraft(key, parsed, (prev) => ({
        ...prev,
        tasksEdited: true,
        tasks: prev.tasks.map((item, idx) => (idx === 0 ? { ...item, prompt: "Edited build prompt" } : item)),
      }));
      const stillBlocked = prepareInlineConvoyPlanRequest({
        parsed,
        cardKey: key,
        sessionID: "ses_dep_check",
        directory: "/repo",
      });
      assertTrue("error" in stillBlocked, "editing unrelated task must NOT clear task-1 invalid dependency error");
      assertDeepEqual(stillBlocked, { error: { error: "invalid-dependencies", taskID: "deploy" } });

      // Editing task-1's depends field clears its dependsInvalid flag and allows valid submission
      updateInlineSubtaskCardDraft(key, parsed, (prev) => ({
        ...prev,
        tasksEdited: true,
        tasks: prev.tasks.map((item, idx) =>
          idx === 1 ? { ...item, depends: "build", dependsInvalid: false } : item
        ),
      }));
      const fixed = prepareInlineConvoyPlanRequest({
        parsed,
        cardKey: key,
        sessionID: "ses_dep_check",
        directory: "/repo",
      });
      assertTrue("request" in fixed, "fixing the invalid task's depends field allows preparation to succeed");
    } finally {
      clearInlineSubtaskCardDraft(key);
    }
  });

  it("retains live pending card drafts across 205 historical draft updates, and downgrades to manual confirm if live churn forces eviction", () => {
    const sid = "ses_evict_guard";
    const dummyPlan = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Plan", autoStart: true, concurrency: 1, tasks: [{ id: "t1", prompt: "Run" }] })
    )!;
    const liveKey = computeSubtaskPlanCardKey(dummyPlan, sid, "msg_live_keep:prt_1:b0");
    const churnKeys: string[] = [];
    const liveChurnKeys: string[] = [];
    clearSessionInterrupted(sid);
    clearSessionLiveStreamedMessages(sid);
    try {
      // 1. Live pending draft survives 205 non-live draft writes
      markLiveStreamedAssistantMessage(sid, "msg_live_keep");
      updateInlineSubtaskCardDraft(liveKey, dummyPlan, (prev) => ({ ...prev, autoReport: false }));
      for (let i = 0; i < 205; i++) {
        const k = `ses_hist_${i}::msg_hist_${i}:prt_1:b0::Plan::t1:::h${i}`;
        churnKeys.push(k);
        updateInlineSubtaskCardDraft(k, dummyPlan, (prev) => ({ ...prev, title: `Hist ${i}` }));
      }
      const retained = getInlineSubtaskCardDraft(liveKey);
      assertTrue(Boolean(retained), "live pending draft is not evicted by 205 non-live drafts");
      assertEqual(retained?.autoReport, false, "autoReport=false survives 205 non-live draft updates");

      // 2. If 205 other LIVE drafts force eviction of liveKey, it requires manual confirmation (never silently re-enables autoMerge=true)
      for (let i = 0; i < 205; i++) {
        const msgID = `msg_live_churn_${i}`;
        markLiveStreamedAssistantMessage(sid, msgID);
        const k = `${sid}::${msgID}:prt_1:b0::Plan::t1:::lc${i}`;
        liveChurnKeys.push(k);
        updateInlineSubtaskCardDraft(k, dummyPlan, (prev) => ({ ...prev, autoReport: false }));
      }
      assertEqual(getInlineSubtaskCardDraft(liveKey), null, "bounded cap enforced under >200 simultaneous live drafts");
      assertEqual(
        requiresManualConfirmForInlineCard(liveKey, sid),
        true,
        "evicted customized live draft is downgraded to manual confirmation"
      );
    } finally {
      clearInlineSubtaskCardDraft(liveKey);
      for (const k of churnKeys) clearInlineSubtaskCardDraft(k);
      for (const k of liveChurnKeys) clearInlineSubtaskCardDraft(k);
      clearSessionLiveStreamedMessages(sid);
    }
  });

  it("invalidates in-flight inline convoy creates when parent session is deleted so late responses never write back", async () => {
    const origFetch = globalThis.fetch;
    const sidDel = "ses_delete_inflight_parent";
    const key = `${sidDel}::msg_del:prt_del:b0::Test::t1:::delhash`;
    let resolvePost!: (res: Response) => void;
    globalThis.fetch = (async () =>
      new Promise<Response>((resolve) => {
        resolvePost = resolve;
      })) as typeof fetch;

    try {
      setWorkspace("sessions", [
        ...workspace.sessions,
        { id: sidDel, title: "To Delete", directory: "/repo", time: { created: 1, updated: 1 } },
      ]);
      const pending = startInlineConvoyPlan(key, {
        directory: "/repo",
        parentSessionID: sidDel,
        concurrency: 1,
        tasks: [{ id: "t1", prompt: "Work" }],
      });

      // Delete parent session BEFORE the create response arrives
      removeSessionFromStore(sidDel);

      resolvePost(
        Response.json({
          id: "plan_late_after_delete",
          parentSessionID: sidDel,
          title: "Late Plan",
          directory: "/repo",
          concurrency: 1,
          status: "running",
          createdAt: 1,
          updatedAt: 1,
          tasks: [{ id: "t1", prompt: "Work", status: "running" }],
        })
      );
      await pending;

      assertEqual(
        getBoundInlineConvoyPlanID(key),
        undefined,
        "late create response after session deletion must not write card binding"
      );
      assertEqual(
        getSessionSpawnedConvoyPlans(sidDel).length,
        0,
        "late create response after session deletion must not write into session plan list"
      );
      assertEqual(
        getCachedConvoyPlan("plan_late_after_delete"),
        undefined,
        "late create response after session deletion must not populate convoy cache"
      );
    } finally {
      clearBoundInlineConvoyPlan(key);
      globalThis.fetch = origFetch;
    }
  });

  it("ignores default-restored aiBySession fallback and incomplete provider-only turns for background sessions", () => {
    const prevRoot = workspace.rootDir;
    const prevActiveSid = workspace.activeSessionID;
    const prevDefaultAI = workspace.defaultAI;
    const sidA = "ses_default_fg_a";
    const sidB = "ses_default_bg_b";
    const sidPartial = "ses_partial_model_c";
    const sidOnlyPartial = "ses_partial_only_d";
    try {
      setWorkspace({
        rootDir: "/proj-a",
        activeSessionID: sidA,
        defaultAI: { agent: "build", model: { providerID: "prov-a", modelID: "model-a" }, effort: "" },
      });
      // History for background B returns first with no model -> restoreSessionAI fills defaultAI.model
      restoreSessionAI(sidB, [
        { info: { id: "m_b0", sessionID: sidB, role: "assistant", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      assertEqual(isSessionModelInheritedFromDefault(sidB), true, "fallback restore marks default-inherited model");
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        {},
        "before sidebar returns real model, default-inherited background session omits providerID/model"
      );

      // Sidebar later returns B's real provider/model
      setCachedProjectSessions("/proj-b", [
        { id: sidB, title: "B", directory: "/proj-b", providerID: "prov-b", modelID: "model-b", time: { created: 1, updated: 2 } },
      ]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-b", model: "model-b" },
        "real cached session model wins over default-inherited aiBySession fallback"
      );

      // Explicit user model change clears inherited-default flag
      updateSessionAI({ model: { providerID: "prov-user", modelID: "model-user" } }, sidB);
      assertEqual(isSessionModelInheritedFromDefault(sidB), false, "explicit user selection clears inherited flag");
      assertDeepEqual(
        resolveConvoyModelForSession(sidB),
        { providerID: "prov-user", model: "model-user" },
        "explicit user model wins"
      );

      // Incomplete turn record (providerID only) must NOT override complete cached parent pair
      setCachedProjectSessions("/proj-partial", [
        { id: sidPartial, title: "Partial", directory: "/proj-partial", providerID: "prov-b", modelID: "model-b", time: { created: 1, updated: 2 } },
      ]);
      setWorkspace("messagesBySession", sidPartial, [
        { info: { id: "m_p1", sessionID: sidPartial, role: "assistant", providerID: "prov-c", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidPartial),
        { providerID: "prov-b", model: "model-b" },
        "provider-only turn is skipped in favor of complete cached provider+model pair"
      );

      // If no complete pair exists anywhere, omit both providerID and model
      setWorkspace("messagesBySession", sidOnlyPartial, [
        { info: { id: "m_po1", sessionID: sidOnlyPartial, role: "assistant", providerID: "prov-c", time: { created: 1, completed: 2 } }, parts: [] },
      ]);
      assertDeepEqual(
        resolveConvoyModelForSession(sidOnlyPartial),
        {},
        "incomplete provider-only metadata omits both providerID and model"
      );
    } finally {
      setWorkspace({
        rootDir: prevRoot,
        activeSessionID: prevActiveSid,
        defaultAI: prevDefaultAI,
      });
    }
  });

  it("keeps manual-confirm requirement across editor reopen, honors unarchive over stale cache, resumes on worktree dir, stays O(1) on long lists, and drops out-of-order fetchConvoyPlan 200 after 404", async () => {
    const origFetch = globalThis.fetch;
    const prevRoot = workspace.rootDir;
    const prevActiveSid = workspace.activeSessionID;
    const prevSessions = workspace.sessions;
    const sid = "ses_order_checks";
    const sidUnarch = "ses_unarch_stale_cache";
    const sidWt = "ses_wt_resume";
    const created: Array<Record<string, unknown>> = [];
    const dummyPlan = parseSubtaskPlanBlock(
      JSON.stringify({ title: "Order Plan", autoStart: true, concurrency: 1, tasks: [{ id: "t1", prompt: "Run" }] })
    )!;
    const liveKey = computeSubtaskPlanCardKey(dummyPlan, sid, "msg_ev_reopen:prt_1:b0");
    const liveChurnKeys: string[] = [];

    installTestExtractor();
    try {
      // 1. Reopening editor (Edit -> Done) does NOT clear manual-confirm requirement after live eviction
      clearSessionInterrupted(sid);
      clearSessionLiveStreamedMessages(sid);
      markLiveStreamedAssistantMessage(sid, "msg_ev_reopen");
      updateInlineSubtaskCardDraft(liveKey, dummyPlan, (prev) => ({ ...prev, autoReport: false }));
      for (let i = 0; i < 205; i++) {
        const m = `msg_reopen_churn_${i}`;
        markLiveStreamedAssistantMessage(sid, m);
        const k = `${sid}::${m}:prt_1:b0::Order Plan::t1:::rc${i}`;
        liveChurnKeys.push(k);
        updateInlineSubtaskCardDraft(k, dummyPlan, (prev) => ({ ...prev, autoReport: false }));
      }
      assertEqual(requiresManualConfirmForInlineCard(liveKey, sid), true, "evicted live draft requires manual confirmation");
      updateInlineSubtaskCardDraft(liveKey, dummyPlan, (prev) => ({ ...prev, editing: true }));
      updateInlineSubtaskCardDraft(liveKey, dummyPlan, (prev) => ({ ...prev, editing: false }));
      assertEqual(
        requiresManualConfirmForInlineCard(liveKey, sid),
        true,
        "opening and closing editor without clicking Start must keep manual-confirm requirement"
      );
      clearManualConfirmForInlineCard(liveKey);
      assertEqual(requiresManualConfirmForInlineCard(liveKey, sid), false, "explicit Start clears manual-confirm requirement");

      // 2. Unarchive SSE event overrides stale archived sidebar cache and survives stale older REST snapshots
      setCachedProjectSessions("/proj-unarch", [
        { id: sidUnarch, title: "Old Archived", directory: "/proj-unarch", time: { created: 1, updated: 2, archived: 100 } },
      ]);
      indexSession({ id: sidUnarch, title: "Old Archived", directory: "/proj-unarch", time: { created: 1, updated: 2, archived: 100 } });
      assertEqual(isSessionIDArchived(sidUnarch), true, "archived session is initially recognized as archived");
      indexSession({ id: sidUnarch, title: "Unarchived", directory: "/proj-unarch", time: { created: 1, updated: 5 } });
      assertEqual(isSessionIDArchived(sidUnarch), false, "unarchive event clears archive state even when sidebar cache is stale");
      indexSession({ id: sidUnarch, title: "Stale Snapshot", directory: "/proj-unarch", time: { created: 1, updated: 2, archived: 100 } });
      assertEqual(isSessionIDArchived(sidUnarch), false, "older stale REST snapshot cannot overwrite newer unarchive event");

      // 3. Worktree status confirming directory immediately resumes paused autoStart
      globalThis.fetch = (async (input, init) => {
        if (init?.method !== "POST" || String(input).split("?")[0] !== "/api/hoxi/orchestration/plans") return Response.json([]);
        const body = JSON.parse(String(init?.body || "{}")) as Record<string, unknown>;
        created.push(body);
        return Response.json({
          id: `plan_wt_${created.length}`,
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
        title: "WT Resume Plan",
        autoStart: true,
        concurrency: 1,
        tasks: [{ id: "wt1", prompt: "Run in isolated worktree" }],
      });
      setWorkspace("sessionIndex", sidWt, { projectID: "proj_wt", managed: true, updated: 1 });
      setWorkspace("messagesBySession", sidWt, [
        {
          info: { id: "msg_wt", sessionID: sidWt, role: "assistant", finish: "stop", time: { created: 1, completed: 2 } },
          parts: [{ id: "prt_wt", sessionID: sidWt, messageID: "msg_wt", type: "text", text: "```hoxi-subtasks\n" + planJson + "\n```" }],
        },
      ]);
      markLiveStreamedAssistantMessage(sidWt, "msg_wt");
      setWorkspace("statusBySession", sidWt, { type: "idle" });
      autoStartLiveTurnConvoyPlans(sidWt);
      assertEqual(created.length, 0, "worktree session pauses before directory is known");
      setWorktreeMetaIfChanged(sidWt, {
        sessionID: sidWt,
        isolated: true,
        directory: "/proj-wt/.hoxi/worktrees/ses_wt",
        createdAt: "2026-12-11T00:00:00Z",
      });
      await new Promise<void>((r) => setTimeout(r, 15));
      assertEqual(created.length, 1, "worktree directory confirmation resumes paused autoStart");
      assertEqual(created[0].directory, "/proj-wt/.hoxi/worktrees/ses_wt", "uses confirmed worktree directory");

      // 4. Refreshing 500 unchanged sessions performs 0 linear scans of workspace.sessions when idle
      clearSessionLiveStreamedMessages(sid);
      clearSessionLiveStreamedMessages(sidWt);
      const longList = Array.from({ length: 500 }, (_, i) => ({
        id: `ses_perf_${i}`,
        title: `S${i}`,
        directory: "/proj-perf",
        time: { created: 1, updated: 1 },
      }));
      indexSessions(longList);
      let idReads = 0;
      const proxiedSessions = longList.map((s) =>
        new Proxy(s, {
          get(target, prop, receiver) {
            if (prop === "id") idReads++;
            return Reflect.get(target, prop, receiver);
          },
        })
      );
      setWorkspace("sessions", proxiedSessions);
      idReads = 0;
      indexSessions(longList);
      assertEqual(idReads, 0, "refreshing 500 unchanged sessions must not linearly scan workspace.sessions");

      // 5. Out-of-order fetchConvoyPlan: slow 200 resolving AFTER newer 404 must not repopulate shared cache
      let resolveOld200!: (res: Response) => void;
      let fetchCount = 0;
      globalThis.fetch = (async () => {
        fetchCount++;
        if (fetchCount === 1) {
          return new Promise<Response>((resolve) => {
            resolveOld200 = resolve;
          });
        }
        return new Response(JSON.stringify({ error: "not found" }), { status: 404 });
      }) as typeof fetch;

      const p1 = fetchConvoyPlan("plan_ooo_404");
      let got404 = false;
      try {
        await fetchConvoyPlan("plan_ooo_404");
      } catch {
        got404 = true;
      }
      assertEqual(got404, true, "second fetch observes 404");
      assertEqual(getCachedConvoyPlan("plan_ooo_404"), undefined, "404 clears shared cache");

      resolveOld200(
        Response.json({
          id: "plan_ooo_404",
          title: "Stale Running",
          directory: "/repo",
          concurrency: 1,
          status: "running",
          createdAt: 1,
          updatedAt: 1,
          tasks: [],
        })
      );
      let staleRejected404 = false;
      try {
        await p1;
      } catch (err) {
        staleRejected404 = String(err).includes("HTTP 404");
      }
      assertEqual(
        staleRejected404,
        true,
        "stale 200 resolving after newer 404 must be discarded before returning to caller"
      );
      assertEqual(
        getCachedConvoyPlan("plan_ooo_404"),
        undefined,
        "stale 200 resolving after newer 404 must not resurrect deleted plan in shared cache"
      );
    } finally {
      clearInlineSubtaskCardDraft(liveKey);
      for (const k of liveChurnKeys) clearInlineSubtaskCardDraft(k);
      clearSessionLiveStreamedMessages(sid);
      clearSessionLiveStreamedMessages(sidUnarch);
      clearSessionLiveStreamedMessages(sidWt);
      setWorkspace({ rootDir: prevRoot, activeSessionID: prevActiveSid, sessions: prevSessions });
      globalThis.fetch = origFetch;
    }
  });
});
