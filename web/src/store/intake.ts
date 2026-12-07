// web/src/store/intake.ts
import { batch, createMemo, createSignal } from "solid-js";
import { createStore } from "solid-js/store";
import { errorMessageOf } from "../services/http";
import {
  intakeAPI,
  type IntakeLinkItem,
  type IntakeTaskItem,
} from "../services/intake-api";
import { resolveConvoyModelForSession } from "./orchestration";
import { normalizeFolderPath, stripWorktreePath } from "./workspace-folders";
import { bootstrapProjectSessions } from "./workspace-projects";
import { selectSession } from "./workspace-sessions";
import { workspace } from "./workspace-state";

export interface PendingIntakeProjectSummary {
  directory: string;
  projectName: string;
  count: number;
  latestUpdatedAt: number;
}

const [intakeLinks, setIntakeLinks] = createSignal<IntakeLinkItem[]>([]);
const [intakeTasks, setIntakeTasks] = createSignal<IntakeTaskItem[]>([]);
const [allIntakeTasks, setAllIntakeTasks] = createSignal<IntakeTaskItem[]>([]);
const [intakeLoading, setIntakeLoading] = createSignal(false);
const [intakeLinksModalOpen, setIntakeLinksModalOpen] = createSignal(false);
const [pendingIntakeCountByDir, setPendingIntakeCountByDir] = createStore<Record<string, number>>({});
const [pendingIntakeProjects, setPendingIntakeProjects] = createSignal<PendingIntakeProjectSummary[]>([]);
const [pendingIntakeTotalCount, setPendingIntakeTotalCount] = createSignal(0);

let intakeTasksSeq = 0;
let allIntakeTasksSeq = 0;
let intakeTasksScope = "";
let intakeLinksSeq = 0;
let intakeRefreshTimer: ReturnType<typeof setTimeout> | null = null;

export {
  allIntakeTasks,
  intakeLinks,
  intakeLinksModalOpen,
  intakeLoading,
  intakeTasks,
  pendingIntakeProjects,
  pendingIntakeTotalCount,
  setIntakeLinksModalOpen,
};

export function isPendingIntakeTaskStatus(status?: string): boolean {
  return status === "staged" || status === "reopened";
}

function samePendingSummaries(
  a: readonly PendingIntakeProjectSummary[],
  b: readonly PendingIntakeProjectSummary[],
): boolean {
  if (a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (
      a[i].directory !== b[i].directory ||
      a[i].projectName !== b[i].projectName ||
      a[i].count !== b[i].count ||
      a[i].latestUpdatedAt !== b[i].latestUpdatedAt
    ) {
      return false;
    }
  }
  return true;
}

function summarizePendingByDirectory(
  tasks: readonly IntakeTaskItem[],
): { counts: Map<string, number>; summaries: PendingIntakeProjectSummary[] } {
  const counts = new Map<string, number>();
  const meta = new Map<string, { projectName: string; latestUpdatedAt: number }>();
  for (const item of tasks) {
    if (!isPendingIntakeTaskStatus(item.status)) continue;
    const dir = normalizeFolderPath(item.directory);
    if (!dir) continue;
    counts.set(dir, (counts.get(dir) ?? 0) + 1);
    const ts = Math.max(item.updatedAt || 0, item.createdAt || 0);
    const prev = meta.get(dir);
    if (!prev) {
      meta.set(dir, { projectName: item.projectName || "", latestUpdatedAt: ts });
    } else {
      if (ts > prev.latestUpdatedAt) prev.latestUpdatedAt = ts;
      if (!prev.projectName && item.projectName) prev.projectName = item.projectName;
    }
  }
  const summaries: PendingIntakeProjectSummary[] = [];
  for (const [directory, count] of counts) {
    const info = meta.get(directory);
    summaries.push({
      directory,
      projectName: info?.projectName || "",
      count,
      latestUpdatedAt: info?.latestUpdatedAt || 0,
    });
  }
  summaries.sort((a, b) =>
    b.latestUpdatedAt !== a.latestUpdatedAt
      ? b.latestUpdatedAt - a.latestUpdatedAt
      : a.directory.localeCompare(b.directory),
  );
  return { counts, summaries };
}

