// web/src/store/subagent-sessions.ts
// Subagent (task tool) session tree: child-ID resolution, titles, liveness,
// parent/root lookups, code-session partitioning and drawer expansion state.
import { createMemo, createRoot, createSignal, untrack } from "solid-js";
import { unwrap } from "solid-js/store";
import { isServer } from "solid-js/web";
import { hoxiAPI } from "../services/api";
import type { SessionInfo, ToolPart } from "../services/sse-types";
import {
  getSubagentLinkVersion,
  lookupSubagentChildren,
  lookupSubagentParent,
  subagentChildIDFromPart,
} from "./message-lookup";
import { isSessionArchived, isSessionBusy } from "./session-query";
import { indexedSession, resolveSessionSurface } from "./session-index";
import { subagentDisplayTitle, type SubagentTitle } from "./session-title";
import { getSessionIndexMutationVersion, workspace, type MessageTurn } from "./workspace-state";

export function extractChildSubagentSessionId(tp: ToolPart): string | undefined {
  const direct = subagentChildIDFromPart(tp);
  if (direct) return direct;
  const input = tp.state.input as Record<string, any> | undefined;
  let desc = typeof input?.description === "string" ? input.description.trim() : "";
  if (!desc) {
    const raw = (tp.state as { raw?: string }).raw;
    if (typeof raw === "string") {
      const m = raw.match(/"description"\s*:\s*"((?:\\.|[^"\\])*)"/);
      if (m?.[1]) desc = m[1].trim();
    }
  }
  if (tp.sessionID && desc) {
    const matched = projectChildren(tp.sessionID).find(
      (s) =>
        typeof s.title === "string" &&
        (s.title === desc || s.title.startsWith(`${desc} (`) || s.title.includes(desc))
    );
    if (matched?.id) return matched.id;
  }
  return undefined;
}

/** 1-based spawn order of `childID` among its parent's subagents, or 0 when unknown. */
export function subagentOrdinal(parentID?: string | null, childID?: string | null): number {
  if (!parentID || !childID) return 0;
  const seen = new Set<string>();
  for (const turn of workspace.messagesBySession[parentID] ?? []) {
    for (const part of turn.parts ?? []) {
      if (part.type !== "tool" || (part.tool || "").toLowerCase() !== "task") continue;
      const id = extractChildSubagentSessionId(part as ToolPart);
      if (!id || seen.has(id)) continue;
      seen.add(id);
      if (id === childID) return seen.size;
    }
  }
  const siblings = projectChildren(parentID).slice()
    .sort((a, b) => (a.time?.created || 0) - (b.time?.created || 0));
  return siblings.findIndex((s) => s.id === childID) + 1;
}

/** Display title for a subagent, falling back to "Subtask N" when it repeats its parent's title. */
export function resolveSubagentTitle(
  parentID: string | null | undefined,
  childID: string | null | undefined,
  rawTitle?: string | null,
  parentTitleHint?: string | null,
): SubagentTitle {
  const parentTitle =
    parentTitleHint !== undefined
      ? parentTitleHint
      : parentID
        ? projectSessionByID(parentID)?.title
        : undefined;
  const fallback = rawTitle || (childID ? projectSessionByID(childID)?.title : undefined);
  return subagentDisplayTitle(parentTitle, fallback, () => subagentOrdinal(parentID, childID));
}

function isChildSubagentTurnCompletedCleanly(childSessionID?: string): boolean {
  if (!childSessionID || workspace.interruptedBySession[childSessionID]) return false;
  const turns = workspace.messagesBySession[childSessionID];
  if (!turns || turns.length === 0) return false;
  const lastTurn = turns[turns.length - 1];
  if (lastTurn.info.role !== "assistant") return false;
  if (!lastTurn.info.time?.completed || Boolean(lastTurn.info.error)) return false;
  return !(lastTurn.parts ?? []).some(
    (p) => p.type === "tool" && (p.state.status === "running" || p.state.status === "pending")
  );
}

export function isSubagentToolAlive(
  tp: ToolPart,
  parentSessionID?: string | null
): boolean {
  const childSessionID = extractChildSubagentSessionId(tp);
  if (childSessionID && isSessionBusy(childSessionID)) return true;

  const rawStatus = tp.state.status;
  if (rawStatus !== "running" && rawStatus !== "pending") return false;

  if (childSessionID) {
    if (workspace.interruptedBySession[childSessionID]) return false;
    if (workspace.statusBySession[childSessionID]?.type === "idle") return false;
    if (isChildSubagentTurnCompletedCleanly(childSessionID)) return false;
  }

  const parentID = parentSessionID ?? tp.sessionID;
  return parentID ? isSessionBusy(parentID) : false;
}

