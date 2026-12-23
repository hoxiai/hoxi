import { produce } from "solid-js/store";
import { hoxiAPI } from "../services/api";
import type { SessionInfo, SessionStatus } from "../services/sse-types";
import { setWorkspace, workspace, type MessageTurn } from "./workspace-state";
import { clearTurnDispatchState } from "./auto-failover";
import { clearActiveTurnTelemetry } from "./provider-telemetry";
import { clearSessionPendingApprovals } from "./approval-mode";
import { scheduleRefreshWorktreeStatus } from "./session-diffs";
import { loadSessionMessagesOnly, refreshSettledSessionMessages } from "./workspace-sessions";
import { advanceSessionGoal } from "./session-goal";
import { pauseSessionGoal } from "./session-goal-state";
import { autoStartLiveTurnConvoyPlans } from "./orchestration-inline";
import {
  activeDirectory,
  clearSessionLiveStreamedMessages,
  isManagedSession,
  isSessionArchived,
  isSessionBusy,
  isSessionDeleted,
  isSessionIDArchived,
  sessionDirectory,
} from "./session-query";
import { indexedSession, resolveSessionSurface } from "./session-index";
import { clearSessionPendingSteer, normalizePendingSteerIDs } from "./session-steer";
import { forgetSessionTaskHistory } from "./task-history";
import { resolveParentSessionID } from "./subagent-sessions";
import { drainNextQueuedPrompt } from "./workspace-session-messages";
import { lastPromptDispatchedAt } from "./prompt-queue";
import {
  findWorkspaceProfileByDir,
  findWorkspaceProfileById,
  isWorkSurfacePath,
  normalizeFolderPath,
  stripWorktreePath,
  workspacePrimaryFolder,
} from "./workspace-folders";
import { handleSessionRetryStatus } from "./session-task-control";

// Hoxi-managed conversations report busy status globally from the runner process
// table, which the unified stream pushes as `hoxi.status.snapshot`. That snapshot
// covers every project, so a project switch never turns a running session idle.
// Only unadopted OpenCode sessions need per-directory status queries, and only for
// the active directory or sessions currently marked busy/retrying.
let managedSnapshotSeen = false;

export function collectStatusDirectories(extra?: string): Array<string | undefined> {
  const dirs = new Set<string>();
  const add = (d?: string | null) => {
    const trimmed = normalizeFolderPath(d);
    if (trimmed) dirs.add(trimmed);
  };
  add(extra);
  add(workspace.rootDir);
  if (workspace.activeSessionID && !isManagedSession(workspace.activeSessionID)) {
    add(activeDirectory());
  }
  for (const [sid, st] of Object.entries(workspace.statusBySession)) {
    if ((st?.type === "busy" || st?.type === "retry") && !isManagedSession(sid)) {
      add(sessionDirectory(sid));
    }
  }
  return dirs.size > 0 ? Array.from(dirs) : [undefined];
}

export type LatestTurnOutcome = "completed" | "aborted" | "error" | "unknown";

/**
 * Classifies the latest user→assistant cycle in a transcript so idle
 * reconciliation never promotes an aborted, killed, or failed turn into a
 * completed badge or auto-continued goal.
 */
export function classifyLatestTurnOutcome(
  turns: readonly MessageTurn[] | undefined
): LatestTurnOutcome {
  if (!turns || turns.length === 0) return "unknown";
  let lastUserIdx = -1;
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "user") {
      lastUserIdx = i;
      break;
    }
  }
  let lastAssistant: MessageTurn | undefined;
  let sawError = false;
  for (let i = turns.length - 1; i > lastUserIdx; i--) {
    const turn = turns[i];
    if (turn.info.role !== "assistant") continue;
    if (!lastAssistant) lastAssistant = turn;
    if (turn.info.error) sawError = true;
  }
  if (!lastAssistant) {
    return lastUserIdx >= 0 ? "aborted" : "unknown";
  }
  const finish = (lastAssistant.info.finish || "").trim().toLowerCase();
  if (sawError || finish === "error" || finish === "interrupted") return "error";
  if (
    finish === "aborted" ||
    finish === "tool-calls" ||
    finish === "tool_calls" ||
    finish === "tool_use" ||
    (finish === "" && !lastAssistant.info.time?.completed)
  ) {
    return "aborted";
  }
  return "completed";
}

