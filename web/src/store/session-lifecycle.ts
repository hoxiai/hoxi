// web/src/store/session-lifecycle.ts
import { produce } from "solid-js/store";
import type { SessionInfo } from "../services/sse-types";
import { hoxiAPI } from "../services/api";
import { persistSessionAI } from "./session-ai";
import { forgetSessionHistory } from "./session-history";
import {
  forgetSessionInlineConvoyState,
  revokePausedInlineConvoyAutoStart,
} from "./orchestration-inline";
import { forgetSessionDelegations } from "./delegations";
import { forgetSessionDiffReview, forgetWorktreeVerifyState } from "./diff-review";
import { clearSessionPendingApprovals } from "./approval-mode";
import {
  beginLocalArchive,
  finishLocalArchive,
  isSessionArchiveUpdateFresh,
  notifySessionIndexListeners,
  pruneCachedProjectSessions,
} from "./session-index";
import {
  ARCHIVED_SESSIONS_KEY,
  bumpSessionIndexStructureVersion,
  setWorkspace,
  workspace,
  writeStorageJSON,
} from "./workspace-state";
import {
  forgetSessionTitles,
  getCustomSessionTitle,
  hasManualSessionTitle,
  recordCustomSessionTitle,
  recordManualSessionTitle,
} from "./session-title";
import {
  evictCachedSessionTurns,
  evictSessionTranscriptsNow,
  hydratedSessionIDs,
} from "./session-transcripts";
import {
  clearSessionLiveStreamedMessages,
  isManagedSession,
  isSessionBusy,
  isSessionDeleted,
  markSessionDeleted,
  sessionDirectory,
} from "./session-query";
import {
  cancelScheduledWorktreeStatus,
  refreshWorktreeStatus,
} from "./session-diffs";
import {
  collectChildSubagentSessionIDs,
  deleteChildSubagentSessionsBackend,
} from "./subagent-sessions";
import {
  indexSessionFromEvent,
  loadSessionMessages,
  nextActiveSessionCandidate,
  purgeSessionsFromStoreState,
  replaceSession,
  replaceSessionFromEvent,
  selectSession,
} from "./workspace-sessions";
import { forgetSessionTaskControl } from "./session-task-control";
import { forgetSessionTaskOverview } from "./task-overview";

function persistArchivedSessionIDs(ids: string[]) {
  writeStorageJSON(ARCHIVED_SESSIONS_KEY, ids);
}

export async function exitSessionWorktree(sessionID: string, keepBranch = false): Promise<void> {
  await leaveSessionWorktree(sessionID, keepBranch);
  await refreshWorktreeStatus(sessionID);
  await refreshWorktreeStatus("__root__");
}

async function leaveSessionWorktree(sessionID: string, keepBranch: boolean): Promise<void> {
  if (isManagedSession(sessionID)) {
    const targetSelector = sessionDirectory(sessionID) || workspace.rootDir || undefined;
    replaceSession(
      await hoxiAPI.setSandboxMode(
        sessionID,
        "local",
        { force: true, keepBranch },
        targetSelector
      )
    );
  } else {
    await hoxiAPI.removeWorktree(sessionID, true, keepBranch);
    if (workspace.rootDir) {
      setWorkspace("worktreeBySession", sessionID, {
        sessionID,
        isolated: false,
        directory: workspace.rootDir,
        branch: workspace.worktreeBySession["__root__"]?.branch,
        createdAt: new Date().toISOString(),
      });
    }
  }
}

