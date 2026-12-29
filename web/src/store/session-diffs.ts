// web/src/store/session-diffs.ts
// Session / worktree diff and git-status refresh: debounced scheduling, request
// revisions (stale-read guard) and change-detecting store writes.
import { unwrap } from "solid-js/store";
import { hoxiAPI, isRunnerSessionID, type WorktreeMeta, type WorktreeRepoStatus } from "../services/api";
import type { SnapshotFileDiff } from "../services/sse-types";
import { hasOlderSessionHistory } from "./session-history";
import { notifySessionDirectoryConfirmed } from "./session-index";
import { activeDirectory, isSessionDeleted, sessionDirectory } from "./session-query";
import { normalizeFolderPath, secondaryWorkspaceDirs, stripRootPrefix } from "./workspace-folders";
import { type MessageTurn, setWorkspace, workspace } from "./workspace-state";

const SESSION_DIFF_COALESCE_MS = 1000;
const diffRevisions = new Map<string, number>();
const diffFetchedScopeBySession = new Map<string, { directory: string; at: number }>();
const staleSessionDiffs = new Set<string>();

export function markSessionDiffStale(sessionID: string): void {
  if (!sessionID || isSessionDeleted(sessionID)) return;
  diffRevisions.set(sessionID, (diffRevisions.get(sessionID) ?? 0) + 1);
  staleSessionDiffs.add(sessionID);
}

export function needsSessionDiffRefresh(sessionID: string): boolean {
  if (!sessionID || isSessionDeleted(sessionID)) return false;
  if (workspace.diffsBySession[sessionID] === undefined) return true;
  if (staleSessionDiffs.has(sessionID)) return true;
  const fetched = diffFetchedScopeBySession.get(sessionID);
  return !fetched || fetched.directory !== normalizeFolderPath(sessionDirectory(sessionID));
}

export function refreshSessionDiffIfStale(sessionID: string): Promise<void> {
  return needsSessionDiffRefresh(sessionID) ? refreshSessionDiff(sessionID) : Promise.resolve();
}

function areDiffListsEqual(prev: SnapshotFileDiff[] | undefined, next: SnapshotFileDiff[]): boolean {
  if (!prev || prev.length !== next.length) return false;
  for (let i = 0; i < prev.length; i++) {
    const a = prev[i], b = next[i];
    if (a.file !== b.file || a.status !== b.status || a.additions !== b.additions ||
      a.deletions !== b.deletions || a.stamp !== b.stamp || a.patch !== b.patch ||
      a.before !== b.before || a.after !== b.after || a.large !== b.large ||
      a.generatedLike !== b.generatedLike || a.repo !== b.repo ||
      a.repoDir !== b.repoDir || a.branch !== b.branch) return false;
  }
  return true;
}

function setDiffListIfChanged(
  field: "diffsBySession" | "worktreeDiffsBySession", key: string, next: SnapshotFileDiff[]
): void {
  if (!areDiffListsEqual(workspace[field][key], next)) {
    setWorkspace(field, key, next);
  }
}

// Runner sessions are already scoped server-side from their full transcript;
// re-filtering by a partially loaded (paged) transcript would drop files that
// were only edited in older, not yet loaded turns.
function scopeLocalSessionDiffs(sessionID: string, diffs: SnapshotFileDiff[]): SnapshotFileDiff[] {
  if (isRunnerSessionID(sessionID) && hasOlderSessionHistory(sessionID)) return diffs;
  return filterLocalSessionDiffsByTurns(sessionID, diffs, unwrap(workspace.messagesBySession), workspace.rootDir);
}

export function applySessionDiffEvent(sessionID: string, diffs: SnapshotFileDiff[]): void {
  if (isSessionDeleted(sessionID)) return;
  diffRevisions.set(sessionID, (diffRevisions.get(sessionID) ?? 0) + 1);
  const next = workspace.worktreeBySession[sessionID]?.isolated
    ? diffs
    : scopeLocalSessionDiffs(sessionID, diffs);
  setDiffListIfChanged("diffsBySession", sessionID, next);
  diffFetchedScopeBySession.set(sessionID, {
    directory: normalizeFolderPath(sessionDirectory(sessionID)),
    at: Date.now(),
  });
  staleSessionDiffs.delete(sessionID);
}

