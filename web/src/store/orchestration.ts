// web/src/store/orchestration.ts
import { createSignal } from "solid-js";
import { t } from "../i18n";
import { httpErrorStatus } from "../services/http";
import {
  appendConvoyPlanTasks as apiAppendConvoyPlanTasks,
  cancelConvoyPlan as apiCancelConvoyPlan,
  createConvoyPlan as apiCreateConvoyPlan,
  draftConvoyPlan as apiDraftConvoyPlan,
  fetchConvoyPlan as apiFetchConvoyPlan,
  fetchConvoyPlans as apiFetchConvoyPlans,
  fetchConvoyPlansForSession as apiFetchConvoyPlansForSession,
  mergeConvoyPlan as apiMergeConvoyPlan,
  retryConvoyPlan as apiRetryConvoyPlan,
  type ConvoyAppendTasksRequest,
  type ConvoyDraftRequest,
  type ConvoyFinalizeStatus,
  type ConvoyFinalizeTurnStatus,
  type ConvoyPlan,
  type ConvoyPlanRequest,
  type ConvoyTaskSpec,
  type ConvoyTaskState,
  type ConvoyTaskStatus,
} from "../services/orchestration-api";
import { isAutoModel, resolveAutoModelTarget } from "./auto-models";
import { formatConvoyTaskTitle } from "./orchestration-display";
import {
  MAX_CONVOY_TARGET_PATHS,
  normalizeConvoyTargetPaths,
  parseSubtaskSpawnArgs,
  type ParsedSubtaskSpawnArgs,
  type SubtaskSpawnScope,
} from "./orchestration-scope";
import { isOrchestratorModel, peekOrchestratorConcreteModel } from "./orchestrator-mode";
import { removeQueuedPrompt, restoreQueuedPromptAt } from "./prompt-queue";
import { resolveSessionModelForConvoy } from "./session-ai";
import { isSessionDeleted, sessionDirectory } from "./session-query";
import { stripWorktreePath } from "./workspace-folders";
import { workspace, type QueuedPromptItem } from "./workspace-state";

export type {
  ConvoyAppendTasksRequest, ConvoyDraftRequest, ConvoyFinalizeStatus, ConvoyFinalizeTurnStatus,
  ConvoyPlan, ConvoyPlanRequest, ConvoyTaskSpec, ConvoyTaskState, ConvoyTaskStatus,
};

const [spawnedPlansBySession, setSpawnedPlansBySession] = createSignal<
  Record<string, ConvoyPlan[]>
>({});
const MAX_CACHED_CONVOY_PLANS = 100;
const MAX_TRACKED_CONVOY_CACHE_VERSIONS = 256;
const [convoyPlansByID, setConvoyPlansByID] = createSignal<Record<string, ConvoyPlan>>({});
const orchestrationRefreshTimers = new Map<string, ReturnType<typeof setTimeout>>();
let convoyPlanCacheVersionSeq = 0;
const convoyPlanCacheVersionByID = new Map<string, number>();
const cachedConvoyPlanVersionByID = new Map<string, number>();
const evictedConvoyPlanVersionByID = new Map<string, number>();
const [evictionRevision, notifyEviction] = createSignal(0);
const inFlightConvoyPlanFetches = new Map<string, { ver: number; promise: Promise<ConvoyPlan> }>();

function setBoundedVersionEntry(map: Map<string, number>, planID: string, version: number): void {
  map.delete(planID);
  map.set(planID, version);
  while (map.size > MAX_TRACKED_CONVOY_CACHE_VERSIONS) {
    const oldest = map.keys().next().value;
    if (oldest === undefined) break;
    map.delete(oldest);
  }
}

function bumpConvoyPlanCacheVersion(planID: string): number {
  const next = ++convoyPlanCacheVersionSeq;
  setBoundedVersionEntry(convoyPlanCacheVersionByID, planID, next);
  return next;
}

function finalizeTurnRank(status?: ConvoyFinalizeTurnStatus): number {
  if (status === "completed" || status === "failed") return 2;
  if (status === "running") return 1;
  return 0;
}

