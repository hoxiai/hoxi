// web/src/components/timeline/ToolOutputView.tsx
// Renders generic tool outputs cleanly: structured JsonTreeView for JSON objects/arrays,
// or clickable workspace `path:line` links for plain-text search/diagnostic output.
// Also provides a concise error badge extractor for collapsed failed ToolCard rows.
import { createMemo, createSignal, For, Show } from "solid-js";
import { Code2, LayoutGrid } from "lucide-solid";
import type { MessagePart } from "../../services/sse-types";
import { t } from "../../i18n";
import {
  getFullToolOutput,
  isTesterPortalMode,
  openFileInInspector,
  type StructuredRichViewSpec,
} from "../../store/workspace";
import { parseShellOutputRuns } from "./ansi-output";
import JsonTreeView, { tryParseStructuredJson } from "./JsonTreeView";
import StructuredRichView from "./StructuredRichView";
import { processCarriageReturns } from "./terminal-output-text";
import { isAgentReportTool, isShellTool } from "./tool-taxonomy";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

const MAX_LINKIFY_CHARS = 32 * 1024;
const FOLD_OUTPUT_CHARS = 8 * 1024;
const FOLD_OUTPUT_LINES = 120;
const TOOL_ERROR_PREFIX_RE = /^(?:tool call denied by pre-tool hook|pre-tool hook denied|error|failed)\s*:\s*/i;

function foldLargeOutputText(text: string): { text: string; folded: boolean } {
  if (text.length <= FOLD_OUTPUT_CHARS) {
    let lines = 0;
    let cutIdx = -1;
    for (let i = 0; i < text.length; i++) {
      if (text.charCodeAt(i) === 10) {
        lines++;
        if (lines >= FOLD_OUTPUT_LINES) {
          cutIdx = i;
          break;
        }
      }
    }
    if (cutIdx < 0) return { text, folded: false };
    return { text: text.slice(0, cutIdx) + "\n…", folded: true };
  }
  const head = text.slice(0, FOLD_OUTPUT_CHARS);
  let lines = 0;
  for (let i = 0; i < head.length; i++) {
    if (head.charCodeAt(i) === 10) {
      lines++;
      if (lines >= FOLD_OUTPUT_LINES) {
        return { text: head.slice(0, i) + "\n…", folded: true };
      }
    }
  }
  return { text: head + "\n…", folded: true };
}

export function extractToolErrorText(part: ToolPart): string {
  if (part.state.status !== "error") return "";
  return processCarriageReturns(String(part.state.error || "")).trim();
}

// Only surface a compiler location, never arbitrary log text or a suspected cause.
// Limit work on collapsed cards even when the command produced megabytes of output.
export function firstShellDiagnostic(part: ToolPart): string {
  const state = part.state;
  if (!isShellTool(part.tool) || (state.status !== "error" && state.status !== "completed")) return "";
  const sources = [state.status === "error" ? state.error : state.output, state.metadata?.stderr, state.metadata?.output];
  for (const source of sources) {
    if (typeof source !== "string") continue;
    const text = processCarriageReturns(source.slice(0, 8192));
    const ts = /^\s*(?:[^\s]+[\\/])?([\w.+-]+\.(?:[cm]?[jt]sx?|vue|svelte))(?:\((\d+),\d+\)|:(\d+):\d+)\s*[:-]\s*error (TS\d+):/m.exec(text);
    if (ts) return `${ts[1]}:${ts[2] || ts[3]} · ${ts[4]}`;
    const go = /^\s*(?:[^\s]+[\\/])?([\w.+-]+\.go):(\d+):\d+:\s+\S/m.exec(text);
    if (go) return `${go[1]}:${go[2]}`;
  }
  return "";
}

/**
 * Extracts a short, single-line failure summary (`exit 1` or concise error head)
 * for collapsed failed ToolCard headers so errors are scannable without expanding.
 */
export function extractToolErrorBadge(part: ToolPart, exitCode?: number): string {
  if (part.state.status !== "error") return "";
  if (typeof exitCode === "number" && exitCode !== 0) {
    return `exit ${exitCode}`;
  }
  const raw = extractToolErrorText(part);
  if (!raw) return "";
  const firstLine =
    raw
      .split("\n")
      .map((line) => line.trim())
      .find((line) => line.length > 0) ?? "";
  if (!firstLine) return "";
  let compact = firstLine;
  for (let i = 0; i < 3; i++) {
    const next = compact.replace(TOOL_ERROR_PREFIX_RE, "").trim();
    if (!next || next === compact) break;
    compact = next;
  }
  return compact.length > 44 ? `${compact.slice(0, 43)}…` : compact;
}

/**
 * Resolves the collapsed header failure badge for a ToolCard, surfacing both
 * explicit tool errors and completed shell commands that exited non-zero.
 */
export function resolveCollapsedToolErrorBadge(
  part: ToolPart,
  exitCode?: number,
  stoppedByUser = false
): string {
  if (stoppedByUser) return "";
  if (part.state.status === "error") {
    return extractToolErrorBadge(part, exitCode);
  }
  if (
    part.state.status === "completed" &&
    (isShellTool(part.tool) || isAgentReportTool(part.tool)) &&
    typeof exitCode === "number" &&
    exitCode !== 0
  ) {
    return `exit ${exitCode}`;
  }
  return "";
}

