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
import { formatConvoyTaskTitle } from "./orchestration-display";
import {
  computeLegacySubtaskPlanCardKey,
  doesConvoyPlanMatchSubtaskPlan,
  hasContradictingExplicitSubtaskScope,
  MAX_CONVOY_TARGET_PATHS,
  normalizeComparablePlansForRecovery,
  normalizeConvoyTargetPaths,
  parseSubtaskSpawnArgs,
  validateConvoyTaskSpecs,
  type ConvoyTaskSpecsValidationError,
  type ParsedSubtaskSpawnArgs,
  type SubtaskPlanComparable,
  type SubtaskSpawnScope,
} from "./orchestration-scope";
import { isOrchestratorModel, peekOrchestratorConcreteModel } from "./orchestrator-mode";
import { hasOlderSessionHistory } from "./session-history";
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
  validationError?: ConvoyTaskSpecsValidationError;
}

export type SubtasksCommand =
  | { kind: "propose"; goal: string }
  | { kind: "spawn"; prompt: string; directory?: string; targetPaths?: string[] }
  | { kind: "usage" }
  | { kind: "too-many-targets"; max: number };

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

const mountedInlineCardsByLegacyKey = new Map<string, Map<string, ParsedSubtaskPlan>>();

export function getBoundInlineConvoyPlanID(cardKey: string): string | undefined {
  return inlineConvoyByKey()[cardKey];
}

export function hasLegacyInlineConvoyBinding(legacyKey: string): boolean {
  const clean = legacyKey.trim();
  return Boolean(clean && inlineConvoyByKey()[clean]);
}

export function getLegacyInlineConvoyPlanID(
  legacyKey: string,
  currentCardKey?: string
): string | undefined {
  const cleanLegacy = legacyKey.trim();
  if (!cleanLegacy) return undefined;
  const map = inlineConvoyByKey();
  const planID = map[cleanLegacy];
  if (!planID) return undefined;
  const cleanCurrent = (currentCardKey || "").trim();
  for (const [k, v] of Object.entries(map)) {
    if (v === planID && k !== cleanLegacy && k !== cleanCurrent) return undefined;
  }
  return planID;
}

export function migrateLegacyInlineConvoyPlan(
  legacyKey: string,
  newCardKey: string,
  planID: string
): boolean {
  const cleanLegacy = legacyKey.trim();
  const cleanNew = newCardKey.trim();
  const cleanID = planID.trim();
  if (!cleanLegacy || !cleanNew || !cleanID) return false;
  let migrated = false;
  setInlineConvoyByKey((prev) => {
    if (prev[cleanNew] === cleanID) {
      migrated = true;
      if (!(cleanLegacy in prev) || cleanLegacy === cleanNew) return prev;
      const next = { ...prev };
      delete next[cleanLegacy];
      saveStoredInlineConvoyMap(next);
      return next;
    }
    if (prev[cleanLegacy] !== cleanID) return prev;
    for (const [k, v] of Object.entries(prev)) {
      if (v === cleanID && k !== cleanLegacy && k !== cleanNew) return prev;
    }
    const next = { ...prev, [cleanNew]: cleanID };
    if (cleanLegacy !== cleanNew) delete next[cleanLegacy];
    saveStoredInlineConvoyMap(next);
    migrated = true;
    return next;
  });
  return migrated;
}

