// web/src/components/timeline/shell-command-summary.ts
import type { MessagePart, ToolPart } from "../../services/sse-types";
import { stripRootPrefix, workspace } from "../../store/workspace";
import { isAttentionToolPart } from "./context-activity-parts";
import { isReadTool, isSearchOrListTool, isShellTool } from "./tool-taxonomy";
import {
  extractLogicalShellLines,
  hasUnquotedShellControl,
  isPureReadOnlySetupLine,
  SEARCH_VALUE_FLAGS,
  shortBasename,
  splitTopLevelPipeStages,
  stripShellBoilerplate,
  summarizeCommandStem as summarizeCommandStemCore,
  summarizeScriptLines,
  tokenizeShellWords,
  unquoteShellWord,
} from "./shell-command-stems";

export { stripShellBoilerplate };

export interface ShellCommandIntent {
  kind: "read" | "search" | "list" | "ssh" | "command";
  summary: string;
  compactCommand: string;
  targetFile?: string;
  lineRange?: string;
  searchPattern?: string;
  searchPath?: string;
  sshHost?: string;
  sshRemoteCommand?: string;
  // A compact stem can omit setup lines, pipelines or chained operations.
  // Only label the whole step as a single action when the source supports it.
  isCompound?: boolean;
  isReadOnlyExploration: boolean;
}

const SSH_NO_ARG_FLAGS_RE = /^-[1246AaCfGgKkMNnqsTtVvXxYy]+$/;
const SSH_ARG_FLAG_EXACT_RE = /^-[bcDEeFIiJLlmOopQRSWw]$/;
const SSH_ARG_FLAG_INLINE_RE = /^-[bcDEeFIiJLlmOopQRSWw].+/;
const NL_VALUE_FLAGS = new Set(["-b", "-d", "-f", "-h", "-i", "-l", "-n", "-s", "-v", "-w"]);
const SED_RANGE_EXPR_RE = /^(\d+)(?:,\s*(\d+|\$))?p(?:\s*;\s*\d+q)?$/;

function normalizeDisplayPath(rawPath: string): string {
  const cleaned = unquoteShellWord(rawPath).trim();
  if (!cleaned) return "";
  return stripRootPrefix(cleaned, workspace.rootDir) ?? cleaned;
}

function parseSshIntent(compact: string): ShellCommandIntent | null {
  if (!/^ssh\s+/.test(compact)) return null;
  const tokens = tokenizeShellWords(compact);
  if (tokens[0] !== "ssh") return null;

  let i = 1;
  while (i < tokens.length) {
    const tok = tokens[i];
    if (tok === "--") {
      i++;
      break;
    }
    if (SSH_ARG_FLAG_EXACT_RE.test(tok)) {
      i += 2;
      continue;
    }
    if (SSH_ARG_FLAG_INLINE_RE.test(tok) || SSH_NO_ARG_FLAGS_RE.test(tok) || tok.startsWith("-")) {
      i++;
      continue;
    }
    break;
  }

  const host = tokens[i];
  if (!host) return null;
  const remoteRaw = tokens.slice(i + 1).join(" ").trim();
  const remoteClean = remoteRaw ? stripShellBoilerplate(unquoteShellWord(remoteRaw)) : "";
  const summary = remoteClean ? `${host} · ${remoteClean}` : host;
  return {
    kind: "ssh",
    sshHost: host,
    sshRemoteCommand: remoteClean || undefined,
    summary,
    compactCommand: remoteClean ? `ssh ${host} '${remoteClean}'` : `ssh ${host}`,
    isReadOnlyExploration: false,
  };
}

function extractSingleFileFromSourceStage(tokens: string[]): string | null {
  if (tokens.length < 2) return null;
  const cmd = shortBasename(tokens[0]);
  if (cmd !== "nl" && cmd !== "cat" && cmd !== "bat") return null;
  const files: string[] = [];
  for (let i = 1; i < tokens.length; i++) {
    const tok = tokens[i];
    if (cmd === "nl" && NL_VALUE_FLAGS.has(tok)) {
      i++;
      continue;
    }
    if (tok.startsWith("-")) continue;
    files.push(tok);
  }
  return files.length === 1 ? files[0] : null;
}

