// web/src/components/timeline/agent-report-display.ts
// Classifies and formats `agent_report` system/async event parts (both
// structured backend parts and legacy persisted parts) into scannable titles,
// icons, exit status, and clean expanded bodies.
import type { IconName } from "../icons";
import { t } from "../../i18n";
import type { MessagePart } from "../../services/sse-types";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

export type AgentReportKind =
  | "background_task"
  | "subagent_report"
  | "schedule"
  | "system_notice";

export interface AgentReportView {
  kind: AgentReportKind;
  icon: IconName;
  action: string;
  summary: string;
  sourceLabel: string;
  body: string;
  exitCode?: number;
  isFailure: boolean;
  childSessionID?: string;
}

const TASK_HEADER_RE =
  /^task id ["']?([^"'\n]+?)["']?\s+(finished|failed|stopped|killed|exited|timed out|is still running|was canceled|canceled|cancelled)/i;
const TRUNCATION_PREAMBLE_RE =
  /^(?:the tool's output was truncated|here is a preview with the middle of the output truncated)/i;
const TASK_SENDER_RE = /\/task-\d+$/i;
const SCHEDULE_SENDER_RE = /\/(?:timer|cron|schedule)(?:[-_][^/\s]+)?$/i;
const SCHEDULE_BODY_RE = /^(?:\[(?:timer|schedule|cron)\]|scheduled task\b)/i;
const EXIT_CODE_LINE_RE = /^command exited with code (\d+)\.?$/i;
const LOG_URI_LINE_RE = /^log:\s*file:\/\//i;
const DURATION_LINE_RE = /^duration:\s*\S+/i;
const RAW_IDENT_RE = /^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$/;
const NOTICE_TAG_RE = /^\[(?:notice|message|timer|schedule|cron)\]\s*/i;

function singleLine(text: string, maxChars = 76): string {
  const clean = text.replace(/\s+/g, " ").trim();
  return clean.length > maxChars ? `${clean.slice(0, maxChars - 1)}…` : clean;
}

function shortSenderLabel(sender: string): string {
  const s = sender.trim();
  if (!s || s.toLowerCase() === "system") return "";
  const slash = s.lastIndexOf("/");
  if (slash >= 0 && slash + 1 < s.length) return s.slice(slash + 1);
  if (/^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i.test(s)) {
    return s.slice(0, 8);
  }
  return s;
}

function cleanTitleCandidate(raw: unknown): string {
  if (typeof raw !== "string") return "";
  const trimmed = raw.trim();
  if (!trimmed || trimmed.toLowerCase() === "agent_report" || RAW_IDENT_RE.test(trimmed.toLowerCase())) {
    return "";
  }
  return singleLine(trimmed);
}

function firstMeaningfulLine(text: string, skipExitLine = false): string {
  for (const rawLine of text.replace(/\r\n/g, "\n").split("\n")) {
    let line = rawLine.trim();
    if (!line) continue;
    if (skipExitLine) {
      if (EXIT_CODE_LINE_RE.test(line)) continue;
      if (/^command output:$/i.test(line)) continue;
      if (DURATION_LINE_RE.test(line) || LOG_URI_LINE_RE.test(line)) continue;
    }
    line = line.replace(NOTICE_TAG_RE, "").replace(/^[#*\-•>\s]+/, "").replace(/\*\*/g, "").trim();
    if (line) return singleLine(line);
  }
  return "";
}

function parseBackgroundTaskPayload(
  rawText: string,
  metaExitCode: number | undefined
): {
  taskID?: string;
  exitCode?: number;
  failed: boolean;
  body: string;
} {
  const normalized = rawText.replace(/\r\n/g, "\n").trim();
  const lines = normalized ? normalized.split("\n") : [];
  let taskID: string | undefined;
  let failed = false;
  let rest = lines;

  if (lines.length > 0) {
    const headerMatch = TASK_HEADER_RE.exec(lines[0].trim());
    if (headerMatch) {
      taskID = headerMatch[1].trim();
      const verb = headerMatch[2].toLowerCase();
      if (verb === "failed" || verb === "timed out") failed = true;
      rest = lines.slice(1);
    }
  }

  while (rest.length > 0 && (rest[0].trim() === "" || TRUNCATION_PREAMBLE_RE.test(rest[0].trim()))) {
    rest = rest.slice(1);
  }
  if (rest.length > 0 && DURATION_LINE_RE.test(rest[0].trim())) {
    rest = rest.slice(1);
  }
  while (rest.length > 0) {
    const tail = rest[rest.length - 1].trim();
    if (tail === "" || LOG_URI_LINE_RE.test(tail)) {
      rest = rest.slice(0, -1);
      continue;
    }
    break;
  }
  while (rest.length > 0 && rest[0].trim() === "") rest = rest.slice(1);

  let exitCode = metaExitCode;
  let exitLineIdx = -1;
  let cmdOutputIdx = -1;
  let nonEmptySeen = 0;
  for (let i = 0; i < rest.length; i++) {
    const trimmed = rest[i].trim();
    if (!trimmed) continue;
    if (/^command output:$/i.test(trimmed)) {
      cmdOutputIdx = i;
      break;
    }
    if (exitLineIdx < 0 && nonEmptySeen < 6) {
      const m = EXIT_CODE_LINE_RE.exec(trimmed);
      if (m) {
        if (exitCode === undefined) exitCode = Number.parseInt(m[1], 10);
        exitLineIdx = i;
      }
    }
    nonEmptySeen++;
  }
  if (typeof exitCode === "number" && exitCode !== 0) {
    failed = true;
  }

  if (exitCode === 0 && cmdOutputIdx >= 0) {
    let hasMidText = false;
    for (let i = 0; i < cmdOutputIdx; i++) {
      if (i === exitLineIdx) continue;
      if (rest[i].trim() !== "") {
        hasMidText = true;
        break;
      }
    }
    const afterOutput = rest.slice(cmdOutputIdx + 1).join("\n").trim();
    if (!hasMidText && afterOutput) {
      return { taskID, exitCode, failed, body: afterOutput };
    }
  }

  const cleaned = rest.join("\n").trim();
  return { taskID, exitCode, failed, body: cleaned || normalized };
}

function resolveEventKind(
  metaKind: string,
  metaTaskID: string,
  childSessionID: string | undefined,
  metaSubagentTitle: string,
  sender: string,
  rawText: string
): AgentReportKind {
  if (
    metaKind === "background_task" ||
    metaKind === "subagent_report" ||
    metaKind === "schedule" ||
    metaKind === "system_notice"
  ) {
    return metaKind;
  }
  const s = sender.trim();
  const trimmedText = rawText.trim();
  if (metaTaskID || TASK_SENDER_RE.test(s) || TASK_HEADER_RE.test(trimmedText)) {
    return "background_task";
  }
  if (SCHEDULE_SENDER_RE.test(s) || SCHEDULE_BODY_RE.test(trimmedText)) {
    return "schedule";
  }
  if (childSessionID || metaSubagentTitle) {
    return "subagent_report";
  }
  if (s && s.toLowerCase() !== "system" && !s.includes("/")) {
    return "subagent_report";
  }
  return "system_notice";
}

export function resolveAgentReportView(
  part: ToolPart,
  opts?: { subagentTitle?: string }
): AgentReportView {
  const state = part.state;
  const meta = state.status !== "pending" ? state.metadata : undefined;
  const input = (state.input ?? {}) as Record<string, unknown>;
  const sender =
    (typeof meta?.sender === "string" && meta.sender.trim()) ||
    (typeof input.sender === "string" && input.sender.trim()) ||
    "";
  const rawText =
    state.status === "completed"
      ? String(state.output || "")
      : state.status === "error"
        ? String(state.error || "")
        : "";
  const childSessionID =
    (typeof meta?.sessionId === "string" && meta.sessionId.trim()) ||
    (typeof meta?.sessionID === "string" && meta.sessionID.trim()) ||
    undefined;
  const metaKind = typeof meta?.eventKind === "string" ? meta.eventKind.trim() : "";
  const metaTaskID = typeof meta?.taskId === "string" ? meta.taskId.trim() : "";
  const metaSubagentTitle =
    (typeof meta?.subagentTitle === "string" && meta.subagentTitle.trim()) ||
    (opts?.subagentTitle?.trim() ?? "");
  const metaExitCode =
    typeof meta?.exitCode === "number"
      ? meta.exitCode
      : typeof meta?.exit === "number"
        ? meta.exit
        : undefined;

  const kind = resolveEventKind(
    metaKind,
    metaTaskID,
    childSessionID,
    metaSubagentTitle,
    sender,
    rawText
  );
  const titleCandidate = cleanTitleCandidate(state.title);

  if (kind === "background_task") {
    const parsed = parseBackgroundTaskPayload(rawText, metaExitCode);
    const isFailure = state.status === "error" || parsed.failed;
    const taskID = metaTaskID || parsed.taskID || sender;
    const sourceLabel = shortSenderLabel(taskID);
    const lineSummary = firstMeaningfulLine(parsed.body, true);
    const summary = titleCandidate || lineSummary || sourceLabel;
    return {
      kind,
      icon: "console",
      action: isFailure
        ? t("toolCard.actionBackgroundTaskFailed")
        : t("toolCard.actionBackgroundTaskDone"),
      summary,
      sourceLabel,
      body: parsed.body,
      exitCode: parsed.exitCode,
      isFailure,
    };
  }

  if (kind === "subagent_report") {
    const body = rawText.trim();
    const role = metaSubagentTitle || titleCandidate;
    const preview = firstMeaningfulLine(body);
    let summary = role;
    if (role && preview && preview !== role && !preview.startsWith(role)) {
      summary = singleLine(`${role} · ${preview}`, 84);
    } else if (!summary) {
      summary = preview || shortSenderLabel(sender);
    }
    return {
      kind,
      icon: "task",
      action: t("toolCard.actionSubagentReport"),
      summary,
      sourceLabel: role || shortSenderLabel(sender),
      body,
      isFailure: state.status === "error",
      childSessionID,
    };
  }

  if (kind === "schedule") {
    const body = rawText.trim();
    const summary = titleCandidate || firstMeaningfulLine(body) || shortSenderLabel(sender);
    return {
      kind,
      icon: "history",
      action: t("toolCard.actionScheduleNotice"),
      summary,
      sourceLabel: shortSenderLabel(sender),
      body,
      isFailure: state.status === "error",
    };
  }

  const body = rawText.trim();
  const summary = titleCandidate || firstMeaningfulLine(body);
  return {
    kind: "system_notice",
    icon: "comment",
    action: t("toolCard.actionSystemMessage"),
    summary,
    sourceLabel: shortSenderLabel(sender),
    body,
    isFailure: state.status === "error",
  };
}
