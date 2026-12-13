// web/src/store/intake.ts
import { batch, createMemo, createSignal, untrack } from "solid-js";
import { createStore } from "solid-js/store";
import { errorMessageOf } from "../services/http";
import {
  intakeAPI,
  requireIntakeAPI,
  setIntakeAPI,
  type IntakeAPI,
  type IntakeLinkItem,
  type IntakeTaskItem,
} from "../services/intake-api";
import { stopTesterPortal } from "./intake-portal";
import { resolveConvoyModelForSession, resolveDefaultConvoyModel } from "./orchestration";
import { stripWorktreePath } from "./workspace-folders";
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
let intakeDataEpoch = 0;
let intakeResetEpoch = 0;
let globalCommittedEpoch = 0;
const directorySnapshotEpoch = new Map<string, number>();
const MAX_COMMITTED_ITEM_EPOCHS = 512;
const itemCommittedEpoch = new Map<string, { epoch: number; dir: string; item: IntakeTaskItem }>();
let intakeTasksScope = "";
let intakeLinksSeq = 0;
let intakeLinksScope = "";
let intakeRefreshTimer: ReturnType<typeof setTimeout> | null = null;
let stopIntakePolling: (() => void) | undefined;

// Installed by the optional surface before the desktop or portal mounts.
export function registerIntakeAPI(api: IntakeAPI | undefined): void {
  if (api === intakeAPI) return;
  if (intakeAPI) {
    stopIntakePolling?.();
    stopTesterPortal();
    resetIntakeState();
    setIntakeLinksModalOpen(false);
  }
  setIntakeAPI(api);
}

function intakeTaskTimestamp(item: IntakeTaskItem): number {
  return Math.max(item.updatedAt || 0, item.createdAt || 0);
}

function isOlderIntakeTask(candidate: IntakeTaskItem, current: IntakeTaskItem): boolean {
  const candRev =
    typeof candidate.revision === "number" && Number.isFinite(candidate.revision)
      ? candidate.revision
      : 0;
  const currRev =
    typeof current.revision === "number" && Number.isFinite(current.revision)
      ? current.revision
      : 0;
  if (candRev > 0 && currRev > 0 && candRev !== currRev) {
    return candRev < currRev;
  }
  const candTs = intakeTaskTimestamp(candidate);
  const currTs = intakeTaskTimestamp(current);
  if (candTs !== currTs) {
    return candTs < currTs;
  }
  const candComments = candidate.comments?.length ?? 0;
  const currComments = current.comments?.length ?? 0;
  if (candComments !== currComments) {
    return candComments < currComments;
  }
  return false;
}

function normalizeIntakeDir(dir?: string | null): string {
  return stripWorktreePath(dir);
}

function snapshotEpochForDir(normDir: string): number {
  return Math.max(globalCommittedEpoch, directorySnapshotEpoch.get(normDir) ?? 0);
}

function overlayNewerItemMutations(
  items: readonly IntakeTaskItem[],
  reqEpoch: number,
  options?: { scopeDir?: string; skipDirs?: ReadonlySet<string> },
): IntakeTaskItem[] {
  if (itemCommittedEpoch.size === 0) return [...items];
  const scopeDir = options?.scopeDir;
  const skipDirs = options?.skipDirs;
  const seenIDs = new Set<string>();
  const out: IntakeTaskItem[] = [];
  for (const item of items) {
    seenIDs.add(item.id);
    const pending = itemCommittedEpoch.get(item.id);
    if (pending && pending.epoch > reqEpoch) {
      if (isOlderIntakeTask(pending.item, item)) {
        itemCommittedEpoch.delete(item.id);
        out.push(item);
      } else {
        out.push(pending.item);
      }
    } else {
      out.push(item);
    }
  }
  for (const [id, entry] of itemCommittedEpoch) {
    if (scopeDir && entry.dir !== scopeDir) continue;
    if (skipDirs && entry.dir && skipDirs.has(entry.dir)) continue;
    if (entry.epoch <= reqEpoch) {
      itemCommittedEpoch.delete(id);
      continue;
    }
    if (!seenIDs.has(id)) {
      out.push(entry.item);
    }
  }
  return out;
}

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
    const dir = normalizeIntakeDir(item.directory);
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

