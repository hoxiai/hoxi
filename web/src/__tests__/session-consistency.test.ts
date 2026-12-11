import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { SessionInfo } from "../services/sse-types";
import {
  archiveSession, captureSessionIndexSnapshotSeq, fetchConvoyPlan, getCachedConvoyPlan,
  handleSessionUpsertedEvent, indexedSession, indexSessions, isLocalArchivePending,
  isActionableApprovalSession, isSessionArchived, isSessionIDArchived, resolveConvoyModelForSession, resolveInlineConvoyDirectory,
  reconcileSessionsInPlace, restoreSessionAI, retryConvoyPlan, setWorkspace, unarchiveSession, updateSessionAI, workspace,
} from "../store/workspace";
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
});