const diffRefreshTimers = new Map<string, ReturnType<typeof setTimeout>>();

function isSessionMountedForDiff(sessionID: string): boolean {
  return workspace.activeSessionID === sessionID || workspace.sessions.some((s) => s.id === sessionID);
}

export function cancelScheduledSessionDiff(sessionID: string): void {
  const pending = diffRefreshTimers.get(sessionID);
  if (pending !== undefined) clearTimeout(pending);
  diffRefreshTimers.delete(sessionID);
}

/** Coalesces bursts (e.g. many settled subagents) into one parent diff refresh. */
export function scheduleRefreshSessionDiff(sessionID: string, delayMs = 150): void {
  const directory = normalizeFolderPath(sessionDirectory(sessionID));
  const wasMounted = isSessionMountedForDiff(sessionID);
  cancelScheduledSessionDiff(sessionID);
  diffRefreshTimers.set(sessionID, setTimeout(() => {
    diffRefreshTimers.delete(sessionID);
    if (isSessionDeleted(sessionID) || normalizeFolderPath(sessionDirectory(sessionID)) !== directory) return;
    if (wasMounted && !isSessionMountedForDiff(sessionID)) return;
    void refreshSessionDiff(sessionID);
  }, Math.max(0, delayMs)));
}

export async function refreshSessionDiff(
  sessionID: string,
  preloadedWorktreeDiffs?: SnapshotFileDiff[]
): Promise<void> {
  const directory = sessionDirectory(sessionID);
  const normDirectory = normalizeFolderPath(directory);
  const revision = (diffRevisions.get(sessionID) ?? 0) + 1;
  diffRevisions.set(sessionID, revision);
  const isCurrent = () => diffRevisions.get(sessionID) === revision &&
    normalizeFolderPath(sessionDirectory(sessionID)) === normDirectory && !isSessionDeleted(sessionID);
  try {
    let diffs = await hoxiAPI.getSessionDiff(sessionID, directory);
    if (!isCurrent()) return;
    const meta = workspace.worktreeBySession[sessionID];
    // Only an isolated worktree can safely attribute directory-wide changes to this session.
    if (!diffs.length && meta?.isolated && meta.dirty && normalizeFolderPath(meta.directory) === normDirectory) {
      diffs = preloadedWorktreeDiffs ?? (await hoxiAPI.getWorktreeDiff(sessionID, directory));
    } else if (!meta?.isolated) {
      diffs = scopeLocalSessionDiffs(sessionID, diffs);
    }
    if (isCurrent()) {
      setDiffListIfChanged("diffsBySession", sessionID, diffs);
      diffFetchedScopeBySession.set(sessionID, { directory: normDirectory, at: Date.now() });
      staleSessionDiffs.delete(sessionID);
    }
  } catch (err) {
    console.error("refresh session diff failed:", err);
  }
}

const worktreeRefreshTimers = new Map<string, ReturnType<typeof setTimeout>>();

const worktreeRevisions = new Map<string, number>();
const inFlightWorktreeStatusByKey = new Map<string, {
  directory: string;
  statusOnly: boolean;
  done: Promise<void>;
}>();

function worktreeStatusDirectory(key: string): string | undefined {
  return key === "__root__" ? workspace.rootDir || undefined : sessionDirectory(key);
}

export function isWorktreeStatusLoadedOrInFlight(
  sessionID: string | null | undefined,
  directory: string
): boolean {
  const key = sessionID || "__root__";
  const normDir = normalizeFolderPath(directory);
  if (!normDir) return false;
  if (inFlightWorktreeStatusByKey.get(key)?.directory === normDir) return true;
  return normalizeFolderPath(workspace.worktreeBySession[key]?.directory) === normDir;
}

