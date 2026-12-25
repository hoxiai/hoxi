// POSIX case-statement splitting, subshell-boundary checks, glob command-word
// detection, and quoted-heredoc ssh/find/git helpers.
// Mirrors internal/runner/shellpolicy/trusted_case_split.go.
import { isProtectedPath, isSecretPath, isSensitiveExternalPath } from "./external-path-risk.js";
import { isCredentialEnvNameLexical } from "./hoxi-path-risk.js";
import { attachedInlineCode } from "./inline-script-arguments.js";
import { cleanPolicyPath, isWindowsTempPath } from "./policy-paths.js";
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
const SSH_VAR_HOST_RE = /^(?:[A-Za-z0-9_.-]+@)?\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})$/;
const HEREDOC_CLEANUP_TRAP_SIGNALS = new Set(["EXIT", "0", "HUP", "INT", "TERM", "QUIT", "SIGHUP", "SIGINT", "SIGTERM", "SIGQUIT"]);
const SAFE_NODE_BARE_PKG_RE = /^[A-Za-z0-9@][A-Za-z0-9@/_.-]*$/;
const SAFE_VAR_DIR_PREFIX_RE = /^\$(?:([A-Za-z_][A-Za-z0-9_]*)|\{([A-Za-z_][A-Za-z0-9_]*)\})\/(.+)$/;
const SAFE_VAR_DIR_SEG_RE = /^[A-Za-z0-9][A-Za-z0-9._+-]*$/;
const TRUSTED_VAR_REF_RE = /\$\{?([A-Za-z_][A-Za-z0-9_]*)/g;
const DOWNLOADER_RE = /(?:^|[\s;&|(])(?:\S*\/)?(?:curl|wget)\b/i;
const MACOS_TEMP_RE = /^\/(?:private\/)?var\/folders\/[^/]+\/[^/]+\/t\//i;
export const VAR_DIR_BLOCKED_BINARIES = new Set([
  "sh", "bash", "zsh", "dash", "ksh", "mksh", "yash", "fish", "csh", "tcsh", "pwsh", "powershell", "cmd",
  "sudo", "su", "doas", "pkexec", "busybox", "chroot", "nsenter", "unshare", "rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "chflags", "xattr",
  "dd", "diskutil", "hdiutil", "mount", "umount", "kill", "killall", "pkill", "reboot", "shutdown",
  "eval", "exec", "env", "command", "nohup", "timeout", "gtimeout", "time", "nice", "setsid", "stdbuf", "caffeinate", "arch", "xcrun", "flock",
  "xargs", "find", "parallel", "watch", "script", "make", "gmake", "crontab", "at", "batch", "screen", "tmux", "gdb", "lldb", "vim", "vi", "nvim", "emacs",
  "python", "node", "nodejs", "perl", "ruby", "php", "lua", "deno", "rscript", "irb", "tclsh", "wish", "expect", "go", "npx", "pnpx", "bunx", "tsx", "wrangler",
  "cp", "mv", "ln", "install", "tee", "sed", "awk", "gawk", "mawk", "nawk", "tar", "unzip", "patch",
  "curl", "wget", "http", "https", "xh", "httpie", "ssh", "scp", "sftp", "rsync", "nc", "ncat", "netcat", "socat",
  "telnet", "ftp", "tftp", "openssl", "dig", "nslookup", "host", "ping", "mail", "sendmail",
  "git", "gh", "npm", "pnpm", "yarn", "bun", "cargo", "docker", "podman", "kubectl", "terraform", "helm", "twine", "gem",
  "aws", "gcloud", "az", "security", "osascript", "sandbox-exec", "printenv", "open", "launchctl", "systemctl",
  "dscl", "dseditgroup", "tccutil", "sqlite3", "defaults", "plutil", "scutil", "networksetup", "pmset",
]);
const VAR_DIR_PLANTING_TOOLS = new Set(["ln", "cp", "mv", "install", "chmod"]);
const VAR_DIR_ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const VAR_DIR_SKIP_PREFIXES = new Set(["env", "command", "nohup", "time", "nice", "timeout", "gtimeout", "stdbuf", "caffeinate", "arch", "flock", "setsid"]);
const VAR_DIR_SHELL_KEYWORDS = new Set(["if", "then", "else", "elif", "fi", "do", "done", "while", "until", "for", "in", "case", "esac", "!", "{", "}"]);
const HEREDOC_SOURCE_BLOCKED_NAME_RE = /(?:secret|token|password|passwd|credential|apikey|api_key|private|auth|_key\b)/i;
const PYTHON_BINARY_NAME_RE = /^python\d*(?:\.\d+)*$/;
const GIT_LOCAL_ONLY_SUBCOMMANDS = new Set([
  "status", "diff", "log", "show", "add", "commit", "branch", "checkout", "switch", "restore", "reset",
  "revert", "stash", "tag", "merge", "rebase", "cherry-pick", "rev-parse", "rev-list", "ls-files", "ls-tree",
  "cat-file", "hash-object", "write-tree", "merge-base", "symbolic-ref", "describe", "blame", "shortlog",
  "check-ignore", "check-attr", "clean", "rm", "mv", "grep", "worktree", "reflog", "init", "apply",
  "format-patch", "notes", "for-each-ref", "show-ref", "name-rev", "count-objects", "fsck", "gc", "prune",
  "verify-commit", "verify-tag", "version", "help", "archive",
]);

const SUBSHELL_INTRO_KEYWORDS = new Set([
  "if", "then", "elif", "else", "do", "while", "until", "!", "{", "time", "coproc", "noglob",
]);
const CASE_LEADING_INTRO_KEYWORDS = new Set([
  "{", "!", "if", "then", "else", "elif", "do", "while", "until", "time", "coproc", "noglob",
]);

const CASE_EXPECT_WORD = 1;
const CASE_SCAN_WORD = 2;
const CASE_EXPECT_IN = 3;
const CASE_IN_PATTERN = 4;
const CASE_IN_BODY = 5;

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

function arithCloseIndex(s, start) {
  const subDQ = [];
  let quote = "";
  for (let i = start; i < s.length; i++) {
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
      else if (c === "$" && s[i + 1] === "(") { subDQ.push(true); quote = ""; i++; }
      else if (c === "`") { const e = s.indexOf("`", i + 1); if (e < 0) return -1; i = e; }
      continue;
    }
    if (c === "'" || c === '"') quote = c;
    else if (c === "`") { const e = s.indexOf("`", i + 1); if (e < 0) return -1; i = e; }
    else if (c === "(") subDQ.push(false);
    else if (c === ")") {
      if (subDQ.length > 0) { if (subDQ.pop()) quote = '"'; }
      else if (s[i + 1] === ")") return i;
      else return -1;
    }
  }
  return -1;
}

// Single-pass split of a shell command into executable segments + pipe flags,
// tracking POSIX `case <word> in <pat>[|<pat>]) <body...>;; esac` and nested
// `$(...)` / backtick substitutions.
export function splitShellCommandWithPipes(command, options = {}) {
  const s = String(command || "");
  const stripComments = Boolean(options?.stripComments);
  const stripSubshellParen = Boolean(options?.stripSubshellParen);
  const segments = [];
  const pipedIn = [];
  let cur = "";
  let quote = "";
  let lastPipe = false;
  const caseStack = [];
  const subStack = [];

  const topState = () =>
    caseStack.length > 0 && caseStack[caseStack.length - 1].subDepth === subStack.length
      ? caseStack[caseStack.length - 1].state
      : 0;
  const setTopState = (st) => {
    if (caseStack.length > 0 && caseStack[caseStack.length - 1].subDepth === subStack.length) {
      caseStack[caseStack.length - 1].state = st;
    }
  };
  const popCase = () => {
    if (caseStack.length > 0 && caseStack[caseStack.length - 1].subDepth === subStack.length) {
      caseStack.pop();
    }
  };

  const flush = (nextPipe = false) => {
    const seg = cur.replace(TRAILING_PAREN_RE, "").trim();
    cur = "";
    if (seg === "esac" && topState() !== 0) {
      popCase();
      lastPipe = nextPipe;
      return;
    }
    if (seg) {
      segments.push(seg);
      pipedIn.push(lastPipe);
    }
    lastPipe = nextPipe;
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
    const inArith = subStack.length > 0 && subStack[subStack.length - 1].kind === "a";
    if (quote === "'") {
      if (c === "'") quote = "";
      if (!inArith) cur += c;
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      if (!inArith) cur += c + next;
      i++;
      continue;
    }
    if (quote === '"') {
      if (c === '"') {
        quote = "";
        if (!inArith) cur += c;
      } else if (c === "$" && next === "(") {
        if (s[i + 2] === "(" && arithCloseIndex(s, i + 3) >= 0) {
          quote = "";
          subStack.push({ kind: "a", depth: 0, fromDQ: true });
          i += 2;
        } else {
          flush(false);
          quote = "";
          subStack.push({ kind: "(", depth: 1, fromDQ: true });
          atSegStart = true;
          i++;
        }
      } else if (c === "`") {
        flush(false);
        quote = "";
        subStack.push({ kind: "`", depth: 0, fromDQ: true });
        atSegStart = true;
      } else if (!inArith) {
        cur += c;
      }
      continue;
    }
    if (inArith) {
      const topA = subStack[subStack.length - 1];
      if (c === "'" || c === '"') quote = c;
      else if (c === "$" && next === "(") {
        if (s[i + 2] === "(" && arithCloseIndex(s, i + 3) >= 0) { subStack.push({ kind: "a", depth: 0, fromDQ: false }); i += 2; }
        else { flush(false); subStack.push({ kind: "(", depth: 1, fromDQ: false }); atSegStart = true; i++; }
      } else if (c === "`") { flush(false); subStack.push({ kind: "`", depth: 0, fromDQ: false }); atSegStart = true; }
      else if (c === "(") topA.depth++;
      else if (c === ")") {
        if (topA.depth > 0) topA.depth--;
        else if (next === ")") { subStack.pop(); if (topA.fromDQ) quote = '"'; i++; }
      }
      continue;
    }

    if (stripComments && c === "#" && (i === 0 || " \t\r\n;&|()".includes(s[i - 1]))) {
      while (i < s.length && s[i] !== "\n") i++;
      i--;
      continue;
    }

    const st = topState();
    if (st === CASE_EXPECT_WORD) {
      if (" \t\r\n".includes(c)) continue;
      const nextIdx = skipOneShellWord(i);
      if (nextIdx < 0) {
        setTopState(CASE_SCAN_WORD);
        atSegStart = false;
        i--;
        continue;
      }
      setTopState(CASE_EXPECT_IN);
      i = nextIdx - 1;
      continue;
    }
    if (st === CASE_SCAN_WORD && " \t\r\n;".includes(c)) {
      cur = "";
      setTopState(CASE_EXPECT_IN);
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
        flush(false);
        subStack.push({ kind: "`", depth: 0, fromDQ: false });
        atSegStart = true;
      } else if (c === "$" && next === "(") {
        if (s[i + 2] === "(" && arithCloseIndex(s, i + 3) >= 0) {
          subStack.push({ kind: "a", depth: 0, fromDQ: false });
          i += 2;
        } else {
          flush(false);
          subStack.push({ kind: "(", depth: 1, fromDQ: false });
          atSegStart = true;
          i++;
        }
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
    if (stripSubshellParen && atSegStart && c === "(" && !cur.trim() && isSubshellBoundary(s, i)) {
      if (subStack.length > 0 && subStack[subStack.length - 1].kind === "(") subStack[subStack.length - 1].depth++;
      continue;
    }
    if (atSegStart && st !== CASE_SCAN_WORD) {
      const bare = readBareWord(i);
      if (bare) {
        if (bare.word === "case") {
          cur = "";
          caseStack.push({ state: CASE_EXPECT_WORD, subDepth: subStack.length });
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
      flush(false);
      i++;
      if (i + 1 < s.length && s[i + 1] === "&") i++;
      setTopState(CASE_IN_PATTERN);
      atSegStart = true;
    } else if (st === CASE_IN_BODY && c === ";" && next === "&") {
      flush(false);
      i++;
      setTopState(CASE_IN_PATTERN);
      atSegStart = true;
    } else if (c === "$" && next === "(") {
      if (s[i + 2] === "(" && arithCloseIndex(s, i + 3) >= 0) {
        subStack.push({ kind: "a", depth: 0, fromDQ: false });
        i += 2;
      } else {
        flush(false);
        subStack.push({ kind: "(", depth: 1, fromDQ: false });
        atSegStart = true;
        i++;
      }
    } else if (c === "(") {
      if (subStack.length > 0 && subStack[subStack.length - 1].kind === "(") subStack[subStack.length - 1].depth++;
      cur += c;
    } else if (c === ")") {
      if (subStack.length > 0 && subStack[subStack.length - 1].kind === "(") {
        const top = subStack[subStack.length - 1];
        if (--top.depth === 0) {
          subStack.pop();
          flush(false);
          if (top.fromDQ) quote = '"';
          atSegStart = !top.fromDQ;
          continue;
        }
      }
      cur += c;
    } else if ((c === "&" && next === "&") || (c === "|" && next === "|")) {
      flush(false);
      atSegStart = true;
      i++;
    } else if (c === "|" && next === "&") {
      flush(true);
      atSegStart = true;
      i++;
    } else if (c === "|") {
      flush(true);
      atSegStart = true;
    } else if (c === "\n") {
      const trimmed = cur.trim();
      if (!stripComments && lastPipe && (!trimmed || trimmed.startsWith("#"))) cur = "";
      else flush(false);
      atSegStart = true;
    } else if (c === "`") {
      if (subStack.length > 0 && subStack[subStack.length - 1].kind === "`") {
        const top = subStack.pop();
        flush(false);
        if (top.fromDQ) quote = '"';
        atSegStart = !top.fromDQ;
        continue;
      }
      flush(false);
      subStack.push({ kind: "`", depth: 0, fromDQ: false });
      atSegStart = true;
    } else if (c === ";") {
      flush(false);
      atSegStart = true;
    } else if (c === "&" && (i === 0 || s[i - 1] !== ">") && next !== ">") {
      flush(false);
      atSegStart = true;
    } else {
      cur += c;
    }
  }
  if (topState() !== CASE_IN_PATTERN) {
    flush(false);
  } else {
    const rem = cur.trim();
    if (rem && rem !== "esac") {
      segments.push(rem);
      pipedIn.push(lastPipe);
    }
  }
  return { segments, pipedIn };
}

export function splitTrustedCommandSegments(command) {
  return splitShellCommandWithPipes(command, { stripComments: true, stripSubshellParen: true }).segments;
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

export function hasVarAssignmentInSource(src, name) {
  if (!name) return false;
  if (src.includes(`read ${name}`) || src.includes(`for ${name} `)) return true;
  const escaped = name.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
  return new RegExp(`(?:^|[\\s;&|(])${escaped}\\+?=`).test(src);
}

export function assignsReferencedVar(src, raw) {
  for (const m of String(raw || "").matchAll(TRUSTED_VAR_REF_RE)) {
    if (hasVarAssignmentInSource(src, m[1])) return true;
  }
  return false;
}

function isSafeSSHVarHost(target, fullSrc) {
  const m = SSH_VAR_HOST_RE.exec(String(target || "").trim());
  if (!m) return false;
  const name = m[1] || m[2] || "";
  if (!name || isCredentialEnvNameLexical(name)) return false;
  return !fullSrc || !hasVarAssignmentInSource(fullSrc, name);
}

export function isSafeQuotedHeredocSSHWords(words, normalizeAbsoluteTool, fullSrc = "") {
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
      if (a.includes("$")) return isSafeSSHVarHost(a, fullSrc);
      if (/[`*?[\]]/.test(a)) return false;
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

function isTempPathLexical(p) {
  const cleaned = cleanPolicyPath(p);
  return cleaned.startsWith("/tmp/") || cleaned.startsWith("/private/tmp/") || MACOS_TEMP_RE.test(cleaned) || isWindowsTempPath(cleaned);
}

export function isSafeLocalEsbuildPath(word) {
  if (!word || /[$`*?[\]{}\\]/.test(word)) return false;
  const slash = word.replaceAll("\\", "/");
  const idx = slash.lastIndexOf("node_modules/.bin/esbuild");
  if (idx < 0 || slash.slice(idx) !== "node_modules/.bin/esbuild") return false;
  if (idx > 0 && slash[idx - 1] !== "/") return false;
  return !isProtectedPath(word) && !isSensitiveExternalPath(word);
}

export function isSafeHeredocSourceArgs(args) {
  if (!args || args.length !== 1) return false;
  const p = String(args[0] || "").trim();
  if (!p || p.startsWith("-") || p.startsWith("~") || /[$`*?[\]{}\\<>]/.test(p)) return false;
  const lower = p.replaceAll("\\", "/").toLowerCase();
  const base = lower.slice(lower.lastIndexOf("/") + 1);
  if (!base.endsWith(".env") || base.startsWith(".") || HEREDOC_SOURCE_BLOCKED_NAME_RE.test(base)) return false;
  return !isTempPathLexical(p) && !isSecretPath(p) && !isSensitiveExternalPath(p) && !isProtectedPath(p);
}

export function isSafeHeredocCleanupTrap(args, bodyIsSafe) {
  if (!args || args.length < 2) return false;
  const idx = args[0] === "--" ? 1 : 0;
  if (args.length - idx < 2) return false;
  const body = args[idx];
  if (body.includes("$(") || body.includes("`")) return false;
  for (const sig of args.slice(idx + 1)) {
    if (!HEREDOC_CLEANUP_TRAP_SIGNALS.has(String(sig || "").trim().toUpperCase())) return false;
  }
  if (!body.trim() || body === "-") return true;
  return typeof bodyIsSafe === "function" && bodyIsSafe(body);
}

function hasVerifiedVarDirBuildAndNoPlanting(fullSrc) {
  let hasBuild = false;
  for (const seg of splitTrustedCommandSegments(String(fullSrc || "").replace(/\\\r?\n/g, ""))) {
    const tokens = [];
    let w = "", q = "";
    for (let i = 0; i < seg.length; i++) {
      const c = seg[i];
      if (q === "'") { if (c === "'") q = ""; else w += c; continue; }
      if (c === "\\" && i + 1 < seg.length) { w += seg[++i]; continue; }
      if (q === '"') { if (c === '"') q = ""; else w += c; continue; }
      if (c === "'" || c === '"') { q = c; continue; }
      if (" \t\r\n".includes(c)) { if (w) { tokens.push(w); w = ""; } continue; }
      w += c;
    }
    if (w) tokens.push(w);
    let idx = 0;
    while (idx < tokens.length && (VAR_DIR_SHELL_KEYWORDS.has(tokens[idx]) || VAR_DIR_ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    while (idx < tokens.length) {
      const b = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
      if (!VAR_DIR_SKIP_PREFIXES.has(b)) break;
      idx++;
      while (idx < tokens.length && (tokens[idx].startsWith("-") || VAR_DIR_ENV_ASSIGN_RE.test(tokens[idx]))) idx++;
    }
    if (idx >= tokens.length) continue;
    const base = baseName(tokens[idx].replaceAll("\\", "")).toLowerCase();
    if (VAR_DIR_PLANTING_TOOLS.has(base)) return false;
    const sub = (tokens[idx + 1] || "").trim().toLowerCase();
    if (base === "go" && (sub === "build" || sub === "test")) hasBuild = true;
    else if ((base === "cargo" || base === "swift" || base === "zig") && sub === "build") hasBuild = true;
    else if (["swiftc", "clang", "clang++", "gcc", "g++", "cc", "c++", "rustc"].includes(base)) hasBuild = true;
    else if (base === "cmake" && tokens.slice(idx + 1).includes("--build")) hasBuild = true;
  }
  return hasBuild;
}

export function isSafeVarDirLiteralBinaryWord(raw, fullSrc) {
  if (!fullSrc || DOWNLOADER_RE.test(fullSrc) || !hasVerifiedVarDirBuildAndNoPlanting(fullSrc)) return false;
  let s = String(raw || "").trim();
  if (s.length >= 2 && s.startsWith('"') && s.endsWith('"')) s = s.slice(1, -1);
  if (!s || /['"\\`*?[\] \t\r\n]/.test(s)) return false;
  const m = SAFE_VAR_DIR_PREFIX_RE.exec(s);
  if (!m) return false;
  const varName = m[1] || m[2] || "";
  if (!varName || isCredentialEnvNameLexical(varName)) return false;
  const tail = m[3];
  if (/[${}]/.test(tail) || tail.includes("..")) return false;
  const segs = tail.split("/");
  if (segs.some((seg) => !SAFE_VAR_DIR_SEG_RE.test(seg))) return false;
  const base = segs[segs.length - 1].toLowerCase().replace(/\.(?:exe|cmd|bat)$/, "");
  return Boolean(base) && !base.startsWith("mkfs") && !PYTHON_BINARY_NAME_RE.test(base) && !VAR_DIR_BLOCKED_BINARIES.has(base);
}

export function isLocalOnlyGitWords(words) {
  if (!words || words.length < 2) return false;
  const args = words.slice(1);
  for (let i = 0; i < args.length; i++) {
    if (args[i].dynamic || args[i].procSub) return false;
    const a = args[i].text;
    if (a === "--") return false;
    if (
      a === "-c" || a.startsWith("-c") ||
      a === "--config-env" || a.startsWith("--config-env=") ||
      a === "--exec-path" || a.startsWith("--exec-path=")
    ) {
      return false;
    }
    if (a === "-C" || a === "--git-dir" || a === "--work-tree" || a === "--namespace" || a === "--super-prefix") {
      i++;
      continue;
    }
    if (a.startsWith("-")) continue;
    if (!GIT_LOCAL_ONLY_SUBCOMMANDS.has(a)) return false;
    if (a === "archive") {
      for (const subArg of args.slice(i + 1)) {
        if (subArg.dynamic || subArg.text.startsWith("--remote")) return false;
      }
    }
    return true;
  }
  return false;
}

export function isPossibleScriptFileExec(base, args) {
  const family = inlineScriptTool(base);
  let nodeCheckOnly = false;
  let nodeHasPreload = false;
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
      if (family === "node") {
        if (a === "-c" || a === "--check") {
          nodeCheckOnly = true;
          continue;
        }
        if (
          SAFE_NODE_FLAGS.has(a) ||
          a === "--preserve-symlinks" ||
          a === "--experimental-strip-types" ||
          a === "--enable-source-maps" ||
          a.startsWith("--disable-warning=") ||
          a.startsWith("--max-old-space-size=") ||
          a.startsWith("--conditions=")
        ) {
          continue;
        }
        if ((a === "--import" || a === "--loader") && i + 1 < args.length) {
          const mod = args[i + 1];
          if (!mod.startsWith(".") && !mod.startsWith("/") && !mod.includes("..") && SAFE_NODE_BARE_PKG_RE.test(mod)) {
            nodeHasPreload = true;
            i++;
            continue;
          }
        }
        if (nodeCheckOnly && !nodeHasPreload && !a.startsWith("-")) return false;
      } else if (SAFE_PY_FLAGS.has(a)) {
        continue;
      }
    }
    return true;
  }
  return false;
}
