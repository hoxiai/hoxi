// web/src/store/task-overview.ts
// Unified task tree for the active session. Removing a row is a local display
// preference; it never modifies a convoy, a child session or a todo plan.
import { createSignal } from "solid-js";
import { createStore } from "solid-js/store";
import { extractVisibleAssistantText } from "./assistant-text";
import {
  fetchConvoyPlans,
  fetchConvoyPlansForSession,
  getSessionSpawnedConvoyPlans,
  isConvoyPlanEvicted,
  isConvoyPlanSettled,
  isMoreAdvancedConvoyPlan,
  type ConvoyPlan,
  type ConvoyTaskStatus,
} from "./orchestration";
import { formatConvoyTaskTitle } from "./orchestration-display";
import { isSessionBusy } from "./session-query";
import { resolveSessionDelegatedAgent } from "./subagent-config";
import {
  collectChildSubagentSessionIDs,
  projectSessionByID,
  resolveParentSessionID,
  resolveRootSessionID,
} from "./subagent-sessions";
import {
  collectTaskCycleTurns,
  findLatestTodoPart,
  normalizeTodoItems,
  type NormalizedTodoItem,
} from "./task-progress";
import { readStorageArray, workspace, writeStorageJSON, type MessageTurn } from "./workspace-state";

export type TaskNodeStatus = ConvoyTaskStatus | "pending";
export type TaskNodeKind = "convoy" | "subagent" | "todo";
export type TaskGroupID = "convoy" | "subagents" | "todos";

export interface TaskOverviewNode {
  id: string;
  kind: TaskNodeKind;
  title: string;
  status: TaskNodeStatus;
  /** Optional delegated agent/subagent profile ID (`@review`, `@explore`, etc.). */
  agent?: string;
  detail?: string;
  sessionID?: string;
  dependsOn?: string[];
  dismissalKey?: string;
  children: TaskOverviewNode[];
}

export interface TaskOverviewGroup {
  id: TaskGroupID;
  nodes: TaskOverviewNode[];
}

const TERMINAL_PLAN_STATUSES = new Set<ConvoyTaskStatus>(["succeeded", "failed", "cancelled"]);

export function isConvoyPlanTerminal(status: ConvoyTaskStatus): boolean {
  return TERMINAL_PLAN_STATUSES.has(status);
}

const DISMISSED_TASKS_KEY = "hoxi.task-overview.dismissed:v1";
const MAX_DISMISSED_TASKS = 2048;
const [dismissedTasks, setDismissedTasks] = createSignal<ReadonlySet<string>>(new Set(
  readStorageArray(DISMISSED_TASKS_KEY, (key): key is string => typeof key === "string")
    .slice(-MAX_DISMISSED_TASKS)
));

export function canDismissTaskOverviewNode(node: TaskOverviewNode): boolean {
  return Boolean(node.dismissalKey) && node.status !== "pending" && isConvoyPlanTerminal(node.status)
    && !isSessionBusy(node.sessionID ?? null);
}

export function dismissTaskOverviewNode(node: TaskOverviewNode): string | undefined {
  const key = node.dismissalKey;
  if (!key || !canDismissTaskOverviewNode(node)) return;
  saveDismissedTasks([...dismissedTasks(), key]);
  return key;
}

export function restoreTaskOverviewNode(key: string): void {
  saveDismissedTasks([...dismissedTasks()].filter((entry) => entry !== key));
}

function saveDismissedTasks(keys: string[]): void {
  const bounded = Array.from(new Set(keys)).slice(-MAX_DISMISSED_TASKS);
  setDismissedTasks(new Set(bounded));
  writeStorageJSON(DISMISSED_TASKS_KEY, bounded);
}

function isTaskOverviewNodeDismissed(node: TaskOverviewNode, dismissed: ReadonlySet<string>): boolean {
  return node.dismissalKey !== undefined && dismissed.has(node.dismissalKey) && canDismissTaskOverviewNode(node);
}