export function invalidateSessionDiffReads(id: string): void {
  diffRevisions.set(id, (diffRevisions.get(id) ?? 0) + 1);
  worktreeRevisions.set(id, (worktreeRevisions.get(id) ?? 0) + 1);
  diffFetchedScopeBySession.delete(id);
  staleSessionDiffs.delete(id);
  inFlightWorktreeStatusByKey.delete(id);
  cancelScheduledWorktreeStatus(id);
  cancelScheduledSessionDiff(id);
}

export function forgetSessionDiffState(id: string): void {
  invalidateSessionDiffReads(id);
  diffRevisions.delete(id);
  worktreeRevisions.delete(id);
}

export function pruneScheduledSessionDiffTimers(
  retainedSessionIDs?: ReadonlySet<string>,
  keepRoot = false
): void {
  for (const [key, timer] of worktreeRefreshTimers) {
    const keep = key === "__root__" ? keepRoot : Boolean(retainedSessionIDs?.has(key));
    if (!keep) {
      clearTimeout(timer);
      worktreeRefreshTimers.delete(key);
    }
  }
  for (const [id, timer] of diffRefreshTimers) {
    if (!retainedSessionIDs?.has(id)) {
      clearTimeout(timer);
      diffRefreshTimers.delete(id);
    }
  }
}

export function cancelScheduledWorktreeStatus(sessionID?: string | null): void {
  const key = sessionID || "__root__";
  const timer = worktreeRefreshTimers.get(key);
  if (timer !== undefined) clearTimeout(timer);
  worktreeRefreshTimers.delete(key);
}

export function scheduleRefreshWorktreeStatus(
  sessionID?: string | null,
  delayMs = 900
): void {
  const key = sessionID || "__root__";
  const directory = worktreeStatusDirectory(key);
  const normalizedDirectory = normalizeFolderPath(directory);
  const wasMounted = key !== "__root__" && isSessionMountedForDiff(key);
  cancelScheduledWorktreeStatus(key);
  const timer = setTimeout(async () => {
    // Keep the latest automatic refresh queued while a status/diff read is active.
    while (worktreeRefreshTimers.get(key) === timer) {
      const inFlight = inFlightWorktreeStatusByKey.get(key);
      if (inFlight && inFlight.directory === normalizedDirectory) {
        await inFlight.done;
        continue;
      }
      worktreeRefreshTimers.delete(key);
      const stillLive =
        key === "__root__"
          ? Boolean(directory)
          : wasMounted
            ? isSessionMountedForDiff(key)
            : isSessionMountedForDiff(key) || workspace.worktreeBySession[key] !== undefined;
      if (!isSessionDeleted(key) && stillLive && normalizeFolderPath(worktreeStatusDirectory(key)) === normalizedDirectory) {
        void refreshWorktreeStatus(key);
      }
      return;
    }
  }, Math.max(0, delayMs));
  worktreeRefreshTimers.set(key, timer);
}

export function refreshWorktreeStatus(
  sessionID?: string | null,
  options?: { statusOnly?: boolean }
): Promise<void> {
  const key = sessionID || "__root__";
  const dirArg = worktreeStatusDirectory(key);
  const statusOnly = Boolean(options?.statusOnly);
  const flight = {
    directory: normalizeFolderPath(dirArg),
    statusOnly,
    done: readWorktreeStatus(key, dirArg, statusOnly).finally(() => {
      if (inFlightWorktreeStatusByKey.get(key) === flight) inFlightWorktreeStatusByKey.delete(key);
    }),
  };
  inFlightWorktreeStatusByKey.set(key, flight);
  return flight.done;
}

