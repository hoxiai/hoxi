// POSIX case-statement splitting, subshell-boundary checks, glob command-word
// detection, and quoted-heredoc ssh/find/git helpers.
// Mirrors internal/runner/shellpolicy/trusted_case_split.go.
import { attachedInlineCode } from "./inline-script-arguments.js";
import { isNonSystemPathExecutable } from "./readonly-heredoc.js";
import { inlineScriptTool } from "./script-interpreter.js";
import { HARMLESS_ENV_VARS, shellExpansionNames } from "./shell-constants.js";

const TRAILING_PAREN_RE = /\)\s*$/;
const SSH_HOST_SPEC_RE = /^(?:[A-Za-z0-9_.-]+@)?([A-Za-z0-9_.-]+)$/;
const SSH_NUMERIC_OR_ZERO_OCTET_IP_RE = /^(?:\d+|0x[0-9a-f]+|0\d+(?:\.[0-9a-fx]+)+)$/i;
const SSH_SAFE_SHORT_FLAG_RE = /^-[TtnNqv46AaCxXYy]+$/;
const SSH_UNSAFE_OPT_RE = /(?:proxycommand|localcommand|permitlocalcommand|knownhostscommand|identityfile|include|identityagent)/i;
const SSH_BLOCKED_KEY_BASENAMES = new Set(["authorized_keys", "known_hosts", "config", "environment", "rc", ".ssh"]);
const FIND_ACTION_RE = /^-(exec\w*|ok\w*|delete|fprint\w*|fls)$/;
const REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;
const SAFE_PY_FLAGS = new Set(["-u", "-B", "-E", "-s", "-S", "-O", "-OO", "-q", "-I"]);
const SAFE_NODE_FLAGS = new Set(["--no-warnings", "--input-type=module", "--input-type=commonjs", "-c", "--check"]);
const NODE_INLINE_FLAGS = new Set(["-e", "--eval", "-p", "--print", "-pe", "-ep"]);

const SUBSHELL_INTRO_KEYWORDS = new Set([
  "if", "then", "elif", "else", "do", "while", "until", "!", "{", "time", "coproc", "noglob",
]);
const CASE_LEADING_INTRO_KEYWORDS = new Set([
  "{", "!", "if", "then", "else", "elif", "do", "while", "until", "time", "coproc", "noglob",
]);

const CASE_EXPECT_WORD = 1;
const CASE_EXPECT_IN = 2;
const CASE_IN_PATTERN = 3;
const CASE_IN_BODY = 4;

const isBoundary = (c) => " \t\r\n;&|()<>".includes(c);
const baseName = (w) => (w.includes("/") ? w.slice(w.lastIndexOf("/") + 1) : w);

export function isGlobCommandWord(w) {
  if (!w) return false;
  if (w.includes("*") || w.includes("?")) return true;
  return w !== "[" && w !== "[[" && w.includes("[");
}

// Reports whether `(` at openIdx begins a POSIX shell subshell rather than
// non-shell call/expression syntax like `count(*)`, `fetch(...)`, or `arr=(a)`.
export function isSubshellBoundary(s, openIdx) {
  let j = openIdx - 1;
  let hadSpace = false;
  while (j >= 0 && (s[j] === " " || s[j] === "\t")) {
    hadSpace = true;
    j--;
  }
  if (j < 0) return true;
  if (";&|(\n\r{!".includes(s[j])) return true;
  if (!hadSpace) return false;
  const end = j + 1;
  while (j >= 0 && !isBoundary(s[j])) j--;
  return SUBSHELL_INTRO_KEYWORDS.has(s.slice(j + 1, end));
}

