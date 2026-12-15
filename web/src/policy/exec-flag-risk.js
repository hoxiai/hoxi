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

const TAR_DELETE_LONG_PREFIXES = ["--remove-files"];
const TAR_EXEC_LONG_PREFIXES = [
  "--to-command",
  "--use-compress-program",
  "--checkpoint-action",
  "--rsh-command",
  "--rmt-command",
  "--info-script",
  "--new-volume-script",
];

const TAR_OLD_CLUSTER_RE = /^[A-Za-z]+$/;

const RSYNC_DELETE_LONG_PREFIXES = [
  "--delete",
  "--del",
  "--remove-source-files",
  "--remove-sent-files",
];
const RSYNC_EXEC_LONG_PREFIXES = ["--rsh", "--rsync-path"];
const RSYNC_VALUE_LONG_FLAGS = new Set([
  "--exclude", "--include", "--exclude-from", "--include-from", "--files-from",
  "--filter", "--log-file", "--password-file", "--temp-dir", "--compare-dest",
  "--copy-dest", "--link-dest", "--backup-dir", "--suffix", "--chmod", "--chown",
  "--usermap", "--groupmap", "--bwlimit", "--port", "--address", "--out-format",
]);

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
  if (upper === "ENV") {
    const val = word.slice(eq + 1).trim();
    return val.includes("/") || val.includes("\\") || val.startsWith(".") || val.startsWith("~");
  }
  return false;
}

function matchLongFlagPrefix(arg, prefixes) {
  const lower = arg.toLowerCase();
  return prefixes.some((p) => lower === p || lower.startsWith(p + "="));
}

function mergeRisk(dst, src) {
  dst.deleteFlag = dst.deleteFlag || src.deleteFlag;
  dst.dynamicExec = dst.dynamicExec || src.dynamicExec;
  dst.nonExemptable = dst.nonExemptable || src.nonExemptable;
  if (src.deleteTargets.length > 0) dst.deleteTargets.push(...src.deleteTargets);
}

function classifyTarArgs(args) {
  const out = { deleteFlag: false, dynamicExec: false, nonExemptable: false, deleteTargets: [] };
  const positional = [];
  let afterSep = false;
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (!afterSep && arg === "--") { afterSep = true; continue; }
    if (afterSep) { positional.push(arg); continue; }
    if (matchLongFlagPrefix(arg, TAR_DELETE_LONG_PREFIXES)) { out.deleteFlag = true; continue; }
    if (matchLongFlagPrefix(arg, TAR_EXEC_LONG_PREFIXES)) { out.dynamicExec = true; continue; }
    if (arg.startsWith("-") && !arg.startsWith("--")) {
      if (/[IF]/.test(arg.slice(1))) out.dynamicExec = true;
      if (arg === "-f" || arg === "-C" || arg === "-T" || arg === "-X") i++;
      continue;
    }
    if (i === 0 && TAR_OLD_CLUSTER_RE.test(arg)) {
      if (/[IF]/.test(arg)) out.dynamicExec = true;
      if (arg.includes("f")) i++;
      continue;
    }
    if (!arg.startsWith("-")) positional.push(arg);
  }
  if (out.deleteFlag) out.deleteTargets = positional;
  return out;
}

