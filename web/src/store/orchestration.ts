// web/src/store/orchestration.ts
import { createSignal } from "solid-js";
import { httpErrorStatus } from "../services/http";
import {
  cancelConvoyPlan as apiCancelConvoyPlan,
  createConvoyPlan as apiCreateConvoyPlan,
  draftConvoyPlan as apiDraftConvoyPlan,
  fetchConvoyPlan as apiFetchConvoyPlan,
  fetchConvoyPlans as apiFetchConvoyPlans,
  fetchConvoyPlansForSession as apiFetchConvoyPlansForSession,
  mergeConvoyPlan as apiMergeConvoyPlan,
  retryConvoyPlan as apiRetryConvoyPlan,
  type ConvoyDraftRequest,
  type ConvoyFinalizeStatus,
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
  validateConvoyTaskSpecs,
  type ConvoyTaskSpecsValidationError,
  type ParsedSubtaskSpawnArgs,
  type SubtaskSpawnScope,
} from "./orchestration-scope";
import { isOrchestratorModel, peekOrchestratorConcreteModel } from "./orchestrator-mode";
import { getSessionModelOrigin } from "./session-ai";
import { findCachedSessionByID } from "./session-index";
import { isSessionDeleted, sessionDirectory } from "./session-query";
import { workspace, type SelectedModel } from "./workspace-state";

export type {
  ConvoyDraftRequest, ConvoyFinalizeStatus, ConvoyPlan, ConvoyPlanRequest,
  ConvoyTaskSpec, ConvoyTaskState, ConvoyTaskStatus,
};

export interface ParsedSubtaskPlan {
  title: string;
  concurrency: number;
  tasks: ConvoyTaskSpec[];
  autoStart?: boolean;
  validationError?: ConvoyTaskSpecsValidationError;
  invalidDependencyTaskIndices?: number[];
  duplicateRawIDByIndex?: Record<number, string>;
}

export type SubtasksCommand =
  | { kind: "propose"; goal: string }
  | { kind: "spawn"; prompt: string; directory?: string; targetPaths?: string[] }
  | { kind: "usage" }
  | { kind: "too-many-targets"; max: number };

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

function cacheConvoyPlan(plan: ConvoyPlan, expectedVersion?: number): boolean {
  const id = (plan?.id || "").trim();
  if (!id) return false;
  let version: number;
  if (expectedVersion !== undefined) {
    if (convoyPlanCacheVersionByID.get(id) !== expectedVersion) return false;
    version = expectedVersion;
  } else {
    version = bumpConvoyPlanCacheVersion(id);
  }
  evictedConvoyPlanVersionByID.delete(id);
  setBoundedVersionEntry(cachedConvoyPlanVersionByID, id, version);
  setConvoyPlansByID((prev) => {
    const next = { ...prev, [id]: plan };
    const keys = Object.keys(next);
    if (keys.length > MAX_CACHED_CONVOY_PLANS) {
      for (const oldKey of keys.slice(0, keys.length - MAX_CACHED_CONVOY_PLANS)) {
        delete next[oldKey];
      }
    }
    return next;
  });
  return true;
}

export function getCachedConvoyPlan(planID: string | null | undefined): ConvoyPlan | undefined {
  const id = (planID || "").trim();
  if (!id) return undefined;
  return convoyPlansByID()[id];
}

export function isConvoyPlanEvicted(planID: string | null | undefined): boolean {
  const id = (planID || "").trim();
  return Boolean(id && evictedConvoyPlanVersionByID.has(id) && !getCachedConvoyPlan(id));
}