// Single-pass split of a shell command into executable segments for structural
// checks, tracking POSIX `case <word> in <pat>[|<pat>]) <body...>;; esac`.
export function splitTrustedCommandSegments(command) {
  const s = String(command || "");
  const segments = [];
  let cur = "";
  let quote = "";
  const caseStack = [];

  const topState = () => (caseStack.length > 0 ? caseStack[caseStack.length - 1] : 0);
  const setTopState = (st) => {
    if (caseStack.length > 0) caseStack[caseStack.length - 1] = st;
  };
  const popCase = () => {
    if (caseStack.length > 0) caseStack.pop();
  };

  const flush = () => {
    const seg = cur.replace(TRAILING_PAREN_RE, "").trim();
    cur = "";
    if (!seg) return;
    if (seg === "esac" && caseStack.length > 0) {
      popCase();
      return;
    }
    segments.push(seg);
  };

  const readBareWord = (start) => {
    let j = start;
    while (j < s.length) {
      const ch = s[j];
      if (" \t\r\n;&|()".includes(ch)) break;
      if (ch === "'" || ch === '"' || ch === "\\" || ch === "$" || ch === "`") return null;
      j++;
    }
    return j === start ? null : { word: s.slice(start, j), nextIdx: j };
  };

  const skipOneShellWord = (start) => {
    let j = start;
    let q = "";
    while (j < s.length) {
      const ch = s[j];
      if (q === "'") {
        if (ch === "'") q = "";
        j++;
        continue;
      }
      if (ch === "\\" && j + 1 < s.length) {
        j += 2;
        continue;
      }
      if (q === '"') {
        if (ch === "`" || (ch === "$" && j + 1 < s.length && s[j + 1] === "(")) return -1;
        if (ch === '"') q = "";
        j++;
        continue;
      }
      if (ch === "'" || ch === '"') {
        q = ch;
        j++;
        continue;
      }
      if (ch === "`") return -1;
      if (" \t\r\n;&|()".includes(ch)) break;
      j++;
    }
    return q !== "" || j === start ? -1 : j;
  };

  let atSegStart = true;
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    const next = i + 1 < s.length ? s[i + 1] : "";
    if (quote === "'") {
      if (c === "'") quote = "";
      cur += c;
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      cur += c + next;
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') {
        quote = "";
        cur += c;
      } else if (c === "$" && next === "(") {
        if (topState() === CASE_IN_PATTERN) popCase();
        flush();
        atSegStart = true;
        i++;
      } else if (c === "`") {
        if (topState() === CASE_IN_PATTERN) popCase();
        flush();
        atSegStart = true;
      } else {
        cur += c;
      }
      continue;
    }

    if (c === "#" && (i === 0 || " \t\r\n;&|()".includes(s[i - 1]))) {
      while (i < s.length && s[i] !== "\n") i++;
      i--;
      continue;
    }

    const st = topState();
    if (st === CASE_EXPECT_WORD) {
      if (" \t\r\n".includes(c)) continue;
      const nextIdx = skipOneShellWord(i);
      if (nextIdx < 0) {
        popCase();
        cur += c;
        atSegStart = false;
        continue;
      }
      setTopState(CASE_EXPECT_IN);
      i = nextIdx - 1;
      continue;
    }
    if (st === CASE_EXPECT_IN) {
      if (" \t\r\n;".includes(c)) continue;
      const bare = readBareWord(i);
      if (bare && bare.word === "in") {
        setTopState(CASE_IN_PATTERN);
        cur = "";
        atSegStart = true;
        i = bare.nextIdx - 1;
        continue;
      }
      popCase();
      cur += c;
      atSegStart = false;
      continue;
    }
    if (st === CASE_IN_PATTERN) {
      if (!cur.trim()) {
        if (" \t\r\n;".includes(c)) continue;
        const bare = readBareWord(i);
        if (bare && bare.word === "esac") {
          popCase();
          atSegStart = true;
          i = bare.nextIdx - 1;
          continue;
        }
      }
      if (c === "'" || c === '"') {
        quote = c;
        cur += c;
      } else if (c === "`") {
        popCase();
        flush();
        atSegStart = true;
      } else if (c === "$" && next === "(") {
        popCase();
        flush();
        atSegStart = true;
        i++;
      } else if (c === ")") {
        cur = "";
        setTopState(CASE_IN_BODY);
        atSegStart = true;
      } else if (c === ";" && next === ";") {
        cur = "";
        i++;
      } else {
        cur += c;
      }
      continue;
    }

    if (atSegStart && (c === " " || c === "\t" || c === "\r")) {
      cur += c;
      continue;
    }
    if (atSegStart && c === "(" && !cur.trim() && isSubshellBoundary(s, i)) {
      continue;
    }
    if (atSegStart) {
      const bare = readBareWord(i);
      if (bare) {
        if (bare.word === "case") {
          cur = "";
          caseStack.push(CASE_EXPECT_WORD);
          i = bare.nextIdx - 1;
          continue;
        }
        if (bare.word === "esac" && st === CASE_IN_BODY) {
          cur = "";
          popCase();
          i = bare.nextIdx - 1;
          continue;
        }
        if (CASE_LEADING_INTRO_KEYWORDS.has(bare.word)) {
          cur += bare.word;
          i = bare.nextIdx - 1;
          continue;
        }
      }
      if (c !== "\n" && c !== ";") atSegStart = false;
    }

    if (c === "'" || c === '"') {
      quote = c;
      cur += c;
    } else if (st === CASE_IN_BODY && c === ";" && next === ";") {
      flush();
      i++;
      if (i + 1 < s.length && s[i + 1] === "&") i++;
      setTopState(CASE_IN_PATTERN);
      atSegStart = true;
    } else if (st === CASE_IN_BODY && c === ";" && next === "&") {
      flush();
      i++;
      setTopState(CASE_IN_PATTERN);
      atSegStart = true;
    } else if ((c === "&" && next === "&") || (c === "|" && next === "|") || (c === "$" && next === "(") || (c === "|" && next === "&")) {
      flush();
      atSegStart = true;
      i++;
    } else if (c === "|" || c === ";" || c === "`" || c === "\n") {
      flush();
      atSegStart = true;
    } else if (c === "&" && (i === 0 || s[i - 1] !== ">") && next !== ">") {
      flush();
      atSegStart = true;
    } else {
      cur += c;
    }
  }
  if (topState() !== CASE_IN_PATTERN) {
    flush();
  } else {
    const rem = cur.trim();
    if (rem && rem !== "esac") segments.push(rem);
  }
  return segments;
}

