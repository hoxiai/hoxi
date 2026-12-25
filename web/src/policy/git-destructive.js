// Parsed git destructive command classifier. Mirrors
// internal/runner/shellpolicy/git_destructive.go so paths, branch names, and
// arguments containing words like `restore`, `checkout`, or `clean` are never
// mistaken for destructive git subcommands.

import { unwrapCommandPrefixes } from "./command-wrappers.js";

const GIT_BRANCH_DELETE_FORCE_LONG_RE = /^--(?:delete|force)(?:=|$)/;
const GIT_BRANCH_DELETE_FORCE_SHORT_RE = /^-[a-zA-Z]*[dDf][a-zA-Z]*$/;
const GIT_PUSH_FORCE_LONG_RE = /^--(?:f(?:o(?:r\S*)?)?|d(?:e(?:l\S*)?)?|mi\S*|pru\S*)(?:=|$)/;
const GIT_PUSH_FORCE_SHORT_RE = /^-[a-zA-Z]*[fd][a-zA-Z]*$/;
const GIT_RESET_HARD_RE = /^--h(?:a\S*)?(?:=|$)/;
const GIT_SHORT_FORCE_FLAG_RE = /^-[a-zA-Z]*f[a-zA-Z]*$/;
const GIT_LONG_FORCE_FLAG_RE = /^--f(?:o(?:r\S*)?)?(?:=|$)/;
const GIT_SWITCH_DISCARD_FLAG_RE = /^--di(?:s(?:c\S*)?)?(?:=|$)/;
const GIT_RESTORE_SAFE_SHORT_FLAG_RE = /^-[Sq]+$/;
const GIT_CLEAN_SAFE_SHORT_FLAG_RE = /^-[fdxXnq]+$/;

const GIT_DESTRUCTIVE_GLOBAL_VALUE_FLAGS = new Set([
  "-C", "-c", "--git-dir", "--work-tree", "--namespace",
  "--exec-path", "--config-env", "--super-prefix", "--attr-source",
]);
const GIT_NESTED_SHELL_TOOLS = new Set(["sh", "bash", "zsh", "dash", "ksh", "mksh"]);
const GIT_SHELL_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);
const GIT_ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const GIT_SUDO_VALUE_FLAGS = new Set(["-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U", "-D"]);
const GIT_REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const GIT_DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const GIT_DUP_STREAM_WORD_RE = /^\d*>&[12]$/;

function baseName(word) {
  const cleaned = String(word || "").replaceAll("\\", "");
  const slash = cleaned.lastIndexOf("/");
  return (slash === -1 ? cleaned : cleaned.slice(slash + 1)).toLowerCase();
}

function isGitBinaryWord(word) {
  const b = baseName(word);
  return b === "git" || b === "git.exe";
}

function splitGitScanSegments(s) {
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
    if (c === "'" || c === '"') {
      quote = c;
    } else if (c === ";" || c === "\n" || c === "(" || c === ")") {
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

function stripNullRedirectsLocal(words) {
  const out = [];
  for (let i = 0; i < words.length; i++) {
    const w = words[i];
    if (GIT_DEV_NULL_WORD_RE.test(w) || GIT_DUP_STREAM_WORD_RE.test(w)) continue;
    if (GIT_REDIRECT_WORD_RE.test(w) && i + 1 < words.length && words[i + 1] === "/dev/null") {
      i++;
      continue;
    }
    if (/[<>]/.test(w)) return null;
    out.push(w);
  }
  return out;
}

function unwrapPrivilegePrefixLocal(words) {
  if (words.length === 0) return words;
  const base = baseName(words[0]);
  let i = 1;
  while (i < words.length) {
    const w = words[i];
    if (w === "--") {
      i++;
      break;
    }
    if (w.startsWith("-")) {
      if ((base === "sudo" && GIT_SUDO_VALUE_FLAGS.has(w)) || (base === "doas" && (w === "-u" || w === "-C"))) {
        i += 2;
      } else {
        i++;
      }
      continue;
    }
    if (GIT_ENV_ASSIGN_RE.test(w)) {
      i++;
      continue;
    }
    break;
  }
  return words.slice(i);
}

function extractShellCArg(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") break;
    if (a === "-o" || a === "+o") {
      i++;
      continue;
    }
    if (a === "-c" || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("c"))) {
      return i + 1 < args.length ? args[i + 1] : "";
    }
    if (!a.startsWith("-") && !a.startsWith("+")) break;
  }
  return "";
}

function extractSuCArg(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if ((a === "-c" || a === "--command") && i + 1 < args.length) return args[i + 1];
    if (a.startsWith("--command=")) return a.slice("--command=".length);
  }
  return "";
}

