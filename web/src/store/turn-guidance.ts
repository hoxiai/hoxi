// Read only already resident evidence. No transcript classification, background
// review, polling or prompt generation. An absent gate is not a successful test.
import type { MessageInfo, SnapshotFileDiff } from "../services/sse-types";
import { sessionDockRequests } from "./approval-mode";
import {
  computeDiffReviewFingerprint, diffReviewState, hasPartialDiffSelection,
  worktreeVerifyState, type DiffReviewSessionState,
} from "./diff-review";
import { canCommitSessionFiles } from "./git-commit";
import { surfaceMode } from "./layout";
import { hasEditingQueuedPrompt } from "./prompt-queue";
import { sessionGoal } from "./session-goal-state";
import {
  activeSession, isSessionArchived, isSessionAwaitingReply, isSessionDeleted,
  isSessionTaskActive, turnGuideState,
} from "./session-query";
import { concurrentLocalPeerSessions } from "./session-sandbox";
import { collectCurrentTaskTurns } from "./task-history";
import { findLatestTodoPart } from "./task-progress";
import { normalizeFolderPath } from "./workspace-folders";
import { workspace, type MessageTurn } from "./workspace-state";

export type TurnGuide =
  | { kind: "checklist"; items: string[] }
  | { kind: "shared" | "scope" | "findings" | "partialReview"; count: number }
  | { kind: "failed" | "staleTests" | "tests" | "testProgress" | "staleReview" | "checkReview" | "prepare" };

function reviewGuide(entry: DiffReviewSessionState | undefined, diffs: SnapshotFileDiff[]): TurnGuide | null {
  if (!entry || entry.scope !== "session") return null;
  if (!entry.result?.ok || entry.error) return { kind: "checkReview" };
  if (entry.reviewedFingerprint !== computeDiffReviewFingerprint(diffs)) return { kind: "staleReview" };
  const result = entry.result;
  const count = result.findings?.length ?? 0;
  if (count) return { kind: "findings", count };
  const skipped = new Set([
    ...(result.skippedFiles ?? []), ...(result.skippedSensitiveFiles ?? []), ...(result.truncatedFiles ?? []),
  ]);
  if (skipped.size) return { kind: "partialReview", count: skipped.size };
  if (result.verdict === "request_changes") return { kind: "checkReview" };
  return null;
}

function settledSession(info: MessageInfo) {
  const sid = info.sessionID;
  if (sid !== workspace.activeSessionID || info.role !== "assistant" || !info.time?.completed ||
      info.error || info.imported || (info.finish && info.finish !== "stop") ||
      workspace.messagesBySession[sid]?.at(-1)?.info.id !== info.id ||
      !workspace.connected || isSessionDeleted(sid) || hasEditingQueuedPrompt(sid) ||
      isSessionTaskActive(sid) || sessionDockRequests(sid).waiting || workspace.queuedPromptsBySession[sid]?.length ||
      workspace.interruptedBySession[sid] || sessionGoal(sid)?.status === "active" ||
      workspace.activeMode === "plan" || info.agent === "plan" || info.mode === "plan") return null;

  const session = activeSession();
  if (!session || session.parentID || session.scheduleID || session.revert || isSessionArchived(session)) return null;
  return session;
}

// Result actions belong to the latest completed Work response, including a
// request for feedback. They are not available while editing a queued prompt.
export function currentResultSessionID(info: MessageInfo): string | undefined {
  if (surfaceMode() !== "work") return;
  const session = settledSession(info);
  if (!session?.directory || session.surface === "code") return;
  const wt = workspace.worktreeBySession[session.id];
  if (wt && (wt.sessionID !== session.id || normalizeFolderPath(wt.directory) !== normalizeFolderPath(session.directory))) return;
  return session.id;
}

export function nextTurnGuide(info: MessageInfo, changed: readonly SnapshotFileDiff[], currentCycle?: MessageTurn[]): TurnGuide | null {
  const sid = info.sessionID;
  if (turnGuideState(sid, info.id) === "dismissed") return null;
  const session = settledSession(info);
  if (!session || isSessionAwaitingReply(sid, session.awaitingReply)) return null;

  // A checklist is a record, not proof that the underlying task is incomplete.
  const cycle = currentCycle ?? collectCurrentTaskTurns(sid);
  const todo = findLatestTodoPart(cycle);
  if (todo && cycle.some((turn) => turn.parts.some((p) =>
    p.id === todo.partID && p.type === "tool" && p.state.status === "completed"))) {
    const items = todo.todos.filter((item) => item.status !== "completed" && item.status !== "cancelled");
    if (items.length) return { kind: "checklist", items: items.map((item) => item.content) };
  }

  // Never offer Git actions for work outputs, historical edits or isolated
  // branches (which already have their own merge and verification controls).
  if (!changed.length || surfaceMode() !== "code" || session.surface === "work" ||
      session.sandboxMode === "worktree") return null;
  const wt = workspace.worktreeBySession[sid];
  const diffs = workspace.diffsBySession[sid];
  if (!wt?.dirty || wt.sessionID !== sid || wt.isolated || !wt.directory || !diffs?.length ||
      (session.directory && normalizeFolderPath(session.directory) !== normalizeFolderPath(wt.directory))) return null;
  const paths = new Set(diffs.map((d) => d.file));
  if (!changed.some((file) => paths.has(file.file))) return null;

  const verify = worktreeVerifyState(sid, wt.directory);
  const review = diffReviewState(sid);
  if (review?.loading) return null;
  if (verify?.testCommand && verify.sessionID === sid && verify.directory === wt.directory) {
    // The inspector may have closed mid-run. Let the user reopen it for an
    // up-to-date status without keeping a background poller alive here.
    if (verify.activeKind === "test" && verify.runStatus === "running") return { kind: "testProgress" };
    if (verify.runStatus === "running" || verify.setupStatus === "running") return null;
    if (verify.testStale || (verify.lastTestCommand && verify.testCommand !== verify.lastTestCommand)) {
      return { kind: "staleTests" };
    }
    if (verify.lastTestUpdatedAt && Date.parse(verify.lastTestUpdatedAt) < info.time.created) return { kind: "tests" };
    if (verify.lastTestStatus === "failed") return { kind: "failed" };
    if (verify.lastTestStatus !== "succeeded") return { kind: "tests" };
  }
  const reviewed = reviewGuide(review, diffs);
  if (reviewed) return reviewed;
  const peers = concurrentLocalPeerSessions(sid, wt.directory);
  if (peers.length) return { kind: "shared", count: peers.length };
  if ((wt.repos?.length ?? 0) > 1 || hasPartialDiffSelection(sid, diffs) ||
      (wt.changedFiles ?? 0) > paths.size || paths.size !== changed.length ||
      !changed.every((file) => paths.has(file.file)) || !canCommitSessionFiles(sid, wt.directory, [...paths])) {
    return { kind: "scope", count: paths.size };
  }
  return { kind: "prepare" };
}
