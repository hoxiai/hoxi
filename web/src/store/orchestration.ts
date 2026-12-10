// web/src/store/orchestration.ts
import { createSignal } from "solid-js";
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
import { isOrchestratorModel, peekOrchestratorConcreteModel } from "./orchestrator-mode";
import { sessionDirectory } from "./session-query";
import { readStorageRecord, workspace, writeStorageJSON } from "./workspace-state";

export type {
  ConvoyDraftRequest,
  ConvoyFinalizeStatus,
  ConvoyPlan,
  ConvoyPlanRequest,
  ConvoyTaskSpec,
  ConvoyTaskState,
  ConvoyTaskStatus,
};

export interface ParsedSubtaskPlan {
  title: string;
  concurrency: number;
  tasks: ConvoyTaskSpec[];
  autoStart?: boolean;
}

export type SubtasksCommand =
  | { kind: "propose"; goal: string }
  | { kind: "spawn"; prompt: string }
  | { kind: "usage" };

const INLINE_CONVOY_STORAGE_KEY = "hoxi.inlineConvoyByKey";
const MAX_STORED_INLINE_CONVOYS = 100;

function loadStoredInlineConvoyMap(): Record<string, string> {
  const parsed = readStorageRecord<unknown>(INLINE_CONVOY_STORAGE_KEY);
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(parsed)) {
    if (typeof k === "string" && typeof v === "string" && v.trim()) {
      out[k] = v.trim();
    }
  }
  return out;
}

function saveStoredInlineConvoyMap(map: Record<string, string>): void {
  const entries = Object.entries(map);
  const trimmed =
    entries.length > MAX_STORED_INLINE_CONVOYS
      ? Object.fromEntries(entries.slice(entries.length - MAX_STORED_INLINE_CONVOYS))
      : map;
  writeStorageJSON(INLINE_CONVOY_STORAGE_KEY, trimmed);
}

const [inlineConvoyByKey, setInlineConvoyByKey] = createSignal<Record<string, string>>(
  loadStoredInlineConvoyMap()
);
const [spawnedPlansBySession, setSpawnedPlansBySession] = createSignal<
  Record<string, ConvoyPlan[]>
>({});
const MAX_CACHED_CONVOY_PLANS = 100;
const [convoyPlansByID, setConvoyPlansByID] = createSignal<Record<string, ConvoyPlan>>({});
const orchestrationRefreshTimers = new Map<string, ReturnType<typeof setTimeout>>();

function cacheConvoyPlan(plan: ConvoyPlan): void {
  const id = (plan?.id || "").trim();
  if (!id) return;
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
}

export function getCachedConvoyPlan(planID: string | null | undefined): ConvoyPlan | undefined {
  const id = (planID || "").trim();
  if (!id) return undefined;
  return convoyPlansByID()[id];
}

export function isConvoyPlanSettled(
  plan: Pick<ConvoyPlan, "status" | "finalizeStatus">
): boolean {
  const terminal =
    plan.status === "succeeded" ||
    plan.status === "failed" ||
    plan.status === "cancelled";
  return terminal && plan.finalizeStatus !== "pending";
}

export function handleOrchestrationUpdatedEvent(payload?: {
  planID?: string;
  parentSessionID?: string;
}): void {
  const id = (payload?.planID || "").trim();
  if (!id) return;
  const existingTimer = orchestrationRefreshTimers.get(id);
  if (existingTimer !== undefined) clearTimeout(existingTimer);
  const timer = setTimeout(() => {
    orchestrationRefreshTimers.delete(id);
    void apiFetchConvoyPlan(id)
      .then((plan) => {
        cacheConvoyPlan(plan);
        const owner = (plan.parentSessionID || payload?.parentSessionID || "").trim();
        if (owner) recordSessionConvoyPlan(owner, plan);
      })
      .catch(() => {});
  }, 150);
  orchestrationRefreshTimers.set(id, timer);
}

export function getBoundInlineConvoyPlanID(cardKey: string): string | undefined {
  return inlineConvoyByKey()[cardKey];
}

export function bindInlineConvoyPlan(cardKey: string, planID: string): void {
  const cleanKey = cardKey.trim();
  const cleanID = planID.trim();
  if (!cleanKey || !cleanID) return;
  setInlineConvoyByKey((prev) => {
    const next = { ...prev, [cleanKey]: cleanID };
    saveStoredInlineConvoyMap(next);
    return next;
  });
}