function applyAllPendingCounts(tasks: readonly IntakeTaskItem[]): void {
  const { counts, summaries } = summarizePendingByDirectory(tasks);
  batch(() => {
    for (const key of Object.keys(pendingIntakeCountByDir)) {
      if (!counts.has(key)) {
        setPendingIntakeCountByDir(key, undefined as unknown as number);
      }
    }
    for (const [dir, count] of counts) {
      if (pendingIntakeCountByDir[dir] !== count) {
        setPendingIntakeCountByDir(dir, count);
      }
    }
    if (!samePendingSummaries(pendingIntakeProjects(), summaries)) {
      setPendingIntakeProjects(summaries);
    }
    let total = 0;
    for (const item of summaries) total += item.count;
    setPendingIntakeTotalCount(total);
  });
}

function patchPendingCountForDirectory(
  directory: string,
  tasksForDir: readonly IntakeTaskItem[],
): void {
  const normDir = normalizeFolderPath(directory);
  if (!normDir) return;
  let count = 0;
  let latestUpdatedAt = 0;
  let projectName = "";
  for (const item of tasksForDir) {
    if (!isPendingIntakeTaskStatus(item.status)) continue;
    count++;
    const ts = Math.max(item.updatedAt || 0, item.createdAt || 0);
    if (ts > latestUpdatedAt) latestUpdatedAt = ts;
    if (!projectName && item.projectName) projectName = item.projectName;
  }
  batch(() => {
    if (count > 0) {
      if (pendingIntakeCountByDir[normDir] !== count) {
        setPendingIntakeCountByDir(normDir, count);
      }
    } else if (normDir in pendingIntakeCountByDir) {
      setPendingIntakeCountByDir(normDir, undefined as unknown as number);
    }
    const prev = pendingIntakeProjects();
    const rest = prev.filter((entry) => entry.directory !== normDir);
    const next =
      count > 0
        ? [...rest, { directory: normDir, projectName, count, latestUpdatedAt }].sort((a, b) =>
            b.latestUpdatedAt !== a.latestUpdatedAt
              ? b.latestUpdatedAt - a.latestUpdatedAt
              : a.directory.localeCompare(b.directory),
          )
        : rest;
    if (!samePendingSummaries(prev, next)) {
      setPendingIntakeProjects(next);
    }
    let total = 0;
    for (const item of next) total += item.count;
    setPendingIntakeTotalCount(total);
  });
}

export const pendingIntakeCount = createMemo(
  () => intakeTasks().filter((item) => isPendingIntakeTaskStatus(item.status)).length
);

/**
 * Fine-grained O(1) lookup of pending intake tasks for one project (or multi-folder workspace).
 * Reading per-directory keys from `pendingIntakeCountByDir` ensures updates in one project
 * never invalidate unrelated sidebar project rows.
 */
export function pendingIntakeCountForProject(
  projectPath?: string | null,
  extraFolders?: ReadonlyArray<{ path: string } | string>,
): number {
  const primary = stripWorktreePath(projectPath);
  if (!extraFolders || extraFolders.length === 0) {
    return primary ? (pendingIntakeCountByDir[primary] ?? 0) : 0;
  }
  if (extraFolders.length === 1) {
    const first = extraFolders[0];
    const extra = stripWorktreePath(typeof first === "string" ? first : first?.path);
    if (!extra || extra === primary) {
      return primary ? (pendingIntakeCountByDir[primary] ?? 0) : 0;
    }
    return (primary ? (pendingIntakeCountByDir[primary] ?? 0) : 0) + (pendingIntakeCountByDir[extra] ?? 0);
  }
  const seen = new Set<string>();
  let total = 0;
  if (primary) {
    seen.add(primary);
    total += pendingIntakeCountByDir[primary] ?? 0;
  }
  for (const entry of extraFolders) {
    const dir = stripWorktreePath(typeof entry === "string" ? entry : entry?.path);
    if (!dir || seen.has(dir)) continue;
    seen.add(dir);
    total += pendingIntakeCountByDir[dir] ?? 0;
  }
  return total;
}

export function resetScopedIntakeTasks(): void {
  intakeTasksSeq++;
  intakeTasksScope = "";
  setIntakeTasks([]);
  setIntakeLoading(false);
}