function hasExplicitAbnormalLatestTurn(
  turns: readonly MessageTurn[] | undefined
): boolean {
  if (!turns || turns.length === 0) return false;
  let lastUserIdx = -1;
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "user") {
      lastUserIdx = i;
      break;
    }
  }
  let lastAssistant: MessageTurn | undefined;
  for (let i = turns.length - 1; i > lastUserIdx; i--) {
    const turn = turns[i];
    if (turn.info.role !== "assistant") continue;
    if (!lastAssistant) lastAssistant = turn;
    if (turn.info.error) return true;
  }
  if (!lastAssistant) return false;
  const finish = (lastAssistant.info.finish || "").trim().toLowerCase();
  return finish === "aborted" || finish === "error" || finish === "interrupted";
}

export interface SettleIdleSessionOptions {
  wasBusy: boolean;
  skipStateCleanup?: boolean;
  confirmedCompleted?: boolean;
  notifyCompletion?: boolean;
  isScheduled?: boolean;
  onSettled?: () => void;
  onCompleteNotify?: () => void;
}

/**
 * Single unified turn-idle settlement routine shared by `session.status:idle`,
 * `session.idle`, and status-snapshot idle reconciliation. Always awaits
 * settled transcript refresh + inline convoy auto-start BEFORE draining the
 * next queued prompt or advancing a session goal.
 */
export function settleIdleSessionTurn(sid: string, options: SettleIdleSessionOptions): void {
  if (!sid || isSessionDeleted(sid)) return;
  if (!options.skipStateCleanup) {
    clearTurnDispatchState(sid);
    clearActiveTurnTelemetry(sid);
    clearSessionPendingApprovals(sid);
    clearSessionPendingSteer(sid);
    forgetSessionTaskHistory(sid);
  }
  const parentID = resolveParentSessionID(sid);
  if (parentID) {
    clearSessionLiveStreamedMessages(sid);
    if (options.wasBusy) {
      void loadSessionMessagesOnly(sid).catch(() => {});
      void loadSessionMessagesOnly(parentID).catch(() => {});
      scheduleRefreshWorktreeStatus(parentID, 600);
    }
    void drainNextQueuedPrompt(sid);
    return;
  }
  const interrupted = Boolean(workspace.interruptedBySession[sid]);
  const explicitAbnormalBeforeRefresh = hasExplicitAbnormalLatestTurn(
    workspace.messagesBySession[sid]
  );
  const confirmed = Boolean(options.confirmedCompleted || options.notifyCompletion);
  if (explicitAbnormalBeforeRefresh) {
    setWorkspace("unreadCompletedBySession", sid, false);
  } else if (options.wasBusy && sid !== workspace.activeSessionID && !interrupted && confirmed) {
    setWorkspace("unreadCompletedBySession", sid, true);
  }
  if (
    options.notifyCompletion &&
    !interrupted &&
    !explicitAbnormalBeforeRefresh &&
    !options.isScheduled
  ) {
    options.onCompleteNotify?.();
  }
  if (options.wasBusy) {
    autoStartLiveTurnConvoyPlans(sid);
    const needsBackgroundVerification =
      !confirmed &&
      !interrupted &&
      !explicitAbnormalBeforeRefresh &&
      sid !== workspace.activeSessionID;
    const shouldRefresh =
      sid === workspace.activeSessionID ||
      workspace.messagesBySession[sid] !== undefined ||
      options.notifyCompletion ||
      needsBackgroundVerification;
    const settled = shouldRefresh
      ? refreshSettledSessionMessages(sid)
          .then(() => {
            if (isSessionDeleted(sid)) return;
            const postOutcome = classifyLatestTurnOutcome(workspace.messagesBySession[sid]);
            if (postOutcome === "aborted" || postOutcome === "error") {
              setWorkspace("unreadCompletedBySession", sid, false);
              if (!workspace.interruptedBySession[sid] && !isSessionBusy(sid)) {
                pauseSessionGoal(sid, postOutcome === "aborted" ? "stopped" : "error");
              }
            } else if (
              needsBackgroundVerification &&
              postOutcome === "completed" &&
              sid !== workspace.activeSessionID &&
              !workspace.interruptedBySession[sid] &&
              !isSessionBusy(sid)
            ) {
              setWorkspace("unreadCompletedBySession", sid, true);
            }
            autoStartLiveTurnConvoyPlans(sid);
            options.onSettled?.();
          })
          .catch(console.error)
      : Promise.resolve().then(() => {
          options.onSettled?.();
        });
    void settled.finally(() => {
      if (isSessionDeleted(sid)) return;
      void drainNextQueuedPrompt(sid);
      void advanceSessionGoal(sid);
    });
  } else {
    void drainNextQueuedPrompt(sid);
  }
}

