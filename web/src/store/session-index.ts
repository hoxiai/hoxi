// web/src/store/session-index.ts
// Cross-project session metadata. `workspace.sessions` only holds the active
// project, but status and approval reconciliation must still know where a
// session lives; this index survives project switches and transcript eviction.
import { batch } from "solid-js";
import type { SessionInfo } from "../services/sse-types";
import {
  ARCHIVED_SESSIONS_KEY,
  isImportedSessionTitle,
  setSessionIndexQuiet,
  setWorkspace,
  workspace,
  writeStorageJSON,
  type SessionIndexEntry,
} from "./workspace-state";
import {
  bumpSessionSurfaceRevision,
  findWorkspaceProfileByDir,
  findWorkspaceProfileById,
  isWorkSurfacePath,
  normalizeFolderPath,
  recordWorkWorkspaceDir,
  stripWorktreePath,
} from "./workspace-folders";

type SessionIndexListener = (sessionIDs: readonly string[]) => void;
const sessionIndexListeners = new Set<SessionIndexListener>();

export function registerSessionIndexListener(fn: SessionIndexListener): () => void {
  sessionIndexListeners.add(fn);
  return () => {
    sessionIndexListeners.delete(fn);
  };
}

function notifySessionIndexListeners(sessionIDs: readonly string[]): void {
  if (sessionIDs.length === 0 || sessionIndexListeners.size === 0) return;
  for (const listener of sessionIndexListeners) {
    listener(sessionIDs);
  }
}

export function notifySessionDirectoryConfirmed(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid || sid === "__root__") return;
  notifySessionIndexListeners([sid]);
}

export interface IndexSessionOptions {
  /** True when originating from a live SSE session.updated/session.created event. */
  fromEvent?: boolean;
  /** Snapshot sequence captured before starting a REST listSessions request. */
  snapshotSeq?: number;
}

let sessionArchiveEventSeq = 0;
const MAX_TRACKED_ARCHIVE_EVENT_SEQS = 1024;
const lastArchiveEventSeqBySession = new Map<string, number>();
let localArchiveTokenSeq = 0;
const pendingLocalArchiveTokens = new Map<string, number>();

function recordArchiveEventSeq(sessionID: string): number {
  const seq = ++sessionArchiveEventSeq;
  lastArchiveEventSeqBySession.delete(sessionID);
  lastArchiveEventSeqBySession.set(sessionID, seq);
  while (lastArchiveEventSeqBySession.size > MAX_TRACKED_ARCHIVE_EVENT_SEQS) {
    const oldest = lastArchiveEventSeqBySession.keys().next().value;
    if (oldest === undefined) break;
    lastArchiveEventSeqBySession.delete(oldest);
  }
  return seq;
}

export function captureSessionIndexSnapshotSeq(): number {
  return sessionArchiveEventSeq;
}

export function isLocalArchivePending(sessionID?: string | null): boolean {
  const sid = (sessionID || "").trim();
  return Boolean(sid && pendingLocalArchiveTokens.has(sid));
}

function setIndexedArchiveFlag(sessionID: string, archived: boolean): void {
  const prev = workspace.sessionIndex[sessionID];
  if (prev) {
    if (prev.archived === archived) return;
    setSessionIndexQuiet(sessionID, { ...prev, archived });
  } else {
    setSessionIndexQuiet(sessionID, { archived, updated: 0 });
  }
}

export function beginLocalArchive(sessionID: string): number {
  const sid = (sessionID || "").trim();
  const token = ++localArchiveTokenSeq;
  if (!sid) return token;
  pendingLocalArchiveTokens.set(sid, token);
  recordArchiveEventSeq(sid);
  setIndexedArchiveFlag(sid, true);
  return token;
}

export function finishLocalArchive(sessionID: string, token: number, synced = true): void {
  const sid = (sessionID || "").trim();
  if (!sid || pendingLocalArchiveTokens.get(sid) !== token) return;
  pendingLocalArchiveTokens.delete(sid);
  if (synced) recordArchiveEventSeq(sid);
}

export function recordLocalSessionUnarchive(sessionID: string): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  pendingLocalArchiveTokens.delete(sid);
  recordArchiveEventSeq(sid);
  setIndexedArchiveFlag(sid, false);
}

export function forgetSessionIndexState(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  pendingLocalArchiveTokens.delete(sid);
  lastArchiveEventSeqBySession.delete(sid);
}

