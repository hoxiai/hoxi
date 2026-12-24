// web/src/store/orchestration-scope-check.ts
// Client-side precheck, backend normalize-scope integration, and structured
// ScopeError parsing for convoy tasks targeting directories outside the active
// workspace. Keeps desktop-only "add to workspace" recovery strictly gated on
// backend safety classification.
import {
  normalizeConvoyScope,
  type ConvoyScopeErrorCode,
  type ConvoyScopeErrorPayload,
  type ConvoyScopeIssue,
  type ConvoyScopeNormalizeResponse,
} from "../services/orchestration-api";

export type {
  ConvoyScopeErrorCode,
  ConvoyScopeErrorPayload,
  ConvoyScopeIssue,
};
import {
  normalizeFolderPath,
  stripRootPrefix,
  stripWorktreePath,
  workspaceFoldersForDir,
} from "./workspace-folders";

const KNOWN_SCOPE_ERROR_CODES = new Set<ConvoyScopeErrorCode>([
  "outside_workspace",
  "unattended_cross_root",
  "restricted_session",
  "path_not_found",
  "forbidden_path",
  "invalid_path",
]);

const HTTP_ERROR_BODY_RE = /^(?:Error:\s*)?HTTP \d{3}:\s*([\s\S]*)$/;

export interface ScopeCheckTaskLike {
  id?: string;
  directory?: string;
  targetPaths?: readonly string[];
}

export interface LocalWorkspaceScopeInspection {
  needsServerPreflight: boolean;
  externalTaskIndices: Set<number>;
  externalPaths: string[];
}

export interface ConvoyScopeIssueSummary {
  primaryCode: ConvoyScopeErrorCode;
  issues: ConvoyScopeIssue[];
  addableRoots: string[];
  blockingIssues: ConvoyScopeIssue[];
  affectedPaths: string[];
  firstTaskID: string;
  canAddAndStart: boolean;
  canAddOnly: boolean;
}

function isKnownScopeErrorCode(value: unknown): value is ConvoyScopeErrorCode {
  return typeof value === "string" && KNOWN_SCOPE_ERROR_CODES.has(value as ConvoyScopeErrorCode);
}

export function isAbsoluteTaskScopePath(raw?: string | null): boolean {
  const trimmed = (raw || "").trim();
  if (!trimmed) return false;
  return (
    trimmed.startsWith("/") ||
    trimmed.startsWith("\\\\") ||
    trimmed.startsWith("//") ||
    /^[A-Za-z]:(?:$|[\\/])/.test(trimmed)
  );
}

function hasRelativeParentEscape(raw?: string | null): boolean {
  const trimmed = (raw || "").trim();
  if (!trimmed || isAbsoluteTaskScopePath(trimmed)) return false;
  const parts = trimmed.replace(/\\/g, "/").split("/");
  let depth = 0;
  for (const part of parts) {
    if (!part || part === ".") continue;
    if (part === "..") {
      depth--;
      if (depth < 0) return true;
    } else {
      depth++;
    }
  }
  return false;
}

function collectAllowedWorkspaceRoots(
  planDir: string,
  allowAdditionalFolders = true
): string[] {
  const out: string[] = [];
  const seen = new Set<string>();
  const add = (raw?: string | null) => {
    const norm = normalizeFolderPath(raw);
    if (!norm) return;
    const key = /^[A-Za-z]:|^\/\//.test(norm) ? norm.toLowerCase() : norm;
    if (seen.has(key)) return;
    seen.add(key);
    out.push(norm);
  };
  add(planDir);
  add(stripWorktreePath(planDir));
  if (allowAdditionalFolders && planDir) {
    for (const folder of workspaceFoldersForDir(planDir)) {
      add(folder.path);
      add(stripWorktreePath(folder.path));
    }
  }
  return out;
}

function isPathInsideAnyRoot(target: string, roots: readonly string[]): boolean {
  for (const root of roots) {
    if (stripRootPrefix(target, root) !== null) return true;
  }
  return false;
}

/**
 * Synchronous precheck against the active workspace's configured folders.
 * Normal relative-path plans return `needsServerPreflight: false` so zero
 * extra HTTP requests are emitted in the common path.
 */
