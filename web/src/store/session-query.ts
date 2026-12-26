// web/src/store/session-query.ts
// Read-only session lookups (directory, busy/archived/deleted flags, runtime).
// Leaf module (workspace-state + auto-models only) so every domain module can use
// it without creating import cycles.
import { createSignal } from "solid-js";
import {
  inferRunnerRuntimeFromSessionID,
  isRunnerSessionID,
  resolveRunnerRuntimeForProvider,
} from "../services/api";
import type { SessionInfo, SessionRuntime } from "../services/sse-types";
import { AUTO_PROVIDER_ID, peekAutoModelTarget } from "./auto-models";
import { findCachedSessionByID, indexedSession, isLocalArchivePending } from "./session-index";
import {
  AGENT_ENGINE_STORAGE_KEY,
  ORCHESTRATOR_PROVIDER_ID,
  preferredAgentEngine,
  setPreferredAgentEngine,
  workspace,
  type AgentEngineMode,
  type SelectedModel,
} from "./workspace-state";

export { AGENT_ENGINE_STORAGE_KEY, preferredAgentEngine, setPreferredAgentEngine };
export type { AgentEngineMode };

// Bumped when the user sends (or queues) a prompt or selects an active-task
// session so the timeline re-follows the live tail.
const [timelineFollowRequest, setTimelineFollowRequest] =
  createSignal<{ sessionID: string; seq: number } | null>(null);
export { timelineFollowRequest };

export function requestTimelineFollow(sessionID: string): void {
  setTimelineFollowRequest((prev) => ({ sessionID, seq: (prev?.seq ?? 0) + 1 }));
}

export function isSessionArchived(session: SessionInfo): boolean {
  if (isLocalArchivePending(session.id)) return true;
  const indexed = indexedSession(session.id);
  if (indexed?.archived !== undefined) return indexed.archived;
  return Boolean(session.time?.archived && session.time.archived > 0) || workspace.archivedSessionIDs.includes(session.id);
}

export function isSessionIDArchived(sessionID?: string | null): boolean {
  const sid = (sessionID || "").trim();
  if (!sid) return false;
  if (isLocalArchivePending(sid)) return true;
  const indexed = indexedSession(sid);
  if (indexed?.archived !== undefined) return indexed.archived;
  if (workspace.archivedSessionIDs.includes(sid)) return true;
  const cached = findCachedSessionByID(sid);
  return Boolean(cached?.time?.archived && cached.time.archived > 0);
}

const deletedSessionIDs = new Set<string>();
// Only the latest settled message can offer a next step. Keep one entry per
// session across timeline remounts, without persisting message content.
type GuideState = "dismissed" | "expanded" | "collapsed";
const [guideStates, setGuideStates] = createSignal<ReadonlyMap<string, { messageID: string; state: GuideState }>>(new Map());

export function turnGuideState(sessionID: string, messageID: string): GuideState {
  const entry = guideStates().get(sessionID);
  return entry?.messageID === messageID ? entry.state : "collapsed";
}

export function setTurnGuideState(sessionID: string, messageID: string, state: GuideState): void {
  if (!sessionID || !messageID || isSessionDeleted(sessionID)) return;
  setGuideStates((prev) => {
    const next = new Map(prev);
    next.delete(sessionID);
    next.set(sessionID, { messageID, state });
    if (next.size > 128) next.delete(next.keys().next().value!);
    return next;
  });
}

const MAX_DISMISSED_SHARED_BRANCH_NOTICES = 128;
const dismissedSharedBranchKeys = new Set<string>();
const [sharedBranchNoticeRev, setSharedBranchNoticeRev] = createSignal(0);

function formatSharedBranchNoticeKey(sessionID: string | null | undefined, peerIDs: string[]): string {
  const scope = (sessionID || "__draft__").trim() || "__draft__";
  const sorted = [...peerIDs].map((id) => id.trim()).filter(Boolean).sort();
  return `${scope}\0${sorted.join(",")}`;
}

export function isSharedBranchNoticeDismissed(
  sessionID: string | null | undefined,
  peerIDs: string[]
): boolean {
  sharedBranchNoticeRev();
  if (peerIDs.length === 0) return false;
  return dismissedSharedBranchKeys.has(formatSharedBranchNoticeKey(sessionID, peerIDs));
}