export function isSubagentToolInterrupted(
  tp: ToolPart,
  parentSessionID?: string | null
): boolean {
  if (isSubagentToolAlive(tp, parentSessionID)) return false;
  const childSessionID = extractChildSubagentSessionId(tp);
  if (childSessionID && workspace.interruptedBySession[childSessionID]) return true;

  const rawStatus = tp.state.status;
  if (rawStatus === "running" || rawStatus === "pending") {
    if (childSessionID && isChildSubagentTurnCompletedCleanly(childSessionID)) {
      return false;
    }
    return true;
  }
  return rawStatus === "error" && Boolean(childSessionID);
}

export function childSubagentIDsFromTurns(
  turns: readonly MessageTurn[] | undefined,
): string[] {
  if (!turns || turns.length === 0) return [];
  const ids: string[] = [];
  const seen = new Set<string>();
  for (const turn of turns) {
    for (const part of turn.parts ?? []) {
      if (part.type === "tool") {
        const lower = (part.tool || "").toLowerCase();
        if (lower === "task" || lower === "agent" || lower.includes("subagent")) {
          const cid = extractChildSubagentSessionId(part);
          if (cid && !seen.has(cid)) {
            seen.add(cid);
            ids.push(cid);
          }
        }
      }
    }
  }
  return ids;
}

export function collectChildSubagentSessionIDs(parentSessionID: string): string[] {
  const childIDs = new Set<string>();
  for (const s of projectChildren(parentSessionID)) childIDs.add(s.id);
  for (const cid of lookupSubagentChildren(parentSessionID)) {
    childIDs.add(cid);
  }
  for (const cid of childSubagentIDsFromTurns(workspace.messagesBySession[parentSessionID])) {
    childIDs.add(cid);
  }
  return Array.from(childIDs);
}

export async function deleteChildSubagentSessionsBackend(
  childIDs: string[],
  targetDir?: string
): Promise<void> {
  await Promise.all(
    childIDs.map(async (cid) => {
      try {
        await hoxiAPI.abortSession(cid, targetDir);
      } catch {
        /* ignore */
      }
      try {
        await hoxiAPI.deleteSession(cid, targetDir);
      } catch {
        /* ignore */
      }
    })
  );
}

// The SSE focus check runs before batching. Index only the current project's
// rows and IDs, reading parentID from the live row so reparenting stays reactive.
// Solid's server build evaluates memos only once, so use a direct lookup there.
export const projectSessionByID = isServer
  ? (id: string) => workspace.sessions.find((session) => session.id === id)
  : createRoot(() => {
      const rows = createMemo(() => {
        const byID = new Map<string, SessionInfo>();
        for (const session of workspace.sessions) byID.set(session.id, session);
        return byID;
      });
      return (id: string) => rows().get(id);
    });

// A task tree visits every child, including leaves. Group the live project rows
// once per membership/parent change instead of scanning the project per node.
const projectChildren = isServer
  ? (parentID: string) => workspace.sessions.filter((session) => session.parentID === parentID)
  : createRoot(() => {
      const rows = createMemo(() => {
        const byParent = new Map<string, SessionInfo[]>();
        for (const session of workspace.sessions) {
          const parentID = session.parentID;
          if (!parentID) continue;
          const children = byParent.get(parentID);
          if (children) children.push(session);
          else byParent.set(parentID, [session]);
        }
        return byParent;
      });
      return (parentID: string): readonly SessionInfo[] => rows().get(parentID) ?? [];
    });

function isKnownParentSession(
  parentID: string | null | undefined,
  sessionID: string,
  byID?: ReadonlyMap<string, SessionInfo>,
): string | null {
  const clean = (parentID || "").trim();
  if (!clean || clean === sessionID) return null;
  if (byID) return byID.has(clean) ? clean : null;
  if (projectSessionByID(clean)) return clean;
  if (indexedSession(clean)) return clean;
  if (workspace.messagesBySession[clean]) return clean;
  return null;
}