export async function renameSessionTitle(
  sessionID: string,
  title: string,
  source: "manual" | "automatic" = "manual"
): Promise<void> {
  const cleaned = title.trim();
  if (!cleaned || (source === "automatic" && hasManualSessionTitle(sessionID))) return;
  if (source === "manual") recordManualSessionTitle(sessionID, cleaned);
  recordCustomSessionTitle(sessionID, cleaned);
  setWorkspace("sessions", (s) => s.id === sessionID, "title", cleaned);
  try {
    const updated = await hoxiAPI.renameSession(sessionID, cleaned, sessionDirectory(sessionID));
    if (updated?.id) {
      if (source === "automatic" && hasManualSessionTitle(sessionID)) return;
      if (getCustomSessionTitle(sessionID) !== cleaned) return;
      if (source === "manual") recordManualSessionTitle(sessionID, cleaned, updated.titleUpdatedAt);
      recordCustomSessionTitle(sessionID, cleaned, updated.titleUpdatedAt);
      replaceSession({ ...updated, title: cleaned });
    }
  } catch (err) {
    console.error("rename session failed:", err);
  }
}

export async function dismissSessionAwaitingReply(
  sessionID: string,
  directory?: string
): Promise<void> {
  if (!sessionID) return;
  const existing = workspace.sessions.find((s) => s.id === sessionID);
  const wasAwaiting = Boolean(workspace.awaitingReplyBySession[sessionID] || existing?.awaitingReply);
  const targetDir =
    directory || existing?.directory || sessionDirectory(sessionID) || workspace.rootDir || undefined;

  setWorkspace("awaitingReplyBySession", sessionID, false);
  setWorkspace(
    produce((state) => {
      const target = state.sessions.find((s) => s.id === sessionID);
      if (target) target.awaitingReply = undefined;
    })
  );
  try {
    const updated = await hoxiAPI.dismissSessionAwaitingReply(sessionID, targetDir);
    if (updated?.id) replaceSession(updated);
  } catch (err) {
    console.warn("dismiss awaitingReply backend sync warning:", err);
    if (wasAwaiting) {
      setWorkspace("awaitingReplyBySession", sessionID, true);
      setWorkspace(
        produce((state) => {
          const target = state.sessions.find((s) => s.id === sessionID);
          if (target) target.awaitingReply = true;
        })
      );
    }
  }
}

// Preserve click order at the server as well as in the optimistic local view.
const archiveWrites = new Map<string, Promise<void>>();
function syncArchiveChange(sid: string, archived: boolean, directory: string | undefined, token: number): Promise<void> {
  const send = async () => {
    let synced = false;
    try {
      await hoxiAPI.archiveSession(sid, archived, directory);
      synced = true;
    } catch (err) {
      console.warn("archive session backend sync warning:", err);
    } finally {
      finishLocalArchive(sid, token, synced);
    }
  };
  const previous = archiveWrites.get(sid);
  const write = previous ? previous.then(send) : send();
  archiveWrites.set(sid, write);
  return write.finally(() => { if (archiveWrites.get(sid) === write) archiveWrites.delete(sid); });
}

export async function archiveSession(sessionID: string, directory?: string): Promise<void> {
  const existing = workspace.sessions.find((s) => s.id === sessionID);
  const targetDir =
    directory || existing?.directory || sessionDirectory(sessionID) || workspace.rootDir || undefined;

  const archiveToken = beginLocalArchive(sessionID);
  if (!workspace.archivedSessionIDs.includes(sessionID)) {
    const nextArchived = [...workspace.archivedSessionIDs, sessionID];
    setWorkspace("archivedSessionIDs", nextArchived);
    persistArchivedSessionIDs(nextArchived);
  }

  const now = Date.now();
  revokePausedInlineConvoyAutoStart(sessionID);
  clearSessionLiveStreamedMessages(sessionID);
  setWorkspace(
    produce((state) => {
      state.awaitingReplyBySession[sessionID] = false;
      const idxEntry = state.sessionIndex[sessionID];
      if (idxEntry) idxEntry.archived = true;
      const target = state.sessions.find((s) => s.id === sessionID);
      if (target) {
        target.awaitingReply = undefined;
        if (!target.time) target.time = { created: now, updated: now, archived: now };
        else target.time.archived = now;
      }
    })
  );
  bumpSessionIndexStructureVersion();
  clearSessionPendingApprovals(sessionID);
  const write = syncArchiveChange(sessionID, true, targetDir, archiveToken);

  if (workspace.activeSessionID === sessionID) {
    const next = nextActiveSessionCandidate(sessionID);
    if (next) {
      await selectSession(next.id);
    } else {
      setWorkspace("activeSessionID", null);
    }
  }
  evictSessionTranscriptsNow([sessionID]);

  await write;
}

