// web/src/components/timeline/shell-command-stems.ts
// Shell command tokenization, boilerplate stripping, multi-line script extraction,
// and concise pipeline/stem summarization shared by `shell-command-summary.ts`.

const LEADING_BOILERPLATE_RE =
  /^(?:(?:cd|pushd)\s+(?:'[^']*'|"[^"]*"|[^\s;&|]+)(?:\s+>\s*\/dev\/null(?:\s+2>&1)?)?|set(?:\s+(?:[-+][A-Za-z]*o\s+[A-Za-z0-9_-]+|[-+][A-Za-z]+))+|shopt\s+(?:-[a-zA-Z]+\s+)*[A-Za-z0-9_]+(?:\s+[A-Za-z0-9_]+)*)\s*(?:&&|;)\s*/;

const TRAILING_PIPE_NOISE_RE =
  /(?:\s+2>&1|\s+2>\/dev\/null|\s*\|\s*(?:head|tail)(?:\s+-(?:n\s*\d+|c\s*\d+|\d+))?|\s*\|\s*cat)\s*$/;

const PURE_SET_LINE_RE = /^set(?:\s+(?:[-+][A-Za-z]*o\s+[A-Za-z0-9_-]+|[-+][A-Za-z]+))+$/;
const PURE_SHOPT_LINE_RE = /^shopt\s+(?:-[a-zA-Z]+\s+)*[A-Za-z0-9_]+(?:\s+[A-Za-z0-9_]+)*$/;

export const SEARCH_VALUE_FLAGS = new Set([
  "-e", "--regexp",
  "-g", "--glob", "--iglob",
  "-t", "--type", "--type-add", "--type-not",
  "-A", "--after-context",
  "-B", "--before-context",
  "-C", "--context",
  "-m", "--max-count",
  "--max-depth", "--max-filesize",
  "--encoding", "--color", "--colors",
  "--path-separator", "--sort", "--sortr",
  "--threads", "-j",
  "--include", "--exclude", "--exclude-dir",
]);

const PKG_MANAGERS = new Set(["npm", "pnpm", "yarn", "bun", "npx", "pnpx", "bunx"]);
const PKG_VALUE_FLAGS = new Set(["--prefix", "-C", "--cwd", "--workspace", "-w", "--filter", "-F", "--config"]);
const SUBCMD_CLIS = new Set([
  "go", "git", "cargo", "docker", "podman", "kubectl", "helm", "terraform", "make", "cmake",
  "gradle", "gradlew", "mvn", "dotnet", "poetry", "uv", "pip", "pip3", "brew",
  "systemctl", "launchctl", "service", "supervisorctl", "wails", "gh", "glab", "gcloud", "aws", "az",
  "rustup", "flutter", "pod", "swift", "xcodebuild",
  "pg_ctl", "prisma", "alembic", "goose", "atlas", "fly", "wrangler", "vercel", "supabase",
  "composer", "mix", "bundle", "rails", "rake", "just", "mise", "asdf", "nix",
]);
const SUBCMD_VALUE_FLAGS = new Set([
  "-C", "-c", "--git-dir", "--work-tree", "-f", "--file", "-n", "--namespace", "--context",
  "-D", "-l", "-o", "--profile", "--project",
]);
const COMPOSE_SUBCMDS = new Set(["compose", "buildx", "container", "image", "volume", "network", "system"]);
const INTERPRETERS = new Set([
  "node", "python", "python3", "bash", "sh", "zsh", "ruby", "perl", "php",
  "tsx", "ts-node", "deno", "pwsh", "powershell",
]);
const POSIX_SHELLS = new Set(["bash", "sh", "zsh"]);
const SHELL_WRAPPERS = new Set(["sudo", "env", "nohup", "time", "nice", "command", "exec", "stdbuf", "builtin"]);
const LEADING_CONTROL_WORDS = new Set(["if", "elif", "then", "else", "while", "until", "do", "!", "{", "("]);
const IGNORED_BUILTINS = new Set([
  "cd", "pushd", "popd", "true", "false", ":",
  "set", "shopt", "unset", "export", "local", "declare", "typeset", "readonly",
  "trap", "umask", "ulimit", "shift",
  "exit", "return", "break", "continue",
  "then", "else", "elif", "fi", "do", "done", "esac", "in", "for", "case", "select", "function",
  "{", "}", "(", ")", ";;", "source", ".",
]);
const LOW_SIGNAL_COMMANDS = new Set([
  "echo", "printf", "test", "[", "[[", "sleep", "pwd", "mkdir", "mktemp", "touch",
  "basename", "dirname", "realpath", "readlink", "date", "which", "type", "stat",
  "cat", "head", "tail", "wc", "tee", "sort", "uniq", "cut", "tr", "wait",
]);
const PIPE_PASSTHROUGH_SOURCES = new Set(["cat", "echo", "printf", "yes"]);
const TEST_RUNNERS = new Set(["pytest", "vitest", "jest", "playwright", "mocha", "ava"]);

export function unquoteShellWord(word: string): string {
  const trimmed = word.trim();
  if (trimmed.length >= 2) {
    if (trimmed.startsWith("'") && trimmed.endsWith("'")) {
      return trimmed.slice(1, -1).replace(/'\\''/g, "'");
    }
    if (trimmed.startsWith('"') && trimmed.endsWith('"')) {
      return trimmed.slice(1, -1).replace(/\\(["\\$`])/g, "$1");
    }
  }
  return trimmed;
}

export function tokenizeShellWords(line: string): string[] {
  const tokens: string[] = [];
  let current = "";
  let quote: "'" | '"' | null = null;
  let cmdSubDepth = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === quote) {
        quote = null;
        if (cmdSubDepth > 0) current += ch;
      } else if (ch === "\\" && quote === '"' && i + 1 < line.length) {
        current += cmdSubDepth > 0 ? ch + line[++i] : line[++i];
      } else {
        current += ch;
      }
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      if (cmdSubDepth > 0) current += ch;
      continue;
    }
    if (ch === "\\" && i + 1 < line.length) {
      current += cmdSubDepth > 0 ? ch + line[++i] : line[++i];
      continue;
    }
    if (ch === "$" && line[i + 1] === "(") {
      cmdSubDepth++;
      current += "$(";
      i++;
      continue;
    }
    if (cmdSubDepth > 0) {
      if (ch === "(") cmdSubDepth++;
      else if (ch === ")") cmdSubDepth--;
      current += ch;
      continue;
    }
    if (/\s/.test(ch)) {
      if (current.length > 0) {
        tokens.push(current);
        current = "";
      }
      continue;
    }
    current += ch;
  }
  if (current.length > 0) tokens.push(current);
  return tokens;
}

export function hasUnquotedShellControl(line: string, allowSinglePipe = false): boolean {
  let quote: "'" | '"' | null = null;
  let pipeCount = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === quote) quote = null;
      else if (ch === "\\" && quote === '"') i++;
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }
    if (ch === "\\") {
      i++;
      continue;
    }
    if (ch === ";" || ch === "`" || ch === ">" || ch === "<") return true;
    if (ch === "$" && line[i + 1] === "(") return true;
    if (ch === "&") return true;
    if (ch === "|") {
      if (line[i + 1] === "|") return true;
      pipeCount++;
      if (!allowSinglePipe || pipeCount > 1) return true;
    }
  }
  return false;
}