function parseSedRangeStage(tokens: string[]): { range: string; file?: string } | null {
  if (tokens.length < 3 || shortBasename(tokens[0]) !== "sed") return null;
  let quiet = false;
  let expr: string | undefined;
  const positional: string[] = [];
  for (let i = 1; i < tokens.length; i++) {
    const tok = tokens[i];
    if (tok === "-n" || tok === "--quiet" || tok === "--silent") {
      quiet = true;
      continue;
    }
    if (/^-[a-zA-Z]*n[a-zA-Z]*$/.test(tok)) {
      quiet = true;
      continue;
    }
    if ((tok === "-e" || tok === "--expression") && i + 1 < tokens.length) {
      expr = expr ?? tokens[++i];
      continue;
    }
    if (tok === "-f" || tok === "--file" || tok === "-i" || tok.startsWith("-i")) return null;
    if (tok.startsWith("-")) continue;
    if (expr === undefined) expr = tok;
    else positional.push(tok);
  }
  if (!quiet || !expr || positional.length > 1) return null;
  const match = SED_RANGE_EXPR_RE.exec(unquoteShellWord(expr).trim());
  if (!match) return null;
  const start = match[1];
  const end = match[2] === "$" ? "end" : match[2];
  const range = end && end !== start ? `${start}-${end}` : start;
  return { range, file: positional[0] };
}

function parseReadIntent(compact: string): ShellCommandIntent | null {
  if (!hasUnquotedShellControl(compact, true)) {
    const stages = splitTopLevelPipeStages(compact);
    if (stages.length === 2) {
      const srcFile = extractSingleFileFromSourceStage(tokenizeShellWords(stages[0]));
      const sed = parseSedRangeStage(tokenizeShellWords(stages[1]));
      if (srcFile && sed && !sed.file) {
        const targetFile = normalizeDisplayPath(srcFile);
        if (targetFile) {
          const base = shortBasename(targetFile);
          return {
            kind: "read",
            targetFile,
            lineRange: sed.range,
            summary: `${base}:${sed.range}`,
            compactCommand: compact,
            isReadOnlyExploration: true,
          };
        }
      }
    } else if (stages.length === 1) {
      const sed = parseSedRangeStage(tokenizeShellWords(stages[0]));
      if (sed?.file && !sed.file.startsWith("-")) {
        const targetFile = normalizeDisplayPath(sed.file);
        if (targetFile) {
          const base = shortBasename(targetFile);
          return {
            kind: "read",
            targetFile,
            lineRange: sed.range,
            summary: `${base}:${sed.range}`,
            compactCommand: compact,
            isReadOnlyExploration: true,
          };
        }
      }
    }
  }

  if (hasUnquotedShellControl(compact, false)) return null;
  const tokens = tokenizeShellWords(compact);
  if (tokens.length < 2) return null;
  const cmd = tokens[0];

  if (cmd === "cat" || cmd === "bat") {
    const files: string[] = [];
    for (let i = 1; i < tokens.length; i++) {
      const tok = tokens[i];
      if (tok.startsWith("-")) continue;
      files.push(tok);
    }
    if (files.length === 1) {
      const targetFile = normalizeDisplayPath(files[0]);
      if (!targetFile) return null;
      return {
        kind: "read",
        targetFile,
        summary: shortBasename(targetFile),
        compactCommand: compact,
        isReadOnlyExploration: true,
      };
    }
    return null;
  }

  if (cmd === "head" || cmd === "tail") {
    let count: string | undefined;
    const files: string[] = [];
    for (let i = 1; i < tokens.length; i++) {
      const tok = tokens[i];
      if (tok === "-f" || tok === "-F" || tok === "--follow") return null;
      if ((tok === "-n" || tok === "-c") && i + 1 < tokens.length) {
        count = tokens[++i].replace(/^\+/, "");
        continue;
      }
      const inlineNum = /^-(?:n)?(\d+)$/.exec(tok);
      if (inlineNum) {
        count = inlineNum[1];
        continue;
      }
      if (tok.startsWith("-")) continue;
      files.push(tok);
    }
    if (files.length === 1) {
      const targetFile = normalizeDisplayPath(files[0]);
      if (!targetFile) return null;
      const lineRange = count ? (cmd === "head" ? `1-${count}` : `tail ${count}`) : undefined;
      const base = shortBasename(targetFile);
      return {
        kind: "read",
        targetFile,
        lineRange,
        summary: lineRange ? `${base}:${lineRange}` : base,
        compactCommand: compact,
        isReadOnlyExploration: true,
      };
    }
  }

  return null;
}