function finishIdleSessions(sessionIDs: string[]): void {
  for (const sid of sessionIDs) {
    settleIdleSessionTurn(sid, { wasBusy: true });
  }
}

export interface ManagedStatusSessionMeta {
  projectID?: string;
  parentID?: string;
  surface?: "code" | "work";
  archived?: boolean;
}

export interface CountRunningProjectSessionsOptions {
  projectPath: string;
  projectID?: string | null;
  sessions?: readonly SessionInfo[];
  extraFolders?: ReadonlyArray<{ path: string } | string>;
  surface?: "code" | "work";
  excludeArchived?: boolean;
}

function comparableDirKey(raw?: string | null): string {
  const norm = stripWorktreePath(raw);
  if (!norm) return "";
  return /^[A-Za-z]:(?:\/|$)/.test(norm) || norm.startsWith("//")
    ? norm.toLowerCase()
    : norm;
}

function isRunningStatus(status: SessionStatus | undefined): boolean {
  return status?.type === "busy" || status?.type === "retry";
}

/**
 * Counts distinct executing root tasks owned by one workspace/project.
 * Uses stable `projectID` attribution first (preventing shared-folder double
 * counting across multi-folder workspaces), filters by surface and optional
 * archived state, and rolls running subagents up to their root task.
 */