/**
 * Resolves the immediate parent session ID of `sessionID` (if it is a subagent session),
 * checking optional `byID`, `workspace.sessions`, `sessionIndex`, and `task` tool calls.
 * An orphaned reference whose parent session no longer exists returns `null`.
 */
export function resolveParentSessionID(
  sessionID: string | null | undefined,
  byID?: ReadonlyMap<string, SessionInfo>,
): string | null {
  if (!sessionID) return null;
  if (byID?.has(sessionID)) {
    const localParent = isKnownParentSession(byID.get(sessionID)?.parentID, sessionID, byID);
    if (localParent) return localParent;
    const indexedParent = isKnownParentSession(indexedSession(sessionID)?.parentID, sessionID, byID);
    if (indexedParent) return indexedParent;
    return isKnownParentSession(lookupSubagentParent(sessionID), sessionID, byID);
  }
  const info = projectSessionByID(sessionID);
  const directParent = isKnownParentSession(info?.parentID, sessionID, byID);
  if (directParent) return directParent;
  const indexedParent = isKnownParentSession(indexedSession(sessionID)?.parentID, sessionID, byID);
  if (indexedParent) return indexedParent;
  return isKnownParentSession(lookupSubagentParent(sessionID), sessionID, byID);
}

/**
 * Walks up parent links to return the root/primary session ID.
 */
export function resolveRootSessionID(
  sessionID: string | null | undefined,
  byID?: ReadonlyMap<string, SessionInfo>,
): string | null {
  if (!sessionID) return null;
  let curr: string = sessionID;
  const visited = new Set<string>([curr]);
  for (let depth = 0; depth < 8; depth++) {
    const parent = resolveParentSessionID(curr, byID);
    if (!parent || visited.has(parent)) break;
    visited.add(parent);
    curr = parent;
  }
  return curr;
}

/**
 * Groups non-archived child sessions (subagents and convoy subtasks) under
 * their root parent session ID in chronological spawn order.
 */
export function groupSubagentsByRoot(
  rawSessions: readonly SessionInfo[],
  precomputedByID?: ReadonlyMap<string, SessionInfo>,
): Map<string, SessionInfo[]> {
  let combinedByID: ReadonlyMap<string, SessionInfo>;
  if (precomputedByID) {
    combinedByID = precomputedByID;
  } else {
    const built = new Map<string, SessionInfo>();
    for (const s of workspace.sessions) {
      if (s?.id) built.set(s.id, s);
    }
    for (const s of rawSessions) {
      if (s?.id) built.set(s.id, s);
    }
    combinedByID = built;
  }

  const grouped = new Map<string, Map<string, SessionInfo>>();
  const addChild = (rootID: string, child: SessionInfo) => {
    if (!rootID || !child?.id || child.id === rootID || isSessionArchived(child)) return;
    let bucket = grouped.get(rootID);
    if (!bucket) {
      bucket = new Map<string, SessionInfo>();
      grouped.set(rootID, bucket);
    }
    if (!bucket.has(child.id)) {
      bucket.set(child.id, child);
    }
  };

  for (const s of rawSessions) {
    if (!s?.id || isSessionArchived(s)) continue;
    const rootID = resolveRootSessionID(s.id, combinedByID);
    if (rootID && rootID !== s.id) {
      addChild(rootID, s);
    }
  }

  for (const s of rawSessions) {
    if (!s?.id || isSessionArchived(s) || resolveParentSessionID(s.id, combinedByID)) continue;
    for (const childID of lookupSubagentChildren(s.id)) {
      const child = combinedByID.get(childID);
      if (child && !isSessionArchived(child)) {
        addChild(s.id, child);
      }
    }
    // `lookupSubagentChildren` already tracks real task/agent link updates via
    // `subagentLinkVersion`; untracking the fallback turn scan keeps ordinary
    // text/tool stream updates from invalidating sidebar session projections.
    const turnChildIDs = untrack(() => childSubagentIDsFromTurns(workspace.messagesBySession[s.id]));
    for (const childID of turnChildIDs) {
      const child = combinedByID.get(childID);
      if (child && !isSessionArchived(child)) {
        addChild(s.id, child);
      }
    }
  }

  const result = new Map<string, SessionInfo[]>();
  for (const [rootID, bucket] of grouped.entries()) {
    const list = Array.from(bucket.values()).sort((a, b) => {
      const ta = a.time?.created || a.time?.updated || 0;
      const tb = b.time?.created || b.time?.updated || 0;
      return ta !== tb ? ta - tb : a.id.localeCompare(b.id);
    });
    if (list.length > 0) {
      result.set(rootID, list);
    }
  }
  return result;
}