export function inspectTasksLocalWorkspaceScope(
  tasks: readonly ScopeCheckTaskLike[],
  planDir: string,
  options?: { allowAdditionalFolders?: boolean }
): LocalWorkspaceScopeInspection {
  const externalTaskIndices = new Set<number>();
  const externalPaths: string[] = [];
  const seenPaths = new Set<string>();
  const cleanPlan = normalizeFolderPath(planDir);
  if (!cleanPlan || tasks.length === 0) {
    return { needsServerPreflight: false, externalTaskIndices, externalPaths };
  }
  const roots = collectAllowedWorkspaceRoots(cleanPlan, options?.allowAdditionalFolders !== false);
  let needsServerPreflight = false;

  const pushExternal = (rawPath: string) => {
    const clean = normalizeFolderPath(rawPath) || rawPath.trim();
    if (!clean || seenPaths.has(clean)) return;
    seenPaths.add(clean);
    externalPaths.push(clean);
  };

  for (let i = 0; i < tasks.length; i++) {
    const task = tasks[i];
    const dir = (task.directory || "").trim();
    if (dir) {
      if (isAbsoluteTaskScopePath(dir)) {
        if (!isPathInsideAnyRoot(dir, roots)) {
          needsServerPreflight = true;
          externalTaskIndices.add(i);
          pushExternal(dir);
        }
      } else if (hasRelativeParentEscape(dir)) {
        needsServerPreflight = true;
      }
    }
    for (const rawTarget of task.targetPaths ?? []) {
      const target = (rawTarget || "").trim();
      if (!target) continue;
      if (isAbsoluteTaskScopePath(target)) {
        if (!isPathInsideAnyRoot(target, roots)) {
          needsServerPreflight = true;
          externalTaskIndices.add(i);
          pushExternal(target);
        }
      } else if (hasRelativeParentEscape(target)) {
        needsServerPreflight = true;
      }
    }
  }

  return { needsServerPreflight, externalTaskIndices, externalPaths };
}

export function hasTasksOutsideWorkspace(
  tasks: readonly ScopeCheckTaskLike[],
  planDir: string
): boolean {
  return inspectTasksLocalWorkspaceScope(tasks, planDir).needsServerPreflight;
}

function parseIssueRecord(raw: unknown): ConvoyScopeIssue | null {
  if (!raw || typeof raw !== "object") return null;
  const obj = raw as Record<string, unknown>;
  if (!isKnownScopeErrorCode(obj.code)) return null;
  const issue: ConvoyScopeIssue = { code: obj.code };
  if (typeof obj.taskID === "string" && obj.taskID.trim()) issue.taskID = obj.taskID.trim();
  if (typeof obj.path === "string" && obj.path.trim()) issue.path = obj.path.trim();
  if (typeof obj.suggestedRoot === "string" && obj.suggestedRoot.trim()) {
    issue.suggestedRoot = obj.suggestedRoot.trim();
  }
  if (typeof obj.message === "string" && obj.message.trim()) issue.message = obj.message.trim();
  return issue;
}

/**
 * Extracts structured convoy scope errors emitted by `POST /api/hoxi/orchestration/plans`
 * (or passes through an already-parsed payload). Returns null for unrelated errors.
 */
export function parseConvoyScopeError(err: unknown): ConvoyScopeErrorPayload | null {
  let obj: Record<string, unknown> | null = null;
  if (err && typeof err === "object" && "code" in err && isKnownScopeErrorCode((err as Record<string, unknown>).code)) {
    obj = err as Record<string, unknown>;
  } else {
    const raw =
      err instanceof Error
        ? err.message
        : typeof err === "string"
          ? err
          : err && typeof err === "object" && typeof (err as { message?: unknown }).message === "string"
            ? ((err as { message: string }).message)
            : "";
    const trimmed = raw.trim();
    if (!trimmed) return null;
    const match = HTTP_ERROR_BODY_RE.exec(trimmed);
    const body = match ? match[1].trim() : trimmed;
    if (!body.startsWith("{")) return null;
    try {
      const parsed: unknown = JSON.parse(body);
      if (parsed && typeof parsed === "object") {
        obj = parsed as Record<string, unknown>;
      }
    } catch {
      return null;
    }
  }
  if (!obj || !isKnownScopeErrorCode(obj.code)) return null;

  const issues: ConvoyScopeIssue[] = [];
  if (Array.isArray(obj.issues)) {
    for (const item of obj.issues) {
      const parsed = parseIssueRecord(item);
      if (parsed) issues.push(parsed);
    }
  }
  if (issues.length === 0) {
    const single = parseIssueRecord(obj);
    if (single) issues.push(single);
  }
  if (issues.length === 0) return null;

  return {
    error: typeof obj.error === "string" ? obj.error : issues[0].message || "",
    code: obj.code,
    ...(typeof obj.taskID === "string" && obj.taskID.trim() ? { taskID: obj.taskID.trim() } : {}),
    ...(typeof obj.path === "string" && obj.path.trim() ? { path: obj.path.trim() } : {}),
    ...(typeof obj.suggestedRoot === "string" && obj.suggestedRoot.trim()
      ? { suggestedRoot: obj.suggestedRoot.trim() }
      : {}),
    issues,
  };
}