function commitMergedIntakeTasks(mergedAll: IntakeTaskItem[]): void {
  batch(() => {
    setAllIntakeTasks(mergedAll);
    applyAllPendingCounts(mergedAll);
    if (intakeTasksScope) {
      const normScope = normalizeIntakeDir(intakeTasksScope);
      setIntakeTasks(mergedAll.filter((item) => normalizeIntakeDir(item.directory) === normScope));
    }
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
  intakeLinksSeq++;
  intakeTasksScope = "";
  intakeLinksScope = "";
  setIntakeLinks([]);
  setIntakeTasks([]);
  setIntakeLoading(false);
}

export function resetIntakeState(): void {
  intakeTasksSeq++;
  allIntakeTasksSeq++;
  intakeLinksSeq++;
  intakeResetEpoch++;
  globalCommittedEpoch = ++intakeDataEpoch;
  directorySnapshotEpoch.clear();
  itemCommittedEpoch.clear();
  intakeTasksScope = "";
  intakeLinksScope = "";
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
  if (!intakeAPI) return [];
  const cleanDir = directory.trim();
  const normDir = normalizeIntakeDir(cleanDir);
  if (!cleanDir) {
    intakeLinksSeq++;
    intakeLinksScope = "";
    setIntakeLinks([]);
    return [];
  }
  const seq = ++intakeLinksSeq;
  const startReset = intakeResetEpoch;
  if (intakeLinksScope !== normDir) setIntakeLinks([]);
  intakeLinksScope = normDir;
  const list = await intakeAPI.listLinks(cleanDir);
  if (seq === intakeLinksSeq && startReset === intakeResetEpoch && intakeLinksScope === normDir) {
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
  const startReset = intakeResetEpoch;
  const startLinksSeq = intakeLinksSeq;
  const normDir = normalizeIntakeDir(payload.directory);
  const created = await requireIntakeAPI().createLink(payload);
  if (
    startReset === intakeResetEpoch &&
    startLinksSeq === intakeLinksSeq &&
    (!intakeLinksScope || intakeLinksScope === normDir)
  ) {
    await loadIntakeLinks(payload.directory);
  }
  return created;
}

export async function updateIntakeLink(payload: {
  id: string;
  directory: string;
  label?: string;
  readOnlyPaths?: string[];
  writablePaths?: string[];
}): Promise<IntakeLinkItem> {
  const startReset = intakeResetEpoch;
  const startLinksSeq = intakeLinksSeq;
  const normDir = normalizeIntakeDir(payload.directory);
  const updated = await requireIntakeAPI().updateLink({
    id: payload.id,
    label: payload.label,
    readOnlyPaths: payload.readOnlyPaths ?? [],
    writablePaths: payload.writablePaths ?? [],
  });
  if (
    startReset === intakeResetEpoch &&
    startLinksSeq === intakeLinksSeq &&
    (!intakeLinksScope || intakeLinksScope === normDir)
  ) {
    setIntakeLinks((prev) => prev.map((item) => (item.id === updated.id ? updated : item)));
    if (payload.directory.trim()) {
      void loadIntakeLinks(payload.directory).catch(() => {});
    }
  }
  return updated;
}

export async function removeIntakeLink(id: string, directory: string): Promise<void> {
  const startReset = intakeResetEpoch;
  const startLinksSeq = intakeLinksSeq;
  const normDir = normalizeIntakeDir(directory);
  await requireIntakeAPI().deleteLink(id);
  if (
    startReset === intakeResetEpoch &&
    startLinksSeq === intakeLinksSeq &&
    (!intakeLinksScope || intakeLinksScope === normDir)
  ) {
    setIntakeLinks((prev) => prev.filter((item) => item.id !== id));
    if (directory.trim()) {
      void loadIntakeLinks(directory).catch(() => {});
    }
  }
}

export async function loadAllIntakeTasks(): Promise<IntakeTaskItem[]> {
  if (!intakeAPI) return [];
  const seq = ++allIntakeTasksSeq;
  const reqEpoch = ++intakeDataEpoch;
  const list = await intakeAPI.listTasks();
  if (seq !== allIntakeTasksSeq || reqEpoch < globalCommittedEpoch) {
    return list;
  }
  const preservedDirs = new Set<string>();
  for (const [dir, ver] of directorySnapshotEpoch) {
    if (ver > reqEpoch) {
      preservedDirs.add(dir);
    } else {
      directorySnapshotEpoch.delete(dir);
    }
  }
  globalCommittedEpoch = Math.max(globalCommittedEpoch, reqEpoch);
  const baseGlobal =
    preservedDirs.size > 0
      ? list.filter((item) => !preservedDirs.has(normalizeIntakeDir(item.directory)))
      : list;
  const freshGlobal = overlayNewerItemMutations(baseGlobal, reqEpoch, { skipDirs: preservedDirs });
  const merged: IntakeTaskItem[] = [];
  if (preservedDirs.size > 0) {
    for (const item of allIntakeTasks()) {
      if (preservedDirs.has(normalizeIntakeDir(item.directory))) {
        merged.push(item);
      }
    }
  }
  merged.push(...freshGlobal);
  commitMergedIntakeTasks(merged);
  return list;
}

export async function loadIntakeTasks(directory: string): Promise<IntakeTaskItem[]> {
  if (!intakeAPI) return [];
  const rootDir = normalizeIntakeDir(directory);
  if (!rootDir) {
    resetScopedIntakeTasks();
    return [];
  }
  const seq = ++intakeTasksSeq;
  const reqEpoch = ++intakeDataEpoch;
  if (rootDir !== normalizeIntakeDir(intakeTasksScope)) {
    intakeTasksScope = rootDir;
    // Seeding the new scope must not subscribe the loading effect to its own response.
    const cached = untrack(allIntakeTasks).filter((item) => normalizeIntakeDir(item.directory) === rootDir);
    setIntakeTasks(cached);
  }
  setIntakeLoading(true);
  try {
    const list = await intakeAPI.listTasks(rootDir);
    if (reqEpoch >= snapshotEpochForDir(rootDir)) {
      directorySnapshotEpoch.set(rootDir, reqEpoch);
      const mergedDirItems = overlayNewerItemMutations(list, reqEpoch, { scopeDir: rootDir });
      const rest = allIntakeTasks().filter((item) => normalizeIntakeDir(item.directory) !== rootDir);
      commitMergedIntakeTasks([...rest, ...mergedDirItems]);
    }
    return list;
  } finally {
    if (seq === intakeTasksSeq) {
      setIntakeLoading(false);
    }
  }
}

export function handleIntakeUpdatedEvent(_directory?: string): void {
  if (!intakeAPI) return;
  if (intakeRefreshTimer !== null) clearTimeout(intakeRefreshTimer);
  intakeRefreshTimer = setTimeout(() => {
    intakeRefreshTimer = null;
    void loadAllIntakeTasks().catch(() => {});
  }, 150);
}

export const INTAKE_TASKS_POLL_MS = 3500;

export function startIntakeTasksPolling(directory: string): () => void {
  stopIntakePolling?.();
  const cleanDir = normalizeIntakeDir(directory);
  if (!intakeAPI || !cleanDir) return () => {};
  const poll = () => {
    if (stopIntakePolling !== stop) return;
    if (typeof document !== "undefined" && document.hidden) return;
    if (intakeTasksScope === cleanDir && intakeLoading()) return;
    void loadIntakeTasks(cleanDir).catch(() => {});
  };
  const timer = setInterval(poll, INTAKE_TASKS_POLL_MS);
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", poll);
  }
  const stop = () => {
    if (stopIntakePolling !== stop) return;
    stopIntakePolling = undefined;
    clearInterval(timer);
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", poll);
    }
  };
  stopIntakePolling = stop;
  return stop;
}

function applyUpdatedIntakeItem(updated: IntakeTaskItem, startResetEpoch: number): void {
  if (startResetEpoch !== intakeResetEpoch) return;
  const prevAll = allIntakeTasks();
  const existing = prevAll.find((item) => item.id === updated.id);
  const pending = itemCommittedEpoch.get(updated.id)?.item;
  if (
    (existing && isOlderIntakeTask(updated, existing)) ||
    (pending && isOlderIntakeTask(updated, pending))
  ) {
    return;
  }
  const writeEpoch = ++intakeDataEpoch;
  const dir = normalizeIntakeDir(updated.directory || intakeTasksScope);
  if (itemCommittedEpoch.has(updated.id)) {
    itemCommittedEpoch.delete(updated.id);
  }
  itemCommittedEpoch.set(updated.id, { epoch: writeEpoch, dir, item: updated });
  while (itemCommittedEpoch.size > MAX_COMMITTED_ITEM_EPOCHS) {
    const oldest = itemCommittedEpoch.keys().next().value;
    if (oldest === undefined) break;
    itemCommittedEpoch.delete(oldest);
  }
  const nextAll = existing
    ? prevAll.map((item) => (item.id === updated.id ? updated : item))
    : [...prevAll, updated];
  commitMergedIntakeTasks(nextAll);
}

export async function approveIntakeTask(
  taskID: string,
  options?: { openSession?: boolean }
): Promise<IntakeTaskItem> {
  const startResetEpoch = intakeResetEpoch;
  const knownTask =
    intakeTasks().find((item) => item.id === taskID) ??
    allIntakeTasks().find((item) => item.id === taskID);
  const taskDir = normalizeIntakeDir(knownTask?.directory || intakeTasksScope || workspace.rootDir);
  const activeDir = normalizeIntakeDir(workspace.rootDir);
  const modelSessionID =
    knownTask?.sessionID ||
    (taskDir && activeDir && taskDir === activeDir ? workspace.activeSessionID : null);
  const selected = modelSessionID
    ? resolveConvoyModelForSession(modelSessionID)
    : resolveDefaultConvoyModel();
  const updated = await requireIntakeAPI().approveTask({
    taskId: taskID,
    directory: taskDir || undefined,
    ...selected,
  });
  applyUpdatedIntakeItem(updated, startResetEpoch);
  if (startResetEpoch !== intakeResetEpoch) return updated;
  const dir = (updated.directory || intakeTasksScope || workspace.rootDir || "").trim();
  const normUpdatedDir = normalizeIntakeDir(dir);
  const stillSameProject =
    !normUpdatedDir || normUpdatedDir === normalizeIntakeDir(workspace.rootDir);
  if (dir && stillSameProject) {
    await bootstrapProjectSessions(dir, false).catch(() => {});
  }
  if (
    options?.openSession !== false &&
    updated.sessionID &&
    startResetEpoch === intakeResetEpoch &&
    (!normUpdatedDir || normUpdatedDir === normalizeIntakeDir(workspace.rootDir))
  ) {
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
  const startResetEpoch = intakeResetEpoch;
  const updated = await requireIntakeAPI().updateTaskStatus(payload);
  applyUpdatedIntakeItem(updated, startResetEpoch);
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