export function isMoreAdvancedConvoyPlan(candidate: ConvoyPlan, existing: ConvoyPlan): boolean {
  if (candidate.updatedAt !== existing.updatedAt) {
    return candidate.updatedAt > existing.updatedAt;
  }
  if ((candidate.epoch ?? 0) !== (existing.epoch ?? 0)) {
    return (candidate.epoch ?? 0) > (existing.epoch ?? 0);
  }
  if ((candidate.mergedAt ?? 0) !== (existing.mergedAt ?? 0)) {
    return (candidate.mergedAt ?? 0) > (existing.mergedAt ?? 0);
  }
  if ((candidate.finalizeCompletedAt ?? 0) !== (existing.finalizeCompletedAt ?? 0)) {
    return (candidate.finalizeCompletedAt ?? 0) > (existing.finalizeCompletedAt ?? 0);
  }
  if ((candidate.finalizedAt ?? 0) !== (existing.finalizedAt ?? 0)) {
    return (candidate.finalizedAt ?? 0) > (existing.finalizedAt ?? 0);
  }
  if (finalizeTurnRank(candidate.finalizeTurnStatus) !== finalizeTurnRank(existing.finalizeTurnStatus)) {
    return finalizeTurnRank(candidate.finalizeTurnStatus) > finalizeTurnRank(existing.finalizeTurnStatus);
  }
  if (isConvoyPlanSettled(candidate) !== isConvoyPlanSettled(existing)) {
    return isConvoyPlanSettled(candidate);
  }
  const candTerminal = candidate.status === "succeeded" || candidate.status === "failed" || candidate.status === "cancelled";
  const existTerminal = existing.status === "succeeded" || existing.status === "failed" || existing.status === "cancelled";
  if (candTerminal !== existTerminal) return candTerminal;
  return false;
}

function cacheConvoyPlan(plan: ConvoyPlan, expectedVersion?: number, preserveInFlight = false): boolean {
  const id = (plan?.id || "").trim();
  if (!id) return false;
  let version: number;
  if (expectedVersion !== undefined) {
    if (convoyPlanCacheVersionByID.get(id) !== expectedVersion) return false;
    version = expectedVersion;
  } else if (preserveInFlight && inFlightConvoyPlanFetches.has(id)) {
    // Do not bump the cache version over an in-flight newer fetch.
    const existing = convoyPlansByID()[id];
    if (existing && !isMoreAdvancedConvoyPlan(plan, existing)) return false;
    version = convoyPlanCacheVersionByID.get(id) ?? bumpConvoyPlanCacheVersion(id);
  } else {
    version = bumpConvoyPlanCacheVersion(id);
  }
  const wasEvicted = evictedConvoyPlanVersionByID.delete(id);
  setBoundedVersionEntry(cachedConvoyPlanVersionByID, id, version);
  setConvoyPlansByID((prev) => {
    const next = { ...prev };
    delete next[id];
    next[id] = plan;
    const keys = Object.keys(next);
    if (keys.length > MAX_CACHED_CONVOY_PLANS) {
      for (const oldKey of keys.slice(0, keys.length - MAX_CACHED_CONVOY_PLANS)) {
        delete next[oldKey];
      }
    }
    return next;
  });
  if (wasEvicted) notifyEviction(v => v + 1);
  return true;
}

export function listCachedConvoyPlans(): ConvoyPlan[] {
  return Object.values(convoyPlansByID());
}

export function getCachedConvoyPlan(planID: string | null | undefined): ConvoyPlan | undefined {
  const id = (planID || "").trim();
  if (!id) return undefined;
  return convoyPlansByID()[id];
}

export function isConvoyPlanEvicted(planID: string | null | undefined): boolean {
  const id = (planID || "").trim();
  evictionRevision();
  return Boolean(id && evictedConvoyPlanVersionByID.has(id) && !getCachedConvoyPlan(id));
}