function isIncomingArchiveStale(
  info: SessionInfo,
  previous: SessionIndexEntry | undefined,
  options?: IndexSessionOptions
): boolean {
  const incomingArchived = Boolean(info.time?.archived && info.time.archived > 0);
  if (!incomingArchived && pendingLocalArchiveTokens.has(info.id)) {
    return true;
  }
  if (!previous || previous.archived === undefined) {
    return false;
  }
  const incomingUpdated = info.time?.updated || info.time?.created || 0;
  if (previous.updated > 0 && incomingUpdated > 0 && incomingUpdated < previous.updated) {
    return true;
  }
  if (options?.snapshotSeq !== undefined) {
    const lastEventSeq = lastArchiveEventSeqBySession.get(info.id) ?? 0;
    if (lastEventSeq > options.snapshotSeq && (incomingUpdated === 0 || incomingUpdated <= previous.updated)) {
      return true;
    }
  }
  return false;
}

export function isSessionArchiveUpdateFresh(
  info: SessionInfo | undefined | null,
  options?: IndexSessionOptions
): boolean {
  if (!info?.id) return false;
  return !isIncomingArchiveStale(info, workspace.sessionIndex[info.id], options);
}

function clearReconciledLocalArchivedIDs(ids: ReadonlySet<string>): void {
  if (ids.size === 0 || workspace.archivedSessionIDs.length === 0) return;
  const next = workspace.archivedSessionIDs.filter((id) => !ids.has(id));
  if (next.length === workspace.archivedSessionIDs.length) return;
  setWorkspace("archivedSessionIDs", next);
  writeStorageJSON(ARCHIVED_SESSIONS_KEY, next);
}

function entryFrom(
  info: SessionInfo,
  previous?: SessionIndexEntry,
  isStaleArchiveSnapshot = false
): SessionIndexEntry | null {
  const directory = (info.directory || "").trim() || previous?.directory;
  const projectID = (info.projectID || "").trim() || previous?.projectID;
  const parentID = info.parentID ?? previous?.parentID;
  const imported = previous?.imported || isImportedSessionTitle(info.title) ? true : undefined;
  const incomingUpdated = info.time?.updated || info.time?.created || 0;
  const archived = isStaleArchiveSnapshot
    ? previous?.archived
    : info.time?.archived && info.time.archived > 0
      ? true
      : info.time
        ? false
        : previous?.archived;
  const surface = info.surface ?? previous?.surface;
  const managed = info.managed ?? previous?.managed;
  const runtime = info.runtime ?? previous?.runtime;
  const updated = Math.max(incomingUpdated, previous?.updated || 0);
  if (!directory && !projectID && !parentID && !imported && archived === undefined && !surface && managed === undefined && !runtime) return null;
  return { directory: directory || undefined, projectID: projectID || undefined, parentID, imported, archived, surface, managed, runtime, updated };
}

function indexSessionInternal(
  info: SessionInfo | undefined | null,
  options?: IndexSessionOptions
): { surfaceChanged: boolean; reconciledUnarchived: boolean } {
  if (!info?.id) return { surfaceChanged: false, reconciledUnarchived: false };
  const prev = workspace.sessionIndex[info.id];
  const staleArchive = isIncomingArchiveStale(info, prev, options);
  const incomingArchived = Boolean(info.time?.archived && info.time.archived > 0);
  const reconciledUnarchived = Boolean(!staleArchive && info.time && !incomingArchived);
  if (options?.fromEvent && !staleArchive && info.time) {
    recordArchiveEventSeq(info.id);
  }
  const entry = entryFrom(info, prev, staleArchive);
  if (!entry) return { surfaceChanged: false, reconciledUnarchived };
  if (
    prev &&
    prev.directory === entry.directory &&
    prev.projectID === entry.projectID &&
    prev.parentID === entry.parentID &&
    prev.imported === entry.imported &&
    prev.archived === entry.archived &&
    prev.surface === entry.surface &&
    prev.managed === entry.managed &&
    prev.runtime === entry.runtime &&
    prev.updated === entry.updated
  ) {
    return { surfaceChanged: false, reconciledUnarchived };
  }
  const prevDir = stripWorktreePath(prev?.directory);
  const nextDir = stripWorktreePath(entry.directory);
  const prevClassified = Boolean(prevDir && (prev?.surface === "work" || prev?.surface === "code"));
  const nextClassified = Boolean(nextDir && (entry.surface === "work" || entry.surface === "code"));
  const surfaceChanged =
    (prevClassified || nextClassified) &&
    (prev?.surface !== entry.surface || prevDir !== nextDir);
  if (surfaceChanged) {
    setWorkspace("sessionIndex", info.id, entry);
  } else {
    setSessionIndexQuiet(info.id, entry);
  }
  if (entry.surface === "work" && entry.directory) {
    const owner = findWorkspaceProfileByDir(entry.directory);
    if (owner?.surface !== "code") {
      recordWorkWorkspaceDir(entry.directory);
    }
  }
  return { surfaceChanged, reconciledUnarchived };
}