export function clearBoundInlineConvoyPlan(cardKey: string): void {
  const cleanKey = cardKey.trim();
  if (!cleanKey) return;
  setInlineConvoyByKey((prev) => {
    if (!(cleanKey in prev)) return prev;
    const next = { ...prev };
    delete next[cleanKey];
    saveStoredInlineConvoyMap(next);
    return next;
  });
}

export function recordSessionConvoyPlan(sessionID: string | null | undefined, plan: ConvoyPlan): void {
  cacheConvoyPlan(plan);
  const sid = (sessionID || plan.parentSessionID || "").trim();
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

export function isSubtaskPlanCodeBlockLang(lang?: string): boolean {
  const clean = (lang || "").trim().toLowerCase();
  return clean === "hoxi-subtasks" || clean === "hoxi-convoy" || clean === "subtasks-plan";
}

function sanitizeSubtaskID(value: string): string {
  return value
    .trim()
    .toLowerCase()
    .replace(/[^a-z0-9_-]+/g, "-")
    .replace(/-{2,}/g, "-")
    .replace(/^-+|-+$/g, "");
}

function hasDependencyCycle(tasks: ConvoyTaskSpec[]): boolean {
  const indegree = new Map<string, number>();
  const edges = new Map<string, string[]>();
  for (const t of tasks) {
    const deps = t.dependsOn ?? [];
    indegree.set(t.id, deps.length);
    for (const dep of deps) {
      const list = edges.get(dep) ?? [];
      list.push(t.id);
      edges.set(dep, list);
    }
  }
  const queue: string[] = [];
  for (const [id, deg] of indegree.entries()) {
    if (deg === 0) queue.push(id);
  }
  let visited = 0;
  while (queue.length > 0) {
    const id = queue.shift()!;
    visited++;
    for (const next of edges.get(id) ?? []) {
      const nextDeg = (indegree.get(next) ?? 0) - 1;
      indegree.set(next, nextDeg);
      if (nextDeg === 0) queue.push(next);
    }
  }
  return visited !== tasks.length;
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

  const idMap = new Map<string, string>();
  const usedIDs = new Set<string>();
  const normalizedTasks: Array<{
    id: string;
    title: string;
    prompt: string;
    agent?: string;
    directory?: string;
    targetPaths?: string[];
    rawDeps: string[];
  }> = [];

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
      ? item.targetPaths
          .filter((p): p is string => typeof p === "string")
          .map((p) => p.trim())
          .filter(Boolean)
          .slice(0, 64)
      : [];
    const rawID = typeof item.id === "string" ? item.id.trim() : "";
    let id = sanitizeSubtaskID(rawID) || `task-${i + 1}`;
    const base = id;
    for (let n = 2; usedIDs.has(id); n++) {
      id = `${base}-${n}`;
    }
    usedIDs.add(id);
    if (rawID) idMap.set(rawID, id);
    idMap.set(id, id);

    const rawDeps = Array.isArray(item.dependsOn)
      ? item.dependsOn.filter((d): d is string => typeof d === "string")
      : [];
    normalizedTasks.push({
      id,
      title,
      prompt,
      ...(agent ? { agent } : {}),
      ...(directory ? { directory } : {}),
      ...(targetPaths.length > 0 ? { targetPaths } : {}),
      rawDeps,
    });
  }

  if (normalizedTasks.length === 0) return null;

  const tasks: ConvoyTaskSpec[] = normalizedTasks.map((t) => {
    const seen = new Set<string>();
    const dependsOn: string[] = [];
    for (const rawDep of t.rawDeps) {
      const mapped = idMap.get(rawDep.trim());
      if (!mapped || mapped === t.id || seen.has(mapped)) continue;
      seen.add(mapped);
      dependsOn.push(mapped);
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

  if (hasDependencyCycle(tasks)) return null;

  const rawConcurrency = typeof obj.concurrency === "number" ? Math.trunc(obj.concurrency) : 3;
  const concurrency = Math.max(1, Math.min(8, rawConcurrency || 3));
  const title = typeof obj.title === "string" ? obj.title.trim() : "";
  const autoStart = obj.autoStart === true;

  return {
    title,
    concurrency,
    tasks,
    ...(autoStart ? { autoStart: true } : {}),
  };
}

export function resolveConvoyModelForSession(sessionID?: string | null): {
  providerID?: string;
  model?: string;
} {
  const sid = (sessionID || workspace.activeSessionID || "").trim();
  const raw =
    (sid && workspace.aiBySession[sid]?.model) ||
    workspace.selectedModel ||
    workspace.defaultAI.model;
  if (!raw) return {};
  const resolved = isOrchestratorModel(raw)
    ? peekOrchestratorConcreteModel(sid || null)
    : isAutoModel(raw)
      ? resolveAutoModelTarget(raw, { advance: false, sessionID: sid || undefined })
      : raw;
  if (!resolved || isAutoModel(resolved) || isOrchestratorModel(resolved)) return {};
  return {
    ...(resolved.providerID ? { providerID: resolved.providerID } : {}),
    ...(resolved.modelID ? { model: resolved.modelID } : {}),
  };
}

export function computeSubtaskPlanCardKey(
  plan: ParsedSubtaskPlan,
  sessionID?: string | null
): string {
  const sig = plan.tasks.map((t) => `${t.id}:${t.agent || ""}:${t.prompt.slice(0, 48)}`).join("|");
  return `${sessionID || "root"}::${plan.title}::${sig}`;
}

export function parseSubtasksCommand(text: string): SubtasksCommand | null {
  const trimmed = (text || "").trim();
  const match = trimmed.match(/^\/(subtasks|convoy|subtask)(?:\s+([\s\S]*))?$/i);
  if (!match) return null;
  const cmd = match[1].toLowerCase();
  const rest = (match[2] ?? "").trim();
  if (cmd === "subtask") {
    if (!rest) return { kind: "usage" };
    return { kind: "spawn", prompt: rest };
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
    '{"title":"Short plan title","concurrency":3,"tasks":[{"id":"task-1","title":"Short scannable task label (no paths or boilerplate)","prompt":"Self-contained instructions, file scope, constraints, and verification command","dependsOn":[]}]}',
    "```",
    "Rules:",
    "1. Use the fewest cohesive, self-contained subtasks needed (at most 6; keep it as 1 subtask if the work is small or tightly coupled rather than artificially splitting it). Each subtask runs in its own isolated Git worktree and cannot see the other subtasks' prompts.",
    "2. Put independent tasks in parallel (`dependsOn: []`); only add `dependsOn` when a task genuinely requires an earlier task's merged changes.",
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
  agent?: string | null
): Promise<ConvoyPlan> {
  const cleanPrompt = promptText.trim();
  if (!cleanPrompt) {
    throw new Error("Subtask prompt is required");
  }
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
    tasks: [{ id: "subtask-1", title, prompt: cleanPrompt, ...(cleanAgent ? { agent: cleanAgent } : {}) }],
  });
  recordSessionConvoyPlan(sid, created);
  return created;
}

export function draftConvoyPlan(request: ConvoyDraftRequest): Promise<ConvoyPlanRequest> {
  return apiDraftConvoyPlan(request);
}

export async function createConvoyPlan(request: ConvoyPlanRequest): Promise<ConvoyPlan> {
  const created = await apiCreateConvoyPlan(request);
  cacheConvoyPlan(created);
  if (request.parentSessionID) {
    recordSessionConvoyPlan(request.parentSessionID, created);
  }
  return created;
}

export function fetchConvoyPlans(directory: string): Promise<ConvoyPlan[]> {
  return apiFetchConvoyPlans(directory);
}

export function fetchConvoyPlansForSession(sessionID: string): Promise<ConvoyPlan[]> {
  return apiFetchConvoyPlansForSession(sessionID);
}

export async function fetchConvoyPlan(planID: string): Promise<ConvoyPlan> {
  const plan = await apiFetchConvoyPlan(planID);
  cacheConvoyPlan(plan);
  return plan;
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

// ---- Display helpers & bounded expansion state for subtask orchestration UI ----

// Matches common Chinese workspace-path prefixes such as
// "在仓库 /path/to/repo 中完成 " or "在附属工作区 /path 中" (escaped for check:i18n).
const REPO_PREFIX_ZH =
  /^(?:\u8bf7)?(?:\u5728)?(?:\u5f53\u524d)?(?:\u9644\u5c5e\u5de5\u4f5c\u533a|\u5b50\u5de5\u4f5c\u533a|\u5de5\u4f5c\u533a|\u5b50\u4ed3\u5e93|\u4ed3\u5e93|\u9879\u76ee\u76ee\u5f55|\u76ee\u5f55)\s*[`"'\u300c\u300e]?(?:\/[^\s`"'\u300d\u300f\uff0c\u3002,:\uff1a]+|~\/[^\s`"'\u300d\u300f\uff0c\u3002,:\uff1a]+|[A-Za-z]:\\[^\s`"'\u300d\u300f\uff0c\u3002,:\uff1a]+)[`"'\u300d\u300f]?\s*(?:\u4e2d|\u5185|\u4e0b|\u91cc)?\s*(?:\u5b8c\u6210|\u8fdb\u884c)?[:\uff1a\s]*/;

// Matches generic Chinese workspace prefixes without an explicit path ("在仓库中完成").
const REPO_GENERIC_PREFIX_ZH =
  /^(?:\u8bf7)?(?:\u5728)?(?:\u5f53\u524d)?(?:\u9644\u5c5e\u5de5\u4f5c\u533a|\u5b50\u5de5\u4f5c\u533a|\u5de5\u4f5c\u533a|\u4ed3\u5e93|\u9879\u76ee)\s*(?:\u4e2d|\u5185|\u4e0b|\u91cc)\s*(?:\u5b8c\u6210|\u8fdb\u884c)?[:\uff1a\s]*/;

const REPO_PREFIX_EN =
  /^(?:please\s+)?in\s+(?:the\s+)?(?:attached\s+workspace|workspace|repository|repo|directory)\s+[`"']?(?:\/[^\s`"',:;]+|~\/[^\s`"',:;]+|[A-Za-z]:\\[^\s`"',:;]+)[`"']?[,:;\s]+/i;

// Strips trailing reference parentheticals like "(see docs/...)" or "（参考 docs/...）".
const TRAILING_REF_PARENS =
  /\s*(?:\uff08\u53c2\u8003[^\uff09]{1,120}\uff09|\((?:see|ref\.?|reference)[^)]{1,120}\))\s*$/i;

function clipText(value: string, maxLen: number): string {
  const chars = Array.from(value);
  if (chars.length <= maxLen) return value;
  return `${chars.slice(0, Math.max(1, maxLen - 1)).join("").trimEnd()}…`;
}

/**
 * Derives a short, human-scannable title for a convoy task. Uses the explicit
 * `task.title` when present; otherwise extracts the core objective from the
 * first line of `task.prompt`, stripping repeated workspace-path boilerplate.
 */
export function formatConvoyTaskTitle(
  task: Pick<ConvoyTaskSpec, "id" | "title" | "prompt">,
  maxLen = 72
): string {
  const explicit = (task.title ?? "").replace(/\s+/g, " ").trim();
  if (explicit) return clipText(explicit, maxLen);

  const rawPrompt = (task.prompt ?? "").trim();
  if (!rawPrompt) return task.id || "";

  const firstLine =
    rawPrompt
      .split(/\r?\n/)
      .map((line) => line.trim())
      .find(Boolean) ?? rawPrompt;

  const withoutBullet = firstLine.replace(/^(?:#{1,6}\s+|[-*•]\s+|\d+[.)]\s+)/, "").trim();
  let cleaned = withoutBullet
    .replace(REPO_PREFIX_ZH, "")
    .replace(REPO_GENERIC_PREFIX_ZH, "")
    .replace(REPO_PREFIX_EN, "")
    .trim();

  // Keep only the first sentence when the line continues into boilerplate rules
  // (e.g. "。改动前务必阅读 AGENTS.md..." or ". Before editing...").
  const sentenceBreak = cleaned.search(/。|[.!?]\s+/);
  if (sentenceBreak >= 8) {
    cleaned = cleaned.slice(0, sentenceBreak).trim();
  }

  const withoutRef = cleaned.replace(TRAILING_REF_PARENS, "").trim();
  if (withoutRef.length >= 6) {
    cleaned = withoutRef;
  }

  cleaned = cleaned.replace(/[。；;:,，]+$/, "").replace(/\s+/g, " ").trim();
  const base = cleaned.length >= 2 ? cleaned : withoutBullet || firstLine;
  return clipText(base, maxLen);
}

const MONITOR_STATUS_ORDER: Record<ConvoyTaskStatus, number> = {
  running: 0,
  failed: 1,
  blocked: 2,
  queued: 3,
  succeeded: 4,
  cancelled: 5,
};

export function sortConvoyTasksForMonitor(tasks: readonly ConvoyTaskState[]): ConvoyTaskState[] {
  return tasks
    .map((task, index) => ({ task, index }))
    .sort((a, b) => {
      const diff =
        (MONITOR_STATUS_ORDER[a.task.status] ?? 9) -
        (MONITOR_STATUS_ORDER[b.task.status] ?? 9);
      return diff !== 0 ? diff : a.index - b.index;
    })
    .map((entry) => entry.task);
}

export interface ConvoyPlanCounts {
  total: number;
  running: number;
  queued: number;
  succeeded: number;
  failed: number;
  blocked: number;
  cancelled: number;
  attention: number;
}

export function summarizeConvoyPlanCounts(tasks: readonly ConvoyTaskState[]): ConvoyPlanCounts {
  let running = 0;
  let queued = 0;
  let succeeded = 0;
  let failed = 0;
  let blocked = 0;
  let cancelled = 0;
  for (const task of tasks) {
    switch (task.status) {
      case "running":
        running++;
        break;
      case "queued":
        queued++;
        break;
      case "succeeded":
        succeeded++;
        break;
      case "failed":
        failed++;
        break;
      case "blocked":
        blocked++;
        break;
      case "cancelled":
        cancelled++;
        break;
    }
  }
  return {
    total: tasks.length,
    running,
    queued,
    succeeded,
    failed,
    blocked,
    cancelled,
    attention: failed + blocked,
  };
}

export function formatConvoyElapsed(
  startedAt?: number,
  endedAt?: number,
  nowMs: number = Date.now()
): string {
  if (!startedAt || startedAt <= 0) return "";
  const end = endedAt && endedAt >= startedAt ? endedAt : Math.max(startedAt, nowMs);
  const totalSeconds = Math.max(0, Math.floor((end - startedAt) / 1000));
  if (totalSeconds < 60) return `${totalSeconds}s`;
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  if (hours > 0) {
    return `${hours}h ${String(minutes).padStart(2, "0")}m`;
  }
  return seconds > 0 ? `${minutes}m ${seconds}s` : `${minutes}m`;
}

const MAX_EXPANDED_SUBTASK_KEYS = 512;
const [expandedSubtaskKeys, setExpandedSubtaskKeys] = createSignal<ReadonlySet<string>>(new Set());

function writeBoundedExpandedKey(key: string, expanded: boolean): void {
  const clean = key.trim();
  if (!clean) return;
  setExpandedSubtaskKeys((prev) => {
    const has = prev.has(clean);
    if (has === expanded) return prev;
    const next = new Set(prev);
    if (expanded) {
      next.add(clean);
      while (next.size > MAX_EXPANDED_SUBTASK_KEYS) {
        const oldest = next.values().next().value;
        if (oldest === undefined) break;
        next.delete(oldest);
      }
    } else {
      next.delete(clean);
    }
    return next;
  });
}

export function isSubtaskRowExpanded(rowKey: string): boolean {
  return expandedSubtaskKeys().has(rowKey);
}

export function toggleSubtaskRowExpanded(rowKey: string): void {
  writeBoundedExpandedKey(rowKey, !expandedSubtaskKeys().has(rowKey));
}

export function setSubtaskRowsExpanded(rowKeys: readonly string[], expanded: boolean): void {
  if (rowKeys.length === 0) return;
  setExpandedSubtaskKeys((prev) => {
    const next = new Set(prev);
    for (const key of rowKeys) {
      const clean = key.trim();
      if (!clean) continue;
      if (expanded) {
        next.delete(clean);
        next.add(clean);
      } else {
        next.delete(clean);
      }
    }
    while (next.size > MAX_EXPANDED_SUBTASK_KEYS) {
      const oldest = next.values().next().value;
      if (oldest === undefined) break;
      next.delete(oldest);
    }
    return next;
  });
}