export function evictCachedConvoyPlan(planID: string | null | undefined): void {
  const id = (planID || "").trim();
  if (!id) return;
  const ver = bumpConvoyPlanCacheVersion(id);
  setBoundedVersionEntry(evictedConvoyPlanVersionByID, id, ver);
  cachedConvoyPlanVersionByID.delete(id);
  notifyEviction(v => v + 1);
  setConvoyPlansByID((prev) => {
    if (!(id in prev)) return prev;
    const next = { ...prev };
    delete next[id];
    return next;
  });
  setSpawnedPlansBySession((prev) => {
    let changed = false;
    const next: Record<string, ConvoyPlan[]> = {};
    for (const [sid, list] of Object.entries(prev)) {
      const filtered = list.filter((p) => p.id !== id);
      if (filtered.length !== list.length) changed = true;
      if (filtered.length > 0) next[sid] = filtered;
    }
    return changed ? next : prev;
  });
}

function resolveSupersededConvoyPlan(id: string, ver: number): Promise<ConvoyPlan> {
  const newerInFlight = inFlightConvoyPlanFetches.get(id);
  if (newerInFlight && newerInFlight.ver > ver) return newerInFlight.promise;
  if ((evictedConvoyPlanVersionByID.get(id) ?? 0) > ver) {
    return Promise.reject(new Error("HTTP 404: convoy plan not found"));
  }
  if ((cachedConvoyPlanVersionByID.get(id) ?? 0) > ver) {
    const fresher = getCachedConvoyPlan(id);
    if (fresher) return Promise.resolve(fresher);
  }
  return Promise.reject(new Error("Stale convoy plan response"));
}

function runVersionedConvoyPlanFetch(
  planID: string,
  options?: { fallbackParentSessionID?: string; recordForOwner?: boolean; mutation?: () => Promise<ConvoyPlan> }
): Promise<ConvoyPlan> {
  const id = (planID || "").trim();
  if (!id) return apiFetchConvoyPlan(planID);
  const ver = bumpConvoyPlanCacheVersion(id);
  const promise = (async (): Promise<ConvoyPlan> => {
    try {
      let plan: ConvoyPlan;
      try {
        plan = await (options?.mutation ? options.mutation() : apiFetchConvoyPlan(planID));
      } catch (err) {
        if (httpErrorStatus(err) === 404) {
          if (convoyPlanCacheVersionByID.get(id) === ver) {
            evictCachedConvoyPlan(id);
            throw err;
          }
          if (options?.mutation) {
            if (isConvoyPlanEvicted(id)) throw err;
            return runVersionedConvoyPlanFetch(id);
          }
          return resolveSupersededConvoyPlan(id, ver);
        }
        if (!options?.mutation && convoyPlanCacheVersionByID.get(id) !== ver) return resolveSupersededConvoyPlan(id, ver);
        throw err;
      }
      if (plan.parentSessionID && isSessionDeleted(plan.parentSessionID)) {
        if (convoyPlanCacheVersionByID.get(id) === ver) evictCachedConvoyPlan(id);
        throw new Error("HTTP 404: convoy plan session deleted");
      }
      if (options?.mutation && convoyPlanCacheVersionByID.get(id) !== ver) {
        if (isConvoyPlanEvicted(id)) return resolveSupersededConvoyPlan(id, ver);
        // A read started during the write may predate the server-side change.
        // Read the committed result; never repeat the mutation.
        return runVersionedConvoyPlanFetch(id);
      }
      const expectedCacheVer = plan.id === id ? ver : undefined;
      if (options?.recordForOwner) {
        const owner = (plan.parentSessionID || options.fallbackParentSessionID || "").trim();
        if (owner && isSessionDeleted(owner)) {
          if (convoyPlanCacheVersionByID.get(id) === ver) evictCachedConvoyPlan(id);
          throw new Error("HTTP 404: convoy plan session deleted");
        }
        if (cacheConvoyPlan(plan, expectedCacheVer)) {
          if (owner) recordSessionConvoyPlan(owner, plan);
          return plan;
        }
        return resolveSupersededConvoyPlan(id, ver);
      }
      return cacheConvoyPlan(plan, expectedCacheVer) ? plan : resolveSupersededConvoyPlan(id, ver);
    } finally {
      if (inFlightConvoyPlanFetches.get(id)?.ver === ver) inFlightConvoyPlanFetches.delete(id);
    }
  })();
  inFlightConvoyPlanFetches.set(id, { ver, promise });
  return promise;
}