export function buildTaskOverview(plans: ConvoyPlan[]): TaskOverviewGroup[] {
  const activeSessionID = workspace.activeSessionID;
  if (!activeSessionID) {
    return [
      { id: "convoy", nodes: [] },
      { id: "subagents", nodes: [] },
      { id: "todos", nodes: [] },
    ];
  }
  const dismissed = dismissedTasks();
  const relatedSessions = new Set(collectAncestorSessionIDs(activeSessionID));
  const relevantPlans = plans
    .filter(
      (plan) =>
        !isConvoyPlanTerminal(plan.status) ||
        Boolean(plan.parentSessionID && relatedSessions.has(plan.parentSessionID)) ||
        plan.tasks.some((task) => Boolean(task.sessionID && relatedSessions.has(task.sessionID)))
    )
    .sort((a, b) => (b.updatedAt ?? 0) - (a.updatedAt ?? 0));
  const subagentRootID = resolveRootSessionID(activeSessionID) || activeSessionID;
  return [
    { id: "convoy", nodes: visibleConvoyNodes(relevantPlans, dismissed) },
    { id: "subagents", nodes: subagentNodes(subagentRootID, new Set([subagentRootID]), 0, dismissed) },
    { id: "todos", nodes: todoNodes(activeSessionID) },
  ];
}

/** The session itself followed by its parent chain (max depth 8, cycle-safe). */
export function collectAncestorSessionIDs(sessionID: string | null | undefined): string[] {
  const ids: string[] = [];
  const seen = new Set<string>();
  let current: string | null = sessionID ?? null;
  for (let depth = 0; depth < 8 && current; depth++) {
    if (seen.has(current)) break;
    seen.add(current);
    ids.push(current);
    current = resolveParentSessionID(current);
  }
  return ids;
}

function visibleConvoyNodes(plans: ConvoyPlan[], dismissed: ReadonlySet<string>): TaskOverviewNode[] {
  const nodes: TaskOverviewNode[] = [];
  for (const plan of plans) {
    const node = convoyPlanNode(plan);
    node.children = node.children.filter((child) => !isTaskOverviewNodeDismissed(child, dismissed));
    if (!node.children.length && plan.tasks.length && isConvoyPlanTerminal(plan.status)) continue;
    nodes.push(node);
    if (nodes.length === 5) break;
  }
  return nodes;
}

function convoyPlanNode(plan: ConvoyPlan): TaskOverviewNode {
  return {
    id: `convoy:${plan.id}`,
    kind: "convoy",
    title: plan.title,
    status: plan.status,
    children: plan.tasks.map((task) => {
      const taskAgent = task.agent?.trim() || resolveSessionDelegatedAgent(task.sessionID);
      return {
        id: `convoy:${plan.id}:${task.id}`,
        kind: "convoy",
        title: formatConvoyTaskTitle(task, 120),
        status: task.status,
        ...(taskAgent ? { agent: taskAgent } : {}),
        detail: task.id,
        sessionID: task.sessionID,
        // A retry starts a new attempt; do not apply the old attempt's dismissal.
        dismissalKey: JSON.stringify([plan.id, task.id, task.sessionID ?? "", task.endedAt ?? 0]),
        dependsOn: task.dependsOn,
        children: [],
      };
    }),
  };
}

function subagentNodes(
  parentID: string, seen: Set<string>, depth: number, dismissed: ReadonlySet<string>
): TaskOverviewNode[] {
  if (depth >= 8) return [];
  const nodes: TaskOverviewNode[] = [];
  for (const id of collectChildSubagentSessionIDs(parentID)) {
    if (seen.has(id)) continue;
    seen.add(id);
    const session = projectSessionByID(id);
    const agent = resolveSessionDelegatedAgent(id);
    const node: TaskOverviewNode = {
      id: `subagent:${id}`,
      kind: "subagent",
      title: session?.title?.trim() || id,
      status: subagentStatus(id),
      ...(agent ? { agent } : {}),
      detail: id,
      sessionID: id,
      dismissalKey: `subagent:${id}`,
      children: subagentNodes(id, seen, depth + 1, dismissed),
    };
    // Hide only the selected row; its descendants remain visible.
    if (isTaskOverviewNodeDismissed(node, dismissed)) nodes.push(...node.children);
    else nodes.push(node);
  }
  nodes.sort((a, b) => sessionCreatedAt(a.sessionID) - sessionCreatedAt(b.sessionID));
  return nodes;
}