export function shortBasename(p: string): string {
  const clean = p.replace(/[/\\]+$/, "");
  const parts = clean.split(/[/\\]/).filter(Boolean);
  return parts.length ? parts[parts.length - 1] : p;
}

export function stripShellBoilerplate(rawLine: string): string {
  let cur = rawLine.trim();
  for (let i = 0; i < 6; i++) {
    const next = cur.replace(LEADING_BOILERPLATE_RE, "").trim();
    if (!next || next === cur) break;
    cur = next;
  }
  for (let i = 0; i < 4; i++) {
    const next = cur.replace(TRAILING_PIPE_NOISE_RE, "").trim();
    if (!next || next === cur) break;
    cur = next;
  }
  return cur;
}

function advanceQuoteState(line: string, startQuote: "'" | '"' | null): "'" | '"' | null {
  let quote = startQuote;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === quote) quote = null;
      else if (ch === "\\" && quote === '"') i++;
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }
    if (ch === "\\") {
      i++;
      continue;
    }
    if (ch === "#" && (i === 0 || /\s/.test(line[i - 1]))) break;
  }
  return quote;
}

function findUnquotedHeredocDelimiters(line: string): Array<{ delimiter: string; stripTabs: boolean }> {
  const out: Array<{ delimiter: string; stripTabs: boolean }> = [];
  let quote: "'" | '"' | null = null;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      if (ch === quote) quote = null;
      else if (ch === "\\" && quote === '"') i++;
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      continue;
    }
    if (ch === "\\") {
      i++;
      continue;
    }
    if (ch === "#" && (i === 0 || /\s/.test(line[i - 1]))) break;
    if (ch === "<" && line[i + 1] === "<" && line[i + 2] !== "<") {
      let j = i + 2;
      let stripTabs = false;
      if (line[j] === "-") {
        stripTabs = true;
        j++;
      }
      while (j < line.length && /[ \t]/.test(line[j])) j++;
      let delim = "";
      if (line[j] === "'" || line[j] === '"') {
        const q = line[j++];
        const start = j;
        while (j < line.length && line[j] !== q) j++;
        if (j < line.length) {
          delim = line.slice(start, j);
          j++;
        }
      } else {
        if (line[j] === "\\") j++;
        const start = j;
        while (j < line.length && /[A-Za-z0-9_-]/.test(line[j])) j++;
        delim = line.slice(start, j);
      }
      if (delim) out.push({ delimiter: delim, stripTabs });
      i = j - 1;
    }
  }
  return out;
}