async function readWorktreeStatus(
  key: string,
  dirArg: string | undefined,
  statusOnly = false
): Promise<void> {
  const revision = (worktreeRevisions.get(key) ?? 0) + 1;
  worktreeRevisions.set(key, revision);
  const isCurrentScope = () => worktreeRevisions.get(key) === revision &&
    !isSessionDeleted(key) && dirArg === worktreeStatusDirectory(key);
  try {
    const extraDirs = workspace.worktreeBySession[key]?.isolated ? [] : secondaryWorkspaceDirs(dirArg);
    const st = extraDirs.length > 0
      ? await hoxiAPI.getWorktreeStatus(key, dirArg, extraDirs)
      : await hoxiAPI.getWorktreeStatus(key, dirArg);
    if (!isCurrentScope()) return;
    const prevMeta = workspace.worktreeBySession[key];
    const nextMeta: WorktreeMeta = {
      sessionID: key,
      isolated: st.isolated,
      directory: st.directory || dirArg || "",
      branch: st.branch || prevMeta?.branch,
      baseBranch: st.baseBranch || prevMeta?.baseBranch,
      baseCommit: st.baseCommit || prevMeta?.baseCommit,
      headCommit: st.headCommit || prevMeta?.headCommit,
      headSubject: st.headSubject || prevMeta?.headSubject,
      createdAt: prevMeta?.createdAt || new Date().toISOString(),
      dirty: st.dirty,
      changedFiles: st.changedFiles,
      uncommittedLines: st.uncommittedLines,
      additions: st.additions,
      deletions: st.deletions,
      aheadCount: st.aheadCount,
      behindCount: st.behindCount,
      hasUpstream: st.hasUpstream,
      compareURL: st.compareURL,
      health: st.health,
      repos: st.repos,
    };
    const statusSignatureUnchanged = Boolean(
      prevMeta &&
      prevMeta.isolated === nextMeta.isolated &&
      prevMeta.directory === nextMeta.directory &&
      prevMeta.branch === nextMeta.branch &&
      prevMeta.baseCommit === nextMeta.baseCommit &&
      prevMeta.headCommit === nextMeta.headCommit &&
      prevMeta.dirty === nextMeta.dirty &&
      prevMeta.changedFiles === nextMeta.changedFiles &&
      prevMeta.uncommittedLines === nextMeta.uncommittedLines &&
      prevMeta.additions === nextMeta.additions &&
      prevMeta.deletions === nextMeta.deletions &&
      areRepoStatusListsEqual(prevMeta.repos, nextMeta.repos)
    );
    setWorktreeMetaIfChanged(key, nextMeta);
    if (key === "__root__" || key === workspace.activeSessionID) {
      if (statusOnly) {
        if (!st.dirty) {
          setDiffListIfChanged("worktreeDiffsBySession", key, []);
          if (key === "__root__") {
            setDiffListIfChanged("diffsBySession", key, []);
          }
        } else if (!statusSignatureUnchanged) {
          setWorkspace("worktreeDiffsBySession", key, undefined!);
          if (key === "__root__") {
            setWorkspace("diffsBySession", key, undefined!);
          } else {
            staleSessionDiffs.add(key);
          }
        }
        return;
      }
      const cachedWorktreeDiffs = workspace.worktreeDiffsBySession[key];
      const canReuseWorktreeDiffs =
        statusSignatureUnchanged &&
        Array.isArray(cachedWorktreeDiffs) &&
        cachedWorktreeDiffs.length > 0;
      const diffs = st.dirty
        ? (canReuseWorktreeDiffs
            ? cachedWorktreeDiffs
            : extraDirs.length > 0
              ? await hoxiAPI.getWorktreeDiff(key, dirArg, extraDirs)
              : await hoxiAPI.getWorktreeDiff(key, dirArg))
        : [];
      if (!isCurrentScope()) return;
      setDiffListIfChanged("worktreeDiffsBySession", key, diffs);
      if (key === "__root__") {
        setDiffListIfChanged("diffsBySession", key, diffs);
      } else {
        const fetched = diffFetchedScopeBySession.get(key);
        const normDir = normalizeFolderPath(dirArg);
        const recentlyFetched = Boolean(
          fetched &&
          fetched.directory === normDir &&
          Date.now() - fetched.at < SESSION_DIFF_COALESCE_MS &&
          !staleSessionDiffs.has(key) &&
          workspace.diffsBySession[key] !== undefined
        );
        const needsIsolatedFallback = Boolean(
          nextMeta.isolated &&
          nextMeta.dirty &&
          diffs.length > 0 &&
          (workspace.diffsBySession[key]?.length ?? 0) === 0
        );
        if (prevMeta && !statusSignatureUnchanged) {
          await refreshSessionDiff(key, diffs);
        } else if (needsIsolatedFallback && recentlyFetched) {
          setDiffListIfChanged("diffsBySession", key, diffs);
        } else if (!recentlyFetched) {
          await refreshSessionDiff(key, diffs);
        }
      }
    }
  } catch (err) {
    console.error("refresh worktree status failed:", err);
  }
}

