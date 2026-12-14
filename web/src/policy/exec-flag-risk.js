// Execution-hijacking environment variables and tool flags (tar, rsync, git,
// env/export) that run arbitrary commands or delete source files.
// Mirrors internal/runner/shellpolicy/exec_flag_risk.go.
import { timeoutPrefixLength } from "./command-wrappers.js";

const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*\+?=/;
const SHELL_KEYWORDS = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);

const EXEC_HIJACK_ENV_NAMES = new Set([
  "LD_PRELOAD",
  "LD_AUDIT",
  "DYLD_INSERT_LIBRARIES",
  "DYLD_FORCE_FLAT_NAMESPACE",
  "BASH_ENV",
  "ENV",
  "ZDOTDIR",
  "FPATH",
  "PYTHONSTARTUP",
  "GIT_SSH_COMMAND",
  "GIT_EXEC_PATH",
  "GIT_EXTERNAL_DIFF",
  "GIT_ASKPASS",
  "SSH_ASKPASS",
  "GIT_EDITOR",
  "GIT_SEQUENCE_EDITOR",
]);

const NODE_OPTIONS_EXEC_RE = /(?:^|\s)(?:-r|--require|--import|--loader|--experimental-loader|-e|--eval|-p|--print|--inspect(?:-brk|-wait)?)(?:=|\s|$)/i;

const TAR_DANGER_LONG_PREFIXES = [
  "--to-command",
  "--use-compress-program",
  "--checkpoint-action",
  "--rsh-command",
  "--rmt-command",
  "--info-script",
  "--new-volume-script",
  "--remove-files",
];

const TAR_OLD_CLUSTER_RE = /^[A-Za-z]+$/;

const RSYNC_DANGER_LONG_PREFIXES = [
  "--delete",
  "--del",
  "--remove-source-files",
  "--remove-sent-files",
  "--rsh",
  "--rsync-path",
];

const GIT_UPLOAD_PACK_SUBS = new Set(["fetch", "ls-remote", "clone", "pull"]);
const GIT_EXEC_CONFIG_KEYS = new Set([
  "core.fsmonitor",
  "core.sshcommand",
  "core.pager",
  "core.editor",
  "core.hookspath",
  "core.askpass",
  "diff.external",
  "credential.helper",
  "sequence.editor",
  "uploadpack.packobjectshook",
  "gpg.program",
  "gpg.ssh.program",
]);

function normalizedExecBase(word) {
  const slash = String(word || "").replaceAll("\\", "/");
  const base = slash.slice(slash.lastIndexOf("/") + 1).toLowerCase();
  return base.replace(/\.(?:exe|cmd|bat)$/, "");
}

function isExecHijackAssignment(word) {
  const eq = word.indexOf("=");
  if (eq <= 0) return false;
  const name = word.slice(0, eq).replace(/\+$/, "");
  if (!/^[A-Za-z_][A-Za-z0-9_]*$/.test(name)) return false;
  const upper = name.toUpperCase();
  if (EXEC_HIJACK_ENV_NAMES.has(upper)) return true;
  if (upper === "NODE_OPTIONS") return NODE_OPTIONS_EXEC_RE.test(word.slice(eq + 1));
  return false;
}

function matchLongFlagPrefix(arg, prefixes) {
  const lower = arg.toLowerCase();
  return prefixes.some((p) => lower === p || lower.startsWith(p + "="));
}

function hasUnsafeTarArgs(args) {
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (arg === "--") break;
    if (matchLongFlagPrefix(arg, TAR_DANGER_LONG_PREFIXES)) return true;
    if (arg.startsWith("-") && !arg.startsWith("--")) {
      if (/[IF]/.test(arg.slice(1))) return true;
    } else if (i === 0 && TAR_OLD_CLUSTER_RE.test(arg) && /[IF]/.test(arg)) {
      return true;
    }
  }
  return false;
}

function hasUnsafeRsyncArgs(args) {
  for (const arg of args) {
    if (arg === "--") break;
    const lower = arg.toLowerCase();
    if (matchLongFlagPrefix(lower, RSYNC_DANGER_LONG_PREFIXES) || lower.startsWith("--delete-")) return true;
    if (arg.startsWith("-") && !arg.startsWith("--") && arg.slice(1).includes("e")) return true;
  }
  return false;
}

function isRiskyGitConfigEntry(entry) {
  const trimmed = String(entry || "").trim();
  const eq = trimmed.indexOf("=");
  const lower = (eq >= 0 ? trimmed.slice(0, eq) : trimmed).trim().toLowerCase();
  if (!lower) return false;
  if (GIT_EXEC_CONFIG_KEYS.has(lower)) return true;
  if (lower.startsWith("alias.")) return true;
  if (lower.startsWith("filter.") && (lower.endsWith(".clean") || lower.endsWith(".smudge") || lower.endsWith(".process"))) return true;
  if (lower.startsWith("difftool.") && lower.endsWith(".cmd")) return true;
  if (lower.startsWith("mergetool.") && lower.endsWith(".cmd")) return true;
  return false;
}