export function countRunningProjectSessions(
  options: CountRunningProjectSessionsOptions
): number {
  const primaryRoot = normalizeFolderPath(options.projectPath);
  const primaryRootKey = comparableDirKey(primaryRoot);
  const explicitID = (options.projectID || "").trim();
  let profile = explicitID ? findWorkspaceProfileById(explicitID) : undefined;
  if (!profile && primaryRoot) {
    const byDir = findWorkspaceProfileByDir(primaryRoot);
    if (byDir && comparableDirKey(workspacePrimaryFolder(byDir)) === primaryRootKey) {
      profile = byDir;
    }
  }

  const expectedIDs = new Set<string>();
  const primaryExpectedID =
    explicitID ||
    profile?.id ||
    (primaryRootKey &&
    primaryRootKey === comparableDirKey(workspace.rootDir) &&
    workspace.activeProjectID
      ? workspace.activeProjectID.trim()
      : "");
  if (primaryExpectedID) expectedIDs.add(primaryExpectedID);
  if (profile?.aliases) {
    for (const alias of profile.aliases) {
      const clean = (alias || "").trim();
      if (clean) expectedIDs.add(clean);
    }
  }

  const rootKeys = new Set<string>();
  const addRoot = (p?: string | null) => {
    const key = comparableDirKey(p);
    if (key) rootKeys.add(key);
  };
  addRoot(primaryRoot);
  if (profile?.folders) {
    for (const f of profile.folders) addRoot(f?.path);
  }
  if (options.extraFolders) {
    for (const f of options.extraFolders) {
      addRoot(typeof f === "string" ? f : f?.path);
    }
  }
  if (rootKeys.size === 0 && expectedIDs.size === 0) return 0;

  const runningIDs: string[] = [];
  for (const [id, statusEntry] of Object.entries(workspace.statusBySession)) {
    if (!id || !isRunningStatus(statusEntry) || isSessionDeleted(id)) continue;
    runningIDs.push(id);
  }
  if (runningIDs.length === 0) return 0;

  const expectedSurface: "code" | "work" =
    options.surface ??
    (profile?.surface === "work" || profile?.surface === "code"
      ? profile.surface
      : isWorkSurfacePath(primaryRoot)
        ? "work"
        : "code");

  const scopedByID = new Map<string, SessionInfo>();
  if (options.sessions) {
    for (const s of options.sessions) {
      if (s?.id && !scopedByID.has(s.id)) scopedByID.set(s.id, s);
    }
  }

  const resolveEffectiveRootID = (id: string): string => {
    let curr = id;
    const visited = new Set<string>([curr]);
    for (let depth = 0; depth < 8; depth++) {
      const parent =
        resolveParentSessionID(curr, scopedByID) ||
        resolveParentSessionID(curr) ||
        (scopedByID.get(curr)?.parentID || indexedSession(curr)?.parentID || "").trim() ||
        null;
      if (!parent || visited.has(parent) || isSessionDeleted(parent)) break;
      visited.add(parent);
      curr = parent;
    }
    return curr;
  };

  const isArchivedID = (id: string, item?: SessionInfo) =>
    item ? isSessionArchived(item) : isSessionIDArchived(id);

  const belongsToTarget = (sid: string, rootID: string): boolean => {
    const info = scopedByID.get(sid);
    const indexed = indexedSession(sid);
    const rootInfo = rootID !== sid ? scopedByID.get(rootID) : undefined;
    const rootIndexed = rootID !== sid ? indexedSession(rootID) : undefined;

    const explicitSurface =
      info?.surface ?? indexed?.surface ?? rootInfo?.surface ?? rootIndexed?.surface;
    const rawDir =
      info?.directory ||
      indexed?.directory ||
      workspace.worktreeBySession[sid]?.directory ||
      rootInfo?.directory ||
      rootIndexed?.directory ||
      workspace.worktreeBySession[rootID]?.directory ||
      "";
    const sessionSurface: "code" | "work" =
      explicitSurface === "work" || explicitSurface === "code"
        ? explicitSurface
        : rawDir
          ? isWorkSurfacePath(rawDir)
            ? "work"
            : "code"
          : resolveSessionSurface(rootInfo || info || { id: sid });
    if (sessionSurface !== expectedSurface) return false;

    if (options.excludeArchived) {
      if (isArchivedID(rootID, rootInfo ?? (rootID === sid ? info : undefined))) return false;
      if (rootID !== sid && isArchivedID(sid, info)) return false;
    }

    const ownerID = (
      rootInfo?.projectID ||
      rootIndexed?.projectID ||
      info?.projectID ||
      indexed?.projectID ||
      ""
    ).trim();
    if (ownerID) {
      if (expectedIDs.size > 0) {
        if (expectedIDs.has(ownerID)) return true;
        if (findWorkspaceProfileById(ownerID)) return false;
        if (!scopedByID.has(sid) && !scopedByID.has(rootID)) return false;
      } else {
        const ownerProfile = findWorkspaceProfileById(ownerID);
        if (ownerProfile && !ownerProfile.hidden) {
          const ownerPrimaryKey = comparableDirKey(workspacePrimaryFolder(ownerProfile));
          if (!primaryRootKey || ownerPrimaryKey !== primaryRootKey) return false;
        }
      }
    }

    const strippedKey = comparableDirKey(rawDir);
    if (strippedKey) {
      if (!rootKeys.has(strippedKey)) return false;
      const dirOwner = findWorkspaceProfileByDir(rawDir);
      if (dirOwner) {
        if (expectedIDs.size > 0) {
          if (!expectedIDs.has(dirOwner.id)) return false;
        } else if (
          !dirOwner.hidden &&
          primaryRootKey &&
          comparableDirKey(workspacePrimaryFolder(dirOwner)) !== primaryRootKey
        ) {
          return false;
        }
      }
      return true;
    }

    return !ownerID && (scopedByID.has(sid) || scopedByID.has(rootID));
  };

  const seenRoots = new Set<string>();
  for (const sid of runningIDs) {
    const rootID = resolveEffectiveRootID(sid);
    if (seenRoots.has(rootID)) continue;
    if (!belongsToTarget(sid, rootID)) continue;
    seenRoots.add(rootID);
  }
  return seenRoots.size;
}

/**
 * Applies the authoritative busy set from the unified stream. Sessions the
 * snapshot omits are idle; this is safe across projects because the runner
 * tracks every Hoxi-managed session in one process table.
 */