function parseSearchOrListIntent(compact: string): ShellCommandIntent | null {
  if (hasUnquotedShellControl(compact, false)) return null;
  const tokens = tokenizeShellWords(compact);
  if (tokens.length === 0) return null;

  const isGitGrep = tokens[0] === "git" && tokens[1] === "grep";
  const isSearchBin =
    isGitGrep ||
    tokens[0] === "rg" ||
    tokens[0] === "ripgrep" ||
    tokens[0] === "grep" ||
    tokens[0] === "egrep" ||
    tokens[0] === "fgrep";

  if (isSearchBin) {
    const startIdx = isGitGrep ? 2 : 1;
    if (tokens.slice(startIdx).includes("--files")) {
      const pathArg = tokens.slice(startIdx).find((t) => !t.startsWith("-"));
      const cleanPath = pathArg ? normalizeDisplayPath(pathArg) : "";
      return {
        kind: "list",
        searchPath: cleanPath || undefined,
        summary: cleanPath ? shortBasename(cleanPath) : compact,
        compactCommand: compact,
        isReadOnlyExploration: true,
      };
    }

    let explicitPattern: string | undefined;
    let positionalPattern: string | undefined;
    const paths: string[] = [];
    let afterDoubleDash = false;

    for (let i = startIdx; i < tokens.length; i++) {
      const tok = tokens[i];
      if (!afterDoubleDash && tok === "--") {
        afterDoubleDash = true;
        continue;
      }
      if (!afterDoubleDash) {
        if (tok === "-f" || tok === "--file" || tok.startsWith("--file=")) {
          return null;
        }
        if ((tok === "-e" || tok === "--regexp") && i + 1 < tokens.length) {
          explicitPattern = explicitPattern ?? tokens[++i];
          continue;
        }
        if (tok.startsWith("-e") && tok.length > 2) {
          explicitPattern = explicitPattern ?? tok.slice(2);
          continue;
        }
        if (tok.startsWith("--regexp=")) {
          explicitPattern = explicitPattern ?? tok.slice("--regexp=".length);
          continue;
        }
        if (SEARCH_VALUE_FLAGS.has(tok)) {
          i++;
          continue;
        }
        if (tok.startsWith("-")) continue;
      }
      if (explicitPattern === undefined && positionalPattern === undefined) {
        positionalPattern = tok;
      } else {
        paths.push(tok);
      }
    }

    const pattern = (explicitPattern ?? positionalPattern)?.trim();
    if (pattern) {
      const cleanPaths = paths
        .map(normalizeDisplayPath)
        .filter((p) => p && p !== "." && p !== "./");
      const searchPath = cleanPaths[0];
      const summary = searchPath
        ? `"${pattern}" (${shortBasename(searchPath)})`
        : `"${pattern}"`;
      return {
        kind: "search",
        searchPattern: pattern,
        searchPath,
        summary,
        compactCommand: compact,
        isReadOnlyExploration: true,
      };
    }
  }

  if (tokens[0] === "ls" || tokens[0] === "tree" || tokens[0] === "pwd") {
    const target = tokens.slice(1).find((t) => !t.startsWith("-"));
    const cleanTarget = target ? normalizeDisplayPath(target) : "";
    return {
      kind: "list",
      searchPath: cleanTarget || undefined,
      summary: cleanTarget ? shortBasename(cleanTarget) : compact,
      compactCommand: compact,
      isReadOnlyExploration: true,
    };
  }

  if (tokens[0] === "find" || tokens[0] === "fd") {
    if (tokens.some((t) => t === "-exec" || t === "-execdir" || t === "-delete" || t === "-ok")) {
      return null;
    }
    return {
      kind: "list",
      summary: compact,
      compactCommand: compact,
      isReadOnlyExploration: true,
    };
  }

  if (
    tokens[0] === "git" &&
    (tokens[1] === "status" ||
      tokens[1] === "diff" ||
      tokens[1] === "log" ||
      tokens[1] === "show" ||
      tokens[1] === "rev-parse" ||
      tokens[1] === "blame")
  ) {
    return {
      kind: "command",
      summary: `git ${tokens[1]}`,
      compactCommand: compact,
      isReadOnlyExploration: true,
    };
  }

  return null;
}

const tryParseReadSummary = (line: string): string | null => parseReadIntent(line)?.summary ?? null;

export function summarizeCommandStem(rawLine: string): string {
  return summarizeCommandStemCore(rawLine, tryParseReadSummary);
}

