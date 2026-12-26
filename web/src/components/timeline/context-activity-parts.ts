// web/src/components/timeline/context-activity-parts.ts
import type { MessagePart, ToolPart } from "../../services/sse-types";
import {
  extractVisibleAssistantText,
  isSessionBusy,
  isSubagentToolInterrupted,
  isTodoReadOrWriteTool,
  type MessageTurn,
  splitInlineThinking,
  type InlineThinkingSplit,
} from "../../store/workspace";
import {
  extractExitCode,
  extractTargetFile,
  isAgentReportTool,
  isEditingTool,
  isShellTool,
  isTaskTool,
} from "./tool-card-helpers";
import { resolveAgentReportView } from "./agent-report-display";
import { resolveToolFileDiagnostics } from "./tool-card-state";

export { extractVisibleAssistantText, splitInlineThinking, type InlineThinkingSplit };

const NON_WHITESPACE_RE = /\S/;

type TextPartWithTime = Extract<MessagePart, { type: "text" }> & {
  time?: { start: number; end?: number };
};
type ReasoningPart = Extract<MessagePart, { type: "reasoning" }>;

interface InlinePartWrappers {
  reasoning: ReasoningPart;
  visibleText: TextPartWithTime;
}

const inlinePartWrapperCache = new WeakMap<object, InlinePartWrappers>();

function getInlinePartWrappers(part: TextPartWithTime): InlinePartWrappers {
  let cached = inlinePartWrapperCache.get(part);
  if (cached) return cached;

  const resolveTime = (forceCompleted: boolean): { start: number; end?: number } => {
    const rawTime = part.time;
    const start = rawTime?.start ?? 0;
    if (rawTime?.end != null) {
      return { start, end: rawTime.end };
    }
    const split = splitInlineThinking(part.text);
    if (forceCompleted || !split.isUnclosedThinking) {
      return { start, end: start || 1 };
    }
    return { start };
  };

  // Single unified reasoning wrapper per underlying text part so transitioning
  // from pure `<think>...` to `<think>...</think>answer` preserves the exact
  // same object reference across `<For>` and `stabilizeTurnRenderItems`.
  const reasoning: ReasoningPart = {
    get id() {
      const split = splitInlineThinking(part.text);
      return NON_WHITESPACE_RE.test(split.visibleText) ? `${part.id}#thinking` : part.id;
    },
    get sessionID() {
      return part.sessionID;
    },
    get messageID() {
      return part.messageID;
    },
    type: "reasoning",
    get text() {
      return splitInlineThinking(part.text).thinkingText;
    },
    get time() {
      const split = splitInlineThinking(part.text);
      return resolveTime(NON_WHITESPACE_RE.test(split.visibleText));
    },
  };

  const visibleText: TextPartWithTime = {
    get id() {
      return part.id;
    },
    get sessionID() {
      return part.sessionID;
    },
    get messageID() {
      return part.messageID;
    },
    type: "text",
    get text() {
      return splitInlineThinking(part.text).visibleText;
    },
    get metadata() {
      return part.metadata;
    },
    get time() {
      return part.time;
    },
  };

  cached = { reasoning, visibleText };
  inlinePartWrapperCache.set(part, cached);
  return cached;
}

/**
 * Expands assistant `text` parts that start with `<think>` / `<thinking>` into
 * normalized `reasoning` + visible `text` parts while preserving stable wrapper
 * references per underlying part for `stabilizeTurnRenderItems`.
 */
export function expandInlineThinkingParts(parts: MessagePart[]): MessagePart[] {
  let changed = false;
  const out: MessagePart[] = [];
  for (const part of parts) {
    if (part.type !== "text") {
      out.push(part);
      continue;
    }
    const split = splitInlineThinking(part.text);
    if (!split.hasLeadingThinking) {
      out.push(part);
      continue;
    }
    changed = true;
    const wrappers = getInlinePartWrappers(part as TextPartWithTime);
    const hasVisible = split.visibleText.trim().length > 0;
    const hasThinking = split.thinkingText.trim().length > 0 || split.isUnclosedThinking;
    if (!hasVisible) {
      if (hasThinking) out.push(wrappers.reasoning);
      continue;
    }
    if (split.thinkingText.trim().length > 0) {
      out.push(wrappers.reasoning);
    }
    out.push(wrappers.visibleText);
  }
  return changed ? out : parts;
}

export function isTodoToolPart(part: MessagePart): boolean {
  if (part.type !== "tool") return false;
  return isTodoReadOrWriteTool(part.tool);
}