export function isConvoyPlanSettled(
  plan: Pick<ConvoyPlan, "status" | "finalizeStatus" | "finalizeTurnStatus">
): boolean {
  const terminal = plan.status === "succeeded" || plan.status === "failed" || plan.status === "cancelled";
  return terminal && plan.finalizeStatus !== "pending" && plan.finalizeTurnStatus !== "running";
}

export function canRetryConvoyPlan(plan?: ConvoyPlan | null): boolean {
  return Boolean(plan && isConvoyPlanSettled(plan) && plan.status !== "succeeded" &&
    plan.tasks.every((task) => task.status !== "running") && plan.tasks.some((task) => task.status !== "succeeded"));
}

export function canMergeConvoyPlan(plan?: ConvoyPlan | null): boolean {
  return Boolean(plan && plan.isolated && plan.status === "succeeded" && !plan.mergedAt && isConvoyPlanSettled(plan));
}

export function handleOrchestrationUpdatedEvent(payload?: { planID?: string; parentSessionID?: string }): void {
  const id = (payload?.planID || "").trim();
  if (!id) return;
  const existingTimer = orchestrationRefreshTimers.get(id);
  if (existingTimer !== undefined) clearTimeout(existingTimer);
  const timer = setTimeout(() => {
    orchestrationRefreshTimers.delete(id);
    void runVersionedConvoyPlanFetch(id, { fallbackParentSessionID: payload?.parentSessionID, recordForOwner: true }).catch(() => {});
  }, 150);
  orchestrationRefreshTimers.set(id, timer);
}

export function recordSessionConvoyPlan(sessionID: string | null | undefined, plan: ConvoyPlan): void {
  const sid = (sessionID || plan.parentSessionID || "").trim();
  if ((sid && isSessionDeleted(sid)) || isConvoyPlanEvicted(plan.id)) return;
  const current = getCachedConvoyPlan(plan.id);
  if (current && current !== plan && !isMoreAdvancedConvoyPlan(plan, current)) {
    plan = current;
  }
  if (plan !== current) cacheConvoyPlan(plan, undefined, true);
  if (!sid) return;
  setSpawnedPlansBySession((prev) => {
    const existing = prev[sid] ?? [];
    const idx = existing.findIndex((p) => p.id === plan.id);
    const nextList =
      idx >= 0
        ? existing.map((item, i) => (i === idx ? plan : item))
        : [plan, ...existing].slice(0, 12);
    return { ...prev, [sid]: nextList };
  });
}

export function forgetSessionConvoyPlans(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  const toEvict = new Set<string>();
  for (const plan of spawnedPlansBySession()[sid] ?? []) {
    if (plan?.id) toEvict.add(plan.id);
  }
  for (const plan of Object.values(convoyPlansByID())) {
    if ((plan.parentSessionID || "").trim() === sid) {
      toEvict.add(plan.id);
    }
  }
  setSpawnedPlansBySession((prev) => {
    if (!(sid in prev)) return prev;
    const next = { ...prev };
    delete next[sid];
    return next;
  });
  for (const planID of toEvict) {
    const timer = orchestrationRefreshTimers.get(planID);
    if (timer !== undefined) {
      clearTimeout(timer);
      orchestrationRefreshTimers.delete(planID);
    }
    evictCachedConvoyPlan(planID);
  }
}

export function getSessionSpawnedConvoyPlans(sessionID: string | null | undefined): ConvoyPlan[] {
  const sid = (sessionID || "").trim();
  if (!sid) return [];
  return spawnedPlansBySession()[sid] ?? [];
}

export function dismissSessionSpawnedConvoyPlan(
  sessionID: string | null | undefined,
  planID: string
): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  setSpawnedPlansBySession((prev) => {
    const existing = prev[sid];
    if (!existing) return prev;
    return { ...prev, [sid]: existing.filter((p) => p.id !== planID) };
  });
}