export function clearLocalArchivedSessionFlag(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid || !workspace.archivedSessionIDs.includes(sid)) return;
  const nextArchived = workspace.archivedSessionIDs.filter((id) => id !== sid);
  setWorkspace("archivedSessionIDs", nextArchived);
  persistArchivedSessionIDs(nextArchived);
}

/**
 * Applies a live `session.updated` / `session.created` event in freshness order:
 * stale archived events must never revoke paused convoy autoStart or evict
 * transcripts, and stale unarchived events must never clear an active archive.
 */
export function handleSessionUpsertedEvent(
  info: SessionInfo | undefined | null,
  directory?: string
): void {
  if (!info?.id || isSessionDeleted(info.id)) return;
  const updID = info.id;
  const isArchived = Boolean(info.time?.archived && info.time.archived > 0);
  const archiveAccepted = Boolean(updID && isSessionArchiveUpdateFresh(info));
  if (updID && archiveAccepted) {
    if (isArchived) {
      revokePausedInlineConvoyAutoStart(updID);
      clearSessionLiveStreamedMessages(updID);
      clearSessionPendingApprovals(updID);
      if (workspace.awaitingReplyBySession[updID]) {
        setWorkspace("awaitingReplyBySession", updID, false);
      }
    } else if (info.time) {
      clearLocalArchivedSessionFlag(updID);
    }
  }
  const fresh = indexSessionFromEvent(info, directory, { deferNotify: true });
  replaceSessionFromEvent(info, directory, { deferNotify: true, precomputedFresh: fresh });
  notifySessionIndexListeners([updID]);
  if (updID && archiveAccepted && isArchived && updID !== workspace.activeSessionID) {
    evictSessionTranscriptsNow([updID]);
  }
}

export async function unarchiveSession(sessionID: string, directory?: string): Promise<void> {
  const existing = workspace.sessions.find((s) => s.id === sessionID);
  const targetDir =
    directory || existing?.directory || sessionDirectory(sessionID) || workspace.rootDir || undefined;

  const archiveToken = beginLocalArchive(sessionID, false);
  clearLocalArchivedSessionFlag(sessionID);

  setWorkspace(
    produce((state) => {
      const idxEntry = state.sessionIndex[sessionID];
      if (idxEntry) idxEntry.archived = false;
      const target = state.sessions.find((s) => s.id === sessionID);
      if (target?.time) {
        delete target.time.archived;
      }
    })
  );
  bumpSessionIndexStructureVersion();

  await syncArchiveChange(sessionID, false, targetDir, archiveToken);
}

export function removeSessionsFromStore(sessionIDs: string[]): SessionInfo | undefined {
  if (sessionIDs.length === 0) return undefined;
  const allSet = new Set<string>();
  for (const sessionID of sessionIDs) {
    if (!sessionID) continue;
    allSet.add(sessionID);
    for (const childID of collectChildSubagentSessionIDs(sessionID)) {
      allSet.add(childID);
    }
  }
  const allIDs = Array.from(allSet);
  for (const id of allIDs) {
    cancelScheduledWorktreeStatus(id);
    hydratedSessionIDs.delete(id);
    forgetSessionHistory(id);
    forgetSessionInlineConvoyState(id);
    forgetSessionDelegations(id);
    forgetSessionDiffReview(id);
    forgetWorktreeVerifyState(id);
    forgetSessionTaskControl(id);
    markSessionDeleted(id);
  }
  forgetSessionTitles(allIDs);
  evictCachedSessionTurns(allIDs);
  forgetSessionTaskOverview(allIDs);
  pruneCachedProjectSessions(allSet);
  const nextCandidate = nextActiveSessionCandidate(allSet);
  if (workspace.archivedSessionIDs.some((id) => allSet.has(id))) {
    const nextArchived = workspace.archivedSessionIDs.filter((id) => !allSet.has(id));
    setWorkspace("archivedSessionIDs", nextArchived);
    persistArchivedSessionIDs(nextArchived);
  }
  setWorkspace(produce((state) => purgeSessionsFromStoreState(state, allIDs)));
  bumpSessionIndexStructureVersion();
  persistSessionAI();
  return nextCandidate;
}

