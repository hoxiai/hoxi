// Mirrors internal/runner/command_data_args.go. Literal "data" arguments
// (commit messages, search patterns, echo text) are replaced with a
// placeholder before the destructive patterns run, so `git commit -m
// "restore ..."` or `rg "Shutdown"` is not mistaken for `git restore` or a
// shutdown. Anything the tokenizer cannot read with certainty leaves the
// command untouched. internal/runner/shellpolicy/testdata/permission-policy.cases.json keeps both
// ports aligned.

import { attachedInlineCode, inlineScriptTrailingArgsSafe } from "./inline-script-arguments.js";
import { isSafeXargsArgs, timeoutPrefixLength, unwrapCommandPrefixes } from "./command-wrappers.js";
import { isProtectedShellReadPath, isSecretPath, isSensitiveExternalPath } from "./external-path-risk.js";
import { jqDataArguments, sqliteReadOnlyQueryArguments } from "./query-data-args.js";

const MASKED_DATA_ARGUMENT = "Q";

const setOf = (...items) => new Set(items);

// Run their arguments or input as shell commands: masking is skipped anywhere.
export const DATA_ARG_INTERPRETERS = setOf("sh", "bash", "zsh", "dash", "ksh", "fish", "eval", "exec", "source", ".",
  "xargs", "env", "sudo", "su", "doas", "nohup", "time", "command", "builtin", "ssh", "parallel",
  "watch", "osascript", "sandbox-exec");
// Can execute text they are fed; only block masking when echo/printf text
// reaches them through a pipe or a written file.
const DATA_SCRIPT_INTERPRETERS = setOf("python", "python3", "node", "perl", "ruby", "php", "awk", "sed");

const RG_VALUE_FLAGS = setOf("-A", "-B", "-C", "-m", "-g", "-t", "-T", "-M", "-j", "-d", "-E", "-r",
  "--glob", "--iglob", "--type", "--type-not", "--type-add", "--type-clear", "--max-count",
  "--context", "--after-context", "--before-context", "--max-columns", "--threads",
  "--max-depth", "--maxdepth", "--sort", "--sortr", "--color", "--colors", "--encoding",
  "--replace", "--max-filesize", "--path-separator", "--context-separator", "--engine",
  "--pre", "--pre-glob", "--dfa-size-limit", "--regex-size-limit", "--field-match-separator");
const GREP_VALUE_FLAGS = setOf("-A", "-B", "-C", "-m", "-d", "-D", "--include", "--exclude",
  "--exclude-dir", "--exclude-from", "--max-count", "--context", "--after-context",
  "--before-context", "--color", "--colour", "--label", "--binary-files", "--devices",
  "--directories", "--group-separator");
const ECHO_OPTION_RE = /^-[neE]+$/;
const DATA_ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const GIT_GLOBAL_VALUE_FLAGS = setOf("-C", "-c", "--git-dir", "--work-tree", "--namespace", "--exec-path");
const NON_LITERAL_CHARS = new Set(["\\", "$", "*", "?", "[", "<", ">", "~", "{", "}", "!"]);
const WORD_END = new Set([" ", "\t", "\r", ";", "\n", "|", "&"]);

function baseName(word) {
  const slash = word.lastIndexOf("/");
  return slash === -1 ? word : word.slice(slash + 1);
}

