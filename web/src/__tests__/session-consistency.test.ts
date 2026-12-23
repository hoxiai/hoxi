import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { SessionInfo } from "../services/sse-types";
import {
  applyManagedStatusSnapshot, applyStreamFrameBatch, archiveSession,
  cancelPendingSessionMessageLoads, captureSessionIndexSnapshotSeq,
  classifyLatestTurnOutcome, clearQuestionRecords, clearSessionGoal, fetchConvoyPlan, fetchConvoyPlans,
  forgetPendingSessionAI, getCachedConvoyPlan, handleIncomingPermissionRequest, handleSessionUpsertedEvent,
  indexSessionFromEvent, indexedSession, indexSessions, isActionableApprovalSession,
  isLiveStreamedAssistantMessage, isLocalArchivePending, isSessionArchived,
  isSessionIDArchived, markSessionDeleted, parseSubtaskPlanBlock,
  prepareInlineConvoyPlanRequest, recordSessionConvoyPlan, registerSessionIndexListener,
  reconcileSessionsInPlace, replyQuestionRequest, resolveConvoyModelForSession,
  resolveInlineConvoyDirectory, restoreSessionAI, retryConvoyPlan, sessionGoal,
  setWorkspace, settleIdleSessionTurn, syncPendingPermissions, syncPendingQuestions,
  toggleHighRiskExemption, unarchiveSession, updateSessionAI, workspace, writeSessionGoal,
} from "../store/workspace";
import { approvalPolicy } from "../store/approval-mode";
import type { ApprovalPolicy, ApprovalPolicyState } from "../services/api";
import type { ConvoyPlan } from "../services/orchestration-api";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

const info = (id: string, directory: string, model: string, updated: number): SessionInfo =>
  ({ id, title: id, directory, projectID: "p", providerID: model, modelID: model, time: { created: 1, updated } });
const turn = (sid: string, model: string, created: number) => ({
  info: { id: "msg_" + created, sessionID: sid, role: "assistant" as const, providerID: model, modelID: model, time: { created } },
  parts: [],
});
function deferred<T>() {
  let resolve!: (value: T) => void;
  const promise = new Promise<T>(r => { resolve = r; });
  return { promise, resolve };
}