function endsWithLineContinuation(line: string): boolean {
  let slashes = 0;
  for (let i = line.length - 1; i >= 0 && line[i] === "\\"; i--) slashes++;
  return slashes % 2 === 1;
}

export function extractLogicalShellLines(rawCommand: string): string[] {
  const rawLines = rawCommand.split(/\r?\n/);
  const logical: string[] = [];
  const pendingHeredocs: Array<{ delimiter: string; stripTabs: boolean }> = [];
  let continued = "";
  let openQuote: "'" | '"' | null = null;

  for (const rawLine of rawLines) {
    if (pendingHeredocs.length > 0 && !openQuote) {
      const target = pendingHeredocs[0];
      const check = target.stripTabs ? rawLine.replace(/^\t+/, "") : rawLine;
      if (check.trimEnd() === target.delimiter) {
        pendingHeredocs.shift();
      }
      continue;
    }

    if (openQuote) {
      continued = `${continued}\n${rawLine}`;
      openQuote = advanceQuoteState(rawLine, openQuote);
      if (openQuote) continue;
      const done = continued.trim();
      continued = "";
      if (done) {
        for (const hd of findUnquotedHeredocDelimiters(done)) pendingHeredocs.push(hd);
        logical.push(done);
      }
      continue;
    }

    const trimmed = rawLine.trim();
    if (!continued && (!trimmed || trimmed.startsWith("#"))) continue;

    const nextQuote = advanceQuoteState(trimmed, null);
    if (nextQuote) {
      continued = continued ? `${continued} ${trimmed}` : trimmed;
      openQuote = nextQuote;
      continue;
    }

    if (endsWithLineContinuation(trimmed)) {
      continued += `${continued ? " " : ""}${trimmed.slice(0, -1).trimEnd()}`;
      continue;
    }

    const full = continued ? `${continued} ${trimmed}`.trim() : trimmed;
    continued = "";
    if (!full || full.startsWith("#")) continue;

    for (const hd of findUnquotedHeredocDelimiters(full)) {
      pendingHeredocs.push(hd);
    }
    logical.push(full);
  }
  if (continued.trim()) logical.push(continued.trim());
  return logical;
}