export function isVisibleTextPart(
  part: MessagePart
): part is Extract<MessagePart, { type: "text" }> {
  return part.type === "text" && NON_WHITESPACE_RE.test(extractVisibleAssistantText(part.text));
}

export function isVisibleFilePart(
  part: MessagePart
): part is Extract<MessagePart, { type: "file" }> {
  return part.type === "file" && Boolean(part.url?.trim());
}

export function isContextToolPart(
  part: MessagePart
): part is Extract<MessagePart, { type: "tool" }> {
  if (part.type !== "tool") return false;
  if (part.state.status === "error") return false;
  const t = part.tool.toLowerCase();
  return (
    t === "read" ||
    t.endsWith("_read") ||
    t === "grep" ||
    t === "glob" ||
    t === "list" ||
    t === "ls"
  );
}

export function isWorkPart(part: MessagePart): boolean {
  if (part.type === "reasoning") {
    return part.time?.end == null || Boolean(part.text && NON_WHITESPACE_RE.test(part.text));
  }
  if (part.type === "text") {
    const split = splitInlineThinking(part.text);
    return (
      split.hasLeadingThinking &&
      !NON_WHITESPACE_RE.test(split.visibleText) &&
      (split.isUnclosedThinking || NON_WHITESPACE_RE.test(split.thinkingText))
    );
  }
  return part.type === "tool";
}

export function isRenderableAssistantPart(part: MessagePart): boolean {
  return isWorkPart(part) || isVisibleTextPart(part) || isVisibleFilePart(part);
}

export const isExplorationPart = isWorkPart;

// Look only at the current tail. Count separate, sequential calls, never a
// parallel batch, partial output, a user stop, or a previous task's errors.
export function repeatedToolFailure(turns: readonly MessageTurn[], sid: string): ToolPart | undefined {
  const calls = new Set<string>();
  let latest: ToolPart | undefined;
  let nextStart = Infinity;
  let budget = 24;
  for (let i = turns.length - 1; i >= 0 && budget > 0; i--) {
    const turn = turns[i];
    if (turn.info.role !== "assistant" || turn.info.sessionID !== sid || turn.info.error) return;
    for (let j = turn.parts.length - 1; j >= 0 && budget-- > 0; j--) {
      const part = turn.parts[j];
      if (part.type === "text" || part.type === "file") return;
      if (part.type !== "tool") continue;
      const state = part.state;
      if (part.sessionID !== sid || !part.callID || calls.has(part.callID) || state.metadata?.stoppedByUser ||
          (state.status !== "error" && state.status !== "completed") || !state.time?.start ||
          !state.time.end || state.time.end > nextStart || state.time.start > state.time.end) return;
      latest ??= part;
      const prev = latest.state;
      if (part.tool !== latest.tool || state.status !== prev.status) return;
      if (state.status === "error") {
        if (prev.status !== "error" || !state.error?.trim() || state.error !== prev.error) return;
      } else {
        const exit = extractExitCode(state);
        if (!isShellTool(part.tool) || !exit || exit === 130 || exit !== extractExitCode(prev) ||
            typeof state.input?.command !== "string" || !state.input.command.trim() ||
            state.input.command !== prev.input.command || state.input.workdir !== prev.input.workdir ||
            state.input.cwd !== prev.input.cwd || state.input.directory !== prev.input.directory) return;
      }
      calls.add(part.callID);
      if (calls.size === 3) return latest;
      nextStart = state.time.start;
    }
  }
}

export function isAttentionToolPart(part: MessagePart): part is ToolPart {
  if (part.type !== "tool" || isTodoToolPart(part)) return false;
  if (part.state.status === "error") return true;
  if (
    !isTaskTool(part.tool) &&
    (part.state.status === "pending" || part.state.status === "running") &&
    !isSessionBusy(part.sessionID)
  ) {
    return true;
  }
  if (isShellTool(part.tool) && part.state.status === "completed") {
    const code = extractExitCode(part.state);
    if (code !== undefined && code !== 0) return true;
  }
  if (isEditingTool(part.tool) && part.state.status === "completed") {
    const file = extractTargetFile(part) || "";
    const diags = resolveToolFileDiagnostics(part, true, file);
    if (diags.some((d) => !d.severity || d.severity === 1)) return true;
  }
  if (isTaskTool(part.tool) && isSubagentToolInterrupted(part, part.sessionID)) {
    return true;
  }
  if (isAgentReportTool(part.tool) && resolveAgentReportView(part).isFailure) {
    return true;
  }
  return false;
}