export function isSSHIdentityKeyArg(raw) {
  let p = String(raw || "").trim();
  if (!p || p.includes("..") || /[*?[`;&|<>()]/.test(p)) return false;
  for (const pfx of ["~/", "$HOME/", "${HOME}/"]) {
    if (p.startsWith(pfx) && p.length > pfx.length) {
      p = "/Users/u/" + p.slice(pfx.length);
      break;
    }
  }
  if (p.includes("$")) return false;
  const slash = p.replaceAll("\\", "/").toLowerCase();
  if (!slash.includes("/.ssh/")) return false;
  const base = slash.slice(slash.lastIndexOf("/") + 1);
  return Boolean(base) && !SSH_BLOCKED_KEY_BASENAMES.has(base);
}

export function isNonLoopbackSSHHost(target) {
  if (!target || target.startsWith("-")) return false;
  const m = SSH_HOST_SPEC_RE.exec(target);
  if (!m) return false;
  const host = m[1].toLowerCase().replace(/\.+$/, "");
  if (!host || host === "localhost" || host.endsWith(".localhost") || host === "localhost.localdomain") {
    return false;
  }
  if (host === "0" || host === "0.0.0.0" || host === "::1" || host.startsWith("127.") || host.startsWith("0.")) {
    return false;
  }
  return !SSH_NUMERIC_OR_ZERO_OCTET_IP_RE.test(host);
}

export function isSafeQuotedHeredocSSHWords(words, normalizeAbsoluteTool) {
  if (!words || words.length < 2 || isNonSystemPathExecutable(words[0])) return false;
  const tool = normalizeAbsoluteTool ? normalizeAbsoluteTool(words[0]) : words[0];
  if (baseName(tool).toLowerCase() !== "ssh") return false;
  const args = words.slice(1);
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a.includes("<") || a.includes(">")) return false;
    if (a === "-i") {
      if (i + 1 >= args.length || !isSSHIdentityKeyArg(args[i + 1])) return false;
      i++;
    } else if (a.startsWith("-i") && a.length > 2) {
      if (!isSSHIdentityKeyArg(a.slice(2))) return false;
    } else if (a === "-o") {
      if (i + 1 >= args.length || /[<>$`]/.test(args[i + 1]) || SSH_UNSAFE_OPT_RE.test(args[i + 1])) return false;
      i++;
    } else if (a.startsWith("-o") && a.length > 2) {
      if (/[<>$`]/.test(a.slice(2)) || SSH_UNSAFE_OPT_RE.test(a.slice(2))) return false;
    } else if (a === "-p" || a === "-l" || a === "-J") {
      if (i + 1 >= args.length || /[<>$`]/.test(args[i + 1])) return false;
      i++;
    } else if (a.startsWith("-p") && a.length > 2) {
      if (/[<>$`]/.test(a.slice(2))) return false;
    } else if (SSH_SAFE_SHORT_FLAG_RE.test(a)) {
      continue;
    } else if (a.startsWith("-")) {
      return false;
    } else {
      if (/[$`*?[\]]/.test(a)) return false;
      return isNonLoopbackSSHHost(a);
    }
  }
  return false;
}