export function dismissSharedBranchNotice(
  sessionID: string | null | undefined,
  peerIDs: string[]
): void {
  if (peerIDs.length === 0) return;
  const key = formatSharedBranchNoticeKey(sessionID, peerIDs);
  if (dismissedSharedBranchKeys.has(key)) return;
  while (dismissedSharedBranchKeys.size >= MAX_DISMISSED_SHARED_BRANCH_NOTICES) {
    const oldest = dismissedSharedBranchKeys.values().next().value;
    if (oldest === undefined) break;
    dismissedSharedBranchKeys.delete(oldest);
  }
  dismissedSharedBranchKeys.add(key);
  setSharedBranchNoticeRev((v) => v + 1);
}

export function isSessionDeleted(id: string): boolean {
  return deletedSessionIDs.has(id);
}

const MAX_LIVE_STREAMED_MESSAGES = 256;
const liveStreamedAssistantMessages = new Set<string>();
const liveStreamedCountBySession = new Map<string, number>();
const [liveStreamedVersion, setLiveStreamedVersion] = createSignal(0);
const NORMAL_TERMINAL_ASSISTANT_FINISH = new Set(["stop", "end_turn"]);
const INTERMEDIATE_ASSISTANT_FINISH = new Set([
  "stop",
  "end_turn",
  "tool-calls",
  "tool_calls",
  "tool_use",
]);

function adjustLiveStreamedSessionCount(sid: string, delta: number): void {
  const next = (liveStreamedCountBySession.get(sid) ?? 0) + delta;
  if (next > 0) liveStreamedCountBySession.set(sid, next);
  else liveStreamedCountBySession.delete(sid);
}

export function hasAnyLiveStreamedAssistantMessages(): boolean {
  return liveStreamedAssistantMessages.size > 0;
}

export function hasLiveStreamedAssistantMessagesForSession(sessionID?: string | null): boolean {
  const sid = (sessionID || "").trim();
  return Boolean(sid && (liveStreamedCountBySession.get(sid) ?? 0) > 0);
}

export function markLiveStreamedAssistantMessage(
  sessionID?: string | null,
  messageID?: string | null
): void {
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return;
  if (workspace.interruptedBySession[sid]) return;
  const key = `${sid}\0${mid}`;
  if (liveStreamedAssistantMessages.has(key)) return;
  liveStreamedAssistantMessages.add(key);
  adjustLiveStreamedSessionCount(sid, 1);
  if (liveStreamedAssistantMessages.size > MAX_LIVE_STREAMED_MESSAGES) {
    const oldest = liveStreamedAssistantMessages.values().next().value;
    if (oldest !== undefined) {
      liveStreamedAssistantMessages.delete(oldest);
      const sep = oldest.indexOf("\0");
      if (sep > 0) adjustLiveStreamedSessionCount(oldest.slice(0, sep), -1);
    }
  }
  setLiveStreamedVersion((v) => v + 1);
}

export function isLiveStreamedAssistantMessage(
  sessionID?: string | null,
  messageID?: string | null
): boolean {
  void liveStreamedVersion();
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return false;
  return liveStreamedAssistantMessages.has(`${sid}\0${mid}`);
}

export function listLiveStreamedAssistantMessageIDs(
  sessionID?: string | null
): string[] {
  void liveStreamedVersion();
  const sid = (sessionID || "").trim();
  if (!sid) return [];
  const prefix = `${sid}\0`;
  const ids: string[] = [];
  for (const key of liveStreamedAssistantMessages) {
    if (key.startsWith(prefix)) {
      ids.push(key.slice(prefix.length));
    }
  }
  return ids;
}

export function consumeLiveStreamedAssistantMessage(
  sessionID?: string | null,
  messageID?: string | null
): void {
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return;
  if (liveStreamedAssistantMessages.delete(`${sid}\0${mid}`)) {
    adjustLiveStreamedSessionCount(sid, -1);
    setLiveStreamedVersion((v) => v + 1);
  }
}

