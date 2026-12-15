// Mirrors internal/runner/shellpolicy/quoted_heredoc_syntax.go.
// Structural shell-syntax isolation for quoted non-shell heredocs: strips only
// top-level quoted heredoc bodies owned by a known non-shell interpreter/query
// tool (or a non-piped cat/tee) when the entire command contains no shell
// executor, before line-continuation joining and process-substitution
// extraction, while content regex checks continue scanning full
// destructiveScanForms.
import { scanShellWordSpans } from "./command-data-args.js";
import { timeoutPrefixLength } from "./command-wrappers.js";
import { isNonSystemPathExecutable, isUnsafeExecEnvAssignment } from "./readonly-heredoc.js";
import { inlineScriptTool } from "./script-interpreter.js";
import {
  hasGitConfigExecFlag,
  hasShellLoopKeyword,
  isPossibleScriptFileExec,
  isSafeHeredocCleanupTrap,
  isSafeHeredocSourceArgs,
  isSafeLocalEsbuildPath,
  isSafeQuotedHeredocSSHWords,
  isUnsafeFindHeredocArgs,
} from "./trusted-case-split.js";
import {
  isSafeFileHeredocScriptExec,
  isSafeLocalVenvPythonPath,
  isSafeNonShellFileHeredocSegment,
} from "./trusted-exec-helpers.js";

