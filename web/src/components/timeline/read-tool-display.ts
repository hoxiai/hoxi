// web/src/components/timeline/read-tool-display.ts
// Display-only helpers for file/artifact `read` ToolCards and generic tool
// argument deduplication. Never use these labels or filtered inputs for
// approval, execution, or security decisions.
import { t } from "../../i18n";

export type InternalArtifactKind =
  | "step_output"
  | "task_log"
  | "session_log"
  | "runtime_cache";

export interface InternalArtifactInfo {
  kind: InternalArtifactKind;
  action: string;
  label: string;
  stepIndex?: string;
  filename: string;
}

export interface ReadOutputStats {
  lines?: number;
  bytes?: number;
  formatted: string;
}

const AGY_BRAIN_GENERATED_RE =
  /(?:^|\/)\.gemini\/antigravity(?:-cli)?\/brain\/[^/]+\/\.system_generated\/(.+)$/i;
const STEP_OUTPUT_RE = /^steps\/(\d+)\/([^/]+)$/i;
const TASK_LOG_RE = /^tasks\/([^/]+)$/i;
const SESSION_LOG_RE = /^logs\/([^/]+)$/i;

const STATS_LINES_AND_BYTES_RE = /^(\d+)\s+lines?,\s*(\d+)\s+bytes?$/i;
const STATS_LINES_ONLY_RE = /^(\d+)\s+lines?$/i;
const STATS_BYTES_ONLY_RE = /^(\d+)\s+bytes?$/i;

// Alias groups created by `normalizeRunnerTool` in Go. Only keys whose trimmed
// string value matches the canonical key are dropped from display output so
// differing values are never hidden.
const CANONICAL_ALIAS_GROUPS: ReadonlyArray<readonly [string, readonly string[]]> = [
  [
    "filePath",
    [
      "AbsolutePath",
      "absolute_path",
      "TargetFile",
      "Path",
      "SearchPath",
      "DirectoryPath",
      "dir_path",
      "dirPath",
      "file_path",
      "path",
    ],
  ],
  ["command", ["CommandLine", "cmd"]],
  ["url", ["Url", "URL"]],
  ["pattern", ["Pattern", "query", "Query", "SearchQuery"]],
];

const READ_PATH_KEYS = new Set([
  "filePath",
  "file_path",
  "path",
  "Path",
  "file",
  "filename",
  "TargetFile",
  "targetFile",
  "target_file",
  "AbsolutePath",
  "absolute_path",
  "notebook_path",
]);

const READ_RANGE_KEYS = new Set([
  "StartLine",
  "start_line",
  "startLine",
  "EndLine",
  "end_line",
  "endLine",
  "offset",
  "limit",
]);