export function evictCachedConvoyPlan(planID: string | null | undefined): void {
  const id = (planID || "").trim();
  if (!id) return;
  const ver = bumpConvoyPlanCacheVersion(id);
  setBoundedVersionEntry(evictedConvoyPlanVersionByID, id, ver);
  cachedConvoyPlanVersionByID.delete(id);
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
  options?: { fallbackParentSessionID?: string; recordForOwner?: boolean }
): Promise<ConvoyPlan> {
  const id = (planID || "").trim();
  if (!id) return apiFetchConvoyPlan(planID);
  const ver = bumpConvoyPlanCacheVersion(id);
  const promise = (async (): Promise<ConvoyPlan> => {
    try {
      let plan: ConvoyPlan;
      try {
        plan = await apiFetchConvoyPlan(planID);
      } catch (err) {
        if (httpErrorStatus(err) === 404) {
          if (convoyPlanCacheVersionByID.get(id) === ver) {
            evictCachedConvoyPlan(id);
            throw err;
          }
          return resolveSupersededConvoyPlan(id, ver);
        }
        throw err;
      }
      if (options?.recordForOwner) {
        const owner = (plan.parentSessionID || options.fallbackParentSessionID || "").trim();
        if (owner && isSessionDeleted(owner)) {
          if (convoyPlanCacheVersionByID.get(id) === ver) evictCachedConvoyPlan(id);
          throw new Error("HTTP 404: convoy plan session deleted");
        }
        if (cacheConvoyPlan(plan, ver)) {
          if (owner) recordSessionConvoyPlan(owner, plan);
          return plan;
        }
        return resolveSupersededConvoyPlan(id, ver);
      }
      return cacheConvoyPlan(plan, ver) ? plan : resolveSupersededConvoyPlan(id, ver);
    } finally {
      if (inFlightConvoyPlanFetches.get(id)?.ver === ver) inFlightConvoyPlanFetches.delete(id);
    }
  })();
  inFlightConvoyPlanFetches.set(id, { ver, promise });
  return promise;
}

export function isConvoyPlanSettled(plan: Pick<ConvoyPlan, "status" | "finalizeStatus">): boolean {
  const terminal = plan.status === "succeeded" || plan.status === "failed" || plan.status === "cancelled";
  return terminal && plan.finalizeStatus !== "pending";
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
  if (sid && isSessionDeleted(sid)) return;
  cacheConvoyPlan(plan);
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
  setSpawnedPlansBySession((prev) => {
    if (!(sid in prev)) return prev;
    const next = { ...prev };
    delete next[sid];
    return next;
  });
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

const SUBTASK_PLAN_CODE_BLOCK_LANGS = ["hoxi-subtasks", "hoxi-convoy", "subtasks-plan"] as const;
const SUBTASK_PLAN_CODE_BLOCK_LANG_SET = new Set<string>(SUBTASK_PLAN_CODE_BLOCK_LANGS);

export function isSubtaskPlanCodeBlockLang(lang?: string): boolean {
  return SUBTASK_PLAN_CODE_BLOCK_LANG_SET.has((lang || "").trim().toLowerCase());
}

export function mayContainSubtaskPlanCodeBlock(text?: string | null): boolean {
  if (!text) return false;
  const lower = text.toLowerCase();
  return SUBTASK_PLAN_CODE_BLOCK_LANGS.some((lang) => lower.includes(lang));
}

function sanitizeSubtaskID(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "");
}