export interface CodeSessionPartition {
  codeSessions: SessionInfo[];
  roots: SessionInfo[];
  subagentsByRoot: Map<string, SessionInfo[]>;
}

/**
 * Filters a project's session list down to the code surface and partitions it
 * into top-level root sessions and subagent groups keyed by root session ID.
 */
export function partitionCodeSessions(
  rawSessions: readonly SessionInfo[],
): CodeSessionPartition {
  const codeSessions = rawSessions.filter((s) => resolveSessionSurface(s) === "code");
  const byID = new Map<string, SessionInfo>();
  for (const s of codeSessions) {
    if (s?.id) byID.set(s.id, s);
  }
  const roots = codeSessions.filter((s) => !resolveParentSessionID(s.id, byID));
  const subagentsByRoot = groupSubagentsByRoot(codeSessions, byID);
  return { codeSessions, roots, subagentsByRoot };
}

interface CachedCodePartitionEntry {
  linkVer: number;
  idxVer: number;
  partition: CodeSessionPartition;
}

const codePartitionCache = new WeakMap<readonly SessionInfo[], CachedCodePartitionEntry>();

/**
 * Memoizes `partitionCodeSessions` by array identity for plain cached project
 * lists (`projectSessions[path]`), while evaluating store proxies (`workspace.sessions`)
 * directly so in-place store mutations stay reactive.
 */
export function partitionCachedCodeSessions(
  rawSessions: readonly SessionInfo[],
): CodeSessionPartition {
  if (rawSessions.length === 0) {
    return { codeSessions: [], roots: [], subagentsByRoot: new Map() };
  }
  if (unwrap(rawSessions) !== rawSessions) {
    return partitionCodeSessions(rawSessions);
  }
  const linkVer = getSubagentLinkVersion();
  const idxVer = getSessionIndexMutationVersion();
  const hit = codePartitionCache.get(rawSessions);
  if (hit && hit.linkVer === linkVer && hit.idxVer === idxVer) {
    return hit.partition;
  }
  const partition = partitionCodeSessions(rawSessions);
  codePartitionCache.set(rawSessions, { linkVer, idxVer, partition });
  return partition;
}

function matchesSubagentQuery(session: SessionInfo, queryLower: string): boolean {
  return (
    !queryLower ||
    (session.title || "").toLowerCase().includes(queryLower) ||
    (session.slug || "").toLowerCase().includes(queryLower)
  );
}

const EMPTY_SIDEBAR_SUBAGENTS: SessionInfo[] = [];

export type SubagentSessionStatus =
  | "approval"
  | "running"
  | "error"
  | "interrupted"
  | "completed";

/**
 * Lists all non-archived child subagent sessions (task tool & Convoy subtasks,
 * including nested descendants) belonging to the root conversation of `sessionID`,
 * sorted chronologically by spawn time.
 */
export function listRootSubagentSessions(
  sessionID: string | null | undefined,
): SessionInfo[] {
  if (!sessionID) return EMPTY_SIDEBAR_SUBAGENTS;
  const byID = new Map<string, SessionInfo>();
  for (const s of workspace.sessions) {
    if (s?.id) byID.set(s.id, s);
  }
  const rootID = resolveRootSessionID(sessionID, byID) || sessionID;
  const bucket = new Map<string, SessionInfo>();
  const addChild = (child: SessionInfo) => {
    if (!child?.id || child.id === rootID || isSessionArchived(child)) return;
    if (!bucket.has(child.id)) bucket.set(child.id, child);
  };

  for (const s of workspace.sessions) {
    if (!s?.id || s.id === rootID || isSessionArchived(s)) continue;
    if (resolveRootSessionID(s.id, byID) === rootID) {
      addChild(s);
    }
  }

  const queue = [rootID];
  const visited = new Set<string>([rootID]);
  let depth = 0;
  while (queue.length > 0 && depth < 8) {
    const levelSize = queue.length;
    for (let i = 0; i < levelSize; i++) {
      const parentID = queue.shift()!;
      for (const childID of lookupSubagentChildren(parentID)) {
        if (!childID || visited.has(childID)) continue;
        visited.add(childID);
        queue.push(childID);
        const child = byID.get(childID);
        if (child && !isSessionArchived(child)) addChild(child);
      }
      const turnChildren = untrack(() =>
        childSubagentIDsFromTurns(workspace.messagesBySession[parentID]),
      );
      for (const childID of turnChildren) {
        if (!childID || visited.has(childID)) continue;
        visited.add(childID);
        queue.push(childID);
        const child = byID.get(childID);
        if (child && !isSessionArchived(child)) addChild(child);
      }
    }
    depth++;
  }

  if (bucket.size === 0) return EMPTY_SIDEBAR_SUBAGENTS;
  return Array.from(bucket.values()).sort((a, b) => {
    const ta = a.time?.created || a.time?.updated || 0;
    const tb = b.time?.created || b.time?.updated || 0;
    return ta !== tb ? ta - tb : a.id.localeCompare(b.id);
  });
}