function normalizeSlashes(raw: string): string {
  const trimmed = raw.trim().replace(/^file:\/\//i, "");
  return trimmed.replace(/\\/g, "/");
}

function basenameOf(p: string): string {
  const clean = p.replace(/\/+$/, "");
  const idx = clean.lastIndexOf("/");
  return idx >= 0 ? clean.slice(idx + 1) : clean;
}

/**
 * Classifies runner-internal generated artifacts (such as Antigravity's
 * truncated step outputs, task logs, and conversation transcripts) so the
 * timeline shows a concise human label instead of leaking internal UUID paths.
 */
export function classifyInternalArtifactPath(
  rawPath: string | null | undefined
): InternalArtifactInfo | null {
  if (typeof rawPath !== "string" || !rawPath.trim()) return null;
  const normalized = normalizeSlashes(rawPath);
  const match = AGY_BRAIN_GENERATED_RE.exec(normalized);
  if (!match) return null;

  const rel = match[1].replace(/^\/+/, "");
  const stepMatch = STEP_OUTPUT_RE.exec(rel);
  if (stepMatch) {
    const [, stepIndex, filename] = stepMatch;
    return {
      kind: "step_output",
      action: t("toolCard.actionReadStepOutput"),
      label: t("toolCard.stepOutputLabel", { step: stepIndex }),
      stepIndex,
      filename,
    };
  }

  const taskMatch = TASK_LOG_RE.exec(rel);
  if (taskMatch) {
    const filename = taskMatch[1];
    const label = filename.replace(/\.log$/i, "") || filename;
    return {
      kind: "task_log",
      action: t("toolCard.actionReadTaskLog"),
      label,
      filename,
    };
  }

  const logMatch = SESSION_LOG_RE.exec(rel);
  if (logMatch) {
    const filename = logMatch[1];
    return {
      kind: "session_log",
      action: t("toolCard.actionReadTranscript"),
      label: filename,
      filename,
    };
  }

  const filename = basenameOf(rel) || rel;
  return {
    kind: "runtime_cache",
    action: t("toolCard.actionReadRuntimeCache"),
    label: filename,
    filename,
  };
}

export function formatByteCount(bytes: number): string {
  if (!Number.isFinite(bytes) || bytes < 0) return "0 B";
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const kb = bytes / 1024;
  if (Math.round(kb * 10) < 10240) return `${kb.toFixed(1).replace(/\.0$/, "")} KB`;
  const mb = kb / 1024;
  return `${mb.toFixed(1).replace(/\.0$/, "")} MB`;
}

function formatLineCount(lines: number): string {
  return lines === 1
    ? t("toolCard.readLineCountOne")
    : t("toolCard.readLinesCount", { count: lines });
}

/**
 * Parses stats-only `read_file` outputs emitted by CLI adapters (for example
 * `"127 lines, 25721 bytes"`) so they render as concise metadata rather than
 * an empty-looking output code block. Never matches multi-line file content.
 */
export function parseReadOutputStats(
  output: string | null | undefined
): ReadOutputStats | null {
  if (typeof output !== "string") return null;
  const trimmed = output.trim();
  if (!trimmed || trimmed.includes("\n") || trimmed.includes("\r")) return null;

  const both = STATS_LINES_AND_BYTES_RE.exec(trimmed);
  if (both) {
    const lines = Number.parseInt(both[1], 10);
    const bytes = Number.parseInt(both[2], 10);
    return {
      lines,
      bytes,
      formatted: `${formatLineCount(lines)} · ${formatByteCount(bytes)}`,
    };
  }

  const linesOnly = STATS_LINES_ONLY_RE.exec(trimmed);
  if (linesOnly) {
    const lines = Number.parseInt(linesOnly[1], 10);
    return { lines, formatted: formatLineCount(lines) };
  }

  const bytesOnly = STATS_BYTES_ONLY_RE.exec(trimmed);
  if (bytesOnly) {
    const bytes = Number.parseInt(bytesOnly[1], 10);
    return { bytes, formatted: formatByteCount(bytes) };
  }

  return null;
}

/**
 * Removes redundant normalized alias keys (e.g., `"Path"` duplicating
 * `"filePath"`) for display without mutating the underlying tool state.
 */
export function sanitizeDisplayToolInput(
  input: Record<string, unknown> | null | undefined
): Record<string, unknown> {
  if (!input || typeof input !== "object") return {};
  const redundant = new Set<string>();
  for (const [canonical, aliases] of CANONICAL_ALIAS_GROUPS) {
    const canonicalVal = input[canonical];
    if (typeof canonicalVal !== "string" || !canonicalVal.trim()) continue;
    const normCanonical = canonicalVal.trim();
    for (const alias of aliases) {
      const aliasVal = input[alias];
      if (typeof aliasVal === "string" && aliasVal.trim() === normCanonical) {
        redundant.add(alias);
      }
    }
  }
  const out: Record<string, unknown> = {};
  for (const [k, v] of Object.entries(input)) {
    if (!redundant.has(k)) out[k] = v;
  }
  return out;
}

function normalizeComparablePath(raw: string): string {
  const slashed = normalizeSlashes(raw).replace(/^\.\/+/, "");
  return /^[A-Za-z]:/.test(slashed) ? slashed[0].toLowerCase() + slashed.slice(1) : slashed;
}

function sameDisplayedPath(candidate: string, displayedTarget: string): boolean {
  const c = normalizeComparablePath(candidate);
  const d = normalizeComparablePath(displayedTarget);
  if (!c || !d) return false;
  return c === d || c.endsWith(`/${d}`);
}

/**
 * Extracts non-redundant extra parameters for a file/artifact `read` tool
 * (such as `ByteOffset`, `DocumentOptions`, or `ImageOptions`), excluding the
 * path and line-range fields already rendered in the card header/metadata bar.
 */
export function extractReadExtraParams(
  input: Record<string, unknown> | null | undefined,
  displayedTarget: string | null | undefined,
  hasLineRange: boolean
): Record<string, unknown> {
  const cleaned = sanitizeDisplayToolInput(input);
  const out: Record<string, unknown> = {};
  for (const [key, value] of Object.entries(cleaned)) {
    if (value === undefined || value === null || value === "") continue;
    if (
      displayedTarget &&
      READ_PATH_KEYS.has(key) &&
      typeof value === "string" &&
      sameDisplayedPath(value, displayedTarget)
    ) {
      continue;
    }
    if (hasLineRange && READ_RANGE_KEYS.has(key)) {
      continue;
    }
    out[key] = value;
  }
  return out;
}