function isSafeGitRestoreStagedInvocation(rawSeg, globals, rest) {
  if (!rawSeg || /[$`]/.test(rawSeg)) return false;
  for (let i = 0; i < globals.length; i++) {
    const g = globals[i];
    if (g === "--no-pager" || g === "--bare") continue;
    if (g === "-C") {
      if (i + 1 >= globals.length || /[<>$`]/.test(globals[i + 1])) return false;
      i++;
      continue;
    }
    if (g.startsWith("--git-dir=") || g.startsWith("--work-tree=")) {
      if (/[<>$`]/.test(g)) return false;
      continue;
    }
    return false;
  }
  const cleaned = stripNullRedirectsLocal(rest);
  if (!cleaned || cleaned.length === 0) return false;
  let hasStaged = false;
  let hasTarget = false;
  let afterDD = false;
  for (const a of cleaned) {
    if (!afterDD && a === "--") {
      afterDD = true;
      continue;
    }
    if (!afterDD && a.startsWith("-")) {
      if (hasTarget) return false;
      if (a === "--staged") {
        hasStaged = true;
        continue;
      }
      if (a === "--quiet") continue;
      if (GIT_RESTORE_SAFE_SHORT_FLAG_RE.test(a)) {
        if (a.includes("S")) hasStaged = true;
        continue;
      }
      return false;
    }
    if (/[<>$`]/.test(a)) return false;
    hasTarget = true;
  }
  return hasStaged && hasTarget;
}

