// web/src/store/task-progress.ts
// Todo extraction and normalization shared by the timeline progress card and
// the unified task overview.
import type { MessagePart } from "../services/sse-types";
import { workspace, type MessageTurn } from "./workspace-state";

export type CanonicalTodoStatus =
  | "pending"
  | "in_progress"
  | "completed"
  | "cancelled"
  | "failed";

export interface RawTodoItem {
  id?: string;
  content: string;
  status: CanonicalTodoStatus | string;
}

export interface NormalizedTodoItem {
  id?: string;
  content: string;
  status: "pending" | "in_progress" | "completed" | "interrupted" | "cancelled" | "failed";
}

const TODO_WRITE_TOOLS = new Set([
  "todowrite",
  "todo_write",
  "write_todos",
  "update_steps",
  "update_plan",
]);

export function isTodoWriteTool(tool?: string): boolean {
  return TODO_WRITE_TOOLS.has((tool ?? "").trim().toLowerCase());
}

export function isTodoReadOrWriteTool(tool?: string): boolean {
  const lower = (tool ?? "").trim().toLowerCase();
  return lower === "todoread" || TODO_WRITE_TOOLS.has(lower);
}

export function normalizeTodoStatus(raw?: string): CanonicalTodoStatus {
  switch ((raw ?? "").trim().toLowerCase()) {
    case "completed":
    case "done":
      return "completed";
    case "in_progress":
    case "in-progress":
    case "running":
      return "in_progress";
    case "cancelled":
    case "canceled":
    case "skipped":
      return "cancelled";
    case "failed":
    case "error":
      return "failed";
    default:
      return "pending";
  }
}

function parseTodoCandidates(candidate: unknown): RawTodoItem[] {
  let raw = candidate;
  if (typeof raw === "string") {
    try {
      raw = JSON.parse(raw);
    } catch {
      return [];
    }
  }
  if (!Array.isArray(raw)) return [];
  const items: RawTodoItem[] = [];
  for (const entry of raw) {
    if (!entry || typeof entry !== "object") continue;
    const rec = entry as Record<string, unknown>;
    const rawContent =
      rec.content ?? rec.title ?? rec.step ?? rec.description ?? rec.text;
    if (typeof rawContent !== "string" || !rawContent.trim()) continue;
    const rawStatus =
      typeof rec.status === "string"
        ? rec.status
        : typeof rec.state === "string"
          ? rec.state
          : "";
    const item: RawTodoItem = {
      content: rawContent.trim(),
      status: normalizeTodoStatus(rawStatus),
    };
    if (typeof rec.id === "string" && rec.id.trim()) {
      item.id = rec.id.trim();
    }
    items.push(item);
  }
  return items;
}

export function extractTodoItemsFromPart(part: MessagePart): RawTodoItem[] {
  if (part.type !== "tool") return [];
  const state = part.state;
  const input = (state.input ?? {}) as Record<string, unknown>;
  const meta =
    state.status !== "pending"
      ? (state.metadata as Record<string, unknown> | undefined)
      : undefined;
  for (const candidate of [
    meta?.todos,
    input.todos,
    input.steps,
    input.plan,
    input.items,
  ]) {
    const parsed = parseTodoCandidates(candidate);
    if (parsed.length > 0) return parsed;
  }
  return [];
}

/**
 * Collects turns belonging to the latest user task cycle in `sessionID`.
 * Does not leak turns from older, unrelated conversation cycles.
 */
export function collectTaskCycleTurns(sessionID: string | null): MessageTurn[] {
  if (!sessionID) return [];
  const turns = workspace.messagesBySession[sessionID] ?? [];
  if (turns.length === 0) return [];

  return turns.slice(Math.max(0, findTaskCycleStart(turns)));
}

/** Explicit continuations stay in the task that owns the original user prompt. */
export function findTaskCycleStart(turns: readonly MessageTurn[]): number {
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "user" && !turns[i].info.continueTask) {
      return i;
    }
  }
  return -1;
}

/** Finds the latest checklist tool call strictly within the current task cycle turns. */
export function findLatestTodoPart(
  cycleTurns: MessageTurn[]
): { partID: string; todos: RawTodoItem[] } | undefined {
  for (let i = cycleTurns.length - 1; i >= 0; i--) {
    const parts = cycleTurns[i].parts ?? [];
    for (let j = parts.length - 1; j >= 0; j--) {
      const part = parts[j];
      if (part.type === "tool" && isTodoWriteTool(part.tool)) {
        const todos = extractTodoItemsFromPart(part);
        if (todos.length > 0) {
          return { partID: part.id, todos };
        }
      }
    }
  }
  return undefined;
}

export function findLatestTodoContext(cycleTurns: MessageTurn[]): RawTodoItem[] {
  return findLatestTodoPart(cycleTurns)?.todos ?? [];
}

export function normalizeTodoItems(
  raw: RawTodoItem[],
  alive: boolean,
  interrupted: boolean
): NormalizedTodoItem[] {
  if (raw.length === 0) return [];
  return raw.map((item) => {
    const st = normalizeTodoStatus(item.status);
    if (st === "completed") return { ...item, status: "completed" };
    if (st === "cancelled") return { ...item, status: "cancelled" };
    if (st === "failed") return { ...item, status: "failed" };
    if (!alive && interrupted) {
      return {
        ...item,
        status: st === "in_progress" ? "interrupted" : "pending",
      };
    }
    // A finished session keeps the statuses the model actually recorded; items it never
    // marked done are not promoted to completed.
    return {
      ...item,
      status: st === "in_progress" ? "in_progress" : "pending",
    };
  });
}

/** ID of the latest user turn in `turns`, or null when there is none. */
export function findLatestUserTurnID(turns: readonly MessageTurn[]): string | null {
  for (let i = turns.length - 1; i >= 0; i--) {
    if (turns[i].info.role === "user") return turns[i].info.id;
  }
  return null;
}

/**
 * Revert/fork are task controls, not message metadata: completed exchanges
 * keep only time + copy, while the in-flight, interrupted, or failed exchange
 * keeps them. `index` is the position of the user turn within `turns`.
 */
export function isUserTurnTaskActive(
  turns: readonly MessageTurn[],
  index: number,
  state: { busy: boolean; interrupted: boolean; latestUserTurnID?: string | null }
): boolean {
  const turn = turns[index];
  if (!turn) return false;
  const latestID = state.latestUserTurnID !== undefined ? state.latestUserTurnID : findLatestUserTurnID(turns);
  if (turn.info.id !== latestID) return false;
  if (state.busy || state.interrupted) return true;
  let lastAssistant: MessageTurn | undefined;
  for (let i = index + 1; i < turns.length && turns[i].info.role === "assistant"; i++) {
    lastAssistant = turns[i];
  }
  // A stopped turn is still completed server-side, so its persisted finish
  // reason must keep the controls available after a reload.
  if (!lastAssistant || lastAssistant.info.error || lastAssistant.info.finish === "aborted") {
    return true;
  }
  return !lastAssistant.info.time?.completed;
}