function areRepoStatusListsEqual(
  prev: WorktreeRepoStatus[] | undefined,
  next: WorktreeRepoStatus[] | undefined
): boolean {
  if (!prev && !next) return true;
  if (!prev || !next || prev.length !== next.length) return false;
  for (let i = 0; i < prev.length; i++) {
    const a = prev[i];
    const b = next[i];
    if (
      a.repo !== b.repo ||
      a.name !== b.name ||
      a.directory !== b.directory ||
      a.branch !== b.branch ||
      a.headCommit !== b.headCommit ||
      a.headSubject !== b.headSubject ||
      a.dirty !== b.dirty ||
      a.changedFiles !== b.changedFiles ||
      a.additions !== b.additions ||
      a.deletions !== b.deletions ||
      a.aheadCount !== b.aheadCount ||
      a.behindCount !== b.behindCount ||
      a.hasUpstream !== b.hasUpstream ||
      a.compareURL !== b.compareURL
    ) {
      return false;
    }
  }
  return true;
}

export function setWorktreeMetaIfChanged(key: string, next: WorktreeMeta): void {
  const prev = workspace.worktreeBySession[key];
  if (
    prev &&
    prev.sessionID === next.sessionID &&
    prev.isolated === next.isolated &&
    prev.directory === next.directory &&
    prev.branch === next.branch &&
    prev.baseBranch === next.baseBranch &&
    prev.baseCommit === next.baseCommit &&
    prev.headCommit === next.headCommit &&
    prev.headSubject === next.headSubject &&
    prev.dirty === next.dirty &&
    prev.changedFiles === next.changedFiles &&
    prev.uncommittedLines === next.uncommittedLines &&
    prev.additions === next.additions &&
    prev.deletions === next.deletions &&
    prev.aheadCount === next.aheadCount &&
    prev.behindCount === next.behindCount &&
    prev.hasUpstream === next.hasUpstream &&
    prev.compareURL === next.compareURL &&
    prev.health === next.health &&
    prev.setupScript === next.setupScript &&
    prev.setupStatus === next.setupStatus &&
    prev.setupError === next.setupError &&
    prev.allocatedPort === next.allocatedPort &&
    prev.runStatus === next.runStatus &&
    prev.previewURL === next.previewURL &&
    areRepoStatusListsEqual(prev.repos, next.repos)
  ) {
    return;
  }
  setWorkspace("worktreeBySession", key, next);
  if (key !== "__root__" && next.directory?.trim()) {
    notifySessionDirectoryConfirmed(key);
  }
}

const SESSION_EDITING_TOOLS = new Set([
  "edit",
  "write",
  "patch",
  "multiedit",
  "apply_patch",
  "str_replace_based_edit_tool",
  "create_file",
  "write_to_file",
  "replace_file_content",
  "multi_replace_file_content",
  "file_edit",
  "notebookedit",
]);

function normalizeSessionRelPath(raw: string, rootDir: string): string {
  let trimmed = (raw || "").trim().replace(/\\/g, "/");
  if (!trimmed) return "";
  const root = (rootDir || "").trim().replace(/\\/g, "/").replace(/\/+$/, "");
  if (root && (trimmed === root || trimmed.startsWith(`${root}/`))) {
    trimmed = trimmed.slice(root.length).replace(/^\/+/, "");
  } else {
    trimmed = trimmed.replace(/^\.\/+/, "");
  }
  return trimmed.replace(/^\.hoxi\/worktrees\/[^/]+\/+/, "");
}

