// Parsed checks for execution-controlling shell writes (`cp`/`mv`/`install`/
// `ln`/`rsync`/`tee`/`sed -i`), wrapped high-risk commands (`sh -c`/`eval`/
// `xargs`), and script-created-then-run chains. Mirrors
// internal/runner/shellpolicy/protected_shell_write.go.

import { unwrapCommandPrefixes } from "./command-wrappers.js";
import {
  isClaudeSkillReadPath,
  isGlobalClaudeHomePath,
  isGlobalHoxiHomePath,
  isProjectClaudeConfigReadPath,
  isProjectHoxiDocReadPath,
  isProjectHoxiMemorySessionReadPath,
  isProjectHoxiScratchReadPath,
  isRoutineHoxiSubpath,
  isSecretPath,
  stripWorktreePrefix,
} from "./external-path-risk.js";
import { argvCategory } from "./unattended-tools.js";

const PROTECTED_CONTROL_TARGET_RE = /(?:^|\/)(?:\.(?:git\/(?:hooks(?:\/|$)|config$)|opencode(?:\/|$)|claude(?:\/|$)|agents(?:\/|$)|hoxi\/(?:skills|commands|agents|hooks|memory)(?:\/|$)|vscode\/settings\.json$|gemini\/(?:settings|config\/hooks)\.json$)|hoxi\.json$)/i;
const WRAPPED_PRIV_TOKEN_RE = /(?:^|[\s;&|('"`])(?:sudo|su|doas)(?:$|[\s;&|)'"`])/i;
const WRAPPED_PUBLISH_TOKEN_RE = /(?:^|[\s;&|('"`])(?:gh\s+(?:release\s+create|pr\s+merge)|(?:npm|pnpm|yarn|bun)\s+(?:-r\s+|--recursive\s+)?publish|cargo\s+publish|twine\s+upload|gem\s+push|docker\s+push|terraform\s+(?:apply|destroy)|kubectl\s+(?:apply|delete)|helm\s+(?:install|upgrade)|(?:\.\/)?scripts\/ai-release\.sh)(?:$|[\s;&|)'"`])/i;
const WRAPPED_GIT_PUSH_RE = /(?:^|[\s;&|('"`])git(?:\s+-C\s+\S+|\s+-c\s+\S+|\s+--git-dir=\S+|\s+--work-tree=\S+)*\s+push(?:$|[\s;&|)'"`])/i;
const SHELL_SCRIPT_RUN_RE = /(?:^|[\s;&|(])(?:\S*\/)?(?:ba|z)?sh[ \t]+(?:-o[ \t]+\S+[ \t]+|-\S+[ \t]+)*["']?([^\s;&|()<>'"]+\.(?:sh|bash|zsh))/g;

const CP_VALUE_FLAGS = new Set(["-t", "--target-directory", "-S", "--suffix", "--no-preserve", "--sparse"]);
const RSYNC_VALUE_FLAGS = new Set([
  "-e", "--rsh", "--rsync-path", "--exclude", "--include", "--exclude-from", "--include-from",
  "-f", "--filter", "--chmod", "--chown", "--log-file", "--log-file-format", "--out-format",
  "--link-dest", "--compare-dest", "--copy-dest", "-T", "--temp-dir", "--bwlimit", "--max-size",
  "--min-size", "--timeout", "--contimeout", "--port", "--address", "--backup-dir", "--suffix",
  "--iconv", "--files-from", "--password-file", "--partial-dir", "--usermap", "--groupmap",
]);
const XARGS_SKIP_VALUE_FLAGS = new Set([
  "-I", "-J", "-L", "-n", "-P", "-R", "-S", "-s", "-E", "-d", "-a",
  "--max-args", "--max-procs", "--delimiter", "--arg-file", "--replace",
  "--eof", "--max-lines", "--max-chars",
]);
const BENIGN_SCRIPT_MENTION_TOOLS = new Set([
  "echo", "printf", "ls", "stat", "file", "test", "[", "[[",
  "head", "tail", "cat", "wc", "grep", "egrep", "fgrep", "rg", "diff", "cmp", "chmod",
]);
const NESTED_SHELL_TOOLS = new Set(["sh", "bash", "zsh", "dash", "ksh", "mksh"]);
const SHELL_KW = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);
const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SUDO_VAL_FLAGS = new Set(["-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U", "-D"]);
const REDIR_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;

function baseName(word) {
  const cleaned = String(word || "").replaceAll("\\", "");
  const slash = cleaned.lastIndexOf("/");
  return (slash === -1 ? cleaned : cleaned.slice(slash + 1)).toLowerCase();
}

function splitScanSegments(s) {
  const segs = [];
  let quote = "";
  let start = 0;
  const flush = (end) => {
    const seg = s.slice(start, end).trim();
    if (seg) segs.push(seg);
  };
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
    if (c === "'" || c === '"') quote = c;
    else if (c === ";" || c === "\n" || c === "(" || c === ")") {
      flush(i);
      start = i + 1;
    } else if (c === "|") {
      flush(i);
      if (s[i + 1] === "|") i++;
      start = i + 1;
    } else if (c === "&") {
      if ((i > 0 && s[i - 1] === ">") || s[i + 1] === ">") continue;
      flush(i);
      if (s[i + 1] === "&") i++;
      start = i + 1;
    }
  }
  flush(s.length);
  return segs;
}

function unwrapPriv(words) {
  if (words.length === 0) return words;
  const base = baseName(words[0]);
  let i = 1;
  while (i < words.length) {
    const w = words[i];
    if (w === "--") { i++; break; }
    if (w.startsWith("-")) {
      i += (base === "sudo" && SUDO_VAL_FLAGS.has(w)) || (base === "doas" && (w === "-u" || w === "-C")) ? 2 : 1;
      continue;
    }
    if (ENV_ASSIGN_RE.test(w)) { i++; continue; }
    break;
  }
  return words.slice(i);
}

function extractShellC(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") break;
    if (a === "-o" || a === "+o") { i++; continue; }
    if (a === "-c" || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("c"))) {
      return i + 1 < args.length ? args[i + 1] : "";
    }
    if (!a.startsWith("-") && !a.startsWith("+")) break;
  }
  return "";
}

function extractSuC(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if ((a === "-c" || a === "--command") && i + 1 < args.length) return args[i + 1];
    if (a.startsWith("--command=")) return a.slice("--command=".length);
  }
  return "";
}

function xargsTargetWords(args) {
  let i = 0;
  while (i < args.length && args[i].startsWith("-")) {
    const a = args[i];
    if (a === "--") { i++; break; }
    if (XARGS_SKIP_VALUE_FLAGS.has(a)) { i += 2; continue; }
    i++;
  }
  return i >= args.length ? [] : args.slice(i);
}

export function isProtectedControlPathTarget(raw) {
  const p = String(raw || "").trim();
  if (!p) return false;
  const slash = p.replaceAll("\\", "/").replace(/\/+$/, "");
  return slash !== "" && PROTECTED_CONTROL_TARGET_RE.test(slash);
}

export function isSafeCopySourcePath(raw) {
  const p = String(raw || "").trim();
  if (!p || /[$`]/.test(p)) return false;
  if (isGlobalHoxiHomePath(p) || isGlobalClaudeHomePath(p) || isSecretPath(p)) return false;
  if (p.replaceAll("\\", "/").split("/").includes("..")) return false;
  const slash = p.replaceAll("\\", "/").replace(/\/+$/, "").toLowerCase();
  const stripped = stripWorktreePrefix(slash);
  return (
    isRoutineHoxiSubpath(stripped) ||
    isClaudeSkillReadPath(p, false) ||
    isProjectClaudeConfigReadPath(p) ||
    isProjectHoxiMemorySessionReadPath(p) ||
    isProjectHoxiDocReadPath(p) ||
    isProjectHoxiScratchReadPath(p)
  );
}

export function copyWriteTargets(base, args) {
  if (base === "rsync") {
    for (const a of args) {
      if (a === "--") break;
      if (a === "--remove-source-files" || a === "--remove-sent-files") return null;
    }
    const pos = [];
    let afterDD = false;
    for (let i = 0; i < args.length; i++) {
      const a = args[i];
      if (!afterDD && a === "--") { afterDD = true; continue; }
      if (!afterDD && a.startsWith("-")) {
        if (a.includes("=")) continue;
        if (RSYNC_VALUE_FLAGS.has(a)) i++;
        continue;
      }
      pos.push(a);
    }
    if (pos.length < 2) return null;
    const out = [pos[pos.length - 1]];
    for (const src of pos.slice(0, -1)) {
      if (!isSafeCopySourcePath(src)) out.push(src);
    }
    return out;
  }
  const targetDirs = [];
  const pos = [];
  let afterDD = false;
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (!afterDD && a === "--") { afterDD = true; continue; }
    if (!afterDD && a.startsWith("-")) {
      if (a === "-t" || a === "--target-directory") {
        if (i + 1 >= args.length) return null;
        targetDirs.push(args[i + 1]);
        i++;
        continue;
      }
      if (a.startsWith("--target-directory=")) {
        targetDirs.push(a.slice("--target-directory=".length));
        continue;
      }
      if (a.startsWith("-t") && a.length > 2 && !a.startsWith("--")) {
        targetDirs.push(a.slice(2));
        continue;
      }
      if (a.includes("=")) continue;
      if (CP_VALUE_FLAGS.has(a)) i++;
      continue;
    }
    pos.push(a);
  }
  if (targetDirs.length > 0) {
    const out = [...targetDirs];
    for (const src of pos) {
      if (!isSafeCopySourcePath(src)) out.push(src);
    }
    return out;
  }
  if (pos.length < 2) return null;
  const out = [pos[pos.length - 1]];
  for (const src of pos.slice(0, -1)) {
    if (!isSafeCopySourcePath(src)) out.push(src);
  }
  return out;
}

function hasProtectedControlWriteWords(words) {
  if (words.length < 2) return false;
  const base = baseName(words[0]);
  const args = words.slice(1);
  if (base === "cp" || base === "rsync") {
    const targets = copyWriteTargets(base, args) || args;
    return targets.some(isProtectedControlPathTarget);
  }
  if (base === "mv" || base === "install" || base === "ln" || base === "tee") {
    return args.some(isProtectedControlPathTarget);
  }
  if (base === "sed") {
    let inPlace = false;
    for (const a of args) {
      if (a === "--") break;
      if (a === "--in-place" || a.startsWith("--in-place=") || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("i"))) {
        inPlace = true;
        break;
      }
    }
    return inPlace && args.some(isProtectedControlPathTarget);
  }
  return false;
}

function hasProtectedControlShellWriteDepth(text, depth, shellWords) {
  if (depth > 4) return false;
  for (const seg of splitScanSegments(text)) {
    let words = shellWords(seg);
    while (words.length > 0 && SHELL_KW.has(words[0])) words = words.slice(1);
    while (words.length > 0 && ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
    if (words.length === 0) continue;
    const unwrapped = unwrapCommandPrefixes(words);
    if (unwrapped && !unwrapped.lookupOnly && unwrapped.words.length > 0) words = unwrapped.words;
    let base = baseName(words[0]);
    if (base === "sudo" || base === "doas") {
      words = unwrapPriv(words);
      if (words.length === 0) continue;
      const inner = unwrapCommandPrefixes(words);
      if (inner && !inner.lookupOnly && inner.words.length > 0) words = inner.words;
      base = baseName(words[0]);
    }
    if (NESTED_SHELL_TOOLS.has(base)) {
      const inner = extractShellC(words.slice(1));
      if (inner && hasProtectedControlShellWriteDepth(inner, depth + 1, shellWords)) return true;
    } else if (base === "su") {
      const inner = extractSuC(words.slice(1));
      if (inner && hasProtectedControlShellWriteDepth(inner, depth + 1, shellWords)) return true;
    } else if (base === "eval" && words.length > 1) {
      if (hasProtectedControlShellWriteDepth(words.slice(1).join(" "), depth + 1, shellWords)) return true;
    }
    if (base === "xargs") {
      const target = xargsTargetWords(words.slice(1));
      if (target.length > 0 && hasProtectedControlWriteWords(target)) return true;
      continue;
    }
    if (hasProtectedControlWriteWords(words)) return true;
  }
  return false;
}

export function hasProtectedControlShellWrite(blob, shellWords) {
  const lower = String(blob || "").toLowerCase();
  if (
    !lower.includes(".git") && !lower.includes(".opencode") && !lower.includes(".claude") &&
    !lower.includes(".agents") && !lower.includes(".hoxi") && !lower.includes(".vscode") &&
    !lower.includes(".gemini") && !lower.includes("hoxi.json")
  ) {
    return false;
  }
  return hasProtectedControlShellWriteDepth(String(blob || ""), 0, shellWords);
}

function scanWrappedPayload(payload, depth, res, shellWords) {
  if (WRAPPED_PRIV_TOKEN_RE.test(payload)) res.privilege = true;
  if (WRAPPED_PUBLISH_TOKEN_RE.test(payload)) res.publish = true;
  if (WRAPPED_GIT_PUSH_RE.test(payload)) res.gitPush = true;
  for (const seg of splitScanSegments(payload)) {
    let words = shellWords(seg);
    while (words.length > 0 && SHELL_KW.has(words[0])) words = words.slice(1);
    while (words.length > 0 && ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
    if (words.length === 0) continue;
    const unwrapped = unwrapCommandPrefixes(words);
    if (unwrapped && !unwrapped.lookupOnly && unwrapped.words.length > 0) words = unwrapped.words;
    const base = baseName(words[0]);
    const cat = argvCategory(words);
    if (cat === "privilege") res.privilege = true;
    else if (cat === "publish") {
      if (base === "git") res.gitPush = true;
      else res.publish = true;
    }
  }
  classifyWrappedHighRiskDepth(payload, depth, res, shellWords);
}

function classifyWrappedHighRiskDepth(text, depth, res, shellWords) {
  if (depth > 4) return;
  for (const seg of splitScanSegments(text)) {
    let words = shellWords(seg);
    while (words.length > 0 && SHELL_KW.has(words[0])) words = words.slice(1);
    while (words.length > 0 && ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
    if (words.length === 0) continue;
    const unwrapped = unwrapCommandPrefixes(words);
    if (unwrapped && !unwrapped.lookupOnly && unwrapped.words.length > 0) words = unwrapped.words;
    const base = baseName(words[0]);
    if (NESTED_SHELL_TOOLS.has(base)) {
      const inner = extractShellC(words.slice(1));
      if (inner) scanWrappedPayload(inner, depth + 1, res, shellWords);
    } else if (base === "eval" && words.length > 1) {
      const idx = seg.toLowerCase().indexOf("eval");
      if (idx >= 0) {
        const rest = seg.slice(idx + 4).trim();
        if (WRAPPED_PRIV_TOKEN_RE.test(rest)) res.privilege = true;
        if (WRAPPED_PUBLISH_TOKEN_RE.test(rest)) res.publish = true;
        if (!res.publish && WRAPPED_GIT_PUSH_RE.test(rest)) res.gitPush = true;
      }
    } else if (base === "xargs") {
      let target = xargsTargetWords(words.slice(1));
      if (target.length === 0) continue;
      const innerUnwrapped = unwrapCommandPrefixes(target);
      if (innerUnwrapped && !innerUnwrapped.lookupOnly && innerUnwrapped.words.length > 0) target = innerUnwrapped.words;
      const tBase = baseName(target[0]);
      const cat = argvCategory(target);
      if (cat === "privilege") res.privilege = true;
      else if (cat === "publish") {
        if (tBase === "git") res.gitPush = true;
        else res.publish = true;
      }
      if (NESTED_SHELL_TOOLS.has(tBase)) {
        const inner = extractShellC(target.slice(1));
        if (inner) scanWrappedPayload(inner, depth + 1, res, shellWords);
      } else if (tBase === "eval" && target.length > 1) {
        scanWrappedPayload(target.slice(1).join(" "), depth + 1, res, shellWords);
      }
    }
  }
}

export function classifyWrappedHighRisk(text, shellWords) {
  const res = { privilege: false, publish: false, gitPush: false };
  classifyWrappedHighRiskDepth(String(text || ""), 0, res, shellWords);
  return res;
}

function hasNonNullFileRedirect(seg, shellWords) {
  const words = shellWords(seg);
  for (let i = 0; i < words.length; i++) {
    const w = words[i];
    if (DEV_NULL_WORD_RE.test(w) || DUP_STREAM_WORD_RE.test(w)) continue;
    if (REDIR_WORD_RE.test(w)) {
      if (i + 1 < words.length && words[i + 1] === "/dev/null") {
        i++;
        continue;
      }
      return true;
    }
    if (w.includes(">")) return true;
  }
  return false;
}

function isBenignScriptMentionSegment(seg, shellWords) {
  if (hasNonNullFileRedirect(seg, shellWords)) return false;
  let words = shellWords(seg);
  while (words.length > 0 && SHELL_KW.has(words[0])) words = words.slice(1);
  while (words.length > 0 && ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
  if (words.length === 0) return true;
  const unwrapped = unwrapCommandPrefixes(words);
  if (unwrapped && !unwrapped.lookupOnly && unwrapped.words.length > 0) words = unwrapped.words;
  const base = baseName(words[0]);
  if (base === "printf") return !words.slice(1).includes("-v");
  if (BENIGN_SCRIPT_MENTION_TOOLS.has(base)) return true;
  if (NESTED_SHELL_TOOLS.has(base)) {
    for (const a of words.slice(1)) {
      if (a === "--") return true;
      if (a === "-o" || a === "+o") continue;
      if (a.startsWith("-") && !a.startsWith("--")) {
        if (/[cs]/.test(a.slice(1))) return false;
        continue;
      }
      if (!a.startsWith("-") && !a.startsWith("+")) return true;
    }
  }
  return false;
}

export function runsScriptNamedElsewhere(command, shellWords) {
  const text = String(command || "");
  const matches = [...text.matchAll(SHELL_SCRIPT_RUN_RE)];
  if (matches.length === 0) return false;
  const segs = splitScanSegments(text);
  for (const m of matches) {
    const slash = m[1].replaceAll("\\", "/");
    const base = slash.slice(slash.lastIndexOf("/") + 1);
    if (!base || text.split(base).length - 1 <= 1) continue;
    for (const seg of segs) {
      if (seg.includes(base) && !isBenignScriptMentionSegment(seg, shellWords)) return true;
    }
  }
  return false;
}
