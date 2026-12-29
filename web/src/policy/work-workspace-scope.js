// JS mirror of internal/runner/shellpolicy/work_workspace_scope.go.
// Pure lexical check aligned with Go via shared testdata fixtures; symlink
// verification and authoritative session roots are enforced in Go.
import { EDIT_PERMISSIONS, hasAmbiguousPermissionPathInput } from "./external-path-risk.js";
import { isAppOnlyWorkWorkspace, outsideWorkWorkspace } from "./hoxi-path-risk.js";

const DEOB_RE = /[\\'"[\]]/g;
const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SHELL_KEYWORDS = new Set(["if", "then", "else", "elif", "fi", "do", "done", "while", "until", "case", "esac", "!", "{", "}"]);
const COMMAND_PREFIXES = new Set(["env", "command", "nohup", "time", "exec", "builtin"]);

function unescapedShellWords(s) {
  const words = [];
  let cur = "";
  let inWord = false;
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote === "'") {
      if (c === "'") {
        if (s.startsWith("\\''", i + 1)) {
          cur += "'";
          i += 3;
          continue;
        }
        quote = "";
      } else {
        cur += c;
      }
      continue;
    }
    if (quote === '"') {
      if (c === "\\" && i + 1 < s.length) {
        const next = s[i + 1];
        if (next === '"' || next === "\\" || next === "$" || next === "`" || next === "\n") {
          if (next !== "\n") cur += next;
          i++;
          continue;
        }
      }
      if (c === '"') quote = "";
      else cur += c;
      continue;
    }
    if (c === "$" && s[i + 1] === "'") {
      quote = "'";
      inWord = true;
      i++;
      continue;
    }
    if (c === "\\" && i + 1 < s.length) {
      const next = s[i + 1];
      if (next !== "\n") {
        cur += next;
        inWord = true;
      }
      i++;
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      inWord = true;
    } else if (c === " " || c === "\t" || c === "\r" || c === "\n") {
      if (inWord) {
        words.push(cur);
        cur = "";
        inWord = false;
      }
    } else {
      cur += c;
      inWord = true;
    }
  }
  if (inWord) words.push(cur);
  return words;
}

function expandSimpleWorkBraceToken(tok) {
  if (!tok.includes("{") || tok.includes("$")) return [tok];
  const open = tok.indexOf("{");
  const close = tok.indexOf("}", open + 1);
  if (open < 0 || close < 0) return [tok];
  const inner = tok.slice(open + 1, close);
  if (inner.includes("{") || !inner.includes(",")) return [tok];
  const alts = inner.split(",");
  if (alts.length > 16) return [tok];
  const prefix = tok.slice(0, open);
  const suffix = tok.slice(close + 1);
  return [tok, ...alts.map((alt) => prefix + alt + suffix)];
}

function checkWorkWorkspaceToken(raw, outside, appOnly) {
  for (const part of String(raw || "").split(/[=;|&()<>]/)) {
    if (!part) continue;
    const deob = part.replace(DEOB_RE, "");
    const candidates = expandSimpleWorkBraceToken(part);
    if (deob !== part) candidates.push(...expandSimpleWorkBraceToken(deob));
    for (const cand of candidates) {
      if (!cand) continue;
      if (!appOnly) {
        const lower = cand.toLowerCase();
        if (!lower.includes("workspaces") && !cand.includes("..")) continue;
      } else if (cand.startsWith("-") && !cand.includes("/") && !cand.includes("\\") && !cand.includes("..")) {
        continue;
      }
      if (outside(cand)) return true;
    }
  }
  return false;
}

function extractShellCScriptArg(args) {
  for (let i = 0; i < args.length; i++) {
    const a = args[i];
    if (a === "--") break;
    if (a === "-o" || a === "+o") { i++; continue; }
    if (a === "-c" || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("c"))) {
      return args[i + 1] || "";
    }
    if (!a.startsWith("-") && !a.startsWith("+")) break;
  }
  return "";
}

