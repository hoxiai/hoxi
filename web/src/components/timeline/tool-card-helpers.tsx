// web/src/components/timeline/tool-card-helpers.tsx
import { createMemo, For, type JSX, Show } from "solid-js";
import type { MessagePart, SnapshotFileDiff, ToolState } from "../../services/sse-types";
import { getFullToolOutput, isLoopbackMediaURL, openAttachmentContextMenu, openDiffInInspector, openImagePreview, resolveMediaPlaybackURL, setWorkspace, stripRootPrefix, workspace } from "../../store/workspace";
import { findQuestionReply, questionSummaryText } from "../../store/question-answers";
import { Icon, type IconName } from "../icons";
import FileDiffBlock from "../inspector/LazyFileDiffBlock";
import QuestionToolBody from "./question-card";
import ShellOutputView from "./ShellOutputView";
import ToolOutputView, { ToolErrorBlock } from "./ToolOutputView";
import { resolveToolRichView } from "./rich-view-spec";
import { t } from "../../i18n";
import { processCarriageReturns, repairWindowsMojibake } from "./terminal-output-text";
import {
  formatToolDisplayName,
  isBrowserTool,
  isComputerTool,
  isEditingTool,
  isImageGenTool,
  isQuestionTool,
  isReadTool,
  isSearchOrListTool,
  isShellTool,
  isSkillTool,
  isTaskTool,
  isTodoTool,
  kiloToolIconName,
  meaningfulToolTitle,
} from "./tool-taxonomy";

export { isImageGenTool };

export type ToolPart = Extract<MessagePart, { type: "tool" }>;

export function ActionIconButton(props: {
  label: string;
  onClick: (e: MouseEvent) => void;
  disabled?: boolean;
  variant?: "default" | "accent" | "warn" | "danger" | "dark";
  tooltipSide?: "top" | "bottom" | "left";
  class?: string;
  children: JSX.Element;
}) {
  const variantClass = () => {
    switch (props.variant) {
      case "accent":
        return "text-[var(--text-muted)] hover:text-[var(--accent-primary)] hover:bg-[var(--accent-surface)]";
      case "warn":
        return "text-[var(--text-muted)] hover:text-[var(--warn-text)] hover:bg-[var(--warn-surface)]";
      case "danger":
        return "text-[var(--text-muted)] hover:text-[var(--danger-text)] hover:bg-[var(--danger-surface)]";
      case "dark":
        return "text-[#8b949e] hover:bg-white/10 hover:text-white";
      default:
        return "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]";
    }
  };

  const tooltipPositionClass = () => {
    switch (props.tooltipSide) {
      case "bottom":
        return "top-[calc(100%+5px)] right-0";
      case "left":
        return "right-[calc(100%+6px)] top-1/2 -translate-y-1/2";
      default:
        return "bottom-[calc(100%+5px)] left-1/2 -translate-x-1/2";
    }
  };

  return (
    <button
      type="button"
      disabled={props.disabled}
      onClick={(e) => props.onClick(e)}
      aria-label={props.label}
      class={`group/icon-btn relative inline-flex h-6 w-6 shrink-0 items-center justify-center rounded-md transition-colors cursor-pointer disabled:opacity-40 disabled:cursor-not-allowed ${variantClass()} ${props.class ?? ""}`}
    >
      {props.children}
      <span
        role="tooltip"
        class={`pointer-events-none absolute z-30 whitespace-nowrap rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2 py-0.5 font-sans text-[11px] font-medium leading-tight text-[var(--text-primary)] shadow-md opacity-0 group-hover/icon-btn:opacity-100 group-focus-visible/icon-btn:opacity-100 transition-opacity duration-100 ${tooltipPositionClass()}`}
      >
        {props.label}
      </span>
    </button>
  );
}

export { processCarriageReturns, repairWindowsMojibake };

// Tool-name taxonomy lives in its own module so display helpers, activity
// grouping and subagent summaries share one mapping table.
export {
  formatToolDisplayName,
  isBrowserTool,
  isComputerTool,
  isEditingTool,
  isQuestionTool,
  isReadTool,
  isSearchOrListTool,
  isShellTool,
  isTaskTool,
  isTodoTool,
  kiloToolIconName,
  meaningfulToolTitle,
};

export function formatToolStatusLabel(status: string): string {
  if (status === "pending") return t("toolCard.statePending");
  if (status === "running") return t("toolCard.stateRunning");
  if (status === "completed") return t("toolCard.stateCompleted");
  if (status === "error") return t("toolCard.stateError");
  return status;
}

export function getFilename(p: string): string {
  if (!p) return "";
  const clean = p.replace(/[/\\]+$/, "");
  const parts = clean.split(/[/\\]/);
  return parts[parts.length - 1] ?? p;
}