export function parseSubtaskPlanBlock(raw: string): ParsedSubtaskPlan | null {
  const trimmed = (raw || "").trim();
  if (!trimmed) return null;
  let parsed: unknown;
  try {
    parsed = JSON.parse(trimmed);
  } catch {
    const start = trimmed.indexOf("{");
    const end = trimmed.lastIndexOf("}");
    if (start < 0 || end <= start) return null;
    try {
      parsed = JSON.parse(trimmed.slice(start, end + 1));
    } catch {
      return null;
    }
  }

  const obj = Array.isArray(parsed)
    ? { title: "", concurrency: 3, tasks: parsed }
    : (parsed as Record<string, unknown> | null);
  if (!obj || typeof obj !== "object" || !Array.isArray(obj.tasks)) return null;

  const rawTasks = obj.tasks as Array<Record<string, unknown>>;
  if (rawTasks.length === 0 || rawTasks.length > 20) return null;

  interface CandidateTask {
    rawID: string;
    sanitizedID: string;
    index: number;
    title: string;
    prompt: string;
    agent?: string;
    directory?: string;
    targetPaths?: string[];
    rawDeps: string[];
    invalidDeps: boolean;
  }

  const candidates: CandidateTask[] = [];
  const explicitIDs = new Set<string>();

  for (let i = 0; i < rawTasks.length; i++) {
    const item = rawTasks[i];
    if (!item || typeof item !== "object") continue;
    const prompt = typeof item.prompt === "string" ? item.prompt.trim() : "";
    if (!prompt) continue;
    const title = typeof item.title === "string" ? item.title.replace(/\s+/g, " ").trim() : "";
    const rawAgent = typeof item.agent === "string" ? item.agent.trim().replace(/^@+/, "") : "";
    const agent = rawAgent && /^[A-Za-z0-9._-]{1,64}$/.test(rawAgent) ? rawAgent : "";
    const directory = typeof item.directory === "string" ? item.directory.trim() : "";
    const targetPaths = Array.isArray(item.targetPaths)
      ? normalizeConvoyTargetPaths(
          item.targetPaths.filter((p): p is string => typeof p === "string")
        ).paths
      : [];
    const rawID = typeof item.id === "string" ? item.id.trim() : "";
    const sanitizedID = sanitizeSubtaskID(rawID);
    if (sanitizedID) explicitIDs.add(sanitizedID);

    const rawDeps: string[] = [];
    let invalidDeps = false;
    const preserveInvalidDep = (val: unknown) => {
      if (val === null) {
        rawDeps.push("null");
      } else if (typeof val === "number" || typeof val === "boolean") {
        rawDeps.push(String(val));
      } else if (val && typeof val === "object") {
        try {
          const serialized = JSON.stringify(val);
          if (serialized) rawDeps.push(serialized);
        } catch {
          /* ignore unserializable object */
        }
      }
    };
    const rawDependsField = item.dependsOn;
    if (rawDependsField !== undefined && rawDependsField !== null) {
      if (Array.isArray(rawDependsField)) {
        for (const dep of rawDependsField) {
          if (typeof dep === "string") {
            const cleanDep = dep.trim();
            if (!cleanDep) {
              invalidDeps = true;
            } else {
              rawDeps.push(cleanDep);
            }
          } else {
            invalidDeps = true;
            preserveInvalidDep(dep);
          }
        }
      } else {
        invalidDeps = true;
        if (typeof rawDependsField === "string") {
          const cleanDep = rawDependsField.trim();
          if (cleanDep) rawDeps.push(cleanDep);
        } else {
          preserveInvalidDep(rawDependsField);
        }
      }
    }

    candidates.push({
      rawID,
      sanitizedID,
      index: i,
      title,
      prompt,
      ...(agent ? { agent } : {}),
      ...(directory ? { directory } : {}),
      ...(targetPaths.length > 0 ? { targetPaths } : {}),
      rawDeps,
      invalidDeps,
    });
  }

  if (candidates.length === 0) return null;

  // Preserve duplicate explicit task IDs intact instead of silently renaming them
  // (which would otherwise rewrite dependents to point at the wrong task).
  const generatedFallbackIDs = new Set<string>();
  const idCounts = new Map<string, number>();
  const rawIDCounts = new Map<string, number>();
  const normalizedTasks = candidates.map((item) => {
    let id = item.sanitizedID;
    if (!id) {
      let n = item.index + 1;
      id = `task-${n}`;
      while (explicitIDs.has(id) || generatedFallbackIDs.has(id)) {
        n++;
        id = `task-${n}`;
      }
      generatedFallbackIDs.add(id);
    }
    idCounts.set(id, (idCounts.get(id) ?? 0) + 1);
    if (item.rawID) {
      rawIDCounts.set(item.rawID, (rawIDCounts.get(item.rawID) ?? 0) + 1);
    }
    return { ...item, id };
  });

  // Only map unambiguous raw IDs to their unique sanitized ID.
  const idMap = new Map<string, string>();
  let duplicateError: ConvoyTaskSpecsValidationError | null = null;
  let invalidDepsError: ConvoyTaskSpecsValidationError | null = null;
  const invalidDependencyTaskIndices: number[] = [];
  const duplicateRawIDByIndex: Record<number, string> = {};
  for (let i = 0; i < normalizedTasks.length; i++) {
    const t = normalizedTasks[i];
    if ((idCounts.get(t.id) ?? 0) > 1) {
      if (!duplicateError) duplicateError = { error: "duplicate-task-id", taskID: t.id };
    } else if (t.rawID && (rawIDCounts.get(t.rawID) ?? 0) > 1) {
      duplicateRawIDByIndex[i] = t.rawID;
      if (!duplicateError) duplicateError = { error: "duplicate-task-id", taskID: t.rawID };
    } else {
      idMap.set(t.id, t.id);
      if (t.rawID && rawIDCounts.get(t.rawID) === 1) {
        idMap.set(t.rawID, t.id);
      }
    }
    if (t.invalidDeps) {
      invalidDependencyTaskIndices.push(i);
      if (!invalidDepsError) {
        invalidDepsError = { error: "invalid-dependencies", taskID: t.id };
      }
    }
  }

  const tasks: ConvoyTaskSpec[] = normalizedTasks.map((t) => {
    const seen = new Set<string>();
    const dependsOn: string[] = [];
    for (const rawDep of t.rawDeps) {
      const trimmedDep = rawDep.trim();
      if (!trimmedDep) continue;
      const resolved = idMap.get(trimmedDep) ?? trimmedDep;
      if (seen.has(resolved)) continue;
      seen.add(resolved);
      dependsOn.push(resolved);
    }
    return {
      id: t.id,
      ...(t.title ? { title: t.title } : {}),
      prompt: t.prompt,
      ...(t.agent ? { agent: t.agent } : {}),
      ...(t.directory ? { directory: t.directory } : {}),
      ...(t.targetPaths?.length ? { targetPaths: t.targetPaths } : {}),
      ...(dependsOn.length > 0 ? { dependsOn } : {}),
    };
  });

  const validationError =
    duplicateError ?? invalidDepsError ?? validateConvoyTaskSpecs(tasks) ?? undefined;

  const rawConcurrency = typeof obj.concurrency === "number" ? Math.trunc(obj.concurrency) : 3;
  const concurrency = Math.max(1, Math.min(8, rawConcurrency || 3));
  const title = typeof obj.title === "string" ? obj.title.trim() : "";
  const autoStart = obj.autoStart === true;

  return {
    title,
    concurrency,
    tasks,
    ...(autoStart ? { autoStart: true } : {}),
    ...(validationError ? { validationError } : {}),
    ...(invalidDependencyTaskIndices.length > 0 ? { invalidDependencyTaskIndices } : {}),
    ...(Object.keys(duplicateRawIDByIndex).length > 0 ? { duplicateRawIDByIndex } : {}),
  };
}