export function applyManagedStatusSnapshot(
  busySessionIDs: string[],
  stalledBySession: Record<string, number> = {},
  pendingSteerBySession?: Record<string, string[]>,
  compacting?: Record<string, number>,
  busyMeta?: Record<string, ManagedStatusSessionMeta>
): void {
  managedSnapshotSeen = true;
  const busy = new Set(busySessionIDs.filter((id) => typeof id === "string" && id));
  const now = Date.now();
  const newlyIdle: string[] = [];

  setWorkspace(
    produce((state) => {
      for (const sid of busy) {
        if (isSessionDeleted(sid)) continue;
        const meta = busyMeta?.[sid];
        const metaProjectID = meta?.projectID?.trim() || "";
        const metaParentID = meta?.parentID?.trim() || "";
        const metaSurface =
          meta?.surface === "code" || meta?.surface === "work" ? meta.surface : undefined;
        const prevIdx = state.sessionIndex[sid];
        if (!prevIdx) {
          state.sessionIndex[sid] = {
            managed: true,
            updated: 0,
            ...(metaProjectID ? { projectID: metaProjectID } : {}),
            ...(metaParentID ? { parentID: metaParentID } : {}),
            ...(metaSurface ? { surface: metaSurface } : {}),
            ...(meta?.archived !== undefined ? { archived: meta.archived } : {}),
          };
        } else {
          if (!prevIdx.managed) prevIdx.managed = true;
          if (metaProjectID && prevIdx.projectID !== metaProjectID) {
            prevIdx.projectID = metaProjectID;
          }
          if (!prevIdx.parentID && metaParentID) prevIdx.parentID = metaParentID;
          if (!prevIdx.surface && metaSurface) prevIdx.surface = metaSurface;
          if (meta?.archived !== undefined && (prevIdx.archived === undefined || meta.archived)) {
            prevIdx.archived = meta.archived;
          }
        }
        if (state.statusBySession[sid]?.type === "busy" || state.statusBySession[sid]?.type === "retry") {
          continue;
        }
        state.statusBySession[sid] = { type: "busy" };
        state.unreadCompletedBySession[sid] = false;
        state.awaitingReplyBySession[sid] = false;
        state.stalledSinceBySession[sid] = 0;
      }
      for (const [sid, current] of Object.entries(state.statusBySession)) {
        if (current?.type !== "busy" && current?.type !== "retry") continue;
        if (busy.has(sid)) {
          const since = stalledBySession[sid];
          if (since) state.stalledSinceBySession[sid] = since;
          if (current.type === "busy" && compacting !== undefined) {
            const request = compacting[sid];
            if (request > 0) current.compactionRequest = request;
            else delete current.compactionRequest;
          }
          continue;
        }
        if (!isManagedSession(sid)) continue;
        // A prompt dispatched moments ago may not have reached the process
        // table yet; do not race the snapshot against it.
        if (now - lastPromptDispatchedAt(sid) <= 3500) continue;
        state.statusBySession[sid] = { type: "idle" };
        state.stalledSinceBySession[sid] = 0;
        delete state.pendingSteerBySession[sid];
        state.sessionFinishedAt[sid] = now;
        newlyIdle.push(sid);
      }
      if (pendingSteerBySession !== undefined) {
        const activePending = new Set<string>();
        for (const [sid, rawIDs] of Object.entries(pendingSteerBySession)) {
          if (isSessionDeleted(sid)) continue;
          const clean = normalizePendingSteerIDs(rawIDs);
          if (clean.length > 0) {
            const prev = state.pendingSteerBySession[sid];
            if (!prev || prev.length !== clean.length || !clean.every((id, i) => prev[i] === id)) {
              state.pendingSteerBySession[sid] = clean;
            }
            activePending.add(sid);
          }
        }
        for (const sid of Object.keys(state.pendingSteerBySession)) {
          if (!activePending.has(sid)) {
            delete state.pendingSteerBySession[sid];
          }
        }
      }
    })
  );

  if (newlyIdle.length > 0) finishIdleSessions(newlyIdle);
}