export function removeSessionFromStore(sessionID: string): SessionInfo | undefined {
  return removeSessionsFromStore([sessionID]);
}

export async function discardSession(
  sessionID: string,
  force = true,
  directory?: string
): Promise<void> {
  const existing = workspace.sessions.find((s) => s.id === sessionID);
  const targetDir =
    directory || existing?.directory || sessionDirectory(sessionID) || workspace.rootDir || undefined;
  const childIDs = collectChildSubagentSessionIDs(sessionID);
  const wasActive =
    workspace.activeSessionID === sessionID ||
    (Boolean(workspace.activeSessionID) && childIDs.includes(workspace.activeSessionID!));
  const wasBusy = isSessionBusy(sessionID);

  const nextCandidate = removeSessionFromStore(sessionID);
  if (wasActive) {
    if (nextCandidate) {
      void selectSession(nextCandidate.id);
    } else {
      setWorkspace("activeSessionID", null);
    }
  }

  if (childIDs.length > 0) {
    void deleteChildSubagentSessionsBackend(childIDs, targetDir);
  }

  if (wasBusy) {
    try {
      await hoxiAPI.abortSession(sessionID, targetDir);
    } catch {
      /* ignore abort error */
    }
  }

  try {
    await hoxiAPI.removeWorktree(sessionID, force);
  } catch (err) {
    console.warn("remove worktree warning:", err);
  }

  try {
    await hoxiAPI.deleteSession(sessionID, targetDir);
  } catch (err) {
    if (workspace.rootDir && targetDir !== workspace.rootDir) {
      try {
        await hoxiAPI.deleteSession(sessionID, workspace.rootDir);
        return;
      } catch {
        /* ignore fallback error */
      }
    }
    console.error("delete session failed:", err);
  }
}

/** Asks the runtime to compact (summarize) a session's context, then reloads its transcript. */
export async function compactSessionContext(
  sessionID: string,
  model: { providerID: string; modelID: string }
): Promise<boolean> {
  const compacted = await hoxiAPI.summarizeSession(
    sessionID,
    model.providerID,
    model.modelID,
    sessionDirectory(sessionID)
  );
  if (compacted) await loadSessionMessages(sessionID);
  return Boolean(compacted);
}

/** Lists root conversations idle for at least `olderThanDays` days. */
export function previewOldSessions(olderThanDays: number) {
  return hoxiAPI.previewOldSessions(olderThanDays);
}

/**
 * Permanently deletes the confirmed old conversations. The backend re-checks
 * each ID, so only the ones it reports as deleted leave the sidebar.
 */
export async function deleteOldSessions(olderThanDays: number, sessionIDs: string[]) {
  const res = await hoxiAPI.deleteOldSessions(olderThanDays, sessionIDs);
  forgetDeletedSessions(res.deleted);
  return res;
}

function forgetDeletedSessions(ids: string[]) {
  if (ids.length === 0) return;
  const active = workspace.activeSessionID;
  const removed = new Set<string>(ids);
  for (const id of ids) {
    for (const child of collectChildSubagentSessionIDs(id)) removed.add(child);
  }
  const activeRemoved = Boolean(active) && removed.has(active!);
  const next = removeSessionsFromStore(ids);
  if (!activeRemoved) return;
  if (next && workspace.sessions.some((s) => s.id === next.id)) {
    void selectSession(next.id);
  } else {
    setWorkspace("activeSessionID", null);
  }
}