function isSafeGitCleanDryRunInvocation(rawSeg, globals, rest) {
  if (!rawSeg || /[$`]/.test(rawSeg)) return false;
  for (let i = 0; i < globals.length; i++) {
    const g = globals[i];
    if (g === "--no-pager") continue;
    if (g === "-C") {
      if (i + 1 >= globals.length || /[<>$`]/.test(globals[i + 1])) return false;
      i++;
      continue;
    }
    return false;
  }
  const cleaned = stripNullRedirectsLocal(rest);
  if (!cleaned || cleaned.length === 0) return false;
  let hasDryRun = false;
  let hasTarget = false;
  let afterDD = false;
  for (const a of cleaned) {
    if (!afterDD && a === "--") {
      afterDD = true;
      continue;
    }
    if (!afterDD && a.startsWith("-")) {
      if (hasTarget) return false;
      if (a === "--dry-run") {
        hasDryRun = true;
        continue;
      }
      if (a === "--force" || a === "--quiet") continue;
      if (GIT_CLEAN_SAFE_SHORT_FLAG_RE.test(a)) {
        if (a.includes("n")) hasDryRun = true;
        continue;
      }
      return false;
    }
    if (/[<>$`]/.test(a)) return false;
    hasTarget = true;
  }
  return hasDryRun;
}

function classifyGitInvocation(rawSeg, args, depth, res, shellWords) {
  let globalEnd = 0;
  while (globalEnd < args.length) {
    const a = args[globalEnd];
    if (!a.startsWith("-")) break;
    if (a === "--") return;
    if (GIT_DESTRUCTIVE_GLOBAL_VALUE_FLAGS.has(a)) {
      globalEnd += 2;
      continue;
    }
    globalEnd++;
  }
  if (globalEnd >= args.length) return;
  const globals = args.slice(0, globalEnd);
  const sub = args[globalEnd];
  const rest = args.slice(globalEnd + 1);
  switch (sub) {
    case "branch":
      for (const a of rest) {
        if (a === "--") break;
        if (GIT_BRANCH_DELETE_FORCE_LONG_RE.test(a) || GIT_BRANCH_DELETE_FORCE_SHORT_RE.test(a)) {
          res.forcePush = true;
          return;
        }
      }
      break;
    case "worktree":
      for (const a of rest) {
        if (a.startsWith("-")) continue;
        if (a === "remove" || a === "prune") res.forcePush = true;
        return;
      }
      break;
    case "push": {
      let afterDD = false;
      for (const a of rest) {
        if (!afterDD && a === "--") {
          afterDD = true;
          continue;
        }
        if (!afterDD && (GIT_PUSH_FORCE_LONG_RE.test(a) || GIT_PUSH_FORCE_SHORT_RE.test(a))) {
          res.forcePush = true;
          return;
        }
        if (a.length > 1 && (a[0] === "+" || a[0] === ":")) {
          res.forcePush = true;
          return;
        }
      }
      break;
    }
    case "reset":
      for (const a of rest) {
        if (a === "--") break;
        if (GIT_RESET_HARD_RE.test(a)) {
          res.discard = true;
          return;
        }
      }
      break;
    case "checkout":
      for (const a of rest) {
        if (a === "--" || a === "." || a.startsWith("./")) {
          res.discard = true;
          return;
        }
        if (GIT_SHORT_FORCE_FLAG_RE.test(a) || GIT_LONG_FORCE_FLAG_RE.test(a)) {
          res.discard = true;
          return;
        }
      }
      break;
    case "stash":
      for (const a of rest) {
        if (a.startsWith("-")) continue;
        if (a === "drop" || a === "clear") res.discard = true;
        return;
      }
      break;
    case "switch":
      for (const a of rest) {
        if (a === "--") break;
        if (GIT_SHORT_FORCE_FLAG_RE.test(a) || GIT_LONG_FORCE_FLAG_RE.test(a) || GIT_SWITCH_DISCARD_FLAG_RE.test(a)) {
          res.discard = true;
          return;
        }
      }
      break;
    case "clean": {
      let hasForce = false;
      for (const a of rest) {
        if (a === "--") break;
        if (GIT_SHORT_FORCE_FLAG_RE.test(a) || GIT_LONG_FORCE_FLAG_RE.test(a)) {
          hasForce = true;
          break;
        }
      }
      if (hasForce && !isSafeGitCleanDryRunInvocation(rawSeg, globals, rest)) {
        res.discard = true;
      }
      break;
    }
    case "restore":
      if (!isSafeGitRestoreStagedInvocation(rawSeg, globals, rest)) {
        res.discard = true;
      }
      break;
    case "rebase":
      for (let j = 0; j < rest.length; j++) {
        const a = rest[j];
        if ((a === "-x" || a === "--exec") && j + 1 < rest.length) {
          classifyDestructiveGitText(rest[j + 1], depth + 1, res, shellWords);
          j++;
        } else if (a.startsWith("--exec=")) {
          classifyDestructiveGitText(a.slice("--exec=".length), depth + 1, res, shellWords);
        }
      }
      break;
    case "submodule": {
      const idx = rest.indexOf("foreach");
      if (idx >= 0 && idx + 1 < rest.length) {
        classifyDestructiveGitText(rest.slice(idx + 1).join(" "), depth + 1, res, shellWords);
      }
      break;
    }
  }
}

function classifyDestructiveGitSegment(seg, depth, res, shellWords) {
  let words = shellWords(seg);
  while (words.length > 0 && GIT_SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
  while (words.length > 0 && GIT_ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
  if (words.length === 0) return;
  const unwrapped = unwrapCommandPrefixes(words);
  if (unwrapped && !unwrapped.lookupOnly && unwrapped.words.length > 0) words = unwrapped.words;
  let base = baseName(words[0]);
  if (base === "sudo" || base === "doas") {
    words = unwrapPrivilegePrefixLocal(words);
    if (words.length === 0) return;
    const inner = unwrapCommandPrefixes(words);
    if (inner && !inner.lookupOnly && inner.words.length > 0) words = inner.words;
    base = baseName(words[0]);
  }
  if (isGitBinaryWord(words[0])) {
    classifyGitInvocation(seg, words.slice(1), depth, res, shellWords);
    return;
  }
  if (GIT_NESTED_SHELL_TOOLS.has(base)) {
    const inner = extractShellCArg(words.slice(1));
    if (inner) classifyDestructiveGitText(inner, depth + 1, res, shellWords);
  } else if (base === "su") {
    const inner = extractSuCArg(words.slice(1));
    if (inner) classifyDestructiveGitText(inner, depth + 1, res, shellWords);
  } else if (base === "eval" && words.length > 1) {
    classifyDestructiveGitText(words.slice(1).join(" "), depth + 1, res, shellWords);
  }
  for (let i = 1; i < words.length; i++) {
    const w = words[i];
    if (isGitBinaryWord(w)) {
      classifyGitInvocation("", words.slice(i + 1), depth, res, shellWords);
      return;
    }
    if (w.toLowerCase().includes("git") && /[ \t\n;&|()]/.test(w)) {
      classifyDestructiveGitText(w, depth + 1, res, shellWords);
    }
  }
}

function classifyDestructiveGitText(text, depth, res, shellWords) {
  if (depth > 4 || (res.discard && res.forcePush)) return;
  if (!String(text || "").toLowerCase().includes("git")) return;
  for (const seg of splitGitScanSegments(String(text || ""))) {
    classifyDestructiveGitSegment(seg, depth, res, shellWords);
    if (res.discard && res.forcePush) return;
  }
}

export function classifyDestructiveGitBlob(blob, shellWords) {
  const res = { discard: false, forcePush: false };
  if (!String(blob || "").toLowerCase().includes("git")) return res;
  classifyDestructiveGitText(String(blob || ""), 0, res, shellWords);
  return res;
}

export function hasDestructiveGit(blob, shellWords) {
  const res = classifyDestructiveGitBlob(blob, shellWords);
  return res.discard || res.forcePush;
}