export function resetIntakeState(): void {
  intakeTasksSeq++;
  allIntakeTasksSeq++;
  intakeLinksSeq++;
  intakeTasksScope = "";
  if (intakeRefreshTimer !== null) {
    clearTimeout(intakeRefreshTimer);
    intakeRefreshTimer = null;
  }
  batch(() => {
    setIntakeTasks([]);
    setAllIntakeTasks([]);
    setIntakeLinks([]);
    setIntakeLoading(false);
    for (const key of Object.keys(pendingIntakeCountByDir)) {
      setPendingIntakeCountByDir(key, undefined as unknown as number);
    }
    setPendingIntakeProjects([]);
    setPendingIntakeTotalCount(0);
  });
}

export async function loadIntakeLinks(directory: string): Promise<IntakeLinkItem[]> {
  const cleanDir = directory.trim();
  if (!cleanDir) {
    setIntakeLinks([]);
    return [];
  }
  const seq = ++intakeLinksSeq;
  const list = await intakeAPI.listLinks(cleanDir);
  if (seq === intakeLinksSeq) {
    setIntakeLinks(list);
  }
  return list;
}

export function parseScopedPathInput(raw: string): string[] {
  if (!raw || !raw.trim()) return [];
  const seen = new Set<string>();
  const out: string[] = [];
  for (const piece of raw.split(/[\n,;，；、]/)) {
    const cleaned = piece.trim();
    if (!cleaned || seen.has(cleaned)) continue;
    seen.add(cleaned);
    out.push(cleaned);
  }
  return out;
}

export async function createIntakeLink(payload: {
  directory: string;
  label: string;
  projectName?: string;
  readOnlyPaths?: string[];
  writablePaths?: string[];
  expiresInHours?: number;
}): Promise<IntakeLinkItem> {
  const created = await intakeAPI.createLink(payload);
  await loadIntakeLinks(payload.directory);
  return created;
}

export async function updateIntakeLink(payload: {
  id: string;
  directory: string;
  label?: string;
  readOnlyPaths?: string[];
  writablePaths?: string[];
}): Promise<IntakeLinkItem> {
  const updated = await intakeAPI.updateLink({
    id: payload.id,
    label: payload.label,
    readOnlyPaths: payload.readOnlyPaths ?? [],
    writablePaths: payload.writablePaths ?? [],
  });
  setIntakeLinks((prev) => prev.map((item) => (item.id === updated.id ? updated : item)));
  if (payload.directory.trim()) {
    void loadIntakeLinks(payload.directory).catch(() => {});
  }
  return updated;
}

export async function removeIntakeLink(id: string, directory: string): Promise<void> {
  await intakeAPI.deleteLink(id);
  setIntakeLinks((prev) => prev.filter((item) => item.id !== id));
  if (directory.trim()) {
    void loadIntakeLinks(directory).catch(() => {});
  }
}

export async function loadAllIntakeTasks(): Promise<IntakeTaskItem[]> {
  const seq = ++allIntakeTasksSeq;
  const scopedSeq = intakeTasksSeq;
  const list = await intakeAPI.listTasks();
  if (seq !== allIntakeTasksSeq) {
    return list;
  }
  batch(() => {
    setAllIntakeTasks(list);
    applyAllPendingCounts(list);
    if (intakeTasksScope && scopedSeq === intakeTasksSeq) {
      const normScope = stripWorktreePath(intakeTasksScope);
      setIntakeTasks(list.filter((item) => normalizeFolderPath(item.directory) === normScope));
    }
  });
  return list;
}

export async function loadIntakeTasks(directory: string): Promise<IntakeTaskItem[]> {
  const rootDir = stripWorktreePath(directory);
  if (!rootDir) {
    resetScopedIntakeTasks();
    return [];
  }
  const seq = ++intakeTasksSeq;
  if (rootDir !== stripWorktreePath(intakeTasksScope)) {
    intakeTasksScope = rootDir;
    const cached = allIntakeTasks().filter((item) => normalizeFolderPath(item.directory) === rootDir);
    setIntakeTasks(cached);
  }
  setIntakeLoading(true);
  try {
    const list = await intakeAPI.listTasks(rootDir);
    if (seq === intakeTasksSeq) {
      batch(() => {
        setIntakeTasks(list);
        patchPendingCountForDirectory(rootDir, list);
      });
    }
    return list;
  } finally {
    if (seq === intakeTasksSeq) {
      setIntakeLoading(false);
    }
  }
}