export function scopeIssuesFromNormalizeResponse(
  tasks: readonly ScopeCheckTaskLike[],
  response: ConvoyScopeNormalizeResponse | null | undefined
): ConvoyScopeIssue[] {
  if (!response || !Array.isArray(response.tasks)) return [];
  const out: ConvoyScopeIssue[] = [];
  for (let i = 0; i < response.tasks.length; i++) {
    const entry = response.tasks[i];
    if (!entry || entry.valid || !isKnownScopeErrorCode(entry.errorCode)) continue;
    const source = tasks[i];
    const taskID = (source?.id || "").trim();
    const path = (entry.errorPath || entry.directory || source?.directory || "").trim();
    const suggestedRoot = (entry.suggestedRoot || "").trim();
    out.push({
      code: entry.errorCode,
      ...(taskID ? { taskID } : {}),
      ...(path ? { path } : {}),
      ...(suggestedRoot ? { suggestedRoot } : {}),
    });
  }
  return out;
}

export async function preflightConvoyTaskScopes(params: {
  directory: string;
  parentSessionID?: string | null;
  tasks: readonly ScopeCheckTaskLike[];
}): Promise<ConvoyScopeIssue[]> {
  const dir = (params.directory || "").trim();
  if (!dir || params.tasks.length === 0) return [];
  const parentSid = (params.parentSessionID || "").trim();
  const res = await normalizeConvoyScope({
    directory: dir,
    ...(parentSid ? { parentSessionID: parentSid } : {}),
    tasks: params.tasks.map((task) => ({
      ...(task.id?.trim() ? { id: task.id.trim() } : {}),
      ...(task.directory?.trim() ? { directory: task.directory.trim() } : {}),
      ...(task.targetPaths?.length ? { targetPaths: [...task.targetPaths] } : {}),
    })),
  });
  return scopeIssuesFromNormalizeResponse(params.tasks, res);
}

function issuePriority(code: ConvoyScopeErrorCode): number {
  switch (code) {
    case "forbidden_path":
      return 60;
    case "unattended_cross_root":
      return 50;
    case "restricted_session":
      return 40;
    case "path_not_found":
      return 30;
    case "invalid_path":
      return 20;
    case "outside_workspace":
      return 10;
  }
}

export function summarizeConvoyScopeIssues(
  issues: readonly ConvoyScopeIssue[]
): ConvoyScopeIssueSummary | null {
  if (!issues || issues.length === 0) return null;
  let primaryCode: ConvoyScopeErrorCode = issues[0].code;
  let firstTaskID = issues[0].taskID || "";
  const addableRoots: string[] = [];
  const seenRoots = new Set<string>();
  const affectedPaths: string[] = [];
  const seenPaths = new Set<string>();
  const blockingIssues: ConvoyScopeIssue[] = [];

  for (const issue of issues) {
    if (issuePriority(issue.code) > issuePriority(primaryCode)) {
      primaryCode = issue.code;
      if (issue.taskID) firstTaskID = issue.taskID;
    }
    if (!firstTaskID && issue.taskID) firstTaskID = issue.taskID;

    if (issue.code === "outside_workspace") {
      const root = (issue.suggestedRoot || "").trim();
      if (root) {
        const key = normalizeFolderPath(root) || root;
        if (!seenRoots.has(key)) {
          seenRoots.add(key);
          addableRoots.push(root);
        }
      } else {
        blockingIssues.push(issue);
      }
    } else {
      blockingIssues.push(issue);
    }

    const displayPath = (issue.suggestedRoot || issue.path || "").trim();
    if (displayPath) {
      const key = normalizeFolderPath(displayPath) || displayPath;
      if (!seenPaths.has(key)) {
        seenPaths.add(key);
        affectedPaths.push(displayPath);
      }
    }
  }

  return {
    primaryCode,
    issues: [...issues],
    addableRoots,
    blockingIssues,
    affectedPaths,
    firstTaskID,
    canAddAndStart: addableRoots.length > 0 && blockingIssues.length === 0,
    canAddOnly: addableRoots.length > 0 && blockingIssues.length > 0,
  };
}