// Interrupted sessions map to the same node status for subagents and todos.
function interruptedNodeStatus(sessionID: string): TaskNodeStatus | null {
  return workspace.interruptedBySession[sessionID] ? "cancelled" : null;
}

function lastAssistantTurn(turns: readonly MessageTurn[]): MessageTurn | undefined {
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "assistant") return turns[i];
  }
  return undefined;
}

function subagentStatus(sessionID: string): TaskNodeStatus {
  if (isSessionBusy(sessionID)) return "running";
  const interrupted = interruptedNodeStatus(sessionID);
  if (interrupted) return interrupted;
  const turns = workspace.messagesBySession[sessionID];
  // Transcript not loaded yet: no evidence of failure, keep the settled state.
  if (turns === undefined) return "succeeded";
  const last = lastAssistantTurn(turns);
  if (!last) return "pending";
  if (last.info.error || last.info.finish === "interrupted" || last.info.finish === "error") return "failed";
  if (last.info.finish === "aborted") return "cancelled";
  return "succeeded";
}

function sessionCreatedAt(sessionID?: string): number {
  if (!sessionID) return 0;
  return projectSessionByID(sessionID)?.time?.created ?? 0;
}

function todoNodes(sessionID: string): TaskOverviewNode[] {
  const latest = findLatestTodoPart(collectTaskCycleTurns(sessionID));
  if (!latest) return [];
  const items = normalizeTodoItems(
    latest.todos,
    isSessionBusy(sessionID),
    Boolean(workspace.interruptedBySession[sessionID])
  );
  return items.map((item, index) => ({
    id: `todo:${sessionID}:${latest.partID}:${index}`,
    kind: "todo",
    title: item.content,
    status: todoStatus(item.status, sessionID),
    children: [],
  }));
}

function todoStatus(status: NormalizedTodoItem["status"], sessionID: string): TaskNodeStatus {
  switch (status) {
    case "in_progress":
      return "running";
    case "completed":
      return "succeeded";
    case "cancelled":
      return "cancelled";
    case "failed":
      return "failed";
    case "interrupted":
      return interruptedNodeStatus(sessionID) ?? "blocked";
    default:
      return "pending";
  }
}

// ---- Plan loading, polling and row expansion for the Tasks inspector ----

const [loadedTaskOverviewPlans, setTaskOverviewPlans] = createSignal<ConvoyPlan[]>([]);
const [taskOverviewLoading, setTaskOverviewLoading] = createSignal(false);
const [taskOverviewFailed, setTaskOverviewFailed] = createSignal(false);
let taskOverviewRequestSeq = 0;
let taskOverviewScope = "";

export { taskOverviewFailed, taskOverviewLoading };

function mergeTaskOverviewPlans(lists: ConvoyPlan[][]): ConvoyPlan[] {
  const merged = new Map<string, ConvoyPlan>();
  for (const list of lists) {
    for (const plan of list) {
      const previous = merged.get(plan.id);
      if (!previous || isMoreAdvancedConvoyPlan(plan, previous)) merged.set(plan.id, plan);
    }
  }
  return [...merged.values()];
}

// A new or retried plan can arrive via SSE while the loaded list is idle.
// Use the same scoped view for the panel and its decision to resume polling.
export function taskOverviewPlans(sessionIDs: readonly string[] = []): ConvoyPlan[] {
  const loaded = loadedTaskOverviewPlans();
  const spawned = sessionIDs.flatMap(getSessionSpawnedConvoyPlans);
  const plans = spawned.length ? mergeTaskOverviewPlans([loaded, spawned]) : loaded;
  // A confirmed deletion takes precedence over an older in-flight list.
  return plans.filter((plan) => !isConvoyPlanEvicted(plan.id));
}

export interface TaskOverviewPlanFetchers {
  byDirectory: (directory: string) => Promise<ConvoyPlan[]>;
  bySession: (sessionID: string) => Promise<ConvoyPlan[]>;
}

const defaultPlanFetchers: TaskOverviewPlanFetchers = {
  byDirectory: fetchConvoyPlans,
  bySession: fetchConvoyPlansForSession,
};