function splitSimpleSegments(form) {
  const segs = [];
  let cur = "";
  let quote = "";
  for (let i = 0; i < form.length; i++) {
    const c = form[i];
    if (quote) {
      if (quote === "'" && c === "'" && form.startsWith("\\''", i + 1)) {
        cur += "'\\''";
        i += 3;
        continue;
      }
      if (quote === '"' && c === "\\" && i + 1 < form.length) {
        cur += c + form[++i];
        continue;
      }
      cur += c;
      if (c === quote) quote = "";
      continue;
    }
    if (c === "\\" && i + 1 < form.length) {
      cur += c + form[++i];
      continue;
    }
    if (c === "'" || c === '"') {
      quote = c;
      cur += c;
      continue;
    }
    if (c === ";" || c === "\n" || c === "|") {
      if (cur.trim()) segs.push(cur.trim());
      cur = "";
      if (c === "|" && form[i + 1] === "|") i++;
      continue;
    }
    if (c === "&" && form[i + 1] === "&") {
      if (cur.trim()) segs.push(cur.trim());
      cur = "";
      i++;
      continue;
    }
    cur += c;
  }
  if (cur.trim()) segs.push(cur.trim());
  return segs;
}

export function crossesWorkWorkspaceCommand(cmd, worktree, helpers, isBash = true, depth = 0) {
  if (depth > 3 || !String(cmd || "").trim()) return false;
  const outside = (target) => outsideWorkWorkspace(worktree, target);
  const appOnly = isBash && isAppOnlyWorkWorkspace(worktree);
  const forms = helpers.destructiveScanForms(cmd);
  for (const form of forms) {
    for (const words of [unescapedShellWords(form), helpers.shellWords(form)]) {
      for (const word of words) {
        if (checkWorkWorkspaceToken(word, outside, appOnly)) return true;
      }
    }
    if (!isBash) continue;
    for (const seg of splitSimpleSegments(form)) {
      let words = unescapedShellWords(seg);
      while (words.length > 0 && (SHELL_KEYWORDS.has(words[0]) || ENV_ASSIGN_RE.test(words[0]))) words = words.slice(1);
      while (words.length > 1 && COMMAND_PREFIXES.has(words[0].replace(/^.*[\\/]/, "").toLowerCase())) {
        words = words.slice(1);
        while (words.length > 0 && (words[0].startsWith("-") || ENV_ASSIGN_RE.test(words[0]))) words = words.slice(1);
      }
      if (words.length === 0) continue;
      const base = words[0].replace(/^.*[\\/]/, "").toLowerCase();
      if ((base === "cd" || base === "pushd") && appOnly) {
        for (let i = 1; i < words.length; i++) {
          const a = words[i];
          if (a === "--") {
            if (i + 1 < words.length && outside(words[i + 1].replace(/\/+$/, "") + "/")) return true;
            break;
          }
          if (a.startsWith("-")) continue;
          if (outside(a.replace(/\/+$/, "") + "/")) return true;
          break;
        }
      } else if (base === "sh" || base === "bash" || base === "zsh" || base === "dash") {
        const inner = extractShellCScriptArg(words.slice(1));
        if (inner && crossesWorkWorkspaceCommand(inner, worktree, helpers, true, depth + 1)) return true;
      } else if (base === "eval" && words.length > 1) {
        if (crossesWorkWorkspaceCommand(words.slice(1).join(" "), worktree, helpers, true, depth + 1)) return true;
      }
    }
  }
  return false;
}

export function crossesWorkWorkspace(input, worktree, helpers) {
  const outside = (target) => outsideWorkWorkspace(worktree, target);
  if (hasAmbiguousPermissionPathInput(input, outside)) return true;
  const perm = String(input?.permission || input?.type || "").toLowerCase().trim();
  const meta = input?.metadata || {};
  if (EDIT_PERMISSIONS.has(perm) || perm === "glob" || perm === "list") {
    for (const p of [...(Array.isArray(input?.patterns) ? input.patterns : []), input?.pattern]) {
      if (typeof p === "string" && outside(p)) return true;
    }
  }
  const tool = String(meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "").toLowerCase().trim();
  const isBash =
    perm === "bash" ||
    perm === "shell" ||
    perm === "run_command" ||
    tool === "bash" ||
    tool === "shell" ||
    tool === "run_command" ||
    tool === "run_shell_command" ||
    typeof meta.command === "string" ||
    typeof meta.cmd === "string" ||
    Array.isArray(meta.commands);
  for (const cmd of helpers.commandCandidates(input)) {
    if (crossesWorkWorkspaceCommand(cmd, worktree, helpers, isBash, 0)) return true;
  }
  return false;
}

export function crossesAnyWorkWorkspace(input, worktree, helpers) {
  if (crossesWorkWorkspace(input, worktree, helpers)) return true;
  const metaRoot = String(input?.metadata?.worktree || input?.metadata?.cwd || "").trim();
  if (metaRoot && metaRoot !== worktree) {
    return crossesWorkWorkspace(input, metaRoot, helpers);
  }
  return false;
}
