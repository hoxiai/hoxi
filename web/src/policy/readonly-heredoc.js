// Mirrors internal/runner/shellpolicy/readonly_heredoc.go.
// Strips top-level quoted heredoc bodies (`<<'EOF'`, `<<"EOF"`, `<<-'EOF'`,
// `<<-"EOF"`) attached to safe non-piped Python/Node stdin invocations once
// readOnlyScriptCategory proves the script only reads and prints.
import { scanShellWordSpans, unquoteStrictInlineCodeArg } from "./command-data-args.js";
import { timeoutPrefixLength } from "./command-wrappers.js";
import { attachedInlineCode, isInlineSafeNodeFlag } from "./inline-script-arguments.js";
import { lexInlineScript } from "./inline-script-literals.js";
import { cleanPolicyPath } from "./policy-paths.js";
import { inlineScriptTool } from "./script-interpreter.js";

const READONLY_HEREDOC_SAFE_ENV = new Set([
  "GOOS", "GOARCH", "CGO_ENABLED", "GOFLAGS", "NODE_ENV", "CI", "TZ",
  "LC_ALL", "LANG", "NO_COLOR", "FORCE_COLOR", "TERM", "GOWORK",
  "HOXI_ALLOW_DIRTY_EXPORT", "PYTHONIOENCODING", "PYTHONUTF8", "PYTHONDONTWRITEBYTECODE",
]);
const SAFE_ENV_VAL_RE = /^[A-Za-z0-9_.,:/=+-]*$/;
const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const HEREDOC_WORD_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;
const SAFE_PY_FLAGS = new Set(["-u", "-B", "-E", "-s", "-S", "-O", "-OO", "-q", "-I"]);
const SAFE_NODE_FLAGS = new Set(["--no-warnings", "--input-type=module", "--input-type=commonjs", "-c", "--check"]);
const SHELL_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);
const TRUSTED_SHELL_EXECUTORS = new Set(["sh", "bash", "zsh", "dash", "ksh", "fish", "eval", "exec", "source", ".", "xargs", "sandbox-exec", "osascript"]);
const TRUSTED_SCRIPT_RUNNERS = new Set(["deno", "bun", "tsx", "ts-node", "lua"]);
const EXEC_SYSTEM_DIRS = new Set(["/usr/local/go/bin", "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"]);
const UNSAFE_SHELL_EXEC_ENV_NAMES = new Set(["ENV", "BASH_ENV", "FPATH", "ZDOTDIR", "LD_PRELOAD", "DYLD_INSERT_LIBRARIES", "IFS"]);
const NODE_INLINE_FLAGS = new Set(["-e", "--eval", "-p", "--print", "-pe", "-ep"]);
const isBoundary = (c) => " \t\r\n;&|()<>".includes(c);
const baseName = (w) => (w.includes("/") ? w.slice(w.lastIndexOf("/") + 1) : w);

function cleanUnixDir(word) {
  const slash = word.lastIndexOf("/");
  if (slash <= 0) return "/";
  const parts = [];
  for (const part of word.slice(0, slash).split("/")) {
    if (!part || part === ".") continue;
    if (part === "..") parts.pop();
    else parts.push(part);
  }
  return "/" + parts.join("/");
}

const HOMEBREW_CELLAR_BIN_RE = /^\/(?:opt\/homebrew|usr\/local)\/Cellar\/[A-Za-z0-9._@+-]+\/[A-Za-z0-9._+-]+(?:\/libexec)?\/bin\/[A-Za-z0-9._+-]+$/;

export function isNonSystemPathExecutable(word) {
  if (!word.includes("/") && !word.includes("\\")) return false;
  if (word.startsWith("/")) {
    if (EXEC_SYSTEM_DIRS.has(cleanUnixDir(word))) return false;
    if (!word.includes("..") && HOMEBREW_CELLAR_BIN_RE.test(cleanPolicyPath(word))) return false;
    return true;
  }
  return true;
}