export function isLiveAssistantTurnInProgress(
  sessionID?: string | null,
  messageID?: string | null
): boolean {
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return false;
  if (!isLiveStreamedAssistantMessage(sid, mid)) return false;
  if (workspace.interruptedBySession[sid]) return false;
  const turns = workspace.messagesBySession[sid];
  if (!turns || turns.length === 0) return isSessionBusy(sid);
  const idx = turns.findIndex((turn) => turn.info.id === mid);
  if (idx < 0) return isSessionBusy(sid);
  if (turns[idx].info.role !== "assistant") return false;
  for (let i = idx + 1; i < turns.length; i++) {
    if (turns[i].info.role === "user") return false;
  }
  if (isSessionBusy(sid)) return true;
  for (let i = idx; i < turns.length; i++) {
    const info = turns[i].info;
    if (info.role !== "assistant") continue;
    if (info.error) return false;
    if (!info.time?.completed || info.time.completed <= 0) return true;
  }
  return false;
}

export function isLiveAssistantTurnCompletedNormally(
  sessionID?: string | null,
  messageID?: string | null
): boolean {
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return false;
  if (!isLiveStreamedAssistantMessage(sid, mid)) return false;
  if (workspace.interruptedBySession[sid]) return false;
  if (isSessionBusy(sid)) return false;
  const turns = workspace.messagesBySession[sid];
  if (!turns || turns.length === 0) return false;
  const idx = turns.findIndex((turn) => turn.info.id === mid);
  if (idx < 0 || turns[idx].info.role !== "assistant") return false;
  let lastAssistantIdx = -1;
  for (let i = idx; i < turns.length; i++) {
    const info = turns[i].info;
    // A subsequent user message means `mid` belongs to a past turn and must never auto-start retroactively.
    if (i > idx && info.role === "user") return false;
    if (info.role === "assistant") lastAssistantIdx = i;
  }
  if (lastAssistantIdx < idx) return false;
  for (let i = idx; i <= lastAssistantIdx; i++) {
    const info = turns[i].info;
    if (info.role !== "assistant") continue;
    if (info.error) return false;
    if (!info.time?.completed || info.time.completed <= 0) return false;
    const finish = (info.finish || "").trim().toLowerCase();
    const allowed =
      i === lastAssistantIdx
        ? NORMAL_TERMINAL_ASSISTANT_FINISH
        : INTERMEDIATE_ASSISTANT_FINISH;
    if (!allowed.has(finish)) return false;
  }
  return true;
}

export function isLiveAssistantTurnSettledAbnormally(
  sessionID?: string | null,
  messageID?: string | null
): boolean {
  const sid = (sessionID || "").trim();
  const mid = (messageID || "").trim();
  if (!sid || !mid) return false;
  if (workspace.interruptedBySession[sid]) return true;
  if (isSessionBusy(sid)) return false;
  const turns = workspace.messagesBySession[sid];
  if (!turns || turns.length === 0) return false;
  const idx = turns.findIndex((turn) => turn.info.id === mid);
  if (idx < 0 || turns[idx].info.role !== "assistant") return false;
  let lastAssistantIdx = -1;
  for (let i = idx; i < turns.length; i++) {
    const info = turns[i].info;
    if (i > idx && info.role === "user") return true;
    if (info.role === "assistant") lastAssistantIdx = i;
  }
  if (lastAssistantIdx < idx) return false;
  for (let i = idx; i <= lastAssistantIdx; i++) {
    const info = turns[i].info;
    if (info.role !== "assistant") continue;
    if (info.error) return true;
    if (!info.time?.completed || info.time.completed <= 0) return false;
    const finish = (info.finish || "").trim().toLowerCase();
    const allowed =
      i === lastAssistantIdx
        ? NORMAL_TERMINAL_ASSISTANT_FINISH
        : INTERMEDIATE_ASSISTANT_FINISH;
    if (!allowed.has(finish)) return true;
  }
  return false;
}

export function clearSessionLiveStreamedMessages(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  if (!liveStreamedCountBySession.has(sid)) return;
  const prefix = `${sid}\0`;
  let changed = false;
  for (const key of Array.from(liveStreamedAssistantMessages)) {
    if (key.startsWith(prefix)) {
      liveStreamedAssistantMessages.delete(key);
      changed = true;
    }
  }
  liveStreamedCountBySession.delete(sid);
  if (changed) setLiveStreamedVersion((v) => v + 1);
}