function resolveConcreteConvoyModel(
  raw: { providerID: string; modelID: string } | null | undefined,
  sessionID?: string | null
): { providerID?: string; model?: string } {
  if (!raw) return {};
  const sid = (sessionID || "").trim();
  const resolved = isOrchestratorModel(raw)
    ? peekOrchestratorConcreteModel(sid || null)
    : isAutoModel(raw)
      ? resolveAutoModelTarget(raw, { advance: false, sessionID: sid || undefined })
      : raw;
  if (!resolved || isAutoModel(resolved) || isOrchestratorModel(resolved)) return {};
  const providerID = (resolved.providerID || "").trim();
  const modelID = (resolved.modelID || "").trim();
  if (!providerID || !modelID) return {};
  return { providerID, model: modelID };
}

export function resolveDefaultConvoyModel(): {
  providerID?: string;
  model?: string;
} {
  return resolveConcreteConvoyModel(workspace.defaultAI.model, null);
}

export function resolveConvoyModelForSession(sessionID?: string | null): {
  providerID?: string;
  model?: string;
} {
  const explicitSid = (sessionID || "").trim();
  const activeSid = (workspace.activeSessionID || "").trim();
  const sid = explicitSid || activeSid;
  // Never borrow the foreground session's selectedModel or a history-restored
  // defaultAI fallback for a background session; require a complete provider+model
  // pair, otherwise omit both so the backend inherits the parent session cleanly.
  const raw = explicitSid
    ? resolveSessionModelForConvoy(explicitSid) ||
      (explicitSid === activeSid ? workspace.defaultAI.model : null)
    : workspace.selectedModel || workspace.defaultAI.model;
  return resolveConcreteConvoyModel(raw, sid);
}

const MAX_CONVOY_PLAN_TASKS = 20;

export function isConvoyPlanAppendable(plan: Pick<ConvoyPlan, "status" | "finalizeStatus" | "mergedAt" | "tasks"> | null | undefined): boolean {
  if (!plan) return false;
  if (plan.mergedAt || plan.status === "cancelled") return false;
  if ((plan.tasks?.length ?? 0) >= MAX_CONVOY_PLAN_TASKS) return false;
  if (plan.status === "running" || plan.status === "queued") return true;
  return plan.finalizeStatus === "pending";
}

function normalizeCompareDir(dir?: string | null): string {
  const root = stripWorktreePath(dir);
  return /^[a-z]:/i.test(root) || root.startsWith("//") ? root.toLowerCase() : root;
}

export function findAppendableSessionConvoyPlan(
  sessionID: string | null | undefined,
  directory?: string | null
): ConvoyPlan | undefined {
  const sid = (sessionID || "").trim();
  if (!sid) return undefined;
  const wantDir = normalizeCompareDir(directory);
  const candidates = getSessionSpawnedConvoyPlans(sid);
  return candidates.find((plan) => {
    if (!isConvoyPlanAppendable(plan)) return false;
    if (wantDir && normalizeCompareDir(plan.directory) !== wantDir) return false;
    return true;
  });
}

export async function appendConvoyPlanTasks(
  planID: string,
  request: ConvoyAppendTasksRequest
): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID, {
    recordForOwner: true,
    mutation: () => apiAppendConvoyPlanTasks(planID, request),
  });
}

// Convoy TaskSpec carries text and a delegated agent, not prompt attachments,
// skills, forwarding scope or turn-only system instructions. Keep those queued.
export function canSpawnQueuedSubtask(item: QueuedPromptItem): boolean {
  return Boolean(item.text.trim()) && !item.forward && !item.attachments.length &&
    !item.skillSelection && !item.system;
}

