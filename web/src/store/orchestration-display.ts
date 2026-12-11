// web/src/store/orchestration-display.ts
import { createSignal } from "solid-js";
import type {
  ConvoyTaskSpec,
  ConvoyTaskState,
  ConvoyTaskStatus,
} from "../services/orchestration-api";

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

export interface ConvoyMonitorGroups {
  compactAll: boolean;
  allSortedIDs: string[];
  primaryIDs: string[];
  queuedIDs: string[];
  doneIDs: string[];
  cancelledIDs: string[];
}

export function partitionConvoyTasksForMonitor(
  plan: { status: ConvoyTaskStatus; tasks: readonly ConvoyTaskState[] } | null | undefined,
  largePlanThreshold = 5
): ConvoyMonitorGroups {
  if (!plan) {
    return {
      compactAll: false,
      allSortedIDs: [],
      primaryIDs: [],
      queuedIDs: [],
      doneIDs: [],
      cancelledIDs: [],
    };
  }
  const allSorted = sortConvoyTasksForMonitor(plan.tasks);
  const terminal =
    plan.status === "succeeded" || plan.status === "failed" || plan.status === "cancelled";
  const primaryIDs = allSorted
    .filter((item) => item.status === "running" || item.status === "failed" || item.status === "blocked")
    .map((item) => item.id);
  const queuedIDs = allSorted.filter((item) => item.status === "queued").map((item) => item.id);
  const doneIDs = allSorted.filter((item) => item.status === "succeeded").map((item) => item.id);
  const cancelledIDs = allSorted.filter((item) => item.status === "cancelled").map((item) => item.id);
  const compactAll =
    allSorted.length <= largePlanThreshold || (terminal && primaryIDs.length === 0);
  return {
    compactAll,
    allSortedIDs: allSorted.map((item) => item.id),
    primaryIDs,
    queuedIDs,
    doneIDs,
    cancelledIDs,
  };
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