const DOUBLE_QUOTE_DOLLAR_EXPAND_RE = /^[A-Za-z0-9_({@*#?!$-]/;

function stripDataSegmentEnv(seg) {
  while (seg.length > 0) {
    let k = 0;
    while (k < seg.length && DATA_ENV_ASSIGN_RE.test(seg[k].value) && !/[<>]/.test(seg[k].value)) {
      k++;
    }
    if (k > 0 && k < seg.length) seg = seg.slice(k);
    if (!seg[0].literal || seg.length < 2) return seg;
    const head = baseName(seg[0].value);
    if (["do", "then", "else", "elif", "{", "!"].includes(head)) {
      seg = seg.slice(1);
    } else if (head === "nohup" || head === "time") {
      let i = 1;
      while (i < seg.length && seg[i].value.startsWith("-")) {
        if (!seg[i].literal) return seg;
        if (seg[i].value === "--") {
          i++;
          break;
        }
        i++;
      }
      if (i >= seg.length || !seg[i].literal) return seg;
      seg = seg.slice(i);
    } else if (head === "command") {
      let i = 1;
      while (i < seg.length && seg[i].value.startsWith("-")) {
        if (!seg[i].literal || seg[i].value === "-v" || seg[i].value === "-V") return seg;
        if (seg[i].value === "--") {
          i++;
          break;
        }
        i++;
      }
      if (i >= seg.length || !seg[i].literal) return seg;
      seg = seg.slice(i);
    } else if (head === "env") {
      let i = 1;
      while (i < seg.length) {
        const v = seg[i].value;
        if (
          !seg[i].literal ||
          v === "-S" ||
          v.startsWith("--split-string") ||
          (v.startsWith("-") && !v.startsWith("--") && v.includes("S"))
        ) {
          return seg;
        }
        if (["-u", "-P", "-C", "--unset", "--chdir"].includes(v)) {
          if (i + 1 >= seg.length || !seg[i + 1].literal) return seg;
          i += 2;
          continue;
        }
        if (v === "--") {
          i++;
          break;
        }
        if (v.startsWith("-") || (DATA_ENV_ASSIGN_RE.test(v) && !/[<>]/.test(v))) {
          i++;
          continue;
        }
        break;
      }
      if (i >= seg.length || !seg[i].literal) return seg;
      seg = seg.slice(i);
    } else if (head === "timeout" || head === "gtimeout") {
      const end = timeoutPrefixLength(seg.map((t) => t.value));
      if (end === null) return seg;
      seg = seg.slice(end);
    } else {
      return seg;
    }
  }
  return seg;
}

// Returns null for unbalanced quotes and mid-word parentheses.
function tokenize(s) {
  const tokens = [];
  let parenDepth = 0;
  let i = 0;
  while (i < s.length) {
    let c = s[i];
    if (c === " " || c === "\t" || c === "\r") {
      i++;
      continue;
    }
    if (c === "(") {
      parenDepth++;
      tokens.push({ start: i, end: i + 1, separator: true });
      i++;
      continue;
    }
    if (c === ")") {
      if (parenDepth <= 0) return null;
      parenDepth--;
      tokens.push({ start: i, end: i + 1, separator: true });
      i++;
      continue;
    }
    if (c === ";" || c === "\n" || c === "|" || c === "&") {
      let j = i + 1;
      if (j < s.length && (s[j] === "|" || s[j] === "&")) j++;
      tokens.push({ start: i, end: j, separator: true });
      i = j;
      continue;
    }
    const start = i;
    let value = "";
    let literal = true;
    while (i < s.length) {
      c = s[i];
      if (WORD_END.has(c) || (c === ")" && parenDepth > 0)) break;
      if (c === "(" || c === ")") return null;
      if (c === "'") {
        const end = s.indexOf("'", i + 1);
        if (end < 0) return null;
        value += s.slice(i + 1, end);
        i = end + 1;
        if (s.startsWith("\\''", i)) {
          value += "'";
          i += 2;
        }
        continue;
      }
      if (c === '"') {
        let j = i + 1;
        let closed = false;
        while (j < s.length) {
          if (s[j] === "\\" && j + 1 < s.length) {
            const next = s[j + 1];
            if (!['\\', '"', '$', '`', '\n'].includes(next)) value += "\\";
            if (next !== "\n") value += next;
            j += 2;
            continue;
          }
          if (s[j] === '"') {
            closed = true;
            break;
          }
          if (s[j] === "$" && j + 1 < s.length && DOUBLE_QUOTE_DOLLAR_EXPAND_RE.test(s[j + 1])) {
            literal = false;
          }
          value += s[j];
          j++;
        }
        if (!closed) return null;
        i = j + 1;
        continue;
      }
      if (c === "\\") {
        literal = false;
        if (i + 1 < s.length) {
          value += s[i + 1];
          i += 2;
          continue;
        }
      }
      if (NON_LITERAL_CHARS.has(c)) literal = false;
      value += c;
      i++;
    }
    tokens.push({ start, end: i, value, literal });
  }
  return parenDepth === 0 ? tokens : null;
}

function appendWholeWordMask(out, seg, idx) {
  if (idx > 0 && idx < seg.length && seg[idx].literal && !/[<>]/.test(seg[idx - 1].value)) {
    out.push({ start: seg[idx].start, end: seg[idx].end, text: MASKED_DATA_ARGUMENT });
  }
}

function flagValueReplacements(seg, startIdx, valueFlags, allowCommitShortM) {
  const out = [];
  for (let j = startIdx; j < seg.length; j++) {
    const v = seg[j].value;
    const eq = v.indexOf("=");
    if (eq > 0 && valueFlags.has(v.slice(0, eq))) {
      if (v.length > eq + 1 && seg[j].literal && !/[<>]/.test(seg[j - 1].value)) {
        out.push({ start: seg[j].start, end: seg[j].end, text: `${v.slice(0, eq)}=${MASKED_DATA_ARGUMENT}` });
      }
      continue;
    }
    if (allowCommitShortM && v.startsWith("-m") && v.length > 2 && !v.startsWith("--")) {
      if (seg[j].literal && !/[<>]/.test(seg[j - 1].value)) {
        out.push({ start: seg[j].start, end: seg[j].end, text: `-m ${MASKED_DATA_ARGUMENT}` });
      }
      continue;
    }
    const short = allowCommitShortM && v.length > 2 && v[0] === "-" && v[1] !== "-" && v.endsWith("m");
    if ((valueFlags.has(v) || short) && j + 1 < seg.length) {
      appendWholeWordMask(out, seg, j + 1);
      j++;
    }
  }
  return out;
}

function gitDataArguments(seg) {
  let i = 1;
  while (i < seg.length && seg[i].value.startsWith("-")) {
    if (GIT_GLOBAL_VALUE_FLAGS.has(seg[i].value)) i++;
    i++;
  }
  if (i >= seg.length) return [];
  const sub = seg[i].value;
  if (["commit", "tag", "merge", "stash", "notes"].includes(sub)) {
    return flagValueReplacements(seg, i + 1, setOf("-m", "--message"), sub === "commit");
  }
  if (sub === "log" || sub === "shortlog") {
    return [...flagValueReplacements(seg, i + 1, setOf("--grep", "-S", "-G"), false), ...gitFormatArguments(seg, i + 1)];
  }
  if (sub === "show" || sub === "diff") return [...gitFormatArguments(seg, i + 1), ...gitDiffSearchArguments(seg, i + 1)];
  return [];
}

function gitFormatArguments(seg, start) {
  const out = [];
  for (let i = start; i < seg.length && seg[i].value !== "--"; i++) {
    const eq = seg[i].value.indexOf("="), flag = seg[i].value.slice(0, eq);
    if (eq < 0 && seg[i].value.length >= 3 && "--output".startsWith(seg[i].value)) { i++; continue; }
    if (eq >= 0 && ["--format", "--pretty"].includes(flag) && seg[i].literal) {
      out.push({ start: seg[i].start, end: seg[i].end, text: flag + "=" + MASKED_DATA_ARGUMENT });
    }
  }
  return out;
}

function ghDataArguments(seg) {
  let i = 1;
  while (i < seg.length && seg[i].value.startsWith("-")) {
    if (seg[i].value === "-R" || seg[i].value === "--repo") {
      i += 2;
      continue;
    }
    if (seg[i].value.startsWith("--repo=")) {
      i++;
      continue;
    }
    return [];
  }
  if (i + 1 >= seg.length) return [];
  const entity = seg[i].value;
  const action = seg[i + 1].value;
  if (!["pr", "issue", "release"].includes(entity) || !["create", "edit", "comment", "close", "reopen"].includes(action)) {
    return [];
  }
  return flagValueReplacements(seg, i + 2, setOf("-t", "--title", "-b", "--body", "-n", "--notes"), false);
}

// Only mask an operand when every preceding option has known arity.
const SEARCH_SWITCHES = setOf("--line-number", "--no-line-number", "--ignore-case", "--case-sensitive", "--smart-case",
  "--fixed-strings", "--word-regexp", "--line-regexp", "--invert-match", "--only-matching",
  "--with-filename", "--no-filename", "--hidden", "--no-ignore", "--no-heading",
  "--heading", "--count", "--count-matches", "--files-with-matches", "--files-without-match", "--multiline",
  "--multiline-dotall", "--no-messages", "--json", "--column", "--no-column", "--vimgrep",
  "--stats", "--pcre2", "--trim", "--byte-offset", "--passthru", "--text", "--search-zip");
const DIFF_SEARCH_SWITCHES = setOf("--cached", "--staged", "--stat", "--name-only", "--name-status", "--patch", "--pickaxe-all", "--pickaxe-regex");

function gitDiffSearchArguments(seg, start) {
  const out = [];
  for (let i = start; i < seg.length; i++) {
    const { value, literal } = seg[i];
    if (!literal) break;
    if (DIFF_SEARCH_SWITCHES.has(value)) continue;
    if (!value.startsWith("-G") && !value.startsWith("-S")) break;
    if (value.length === 2) i++;
    appendWholeWordMask(out, seg, i);
  }
  return out;
}

function searchDataArguments(seg) {
  const out = [];
  let explicit = false;
  let positional = -1;
  const grep = baseName(seg[0].value) !== "rg";
  const valueFlags = grep ? GREP_VALUE_FLAGS : RG_VALUE_FLAGS;
  const shortSwitches = grep ? "abcEFGHiIhlLnoPqRrsvVwxZ" : ".0abcFhHiIlLnNopPqsSuUvVwxz";
  for (let i = 1; i < seg.length; i++) {
    const { value, literal } = seg[i];
    if (value === "--" && literal) {
      if (positional < 0) positional = i + 1;
      break;
    }
    if (!value.startsWith("-") || value === "-") {
      if (positional < 0) positional = i;
      continue;
    }
    if (!literal || (grep && positional >= 0)) return out;
    let flag = value;
    let attached = false;
    if (value.startsWith("--")) {
      const eq = value.indexOf("=");
      if (eq >= 0) {
        flag = value.slice(0, eq);
        attached = true;
      }
    } else {
      let j = 1;
      while (j < value.length && shortSwitches.includes(value[j])) j++;
      if (j === value.length) continue;
      flag = "-" + value[j];
      attached = j + 1 < value.length;
    }
    if (SEARCH_SWITCHES.has(flag)) continue;
    // Some grep implementations have optional values for context and color.
    if (grep && !attached && ["-C", "--context", "--color", "--colour"].includes(flag)) return out;
    const pattern = flag === "-e" || flag === "--regexp";
    const file = flag === "-f" || flag === "--file";
    if (positional >= 0 && (pattern || file)) return out;
    if (!pattern && !file && !valueFlags.has(flag)) return out;
    if (!attached) {
      i++;
      if (!seg[i]?.literal) return out;
    }
    if (pattern || file) explicit = true;
    if (pattern) appendWholeWordMask(out, seg, i);
  }
  if (!explicit) appendWholeWordMask(out, seg, positional);
  return out;
}

function packageManagerTestDataArguments(tool, seg) {
  let i = 1;
  while (i < seg.length && seg[i].value.startsWith("-")) {
    const v = seg[i].value;
    if (v === "--prefix" || v === "-C" || v === "--dir" || v === "--filter" || v === "-F") {
      i += 2;
      continue;
    }
    if (v.startsWith("--prefix=") || v.startsWith("--dir=") || v.startsWith("--filter=") || v === "-s" || v === "--silent") {
      i++;
      continue;
    }
    return [];
  }
  if (i >= seg.length) return [];
  const sub = seg[i].value;
  if (sub === "run") {
    if (i + 1 >= seg.length || seg[i + 1].value !== "test") return [];
    i++;
  } else if (sub !== "test" && !((tool === "pnpm" || tool === "yarn") && (sub === "vitest" || sub === "jest"))) {
    return [];
  }
  return flagValueReplacements(seg, i + 1, setOf("-t", "--testNamePattern", "--test-name-pattern"), false);
}

function dataArgumentReplacements(seg) {
  let idxs = [];
  const tool = baseName(seg[0].value);
  switch (tool) {
    case "echo":
    case "printf":
      for (let i = 1; i < seg.length && !/[<>]/.test(seg[i].value); i++) {
        if (!ECHO_OPTION_RE.test(seg[i].value)) idxs.push(i);
      }
      break;
    case "git":
      return gitDataArguments(seg);
    case "gh":
      return ghDataArguments(seg);
    case "go":
      return seg.length >= 2 && seg[1].value === "test"
        ? flagValueReplacements(seg, 2, setOf("-run", "--run", "-bench", "--bench", "-skip", "--skip"), false)
        : [];
    case "pytest":
      return flagValueReplacements(seg, 1, setOf("-k"), false);
    case "vitest":
    case "jest":
      return flagValueReplacements(seg, 1, setOf("-t", "--testNamePattern"), false);
    case "npx":
      return seg.length >= 2 && (seg[1].value === "vitest" || seg[1].value === "jest")
        ? flagValueReplacements(seg, 2, setOf("-t", "--testNamePattern"), false)
        : [];
    case "bun":
      return seg.length >= 2 && seg[1].value === "test"
        ? flagValueReplacements(seg, 2, setOf("-t", "--test-name-pattern"), false)
        : [];
    case "npm":
    case "pnpm":
    case "yarn":
      return packageManagerTestDataArguments(tool, seg);
    case "rg":
    case "grep":
    case "egrep":
    case "fgrep":
      return searchDataArguments(seg);
    case "jq":
      return jqDataArguments(seg, appendWholeWordMask);
    case "sqlite3":
      return sqliteReadOnlyQueryArguments(seg, appendWholeWordMask);
    default:
      return [];
  }
  const out = [];
  for (const i of idxs) appendWholeWordMask(out, seg, i);
  return out;
}

export function maskCommandDataArguments(command) {
  const s = String(command ?? "");
  if (s.includes("`") || s.includes("$(") || s.includes("<<")) return s;
  const tokens = tokenize(s);
  if (!tokens) return s;
  const segments = [];
  const pipedIn = [];
  let cur = [];
  let lastSep = "";
  let hasParen = false;
  for (const tok of tokens) {
    if (tok.separator) {
      const sepText = s.slice(tok.start, tok.end);
      if (sepText === "(" || sepText === ")") hasParen = true;
      if (cur.length > 0) {
        segments.push(stripDataSegmentEnv(cur));
        pipedIn.push(lastSep === "|");
        cur = [];
        lastSep = sepText;
      } else if (sepText !== "(" && sepText !== ")") {
        lastSep = sepText;
      }
    } else {
      cur.push(tok);
    }
  }
  if (cur.length > 0) {
    segments.push(stripDataSegmentEnv(cur));
    pipedIn.push(lastSep === "|");
  }
  const isEcho = (seg) => ["echo", "printf"].includes(baseName(seg[0].value));
  const hasEcho = segments.some(isEcho);
  const echoWritesFile = segments.some((seg) => isEcho(seg) && seg.slice(1).some((w) => /[<>]/.test(w.value)));
  const isUnsafeXargsPath = (p) => isSecretPath(p) || isSensitiveExternalPath(p) || isProtectedShellReadPath(p);
  let echoInPipe = false;
  for (let i = 0; i < segments.length; i++) {
    if (!pipedIn[i]) echoInPipe = false;
    const name = baseName(segments[i][0].value);
    if (!segments[i][0].literal) return s;
    if (name === "xargs") {
      const xargsArgs = segments[i].slice(1).map((tok) => tok.value);
      if (echoWritesFile || echoInPipe || (hasEcho && hasParen) || !isSafeXargsArgs(xargsArgs, i > 0 && pipedIn[i], isUnsafeXargsPath)) {
        return s;
      }
      continue;
    }
    if (DATA_ARG_INTERPRETERS.has(name)) return s;
    if (DATA_SCRIPT_INTERPRETERS.has(name) && (echoWritesFile || echoInPipe || (hasEcho && hasParen))) {
      return s;
    }
    if (isEcho(segments[i])) echoInPipe = true;
  }
  const masked = [];
  for (const seg of segments) {
    for (const rep of dataArgumentReplacements(seg)) {
      masked.push(rep);
    }
  }
  if (masked.length === 0) return s;
  masked.sort((a, b) => a.start - b.start);
  let out = "";
  let last = 0;
  for (const rep of masked) {
    if (rep.start < last || rep.end > s.length) return s;
    out += s.slice(last, rep.start) + rep.text;
    last = rep.end;
  }
  return out + s.slice(last);
}

const SHELL_C_FLAG_RE = /^-[leuxf]*c$/;
const SHELL_SAFE_OPT_FLAG_RE = /^-[leuxfo]+$/;
const REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;

const UNWRAP_SAFE_PATH_ENV_RE = /^(?:PATH|NODE_PATH|GOCACHE|GOMODCACHE|GOPATH)=([A-Za-z0-9_./:$~{}-]+)$/;
const UNWRAP_HARMLESS_DOLLAR_RE = /\$(?:HOME|PATH|PWD|TMPDIR|GOPATH|GOCACHE|GOMODCACHE|NODE_PATH|\{(?:HOME|PATH|PWD|TMPDIR|GOPATH|GOCACHE|GOMODCACHE|NODE_PATH)\})/g;

function isSafeUnwrapEnvWord(word) {
  if (!/[$`]/.test(word)) return true;
  const m = UNWRAP_SAFE_PATH_ENV_RE.exec(word);
  if (!m) return false;
  return !m[1].replace(UNWRAP_HARMLESS_DOLLAR_RE, "").includes("$");
}

export function unwrapLiteralShellSegment(seg, normalizeAbsoluteTool) {
  const s = String(seg || "").trim();
  if (!s || s.startsWith("#")) return "";
  const spans = scanShellWordSpans(s);
  if (!spans || spans.length < 3) return "";
  let idx = 0;
  while (idx < spans.length && DATA_ENV_ASSIGN_RE.test(spans[idx].word) && isSafeUnwrapEnvWord(spans[idx].word)) {
    idx++;
  }
  if (idx >= spans.length) return "";
  const base = baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(spans[idx].word) : spans[idx].word);
  if (base !== "sh" && base !== "bash" && base !== "zsh") return "";
  idx++;
  let foundC = false;
  while (idx < spans.length) {
    const w = spans[idx].word;
    if (w === "-o" && idx + 1 < spans.length && (spans[idx + 1].word === "pipefail" || spans[idx + 1].word === "errexit")) {
      idx += 2;
      continue;
    }
    if (SHELL_C_FLAG_RE.test(w)) {
      foundC = true;
      idx++;
      break;
    }
    if (SHELL_SAFE_OPT_FLAG_RE.test(w) && !w.includes("o")) {
      idx++;
      continue;
    }
    return "";
  }
  if (!foundC || idx >= spans.length) return "";
  const rawScript = s.slice(spans[idx].start, spans[idx].end);
  idx++;
  while (idx < spans.length) {
    const w = spans[idx].word;
    if (DEV_NULL_WORD_RE.test(w) || DUP_STREAM_WORD_RE.test(w)) {
      idx++;
      continue;
    }
    if (REDIRECT_WORD_RE.test(w) && idx + 1 < spans.length && spans[idx + 1].word === "/dev/null") {
      idx += 2;
      continue;
    }
    return "";
  }
  const inner = unquoteLiteralShellScriptArg(rawScript);
  return inner && inner.trim() ? inner : "";
}

export function scanShellWordSpans(s) {
  const out = [];
  let i = 0;
  while (i < s.length) {
    while (i < s.length && (s[i] === " " || s[i] === "\t" || s[i] === "\r" || s[i] === "\n")) i++;
    if (i >= s.length) break;
    const start = i;
    let word = "";
    let quote = "";
    while (i < s.length) {
      const c = s[i];
      if (!quote && (c === " " || c === "\t" || c === "\r" || c === "\n")) break;
      if (quote === "'") {
        if (c === "'") quote = "";
        else word += c;
        i++;
        continue;
      }
      if (quote === '"') {
        if (c === "\\" && i + 1 < s.length) {
          word += s[i + 1];
          i += 2;
          continue;
        }
        if (c === '"') {
          quote = "";
          i++;
          continue;
        }
        word += c;
        i++;
        continue;
      }
      if (c === "'" || c === '"') {
        quote = c;
        i++;
        continue;
      }
      if (c === "\\" && i + 1 < s.length) {
        word += s[i + 1];
        i += 2;
        continue;
      }
      word += c;
      i++;
    }
    if (quote) return null;
    out.push({ start, end: i, word });
  }
  return out;
}

export function unquoteLiteralShellScriptArg(raw) {
  if (!raw || raw.length < 2) return "";
  if (raw[0] === "'" && raw[raw.length - 1] === "'") {
    let out = "";
    let i = 0;
    while (i < raw.length) {
      if (raw[i] !== "'") return "";
      const end = raw.indexOf("'", i + 1);
      if (end < 0) return "";
      out += raw.slice(i + 1, end);
      i = end + 1;
      if (i === raw.length) return out;
      if (raw.slice(i).startsWith("\\'")) {
        out += "'";
        i += 2;
      } else {
        return "";
      }
    }
    return "";
  }
  if (raw[0] === '"' && raw[raw.length - 1] === '"') {
    const inner = raw.slice(1, -1);
    let out = "";
    for (let i = 0; i < inner.length; i++) {
      const c = inner[i];
      if (c === '"' || c === "`") return "";
      if (c === "$" && inner[i + 1] === "(") return "";
      if (c === "\\" && i + 1 < inner.length) {
        const next = inner[i + 1];
        if (next === '"' || next === "\\" || next === "$" || next === "`") {
          out += next;
          i++;
          continue;
        }
        if (next === "\n") {
          i++;
          continue;
        }
      }
      out += c;
    }
    if (out.includes("`") || out.includes("$(")) return "";
    return out;
  }
  return "";
}

const INLINE_SHELL_KW = setOf("while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!");
const SAFE_PY_FLAGS = setOf("-u", "-B", "-E", "-s", "-S", "-O", "-OO", "-q", "-I");
const SAFE_NODE_FLAGS = setOf("--no-warnings", "--input-type=module", "--input-type=commonjs", "-c", "--check");

export function unquoteStrictInlineCodeArg(raw) {
  if (!raw || raw.length < 2) return null;
  if (raw[0] === '"' && raw[raw.length - 1] === '"') {
    const inner = raw.slice(1, -1);
    for (let i = 0; i < inner.length; i++) {
      if (inner[i] === "\\" && i + 1 < inner.length) {
        i++;
        continue;
      }
      if (inner[i] === '"' || inner[i] === "`") return null;
      if (inner[i] === "$" && i + 1 < inner.length && DOUBLE_QUOTE_DOLLAR_EXPAND_RE.test(inner[i + 1])) {
        return null;
      }
    }
  } else if (!(raw[0] === "'" && raw[raw.length - 1] === "'")) {
    return null;
  }
  const out = unquoteLiteralShellScriptArg(raw);
  if (out === "" && raw !== "''" && raw !== '""') return null;
  return out;
}

export function rewriteReadOnlyInlineSegment(seg, judge, inlineScriptTool, normalizeAbsoluteTool) {
  if (!judge) return seg;
  const spans = scanShellWordSpans(seg);
  if (!spans || spans.length < 2) return seg;
  let idx = 0;
  while (idx < spans.length && INLINE_SHELL_KW.has(spans[idx].word)) idx++;
  while (idx < spans.length && DATA_ENV_ASSIGN_RE.test(spans[idx].word) && !/[$`<>]/.test(seg.slice(spans[idx].start, spans[idx].end))) {
    idx++;
  }
  const words = spans.slice(idx).map((s) => s.word);
  const parsed = unwrapCommandPrefixes(words, normalizeAbsoluteTool || ((s) => s));
  if (!parsed || parsed.lookupOnly) return seg;
  idx += words.length - parsed.words.length;
  if (idx >= spans.length) return seg;
  const family = inlineScriptTool(baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(spans[idx].word) : spans[idx].word));
  if (family !== "python" && family !== "python3" && family !== "node") return seg;
  idx++;
  let codeSpan;
  while (idx < spans.length) {
    const w = spans[idx].word;
    const attached = attachedInlineCode(family, w);
    if (attached) {
      codeSpan = { ...spans[idx] };
      if (!seg.slice(codeSpan.start, codeSpan.end).startsWith(attached.prefix)) return seg;
      codeSpan.start += attached.prefix.length;
      idx++;
      break;
    }
    if (((family === "node" && ["-e", "--eval", "-p", "--print", "-pe", "-ep"].includes(w)) ||
      (family !== "node" && w === "-c")) && idx + 1 < spans.length) {
      codeSpan = spans[idx + 1]; idx += 2; break;
    }
    if ((family === "node" && SAFE_NODE_FLAGS.has(w)) || (family !== "node" && SAFE_PY_FLAGS.has(w))) {
      idx++;
      continue;
    }
    return seg;
  }
  if (!codeSpan || !inlineScriptTrailingArgsSafe(seg, family, spans, idx, SAFE_NODE_FLAGS)) return seg;
  const code = unquoteStrictInlineCodeArg(seg.slice(codeSpan.start, codeSpan.end));
  if (code === null || judge(family, code) !== "") return seg;
  return seg.slice(0, codeSpan.start) + MASKED_DATA_ARGUMENT + seg.slice(codeSpan.end);
}
