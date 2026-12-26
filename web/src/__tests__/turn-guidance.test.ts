import { reconcile, unwrap } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { MessageInfo, MessagePart, SnapshotFileDiff } from "../services/sse-types";
import {
  canCommitSessionFiles, commitWorktreeChanges, setTurnGuideState, forgetSessionDiffReview, forgetWorktreeVerifyState,
  turnGuideState, nextTurnGuide, removeSessionFromStore, requestSessionCommitDraft,
  runIndependentDiffReview, setSurfaceMode, setWorkspace, setWorktreeVerifyState, surfaceMode,
  takeSessionCommitDraft, toggleDiffFileSelected, workspace,
} from "../store/workspace";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

const directory = "/fixture/project";
const diff: SnapshotFileDiff = { file: "feature.ts", status: "modified", additions: 1, deletions: 1, stamp: "one" };
let sequence = 0;

async function fixture(test: (sid: string, info: MessageInfo) => void | Promise<void>) {
  const saved = structuredClone(unwrap(workspace));
  const api = { ...hoxiAPI };
  const surface = surfaceMode();
  const sid = `ses_guide_${++sequence}`;
  const info: MessageInfo = { id: "msg_done", sessionID: sid, role: "assistant", finish: "stop", time: { created: 2, completed: 3 } };
  try {
    setSurfaceMode("code", { persist: false });
    setWorkspace({
      rootDir: directory, activeMode: "build", activeSessionID: sid, connected: true,
      sessions: [{ id: sid, title: "Fixture", directory, time: { created: 1, updated: 3 } }],
      diffScope: "session", inspectorOpen: true, inspectorTab: "diffs",
      pendingPermissions: [], pendingQuestions: [],
    });
    setWorkspace("messagesBySession", sid, [
      { info: { id: "msg_user", sessionID: sid, role: "user", time: { created: 1 } }, parts: [] },
      { info, parts: [] },
    ]);
    setWorkspace("worktreeBySession", sid, { sessionID: sid, directory, dirty: true, isolated: false, createdAt: "now" });
    setWorkspace("diffsBySession", sid, [{ ...diff }]);
    setWorkspace("worktreeDiffsBySession", sid, [{ ...diff }]);
    await test(sid, info);
  } finally {
    forgetSessionDiffReview(sid);
    forgetWorktreeVerifyState(sid);
    Object.assign(hoxiAPI, api);
    setSurfaceMode(surface, { persist: false });
    setWorkspace(reconcile(saved));
  }
}