export function markSessionDeleted(id: string): void {
  deletedSessionIDs.add(id);
  if (guideStates().has(id)) {
    const next = new Map(guideStates());
    next.delete(id);
    setGuideStates(next);
  }
  clearSessionLiveStreamedMessages(id);
  const prefix = `${id}\0`;
  let removed = false;
  for (const key of Array.from(dismissedSharedBranchKeys)) {
    if (key.startsWith(prefix)) {
      dismissedSharedBranchKeys.delete(key);
      removed = true;
    }
  }
  if (removed) setSharedBranchNoticeRev((v) => v + 1);
}

export function activeSession(): SessionInfo | undefined {
  return workspace.sessions.find((s) => s.id === workspace.activeSessionID);
}

export function isSessionAwaitingReply(sessionID: string, fallback?: boolean): boolean {
  const live = workspace.awaitingReplyBySession[sessionID];
  return live !== undefined ? live : Boolean(fallback);
}

export function isManagedSession(sessionID?: string | null): boolean {
  if (!sessionID) return false;
  const session = workspace.sessions.find((s) => s.id === sessionID);
  if (session?.managed !== undefined) return Boolean(session.managed);
  if (session?.runtime && session.runtime !== "opencode") return true;
  const indexed = indexedSession(sessionID);
  if (indexed?.managed !== undefined) return Boolean(indexed.managed);
  if (indexed?.runtime && indexed.runtime !== "opencode") return true;
  return isRunnerSessionID(sessionID);
}

// Directory lookups must not fall back to the active project for a session that
// belongs elsewhere: a wrong directory sends writes, diffs and approvals into
// the wrong workspace. Only a session we know nothing about uses the root.
export function sessionDirectory(sessionID: string | null): string | undefined {
  if (!sessionID) return undefined;
  const meta = workspace.worktreeBySession[sessionID];
  const session = workspace.sessions.find((s) => s.id === sessionID);
  if (meta?.directory || session?.directory) {
    return meta?.directory || session?.directory;
  }
  if (session?.parentID) {
    const parentMeta = workspace.worktreeBySession[session.parentID];
    const parentSession = workspace.sessions.find((s) => s.id === session.parentID);
    if (parentMeta?.directory || parentSession?.directory) {
      return parentMeta?.directory || parentSession?.directory;
    }
  }
  const indexed = indexedSession(sessionID);
  if (indexed?.directory) return indexed.directory;
  const parentID = session?.parentID ?? indexed?.parentID;
  if (parentID) {
    const parentIndexed = indexedSession(parentID);
    if (parentIndexed?.directory) return parentIndexed.directory;
    const parentSession = workspace.sessions.find((s) => s.id === parentID);
    if (parentSession?.directory) return parentSession.directory;
  }
  const known = session || indexed;
  if (!known) return workspace.rootDir || undefined;
  // A known session without a directory may still be rooted in the active
  // project (unadopted OpenCode sessions often omit it). A session attributed
  // to a different project, or seen only in the global busy snapshot while not
  // present in the active project's session list, must never inherit the active root.
  const projectID = (session?.projectID || indexed?.projectID || "").trim();
  const activeProjectID = (workspace.activeProjectID || "").trim();
  if (projectID && activeProjectID && projectID !== activeProjectID) return undefined;
  if (!session && indexed && !indexed.directory) {
    if (!projectID || !activeProjectID || projectID !== activeProjectID) return undefined;
  }
  return workspace.rootDir || undefined;
}

export function activeDirectory(): string | undefined {
  if (!workspace.activeSessionID) return workspace.rootDir || undefined;
  return sessionDirectory(workspace.activeSessionID);
}

export function isSessionBusy(sessionID: string | null): boolean {
  if (!sessionID) return false;
  const st = workspace.statusBySession[sessionID]?.type;
  return st === "busy" || st === "retry";
}