/** Records metadata from a session list or stream event; never drops known fields. */
export function indexSession(
  info: SessionInfo | undefined | null,
  options?: IndexSessionOptions
): void {
  if (!info?.id) return;
  const res = indexSessionInternal(info, options);
  if (res.reconciledUnarchived && workspace.archivedSessionIDs.includes(info.id)) {
    clearReconciledLocalArchivedIDs(new Set([info.id]));
  }
  if (res.surfaceChanged) {
    bumpSessionSurfaceRevision();
  }
  notifySessionIndexListeners([info.id]);
}

export function indexSessions(
  list: SessionInfo[] | undefined | null,
  options?: IndexSessionOptions
): void {
  if (!Array.isArray(list) || list.length === 0) return;
  const ids: string[] = [];
  const localArchived =
    workspace.archivedSessionIDs.length > 0 ? new Set(workspace.archivedSessionIDs) : null;
  let clearedLocalArchived: Set<string> | null = null;
  batch(() => {
    let anySurfaceChanged = false;
    for (const info of list) {
      if (info?.id) ids.push(info.id);
      const res = indexSessionInternal(info, options);
      if (res.reconciledUnarchived && info?.id && localArchived?.has(info.id)) {
        (clearedLocalArchived ??= new Set()).add(info.id);
      }
      if (res.surfaceChanged) {
        anySurfaceChanged = true;
      }
    }
    if (clearedLocalArchived) {
      clearReconciledLocalArchivedIDs(clearedLocalArchived);
    }
    if (anySurfaceChanged) {
      bumpSessionSurfaceRevision();
    }
  });
  notifySessionIndexListeners(ids);
}

/** Strips stale archived timestamps from a list item when the index already holds a fresher unarchive. */
export function reconcileSessionArchiveSnapshot(info: SessionInfo): SessionInfo {
  if (!info.time?.archived || info.time.archived <= 0) return info;
  if (workspace.sessionIndex[info.id]?.archived !== false) return info;
  const { archived: _dropped, ...restTime } = info.time;
  return { ...info, time: restTime };
}

export function indexedSession(sessionID: string | null | undefined): SessionIndexEntry | undefined {
  return sessionID ? workspace.sessionIndex[sessionID] : undefined;
}

export function resolveSessionSurface(
  info: { id?: string; surface?: SessionInfo["surface"]; directory?: string } | null | undefined
): "code" | "work" {
  if (info?.surface === "work" || info?.surface === "code") return info.surface;
  const indexed = info?.id ? indexedSession(info.id) : undefined;
  if (indexed?.surface === "work" || indexed?.surface === "code") return indexed.surface;
  const dir =
    info?.directory ||
    indexed?.directory ||
    (info?.id ? workspace.worktreeBySession[info.id]?.directory : "");
  return isWorkSurfacePath(dir) ? "work" : "code";
}

interface ProjectOwnershipContext {
  root: string;
  rootIsWork: boolean;
  expectedSurface: "code" | "work";
  expectedID: string | undefined;
  roots: string[];
}

function buildProjectOwnershipContext(
  directory: string,
  projectID?: string | null
): ProjectOwnershipContext | null {
  const root = normalizeFolderPath(directory);
  if (!root) return null;
  const rootIsWork = isWorkSurfacePath(root);
  const profile = findWorkspaceProfileByDir(root);
  const expectedID = projectID || profile?.id;
  const roots = profile?.folders.map((f) => normalizeFolderPath(f.path)) || [root];
  return {
    root,
    rootIsWork,
    expectedSurface: rootIsWork ? "work" : "code",
    expectedID,
    roots,
  };
}

