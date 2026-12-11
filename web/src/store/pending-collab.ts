// web/src/store/pending-collab.ts
// Store-layer aggregation for pending collaborative tasks across projects.
// Combines core QA intake tasks with optional extension-registered collab
// sources through a narrow data-only interface so layout and inspector views
// only subscribe to aggregated store results.
import { createSignal } from "solid-js";
import {
  pendingIntakeCountForProject,
  pendingIntakeProjects,
  pendingIntakeTotalCount,
  type PendingIntakeProjectSummary,
} from "./intake";
import { stripWorktreePath } from "./workspace-folders";

export interface PendingCollabProjectInput {
  directory: string;
  projectName?: string;
  count: number;
  latestUpdatedAt?: number;
}

export interface PendingCollabSource {
  countForProject: (
    projectPath: string,
    extraFolders?: ReadonlyArray<{ path: string } | string>,
  ) => number;
  totalCount: () => number;
  projects: () => ReadonlyArray<PendingCollabProjectInput>;
}

interface RegisteredCollabSource {
  id: string;
  source: PendingCollabSource;
}

const [extraCollabSources, setExtraCollabSources] = createSignal<RegisteredCollabSource[]>([]);

/**
 * Registers an extension-owned pending collaborative task data source.
 * Returns an unregister callback for clean lifecycle and test teardown.
 */
export function registerPendingCollabSource(
  id: string,
  source: PendingCollabSource,
): () => void {
  const key = id.trim();
  if (!key) return () => {};
  setExtraCollabSources((prev) => [
    ...prev.filter((entry) => entry.id !== key),
    { id: key, source },
  ]);
  return () => {
    setExtraCollabSources((prev) =>
      prev.filter((entry) => !(entry.id === key && entry.source === source))
    );
  };
}

/**
 * Fine-grained pending collaborative task count for one project (or multi-folder
 * workspace), combining core QA intake tasks with registered extension sources.
 */
export function countPendingCollabForProject(
  projectPath?: string | null,
  extraFolders?: ReadonlyArray<{ path: string } | string>,
): number {
  let total = pendingIntakeCountForProject(projectPath, extraFolders);
  const sources = extraCollabSources();
  if (sources.length === 0) return total;
  const pathArg = projectPath || "";
  for (const entry of sources) {
    total += entry.source.countForProject(pathArg, extraFolders) || 0;
  }
  return total;
}

/** Total pending collaborative tasks across all projects. */
export function countPendingCollabTotal(): number {
  let total = pendingIntakeTotalCount();
  const sources = extraCollabSources();
  if (sources.length === 0) return total;
  for (const entry of sources) {
    total += entry.source.totalCount() || 0;
  }
  return total;
}

/** Cross-project list of directories that currently have pending collaborative tasks. */
export function collectPendingCollabProjects(): PendingIntakeProjectSummary[] {
  const base = pendingIntakeProjects();
  const sources = extraCollabSources();
  if (sources.length === 0) return base;

  const extras: PendingCollabProjectInput[] = [];
  for (const entry of sources) {
    const list = entry.source.projects();
    if (list && list.length > 0) extras.push(...list);
  }
  if (extras.length === 0) return base;

  const merged = new Map<string, PendingIntakeProjectSummary>();
  for (const item of base) {
    const dir = stripWorktreePath(item.directory);
    if (!dir || item.count <= 0) continue;
    merged.set(dir, { ...item, directory: dir });
  }
  for (const item of extras) {
    if (!item || item.count <= 0) continue;
    const dir = stripWorktreePath(item.directory);
    if (!dir) continue;
    const prev = merged.get(dir);
    if (prev) {
      prev.count += item.count;
      if ((item.latestUpdatedAt || 0) > prev.latestUpdatedAt) {
        prev.latestUpdatedAt = item.latestUpdatedAt || 0;
      }
      if (!prev.projectName && item.projectName) {
        prev.projectName = item.projectName;
      }
    } else {
      merged.set(dir, {
        directory: dir,
        projectName: item.projectName || "",
        count: item.count,
        latestUpdatedAt: item.latestUpdatedAt || 0,
      });
    }
  }
  return Array.from(merged.values()).sort((a, b) =>
    b.latestUpdatedAt !== a.latestUpdatedAt
      ? b.latestUpdatedAt - a.latestUpdatedAt
      : a.directory.localeCompare(b.directory),
  );
}