export function ToolErrorBlock(props: { error?: string }) {
  const text = createMemo(() => processCarriageReturns(String(props.error || "")).trim());
  return (
    <Show when={text().length > 0}>
      <div>
        <div class="text-[11px] font-medium text-[var(--danger-text)] mb-1">
          {t("toolCard.error")}
        </div>
        <pre class="text-[12px] font-mono bg-[var(--danger-surface)] border border-[var(--danger-border)] p-2.5 rounded-lg overflow-x-auto text-[var(--danger-text)] whitespace-pre-wrap break-words selectable-text">
          {text()}
        </pre>
      </div>
    </Show>
  );
}

export function resolveTruncatedOutputChars(
  partID?: string,
  metadata?: Record<string, unknown>,
  explicitTruncatedChars?: number
): number {
  if (typeof explicitTruncatedChars === "number" && explicitTruncatedChars > 0) {
    return explicitTruncatedChars;
  }
  const metaTrunc = metadata?.truncatedChars;
  if (typeof metaTrunc === "number" && metaTrunc > 0) {
    if (partID && getFullToolOutput(partID) !== undefined) {
      return 0;
    }
    return metaTrunc;
  }
  return 0;
}

export default function ToolOutputView(props: {
  text: string;
  richView?: StructuredRichViewSpec | null;
  partID?: string;
  metadata?: Record<string, unknown>;
  truncatedChars?: number;
}) {
  const [viewMode, setViewMode] = createSignal<"rich" | "raw">("rich");
  const [showFullOutput, setShowFullOutput] = createSignal(false);
  const omittedChars = createMemo(() =>
    resolveTruncatedOutputChars(props.partID, props.metadata, props.truncatedChars)
  );
  const foldedInfo = createMemo(() => foldLargeOutputText(props.text));
  const displayedText = createMemo(() =>
    showFullOutput() ? props.text : foldedInfo().text
  );
  const parsedJson = createMemo(() => {
    if (foldedInfo().folded && !showFullOutput()) return null;
    return tryParseStructuredJson(props.text);
  });
  const shouldLinkify = createMemo(() => {
    if (parsedJson() || isTesterPortalMode()) return false;
    const txt = displayedText();
    return txt.length > 0 && txt.length <= MAX_LINKIFY_CHARS && txt.includes(":") && txt.includes(".");
  });
  const runs = createMemo(() =>
    shouldLinkify() ? parseShellOutputRuns(displayedText(), { semanticColors: false }) : []
  );
  const hasAnyFileLink = createMemo(() => runs().some((r) => Boolean(r.fileRef)));

  const renderRawOutput = () => (
    <div class="space-y-1.5">
      <Show
        when={parsedJson()}
        fallback={
          <pre class="text-[12px] font-mono bg-[var(--bg-code)] border border-[var(--border-subtle)] p-2.5 rounded-lg overflow-x-auto max-h-56 text-[var(--text-secondary)] whitespace-pre-wrap break-all selectable-text">
            <Show when={hasAnyFileLink()} fallback={displayedText()}>
              <For each={runs()}>
                {(run) => (
                  <Show when={run.fileRef} fallback={run.text}>
                    <button
                      type="button"
                      onClick={(ev) => {
                        ev.stopPropagation();
                        openFileInInspector(run.fileRef!.path, run.fileRef!.line);
                      }}
                      title={t("toolCard.openFileLineTooltip", {
                        file: run.fileRef!.path,
                        line: run.fileRef!.line,
                      })}
                      class="inline font-mono text-[var(--accent-primary)] underline decoration-[var(--accent-border)] underline-offset-2 hover:opacity-85 cursor-pointer"
                    >
                      {run.text}
                    </button>
                  </Show>
                )}
              </For>
            </Show>
          </pre>
        }
      >
        {(data) => <JsonTreeView data={data()} rawText={props.text} />}
      </Show>
      <Show when={foldedInfo().folded}>
        <button
          type="button"
          onClick={(ev) => {
            ev.stopPropagation();
            setShowFullOutput((prev) => !prev);
          }}
          class="text-[11px] font-medium text-[var(--accent-primary)] hover:underline cursor-pointer"
        >
          {showFullOutput()
            ? t("toolCard.showLessOutput")
            : t("toolCard.showMoreOutput", { chars: props.text.length.toLocaleString() })}
        </button>
      </Show>
      <Show when={omittedChars() > 0}>
        <div
          data-tool-output-truncated="true"
          class="text-[11px] text-[var(--text-faint)]"
        >
          {t("toolCard.outputTruncatedNotice", { chars: omittedChars().toLocaleString() })}
        </div>
      </Show>
    </div>
  );

  return (
    <Show when={props.richView} fallback={renderRawOutput()}>
      {(richSpec) => (
        <div class="space-y-1.5">
          <div class="flex items-center justify-end">
            <div class="inline-flex items-center rounded-md bg-[var(--bg-inset)] p-0.5 text-[10.5px]">
              <button
                type="button"
                onClick={(ev) => {
                  ev.stopPropagation();
                  setViewMode("rich");
                }}
                class={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 transition-colors cursor-pointer ${
                  viewMode() === "rich"
                    ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                }`}
              >
                <LayoutGrid size={10.5} />
                <span>{t("toolCard.richViewTab")}</span>
              </button>
              <button
                type="button"
                onClick={(ev) => {
                  ev.stopPropagation();
                  setViewMode("raw");
                }}
                class={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 transition-colors cursor-pointer ${
                  viewMode() === "raw"
                    ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                }`}
              >
                <Code2 size={10.5} />
                <span>{t("toolCard.jsonViewTab")}</span>
              </button>
            </div>
          </div>
          <Show when={viewMode() === "rich"} fallback={renderRawOutput()}>
            <StructuredRichView spec={richSpec()} compact={true} />
          </Show>
        </div>
      )}
    </Show>
  );
}