/** Drops loaded plans and invalidates any in-flight request. */
export function resetTaskOverviewPlans(): void {
  taskOverviewRequestSeq++;
  taskOverviewScope = "";
  setTaskOverviewPlans([]);
  setTaskOverviewFailed(false);
  setTaskOverviewLoading(false);
}

/**
 * Loads convoy plans for a directory plus the active session ancestry and
 * merges them by plan ID. A request generation guard drops late responses,
 * and a scope change clears stale plans before the new ones arrive.
 */
export async function loadTaskOverviewPlans(
  directory: string,
  sessionIDs: readonly string[],
  fetchers: TaskOverviewPlanFetchers = defaultPlanFetchers
): Promise<void> {
  if (!directory && sessionIDs.length === 0) {
    resetTaskOverviewPlans();
    return;
  }
  const seq = ++taskOverviewRequestSeq;
  const scope = `${directory}|${sessionIDs.join(",")}`;
  if (scope !== taskOverviewScope) {
    taskOverviewScope = scope;
    setTaskOverviewPlans([]);
  }
  setTaskOverviewLoading(true);
  try {
    // A failed directory read must not release the polling guard while the
    // session reads from this round are still pending.
    const reads: Promise<ConvoyPlan[]>[] = [];
    if (directory) reads.push(fetchers.byDirectory(directory));
    for (const id of sessionIDs) reads.push(fetchers.bySession(id));
    const results = await Promise.allSettled(reads);
    if (seq !== taskOverviewRequestSeq) return;
    const failed = results.some((result) => result.status === "rejected");
    // Keep missing rows on partial failure until a complete snapshot can
    // confirm removal. Different sources can straddle the same plan's retry.
    const lists = failed ? [loadedTaskOverviewPlans()] : [];
    for (const result of results) {
      if (result.status === "fulfilled") lists.push(result.value);
    }
    setTaskOverviewPlans(mergeTaskOverviewPlans(lists));
    setTaskOverviewFailed(failed);
  } catch {
    if (seq === taskOverviewRequestSeq) setTaskOverviewFailed(true);
  } finally {
    if (seq === taskOverviewRequestSeq) setTaskOverviewLoading(false);
  }
}

export const TASK_OVERVIEW_POLL_MS = 2500;

/** Polls while any loaded plan is still active or pending finalization. Returns the stop function. */
export function startTaskOverviewPolling(directory: string, sessionIDs: readonly string[]): () => void {
  const isHidden = () => typeof document !== "undefined" && document.hidden;
  const pollIfActive = () => {
    if (isHidden() || taskOverviewLoading()) return;
    if (!taskOverviewPlans(sessionIDs).some((plan) => !isConvoyPlanSettled(plan))) return;
    void loadTaskOverviewPlans(directory, sessionIDs);
  };
  const timer = setInterval(pollIfActive, TASK_OVERVIEW_POLL_MS);
  if (typeof document !== "undefined") {
    document.addEventListener("visibilitychange", pollIfActive);
  }
  return () => {
    clearInterval(timer);
    if (typeof document !== "undefined") {
      document.removeEventListener("visibilitychange", pollIfActive);
    }
  };
}

// Row expansion is keyed by node ID in a bounded LRU store so rebuilding nodes
// on every stream flush never resets expanded rows and deleted/evicted sessions
// never accumulate unbounded state.
const MAX_TASK_NODE_EXPANSIONS = 512;
const taskNodeExpansionOrder: string[] = [];
const [taskNodeExpansion, setTaskNodeExpansion] = createStore<Record<string, boolean | undefined>>({});

const EXEC_TODO_TOOLS = new Set([
  "todowrite",
  "todoread",
  "todo_write",
  "write_todos",
  "update_steps",
  "update_plan",
  "taskcreate",
  "taskupdate",
  "tasklist",
]);

export interface TaskSessionExecutionSummary {
  loaded: boolean;
  stepCount: number;
  hasReasoning: boolean;
  latestReply: string;
  errorMessage: string;
}