describe("local next-step guidance", () => {
  it("requires current, settled change evidence, not a previous turn or a dirty tree alone", () => fixture((sid, info) => {
    const read = () => nextTurnGuide(info, [diff]);
    assertEqual(read()?.kind, "prepare");
    assertEqual(nextTurnGuide(info, []), null);
    assertEqual(nextTurnGuide(info, [{ ...diff, file: "unrelated.ts" }]), null);
    for (const override of [{ id: "older" }, { imported: true }, { agent: "plan" }, { finish: "aborted" },
      { finish: "interrupted" }, { finish: "length" }, { error: { name: "failed" } }, { time: { created: 1 } }]) {
      assertEqual(nextTurnGuide({ ...info, ...override }, [diff]), null);
    }
    setWorkspace("statusBySession", sid, { type: "busy" });
    assertEqual(read(), null);
    setWorkspace("statusBySession", sid, { type: "idle" });
    setWorkspace("awaitingReplyBySession", sid, true);
    assertEqual(read(), null);
    setWorkspace("awaitingReplyBySession", sid, false);
    setWorkspace("worktreeBySession", sid, "dirty", false);
    assertEqual(read(), null);
    setWorkspace("worktreeBySession", sid, { dirty: true, isolated: true });
    assertEqual(read(), null);
    setWorkspace("worktreeBySession", sid, { isolated: false, directory: "/another" });
    assertEqual(read(), null);
    setWorkspace("worktreeBySession", sid, { directory });
    setWorkspace("sessions", 0, "parentID", "parent");
    assertEqual(read(), null);
  }));

  it("keeps only open checklist records for work, ignores failed tool calls and clears on a new task", () => fixture((sid, info) => {
    setSurfaceMode("work", { persist: false });
    assertEqual(nextTurnGuide(info, [diff]), null);
    const todos = ["completed", "pending", "failed", "cancelled"].map((status) => ({ content: status, status }));
    const part: MessagePart = { type: "tool", id: "plan", callID: "call", sessionID: sid, messageID: info.id, tool: "todowrite",
      state: { status: "completed", input: { todos }, title: "", metadata: {}, output: "", time: { start: 2, end: 3 } } };
    setWorkspace("messagesBySession", sid, 1, "parts", [part]);
    assertDeepEqual(nextTurnGuide(info, []), { kind: "checklist", items: ["pending", "failed"] });
    setWorkspace("messagesBySession", sid, 1, "parts", [{ ...part, state: { status: "error", input: { todos }, error: "failed", time: { start: 2, end: 3 } } }]);
    assertEqual(nextTurnGuide(info, []), null);
    setWorkspace("messagesBySession", sid, 1, "parts", [part]);
    const next = { ...info, id: "msg_next" };
    setWorkspace("messagesBySession", sid, 2, { info: { ...info, id: "msg_new", role: "user" }, parts: [] });
    setWorkspace("messagesBySession", sid, 3, { info: next, parts: [] });
    assertEqual(nextTurnGuide(next, []), null);
  }));

  it("distinguishes missing, stale, failed and running gates; warns about peers and partial selection", () => fixture((sid, info) => {
    const read = () => nextTurnGuide(info, [diff]);
    const state = { sessionID: sid, directory, setupStatus: "none", runStatus: "idle", testCommand: "npm test" };
    setWorktreeVerifyState(sid, { ...state, directory: "/old", lastTestStatus: "failed" });
    assertEqual(read()?.kind, "prepare");
    setWorktreeVerifyState(sid, state);
    assertEqual(read()?.kind, "tests");
    setWorktreeVerifyState(sid, { ...state, runStatus: "running" });
    assertEqual(read(), null);
    setWorktreeVerifyState(sid, { ...state, runStatus: "running", activeKind: "test" });
    assertEqual(read()?.kind, "testProgress");
    setWorktreeVerifyState(sid, { ...state, lastTestStatus: "succeeded", lastTestUpdatedAt: new Date(0).toISOString() });
    assertEqual(read()?.kind, "tests");
    setWorktreeVerifyState(sid, { ...state, lastTestStatus: "failed" });
    assertEqual(read()?.kind, "failed");
    setWorktreeVerifyState(sid, { ...state, lastTestStatus: "succeeded", testStale: true });
    assertEqual(read()?.kind, "staleTests");
    setWorktreeVerifyState(sid, { ...state, lastTestStatus: "succeeded" });
    setWorkspace("sessions", 1, { id: "peer", directory, title: "Other", time: { created: 1, updated: 2 } });
    setWorkspace("statusBySession", "peer", { type: "busy" });
    assertDeepEqual(read(), { kind: "shared", count: 1 });
    setWorkspace("statusBySession", "peer", { type: "idle" });
    toggleDiffFileSelected(sid, diff.file);
    assertEqual(read()?.kind, "scope");
    toggleDiffFileSelected(sid, diff.file);
    setWorkspace("worktreeBySession", sid, "changedFiles", 2);
    assertEqual(read()?.kind, "scope");
  }));

  it("does not treat skipped files, stale findings or a review in progress as approval", () => fixture(async (sid, info) => {
    const review = () => runIndependentDiffReview({ sessionID: sid, scope: "session", diffs: [diff],
      model: { providerID: "stub", modelID: "review" } });
    hoxiAPI.reviewWorktreeDiff = async () => ({ ok: true, skippedFiles: ["feature.ts"] });
    const pending = review();
    assertEqual(nextTurnGuide(info, [diff]), null);
    await pending;
    assertEqual(nextTurnGuide(info, [diff])?.kind, "partialReview");
    hoxiAPI.reviewWorktreeDiff = async () => ({ ok: true, findings: [{ id: "f", file: diff.file, severity: "critical", title: "fix", detail: "example" }] });
    await review();
    assertEqual(nextTurnGuide(info, [diff])?.kind, "findings");
    setWorkspace("diffsBySession", sid, 0, "stamp", "changed");
    assertEqual(nextTurnGuide(info, [diff])?.kind, "staleReview");
  }));

  it("scopes one-use draft requests and dismissal to the current session and message", () => fixture((sid, info) => {
    requestSessionCommitDraft(sid, info.id);
    assertEqual(takeSessionCommitDraft(), true);
    assertEqual(takeSessionCommitDraft(), false);
    requestSessionCommitDraft(sid, info.id);
    setWorkspace("activeSessionID", "other");
    assertEqual(takeSessionCommitDraft(), false);
    setWorkspace("activeSessionID", sid);
    requestSessionCommitDraft(sid, info.id);
    setWorkspace("worktreeBySession", sid, "directory", "/relinked");
    assertEqual(takeSessionCommitDraft(), false);
    setWorkspace("worktreeBySession", sid, "directory", directory);
    requestSessionCommitDraft(sid, "older");
    assertEqual(takeSessionCommitDraft(), false);
    const now = Date.now;
    try {
      requestSessionCommitDraft(sid, info.id);
      Date.now = () => now() + 5001;
      assertEqual(takeSessionCommitDraft(), false);
    } finally {
      Date.now = now;
    }
    setTurnGuideState(sid, info.id, "dismissed");
    assertEqual(nextTurnGuide(info, [diff]), null);
    assertEqual(turnGuideState(sid, "next"), "collapsed");
    removeSessionFromStore(sid);
    assertEqual(turnGuideState(sid, info.id), "collapsed");
  }));

  it("rejects missing, empty or ambiguous session paths before calling Git", () => fixture(async (sid) => {
    let calls = 0;
    hoxiAPI.commitWorktree = async () => { calls++; return { ok: true }; };
    for (const files of [undefined, [], [""], ["a.js", " b.js"], ["unrelated.ts"], [diff.file, "unrelated.ts"]]) {
      const refused = await commitWorktreeChanges("example", { files }).then(() => false, () => true);
      assertEqual(refused, true);
    }
    for (const file of ["src/../feature.ts", "src\\..\\feature.ts", "/feature.ts", "C:/feature.ts", ".git/config", " a.ts"]) {
      setWorkspace("diffsBySession", sid, [{ ...diff, file }]);
      assertEqual(canCommitSessionFiles(sid, directory, [file]), false);
    }
    assertEqual(calls, 0);
  }));

  it("requires a single unambiguous repository even when only the worktree identifies an external folder", () => fixture((sid, info) => {
    const child = { ...diff, repo: "nested", repoDir: directory + "/nested", file: "nested/a.ts" };
    setWorkspace("diffsBySession", sid, [child, diff]);
    assertEqual(canCommitSessionFiles(sid, directory, [child.file]), true);
    assertEqual(canCommitSessionFiles(sid, directory, [child.file, diff.file]), false);
    assertEqual(nextTurnGuide(info, [child, diff])?.kind, "scope");
    setWorkspace("diffsBySession", sid, [{ ...diff, file: child.file }]);
    setWorkspace("worktreeDiffsBySession", sid, [{ ...child, repoDir: "/external/nested" }]);
    assertEqual(canCommitSessionFiles(sid, directory, [child.file]), false);
    assertEqual(nextTurnGuide(info, [child])?.kind, "scope");
    setWorkspace("diffsBySession", sid, [diff, diff]);
    assertEqual(canCommitSessionFiles(sid, directory, [diff.file]), false);
  }));

  it("preserves a successful Git result when the subsequent transcript read fails", () => fixture(async (sid) => {
    let reads = 0;
    hoxiAPI.commitWorktree = async () => ({ ok: true, commit: "abc123" });
    hoxiAPI.getWorktreeStatus = async () => ({ sessionID: sid, directory, isolated: false, dirty: false,
      changedFiles: 0, uncommittedLines: 0, additions: 0, deletions: 0 });
    hoxiAPI.getSessionDiff = async () => [];
    hoxiAPI.getMessages = async () => { reads++; throw new Error("disconnected"); };
    const result = await commitWorktreeChanges("fix: task", { files: [diff.file] });
    assertEqual(result.commit, "abc123");
    assertEqual(reads, 1);
  }));
});
