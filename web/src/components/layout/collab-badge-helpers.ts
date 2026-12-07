// web/src/components/layout/collab-badge-helpers.ts
// Kept separate from ./surface-extension because work-surface builds alias
// ./surface-extension directly to the extension entry module.
import {
  normalizeFolderPath,
  pendingIntakeCountForProject,
  pendingIntakeProjects,
  pendingIntakeTotalCount,
  type PendingIntakeProjectSummary,
} from "../../store/workspace";
import { surfaceExtension } from "./surface-extension";

/**
 * Fine-grained pending collaborative task count for one project (or multi-folder
 * workspace), combining core QA intake tasks with optional extension collab tasks.
 */
export function countPendingCollabForProject(
  projectPath?: string | null,
  extraFolders?: ReadonlyArray<{ path: string } | string>,
): number {
  const base = pendingIntakeCountForProject(projectPath, extraFolders);
  if (!surfaceExtension.enabled || !surfaceExtension.pendingCollabCountForProject) {
    return base;
  }
  return base + (surfaceExtension.pendingCollabCountForProject(projectPath || "", extraFolders) || 0);
}

/** Total pending collaborative tasks across all projects. */
export function countPendingCollabTotal(): number {
  const base = pendingIntakeTotalCount();
  if (!surfaceExtension.enabled || !surfaceExtension.pendingCollabCountTotal) {
    return base;
  }
  return base + (surfaceExtension.pendingCollabCountTotal() || 0);
}

/** Cross-project list of directories that currently have pending collaborative tasks. */
export function collectPendingCollabProjects(): PendingIntakeProjectSummary[] {
  const base = pendingIntakeProjects();
  if (!surfaceExtension.enabled || !surfaceExtension.pendingCollabProjects) {
    return base;
  }
  const extra = surfaceExtension.pendingCollabProjects();
  if (!extra || extra.length === 0) return base;
  const merged = new Map<string, PendingIntakeProjectSummary>();
  for (const item of base) {
    merged.set(item.directory, { ...item });
  }
  for (const item of extra) {
    if (!item || item.count <= 0) continue;
    const dir = normalizeFolderPath(item.directory);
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