const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const HEREDOC_WORD_RE = /^[A-Za-z_][A-Za-z0-9_]*$/;
const UNSAFE_RAW_CMD_RE = /['"\\<>$`*?[{()|&;]/;
const DYNAMIC_CMD_WORD_RE = /[$*?[{(`\\]/;

const NON_SHELL_HEREDOC_TOOLS = new Set([
  "nodejs", "deno", "bun", "tsx", "ts-node", "esbuild", "lua", "rscript",
  "jq", "sqlite3", "psql", "mysql", "bc",
]);
const NON_SHELL_HEREDOC_KEYWORDS = new Set([
  "while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!",
]);
const SHELL_KEYWORDS = new Set([
  "while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!",
]);
const POSSIBLE_SHELL_EXECUTORS = new Set([
  "sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh",
  "eval", "exec", "source", ".", "xargs", "sandbox-exec", "osascript",
  "sudo", "doas", "su", "ssh", "parallel", "pwsh", "powershell",
  "watch", "script", "env",
  "function", "coproc", "builtin", "trap", "alias", "case", "select",
  "awk", "gawk", "mawk", "nawk", "make", "gmake",
  "expect", "tclsh", "wish", "crontab", "at", "batch", "screen", "tmux",
]);
const ENV_DECL_BUILTINS = new Set([
  "export", "declare", "typeset", "local", "readonly",
]);
const TRUSTED_SCRIPT_RUNNERS = new Set(["deno", "bun", "tsx", "ts-node", "lua"]);

const HEREDOC_OWNER_NONE = 0;
const HEREDOC_OWNER_DIRECT = 1;
const HEREDOC_OWNER_SSH = 2;
const HEREDOC_OWNER_FILE = 3;
const HEREDOC_OWNER_SAFE_FILE = 4;

const isBoundary = (c) => " \t\r\n;&|()<>".includes(c);
const baseName = (w) => (w.includes("/") ? w.slice(w.lastIndexOf("/") + 1) : w);

export function stripNonShellQuotedHeredocs(s, helpers) {
  if (!s.includes("<<")) return null;
  const norm = s.replaceAll("\r\n", "\n");
  const lines = norm.split("\n");
  const chunks = [];
  const state = { quote: "", outer: [] };
  let anyStrip = false;
  let hasDirectHeredoc = false;
  let hasFileHeredoc = false;
  let hasUnsafeFileHeredoc = false;
  let hasSSHHeredoc = false;
  let prevLineCont = false;
  let prevDanglingPipe = false;
  for (let i = 0; i < lines.length; i++) {
    const rawLine = lines[i];
    const taken = scanQuotedHeredocLine(rawLine, state);
    if (!taken) return null;
    if (taken.markers.length === 0) {
      chunks.push({ header: "", rawLines: [rawLine], strip: false });
      prevLineCont = taken.lineCont;
      if (taken.hasToken) prevDanglingPipe = taken.endsWithPipe;
      continue;
    }
    if (prevLineCont || taken.lineCont || taken.markers.length !== 1 || state.outer.length !== 0 || state.quote !== "") {
      return null;
    }
    const m = taken.markers[0];
    const rawLines = [rawLine];
    let found = false;
    while (i + 1 < lines.length) {
      i++;
      rawLines.push(lines[i]);
      const cmp = m.dash ? lines[i].replace(/^\t+/, "") : lines[i];
      if (cmp === m.word) {
        found = true;
        break;
      }
    }
    if (!found) return null;
    const ownerInfo = m.quoted
      ? nonShellQuotedHeredocOwner(taken.line, m.outPos, prevDanglingPipe, helpers, norm)
      : { kind: HEREDOC_OWNER_NONE, ownerStart: 0 };
    prevLineCont = false;
    prevDanglingPipe = taken.endsWithPipe;
    if (ownerInfo.kind === HEREDOC_OWNER_NONE) {
      chunks.push({ header: "", rawLines, ownerStart: 0, strip: false });
      continue;
    }
    if (ownerInfo.kind === HEREDOC_OWNER_DIRECT) hasDirectHeredoc = true;
    else if (ownerInfo.kind === HEREDOC_OWNER_FILE) { hasFileHeredoc = true; hasUnsafeFileHeredoc = true; }
    else if (ownerInfo.kind === HEREDOC_OWNER_SAFE_FILE) hasFileHeredoc = true;
    else if (ownerInfo.kind === HEREDOC_OWNER_SSH) hasSSHHeredoc = true;
    chunks.push({ header: taken.line, rawLines, ownerStart: ownerInfo.ownerStart, strip: true });
    anyStrip = true;
  }
  if (state.quote !== "" || state.outer.length !== 0 || !anyStrip) return null;

  const cand = [];
  let firstStripOffset = -1;
  let offset = 0;
  for (const ch of chunks) {
    if (ch.strip) {
      if (firstStripOffset < 0) firstStripOffset = offset + ch.ownerStart;
      cand.push(ch.header);
      offset += ch.header.length + 1;
    } else {
      cand.push(...ch.rawLines);
      for (const rl of ch.rawLines) offset += rl.length + 1;
    }
  }
  const joined = cand.join("\n");
  const allowSafeSSH = !hasFileHeredoc && hasSSHHeredoc;
  if (!hasFileHeredoc && firstStripOffset > 0 && !hasShellLoopKeyword(joined, helpers)) {
    if (
      hasPossibleShellExecutorWith(joined.slice(0, firstStripOffset), 0, helpers, true, false, false, norm) ||
      hasPossibleShellExecutorWith(joined.slice(firstStripOffset), 0, helpers, false, allowSafeSSH, false, norm)
    ) {
      return null;
    }
    return joined;
  }
  const allowFileScriptExec = hasFileHeredoc && !hasUnsafeFileHeredoc && !hasDirectHeredoc && !hasSSHHeredoc && !hasShellLoopKeyword(joined, helpers);
  if (hasPossibleShellExecutorWith(joined, 0, helpers, false, allowSafeSSH, allowFileScriptExec, norm)) return null;
  return joined;
}

function scanQuotedHeredocLine(rawLine, st) {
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
      if (rawLine[i + 2] === "<") {
        out += "<<<";
        i += 2;
        continue;
      }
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
        if (rawLine[j] === "\\") {
          m.quoted = true;
          j++;
        }
        const start = j;
        while (j < rawLine.length && !isBoundary(rawLine[j])) j++;
        m.word = rawLine.slice(start, j);
      }
      if (!m.word || !HEREDOC_WORD_RE.test(m.word.replaceAll("-", "_"))) return null;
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

function nonShellQuotedHeredocOwner(line, outPos, initialPipedIn, helpers, fullSrc) {
  let quote = "";
  let parenDepth = 0;
  let segStart = 0;
  let pipedIn = initialPipedIn;
  let lastOpBinary = false;
  let ownerFound = false;
  let ownerSeg = "";
  let ownerSegStart = 0;
  let ownerPipedIn = false;
  let ownerPipedOut = false;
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
      if (i === outPos) return { kind: HEREDOC_OWNER_NONE, ownerStart: 0 };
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
        ownerFound = true;
        ownerSeg = line.slice(segStart, i);
        ownerSegStart = segStart;
        ownerPipedIn = pipedIn;
        ownerPipedOut = nextPipe;
      }
      pipedIn = nextPipe;
      lastOpBinary = isBinary;
      i += sepLen - 1;
      segStart = i + 1;
    }
  }
  if (quote !== "" || parenDepth !== 0) return { kind: HEREDOC_OWNER_NONE, ownerStart: 0 };
  if (lastOpBinary && line.slice(segStart, endIdx).trim() === "") return { kind: HEREDOC_OWNER_NONE, ownerStart: 0 };
  if (!ownerFound && outPos >= segStart && outPos <= endIdx) {
    ownerFound = true;
    ownerSeg = line.slice(segStart, endIdx);
    ownerSegStart = segStart;
    ownerPipedIn = pipedIn;
    ownerPipedOut = false;
  }
  if (!ownerFound) return { kind: HEREDOC_OWNER_NONE, ownerStart: 0 };
  return {
    kind: classifyNonShellHeredocSegment(ownerSeg, ownerPipedIn, ownerPipedOut, helpers, fullSrc),
    ownerStart: ownerSegStart,
  };
}

function classifyNonShellHeredocSegment(rawSeg, pipedIn, pipedOut, helpers, fullSrc) {
  let seg = String(rawSeg || "").trim();
  if (!seg || pipedIn) return HEREDOC_OWNER_NONE;
  if (seg.includes("$(")) {
    const unpacked = helpers.extractProcessSubstitutions(seg);
    if (unpacked === seg || hasUnquotedCommandOrProcSub(unpacked)) return HEREDOC_OWNER_NONE;
    const nl = unpacked.indexOf("\n");
    if (nl >= 0) seg = unpacked.slice(0, nl).trim();
  }
  const normalizeAbsoluteTool = helpers.normalizeAbsoluteTool;
  const spans = scanShellWordSpans(seg);
  if (!spans || spans.length === 0) return HEREDOC_OWNER_NONE;
  let idx = 0;
  while (idx < spans.length) {
    const rawTok = seg.slice(spans[idx].start, spans[idx].end);
    if (!/['"\\]/.test(rawTok) && NON_SHELL_HEREDOC_KEYWORDS.has(spans[idx].word)) {
      idx++;
      continue;
    }
    break;
  }
  while (idx < spans.length && ENV_ASSIGN_RE.test(seg.slice(spans[idx].start, spans[idx].end))) {
    if (isUnsafeExecEnvAssignment(spans[idx].word)) return HEREDOC_OWNER_NONE;
    idx++;
  }
  if (idx >= spans.length) return HEREDOC_OWNER_NONE;
  const words = spans.slice(idx).map((sp) => sp.word);
  const unwrapped = unwrapSafeExecPrefixes(words, normalizeAbsoluteTool, fullSrc);
  if (!unwrapped || unwrapped.lookupOnly || unwrapped.words.length === 0) return HEREDOC_OWNER_NONE;
  for (let k = idx; k < idx + unwrapped.consumed; k++) {
    const rt = seg.slice(spans[k].start, spans[k].end);
    if (!ENV_ASSIGN_RE.test(rt) && UNSAFE_RAW_CMD_RE.test(rt)) return HEREDOC_OWNER_NONE;
  }
  const cmdIdx = idx + unwrapped.consumed;
  const rawCmd = seg.slice(spans[cmdIdx].start, spans[cmdIdx].end);
  if (
    !UNSAFE_RAW_CMD_RE.test(rawCmd) &&
    !pipedOut &&
    (isSafeLocalEsbuildPath(spans[cmdIdx].word) || isSafeLocalVenvPythonPath(spans[cmdIdx].word, fullSrc))
  ) {
    return HEREDOC_OWNER_DIRECT;
  }
  if (UNSAFE_RAW_CMD_RE.test(rawCmd) || isNonSystemPathExecutable(spans[cmdIdx].word)) return HEREDOC_OWNER_NONE;
  const base = baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(spans[cmdIdx].word) : spans[cmdIdx].word).toLowerCase();
  if (inlineScriptTool(base) || NON_SHELL_HEREDOC_TOOLS.has(base)) return HEREDOC_OWNER_DIRECT;
  if (base === "ssh" && !pipedOut && isSafeQuotedHeredocSSHWords(unwrapped.words, normalizeAbsoluteTool, fullSrc)) {
    return HEREDOC_OWNER_SSH;
  }
  if ((base === "cat" || base === "tee") && !pipedIn && !pipedOut) {
    return isSafeNonShellFileHeredocSegment(base, unwrapped.words) ? HEREDOC_OWNER_SAFE_FILE : HEREDOC_OWNER_FILE;
  }
  return HEREDOC_OWNER_NONE;
}

function unwrapSafeExecPrefixes(words, normalizeAbsoluteTool, fullSrc = "") {
  const origLen = words.length;
  while (words.length > 0) {
    if (isNonSystemPathExecutable(words[0])) {
      if (isSafeLocalEsbuildPath(words[0]) || isSafeLocalVenvPythonPath(words[0], fullSrc)) {
        return { words, consumed: origLen - words.length, lookupOnly: false };
      }
      return null;
    }
    const base = baseName(normalizeAbsoluteTool ? normalizeAbsoluteTool(words[0]) : words[0]).toLowerCase();
    if (base === "exec") return null;
    if (base === "timeout" || base === "gtimeout") {
      if (words.length === 2 && (words[1] === "--help" || words[1] === "--version")) {
        return { words, consumed: origLen - words.length, lookupOnly: true };
      }
      const end = timeoutPrefixLength(words);
      if (end === null) return null;
      words = words.slice(end);
    } else if (base === "time") {
      words = words.slice(1);
      while (words.length > 0) {
        if (words[0] === "-p") { words = words.slice(1); continue; }
        if (words[0] === "--") { words = words.slice(1); break; }
        if (words[0].startsWith("-")) return null;
        break;
      }
    } else if (base === "nohup") {
      words = words.slice(1);
      if (words.length > 0 && words[0] === "--") words = words.slice(1);
      else if (words.length > 0 && words[0].startsWith("-")) return null;
    } else if (base === "command") {
      if (words.length >= 2 && (words[1] === "-v" || words[1] === "-V")) {
        return { words, consumed: origLen - words.length, lookupOnly: true };
      }
      words = words.slice(1);
      while (words.length > 0) {
        if (words[0] === "-p") { words = words.slice(1); continue; }
        if (words[0] === "--") { words = words.slice(1); break; }
        if (words[0].startsWith("-")) return null;
        break;
      }
    } else if (base === "env") {
      let k = 1;
      while (k < words.length) {
        const w = words[k];
        if (w === "--") { k++; break; }
        if (ENV_ASSIGN_RE.test(w)) {
          if (isUnsafeExecEnvAssignment(w)) return null;
          k++;
        } else if (
          w === "-i" || w === "-" || w === "--ignore-environment" || w === "-0" ||
          (w.startsWith("--unset=") && HEREDOC_WORD_RE.test(w.slice(8))) ||
          w.startsWith("--chdir=")
        ) {
          k++;
        } else if ((w === "-u" || w === "--unset") && k + 1 < words.length && HEREDOC_WORD_RE.test(words[k + 1])) {
          k += 2;
        } else if ((w === "-C" || w === "--chdir") && k + 1 < words.length) {
          k += 2;
        } else if (w.startsWith("-")) {
          return null;
        } else {
          break;
        }
      }
      if (k >= words.length) return null;
      words = words.slice(k);
    } else {
      if (words[0].startsWith("-")) return null;
      return { words, consumed: origLen - words.length, lookupOnly: false };
    }
  }
  return { words, consumed: origLen - words.length, lookupOnly: false };
}

function hasUnquotedChar(s, target) {
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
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
    if (c === target) return true;
  }
  return false;
}

function hasUnquotedBacktick(s) {
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      else if (c === "`") return true;
      continue;
    }
    if (c === "'" || c === '"') quote = c;
    else if (c === "`") return true;
  }
  return false;
}

function hasUnquotedCommandOrProcSub(s) {
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') quote = "";
      else if (c === "$" && s[i + 1] === "(") return true;
      continue;
    }
    if (c === "'" || c === '"') quote = c;
    else if ((c === "$" || c === "<" || c === ">") && s[i + 1] === "(") return true;
  }
  return false;
}