/** Resolves a concise display status for one subagent session. */
export function resolveSubagentSessionStatus(
  sessionID: string,
  pendingSessions: ReadonlySet<string>,
): SubagentSessionStatus {
  if (pendingSessions.has(sessionID)) return "approval";
  if (isSessionBusy(sessionID)) return "running";
  if (workspace.interruptedBySession[sessionID]) return "interrupted";
  const turns = workspace.messagesBySession[sessionID];
  if (turns && turns.length > 0) {
    for (let i = turns.length - 1; i >= 0; i--) {
      if (turns[i].info.role !== "assistant") continue;
      if (turns[i].info.error || turns[i].info.finish === "interrupted" || turns[i].info.finish === "error") return "error";
      if (turns[i].info.finish === "aborted") return "interrupted";
      break;
    }
  }
  return "completed";
}

/**
 * Filters a root session's subagents down to those relevant in the left sidebar:
 * currently running, waiting on approval, actively viewed, or matching a sidebar search.
 * Completed historical subagents stay in the main timeline and Inspector Tasks view.
 */
export function filterSidebarSubagents(
  subagents: readonly SessionInfo[] | undefined,
  pendingSessions: ReadonlySet<string>,
  activeSessionID: string | null | undefined,
  filterQuery?: string,
): SessionInfo[] {
  if (!subagents || subagents.length === 0) return EMPTY_SIDEBAR_SUBAGENTS;
  const q = (filterQuery ?? "").trim().toLowerCase();
  const visible: SessionInfo[] = [];
  for (const sub of subagents) {
    if (
      sub.id === activeSessionID ||
      isSessionBusy(sub.id) ||
      pendingSessions.has(sub.id) ||
      (q.length > 0 && matchesSubagentQuery(sub, q))
    ) {
      visible.push(sub);
    }
  }
  return visible.length > 0 ? visible : EMPTY_SIDEBAR_SUBAGENTS;
}

/**
 * Returns true when the subagent drawer under a parent session should
 * automatically expand (running child, pending approval, active selection, or search match).
 */
export function shouldAutoExpandSubagents(
  subagents: readonly SessionInfo[] | undefined,
  pendingSessions: ReadonlySet<string>,
  filterQuery?: string,
): boolean {
  return (
    filterSidebarSubagents(
      subagents,
      pendingSessions,
      workspace.activeSessionID,
      filterQuery,
    ).length > 0
  );
}

export function countRunningSubagents(
  subagents: readonly SessionInfo[] | undefined,
): number {
  if (!subagents || subagents.length === 0) return 0;
  let count = 0;
  for (const sub of subagents) {
    if (isSessionBusy(sub.id)) count++;
  }
  return count;
}

type SubagentDrawerOverride =
  | { readonly kind: "expanded" }
  | { readonly kind: "collapsed" }
  | { readonly kind: "suppressed" };

const MAX_SUBAGENT_DRAWER_OVERRIDES = 512;
export const DEFAULT_VISIBLE_SUBAGENTS = 10;

const [subagentDrawerOverrides, setSubagentDrawerOverrides] = createSignal<
  Record<string, SubagentDrawerOverride>
>({});
const suppressedDrawerReleased = new Set<string>();

const [subagentDrawerLimits, setSubagentDrawerLimits] = createSignal<
  Record<string, number>
>({});

function resetSubagentDrawerLimit(sessionID: string): void {
  setSubagentDrawerLimits((prev) => {
    if (!(sessionID in prev)) return prev;
    const next = { ...prev };
    delete next[sessionID];
    return next;
  });
}