export function isPureReadOnlySetupLine(line: string): boolean {
  const trimmed = line.trim();
  if (!trimmed || trimmed.startsWith("#")) return true;
  if (PURE_SET_LINE_RE.test(trimmed) || PURE_SHOPT_LINE_RE.test(trimmed)) return true;
  if (!hasUnquotedShellControl(trimmed, false)) {
    const tokens = tokenizeShellWords(trimmed);
    if (tokens.length >= 1 && (tokens[0] === "cd" || tokens[0] === "pushd" || tokens[0] === "popd")) {
      return true;
    }
  }
  return false;
}

function splitTopLevelShellUnits(line: string, splitSinglePipe: boolean): string[] {
  const units: string[] = [];
  let cur = "";
  let quote: "'" | '"' | null = null;
  let cmdSubDepth = 0;
  for (let i = 0; i < line.length; i++) {
    const ch = line[i];
    if (quote) {
      cur += ch;
      if (ch === quote) quote = null;
      else if (ch === "\\" && quote === '"' && i + 1 < line.length) cur += line[++i];
      continue;
    }
    if (ch === "'" || ch === '"') {
      quote = ch;
      cur += ch;
      continue;
    }
    if (ch === "\\" && i + 1 < line.length) {
      cur += ch + line[++i];
      continue;
    }
    if (ch === "$" && line[i + 1] === "(") {
      cmdSubDepth++;
      cur += "$(";
      i++;
      continue;
    }
    if (cmdSubDepth > 0) {
      if (ch === "(") cmdSubDepth++;
      else if (ch === ")") cmdSubDepth--;
      cur += ch;
      continue;
    }
    if (ch === "#" && (i === 0 || /\s/.test(line[i - 1]))) {
      break;
    }
    if (ch === ";") {
      if (cur.trim()) units.push(cur.trim());
      cur = "";
      continue;
    }
    if ((ch === "&" && line[i + 1] === "&") || (ch === "|" && line[i + 1] === "|")) {
      if (cur.trim()) units.push(cur.trim());
      cur = "";
      i++;
      continue;
    }
    if (splitSinglePipe && ch === "|") {
      if (cur.trim()) units.push(cur.trim());
      cur = "";
      continue;
    }
    cur += ch;
  }
  if (cur.trim()) units.push(cur.trim());
  return units;
}

export function splitTopLevelPipeStages(pipeline: string): string[] {
  return splitTopLevelShellUnits(pipeline, true);
}

function truncateText(text: string, maxLen: number): string {
  return text.length > maxLen ? `${text.slice(0, maxLen - 1)}…` : text;
}

function isVariableToken(tok: string): boolean {
  return tok.startsWith("$") || tok.includes("$(") || tok.includes("`");
}

function summarizeSearchSegment(tokens: string[], startIdx: number, binLabel: string): string {
  let explicitPattern: string | undefined;
  let positionalPattern: string | undefined;
  let afterDoubleDash = false;
  for (let i = startIdx; i < tokens.length; i++) {
    const tok = tokens[i];
    if (!afterDoubleDash && tok === "--") {
      afterDoubleDash = true;
      continue;
    }
    if (!afterDoubleDash) {
      if (tok === "--files") return `${binLabel} --files`;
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
      break;
    }
  }
  const pat = (explicitPattern ?? positionalPattern)?.trim();
  return pat && !isVariableToken(pat) ? `${binLabel} "${truncateText(pat, 24)}"` : binLabel;
}

function summarizeCurlSegment(tokens: string[], startIdx: number): string {
  for (let i = startIdx; i < tokens.length; i++) {
    const tok = tokens[i];
    if (/^https?:\/\//i.test(tok) && !isVariableToken(tok)) {
      // A compact title must not promote URL credentials or query tokens.
      try {
        const url = new URL(tok);
        return `curl ${truncateText(url.host + url.pathname.replace(/\/$/, ""), 28)}`;
      } catch {
        return "curl";
      }
    }
  }
  return "curl";
}

function summarizePsqlSegment(tokens: string[], startIdx: number): string {
  for (let i = startIdx; i < tokens.length; i++) {
    const tok = tokens[i];
    if ((tok === "-f" || tok === "--file") && i + 1 < tokens.length && !isVariableToken(tokens[i + 1])) {
      return `psql ${shortBasename(tokens[i + 1])}`;
    }
  }
  return "psql";
}