export function hasPossibleShellExecutor(s, depth, helpers) {
  return hasPossibleShellExecutorWith(s, depth, helpers, false, false, false, s);
}

function hasPossibleShellExecutorWith(s, depth, helpers, allowExternalExec, allowSafeSSH, allowFileScriptExec, fullSrc) {
  if (depth > 4 || hasUnquotedBacktick(s)) return true;
  let joined = helpers.joinLineContinuations(s);
  const unpacked = helpers.extractProcessSubstitutions(joined);
  if (unpacked !== joined) joined = unpacked;
  if (hasUnquotedCommandOrProcSub(joined)) return true;
  const spans = helpers.findSubshellSpans(joined);
  if (!spans) return true;
  if (spans.length > 0) {
    for (const [start, end] of spans) {
      if (
        (start > 0 && joined[start - 1] !== "=" && !isBoundary(joined[start - 1])) ||
        (joined.slice(start + 1, end).trim() === "" && (start === 0 || joined[start - 1] !== "="))
      ) {
        return true;
      }
      if (hasPossibleShellExecutorWith(joined.slice(start + 1, end), depth + 1, helpers, allowExternalExec, allowSafeSSH, allowFileScriptExec, fullSrc)) return true;
    }
    joined = helpers.eraseSubshells(joined);
  }
  const { segments, pipedIn } = helpers.splitCommandChainWithPipes(joined);
  for (let i = 0; i < segments.length; i++) {
    const seg = segments[i];
    const wordSpans = scanShellWordSpans(seg);
    if (!wordSpans) return true;
    for (const sp of wordSpans) {
      if (seg.slice(sp.start, sp.end) === "{") return true;
    }
    let words = helpers.shellWords(seg);
    while (words.length > 0 && SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
    while (words.length > 0 && (ENV_ASSIGN_RE.test(words[0]) || isUnsafeExecEnvAssignment(words[0]))) {
      if (isUnsafeExecEnvAssignment(words[0])) return true;
      words = words.slice(1);
    }
    if (words.length === 0) continue;
    const unwrapped = unwrapSafeExecPrefixes(words, helpers.normalizeAbsoluteTool, fullSrc);
    if (!unwrapped) {
      if (allowExternalExec && isNonSystemPathExecutable(words[0]) && !DYNAMIC_CMD_WORD_RE.test(words[0])) continue;
      return true;
    }
    if (unwrapped.lookupOnly || unwrapped.words.length === 0) continue;
    words = unwrapped.words;
    if (words[0] !== "[" && words[0] !== "[[" && DYNAMIC_CMD_WORD_RE.test(words[0])) return true;
    const base = baseName(helpers.normalizeAbsoluteTool(words[0])).toLowerCase();
    if (base === "esbuild" && isSafeLocalEsbuildPath(words[0]) && !pipedIn[i]) continue;
    if (
      isSafeLocalVenvPythonPath(words[0], fullSrc) &&
      !pipedIn[i] &&
      !hasUnquotedChar(seg, "<") &&
      (!isPossibleScriptFileExec(base, words.slice(1)) || (allowFileScriptExec && isSafeFileHeredocScriptExec(base, words.slice(1))))
    ) {
      continue;
    }
    if (base === "find") {
      if (isUnsafeFindHeredocArgs(words.slice(1))) return true;
      continue;
    }
    if (base === "ssh" && allowSafeSSH && !pipedIn[i] && isSafeQuotedHeredocSSHWords(words, helpers.normalizeAbsoluteTool, fullSrc)) {
      continue;
    }
    if ((base === "." || base === "source") && allowExternalExec && isSafeHeredocSourceArgs(words.slice(1))) {
      continue;
    }
    if (
      base === "trap" &&
      isSafeHeredocCleanupTrap(words.slice(1), (body) => !hasPossibleShellExecutorWith(body, depth + 1, helpers, false, false, false, fullSrc))
    ) {
      continue;
    }
    if (POSSIBLE_SHELL_EXECUTORS.has(base) || (!allowExternalExec && isNonSystemPathExecutable(words[0]))) return true;
    if (ENV_DECL_BUILTINS.has(base)) {
      for (const arg of words.slice(1)) {
        if (isUnsafeExecEnvAssignment(arg)) return true;
      }
    }
    if (base === "git" && hasGitConfigExecFlag(words.slice(1))) return true;
    const isInline = Boolean(inlineScriptTool(base));
    if (
      (isInline || TRUSTED_SCRIPT_RUNNERS.has(base) || base === "nodejs" || base === "rscript") &&
      (pipedIn[i] || hasUnquotedChar(seg, "<") || (!allowExternalExec && isPossibleScriptFileExec(base, words.slice(1)) && !(allowFileScriptExec && isSafeFileHeredocScriptExec(base, words.slice(1)))))
    ) {
      return true;
    }
  }
  return false;
}