export async function syncSessionStatuses(directory?: string): Promise<void> {
  try {
    const dirs = collectStatusDirectories(directory);
    const results = await Promise.allSettled(
      dirs.map((dir) => hoxiAPI.getSessionStatuses(dir))
    );
    const remoteStatuses: Record<string, SessionStatus> = {};
    const queriedDirs = new Set<string>();
    results.forEach((res, i) => {
      if (res.status !== "fulfilled") return;
      const dir = normalizeFolderPath(dirs[i]);
      if (dir) queriedDirs.add(dir);
      for (const [sid, status] of Object.entries(res.value || {})) {
        if (!remoteStatuses[sid] || remoteStatuses[sid].type === "idle") {
          remoteStatuses[sid] = status;
        }
      }
    });
    if (queriedDirs.size === 0) return;
    const now = Date.now();
    const newlyIdleSessions: string[] = [];

    setWorkspace(
      produce((state) => {
        for (const [sid, status] of Object.entries(remoteStatuses)) {
          if (isSessionDeleted(sid)) continue;
          // A directory poll may have started before the last progress event.
          // Only SSE updates managed compaction once the stream is established,
          // while still letting non-busy states transition to busy.
          const streamManaged = managedSnapshotSeen && isManagedSession(sid);
          const effectiveStatus =
            streamManaged && status?.type === "busy" && status.compactionRequest
              ? { type: "busy" as const, ...(status.stalledSince ? { stalledSince: status.stalledSince } : {}) }
              : status;
          if (
            effectiveStatus?.type === "idle" &&
            now - lastPromptDispatchedAt(sid) <= 3500
          ) {
            continue;
          }
          if (effectiveStatus?.type === "retry" && handleSessionRetryStatus(sid, effectiveStatus)) {
            continue;
          }
          const prevStatus = state.statusBySession[sid];
          const prev = prevStatus?.type;
          const prevMsg = prevStatus?.type === "retry" ? prevStatus.message : undefined;
          const nextMsg = effectiveStatus?.type === "retry" ? effectiveStatus.message : undefined;
          const progressChanged = !streamManaged && prevStatus?.type === "busy" && effectiveStatus?.type === "busy" &&
            prevStatus.compactionRequest !== effectiveStatus.compactionRequest;
          if (prev !== effectiveStatus?.type || prevMsg !== nextMsg || progressChanged) {
            state.statusBySession[sid] = effectiveStatus;
          }
          // Live `session.stall` events clear the flag; a snapshot only
          // restores it (e.g. after reconnecting) or drops it once idle.
          if (effectiveStatus?.type !== "busy") state.stalledSinceBySession[sid] = 0;
          else if (effectiveStatus.stalledSince) state.stalledSinceBySession[sid] = effectiveStatus.stalledSince;
          if (effectiveStatus?.type === "idle") {
            delete state.pendingSteerBySession[sid];
          }
          if ((prev === "busy" || prev === "retry") && effectiveStatus?.type === "idle") {
            newlyIdleSessions.push(sid);
          }
        }
        for (const [sid, current] of Object.entries(state.statusBySession)) {
          if (current?.type !== "busy" && current?.type !== "retry") continue;
          if (remoteStatuses[sid]) continue;
          // Managed sessions are authoritative from the global stream snapshot;
          // a per-directory query can never prove one of them is idle.
          if (isManagedSession(sid)) {
            if (managedSnapshotSeen) continue;
            const dispatchedAt = lastPromptDispatchedAt(sid);
            if (now - dispatchedAt > 3500) {
              state.statusBySession[sid] = { type: "idle" };
              newlyIdleSessions.push(sid);
            }
            continue;
          }
          // Unadopted sessions are only proven idle when their own directory
          // was actually queried in this round.
          const dir = normalizeFolderPath(sessionDirectory(sid));
          if (!dir || !queriedDirs.has(dir)) continue;
          const dispatchedAt = lastPromptDispatchedAt(sid);
          if (now - dispatchedAt > 3500) {
            state.statusBySession[sid] = { type: "idle" };
            state.sessionFinishedAt[sid] = now;
            delete state.stalledSinceBySession[sid];
            newlyIdleSessions.push(sid);
          }
        }
      })
    );

    finishIdleSessions(newlyIdleSessions);
  } catch (err) {
    console.warn("syncSessionStatuses warning:", err);
  }
}