export function isUnsafeExecEnvAssignment(word) {
  const eq = word.indexOf("=");
  if (eq <= 0) return false;
  const rawName = word.slice(0, eq);
  const name = rawName.endsWith("+") ? rawName.slice(0, -1) : rawName;
  if (!HEREDOC_WORD_RE.test(name)) return false;
  if (UNSAFE_SHELL_EXEC_ENV_NAMES.has(name)) return true;
  if (name !== "PATH") return false;
  const val = word.slice(eq + 1);
  if (!val) return true;
  for (const entry of val.split(":")) {
    if (entry === "$PATH" || entry === "${PATH}") continue;
    const trimmed = entry.replace(/\/+$/, "");
    if (!entry || !entry.startsWith("/") || isNonSystemPathExecutable(`${trimmed}/x`)) return true;
  }
  return false;
}

function isScriptFileExecutorSegment(base, args) {
  if (args.length === 0) return false;
  const family = inlineScriptTool(base);
  if (!family && !TRUSTED_SCRIPT_RUNNERS.has(base)) return false;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === ">/dev/null" || a === "2>/dev/null" || a === "&>/dev/null" || a === "2>&1" || a === "1>&2") continue;
    if ((a === ">" || a === "2>" || a === "&>") && args[i + 1] === "/dev/null") { i++; continue; }
    if (a === "-" || a === "-v" || a === "-V" || a === "--version" || a === "-h" || a === "--help") continue;
    if (family === "node" || family === "python" || family === "python3") {
      if (attachedInlineCode(family, a) || (family === "node" ? NODE_INLINE_FLAGS.has(a) : a === "-c")) return false;
      if (family === "node" ? isInlineSafeNodeFlag(a) : SAFE_PY_FLAGS.has(a)) continue;
    }
    return true;
  }
  return false;
}