function resolveExplicitSessionModel(sid: string): SelectedModel | null {
  const origin = getSessionModelOrigin(sid);
  const configured = workspace.aiBySession[sid]?.model;
  const cfgProvider = (configured?.providerID || "").trim();
  const cfgModel = (configured?.modelID || "").trim();
  const validConfigured = cfgProvider && cfgModel
    ? { providerID: cfgProvider, modelID: cfgModel }
    : null;
  if (validConfigured && !origin) return validConfigured;

  const turns = workspace.messagesBySession[sid];
  if (turns && turns.length > 0) {
    for (let i = turns.length - 1; i >= 0; i--) {
      const info = turns[i]?.info;
      const providerID = (info?.providerID || "").trim();
      const modelID = (info?.modelID || "").trim();
      if (providerID && modelID) return { providerID, modelID };
    }
  }

  const cached = findCachedSessionByID(sid);
  const cachedProvider = (cached?.providerID || "").trim();
  const cachedModel = (cached?.modelID || "").trim();
  if (cachedProvider && cachedModel) {
    if (origin?.source === "history" && validConfigured && origin.fromTurn && (origin.timestamp || 0) > 0) {
      const cachedUpdated = cached?.time?.updated || cached?.time?.created || 0;
      if (cachedUpdated > 0 && cachedUpdated < origin.timestamp!) return validConfigured;
    }
    return { providerID: cachedProvider, modelID: cachedModel };
  }
  return validConfigured && origin?.source === "history" ? validConfigured : null;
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
    ? resolveExplicitSessionModel(explicitSid) ||
      (explicitSid === activeSid ? workspace.defaultAI.model : null)
    : workspace.selectedModel || workspace.defaultAI.model;
  if (!raw) return {};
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

export function parseSubtasksCommand(text: string): SubtasksCommand | null {
  const trimmed = (text || "").trim();
  const match = trimmed.match(/^\/(subtasks|convoy|subtask)(?:\s+([\s\S]*))?$/i);
  if (!match) return null;
  const cmd = match[1].toLowerCase();
  const rest = (match[2] ?? "").trim();
  if (cmd === "subtask") {
    if (!rest) return { kind: "usage" };
    const parsed = parseSubtaskSpawnArgs(rest);
    if (parsed.invalidOption || !parsed.prompt) return { kind: "usage" };
    if (parsed.tooManyTargets) return { kind: "too-many-targets", max: MAX_CONVOY_TARGET_PATHS };
    return {
      kind: "spawn",
      prompt: parsed.prompt,
      ...(parsed.directory ? { directory: parsed.directory } : {}),
      ...(parsed.targetPaths?.length ? { targetPaths: parsed.targetPaths } : {}),
    };
  }
  return { kind: "propose", goal: rest };
}

export function buildProposeSubtasksPrompt(goal?: string, planContext?: string): string {
  const cleanGoal = (goal || "").trim();
  const cleanContext = (planContext || "").trim();
  const header = cleanGoal
    ? `Please split the following objective into parallel coding subtasks:\n${cleanGoal}`
    : cleanContext
      ? `Please split our agreed plan below into parallel coding subtasks:\n\n${cleanContext}`
      : "Please split the current task and our agreed approach in this conversation into parallel coding subtasks.";

  return [
    header,
    "",
    "Output a brief overview followed by a fenced `hoxi-subtasks` JSON block with this exact schema so I can review and launch them in isolated Git worktrees:",
    "```hoxi-subtasks",
    '{"title":"Short plan title","concurrency":3,"tasks":[{"id":"task-1","title":"Short scannable task label (no paths or boilerplate)","prompt":"Self-contained instructions, file scope, constraints, and verification command","directory":"","targetPaths":[],"dependsOn":[]}]}',
    "```",
    "Rules:",
    "1. Use the fewest cohesive, self-contained subtasks needed (at most 6; keep it as 1 subtask if the work is small or tightly coupled rather than artificially splitting it). Each subtask runs in its own isolated Git worktree and cannot see the other subtasks' prompts.",
    "2. Put independent tasks in parallel (`dependsOn: []`); only add `dependsOn` when a task genuinely requires an earlier task's merged changes.",
    "3. When a task modifies a nested Git repository or specific files/directories, set optional `directory` and/or `targetPaths` (relative to the workspace root) to the paths it edits; omit paths only read or mentioned in documentation.",
  ].join("\n");
}

export function buildConvoyCompletionSummaryPrompt(plan: ConvoyPlan): string {
  const lines: string[] = [
    `The parallel subtask convoy "${plan.title}" (${plan.id}) has finished with status: ${plan.status}.`,
    plan.mergedAt
      ? "All leaf subtask changes have been merged into this session's workspace."
      : "Here are the results from each subtask:",
    "",
  ];
  for (const task of plan.tasks) {
    const statusTag = task.status.toUpperCase();
    const detail = task.summary?.trim() || task.error?.trim() || "(no summary)";
    lines.push(`- **${task.id}** [${statusTag}]${task.sessionID ? ` (session \`${task.sessionID}\`)` : ""}: ${detail}`);
  }
  lines.push(
    "",
    "Please review the completed subtask outcomes, verify the integrated state if needed, and summarize the final result."
  );
  return lines.join("\n");
}

export function buildConvoyConflictResolutionPrompt(
  plan: ConvoyPlan,
  errorDetail: string
): string {
  const lines: string[] = [
    `Automatic 3-way merge for the completed subtask convoy "${plan.title || plan.id}" (${plan.id}) failed with a conflict:`,
    "<convoy_merge_conflict>",
    (errorDetail || "merge conflict").trim().slice(0, 1200),
    "</convoy_merge_conflict>",
    "",
    "Subtask worktrees to integrate into this workspace:",
  ];
  for (const task of plan.tasks) {
    if (task.status !== "succeeded" || !task.sessionID) continue;
    const summary = task.summary?.trim() || task.prompt.trim().slice(0, 180);
    lines.push(
      `- **${task.id}** (session \`${task.sessionID}\`, branch \`hoxi/${task.sessionID}\`, worktree \`.hoxi/worktrees/${task.sessionID}\`): ${summary}`
    );
  }
  lines.push(
    "",
    "Please inspect the diffs across those subtask worktrees/branches, semantically combine all of their changes into the current workspace without losing any subtask's work, and run the relevant tests to verify."
  );
  return lines.join("\n");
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
  const sid = parentSessionID ?? workspace.activeSessionID;
  const dir = (directory || (sid ? sessionDirectory(sid) : "") || workspace.rootDir || "").trim();
  if (!dir) {
    throw new Error("Workspace directory is required to spawn a subtask");
  }
  const cleanAgent = (agent || "").trim().replace(/^@+/, "");
  const title = formatConvoyTaskTitle({ id: "subtask-1", prompt: cleanPrompt }, 64) || "Subtask";
  const selected = resolveConvoyModelForSession(sid);
  const created = await apiCreateConvoyPlan({
    directory: dir,
    ...(sid ? { parentSessionID: sid, autoFinalize: true, autoMerge: true } : {}),
    title,
    mode: "build",
    ...selected,
    concurrency: 1,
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

export function fetchConvoyPlans(directory: string): Promise<ConvoyPlan[]> {
  return apiFetchConvoyPlans(directory);
}

export function fetchConvoyPlansForSession(sessionID: string): Promise<ConvoyPlan[]> {
  return apiFetchConvoyPlansForSession(sessionID);
}

export function fetchConvoyPlan(planID: string): Promise<ConvoyPlan> {
  return runVersionedConvoyPlanFetch(planID);
}

export async function cancelConvoyPlan(planID: string): Promise<ConvoyPlan> {
  const plan = await apiCancelConvoyPlan(planID);
  cacheConvoyPlan(plan);
  return plan;
}

export async function retryConvoyPlan(planID: string): Promise<ConvoyPlan> {
  const plan = await apiRetryConvoyPlan(planID);
  cacheConvoyPlan(plan);
  return plan;
}

export async function mergeConvoyPlan(planID: string, sessionID?: string): Promise<ConvoyPlan> {
  const plan = await apiMergeConvoyPlan(planID, sessionID);
  cacheConvoyPlan(plan);
  return plan;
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