describe("Session consistency across asynchronous writers", () => {
  for (const source of ["event", "list"] as const) {
    it(`keeps the latest confirmed worktree when an older ${source} arrives`, () => {
      const saved = structuredClone(unwrap(workspace));
      try {
        const sid = "ses_dir_" + source;
        const tree = "/p/.hoxi/worktrees/" + sid;
        const before = captureSessionIndexSnapshotSeq();
        setWorkspace({ rootDir: "/other", activeProjectID: "other", activeSessionID: "ses_else" });
        setWorkspace("worktreeBySession", sid, { sessionID: sid, directory: "/p", isolated: false, createdAt: "" });
        handleSessionUpsertedEvent({ ...info(sid, tree, "B", 30), sandboxMode: "worktree" });
        if (source === "event") handleSessionUpsertedEvent(info(sid, "/p", "A", 20));
        else indexSessions([info(sid, "/p", "A", 30)], { snapshotSeq: before });
        assertEqual(resolveInlineConvoyDirectory(sid), tree);
        assertEqual(indexedSession(sid)?.directory, tree);
      } finally { setWorkspace(reconcile(saved)); }
    });
  }

  it("keeps the pending reply and session title when an older event or equal-time list arrives", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      const sid = "ses_reply_order", row = info(sid, "/p", "B", 30);
      setWorkspace({ rootDir: "/p", activeProjectID: "p", sessions: [] });
      const seq = captureSessionIndexSnapshotSeq();
      handleSessionUpsertedEvent({ ...row, title: "Current", awaitingReply: true });
      handleSessionUpsertedEvent({ ...row, time: { created: 1, updated: 20 } });
      assertEqual(workspace.awaitingReplyBySession[sid], true);
      reconcileSessionsInPlace([row], { snapshotSeq: seq });
      assertEqual(workspace.awaitingReplyBySession[sid], true);
      assertEqual(workspace.sessions[0]?.awaitingReply, true);
      assertEqual(workspace.sessions[0]?.title, "Current");
      reconcileSessionsInPlace([row], { snapshotSeq: captureSessionIndexSnapshotSeq() });
      assertEqual(workspace.awaitingReplyBySession[sid], false);
    } finally { setWorkspace(reconcile(saved)); }
  });

  it("uses the newer parent model across history and live session metadata, while honoring a local override", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      const sid = "ses_source_order";
      setWorkspace({ rootDir: "/other", activeProjectID: "other", activeSessionID: "ses_else" });
      const older = [turn(sid, "B1", 10)];
      setWorkspace("messagesBySession", sid, older);
      restoreSessionAI(sid, older);
      handleSessionUpsertedEvent(info(sid, "/p", "B2", 20));
      restoreSessionAI(sid, older);
      assertDeepEqual(resolveConvoyModelForSession(sid), { providerID: "B2", model: "B2" });
      const newer = [turn(sid, "B3", 30)];
      setWorkspace("messagesBySession", sid, newer);
      assertDeepEqual(resolveConvoyModelForSession(sid), { providerID: "B3", model: "B3" });
      restoreSessionAI(sid, newer);
      setWorkspace("messagesBySession", sid, []);
      handleSessionUpsertedEvent(info(sid, "/p", "B2", 30));
      assertEqual(resolveConvoyModelForSession(sid).model, "B3", "a list row tied with an evicted turn cannot override it");
      updateSessionAI({ model: { providerID: "local", modelID: "local" } }, sid);
      assertEqual(resolveConvoyModelForSession(sid).model, "local");
    } finally { setWorkspace(reconcile(saved)); }
  });

  it("uses the same archive state in background rows and task execution", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      const sid = "ses_archive_row";
      const row = { ...info(sid, "/p", "B", 10), time: { created: 1, updated: 10, archived: 12 } };
      handleSessionUpsertedEvent(row);
      assertEqual(isActionableApprovalSession(sid), false);
      handleSessionUpsertedEvent(info(sid, "/p", "B", 20));
      assertEqual(isActionableApprovalSession(sid), true);
      assertEqual(isSessionIDArchived(sid), false);
      assertEqual(isSessionArchived(row), false);
    } finally { setWorkspace(reconcile(saved)); }
  });

  it("an older unarchive acknowledgement cannot clear the newer archive operation", async () => {
    const saved = structuredClone(unwrap(workspace));
    const original = hoxiAPI.archiveSession;
    const a = deferred<SessionInfo>(), b = deferred<SessionInfo>();
    try {
      const sid = "ses_quick_archive", row = info(sid, "/p", "B", 20);
      const sent: boolean[] = [];
      hoxiAPI.archiveSession = (_sid, archived) => {
        sent.push(archived);
        return archived ? b.promise : a.promise;
      };
      const unarchived = unarchiveSession(sid, "/p");
      const archived = archiveSession(sid, "/p");
      assertDeepEqual(sent, [false]);
      a.resolve(row);
      await unarchived;
      const protectedDuringPatch = isLocalArchivePending(sid);
      b.resolve({ ...row, time: { ...row.time, archived: 22 } });
      await archived;
      assertDeepEqual(sent, [false, true]);
      assertEqual(protectedDuringPatch, true);
      assertEqual(indexedSession(sid)?.archived, true);
    } finally { hoxiAPI.archiveSession = original; setWorkspace(reconcile(saved)); }
  });

  it("a delayed retry response cannot resurrect a plan removed by a newer read", async () => {
    const original = globalThis.fetch;
    const late = deferred<Response>();
    const id = "plan_gone_on_retry";
    try {
      globalThis.fetch = (_i, init) => init?.method === "POST" ? late.promise :
        Promise.resolve(Response.json({ error: "gone" }, { status: 404 }));
      const retry = retryConvoyPlan(id).catch(() => null);
      await fetchConvoyPlan(id).catch(() => null);
      late.resolve(Response.json({ id, status: "running", tasks: [], updatedAt: 3 }));
      assertEqual(await retry, null);
      assertEqual(getCachedConvoyPlan(id), undefined);
    } finally { globalThis.fetch = original; }
  });

  it("applies a fresher list snapshot (updated > event) without self-poisoning after an earlier SSE event", () => {
    const saved = structuredClone(unwrap(workspace));
    try {
      const sid = "ses_fresh_list_after_event";
      const tree = `/p/.hoxi/worktrees/${sid}`;
      setWorkspace({ rootDir: "/p", activeProjectID: "p", sessions: [] });
      const snapSeq = captureSessionIndexSnapshotSeq();
      // Earlier SSE event bumps eventSeq > snapSeq with updated=100
      handleSessionUpsertedEvent({ ...info(sid, "/p", "A", 100), awaitingReply: false });
      assertEqual(Boolean(workspace.awaitingReplyBySession[sid]), false);
      // List snapshot started earlier in seq order, but server returned a strictly newer row (updated=200)
      reconcileSessionsInPlace(
        [{ ...info(sid, tree, "B", 200), sandboxMode: "worktree", awaitingReply: true }],
        { snapshotSeq: snapSeq }
      );
      assertEqual(workspace.awaitingReplyBySession[sid], true, "fresher list snapshot must update awaitingReply");
      assertEqual(workspace.sessions[0]?.awaitingReply, true, "session row reflects fresher awaitingReply");
      assertEqual(workspace.worktreeBySession[sid]?.directory, tree, "fresher list snapshot updates worktree");
    } finally { setWorkspace(reconcile(saved)); }
  });

  it("fires session-index listeners only after reconcileSessionsInPlace populates workspace.sessions", () => {
    const saved = structuredClone(unwrap(workspace));
    let observedInSessions = false;
    const sid = "ses_listener_order";
    const unsub = registerSessionIndexListener((ids) => {
      if (ids.includes(sid)) {
        observedInSessions = workspace.sessions.some((s) => s.id === sid);
      }
    });
    try {
      setWorkspace({ rootDir: "/p", activeProjectID: "p", sessions: [] });
      reconcileSessionsInPlace([info(sid, "/p", "B", 50)]);
      assertEqual(observedInSessions, true, "listener sees newly reconciled session in workspace.sessions");
    } finally {
      unsub();
      setWorkspace(reconcile(saved));
    }
  });

  it("settleIdleSessionTurn awaits settled message refresh before running post-settlement queue drain", async () => {
    const saved = structuredClone(unwrap(workspace));
    const origGetMessages = hoxiAPI.getMessages;
    const origGetDiff = hoxiAPI.getSessionDiff;
    const origGetStatus = hoxiAPI.getWorktreeStatus;
    const msgGate = deferred<Awaited<ReturnType<typeof hoxiAPI.getMessages>>>();
    const order: string[] = [];
    const sid = "ses_idle_settle_order";
    try {
      setWorkspace({
        rootDir: "/p",
        activeProjectID: "p",
        activeSessionID: sid,
        sessions: [info(sid, "/p", "B", 10)],
        statusBySession: { [sid]: { type: "idle" } },
      });
      hoxiAPI.getMessages = () => msgGate.promise;
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.getWorktreeStatus = async () => ({
        sessionID: sid,
        isolated: false,
        directory: "/p",
        dirty: false,
        changedFiles: 0,
        uncommittedLines: 0,
        additions: 0,
        deletions: 0,
      });
      settleIdleSessionTurn(sid, {
        wasBusy: true,
        onSettled: () => order.push("settled"),
      });
      assertDeepEqual(order, [], "onSettled must wait until getMessages resolves");
      msgGate.resolve([]);
      await new Promise((r) => setTimeout(r, 20));
      assertDeepEqual(order, ["settled"], "onSettled runs after settled transcript refresh");
    } finally {
      hoxiAPI.getMessages = origGetMessages;
      hoxiAPI.getSessionDiff = origGetDiff;
      hoxiAPI.getWorktreeStatus = origGetStatus;
      setWorkspace(reconcile(saved));
    }
  });

  it("writes fresher fetchConvoyPlans through cache and accepts same-ms terminal transitions", async () => {
    const original = globalThis.fetch;
    const id = "plan_write_through_same_ms";
    const runningPlan: ConvoyPlan = {
      id,
      directory: "/p",
      title: "Test",
      status: "running",
      mode: "build",
      concurrency: 2,
      tasks: [],
      createdAt: 100,
      updatedAt: 500,
    };
    const terminalSameMs: ConvoyPlan = {
      ...runningPlan,
      status: "succeeded",
      updatedAt: 500,
    };
    try {
      recordSessionConvoyPlan("ses_convoy_wt", runningPlan);
      assertEqual(getCachedConvoyPlan(id)?.status, "running");
      globalThis.fetch = async () => Response.json([terminalSameMs]);
      await fetchConvoyPlans("/p");
      assertEqual(getCachedConvoyPlan(id)?.status, "succeeded", "same-ms terminal transition updates cache");
    } finally {
      globalThis.fetch = original;
    }
  });

  it("does not leak foreground media-only model into background inline convoy agent validation", () => {
    const saved = structuredClone(unwrap(workspace));
    const fgSid = "ses_fg_media";
    const bgSid = "ses_bg_no_model";
    try {
      setWorkspace({
        rootDir: "/p",
        activeSessionID: fgSid,
        providers: [
          {
            id: "media-prov",
            name: "Media",
            models: {
              "img-only": {
                id: "img-only",
                name: "Image Only",
                modalities: { input: ["text"], output: ["image"] },
              },
            },
          },
        ],
        defaultAI: { agent: "build", model: { providerID: "media-prov", modelID: "img-only" }, effort: "" },
        aiBySession: {
          [fgSid]: { agent: "build", model: { providerID: "media-prov", modelID: "img-only" }, effort: "" },
        },
        agents: [
          { name: "build", mode: "primary" },
          { name: "coder", mode: "subagent" },
        ],
      });
      const parsed = parseSubtaskPlanBlock(
        JSON.stringify({
          title: "BG plan",
          tasks: [{ id: "t1", prompt: "Do work", agent: "coder" }],
        })
      );
      assertEqual(Boolean(parsed), true);
      const prepared = prepareInlineConvoyPlanRequest({
        parsed: parsed!,
        cardKey: `${bgSid}::msg_1:0::k`,
        sessionID: bgSid,
        directory: "/p",
      });
      assertEqual("request" in prepared, true);
      if ("request" in prepared) {
        assertEqual(
          prepared.request.tasks[0]?.agent,
          "coder",
          "background session without explicit model must keep its delegated subagent"
        );
      }
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("clears pendingHistoryPatches on load cancel and propagates late defaultAI.model to null default entries", () => {
    const saved = structuredClone(unwrap(workspace));
    const sid = "ses_pending_patch_and_boot_null";
    try {
      setWorkspace({
        rootDir: "/p",
        activeSessionID: sid,
        defaultAI: { agent: "build", model: null, effort: "" },
        aiBySession: {},
        loadingMessagesBySession: { [sid]: true },
      });
      // Patch while loading, then cancel load — stale patch must not replay on later restore
      updateSessionAI({ agent: "plan" }, sid);
      cancelPendingSessionMessageLoads(sid);
      setWorkspace("loadingMessagesBySession", sid, false);
      updateSessionAI({ agent: "build" }, sid);
      restoreSessionAI(sid, []);
      assertEqual(workspace.aiBySession[sid]?.agent, "build", "cancelled pendingHistoryPatch must not overwrite agent");
      assertEqual(workspace.aiBySession[sid]?.model, null);
      // Late defaultAI.model selection propagates to default-inherited null model
      updateSessionAI({ model: { providerID: "p-boot", modelID: "m-boot" } }, null);
      assertDeepEqual(
        workspace.aiBySession[sid]?.model,
        { providerID: "p-boot", modelID: "m-boot" },
        "default-inherited null model updates once defaultAI.model arrives"
      );
    } finally {
      forgetPendingSessionAI(sid);
      setWorkspace(reconcile(saved));
    }
  });

  it("never resurrects deleted sessions or lets child subagents pollute liveStreamedAssistantMessages", () => {
    const saved = structuredClone(unwrap(workspace));
    const delSid = "ses_deleted_no_resurrect";
    const parentSid = "ses_parent_stream";
    const childSid = "ses_child_stream";
    try {
      setWorkspace({
        rootDir: "/p",
        activeProjectID: "p",
        sessions: [
          info(parentSid, "/p", "B", 10),
          { ...info(childSid, "/p", "B", 11), parentID: parentSid },
        ],
      });
      markSessionDeleted(delSid);
      handleSessionUpsertedEvent(info(delSid, "/p", "B", 99));
      indexSessionFromEvent(info(delSid, "/p", "B", 99));
      applyManagedStatusSnapshot([delSid]);
      applyStreamFrameBatch({
        infos: [{ id: "m_del", sessionID: delSid, role: "assistant", time: { created: 1 } }],
        parts: [],
        deltas: [],
      });
      assertEqual(indexedSession(delSid), undefined, "deleted session is not re-indexed");
      assertEqual(workspace.statusBySession[delSid], undefined, "deleted session is not marked busy");
      assertEqual(workspace.messagesBySession[delSid], undefined, "deleted session ignores late stream frames");

      // Child subagent text streaming must not mark liveStreamedAssistantMessages
      applyStreamFrameBatch({
        infos: [{ id: "m_child", sessionID: childSid, role: "assistant", time: { created: 1 } }],
        parts: [{ id: "p_child", sessionID: childSid, messageID: "m_child", type: "text", text: "hi" }],
        deltas: [],
      });
      assertEqual(
        isLiveStreamedAssistantMessage(childSid, "m_child"),
        false,
        "child subagent text must not pollute liveStreamedAssistantMessages"
      );
    } finally {
      setWorkspace(reconcile(saved));
    }
  });

  it("shares the original poll snapshot and preserves later SSE approvals and questions", async () => {
    const saved = structuredClone(unwrap(workspace));
    const original = { ...hoxiAPI };
    const scope = { sessionID: "ses_poll_race", directory: "/poll-race" };
    const permission = { ...scope, id: "per_later", permission: "bash", patterns: ["ls"], always: [], metadata: {} };
    const question = { ...scope, id: "que_later", questions: [] };
    const gate = deferred<void>();
    let permissionCalls = 0, questionCalls = 0;
    try {
      setWorkspace({
        rootDir: scope.directory, sessions: [info(scope.sessionID, scope.directory, "B", 1)],
        pendingPermissions: [{ ...permission, id: "per_before" }],
        pendingQuestions: [{ ...question, id: "que_before" }],
      });
      setWorkspace("statusBySession", reconcile({}));
      hoxiAPI.listPermissions = async () => { permissionCalls++; await gate.promise; return []; };
      hoxiAPI.listQuestions = async () => { questionCalls++; await gate.promise; return []; };
      const poll = () => Promise.all([syncPendingPermissions(), syncPendingQuestions()]);
      const first = poll();
      handleIncomingPermissionRequest(permission);
      setWorkspace("pendingQuestions", (prev) => [...prev, question]);
      const joined = poll();
      gate.resolve();
      await Promise.all([first, joined]);
      assertDeepEqual([permissionCalls, questionCalls], [1, 1]);
      assertDeepEqual(workspace.pendingPermissions.map((p) => p.id), [permission.id]);
      assertDeepEqual(workspace.pendingQuestions.map((q) => q.id), [question.id]);
      await poll();
      assertDeepEqual([workspace.pendingPermissions.length, workspace.pendingQuestions.length], [0, 0]);
    } finally {
      Object.assign(hoxiAPI, original);
      setWorkspace(reconcile(saved));
    }
  });

  it("fills a missing approval deadline in place without replacing the card or extending it on replay", async () => {
    const saved = structuredClone(unwrap(workspace));
    const original = hoxiAPI.listPermissions;
    const req = { id: "per_missing_expiry", sessionID: "ses_expiry", directory: "/expiry",
      permission: "bash", patterns: ["ls"], always: [], metadata: {} };
    try {
      setWorkspace({ rootDir: req.directory, pendingPermissions: [] });
      handleIncomingPermissionRequest(req);
      const card = workspace.pendingPermissions[0];
      const expiresAt = Date.now() + 300_000;
      hoxiAPI.listPermissions = async () => [{ ...req, expiresAt }];
      await syncPendingPermissions();
      handleIncomingPermissionRequest({ ...req, expiresAt: expiresAt + 60_000 });
      assertEqual(workspace.pendingPermissions.length, 1);
      assertEqual(workspace.pendingPermissions[0] === card, true);
      assertEqual(card.expiresAt, expiresAt);
    } finally {
      hoxiAPI.listPermissions = original;
      setWorkspace(reconcile(saved));
    }
  });

  it("prevents in-flight syncPendingQuestions from resurrecting answered questions and serializes policy toggles", async () => {
    const saved = structuredClone(unwrap(workspace));
    const origListQ = hoxiAPI.listQuestions;
    const origReplyQ = hoxiAPI.replyQuestion;
    const origUpdatePolicy = hoxiAPI.updateApprovalPolicy;
    const listGate = deferred<Array<any>>();
    const put1Gate = deferred<ApprovalPolicyState>();
    const put2Gate = deferred<ApprovalPolicyState>();
    const sentPayloads: ApprovalPolicy[] = [];
    const sid = "ses_q_and_policy";
    const req = {
      id: "que_no_resurrect",
      sessionID: sid,
      directory: "/p",
      questions: [{ question: "Proceed?", header: "Confirm", options: [{ label: "Yes", description: "" }] }],
    };
    try {
      clearQuestionRecords();
      setWorkspace({
        rootDir: "/p",
        activeProjectID: "p",
        sessions: [info(sid, "/p", "B", 10)],
        pendingQuestions: [req],
      });
      hoxiAPI.listQuestions = () => listGate.promise;
      hoxiAPI.replyQuestion = async () => {};
      const syncPromise = syncPendingQuestions("/p");
      await replyQuestionRequest(req, [["Yes"]]);
      assertEqual(workspace.pendingQuestions.length, 0);
      listGate.resolve([req]);
      await syncPromise;
      assertEqual(workspace.pendingQuestions.length, 0, "stale syncPendingQuestions cannot resurrect answered question");

      // Concurrent toggleHighRiskExemption calls must serialize and preserve both selections
      let callCount = 0;
      hoxiAPI.updateApprovalPolicy = (p: ApprovalPolicy) => {
        sentPayloads.push(structuredClone(p));
        callCount++;
        return callCount === 1 ? put1Gate.promise : put2Gate.promise;
      };
      const t1 = toggleHighRiskExemption("env_secrets", true);
      const t2 = toggleHighRiskExemption("publish_deploy", true);
      await new Promise((r) => setTimeout(r, 10));
      assertEqual(sentPayloads.length, 1, "second toggle waits for first PUT");
      put1Gate.resolve({ exists: true, policy: { ...approvalPolicy(), highRiskExemptions: ["env_secrets"] } });
      await new Promise((r) => setTimeout(r, 10));
      assertEqual(sentPayloads.length, 2, "second toggle runs after first completes");
      assertDeepEqual(
        sentPayloads[1]?.highRiskExemptions,
        ["env_secrets", "publish_deploy"],
        "second toggle sees first toggle's committed exemptions"
      );
      put2Gate.resolve({
        exists: true,
        policy: { ...approvalPolicy(), highRiskExemptions: ["env_secrets", "publish_deploy"] },
      });
      await Promise.all([t1, t2]);
    } finally {
      clearQuestionRecords();
      hoxiAPI.listQuestions = origListQ;
      hoxiAPI.replyQuestion = origReplyQ;
      hoxiAPI.updateApprovalPolicy = origUpdatePolicy;
      setWorkspace(reconcile(saved));
    }
  });

  it("classifyLatestTurnOutcome distinguishes completed turns from aborted, errored, and pruned turns", () => {
    const u = { info: { id: "u1", sessionID: "s", role: "user" as const, time: { created: 1 } }, parts: [] };
    const a = (finish?: string, completed?: number, error?: unknown) => ({
      info: {
        id: "a1",
        sessionID: "s",
        role: "assistant" as const,
        finish,
        error,
        time: { created: 2, ...(completed ? { completed } : {}) },
      } as never,
      parts: [],
    });
    assertEqual(classifyLatestTurnOutcome([]), "unknown");
    assertEqual(classifyLatestTurnOutcome([u, a("stop", 10)]), "completed");
    assertEqual(classifyLatestTurnOutcome([u, a("aborted", 10)]), "aborted");
    assertEqual(classifyLatestTurnOutcome([u, a("tool-calls", 10)]), "aborted");
    assertEqual(classifyLatestTurnOutcome([u, a("", 0)]), "aborted");
    assertEqual(classifyLatestTurnOutcome([u]), "aborted");
    assertEqual(classifyLatestTurnOutcome([u, a("interrupted", 10)]), "error");
    assertEqual(classifyLatestTurnOutcome([u, a("error", 10)]), "error");
    assertEqual(classifyLatestTurnOutcome([u, a("stop", 10, { name: "RunnerProcessError" })]), "error");
  });

  it("settleIdleSessionTurn does not mark aborted background turns completed and pauses active goals", async () => {
    const saved = structuredClone(unwrap(workspace));
    const origGetMessages = hoxiAPI.getMessages;
    const origGetDiff = hoxiAPI.getSessionDiff;
    const origGetStatus = hoxiAPI.getWorktreeStatus;
    const bgAborted = "ses_bg_aborted_turn";
    const bgCompleted = "ses_bg_completed_turn";
    try {
      setWorkspace({
        rootDir: "/p",
        activeProjectID: "p",
        activeSessionID: "ses_other_active",
        sessions: [info(bgAborted, "/p", "B", 10), info(bgCompleted, "/p", "B", 10)],
        statusBySession: { [bgAborted]: { type: "idle" }, [bgCompleted]: { type: "idle" } },
        unreadCompletedBySession: {},
      });
      writeSessionGoal(bgAborted, {
        objective: "Finish background work",
        status: "active",
        continuations: 0,
        updatedAt: Date.now(),
      });
      hoxiAPI.getSessionDiff = async () => [];
      hoxiAPI.getWorktreeStatus = async () => ({
        sessionID: bgAborted,
        isolated: false,
        directory: "/p",
        dirty: false,
        changedFiles: 0,
        uncommittedLines: 0,
        additions: 0,
        deletions: 0,
      });
      hoxiAPI.getMessages = async (sid) => {
        if (sid === bgAborted) {
          return [
            { info: { id: "u1", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
            { info: { id: "a1", sessionID: sid, role: "assistant", finish: "aborted", time: { created: 2, completed: 3 } }, parts: [] },
          ] as never;
        }
        return [
          { info: { id: "u2", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
          { info: { id: "a2", sessionID: sid, role: "assistant", finish: "stop", time: { created: 2, completed: 3 } }, parts: [] },
        ] as never;
      };

      // Status-only idle transition (e.g. external abort or status snapshot): must not flash completed before verification.
      settleIdleSessionTurn(bgAborted, { wasBusy: true });
      assertEqual(Boolean(workspace.unreadCompletedBySession[bgAborted]), false);
      settleIdleSessionTurn(bgCompleted, { wasBusy: true });
      assertEqual(Boolean(workspace.unreadCompletedBySession[bgCompleted]), false);

      await new Promise((r) => setTimeout(r, 30));

      assertEqual(Boolean(workspace.unreadCompletedBySession[bgAborted]), false, "aborted background turn must never be marked completed");
      assertEqual(sessionGoal(bgAborted)?.status, "paused", "aborted turn must pause active session goal");
      assertEqual(sessionGoal(bgAborted)?.reason, "stopped");
      assertEqual(workspace.unreadCompletedBySession[bgCompleted], true, "verified completed background turn sets unreadCompleted");

      // A stale in-flight cached transcript (finish="", completed=0) on a background
      // session that actually completed normally must NOT prematurely pause its goal
      // or suppress completion notification before refreshSettledSessionMessages lands.
      const bgStaleOk = "ses_bg_stale_completed";
      let notified = false;
      setWorkspace("sessions", [...workspace.sessions, info(bgStaleOk, "/p", "B", 10)]);
      setWorkspace("statusBySession", bgStaleOk, { type: "idle" });
      setWorkspace("messagesBySession", bgStaleOk, [
        { info: { id: "u3", sessionID: bgStaleOk, role: "user", time: { created: 1 } }, parts: [] },
        { info: { id: "a3", sessionID: bgStaleOk, role: "assistant", finish: "", time: { created: 2 } }, parts: [] },
      ] as never);
      writeSessionGoal(bgStaleOk, {
        objective: "Continue after normal turn",
        status: "active",
        continuations: 0,
        updatedAt: Date.now(),
      });
      hoxiAPI.getMessages = async () => [
        { info: { id: "u3", sessionID: bgStaleOk, role: "user", time: { created: 1 } }, parts: [] },
        { info: { id: "a3", sessionID: bgStaleOk, role: "assistant", finish: "stop", time: { created: 2, completed: 5 } }, parts: [{ id: "p3", sessionID: bgStaleOk, messageID: "a3", type: "text", text: "[[goal:complete]] done" }] },
      ] as never;
      settleIdleSessionTurn(bgStaleOk, {
        wasBusy: true,
        notifyCompletion: true,
        onCompleteNotify: () => { notified = true; },
      });
      assertEqual(notified, true, "confirmed session.idle must still notify despite stale in-flight cache");
      assertEqual(workspace.unreadCompletedBySession[bgStaleOk], true);
      await new Promise((r) => setTimeout(r, 30));
      assertEqual(sessionGoal(bgStaleOk)?.status, "complete", "normal completion with goal verdict must complete rather than pause as stopped");
      clearSessionGoal(bgStaleOk);
    } finally {
      clearSessionGoal(bgAborted);
      hoxiAPI.getMessages = origGetMessages;
      hoxiAPI.getSessionDiff = origGetDiff;
      hoxiAPI.getWorktreeStatus = origGetStatus;
      setWorkspace(reconcile(saved));
    }
  });
});