function classifyRsyncArgs(args) {
  const out = { deleteFlag: false, dynamicExec: false, nonExemptable: false, deleteTargets: [] };
  const positional = [];
  let afterSep = false;
  for (let i = 0; i < args.length; i++) {
    const arg = args[i];
    if (!afterSep && arg === "--") { afterSep = true; continue; }
    if (afterSep) { positional.push(arg); continue; }
    const lower = arg.toLowerCase();
    if (matchLongFlagPrefix(lower, RSYNC_DELETE_LONG_PREFIXES) || lower.startsWith("--delete-")) {
      out.deleteFlag = true;
      continue;
    }
    if (matchLongFlagPrefix(lower, RSYNC_EXEC_LONG_PREFIXES)) {
      out.dynamicExec = true;
      if (lower === "--rsh" || lower === "--rsync-path") i++;
      continue;
    }
    if (arg.startsWith("-") && !arg.startsWith("--")) {
      if (arg.slice(1).includes("e")) {
        out.dynamicExec = true;
        if (arg.endsWith("e")) i++;
      }
      continue;
    }
    if (arg.startsWith("-")) {
      if (RSYNC_VALUE_LONG_FLAGS.has(lower)) i++;
      continue;
    }
    positional.push(arg);
  }
  if (out.deleteFlag) out.deleteTargets = positional;
  return out;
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

function classifyGitExecArgs(args) {
  const out = { deleteFlag: false, dynamicExec: false, nonExemptable: false, deleteTargets: [] };
  let i = 0;
  while (i < args.length && args[i].startsWith("-")) {
    const flag = args[i];
    if (flag === "--") return out;
    if (flag === "--exec-path" && i + 1 < args.length) { out.nonExemptable = true; i += 2; continue; }
    if (flag.startsWith("--exec-path=")) { out.nonExemptable = true; i++; continue; }
    if (flag === "-C" || flag === "--git-dir" || flag === "--work-tree" || flag === "--namespace") {
      i += 2;
      continue;
    }
    if (flag === "-c" || flag === "--config-env") {
      if (i + 1 < args.length && isRiskyGitConfigEntry(args[i + 1])) out.nonExemptable = true;
      i += 2;
      continue;
    }
    if (flag.startsWith("-c") && flag.length > 2) {
      if (isRiskyGitConfigEntry(flag.slice(2))) out.nonExemptable = true;
    }
    if (flag.startsWith("--config-env=")) {
      if (isRiskyGitConfigEntry(flag.slice("--config-env=".length))) out.nonExemptable = true;
    }
    i++;
  }
  if (i >= args.length) return out;
  const sub = args[i].toLowerCase();
  const rest = args.slice(i + 1);
  for (let j = 0; j < rest.length; j++) {
    const arg = rest[j];
    if (arg === "--") break;
    const lower = arg.toLowerCase();
    if (GIT_UPLOAD_PACK_SUBS.has(sub)) {
      if (lower === "--upload-pack" || lower.startsWith("--upload-pack=")) out.dynamicExec = true;
      if (sub === "ls-remote" && (arg === "-u" || (arg.startsWith("-u") && arg.length > 2))) out.dynamicExec = true;
      if (sub === "clone") {
        if ((arg === "-c" || lower === "--config") && j + 1 < rest.length) {
          if (isRiskyGitConfigEntry(rest[j + 1])) out.nonExemptable = true;
          j++;
          continue;
        }
        if (arg.startsWith("-c") && arg.length > 2 && isRiskyGitConfigEntry(arg.slice(2))) out.nonExemptable = true;
        if (lower.startsWith("--config=") && isRiskyGitConfigEntry(arg.slice("--config=".length))) out.nonExemptable = true;
      }
    } else if (sub === "push") {
      if (lower === "--receive-pack" || lower.startsWith("--receive-pack=") ||
        lower === "--exec" || lower.startsWith("--exec=")) out.dynamicExec = true;
    } else if (sub === "grep") {
      if (lower === "--open-files-in-pager" || lower.startsWith("--open-files-in-pager=")) out.dynamicExec = true;
      if (arg.startsWith("-") && !arg.startsWith("--") && arg.slice(1).includes("O")) out.dynamicExec = true;
    }
  }
  return out;
}

function classifySegmentExecFlagOrEnvRisk(words, shellWords) {
  const out = { deleteFlag: false, dynamicExec: false, nonExemptable: false, deleteTargets: [] };
  let i = 0;
  while (i < words.length && ENV_ASSIGN_RE.test(words[i])) {
    if (isExecHijackAssignment(words[i])) out.nonExemptable = true;
    i++;
  }
  if (i >= words.length) return out;
  let cur = words.slice(i);

  while (cur.length > 0) {
    const base = normalizedExecBase(cur[0]);
    if (base === "export" || base === "declare" || base === "typeset") {
      if (cur.slice(1).some(isExecHijackAssignment)) out.nonExemptable = true;
      return out;
    }
    if (base === "env") {
      let k = 1;
      while (k < cur.length) {
        const w = cur[k];
        if (ENV_ASSIGN_RE.test(w)) {
          if (isExecHijackAssignment(w)) out.nonExemptable = true;
          k++;
          continue;
        }
        if (w === "-i" || w === "-" || w === "--ignore-environment" || w === "-0" || w === "--null" ||
          w.startsWith("--unset=") || w.startsWith("--chdir=")) {
          k++;
          continue;
        }
        if ((w === "-u" || w === "--unset" || w === "-C" || w === "--chdir") && k + 1 < cur.length) {
          k += 2;
          continue;
        }
        if (w === "-S" || w === "--split-string") {
          if (k + 1 < cur.length) {
            const split = shellWords(cur[k + 1]);
            cur = [...split, ...cur.slice(k + 2)];
            k = 0;
            continue;
          }
          k++;
          break;
        }
        if (w.startsWith("--split-string=")) {
          const split = shellWords(w.slice("--split-string=".length));
          cur = [...split, ...cur.slice(k + 1)];
          k = 0;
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
    if (base === "command") {
      let k = 1;
      while (k < cur.length) {
        const w = cur[k];
        if (w === "-v" || w === "-V") return out;
        if (w === "-p") { k++; continue; }
        if (w === "--") { k++; break; }
        break;
      }
      cur = cur.slice(k);
      continue;
    }
    if (base === "exec") {
      let k = 1;
      while (k < cur.length) {
        const w = cur[k];
        if (w === "-c" || w === "-l") { k++; continue; }
        if (w === "-a" && k + 1 < cur.length) { k += 2; continue; }
        if (w === "--") { k++; break; }
        break;
      }
      cur = cur.slice(k);
      continue;
    }
    if (base === "time") {
      let k = 1;
      while (k < cur.length) {
        const w = cur[k];
        if (w === "-p" || w === "-l" || w === "-v" || w === "-h" || w === "--portability" || w === "--verbose") { k++; continue; }
        if ((w === "-f" || w === "-o" || w === "--format" || w === "--output") && k + 1 < cur.length) { k += 2; continue; }
        if (w.startsWith("--format=") || w.startsWith("--output=")) { k++; continue; }
        if (w === "--") { k++; break; }
        break;
      }
      cur = cur.slice(k);
      continue;
    }
    if (base === "nohup") {
      let k = 1;
      if (k < cur.length && cur[k] === "--") k++;
      cur = cur.slice(k);
      continue;
    }
    if (base === "timeout" || base === "gtimeout") {
      const end = timeoutPrefixLength(cur);
      if (end === null) return out;
      cur = cur.slice(end);
      continue;
    }
    break;
  }
  if (cur.length === 0) return out;
  const base = normalizedExecBase(cur[0]);
  const args = cur.slice(1);
  if (base === "tar" || base === "gtar" || base === "bsdtar") mergeRisk(out, classifyTarArgs(args));
  else if (base === "rsync") mergeRisk(out, classifyRsyncArgs(args));
  else if (base === "git") mergeRisk(out, classifyGitExecArgs(args));
  return out;
}

export function classifyExecFlagOrEnvRisk(command, splitCommandChain, shellWords) {
  const out = { deleteFlag: false, dynamicExec: false, nonExemptable: false, deleteTargets: [] };
  for (const segment of splitCommandChain(command)) {
    let words = shellWords(segment);
    while (words.length > 0 && SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
    if (words.length === 0) continue;
    mergeRisk(out, classifySegmentExecFlagOrEnvRisk(words, shellWords));
  }
  return out;
}

export function hasExecFlagOrEnvRisk(command, splitCommandChain, shellWords) {
  const c = classifyExecFlagOrEnvRisk(command, splitCommandChain, shellWords);
  return c.deleteFlag || c.dynamicExec || c.nonExemptable;
}