export function isSessionTaskActive(sessionID: string | null): boolean {
  if (!sessionID) return false;
  if (isSessionBusy(sessionID)) return true;
  return (
    workspace.pendingPermissions.some(
      (p) =>
        p.sessionID === sessionID ||
        p.subagentSessionID === sessionID ||
        p.metadata?.subagentSessionID === sessionID
    ) ||
    workspace.pendingQuestions.some(
      (q) => q.sessionID === sessionID || q.subagentSessionID === sessionID
    )
  );
}

export function sessionsWithPendingPermission(): Set<string> {
  const set = new Set<string>();
  for (const p of workspace.pendingPermissions) {
    set.add(p.sessionID);
    const subID = p.subagentSessionID || p.metadata?.subagentSessionID;
    if (typeof subID === "string" && subID) set.add(subID);
  }
  for (const q of workspace.pendingQuestions) {
    set.add(q.sessionID);
    if (typeof q.subagentSessionID === "string" && q.subagentSessionID) {
      set.add(q.subagentSessionID);
    }
  }
  return set;
}

/**
 * True when sending would fail because no model is chosen: OpenCode and Go Native
 * need a configured model, while local CLI runtimes fall back to their own default.
 */
export function sessionNeedsModelSelection(sessionID?: string | null): boolean {
  const config = (sessionID && workspace.aiBySession[sessionID]) || workspace.defaultAI;
  if (config.model) return false;
  const agentModel = workspace.globalConfig?.agent?.[config.agent]?.model;
  if (typeof agentModel === "string" && agentModel) return false;
  const rt = sessionRuntimeForID(sessionID);
  return rt === "opencode" || rt === "native";
}

function hasConfiguredNonRunnerProvider(providerID?: string | null): boolean {
  const pid = providerID || "";
  if (!pid || !workspace.hoxiProviders?.[pid]) return false;
  const prov = workspace.providers.find((p) => p.id === pid);
  return prov?.source !== "runner";
}

export function resolveSessionTargetRuntime(
  sessionID?: string | null,
  providerID?: string | null
): SessionRuntime {
  if (providerID === ORCHESTRATOR_PROVIDER_ID) {
    return "native";
  }
  const hasConfigured = hasConfiguredNonRunnerProvider(providerID);
  const found = sessionID ? workspace.sessions.find((s) => s.id === sessionID) ?? indexedSession(sessionID) : undefined;
  const stickyEngine: AgentEngineMode =
    found?.runtime === "native"
      ? "native"
      : found?.runtime === "opencode"
        ? "opencode"
        : preferredAgentEngine();
  return resolveRunnerRuntimeForProvider(providerID, hasConfigured, stickyEngine);
}

export function sessionRuntimeForID(sessionID?: string | null): SessionRuntime {
  if (!sessionID) {
    const rawModel = workspace.defaultAI.model;
    if (rawModel?.providerID === ORCHESTRATOR_PROVIDER_ID) {
      return "native";
    }
    const resolved =
      rawModel?.providerID === AUTO_PROVIDER_ID
        ? peekAutoModelTarget(rawModel.modelID)
        : rawModel;
    const draftProv = resolved?.providerID;
    return resolveRunnerRuntimeForProvider(
      draftProv,
      hasConfiguredNonRunnerProvider(draftProv),
      preferredAgentEngine()
    );
  }
  const found = workspace.sessions.find((s) => s.id === sessionID);
  return found?.runtime || indexedSession(sessionID)?.runtime || inferRunnerRuntimeFromSessionID(sessionID) || preferredAgentEngine();
}

/**
 * Resolves the effective runtime a session will run on given its currently
 * selected Composer model (including Auto/Orchestrator indirection).
 */
export function effectiveSessionRuntimeForModel(
  sessionID?: string | null,
  model?: SelectedModel | null
): SessionRuntime {
  if (model?.providerID === ORCHESTRATOR_PROVIDER_ID) return "native";
  const resolved =
    model?.providerID === AUTO_PROVIDER_ID
      ? peekAutoModelTarget(model.modelID)
      : model;
  if (resolved?.providerID) {
    return resolveSessionTargetRuntime(sessionID, resolved.providerID);
  }
  return sessionRuntimeForID(sessionID);
}