interface StemEntry {
  text: string;
  lowSignal: boolean;
}

function summarizeSingleSegment(
  segment: string,
  tryParseReadSummary: ((line: string) => string | null) | undefined,
  depth: number
): StemEntry | null {
  const cleaned = segment.replace(/^\s*[{(]+\s*/, "").replace(/\s*[})]+\s*$/, "");
  const tokens = tokenizeShellWords(cleaned);
  let i = 0;
  while (i < tokens.length) {
    const tok = tokens[i];
    if (LEADING_CONTROL_WORDS.has(tok)) {
      i++;
      continue;
    }
    if (/^[A-Za-z_][A-Za-z0-9_]*=/.test(tok)) {
      i++;
      continue;
    }
    if (SHELL_WRAPPERS.has(tok)) {
      i++;
      while (i < tokens.length && (tokens[i].startsWith("-") || /^[A-Za-z_][A-Za-z0-9_]*=/.test(tokens[i]))) {
        i++;
      }
      continue;
    }
    if (tok === "timeout" && i + 2 < tokens.length) {
      i += 2;
      continue;
    }
    break;
  }
  if (i >= tokens.length) return null;

  const rawBin = tokens[i++];
  if (/^[<>0-9]+$/.test(rawBin) || isVariableToken(rawBin)) return null;
  const binName = shortBasename(rawBin).replace(/\.(?:exe|cmd|bat)$/i, "");
  const lower = binName.toLowerCase();
  if (!binName || IGNORED_BUILTINS.has(lower)) return null;

  if (PKG_MANAGERS.has(lower)) {
    const pos: string[] = [];
    while (i < tokens.length && pos.length < 2) {
      const tok = tokens[i++];
      if (PKG_VALUE_FLAGS.has(tok)) {
        i++;
        continue;
      }
      if (tok.startsWith("-") || isVariableToken(tok)) continue;
      pos.push(tok);
    }
    if ((pos[0] === "run" || pos[0] === "exec") && pos[1]) {
      return { text: `${binName} ${pos[0]} ${pos[1]}`, lowSignal: false };
    }
    return { text: pos[0] ? `${binName} ${pos[0]}` : binName, lowSignal: false };
  }

  if (SUBCMD_CLIS.has(lower)) {
    const pos: string[] = [];
    while (i < tokens.length && pos.length < 2) {
      const tok = tokens[i++];
      if (SUBCMD_VALUE_FLAGS.has(tok) || (tok === "-p" && lower !== "git")) {
        i++;
        continue;
      }
      if (tok.startsWith("-") || isVariableToken(tok)) continue;
      if (lower === "make" && tok.includes("=")) continue;
      pos.push(tok);
      if (pos.length === 1 && !COMPOSE_SUBCMDS.has(tok)) break;
    }
    if (pos.length >= 2) return { text: `${binName} ${pos[0]} ${pos[1]}`, lowSignal: false };
    if (pos[0]) return { text: `${binName} ${pos[0]}`, lowSignal: false };
    return { text: binName, lowSignal: false };
  }

  if (INTERPRETERS.has(lower)) {
    while (i < tokens.length) {
      const tok = tokens[i++];
      if (POSIX_SHELLS.has(lower) && /^[-+][a-zA-Z]*o$/.test(tok) && i < tokens.length) {
        i++;
        continue;
      }
      if (POSIX_SHELLS.has(lower) && /^-[a-zA-Z]*c$/.test(tok) && i < tokens.length && depth < 2) {
        const inner = summarizeScriptLines(extractLogicalShellLines(tokens[i]), tryParseReadSummary, depth + 1);
        if (inner) return { text: inner, lowSignal: false };
        return { text: binName, lowSignal: false };
      }
      if (tok === "-c" || tok === "-e" || tok === "-Command" ||
        (lower === "node" && /^(?:-p|-pe|-ep|--eval|--print)$/.test(tok))) {
        return { text: binName, lowSignal: false };
      }
      if (tok === "-m" && i < tokens.length && !isVariableToken(tokens[i])) {
        return { text: `${binName} -m ${tokens[i]}`, lowSignal: false };
      }
      if (tok.startsWith("-") || tok.startsWith("+") || isVariableToken(tok)) continue;
      return { text: `${binName} ${shortBasename(tok)}`, lowSignal: false };
    }
    return { text: binName, lowSignal: false };
  }

  if (lower === "rg" || lower === "ripgrep" || lower === "grep" || lower === "egrep" || lower === "fgrep") {
    return { text: summarizeSearchSegment(tokens, i, binName), lowSignal: false };
  }

  if (lower === "curl") return { text: summarizeCurlSegment(tokens, i), lowSignal: false };
  if (lower === "psql") return { text: summarizePsqlSegment(tokens, i), lowSignal: false };

  if (TEST_RUNNERS.has(lower)) {
    for (let j = i; j < tokens.length; j++) {
      const tok = tokens[j];
      if (tok.startsWith("-") || isVariableToken(tok)) continue;
      return { text: `${binName} ${shortBasename(tok)}`, lowSignal: false };
    }
    return { text: binName, lowSignal: false };
  }

  if (lower === "ls") {
    for (let j = i; j < tokens.length; j++) {
      const tok = tokens[j];
      if (tok.startsWith("-") || isVariableToken(tok) || tok === "." || tok === "./") continue;
      return { text: `ls ${shortBasename(tok)}`, lowSignal: false };
    }
    return { text: "ls", lowSignal: false };
  }

  return { text: binName, lowSignal: LOW_SIGNAL_COMMANDS.has(lower) };
}