export function getSubagentVisibleLimit(sessionID: string): number {
  return subagentDrawerLimits()[sessionID] || DEFAULT_VISIBLE_SUBAGENTS;
}

export function loadMoreSubagents(
  sessionID: string,
  step = DEFAULT_VISIBLE_SUBAGENTS,
): void {
  if (!sessionID) return;
  setSubagentDrawerLimits((prev) => {
    const current = prev[sessionID] || DEFAULT_VISIBLE_SUBAGENTS;
    const next: Record<string, number> = { ...prev };
    delete next[sessionID];
    const keys = Object.keys(next);
    if (keys.length >= MAX_SUBAGENT_DRAWER_OVERRIDES) {
      delete next[keys[0]!];
    }
    next[sessionID] = current + Math.max(1, step);
    return next;
  });
}

export function partitionVisibleSubagents(
  subagents: readonly SessionInfo[],
  limit: number,
  pendingSessions: ReadonlySet<string>,
  activeSessionID: string | null,
): { visible: SessionInfo[]; hiddenCount: number } {
  const cap = Math.max(1, limit);
  if (subagents.length <= cap) {
    return { visible: subagents as SessionInfo[], hiddenCount: 0 };
  }
  const protectedIDs = new Set<string>();
  for (const sub of subagents) {
    if (
      sub.id === activeSessionID ||
      isSessionBusy(sub.id) ||
      pendingSessions.has(sub.id)
    ) {
      protectedIDs.add(sub.id);
    }
  }
  const maxUnprotected = Math.max(0, cap - protectedIDs.size);
  let unprotectedKept = 0;
  const visible: SessionInfo[] = [];
  for (const sub of subagents) {
    if (protectedIDs.has(sub.id)) {
      visible.push(sub);
    } else if (unprotectedKept < maxUnprotected) {
      visible.push(sub);
      unprotectedKept++;
    }
  }
  return {
    visible,
    hiddenCount: Math.max(0, subagents.length - visible.length),
  };
}

export function isSubagentDrawerExpanded(
  sessionID: string,
  autoExpand: boolean,
  defaultExpanded = false,
): boolean {
  const entry = subagentDrawerOverrides()[sessionID];
  if (!entry) return defaultExpanded || autoExpand;
  if (entry.kind === "expanded") return true;
  if (entry.kind === "collapsed") return autoExpand;
  if (!autoExpand) {
    suppressedDrawerReleased.delete(sessionID);
    suppressedDrawerReleased.add(sessionID);
    while (suppressedDrawerReleased.size > MAX_SUBAGENT_DRAWER_OVERRIDES) {
      const oldest = suppressedDrawerReleased.values().next().value;
      if (oldest === undefined) break;
      suppressedDrawerReleased.delete(oldest);
    }
    return false;
  }
  return suppressedDrawerReleased.has(sessionID);
}

export function setSubagentDrawerExpanded(
  sessionID: string,
  expanded: boolean,
  autoExpand: boolean,
): void {
  if (!sessionID) return;
  suppressedDrawerReleased.delete(sessionID);
  if (!expanded) resetSubagentDrawerLimit(sessionID);
  if (expanded && autoExpand) {
    setSubagentDrawerOverrides((prev) => {
      if (!(sessionID in prev)) return prev;
      const next: Record<string, SubagentDrawerOverride> = { ...prev };
      delete next[sessionID];
      return next;
    });
    return;
  }
  const override: SubagentDrawerOverride = expanded
    ? { kind: "expanded" }
    : autoExpand
      ? { kind: "suppressed" }
      : { kind: "collapsed" };
  setSubagentDrawerOverrides((prev) => {
    const next: Record<string, SubagentDrawerOverride> = { ...prev };
    delete next[sessionID];
    const keys = Object.keys(next);
    if (keys.length >= MAX_SUBAGENT_DRAWER_OVERRIDES) {
      const evicted = keys[0]!;
      delete next[evicted];
      suppressedDrawerReleased.delete(evicted);
    }
    next[sessionID] = override;
    return next;
  });
}

export function clearSubagentDrawerOverride(sessionID: string): void {
  if (!sessionID) return;
  suppressedDrawerReleased.delete(sessionID);
  resetSubagentDrawerLimit(sessionID);
  setSubagentDrawerOverrides((prev) => {
    if (!(sessionID in prev)) return prev;
    const next = { ...prev };
    delete next[sessionID];
    return next;
  });
}