function extractAssistantErrorMessage(error: unknown): string {
  if (!error) return "";
  if (typeof error === "string") return error.trim();
  if (typeof error === "object") {
    const rec = error as { data?: { message?: unknown }; message?: unknown; name?: unknown };
    if (typeof rec.data?.message === "string" && rec.data.message.trim()) {
      return rec.data.message.trim();
    }
    if (typeof rec.message === "string" && rec.message.trim()) {
      return rec.message.trim();
    }
    if (typeof rec.name === "string" && rec.name.trim()) {
      return rec.name.trim();
    }
  }
  return "";
}

/** Summarizes a subtask session's transcript for inline execution preview. */
export function summarizeTaskSessionExecution(
  turns: readonly MessageTurn[] | undefined
): TaskSessionExecutionSummary {
  if (turns === undefined) {
    return { loaded: false, stepCount: 0, hasReasoning: false, latestReply: "", errorMessage: "" };
  }
  let stepCount = 0;
  let hasReasoning = false;
  for (const turn of turns) {
    for (const part of turn.parts ?? []) {
      if (part.type === "tool") {
        if (!EXEC_TODO_TOOLS.has((part.tool || "").toLowerCase())) stepCount++;
      } else if (part.type === "reasoning" && (part.text || "").trim()) {
        hasReasoning = true;
      }
    }
  }

  let latestReply = "";
  for (let i = turns.length - 1; i >= 0; i--) {
    const turn = turns[i];
    if (turn.info.role !== "assistant") continue;
    const chunks: string[] = [];
    for (const part of turn.parts ?? []) {
      if (part.type === "text") {
        const visible = extractVisibleAssistantText(part.text).trim();
        if (visible) chunks.push(visible);
      }
    }
    if (chunks.length > 0) {
      latestReply = chunks.join("\n\n");
      break;
    }
  }

  const lastAssistant = lastAssistantTurn(turns);
  const errorMessage = extractAssistantErrorMessage(lastAssistant?.info.error);

  return {
    loaded: true,
    stepCount,
    hasReasoning,
    latestReply,
    errorMessage,
  };
}

export function isTaskNodeExpanded(
  nodeID: string,
  depth: number,
  defaultExpanded = depth === 0
): boolean {
  return taskNodeExpansion[nodeID] ?? defaultExpanded;
}

export function toggleTaskNodeExpanded(
  nodeID: string,
  depth: number,
  defaultExpanded = depth === 0
): void {
  const next = !isTaskNodeExpanded(nodeID, depth, defaultExpanded);
  const existingIdx = taskNodeExpansionOrder.indexOf(nodeID);
  if (existingIdx >= 0) taskNodeExpansionOrder.splice(existingIdx, 1);
  taskNodeExpansionOrder.push(nodeID);
  setTaskNodeExpansion(nodeID, next);
  while (taskNodeExpansionOrder.length > MAX_TASK_NODE_EXPANSIONS) {
    const oldest = taskNodeExpansionOrder.shift();
    if (oldest !== undefined) setTaskNodeExpansion(oldest, undefined);
  }
}

export function forgetSessionTaskOverview(sessionIDs: readonly string[]): void {
  if (sessionIDs.length === 0) return;
  const targets = new Set(sessionIDs);
  const remainingDismissed: string[] = [];
  let dismissedChanged = false;
  for (const key of dismissedTasks()) {
    if (key.startsWith("subagent:") && targets.has(key.slice(9))) {
      dismissedChanged = true;
      continue;
    }
    remainingDismissed.push(key);
  }
  if (dismissedChanged) saveDismissedTasks(remainingDismissed);
  if (taskNodeExpansionOrder.length === 0) return;
  for (let i = taskNodeExpansionOrder.length - 1; i >= 0; i--) {
    const key = taskNodeExpansionOrder[i];
    if (key.startsWith("todo:")) {
      const rest = key.slice(5);
      const sep = rest.indexOf(":");
      const sid = sep >= 0 ? rest.slice(0, sep) : rest;
      if (targets.has(sid)) {
        taskNodeExpansionOrder.splice(i, 1);
        setTaskNodeExpansion(key, undefined);
      }
    } else if (key.startsWith("subagent:") && targets.has(key.slice(9))) {
      taskNodeExpansionOrder.splice(i, 1);
      setTaskNodeExpansion(key, undefined);
    }
  }
}
