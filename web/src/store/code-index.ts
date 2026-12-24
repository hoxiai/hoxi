// web/src/store/code-index.ts
import {
  fetchCodeIndexStatus as apiFetchCodeIndexStatus,
  refreshCodeIndex as apiRefreshCodeIndex,
  searchCodeIndex as apiSearchCodeIndex,
  type CodeIndexResult,
  type CodeIndexSearchResponse,
  type CodeIndexStatus,
} from "../services/code-index-api";
import {
  searchSessionRecall as apiSearchSessionRecall,
  type RecallResult,
  type RecallSearchResponse,
} from "../services/recall-api";
import { surfaceMode } from "./layout";
import { sessionDirectory } from "./session-query";
import {
  isWorkSurfacePath,
  normalizeFolderPath,
  stripWorktreePath,
  visibleSavedWorkspaces,
  workspacePrimaryFolder,
} from "./workspace-folders";
import { workspace } from "./workspace-state";

export type {
  CodeIndexResult,
  CodeIndexSearchResponse,
  CodeIndexStatus,
  RecallResult,
  RecallSearchResponse,
};

export function fetchCodeIndexStatus(directory: string): Promise<CodeIndexStatus> {
  return apiFetchCodeIndexStatus(directory);
}

export function refreshCodeIndex(directory: string): Promise<CodeIndexStatus> {
  return apiRefreshCodeIndex(directory);
}

export function searchCodeIndex(
  directory: string,
  query: string,
  limit = 12
): Promise<CodeIndexSearchResponse> {
  return apiSearchCodeIndex(directory, query, limit);
}

export function searchSessionRecall(
  directories: string | string[],
  query: string,
  limit = 8,
  signal?: AbortSignal
): Promise<RecallSearchResponse> {
  return apiSearchSessionRecall(directories, query, limit, signal);
}

/**
 * Collects unique visible workspace root directories for the active surface
 * for cross-workspace full-text conversation recall (active workspace first, capped at 16).
 */
export function collectRecallSearchDirectories(): string[] {
  const mode = surfaceMode();
  const matchesSurface = (dir: string) =>
    mode === "work" ? isWorkSurfacePath(dir) : !isWorkSurfacePath(dir);
  const seen = new Set<string>();
  const dirs: string[] = [];
  const push = (raw?: string | null) => {
    const clean = (raw || "").trim();
    if (!clean) return;
    const base = stripWorktreePath(clean) || clean;
    if (!matchesSurface(base)) return;
    const norm = normalizeFolderPath(base);
    if (!norm || seen.has(norm)) return;
    seen.add(norm);
    dirs.push(base);
  };

  const activeDir =
    (workspace.activeSessionID ? sessionDirectory(workspace.activeSessionID) : undefined) ||
    workspace.rootDir;
  push(activeDir);
  push(workspace.rootDir);
  for (const profile of visibleSavedWorkspaces(mode)) {
    const primary = workspacePrimaryFolder(profile);
    push(primary);
    if (dirs.length >= 16) break;
  }
  return dirs;
}