export function getDirectory(p: string): string {
  if (!p) return "";
  const clean = p.replace(/[/\\]+$/, "");
  const idx = Math.max(clean.lastIndexOf("/"), clean.lastIndexOf("\\"));
  if (idx <= 0) return "";
  const dir = clean.slice(0, idx);
  return stripRootPrefix(dir, workspace.rootDir) ?? dir;
}

function extractRawField(raw: string, key: string): string | undefined {
  const m = raw.match(new RegExp(`"${key}"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)`));
  if (!m?.[1]) return undefined;
  let value: string;
  try {
    value = JSON.parse(`"${m[1]}"`);
  } catch {
    value = m[1].replace(/\\"/g, '"').replace(/\\n/g, "\n");
  }
  // Keep command line boundaries: the first lines can be Hoxi's private
  // stop tag, which must be stripped without swallowing the real command.
  return (key === "command" || key === "cmd" ? value : value.replace(/\r?\n/g, " ")).trim();
}

const RAW_KEYS = [
  "filePath", "file_path", "path", "file", "TargetFile", "targetFile", "target_file", "command", "cmd",
  "description", "toolSummary", "toolAction", "pattern", "include", "url", "subagent_type", "patchText", "patch", "diff", "name", "action", "procId", "key", "text",
] as const;

export function resolveToolInput(part: ToolPart): Record<string, any> {
  const input = part.state.input;
  if (input && Object.keys(input).length > 0) return input;
  const raw = part.state.status === "pending" ? part.state.raw : "";
  if (typeof raw === "string" && raw.length > 0) {
    const out: Record<string, any> = {};
    for (const k of RAW_KEYS) {
      const v = extractRawField(raw, k);
      if (v) out[k] = v;
    }
    if (!out.filePath) {
      out.filePath = out.file_path || out.TargetFile || out.targetFile || out.target_file;
    }
    if (!out.command && out.cmd) out.command = out.cmd;
    return out;
  }
  return input || {};
}

export function stripLegacyPatchStatus(raw: string): string {
  const s = raw.trim();
  const m = /^[AMDR]\s+(.+)$/.exec(s);
  if (!m) return s;
  const rest = m[1].trim();
  return s.startsWith("R ") && rest.includes(" -> ") ? rest.split(" -> ").pop()!.trim() : rest;
}

export function extractTargetFile(part: ToolPart): string | null {
  const toolLower = (part.tool || "").toLowerCase();
  if (toolLower === "glob" || toolLower === "grep") return null;
  const input = resolveToolInput(part);
  const metaFiles = part.state.status !== "pending" ? part.state.metadata?.files : undefined;
  const firstMeta = Array.isArray(metaFiles) ? metaFiles[0] : undefined;
  const firstMetaRel = typeof firstMeta?.relativePath === "string" ? firstMeta.relativePath : "";
  const firstMetaAbs = typeof firstMeta?.filePath === "string" ? firstMeta.filePath : "";
  const firstMetaFile = typeof firstMeta === "string"
    ? stripLegacyPatchStatus(firstMeta)
    : firstMeta
      ? (firstMetaRel && !firstMetaRel.startsWith("..") ? firstMetaRel : firstMetaAbs) || firstMetaRel || firstMeta.movePath || firstMeta.file || firstMeta.path
      : undefined;
  const rawPatch = [input.patchText, input.patch, input.diff].find((v): v is string => typeof v === "string" && v.length > 0);
  const patchFile = rawPatch
    ? (rawPatch.match(/^\*\*\*\s+(?:Move to|(?:Update|Add|Delete)\s+File):\s*(.+)$/m)?.[1] ??
       rawPatch.match(/^(?:\+\+\+|---)\s+(?!\/dev\/null)(?:[ab]\/)?([^\t\r\n]+)/m)?.[1])?.trim()
    : undefined;
  const raw =
    input.filePath || input.file_path || input.path || input.file ||
    input.filename || input.targetFile || input.TargetFile || input.target_file || input.Path ||
    input.AbsolutePath || input.notebook_path || firstMetaFile || patchFile ||
    (part.state.status !== "pending"
      ? part.state.metadata?.filePath || part.state.metadata?.filepath
      : undefined);
  if (typeof raw === "string" && raw.trim()) {
    const trimmed = raw.trim();
    return stripRootPrefix(trimmed, workspace.rootDir) ?? trimmed;
  }
  return null;
}

export function extractCommand(part: ToolPart): string {
  const input = resolveToolInput(part);
  const command = String(
    input.command || input.CommandLine || input.command_line || input.cmd || input.script || ""
  );
  return isShellTool(part.tool) ? cleanShellDisplayText(command) : command;
}

const SHELL_STOP_TRAP_RE = String.raw`trap 'printf "\\n\[Command stopped by user\]\\n"; exit 130' USR1; trap : EXIT`;
const SHELL_STOP_MARKER_RE = new RegExp(
  String.raw`^(?:[ \t]*(?:#?[ \t]*hoxi-stop:[^\r\n]*(?:\r?\n(?:[ \t]*(?:trap : EXIT|` +
    SHELL_STOP_TRAP_RE +
    String.raw`)[ \t]*(?:\r?\n|$))?|$)|trap : EXIT[ \t]+# hoxi-stop:[^\r\n]*(?:\r?\n|$)))+`,
);
const SHELL_SANDBOX_WRAP_RE =
  /^'?\/usr\/bin\/sandbox-exec'?\s+-f\s+(?:'[^']*'|\S+)\s+--\s+\/bin\/sh\s+-c\s+'((?:[^']|'\\'')*)'$/;

// Old histories and pending/raw events may predate backend normalization.
// Clean their display text without mutating tool input or actual shell output.
function cleanShellDisplayText(text: string): string {
  let cur = text;
  for (let i = 0; i < 8; i++) {
    let next = cur.replace(SHELL_STOP_MARKER_RE, "");
    const match = SHELL_SANDBOX_WRAP_RE.exec(next.trim());
    if (match) {
      next = match[1].replace(/'\\''/g, "'").replace(SHELL_STOP_MARKER_RE, "");
    }
    if (next === cur) break;
    cur = next;
  }
  return repairWindowsMojibake(cur);
}

export function hasDistinctShellDescription(description: string, command: string): boolean {
  // The native background runner appends its ID to an otherwise verbatim command.
  const desc = description.trim().replace(/\s+\[bg_[\w-]+\]$/, "");
  const cmd = command.trim();
  if (!desc || !cmd) return false;
  const firstLine = cmd.split(/\r?\n/, 1)[0].trim();
  return desc !== cmd && desc !== firstLine && desc !== `$ ${cmd}` && desc !== `$ ${firstLine}`;
}

export function extractDescription(part: ToolPart): string {
  const input = resolveToolInput(part);
  if (isSkillTool(part.tool)) {
    const name = typeof input.name === "string" ? input.name.trim() : "";
    const metadataName = part.state.metadata?.name;
    return name || (typeof metadataName === "string" ? metadataName.trim() : "");
  }
  if (isShellTool(part.tool)) {
    const cmd = extractCommand(part);
    const candidates = [
      input.description,
      input.toolSummary,
      input.toolAction,
      meaningfulToolTitle(part.state.title, part.tool),
    ];
    for (const value of candidates) {
      if (typeof value === "string") {
        const description = cleanShellDisplayText(value).trim();
        if (description && hasDistinctShellDescription(description, cmd)) {
          return description;
        }
      }
    }
    for (const value of candidates) {
      if (typeof value === "string") {
        const description = cleanShellDisplayText(value).trim();
        if (description) return description;
      }
    }
    return cmd.split(/\r?\n/, 1)[0].trim();
  }
  if (isQuestionTool(part.tool)) return questionSummaryText(part, findQuestionReply(part.callID));
  if (isComputerTool(part.tool)) {
    const action = typeof input.action === "string" ? input.action.trim() : "";
    const target =
      typeof input.elementID === "number" && input.elementID > 0
        ? `#${input.elementID}`
        : typeof input.x === "number" && typeof input.y === "number"
          ? `(${Math.round(input.x)}, ${Math.round(input.y)})`
          : "";
    if (action === "click" || action === "move") {
      const btn = input.button && input.button !== "left" ? ` ${input.button}` : "";
      const cnt = typeof input.clickCount === "number" && input.clickCount > 1 ? ` ×${input.clickCount}` : "";
      return `${action}${btn}${cnt}${target ? ` ${target}` : ""}`;
    }
    if (action === "drag" && typeof input.endX === "number" && typeof input.endY === "number") {
      return `drag ${target} → (${Math.round(input.endX)}, ${Math.round(input.endY)})`.trim();
    }
    if (action === "type" && typeof input.text === "string") {
      const snippet = input.text.length > 32 ? `${input.text.slice(0, 32)}…` : input.text;
      const keySuffix = typeof input.key === "string" && input.key.trim() ? ` + ${input.key.trim()}` : "";
      return `type${target ? ` ${target}` : ""} "${snippet}"${keySuffix}`;
    }
    if (action === "key" && typeof input.key === "string") return `key ${input.key}`;
    if (action === "scroll") return `scroll Δ(${input.deltaX ?? 0}, ${input.deltaY ?? 0})`;
    if (action === "wait") {
      const sec = typeof input.seconds === "number" ? `${input.seconds}s` : "5s";
      return `wait ${sec}${input.screenshot ? " + screenshot" : ""}`;
    }
    if (action) return action;
  }
  if (isBrowserTool(part.tool)) {
    const action = typeof input.action === "string" ? input.action.trim() : "";
    const sel = typeof input.selector === "string" && input.selector.trim()
      ? input.selector.trim()
      : typeof input.x === "number" && typeof input.y === "number"
        ? `(${Math.round(input.x)}, ${Math.round(input.y)})`
        : "";
    if ((action === "navigate" || action === "tab_new") && typeof input.url === "string" && input.url.trim()) {
      return `${action} ${input.url.trim()}`;
    }
    if (action === "click" || action === "hover") return sel ? `${action} ${sel}` : action;
    if (action === "type" || action === "select") {
      const txt = typeof input.text === "string" ? (input.text.length > 28 ? `${input.text.slice(0, 28)}…` : input.text) : "";
      const keySuf = action === "type" && typeof input.key === "string" && input.key.trim() ? ` + ${input.key.trim()}` : "";
      return `${action}${sel ? ` ${sel}` : ""}${txt ? ` "${txt}"` : ""}${keySuf}`;
    }
    if (action === "wait") {
      const ms = typeof input.timeoutMs === "number" ? ` (${input.timeoutMs}ms)` : "";
      return `wait${sel ? ` ${sel}` : ""}${ms}`;
    }
    if (action === "key" && typeof input.key === "string") return `key ${input.key}`;
    if (action === "scroll") return `scroll Δ(${input.deltaX ?? 0}, ${input.deltaY ?? 0})`;
    if (action === "tab_select" && typeof input.tabID === "string") return `tab_select ${input.tabID}`;
    if (action) return action;
  }
  const toolLower = (part.tool || "").toLowerCase();
  if (toolLower === "hoxi_code_index" || toolLower === "code_search" || toolLower === "symbol_inspect" || toolLower === "impact_analysis") {
    const act = typeof input.action === "string" ? input.action.trim() : "";
    const sym = (typeof input.symbol === "string" && input.symbol.trim()) || (typeof input.query === "string" && input.query.trim()) || "";
    const p = (typeof input.path === "string" && input.path.trim()) || (typeof input.filePath === "string" && input.filePath.trim()) || (typeof input.pathPrefix === "string" && input.pathPrefix.trim()) || "";
    const main = [act, sym || p].filter(Boolean).join(" ");
    if (main) return main;
  }
  if (toolLower === "hoxi_tools") {
    const act = typeof input.action === "string" ? input.action.trim() : "";
    const prov = typeof input.provider === "string" ? input.provider.trim() : "";
    const ep = (typeof input.endpoint === "string" && input.endpoint.trim()) || (typeof input.query === "string" && input.query.trim()) || "";
    const main = [act, prov, ep].filter(Boolean).join(" ");
    if (main) return main;
  }
  if (toolLower === "hoxi_data" || toolLower === "hoxi_remote") {
    const act = typeof input.action === "string" ? input.action.trim() : "";
    if (act === "http_request") {
      const m = typeof input.method === "string" && input.method.trim() ? input.method.trim().toUpperCase() : "GET";
      const prof = typeof input.profile === "string" ? input.profile.trim() : "";
      const ep = typeof input.endpoint === "string" ? input.endpoint.trim() : "";
      return [m, prof, ep].filter(Boolean).join(" ");
    }
    if (act) return act;
  }
  if (isImageGenTool(part.tool) || /^(hoxi_video|generate_video|hoxi_speech|generate_speech)$/i.test(part.tool || "")) {
    if (typeof input.outputPath === "string" && input.outputPath.trim()) return input.outputPath.trim();
    const rawPrompt = typeof input.prompt === "string" && input.prompt.trim() ? input.prompt : input.text;
    if (typeof rawPrompt === "string" && rawPrompt.trim()) {
      const p = rawPrompt.trim();
      return p.length > 48 ? `${p.slice(0, 48)}…` : p;
    }
  }
  for (const cand of [input.description, input.toolSummary, input.toolAction]) {
    if (typeof cand === "string" && cand.trim()) {
      return cand.trim();
    }
  }
  if (typeof input.pattern === "string" && input.pattern.trim()) {
    const dir = typeof input.path === "string" && input.path.trim() ? getFilename(input.path) : "";
    return dir ? `${input.pattern.trim()} (${dir})` : input.pattern.trim();
  }
  if (typeof input.url === "string" && input.url.trim()) return input.url.trim();
  if (part.state.title) return meaningfulToolTitle(part.state.title, part.tool);
  return "";
}

export function resolveToolMediaAttachments(state: ToolState): Array<{ url: string; mime: string; filename?: string }> {
  const out: Array<{ url: string; mime: string; filename?: string }> = [];
  const seen = new Set<string>();
  const pushItem = (raw: unknown) => {
    if (!raw || typeof raw !== "object") return;
    const item = raw as Record<string, unknown>;
    const url = typeof item.url === "string" ? item.url.trim() : "";
    const mime = typeof item.mime === "string" ? item.mime.trim() : "";
    if (!url || (!mime.startsWith("image/") && !mime.startsWith("video/") && !mime.startsWith("audio/")) || seen.has(url)) return;
    seen.add(url);
    out.push({ url, mime, filename: typeof item.filename === "string" ? item.filename : undefined });
  };
  if (state.status === "completed" && Array.isArray(state.attachments)) {
    for (const att of state.attachments) pushItem(att);
  }
  const metaAtts = state.metadata?.mediaAttachments;
  if (Array.isArray(metaAtts)) {
    for (const att of metaAtts) pushItem(att);
  }
  return out;
}

const MAX_EXPANDED_TOOL_OUTPUT_CHARS = 64 * 1024;
const ROLLING_SHELL_TAIL_CHARS = 2048;

export function truncateToolOutput(text: string): string {
  if (!text || text.length <= MAX_EXPANDED_TOOL_OUTPUT_CHARS) return text;
  const omitted = text.length - MAX_EXPANDED_TOOL_OUTPUT_CHARS;
  return `${text.slice(0, MAX_EXPANDED_TOOL_OUTPUT_CHARS)}\n\n… [${omitted.toLocaleString()} chars truncated]`;
}

function rawShellOutputFromState(state: ToolState): string {
  if (state.status === "completed") {
    const metaOut = state.metadata?.output ?? state.metadata?.stdout;
    return typeof metaOut === "string" && metaOut.length > 0 ? metaOut : state.output || "";
  }
  if (state.status === "running") {
    const metaOut = state.metadata?.output ?? state.metadata?.stdout;
    return typeof metaOut === "string" ? metaOut : "";
  }
  if (state.status === "error") {
    const metaOut = state.metadata?.output ?? state.metadata?.stderr;
    return typeof metaOut === "string" && metaOut.length > 0 ? `${metaOut}\n${state.error}` : state.error || "";
  }
  return "";
}

// Only describe the lack of output, never infer whether the process is stuck.
// Approval waits (pending) and historical/interrupted tools must stay quiet.
export function isShellAwaitingFirstOutput(part: ToolPart, active: boolean, elapsedSeconds: number): boolean {
  return active && part.state.status === "running" && isShellTool(part.tool) &&
    elapsedSeconds >= 15 && rawShellOutputFromState(part.state).trim().length === 0;
}

export function extractShellOutput(state: ToolState, partID?: string): string {
  const full = partID ? getFullToolOutput(partID) : undefined;
  const raw = full ?? rawShellOutputFromState(state);
  return raw ? processCarriageReturns(truncateToolOutput(raw)) : "";
}

export function extractRollingShellLines(state: ToolState): string[] {
  const raw = rawShellOutputFromState(state);
  if (!raw) return [];
  const tail = raw.length > ROLLING_SHELL_TAIL_CHARS ? raw.slice(-ROLLING_SHELL_TAIL_CHARS) : raw;
  const cleaned = processCarriageReturns(tail).trim();
  return cleaned ? cleaned.split("\n").slice(-5) : [];
}

export function extractExitCode(state: ToolState): number | undefined {
  if (state.status === "pending") return undefined;
  const code = state.metadata?.exit ?? state.metadata?.exitCode;
  return typeof code === "number" ? code : undefined;
}

export function parseUnifiedHunkBounds(line: string): [number, number] | null {
  const m = /^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@/.exec(line);
  return m ? [m[2] !== undefined ? Number(m[2]) : 1, m[4] !== undefined ? Number(m[4]) : 1] : null;
}

export function countDiffLines(patch?: string, before?: string, after?: string): { additions: number; deletions: number } {
  if (patch) {
    const lines = patch.replace(/\r\n/g, "\n").split("\n");
    let additions = 0, deletions = 0, inHunk = false, hasBounds = false, oldRem = 0, newRem = 0, sawMeta = false;
    for (let i = 0; i < lines.length; i++) {
      const line = lines[i];
      if (line.startsWith("*** Add File:") || line.startsWith("*** Delete File:")) { inHunk = true; hasBounds = false; sawMeta = true; continue; }
      if (line.startsWith("*** ") || line.startsWith("diff --git ")) { inHunk = false; hasBounds = false; sawMeta = true; continue; }
      if (line.startsWith("@@")) {
        const bounds = parseUnifiedHunkBounds(line);
        inHunk = true; hasBounds = Boolean(bounds); sawMeta = true;
        oldRem = bounds ? bounds[0] : 0; newRem = bounds ? bounds[1] : 0;
        continue;
      }
      if (inHunk && line.startsWith("--- ") && lines[i + 1]?.startsWith("+++ ")) {
        if (hasBounds ? oldRem <= 0 && newRem <= 0 : Boolean(lines[i + 2]?.startsWith("@@"))) { inHunk = false; hasBounds = false; }
      }
      if (!inHunk) {
        if (line.startsWith("--- ") || line.startsWith("+++ ")) { sawMeta = true; continue; }
        if (sawMeta) continue;
        if (line.startsWith("+") && !line.startsWith("+++")) additions++;
        else if (line.startsWith("-") && !line.startsWith("---")) deletions++;
        continue;
      }
      if (line.startsWith("+")) { additions++; newRem--; }
      else if (line.startsWith("-")) { deletions++; oldRem--; }
      else if (line.startsWith(" ") || line === "") { oldRem--; newRem--; }
      else if (!line.startsWith("\\") && hasBounds && oldRem <= 0 && newRem <= 0) { inHunk = false; hasBounds = false; }
    }
    return { additions, deletions };
  }
  if (typeof before === "string" && typeof after === "string") {
    if (before === after) return { additions: 0, deletions: 0 };
    const bLines = before ? before.replace(/\r\n/g, "\n").split("\n") : [];
    const aLines = after ? after.replace(/\r\n/g, "\n").split("\n") : [];
    let prefix = 0;
    while (prefix < bLines.length && prefix < aLines.length && bLines[prefix] === aLines[prefix]) prefix++;
    let suffix = 0;
    while (suffix < bLines.length - prefix && suffix < aLines.length - prefix && bLines[bLines.length - 1 - suffix] === aLines[aLines.length - 1 - suffix]) suffix++;
    return { additions: Math.max(0, aLines.length - prefix - suffix), deletions: Math.max(0, bLines.length - prefix - suffix) };
  }
  if (before === undefined && typeof after === "string" && after.length > 0) {
    return { additions: after.replace(/\r\n/g, "\n").split("\n").length, deletions: 0 };
  }
  return { additions: 0, deletions: 0 };
}

export interface DiagnosticItem {
  range: { start: { line: number; character: number } };
  message: string;
  severity?: number;
}

/**
 * Ported from @kilocode/kilo-ui/src/components/message-part.tsx DiagnosticsDisplay
 * Surfaces up to 3 post-edit LSP compiler/type errors inline inside the file edit card.
 */
export function InlineDiagnosticsDisplay(props: { diagnostics: DiagnosticItem[] }) {
  const errors = createMemo(() =>
    (props.diagnostics || []).filter((d) => !d.severity || d.severity === 1).slice(0, 3)
  );

  return (
    <Show when={errors().length > 0}>
      <div class="border-t border-[var(--danger-border)]/50 bg-[var(--danger-surface)]/45 px-3.5 py-2 space-y-1">
        <For each={errors()}>
          {(d) => (
            <div class="flex items-baseline gap-2 text-[12px] leading-snug font-mono">
              <span class="shrink-0 font-semibold uppercase tracking-wider text-[11px] text-[var(--danger-text)]">
                {t("toolCard.error")}
              </span>
              <span class="shrink-0 text-[var(--text-faint)] tabular-nums">
                [{(d.range?.start?.line ?? 0) + 1}:{(d.range?.start?.character ?? 0) + 1}]
              </span>
              <span class="text-[var(--text-primary)] break-all">{d.message}</span>
            </div>
          )}
        </For>
      </div>
    </Show>
  );
}

export function ToolCardExpandedBody(props: {
  part: ToolPart;
  isShell: boolean;
  isRunning?: boolean;
  awaitingFirstOutput?: boolean;
  stoppingCmd?: boolean;
  onStopCommand?: (e: MouseEvent) => void;
  isEdit: boolean;
  isTodo: boolean;
  isQuestion: boolean;
  shellCmd: string;
  shellOut: string;
  copiedCmd: boolean;
  onCopyCommand: (e: MouseEvent) => void;
  setOutputRef: (el: HTMLPreElement | undefined) => void;
  todoItems: Array<{ content: string; status: string }>;
  fileDiff: SnapshotFileDiff | undefined;
  fileDiffs?: SnapshotFileDiff[];
}) {
  const status = () => props.part.state.status;
  const diffs = createMemo(() => {
    if (props.fileDiffs && props.fileDiffs.length > 0) return props.fileDiffs;
    return props.fileDiff ? [props.fileDiff] : [];
  });

  return (
    <div class="bg-transparent">
      {/* Case 1: Shell / Bash Tool -> Kilo-style Terminal Card */}
      <Show when={props.isShell}>
        <div
          data-terminal-surface="true"
          class="bg-[#0d1117] text-[#e6edf3] font-mono text-[12px]"
        >
          <div class="flex items-center justify-between border-b border-white/10 bg-white/[0.03] px-3.5 py-1.5 text-[11px] text-[#8b949e]">
            <div class="flex items-center gap-2 min-w-0 truncate">
              <Show when={props.shellCmd}>
                <span class="text-[#58a6ff] font-semibold">$</span>
                <code class="min-w-0 max-h-24 overflow-auto whitespace-pre-wrap break-all text-[#e6edf3] selectable-text">{props.shellCmd}</code>
              </Show>
            </div>
            <div class="flex items-center gap-1 shrink-0">
              <Show when={props.shellCmd && props.isRunning && props.onStopCommand}>
                <button
                  type="button"
                  disabled={props.stoppingCmd}
                  onClick={(e) => props.onStopCommand?.(e)}
                  title={t("toolCard.stopCommandTooltip")}
                  class="inline-flex items-center gap-1 rounded border border-[#f85149]/40 bg-[#f85149]/15 px-2 py-0.5 text-[11px] font-medium text-[#ff7b72] hover:bg-[#f85149]/25 disabled:opacity-60 transition-colors cursor-pointer mr-1"
                >
                  <span class="inline-block w-2 h-2 rounded-[1.5px] bg-current shrink-0" />
                  <span>
                    {props.stoppingCmd ? t("toolCard.stoppingCommand") : t("toolCard.stopCommand")}
                  </span>
                </button>
              </Show>
              <ActionIconButton
                variant="dark"
                tooltipSide="left"
                label={t("timeline.terminalBtn")}
                onClick={(e) => {
                  e.stopPropagation();
                  setWorkspace("inspectorOpen", true);
                  setWorkspace("inspectorTab", "terminal");
                }}
              >
                <Icon name="console" size="small" />
              </ActionIconButton>
              <ActionIconButton
                variant="dark"
                tooltipSide="left"
                label={props.copiedCmd ? t("common.copied") : t("common.copy")}
                onClick={(e) => props.onCopyCommand(e)}
              >
                <Show when={props.copiedCmd} fallback={<Icon name="copy" size="small" />}>
                  <Icon name="check" size="small" class="text-[#3fb950]" />
                </Show>
              </ActionIconButton>
            </div>
          </div>
          <Show
            when={props.shellOut.trim().length > 0}
            fallback={
              <div class="px-3.5 py-2.5 text-[12px] text-[#8b949e] italic" role="status">
                {!props.isRunning ? t("toolCard.noOutput")
                  : status() === "pending" ? t("toolCard.statePending")
                  : props.awaitingFirstOutput ? t("toolCard.outputPendingHint")
                  : t("toolCard.waitingForOutput")}
              </div>
            }
          >
            <ShellOutputView
              rawOutput={truncateToolOutput(getFullToolOutput(props.part.id) ?? rawShellOutputFromState(props.part.state))}
              plainOutput={props.shellOut}
              setRef={props.setOutputRef}
            />
          </Show>
        </div>
      </Show>

      {/* Case 2: Todo Checklist Tool (`todowrite` / `todoread`) */}
      <Show when={props.isTodo && (props.todoItems.length > 0 || props.part.state.status === "error")}>
        <div class="p-3 space-y-2.5">
          <Show when={props.part.state.status === "error"}>
            <ToolErrorBlock error={(props.part.state as Extract<ToolState, { status: "error" }>).error} />
          </Show>
          <Show when={props.todoItems.length > 0}>
            <div class="space-y-1.5">
              <For each={props.todoItems}>
                {(item) => (
                  <div class="flex items-start gap-2 text-[13px] leading-snug">
                    <span
                      class={
                        item.status === "completed"
                          ? "mt-0.5 text-[var(--ok-text)] shrink-0"
                          : item.status === "in_progress"
                            ? "mt-0.5 text-[var(--accent-primary)] shrink-0"
                            : "mt-0.5 text-[var(--text-faint)] shrink-0"
                      }
                    >
                      <Icon
                        name={item.status === "completed" ? "check-small" : "dot-grid"}
                        size="small"
                      />
                    </span>
                    <span
                      class={
                        item.status === "completed"
                          ? "line-through text-[var(--text-muted)]"
                          : item.status === "in_progress"
                            ? "font-medium text-[var(--text-primary)]"
                            : "text-[var(--text-secondary)]"
                      }
                    >
                      {item.content}
                    </span>
                  </div>
                )}
              </For>
            </div>
          </Show>
        </div>
      </Show>

      {/* Case 3: File Edit / Write / Patch Tool -> Inline Diff Preview */}
      <Show when={props.isEdit}>
        <div class="p-3 space-y-3">
          <Show when={props.part.state.status === "error"}>
            <ToolErrorBlock error={(props.part.state as Extract<ToolState, { status: "error" }>).error} />
          </Show>
          <Show
            when={diffs().length > 0}
            fallback={
              <pre class="text-[12px] font-mono bg-[var(--bg-code)] p-2.5 rounded-lg overflow-x-auto max-h-48 text-[var(--text-secondary)] selectable-text">
                {JSON.stringify(props.part.state.input, null, 2)}
              </pre>
            }
          >
            <For each={diffs()}>
              {(diff) => (
                <div>
                  <div class="flex items-center justify-between mb-1.5">
                    <span class="text-[11px] font-medium text-[var(--text-muted)] font-mono truncate">
                      {diffs().length > 1 ? diff.file : t("toolCard.inlineChangePreview")}
                    </span>
                    <ActionIconButton
                      variant="accent"
                      tooltipSide="left"
                      label={t("timeline.viewChanges")}
                      onClick={() => openDiffInInspector(diff, "session")}
                    >
                      <Icon name="code-lines" size="small" />
                    </ActionIconButton>
                  </div>
                  <FileDiffBlock diff={diff} defaultExpanded={true} compact={true} />
                </div>
              )}
            </For>
          </Show>
        </div>
      </Show>

      {/* Case 3.5: Question Tool -> Asked questions + user selections */}
      <Show when={props.isQuestion}>
        <QuestionToolBody part={props.part} />
      </Show>

      {/* Case 4: Generic / Read / Search Tool */}
      <Show when={!props.isShell && !props.isEdit && !props.isTodo && !props.isQuestion}>
        <div class="p-3 space-y-2.5 text-[12px]">
          <Show when={Object.keys(props.part.state.input || {}).length > 0}>
            <div>
              <div class="text-[11px] font-medium text-[var(--text-muted)] mb-1">{t("toolCard.arguments")}</div>
              <pre class="text-[12px] font-mono bg-[var(--bg-code)] border border-[var(--border-subtle)] p-2.5 rounded-lg overflow-x-auto max-h-40 text-[var(--text-secondary)] selectable-text">
                {JSON.stringify(props.part.state.input, null, 2)}
              </pre>
            </div>
          </Show>

          <Show when={(props.part.state.status === "completed" || props.part.state.status === "error") && resolveToolMediaAttachments(props.part.state).length > 0}>
            <div class="flex flex-wrap gap-2">
              <For each={resolveToolMediaAttachments(props.part.state)}>
                {(att) => {
                  const mediaSrc = resolveMediaPlaybackURL(att.url);
                  const cors = isLoopbackMediaURL(mediaSrc) ? "anonymous" : undefined;
                  return att.mime.startsWith("video/") ? (
                    <video controls preload="metadata" playsinline crossOrigin={cors} src={mediaSrc} onContextMenu={(e) => openAttachmentContextMenu(e, { kind: "video", src: att.url, filename: att.filename, mime: att.mime })} class="max-h-56 w-auto rounded-lg border border-[var(--border-subtle)] bg-black/85 object-contain block" />
                  ) : att.mime.startsWith("audio/") ? (
                    <audio controls preload="metadata" crossOrigin={cors} src={mediaSrc} onContextMenu={(e) => openAttachmentContextMenu(e, { kind: "audio", src: att.url, filename: att.filename, mime: att.mime })} class="h-8 w-64 max-w-full" />
                  ) : (
                    <button
                      type="button"
                      onClick={(e) => {
                        e.stopPropagation();
                        openImagePreview({ src: att.url, alt: att.filename || props.part.tool, filename: att.filename });
                      }}
                      onContextMenu={(e) => openAttachmentContextMenu(e, { kind: "image", src: att.url, filename: att.filename, mime: att.mime, onPreview: () => openImagePreview({ src: att.url, alt: att.filename || props.part.tool, filename: att.filename }) })}
                      class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] hover:border-[var(--accent-border)] transition-colors cursor-zoom-in"
                    >
                      <img
                        src={att.url}
                        alt={att.filename || props.part.tool}
                        class="max-h-56 w-auto object-contain block"
                      />
                    </button>
                  );
                }}
              </For>
            </div>
          </Show>

          <Show when={props.part.state.status === "completed" && props.part.state.output}>
            <div>
              <div class="text-[11px] font-medium text-[var(--text-muted)] mb-1">{t("toolCard.output")}</div>
              <ToolOutputView
                richView={resolveToolRichView(props.part)}
                text={processCarriageReturns(truncateToolOutput(
                  getFullToolOutput(props.part.id) ?? (props.part.state as Extract<ToolState, { status: "completed" }>).output
                ))}
              />
            </div>
          </Show>

          <Show when={props.part.state.status === "error"}>
            <ToolErrorBlock error={(props.part.state as Extract<ToolState, { status: "error" }>).error} />
          </Show>
        </div>
      </Show>
    </div>
  );
}