export async function spawnQueuedSubtask(sessionID: string, itemID: string): Promise<void> {
  const queue = workspace.queuedPromptsBySession[sessionID] ?? [];
  const index = queue.findIndex((item) => item.id === itemID);
  const item = queue[index];
  if (!item || item.sessionID !== sessionID || !canSpawnQueuedSubtask(item) || isSessionDeleted(sessionID)) return;
  const directory = sessionDirectory(sessionID);
  if (!directory) return;

  // Removing the last item disposes the Solid <Show> that initiated the action.
  // Neither submission nor rollback may read its accessor or the active session.
  removeQueuedPrompt(sessionID, itemID);
  try {
    await spawnBackgroundSubtask(item.text, sessionID, directory, item.subagent);
  } catch (err) {
    restoreQueuedPromptAt(sessionID, item, index);
    throw err;
  }
}

export async function spawnBackgroundSubtask(
  promptText: string,
  parentSessionID?: string | null,
  directory?: string | null,
  agent?: string | null,
  scope?: SubtaskSpawnScope
): Promise<ConvoyPlan> {
  const rawPrompt = promptText.trim();
  if (!rawPrompt) {
    throw new Error("Subtask prompt is required");
  }
  const hasExplicitScope =
    Boolean(scope?.directory?.trim()) || Boolean(scope?.targetPaths?.some((p) => p.trim()));
  let cleanPrompt = rawPrompt;
  let parsedScope: ParsedSubtaskSpawnArgs | null = null;
  if (!hasExplicitScope) {
    const slashMatch = rawPrompt.match(/^\/subtask(?:\s+([\s\S]*))?$/i);
    const argSource = slashMatch ? (slashMatch[1] ?? "").trim() : rawPrompt;
    if (slashMatch || /^--(?:dir|directory|target|targets|path)(?:=|\s|$)/i.test(argSource)) {
      parsedScope = parseSubtaskSpawnArgs(argSource);
      if (parsedScope.invalidOption || !parsedScope.prompt) {
        throw new Error("Subtask prompt is required");
      }
      if (parsedScope.tooManyTargets) {
        throw new Error(`Each task supports at most ${MAX_CONVOY_TARGET_PATHS} target paths`);
      }
      cleanPrompt = parsedScope.prompt;
    }
  }
  const taskDirectory = (scope?.directory ?? parsedScope?.directory ?? "").trim();
  const normalizedTargets = normalizeConvoyTargetPaths(
    scope?.targetPaths ?? parsedScope?.targetPaths ?? []
  );
  if (normalizedTargets.exceededLimit) {
    throw new Error(`Each task supports at most ${MAX_CONVOY_TARGET_PATHS} target paths`);
  }
  const targetPaths = normalizedTargets.paths;
  const dependsOn = (scope?.dependsOn ?? []).map((d) => d.trim()).filter(Boolean);
  const sid = parentSessionID ?? workspace.activeSessionID;
  const dir = (directory || (sid ? sessionDirectory(sid) : "") || workspace.rootDir || "").trim();
  if (!dir) {
    throw new Error("Workspace directory is required to spawn a subtask");
  }
  const cleanAgent = (agent || "").trim().replace(/^@+/, "");
  const title = formatConvoyTaskTitle({ id: "subtask-1", prompt: cleanPrompt }, 64) || "Subtask";

  // Reuse the session's active Convoy plan when one is already running (or
  // awaiting parent finalization) so multiple subtasks added mid-conversation
  // execute in one unified DAG and merge/wrap-up together.
  const activePlan = sid ? findAppendableSessionConvoyPlan(sid, dir) : undefined;
  if (activePlan) {
    try {
      const appended = await appendConvoyPlanTasks(activePlan.id, {
        concurrency: Math.max(activePlan.concurrency || 1, 3),
        tasks: [
          {
            title,
            prompt: cleanPrompt,
            ...(cleanAgent ? { agent: cleanAgent } : {}),
            ...(taskDirectory ? { directory: taskDirectory } : {}),
            ...(targetPaths.length > 0 ? { targetPaths } : {}),
            ...(dependsOn.length > 0 ? { dependsOn } : {}),
          },
        ],
      });
      recordSessionConvoyPlan(sid, appended);
      return appended;
    } catch (err) {
      // Fall back to creating a fresh plan if the active plan settled, merged,
      // or rejected the task due to incompatible isolation (e.g. nested Git repo).
      if (httpErrorStatus(err) !== 409) {
        throw err;
      }
    }
  }

  // Dependencies belong to an existing DAG. A fallback plan cannot inherit them.
  if (dependsOn.length) throw new Error(t("timeline.subtaskDependencyUnavailable"));
  const selected = resolveConvoyModelForSession(sid);
  const created = await apiCreateConvoyPlan({
    directory: dir,
    ...(sid ? { parentSessionID: sid, autoFinalize: true, autoMerge: true } : {}),
    title,
    mode: "build",
    ...selected,
    concurrency: 3,
    tasks: [
      {
        id: "subtask-1",
        title,
        prompt: cleanPrompt,
        ...(cleanAgent ? { agent: cleanAgent } : {}),
        ...(taskDirectory ? { directory: taskDirectory } : {}),
        ...(targetPaths.length > 0 ? { targetPaths } : {}),
      },
    ],
  });
  recordSessionConvoyPlan(sid, created);
  return created;
}