export function collectSessionTouchedPaths(
  sessionID: string,
  turnsBySession: Record<string, MessageTurn[]>,
  rootDir: string
): string[] {
  const turns = turnsBySession[sessionID];
  if (!turns || turns.length === 0) return [];

  const touched = new Set<string>();
  const addPath = (raw?: unknown) => {
    if (typeof raw !== "string") return;
    const norm = normalizeSessionRelPath(raw, rootDir);
    if (norm) touched.add(norm);
  };

  const visited = new Set<string>();
  const scanSession = (sid: string) => {
    if (!sid || visited.has(sid)) return;
    visited.add(sid);
    for (const turn of turnsBySession[sid] ?? []) {
      for (const p of turn.parts) {
        if (p.type !== "tool") continue;
        const toolName = (p.tool || "").toLowerCase();
        if (toolName === "task" || toolName === "agent" || toolName.includes("subagent")) {
          const meta = p.state.status !== "pending" ? (p.state.metadata as Record<string, any> | undefined) : undefined;
          const inp = (p.state.input || {}) as Record<string, any>;
          const out = (p.state as { output?: string }).output;
          const outMatch = typeof out === "string" ? out.match(/session_id:\s*([a-zA-Z0-9_-]+)/) : null;
          const childID = meta?.sessionId || meta?.sessionID || inp.task_id || outMatch?.[1];
          if (typeof childID === "string") scanSession(childID);
          continue;
        }
        if (p.state.status !== "completed" || !SESSION_EDITING_TOOLS.has(toolName)) continue;
        const inp = (p.state.input || {}) as Record<string, any>;
        addPath(
          inp.filePath ||
            inp.file_path ||
            inp.Path ||
            inp.AbsolutePath ||
            inp.path ||
            inp.file ||
            inp.TargetFile ||
            inp.target_file ||
            inp.targetFile ||
            inp.filename ||
            inp.notebook_path
        );
        const cleanUnified = (raw: string) => {
          const trimmed = raw.split("\t")[0].trim();
          const unquoted = trimmed.length >= 2 && trimmed.startsWith('"') && trimmed.endsWith('"')
            ? trimmed.slice(1, -1).replace(/\\(["\\])/g, "$1")
            : trimmed;
          return unquoted.replace(/^[ab]\//, "");
        };
        for (const rawPatch of [inp.patchText, inp.patch, inp.diff]) {
          if (typeof rawPatch !== "string" || !rawPatch) continue;
          const patchLines = rawPatch.split(/\r?\n/);
          for (let i = 0; i < patchLines.length; i++) {
            const line = patchLines[i];
            const m = line.match(/^\*\*\*\s+(?:(?:Update|Add|Delete)\s+File|Move to):\s*(.+)$/);
            if (m) {
              addPath(m[1]);
              continue;
            }
            if (line.startsWith("--- ") && i + 1 < patchLines.length && patchLines[i + 1].startsWith("+++ ")) {
              const oldP = cleanUnified(line.slice(4));
              const newP = cleanUnified(patchLines[i + 1].slice(4));
              if (oldP && oldP !== "/dev/null") addPath(oldP);
              if (newP && newP !== "/dev/null") addPath(newP);
              i++;
            }
          }
        }
        const meta = (p.state.metadata || {}) as Record<string, any>;
        addPath(meta.filediff?.file || meta.filediff?.path);
        if (Array.isArray(meta.files)) {
          for (const item of meta.files) {
            if (typeof item === "string") addPath(item);
            else if (item && typeof item === "object") {
              addPath(item.relativePath || item.filePath || item.file || item.path);
              if (typeof item.movePath === "string" && item.movePath) {
                addPath(item.filePath);
                addPath(item.movePath);
              }
            }
          }
        }
      }
    }
  };

  scanSession(sessionID);
  return Array.from(touched);
}

export interface WorktreeFileRequestTarget {
  sessionID: string;
  file: string;
  directory?: string;
  extraDirs?: string[];
  revertSessionID: string;
  revertFile: string;
  revertDirectory?: string;
}

function stripDiffRepoPrefix(file: string, repo?: string): string {
  const clean = file.replace(/^\/+/, "");
  const prefix = (repo || "").replace(/^\/+|\/+$/g, "");
  if (prefix && clean.startsWith(`${prefix}/`)) {
    return clean.slice(prefix.length + 1);
  }
  return clean;
}

/**
 * Resolves the directory, file path, and optional extraDirs for single-file
 * worktree diff / revert requests without breaking the backend's strict
 * session-directory binding for nested Git repositories or secondary workspace
 * folders.
 */
export function resolveWorktreeFileRequestTarget(
  diff: Pick<SnapshotFileDiff, "file" | "repo" | "repoDir">,
  activeSessionID?: string | null
): WorktreeFileRequestTarget {
  const sessionID = activeSessionID || "__root__";
  const wtMeta = workspace.worktreeBySession[sessionID];
  const baseDir =
    wtMeta?.directory ||
    (sessionID === "__root__" ? workspace.rootDir : sessionDirectory(sessionID)) ||
    activeDirectory() ||
    workspace.rootDir ||
    undefined;
  const repoDir = diff.repoDir?.trim() || undefined;
  const extraDirs = wtMeta?.isolated ? [] : secondaryWorkspaceDirs(baseDir);

  if (!repoDir) {
    return {
      sessionID,
      file: diff.file,
      directory: baseDir,
      revertSessionID: sessionID,
      revertFile: diff.file,
      revertDirectory: baseDir,
    };
  }

  // Nested Git repository inside the session/workspace root: stay on the
  // session's bound directory and keep the prefixed relative path so backend
  // session-directory binding checks pass and resolveRepoForRelPath resolves it.
  if (baseDir && stripRootPrefix(repoDir, baseDir) !== null) {
    return {
      sessionID,
      file: diff.file,
      directory: baseDir,
      revertSessionID: sessionID,
      revertFile: diff.file,
      revertDirectory: baseDir,
    };
  }

  // Secondary workspace folder outside the primary root: keep the session's
  // bound directory and pass extraDirs for single-file diff so both local and
  // remote tunnel directory guards stay satisfied.
  if (extraDirs.length > 0 && extraDirs.some((dir) => stripRootPrefix(repoDir, dir) !== null)) {
    const stripped = stripDiffRepoPrefix(diff.file, diff.repo);
    return {
      sessionID,
      file: diff.file,
      directory: baseDir,
      extraDirs,
      revertSessionID: "__root__",
      revertFile: stripped,
      revertDirectory: repoDir,
    };
  }

  // When no secondary workspace folders are configured, a repoDir paired with
  // a matching repo prefix can still be a symlinked nested repo under baseDir.
  const prefix = (diff.repo || "").replace(/^\/+|\/+$/g, "");
  if (baseDir && extraDirs.length === 0 && prefix && diff.file.startsWith(`${prefix}/`)) {
    return {
      sessionID,
      file: diff.file,
      directory: baseDir,
      revertSessionID: sessionID,
      revertFile: diff.file,
      revertDirectory: baseDir,
    };
  }

  // Standalone external repo fallback (desktop __root__ scope).
  const stripped = stripDiffRepoPrefix(diff.file, diff.repo);
  return {
    sessionID: "__root__",
    file: stripped,
    directory: repoDir,
    revertSessionID: "__root__",
    revertFile: stripped,
    revertDirectory: repoDir,
  };
}

export function filterLocalSessionDiffsByTurns(
  sessionID: string,
  diffs: SnapshotFileDiff[],
  turnsBySession: Record<string, MessageTurn[]>,
  rootDir: string
): SnapshotFileDiff[] {
  if (!diffs.length) return diffs;
  const turns = turnsBySession[sessionID];
  if (!turns || turns.length === 0) return diffs;

  const touchedList = collectSessionTouchedPaths(sessionID, turnsBySession, rootDir);
  if (touchedList.length === 0) return [];
  const touched = new Set(touchedList);

  return diffs.filter((d) => {
    const norm = normalizeSessionRelPath(d.file, rootDir);
    if (!norm) return false;
    if (touched.has(norm)) return true;
    for (const f of touched) {
      if (norm.endsWith(`/${f}`) || f.endsWith(`/${norm}`)) return true;
    }
    return false;
  });
}