export function retainMountedInlineSubtaskCard(
  cardKey: string,
  legacyKey: string,
  plan: ParsedSubtaskPlan
): () => void {
  const cleanCard = cardKey.trim();
  const cleanLegacy = legacyKey.trim();
  if (!cleanCard || !cleanLegacy) return () => {};
  let group = mountedInlineCardsByLegacyKey.get(cleanLegacy);
  if (!group) {
    group = new Map();
    mountedInlineCardsByLegacyKey.set(cleanLegacy, group);
  }
  group.set(cleanCard, plan);
  return () => {
    const active = mountedInlineCardsByLegacyKey.get(cleanLegacy);
    if (!active) return;
    active.delete(cleanCard);
    if (active.size === 0) mountedInlineCardsByLegacyKey.delete(cleanLegacy);
  };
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
      ? normalizeConvoyTargetPaths(
          item.targetPaths.filter((p): p is string => typeof p === "string")
        ).paths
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

  const validationError = validateConvoyTaskSpecs(tasks);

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

function extractSubtaskPlansFromMarkdown(text: string): ParsedSubtaskPlan[] {
  if (!text || (!text.includes("hoxi-subtasks") && !text.includes("hoxi-convoy") && !text.includes("subtasks-plan"))) {
    return [];
  }
  const out: ParsedSubtaskPlan[] = [];
  const fenceRe = /(?:^|\n)([`~]{3,})([^\n]*)\n([\s\S]*?)\n\1(?=\n|$)/g;
  for (const match of text.matchAll(fenceRe)) {
    const lang = (match[2] || "").trim().split(/\s+/)[0];
    if (!isSubtaskPlanCodeBlockLang(lang)) continue;
    const parsed = parseSubtaskPlanBlock(match[3] || "");
    if (parsed) out.push(parsed);
  }
  return out;
}

function extractSessionSubtaskPlans(sessionID?: string | null): ParsedSubtaskPlan[] {
  const sid = (sessionID || "").trim();
  if (!sid) return [];
  const out: ParsedSubtaskPlan[] = [];
  for (const turn of workspace.messagesBySession[sid] ?? []) {
    if (turn.info.role !== "assistant") continue;
    for (const part of turn.parts) {
      if (part.type === "text" && part.text) {
        out.push(...extractSubtaskPlansFromMarkdown(part.text));
      }
    }
  }
  return out;
}

export async function restoreInlineConvoyPlan(
  parsed: ParsedSubtaskPlan,
  sessionID: string | null | undefined,
  cardKey: string,
  legacyKey: string
): Promise<{ plan: ConvoyPlan; legacyKey?: string } | null> {
  const exactID = getBoundInlineConvoyPlanID(cardKey);
  if (exactID) {
    return { plan: await fetchConvoyPlan(exactID) };
  }
  const sid = (sessionID || "").trim();
  // Never guess or delete a legacy binding while older turns remain unloaded.
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  const legacyID = getLegacyInlineConvoyPlanID(legacyKey, cardKey);
  if (!legacyID) return null;
  const loaded = await fetchConvoyPlan(legacyID);
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  const planParent = (loaded.parentSessionID || "").trim();
  if (sid && planParent && planParent !== sid) return null;

  const sessionLegacyMatches = extractSessionSubtaskPlans(sid).filter(
    (candidate) => computeLegacySubtaskPlanCardKey(candidate, sid) === legacyKey
  );
  const mountedLegacyMatches = Array.from(
    mountedInlineCardsByLegacyKey.get(legacyKey.trim())?.values() ?? []
  );
  const planDir = loaded.directory || (sid ? sessionDirectory(sid) : "") || workspace.rootDir || "";
  const allComparable: SubtaskPlanComparable[] = [
    loaded,
    parsed,
    ...sessionLegacyMatches,
    ...mountedLegacyMatches,
  ];
  const { directory: effectiveDir, plans: normalized } =
    await normalizeComparablePlansForRecovery(planDir, allComparable);
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  const normLoaded = normalized[0];
  const normParsed = normalized[1];
  const normSessionMatches = normalized.slice(2, 2 + sessionLegacyMatches.length);
  const normMountedMatches = normalized.slice(2 + sessionLegacyMatches.length);

  if (hasContradictingExplicitSubtaskScope(normLoaded, normParsed, effectiveDir)) return null;

  const candidates = Math.max(normSessionMatches.length, normMountedMatches.length);
  if (candidates > 1) {
    if (!doesConvoyPlanMatchSubtaskPlan(normLoaded, normParsed, sid, effectiveDir)) return null;
    if (
      normSessionMatches.length > 1 &&
      normSessionMatches.filter((c) => doesConvoyPlanMatchSubtaskPlan(normLoaded, c, sid, effectiveDir)).length !== 1
    ) {
      return null;
    }
    if (
      normMountedMatches.length > 1 &&
      normMountedMatches.filter((c) => doesConvoyPlanMatchSubtaskPlan(normLoaded, c, sid, effectiveDir)).length !== 1
    ) {
      return null;
    }
  }
  return { plan: loaded, legacyKey };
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