export function analyzeShellCommand(rawCommand: string): ShellCommandIntent {
  const trimmed = (rawCommand || "").trim();
  if (!trimmed) {
    return {
      kind: "command",
      summary: "",
      compactCommand: "",
      isReadOnlyExploration: false,
    };
  }
  const logicalLines = extractLogicalShellLines(trimmed);
  const nonSetupLines = logicalLines.filter((line) => !isPureReadOnlySetupLine(line));
  const activeLines = nonSetupLines.length > 0 ? nonSetupLines : logicalLines;
  const firstLine = activeLines[0] ?? trimmed;
  const isMultiLine = activeLines.length > 1;
  const compact = stripShellBoilerplate(firstLine);

  if (!isMultiLine) {
    const sshIntent = parseSshIntent(compact);
    if (sshIntent) return sshIntent;

    const readIntent = parseReadIntent(compact);
    if (readIntent) return readIntent;

    const searchOrListIntent = parseSearchOrListIntent(compact);
    if (searchOrListIntent) return searchOrListIntent;
  }

  const baseCmd = compact || firstLine;
  const summary =
    summarizeScriptLines(activeLines, tryParseReadSummary, 0) ||
    summarizeCommandStem(baseCmd);
  return {
    kind: "command",
    summary,
    compactCommand: baseCmd,
    isCompound: isMultiLine || hasUnquotedShellControl(baseCmd),
    isReadOnlyExploration: false,
  };
}

export function isFoldableExplorationStep(
  part: MessagePart,
  extractCmd: (p: ToolPart) => string
): part is ToolPart {
  if (part.type !== "tool") return false;
  const toolPart = part as ToolPart;
  const status = toolPart.state.status;
  if (status !== "completed" && status !== "running" && status !== "pending") {
    return false;
  }
  if (Boolean(isAttentionToolPart(toolPart))) return false;
  if (isReadTool(toolPart.tool) || isSearchOrListTool(toolPart.tool)) return true;
  if (isShellTool(toolPart.tool)) {
    return analyzeShellCommand(extractCmd(toolPart)).isReadOnlyExploration;
  }
  return false;
}

function isPendingUnresolvedShellStep(
  part: MessagePart,
  extractCmd: (p: ToolPart) => string
): part is ToolPart {
  if (part.type !== "tool") return false;
  const toolPart = part as ToolPart;
  return (
    toolPart.state.status === "pending" &&
    isShellTool(toolPart.tool) &&
    !extractCmd(toolPart).trim()
  );
}

export type ActivityStepWindowItem =
  | { kind: "part"; part: MessagePart }
  | { kind: "exploration-fold"; key: string; parts: ToolPart[] };

const partItemCache = new WeakMap<MessagePart, { kind: "part"; part: MessagePart }>();

function wrapPartItem(part: MessagePart): { kind: "part"; part: MessagePart } {
  let item = partItemCache.get(part);
  if (!item) {
    item = { kind: "part", part };
    partItemCache.set(part, item);
  }
  return item;
}

export function stabilizeActivityStepItems(
  prev: ActivityStepWindowItem[] | undefined,
  next: ActivityStepWindowItem[]
): ActivityStepWindowItem[] {
  if (!prev || prev.length === 0) return next;
  let reusedAll = prev.length === next.length;
  const stabilized = next.map((item, idx) => {
    const prior = prev[idx];
    if (!prior || prior.kind !== item.kind) {
      reusedAll = false;
      return item;
    }
    if (item.kind === "part" && prior.kind === "part") {
      if (prior.part === item.part) return prior;
      reusedAll = false;
      return item;
    }
    if (item.kind === "exploration-fold" && prior.kind === "exploration-fold") {
      if (prior.key === item.key) return prior;
      reusedAll = false;
      return item;
    }
    reusedAll = false;
    return item;
  });
  return reusedAll ? prev : stabilized;
}

export function groupVisibleActivitySteps(
  parts: MessagePart[],
  extractCmd: (p: ToolPart) => string,
  disableFold = false
): ActivityStepWindowItem[] {
  if (disableFold || parts.length < 2) {
    return parts.map(wrapPartItem);
  }
  const out: ActivityStepWindowItem[] = [];
  let run: ToolPart[] = [];

  const flushRun = () => {
    if (run.length === 0) return;
    if (run.length === 1) {
      out.push(wrapPartItem(run[0]));
    } else {
      out.push({
        kind: "exploration-fold",
        key: `fold:${run[0].id}`,
        parts: run,
      });
    }
    run = [];
  };

  for (let i = 0; i < parts.length; i++) {
    const part = parts[i];
    if (
      isFoldableExplorationStep(part, extractCmd) ||
      (i === parts.length - 1 &&
        run.length > 0 &&
        isPendingUnresolvedShellStep(part, extractCmd))
    ) {
      run.push(part);
    } else {
      flushRun();
      out.push(wrapPartItem(part));
    }
  }
  flushRun();
  return out;
}