function summarizePipeline(
  pipeline: string,
  tryParseReadSummary: ((line: string) => string | null) | undefined,
  depth: number
): StemEntry | null {
  const compact = stripShellBoilerplate(pipeline);
  if (!compact) return null;
  if (tryParseReadSummary) {
    const readSummary = tryParseReadSummary(compact);
    if (readSummary) return { text: readSummary, lowSignal: false };
  }

  const stages = splitTopLevelPipeStages(compact);
  if (stages.length === 0) return null;
  if (stages.length === 1) return summarizeSingleSegment(stages[0], tryParseReadSummary, depth);

  let fallback: StemEntry | null = null;
  for (let idx = 0; idx < stages.length; idx++) {
    const entry = summarizeSingleSegment(stages[idx], tryParseReadSummary, depth);
    if (!entry) continue;
    const baseWord = entry.text.split(" ", 1)[0].toLowerCase();
    if (idx === 0 && PIPE_PASSTHROUGH_SOURCES.has(baseWord)) {
      fallback = fallback ?? entry;
      continue;
    }
    if (!entry.lowSignal) return entry;
    fallback = fallback ?? entry;
  }
  return fallback;
}

function formatStemList(items: string[]): string {
  const deduped: string[] = [];
  for (const item of items) {
    if (item && deduped[deduped.length - 1] !== item) deduped.push(item);
  }
  if (deduped.length === 0) return "";
  if (deduped.length <= 3) return deduped.join(" · ");
  return `${deduped.slice(0, 3).join(" · ")} +${deduped.length - 3}`;
}

export function summarizeScriptLines(
  lines: string[],
  tryParseReadSummary?: (line: string) => string | null,
  depth = 0
): string {
  const high: string[] = [];
  const low: string[] = [];
  for (const line of lines) {
    const pipelines = splitTopLevelShellUnits(line, false);
    for (const pipeline of pipelines) {
      const entry = summarizePipeline(pipeline, tryParseReadSummary, depth);
      if (!entry) continue;
      if (entry.lowSignal) low.push(entry.text);
      else high.push(entry.text);
    }
  }
  return formatStemList(high.length > 0 ? high : low);
}

export function summarizeCommandStem(
  rawLine: string,
  tryParseReadSummary?: (line: string) => string | null
): string {
  const lines = extractLogicalShellLines(rawLine);
  const summary = summarizeScriptLines(lines.length > 0 ? lines : [rawLine], tryParseReadSummary, 0);
  if (summary) return summary;
  const fallback = stripShellBoilerplate(lines[0] ?? rawLine).trim() || rawLine.trim();
  return truncateText(fallback, 72);
}