function sessionBelongsToProjectWithContext(
  info: SessionInfo,
  ctx: ProjectOwnershipContext,
  allowRemovedProjectDirectoryFallback: boolean
): boolean {
  const indexed = indexedSession(info.id);
  const explicitSurface = info.surface ?? indexed?.surface;
  const sessionDir = normalizeFolderPath(
    info.directory || indexed?.directory || workspace.worktreeBySession[info.id]?.directory
  );
  const strippedSessionDir = sessionDir ? stripWorktreePath(sessionDir) : "";
  const sessionDirIsWork = sessionDir
    ? strippedSessionDir === ctx.root
      ? ctx.rootIsWork
      : isWorkSurfacePath(strippedSessionDir)
    : false;
  const sessionSurface: "code" | "work" =
    explicitSurface === "work" || explicitSurface === "code"
      ? explicitSurface
      : sessionDirIsWork
        ? "work"
        : "code";
  if (sessionSurface !== ctx.expectedSurface) {
    return false;
  }
  if (sessionDir && sessionDirIsWork !== ctx.rootIsWork) {
    return false;
  }
  const ownerID = info.projectID || indexed?.projectID;
  // Before boot resolves the project there is no expected ID to compare
  // against; ownership then falls back to the directory checks below.
  if (ownerID && ctx.expectedID) {
    if (ownerID === ctx.expectedID) return true;
    const ownerIsLive = Boolean(findWorkspaceProfileById(ownerID));
    // A backend-scoped session list can contain an old owner ID only after
    // ListProject has confirmed that ID is no longer live. Global/background
    // events do not carry that guarantee and must stay strictly attributed.
    if (!allowRemovedProjectDirectoryFallback || ownerIsLive) return false;
  }
  if (sessionDir) return ctx.roots.includes(strippedSessionDir);
  const parentID = info.parentID || indexed?.parentID;
  if (parentID && parentID !== info.id) {
    const parent = workspace.sessions.find((s) => s.id === parentID) || indexedSession(parentID);
    if (parent?.projectID && ctx.expectedID) return parent.projectID === ctx.expectedID;
    if (parent?.directory) return ctx.roots.includes(stripWorktreePath(parent.directory));
  }
  // A directory-less legacy item is still accepted from its scoped list.
  return !ownerID;
}

/** Stable attribution wins; legacy sessions fall back to exact roots or Hoxi worktrees. */
export function sessionBelongsToProject(
  info: SessionInfo,
  directory: string,
  projectID?: string | null,
  allowRemovedProjectDirectoryFallback = false
): boolean {
  const ctx = buildProjectOwnershipContext(directory, projectID);
  if (!ctx) return false;
  return sessionBelongsToProjectWithContext(info, ctx, allowRemovedProjectDirectoryFallback);
}

export function filterProjectSessions(list: SessionInfo[], directory: string, projectID?: string | null): SessionInfo[] {
  const ctx = buildProjectOwnershipContext(directory, projectID);
  if (!ctx) return [];
  const seen = new Set<string>();
  return list.filter((info) => {
    if (!info?.id || seen.has(info.id) ||
      !sessionBelongsToProjectWithContext(info, ctx, true)) return false;
    seen.add(info.id);
    return true;
  });
}

const cachedProjectSessionsByDir = new Map<string, SessionInfo[]>();

export function getCachedProjectSessions(directory: string): SessionInfo[] | undefined {
  const key = normalizeFolderPath(directory);
  return key ? cachedProjectSessionsByDir.get(key) : undefined;
}

export function setCachedProjectSessions(directory: string, list: SessionInfo[]): void {
  const key = normalizeFolderPath(directory);
  if (!key) return;
  cachedProjectSessionsByDir.set(key, list);
}

export function deleteCachedProjectSessions(directory: string): void {
  const key = normalizeFolderPath(directory);
  if (!key) return;
  cachedProjectSessionsByDir.delete(key);
}

/** Looks up a session across the active project and any cached background project lists. */
export function findCachedSessionByID(sessionID: string | null | undefined): SessionInfo | undefined {
  const clean = sessionID?.trim();
  if (!clean) return undefined;
  const active = workspace.sessions.find((s) => s.id === clean);
  if (active) return active;
  const indexed = workspace.sessionIndex[clean];
  const preferredDir = normalizeFolderPath(stripWorktreePath(indexed?.directory));
  if (preferredDir) {
    const preferredHit = cachedProjectSessionsByDir.get(preferredDir)?.find((s) => s.id === clean);
    if (preferredHit) return preferredHit;
  }
  for (const list of cachedProjectSessionsByDir.values()) {
    const hit = list.find((s) => s.id === clean);
    if (hit) return hit;
  }
  return undefined;
}