function hasUnsafeGitExecArgs(args) {
  let i = 0;
  while (i < args.length && args[i].startsWith("-")) {
    const flag = args[i];
    if (flag === "--") return false;
    if (flag === "--exec-path" && i + 1 < args.length) return true;
    if (flag.startsWith("--exec-path=")) return true;
    if (flag === "-C" || flag === "--git-dir" || flag === "--work-tree" || flag === "--namespace") {
      i += 2;
      continue;
    }
    if (flag === "-c" || flag === "--config-env") {
      if (i + 1 < args.length && isRiskyGitConfigEntry(args[i + 1])) return true;
      i += 2;
      continue;
    }
    if (flag.startsWith("-c") && flag.length > 2) {
      if (isRiskyGitConfigEntry(flag.slice(2))) return true;
    }
    if (flag.startsWith("--config-env=")) {
      if (isRiskyGitConfigEntry(flag.slice("--config-env=".length))) return true;
    }
    i++;
  }
  if (i >= args.length) return false;
  const sub = args[i].toLowerCase();
  const rest = args.slice(i + 1);
  for (const arg of rest) {
    if (arg === "--") break;
    const lower = arg.toLowerCase();
    if (GIT_UPLOAD_PACK_SUBS.has(sub)) {
      if (lower === "--upload-pack" || lower.startsWith("--upload-pack=")) return true;
      if (sub === "ls-remote" && (arg === "-u" || (arg.startsWith("-u") && arg.length > 2))) return true;
    } else if (sub === "push") {
      if (lower === "--receive-pack" || lower.startsWith("--receive-pack=") ||
        lower === "--exec" || lower.startsWith("--exec=")) return true;
    } else if (sub === "grep") {
      if (lower === "--open-files-in-pager" || lower.startsWith("--open-files-in-pager=")) return true;
      if (arg.startsWith("-") && !arg.startsWith("--") && arg.slice(1).includes("O")) return true;
    }
  }
  return false;
}

function segmentHasExecFlagOrEnvRisk(words) {
  let i = 0;
  while (i < words.length && ENV_ASSIGN_RE.test(words[i])) {
    if (isExecHijackAssignment(words[i])) return true;
    i++;
  }
  if (i >= words.length) return false;
  let cur = words.slice(i);

  while (cur.length > 0) {
    const base = normalizedExecBase(cur[0]);
    if (base === "export" || base === "declare" || base === "typeset") {
      return cur.slice(1).some(isExecHijackAssignment);
    }
    if (base === "env") {
      let k = 1;
      while (k < cur.length) {
        const w = cur[k];
        if (ENV_ASSIGN_RE.test(w)) {
          if (isExecHijackAssignment(w)) return true;
          k++;
          continue;
        }
        if (w === "-i" || w === "-" || w === "--ignore-environment" || w === "-0" || w === "--null" || w.startsWith("--unset=")) {
          k++;
          continue;
        }
        if ((w === "-u" || w === "--unset") && k + 1 < cur.length) {
          k += 2;
          continue;
        }
        if (w === "--") {
          k++;
          break;
        }
        break;
      }
      cur = cur.slice(k);
      continue;
    }
    if (base === "nohup" || base === "time" || base === "exec" || base === "command") {
      if (base === "command" && cur.length >= 2 && (cur[1] === "-v" || cur[1] === "-V")) return false;
      cur = cur.slice(1);
      continue;
    }
    if (base === "timeout" || base === "gtimeout") {
      const end = timeoutPrefixLength(cur);
      if (end === null) return false;
      cur = cur.slice(end);
      continue;
    }
    break;
  }
  if (cur.length === 0) return false;
  const base = normalizedExecBase(cur[0]);
  const args = cur.slice(1);
  if (base === "tar" || base === "gtar" || base === "bsdtar") return hasUnsafeTarArgs(args);
  if (base === "rsync") return hasUnsafeRsyncArgs(args);
  if (base === "git") return hasUnsafeGitExecArgs(args);
  return false;
}

export function hasExecFlagOrEnvRisk(command, splitCommandChain, shellWords) {
  for (const segment of splitCommandChain(command)) {
    let words = shellWords(segment);
    while (words.length > 0 && SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
    if (words.length === 0) continue;
    if (segmentHasExecFlagOrEnvRisk(words)) return true;
  }
  return false;
}