export function draftConvoyPlan(request: ConvoyDraftRequest): Promise<ConvoyPlanRequest> {
  return apiDraftConvoyPlan(request);
}

export async function createConvoyPlan(request: ConvoyPlanRequest): Promise<ConvoyPlan> {
  const created = await apiCreateConvoyPlan(request);
  const owner = (request.parentSessionID || created.parentSessionID || "").trim();
  if (owner && isSessionDeleted(owner)) return created;
  cacheConvoyPlan(created);
  if (owner) {
    recordSessionConvoyPlan(owner, created);
  }
  return created;
}

function writeThroughConvoyPlanList(plans: ConvoyPlan[]): ConvoyPlan[] {
  if (!Array.isArray(plans)) return [];
  for (const plan of plans) {
    if (!plan?.id || isConvoyPlanEvicted(plan.id)) continue;
    if (plan.parentSessionID && isSessionDeleted(plan.parentSessionID)) continue;
    const existing = getCachedConvoyPlan(plan.id);
    if (!existing || isMoreAdvancedConvoyPlan(plan, existing)) {
      cacheConvoyPlan(plan, undefined, true);
    }
  }
  return plans;
}

export async function fetchConvoyPlans(directory: string): Promise<ConvoyPlan[]> {
  return writeThroughConvoyPlanList(await apiFetchConvoyPlans(directory));
}

export async function fetchConvoyPlansForSession(sessionID: string): Promise<ConvoyPlan[]> {
  return writeThroughConvoyPlanList(await apiFetchConvoyPlansForSession(sessionID));
}

export function fetchConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID);
}

/** Passive observers share a read so slow servers can still publish progress. */
export function pollConvoyPlan(planID: string): Promise<ConvoyPlan> {
  const id = (planID || "").trim();
  return (id ? inFlightConvoyPlanFetches.get(id)?.promise : undefined) ?? fetchConvoyPlan(planID);
}

export function cancelConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID, { mutation: () => apiCancelConvoyPlan(planID) });
}

export function retryConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID, { mutation: () => apiRetryConvoyPlan(planID) });
}

export function mergeConvoyPlan(planID: string, sessionID?: string): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID, { mutation: () => apiMergeConvoyPlan(planID, sessionID) });
}

export interface ConvoyHistoryLoader {
  /** Resolves the directory's plans, or null when superseded or invalidated. */
  load(directory: string): Promise<ConvoyPlan[] | null>;
  /** Drops every in-flight request (modal closed, directory changed, unmount). */
  invalidate(): void;
}

/**
 * Generation-guarded convoy history loader: a late response for a previous
 * directory or a closed modal can never overwrite the current view.
 */
export function createConvoyHistoryLoader(
  fetcher: (directory: string) => Promise<ConvoyPlan[]> = fetchConvoyPlans
): ConvoyHistoryLoader {
  let generation = 0;
  return {
    async load(directory: string): Promise<ConvoyPlan[] | null> {
      const current = ++generation;
      try {
        const plans = await fetcher(directory);
        return current === generation ? plans : null;
      } catch {
        return null;
      }
    },
    invalidate() {
      generation++;
    },
  };
}