export function isUnsafeFindHeredocArgs(args) {
  for (const a of args) {
    if (FIND_ACTION_RE.test(a)) return true;
    if (a.includes("`") || a.includes("$(")) return true;
    if (a.includes("$")) {
      if (a.startsWith("-")) return true;
      const names = shellExpansionNames(a);
      if (!names || names.length === 0) return true;
      if (names.some((name) => !HARMLESS_ENV_VARS.has(name))) return true;
    }
  }
  return false;
}

const LOOP_SKIP_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);

export function hasShellLoopKeyword(s, helpers) {
  const { segments } = helpers.splitCommandChainWithPipes(helpers.joinLineContinuations(s));
  for (const seg of segments) {
    for (const w of helpers.shellWords(seg)) {
      if (w === "for" || w === "while" || w === "until") return true;
      if (!LOOP_SKIP_KEYWORDS.has(w)) break;
    }
  }
  return false;
}

export function hasGitConfigExecFlag(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--" || !a.startsWith("-")) return false;
    if (
      a === "-c" || a.startsWith("-c") ||
      a === "--config-env" || a.startsWith("--config-env=") ||
      a === "--exec-path" || a.startsWith("--exec-path=")
    ) {
      return true;
    }
    if (a === "-C" || a === "--git-dir" || a === "--work-tree" || a === "--namespace" || a === "--super-prefix") {
      i++;
    }
  }
  return false;
}

export function isPossibleScriptFileExec(base, args) {
  const family = inlineScriptTool(base);
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (DEV_NULL_WORD_RE.test(a) || DUP_STREAM_WORD_RE.test(a)) continue;
    if (REDIRECT_WORD_RE.test(a)) {
      i++;
      continue;
    }
    if (a.startsWith(">") || a.startsWith("1>") || a.startsWith("2>") || a.startsWith("&>")) continue;
    if (a === "-v" || a === "-V" || a === "--version" || a === "-h" || a === "--help") continue;
    if (a === "-") return false;
    if (family === "node" || family === "python" || family === "python3") {
      if (attachedInlineCode(family, a) || (family === "node" ? NODE_INLINE_FLAGS.has(a) : a === "-c")) {
        return false;
      }
      if (family === "node" ? SAFE_NODE_FLAGS.has(a) : SAFE_PY_FLAGS.has(a)) continue;
    }
    return true;
  }
  return false;
}