export function hasShellExecutorSegment(s, { splitCommandChain, shellWords, unwrapCommandPrefixes, normalizeAbsoluteTool }) {
  for (const seg of splitCommandChain(s)) {
    let words = shellWords(seg);
    while (words.length > 0 && SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
    while (words.length > 0 && (ENV_ASSIGN_RE.test(words[0]) || isUnsafeExecEnvAssignment(words[0]))) {
      if (isUnsafeExecEnvAssignment(words[0])) return true;
      words = words.slice(1);
    }
    if (words.length === 0) continue;
    if (isNonSystemPathExecutable(words[0])) return true;
    const unwrapped = unwrapCommandPrefixes(words, normalizeAbsoluteTool);
    if (!unwrapped) return true;
    if (unwrapped.words.length > 0) {
      for (const pw of words.slice(0, words.length - unwrapped.words.length)) {
        if (baseName(normalizeAbsoluteTool(pw)).toLowerCase() === "exec" || isNonSystemPathExecutable(pw) || isUnsafeExecEnvAssignment(pw)) {
          return true;
        }
      }
      words = unwrapped.words;
    }
    const base = baseName(normalizeAbsoluteTool(words[0])).toLowerCase();
    if (TRUSTED_SHELL_EXECUTORS.has(base) || isNonSystemPathExecutable(words[0]) || isScriptFileExecutorSegment(base, words.slice(1))) return true;
  }
  return false;
}

export function stripSafeInterpreterHeredocs(s, grantableJudge, readOnlyJudge, helpers) {
  const hasExec = (cand) => (helpers.hasPossibleShellExecutor
    ? helpers.hasPossibleShellExecutor(cand, 0)
    : hasShellExecutorSegment(cand, helpers));
  const ro = stripReadOnlyInterpreterHeredocs(s, readOnlyJudge, helpers.normalizeAbsoluteTool);
  if (ro !== null && !hasExec(ro)) return ro;
  if (grantableJudge) {
    const stripped = stripReadOnlyInterpreterHeredocs(s, grantableJudge, helpers.normalizeAbsoluteTool);
    if (stripped !== null && !hasExec(stripped)) return stripped;
  }
  return null;
}

export function unmaskedInlineScriptLiterals(s, mapTopLevelSegments, { unwrapCommandPrefixes, normalizeAbsoluteTool }) {
  const lits = [];
  mapTopLevelSegments(s, (seg) => {
    const spans = scanShellWordSpans(seg);
    if (!spans || spans.length < 2) return seg;
    let idx = 0;
    while (idx < spans.length && SHELL_KEYWORDS.has(spans[idx].word)) idx++;
    while (idx < spans.length && ENV_ASSIGN_RE.test(spans[idx].word) && !/[$`<>]/.test(seg.slice(spans[idx].start, spans[idx].end))) idx++;
    const words = spans.slice(idx).map((sp) => sp.word);
    const parsed = unwrapCommandPrefixes(words, normalizeAbsoluteTool || ((w) => w));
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
      if (((family === "node" && NODE_INLINE_FLAGS.has(w)) || (family !== "node" && w === "-c")) && idx + 1 < spans.length) {
        codeSpan = spans[idx + 1];
        idx += 2;
        break;
      }
      if ((family === "node" && isInlineSafeNodeFlag(w)) || (family !== "node" && SAFE_PY_FLAGS.has(w))) {
        idx++;
        continue;
      }
      return seg;
    }
    if (!codeSpan) return seg;
    const code = unquoteStrictInlineCodeArg(seg.slice(codeSpan.start, codeSpan.end));
    if (code === null) return seg;
    const lexed = lexInlineScript(family, code);
    if (lexed) {
      for (const lit of lexed.lits) {
        if (String(lit || "").trim()) lits.push(lit);
      }
    }
    return seg;
  });
  return lits.join("\n");
}

export function stripReadOnlyInterpreterHeredocs(s, judge, normalizeAbsoluteTool) {
  if (!judge || !s.includes("<<")) return null;
  const lines = s.replaceAll("\r\n", "\n").split("\n");
  const out = [];
  const state = { quote: "", outer: [] };
  let strippedAny = false;
  let prevLineCont = false;
  let prevDanglingPipe = false;
  for (let i = 0; i < lines.length; i++) {
    const rawLine = lines[i];
    const taken = scanReadOnlyHeredocLine(rawLine, state);
    if (!taken) return null;
    if (taken.markers.length === 0) {
      out.push(rawLine);
      prevLineCont = taken.lineCont;
      if (taken.hasToken) prevDanglingPipe = taken.endsWithPipe;
      continue;
    }
    if (prevLineCont || taken.lineCont || taken.markers.length !== 1 || state.outer.length !== 0 || state.quote !== "") {
      return null;
    }
    const m = taken.markers[0];
    if (!m.quoted) return null;
    const family = readOnlyHeredocOwnerFamily(taken.line, m.outPos, prevDanglingPipe, normalizeAbsoluteTool);
    if (!family) return null;
    const body = [];
    let found = false;
    while (i + 1 < lines.length) {
      i++;
      const cmp = m.dash ? lines[i].replace(/^\t+/, "") : lines[i];
      if (cmp === m.word) {
        found = true;
        break;
      }
      body.push(lines[i]);
    }
    if (!found) return null;
    if (judge(family, body.join("\n")) !== "") return null;
    out.push(taken.line);
    strippedAny = true;
    prevLineCont = false;
    prevDanglingPipe = taken.endsWithPipe;
  }
  return strippedAny ? out.join("\n") : null;
}

function scanReadOnlyHeredocLine(rawLine, st) {
  let out = "";
  const markers = [];
  let lineCont = false;
  let endsWithPipe = false;
  let hasToken = false;
  for (let i = 0; i < rawLine.length; i++) {
    let c = rawLine[i];
    if (st.quote === "'") {
      hasToken = true;
      if (c === "'") st.quote = "";
    } else if (c === "$" && rawLine[i + 1] === "(") {
      hasToken = true;
      if (st.outer.length === 0) endsWithPipe = false;
      st.outer.push(st.quote);
      st.quote = "";
      out += c;
      i++;
      c = rawLine[i];
    } else if (st.quote === '"') {
      hasToken = true;
      if (c === "\\") {
        if (i + 1 < rawLine.length) {
          out += c;
          i++;
          c = rawLine[i];
        } else {
          lineCont = true;
        }
      } else if (c === "`") {
        return null;
      } else if (c === '"') {
        st.quote = "";
      }
    } else if (c === "`") {
      return null;
    } else if (c === "\\") {
      hasToken = true;
      if (st.outer.length === 0) endsWithPipe = false;
      if (i + 1 < rawLine.length) {
        out += c;
        i++;
        c = rawLine[i];
      } else {
        lineCont = true;
      }
    } else if (c === "(" && st.outer.length > 0) {
      hasToken = true;
      st.outer.push("");
    } else if (c === ")" && st.outer.length > 0) {
      hasToken = true;
      st.quote = st.outer.pop();
    } else if (c === "'" || c === '"') {
      hasToken = true;
      if (st.outer.length === 0) endsWithPipe = false;
      st.quote = c;
    } else if (c === "#" && st.outer.length === 0 && (i === 0 || " \t\r\n;&|()".includes(rawLine[i - 1]))) {
      return { line: out, markers, lineCont: false, endsWithPipe, hasToken };
    } else if (c === "|" && st.outer.length === 0) {
      hasToken = true;
      if (rawLine[i + 1] === "|") {
        endsWithPipe = false;
        out += "||";
        i++;
        continue;
      }
      if (rawLine[i + 1] === "&") {
        endsWithPipe = true;
        out += "|&";
        i++;
        continue;
      }
      endsWithPipe = true;
    } else if (c === "<" && rawLine[i + 1] === "<") {
      hasToken = true;
      if (st.outer.length === 0) endsWithPipe = false;
      if (rawLine[i + 2] === "<") return null;
      let j = i + 2;
      const m = { word: "", dash: false, quoted: false, outPos: out.length };
      if (rawLine[j] === "-") {
        m.dash = true;
        j++;
      }
      while (j < rawLine.length && (rawLine[j] === " " || rawLine[j] === "\t")) j++;
      if (rawLine[j] === "'" || rawLine[j] === '"') {
        const end = rawLine.indexOf(rawLine[j], j + 1);
        if (end < 0) return null;
        m.word = rawLine.slice(j + 1, end);
        m.quoted = true;
        j = end + 1;
        if (j < rawLine.length && !isBoundary(rawLine[j])) return null;
      } else {
        return null;
      }
      if (!HEREDOC_WORD_RE.test(m.word.replaceAll("-", "_"))) return null;
      markers.push(m);
      out += " ";
      i = j - 1;
      continue;
    } else if (c !== " " && c !== "\t") {
      hasToken = true;
      if (st.outer.length === 0) endsWithPipe = false;
    }
    out += c;
  }
  return { line: out, markers, lineCont, endsWithPipe, hasToken };
}

function readOnlyHeredocOwnerFamily(line, outPos, initialPipedIn, normalizeAbsoluteTool) {
  let quote = "";
  let parenDepth = 0;
  let segStart = 0;
  let pipedIn = Boolean(initialPipedIn);
  let lastOpBinary = false;
  let ownerFound = false;
  let ownerSeg = "";
  let endIdx = line.length;
  for (let i = 0; i < line.length; i++) {
    const c = line[i];
    const next = line[i + 1] || "";
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < line.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      continue;
    }
    if (c === "(") {
      parenDepth++;
      continue;
    }
    if (c === ")") {
      if (parenDepth > 0) parenDepth--;
      continue;
    }
    if (parenDepth > 0) {
      if (i === outPos) return "";
      continue;
    }
    if (c === "#" && (i === 0 || " \t\r\n;&|()".includes(line[i - 1]))) {
      endIdx = i;
      break;
    }
    let sepLen = 0;
    let nextPipe = false;
    let isBinary = false;
    if ((c === "&" && next === "&") || (c === "|" && next === "|") || (c === "|" && next === "&")) {
      sepLen = 2;
      nextPipe = c === "|" && next === "&";
      isBinary = true;
    } else if (c === ";" || c === "\n") {
      sepLen = 1;
    } else if (c === "|") {
      sepLen = 1;
      nextPipe = true;
      isBinary = true;
    } else if (c === "&" && (i === 0 || line[i - 1] !== ">") && next !== ">") {
      sepLen = 1;
    }
    if (sepLen > 0) {
      if (!ownerFound && outPos >= segStart && outPos <= i) {
        if (pipedIn || nextPipe) return "";
        ownerFound = true;
        ownerSeg = line.slice(segStart, i);
      }
      pipedIn = nextPipe;
      lastOpBinary = isBinary;
      i += sepLen - 1;
      segStart = i + 1;
    }
  }
  if (quote !== "" || parenDepth !== 0) return "";
  if (lastOpBinary && line.slice(segStart, endIdx).trim() === "") return "";
  if (!ownerFound && outPos >= segStart && outPos <= endIdx) {
    if (pipedIn) return "";
    ownerFound = true;
    ownerSeg = line.slice(segStart, endIdx);
  }
  if (!ownerFound) return "";
  return validateReadOnlyHeredocSegment(ownerSeg, normalizeAbsoluteTool);
}

function isSafeReadOnlyHeredocEnv(word) {
  const eq = word.indexOf("=");
  if (eq <= 0) return false;
  const name = word.slice(0, eq);
  const value = word.slice(eq + 1);
  return READONLY_HEREDOC_SAFE_ENV.has(name) && SAFE_ENV_VAL_RE.test(value) && !value.includes("..");
}

function validateReadOnlyHeredocSegment(rawSeg, normalizeAbsoluteTool) {
  const seg = String(rawSeg || "").trim();
  if (!seg || /[$`()]/.test(seg)) return "";
  const spans = scanShellWordSpans(seg);
  if (!spans || spans.length === 0) return "";
  let idx = 0;
  while (idx < spans.length && ENV_ASSIGN_RE.test(spans[idx].word)) {
    if (!isSafeReadOnlyHeredocEnv(spans[idx].word)) return "";
    idx++;
  }
  while (idx < spans.length) {
    if (isNonSystemPathExecutable(spans[idx].word)) return "";
    const head = baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(spans[idx].word) : spans[idx].word);
    if (head === "time" || head === "nohup" || head === "command") {
      if (head === "command" && idx + 1 < spans.length && (spans[idx + 1].word === "-v" || spans[idx + 1].word === "-V")) {
        return "";
      }
      idx++;
      continue;
    }
    if (head === "timeout" || head === "gtimeout") {
      const rem = spans.slice(idx).map((sp) => sp.word);
      const end = timeoutPrefixLength(rem);
      if (end === null) return "";
      idx += end;
      continue;
    }
    break;
  }
  if (idx >= spans.length) return "";
  const rawCmd = seg.slice(spans[idx].start, spans[idx].end);
  if (/['"\\<>]/.test(rawCmd) || isNonSystemPathExecutable(spans[idx].word)) return "";
  const family = inlineScriptTool(baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(spans[idx].word) : spans[idx].word));
  if (family !== "python" && family !== "python3" && family !== "node") return "";
  idx++;
  let seenDash = false;
  while (idx < spans.length) {
    const w = spans[idx].word;
    const rawTok = seg.slice(spans[idx].start, spans[idx].end);
    if (DEV_NULL_WORD_RE.test(w) || DUP_STREAM_WORD_RE.test(w)) {
      idx++;
      continue;
    }
    if (REDIRECT_WORD_RE.test(w) && idx + 1 < spans.length && spans[idx + 1].word === "/dev/null") {
      idx += 2;
      continue;
    }
    if (/[<>]/.test(rawTok)) return "";
    if (w === "-") {
      if (seenDash) return "";
      seenDash = true;
      idx++;
      continue;
    }
    if ((family === "node" && isInlineSafeNodeFlag(w)) || (family !== "node" && SAFE_PY_FLAGS.has(w))) {
      idx++;
      continue;
    }
    return "";
  }
  return family;
}