export function handleIntakeUpdatedEvent(_directory?: string): void {
  if (intakeRefreshTimer !== null) clearTimeout(intakeRefreshTimer);
  intakeRefreshTimer = setTimeout(() => {
    intakeRefreshTimer = null;
    void loadAllIntakeTasks().catch(() => {});
  }, 150);
}

export const INTAKE_TASKS_POLL_MS = 3500;

export function startIntakeTasksPolling(directory: string): () => void {
  const cleanDir = directory.trim();
  if (!cleanDir) return () => {};
  const isHidden = () => typeof document !== "undefined" && document.hidden;
  const timer = setInterval(() => {
    if (isHidden()) return;
    void loadIntakeTasks(cleanDir).catch(() => {});
  }, INTAKE_TASKS_POLL_MS);
  const onVis = () => {
    if (!isHidden()) void loadIntakeTasks(cleanDir).catch(() => {});
  };
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", onVis);
  }
  return () => {
    clearInterval(timer);
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", onVis);
    }
  };
}

function applyUpdatedIntakeItem(updated: IntakeTaskItem): void {
  batch(() => {
    setIntakeTasks((prev) =>
      prev.map((item) => (item.id === updated.id ? updated : item))
    );
    const prevAll = allIntakeTasks();
    const existsInAll = prevAll.some((item) => item.id === updated.id);
    if (existsInAll) {
      const nextAll = prevAll.map((item) => (item.id === updated.id ? updated : item));
      setAllIntakeTasks(nextAll);
      applyAllPendingCounts(nextAll);
    } else {
      const dir = (updated.directory || intakeTasksScope || "").trim();
      if (dir) {
        patchPendingCountForDirectory(dir, intakeTasks());
      }
    }
  });
}

export async function approveIntakeTask(
  taskID: string,
  options?: { openSession?: boolean }
): Promise<IntakeTaskItem> {
  const selected = resolveConvoyModelForSession(workspace.activeSessionID);
  const updated = await intakeAPI.approveTask({
    taskId: taskID,
    ...selected,
  });
  applyUpdatedIntakeItem(updated);
  const dir = (updated.directory || intakeTasksScope || workspace.rootDir || "").trim();
  if (dir) {
    await bootstrapProjectSessions(dir).catch(() => {});
  }
  if (options?.openSession !== false && updated.sessionID) {
    await selectSession(updated.sessionID).catch(() => {});
  }
  return updated;
}

export async function approveIntakeTasksBatch(taskIDs: readonly string[]): Promise<void> {
  const ids = taskIDs.map((id) => id.trim()).filter(Boolean);
  if (ids.length === 0) return;
  await Promise.all(
    ids.map((id) => approveIntakeTask(id, { openSession: false }))
  );
}

export async function updateIntakeTaskStatus(payload: {
  taskId: string;
  status: "awaiting_retest" | "rejected" | "resolved" | "cancel";
  developerNote?: string;
}): Promise<IntakeTaskItem> {
  const updated = await intakeAPI.updateTaskStatus(payload);
  applyUpdatedIntakeItem(updated);
  return updated;
}

export function formatIntakeError(err: unknown, fallback: string): string {
  return errorMessageOf(err, fallback);
}

const MAX_INTAKE_EXPANSIONS = 256;
const intakeExpansionOrder: string[] = [];
const [intakeExpandedMap, setIntakeExpandedMap] = createStore<Record<string, boolean | undefined>>({});

export function isIntakeTaskExpanded(taskID: string, status: string): boolean {
  const stored = intakeExpandedMap[taskID];
  if (stored !== undefined) return stored;
  return status === "staged" || status === "reopened";
}

export function toggleIntakeTaskExpanded(taskID: string, status: string): void {
  const next = !isIntakeTaskExpanded(taskID, status);
  const idx = intakeExpansionOrder.indexOf(taskID);
  if (idx >= 0) intakeExpansionOrder.splice(idx, 1);
  intakeExpansionOrder.push(taskID);
  setIntakeExpandedMap(taskID, next);
  while (intakeExpansionOrder.length > MAX_INTAKE_EXPANSIONS) {
    const oldest = intakeExpansionOrder.shift();
    if (oldest !== undefined) setIntakeExpandedMap(oldest, undefined);
  }
}
