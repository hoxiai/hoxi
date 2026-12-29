// The approval decision itself lives in Go (internal/runner/approval_decision.go):
// it answers every runtime's requests, with or without a window open. The
// desktop uses this port only to explain a docked request (e.g. the
// destructive warning on the approval card). Keep it identical to the Go
// port: internal/runner/shellpolicy/testdata/permission-policy.cases.json covers commands and
// internal/runner/shellpolicy/testdata/permission-request.cases.json covers whole requests.
import { isSafeKillProbeArgs } from "./script-interpreter.js";
import { splitShellCommandWithPipes } from "./trusted-case-split.js";
import { setLiteralJudge } from "./shell-constants.js";
import { destructiveScanForms } from "./shell-substitution.js";
import { hasDestructiveGit } from "./git-destructive.js";
import { hasProtectedGitOutput } from "./git-output.js";
import { copyWriteTargets, hasProtectedControlShellWrite } from "./protected-shell-write.js";
import { hasExecFlagOrEnvRisk } from "./exec-flag-risk.js";
import { cleanPolicyPath, isAbsPolicyPath, isWindowsDriveRoot, joinPolicyPath, normalizeWindowsDrivePaths, policyPathWithin } from "./policy-paths.js";
import { literalCDTarget } from "./shell-paths.js";
import {
  EDIT_PERMISSIONS,
  OWN_SESSION_EDIT_TOOLS,
  OWN_SESSION_READ_TOOLS,
  READ_PERMISSIONS,
  externalDirectoryTargets,
  extractToolArgPaths,
  hasAmbiguousPermissionPathInput,
  hasRiskySearchSelector,
  hasProtectedHoxiShellWrite,
  isOwnSessionRecordRead,
  isClaudeSkillReadRequest,
  hasUnsafeClaudeSkillShellAccess,
  hasNonCanonicalClaudeSkillPath,
  isAttributionPreferenceReadRequest,
  isProjectHoxiScratchConstPath,
  isProtectedPath,
  isProtectedShellReadPath,
  isReadOnlyTaskStatusRequest,
  isSecretPath,
  isSensitiveExternalPath,
  isSensitiveExternalReadPath,
  permissionToolNameForArgs,
  sensitiveOutsideOwnSession,
} from "./external-path-risk.js";
import { outsideWorkWorkspace, BACKGROUND_CONTROL_PATTERN, ENVRC_FILE_PATTERN, ENV_FILE_PATTERN, KEY_FILE_PATTERN } from "./hoxi-path-risk.js";
import { isRiskyHoxiWorkflowRequest } from "./workflow-tool.js";
import { isHoxiComputerRequest } from "./computer-tool.js";

export {
  ENVRC_FILE_PATTERN,
  ENV_FILE_PATTERN,
  KEY_FILE_PATTERN,
  READ_PERMISSIONS,
  externalDirectoryTargets,
  isOwnSessionRecordRead,
  isProjectHoxiScratchConstPath,
  isProtectedPath,
  isProtectedShellReadPath,
  isSecretPath,
  isSensitiveExternalPath,
};

const DESTRUCTIVE_RE = new RegExp(
  [
    // Core destructive / privilege / disk / power commands (anchored to command/word boundaries, not mid-path dirs, hyphens, or source extensions)
    String.raw`(?:^|[\s;&|()<>\x60'"=:\/{},$])(?:mkfs(?:\.[a-z0-9]+)?|(?:rm|rmdir|unlink|shred|truncate|srm|sudo|chmod|chown|dd|diskutil|killall|reboot|shutdown)(?:\.(?:exe|cmd|bat))?)(?:$|[\s;&|()<>\x60'"\\{},$])`,
    // kill (excluding pure `kill -0 <pid>` liveness probes) and pkill
    String.raw`\bkill\s+(?:(?:(?:-0\s+)*(?:-(?:[1-9a-mo-rt-z][a-z0-9]*|[sn][a-z0-9]+|0[a-z0-9]+|-)\s+|-[sn]\s+(?:[1-9a-z][a-z0-9]*|0[a-z0-9]+)\s+))+[-?\d%]|(?:-[1-9]\d*|[1-9?%]|0(?:\s|$)))`,
    String.raw`\bpkill\b`,
    // Redirections or pipes into /etc/ or user shell/credential dotfiles
    String.raw`[>|]\s*(?:\/etc\/|(?:\~|\$HOME|\$\{HOME\})\/\.(?:zshrc|zshenv|zprofile|bashrc|bash_profile|profile|ssh\b|gnupg\b|netrc\b|npmrc\b))`,
    // Redirects targeting execution-controlling repo directories (`cp`/`mv`/`install`/`ln`/`rsync`/`tee`/`sed -i` are parsed by hasProtectedControlShellWrite)
    String.raw`>>?[ \t]*(?:[^\s;&|]*\/)?\.(?:git\/(?:hooks\/|config\b)|opencode\/|claude\/|agents\/|hoxi\/(?:skills|commands|agents|hooks|memory)\/|vscode\/settings\.json\b|gemini\/(?:settings|config\/hooks)\.json\b)`,
    String.raw`>>?[ \t]*(?:[^\s;&|]*\/)?hoxi\.json(?:$|[\s;&|)'"*?])`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.(?:ssh|aws|gnupg|kube|azure|codex)\/`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?(?:\.config\/(?:gh|gcloud|opencode)|\.local\/share\/opencode)\/`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?library\/keychains\/`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.(?:netrc|npmrc|pypirc|git-credentials|credentials\.json|claude\.json)(?:$|[\s;&|)'"*?])`,
    String.raw`\.claude\/\.credentials\.json`,
    BACKGROUND_CONTROL_PATTERN,
    String.raw`\.hoxi\/(?:models|media-roles|intake|collab(?:-(?:joined|ops))?|schedules|auth|tunnel(?:-dev)?|node-relay(?:-dev)?|cloudflared|pairing|relay-keys|work-apps|dataprofiles|approval-policy|mcp-tool-baselines|overlay-state|hoxi)\.(?:json|db)`,
    String.raw`\.docker\/config\.json`,
    // .env / .env.* / .envrc and private key files
    ENV_FILE_PATTERN,
    ENVRC_FILE_PATTERN,
    KEY_FILE_PATTERN,
    // Destructive find flags, curl/wget pipe-to-shell, publish, cloud/container teardown, and local Hoxi control APIs
    String.raw`\bfind\b[^\n;&|]*\s-(delete|exec\w*|ok\w*|fprint\w*|fls)\b`,
    String.raw`\b(curl|wget)\b[^\n|]*\|\s*(sh|bash|zsh)\b`,
    String.raw`\b(?:npm|pnpm|yarn|cargo)\s+publish\b`,
    String.raw`\bterraform\s+(?:destroy|apply)\b`,
    String.raw`\bkubectl\s+delete\b`,
    String.raw`\bdocker\s+(?:system\s+prune|rm|rmi)\b`,
    String.raw`\/api\/hoxi\/(?:tools\/run|dataprofiles\b|mcp\/guard\b|mcp-auth\b|intake\b|collab\b|ops\b|work\/joined-collabs\b|schedules\b|computer\/(?:action|grant|pause|stop|mcp))\b`,
  ].join("|"),
  "i",
);

const TRAILING_PAREN_RE = /\)\s*$/;
export const DOLLAR_EXPAND_RE = /[A-Za-z0-9_{('"@*#?!$-]/;
const REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const DEV_NULL_WORD_RE = /^(?:\d*|&)>>?\/dev\/null$/;
const DUP_STREAM_WORD_RE = /^\d*>&[12]$/;
export const CD_SEGMENT_RE = /^cd[ \t]+([A-Za-z0-9_./@%+,:][A-Za-z0-9_./@%+,:~-]*)$/;
const CD_NULL_REDIRECT_SUFFIX_RE = /(?:[ \t]+(?:(?:\d*|&)>>?[ \t]*\/dev\/null|\d*>&[12]))+$/;
export const stripCDNullRedirects = (s) => (s.startsWith("cd ") || s.startsWith("cd\t") ? s.replace(CD_NULL_REDIRECT_SUFFIX_RE, "") : s);
const FIND_ACTION_RE = /^-(exec\w*|ok\w*|delete|fprint\w*|fls)$/;
const FD_EXEC_RE = /^(-[^-]*[xX]|--exec)/;
const RG_EXEC_RE = /^--(pre|hostname-bin)/;
const PYTEST_WRITE_RE = /^--(ba|ju|result-?log|pas|deb)/;
const TSC_WRITE_RE = /^(-b$|--(out|declarationdir|tsbuildinfofile|generatetrace|generatecpuprofile|build))/i;
const GIT_OUTPUT_RE = /^--(o(u[^=]*)?|ex(t[^=]*)?)(=|$)/;
const NPM_SCRIPT_RE = /^(test|build|lint|check|typecheck)(:[\w.:-]+)?$/;
const PNPM_SCRIPT_RE = /^(test|build|lint|check|typecheck)(:[\w.:-]+)?$/;
const CARGO_UNSAFE_RE = /^(--config|-Z|--target-dir|--manifest-path)/;
const SORT_WRITE_RE = /^-(?:[a-zA-Z]*o|-output(?:=|$))/;
const GIT_BRANCH_SHORT_RE = /^-(?:[arv]+)$/;
const GIT_BRANCH_LONG_RE = /^(?:--all|--remotes|--verbose|--show-current|--no-color)$/;
const GIT_TAG_LIST_FLAG_RE = /^(?:-l|--list|-i|--ignore-case|-n\d*|--(?:no-)?(?:contains|merged|color|column)|--(?:sort|points-at|format|contains|no-contains|merged|no-merged|color|column)(?:=.*)?)$/;

const SIMPLE_SAFE_TOOLS = new Set([
  "ls", "pwd", "cat", "head", "tail", "wc", "find", "grep", "rg", "fd",
  "lsof", "ps", "which", "whereis", "uname", "stat", "file", "du", "df", "pytest", "tsc",
  "sort", "uniq", "cut", "tr", "diff", "cmp", "basename", "dirname", "realpath", "readlink",
  "date", "shasum", "sha256sum", "md5", "md5sum", "nl",
]);
const GIT_READ_SUBCOMMANDS = new Set([
  "status", "diff", "log", "show", "rev-parse", "ls-files",
  "check-ignore", "blame", "describe", "merge-base", "symbolic-ref",
  "show-ref", "ls-tree", "rev-list", "shortlog", "for-each-ref", "name-rev",
  "diff-tree", "diff-files", "diff-index",
]);
const GO_READ_SUBCOMMANDS = new Set(["test", "vet", "build", "list", "version", "env"]);
const GO_UNSAFE_FLAGS = new Set([
  "exec", "toolexec", "vettool", "o", "ldflags", "gccgoflags",
  "coverprofile", "cpuprofile", "memprofile", "blockprofile", "mutexprofile", "trace", "outputdir",
]);
const GO_ENV_WRITE_FLAGS = new Set(["w", "u"]);
const HOXI_CODE_INDEX_SUBCOMMANDS = new Set(["map", "search", "inspect", "callers", "callees", "impact", "context", "explore", "refresh", "status"]);
const HOXI_DOC_READ_SUBCOMMANDS = new Set(["inspect", "read"]);
const TOOLCHAIN_BASES = new Set(["go", "npm", "pnpm", "yarn", "cargo", "pytest", "tsc", "npx", "node", "git", "hoxi"]);
const SYSTEM_TOOL_DIRS = new Set([
  "/usr/local/go/bin", "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin",
]);

function pushText(out, value) {
  if (typeof value === "string") {
    const text = value.trim();
    if (text) out.push(text);
  } else if (Array.isArray(value)) {
    for (const item of value) pushText(out, item);
  }
}

// The Hoxi sandbox plugin rewrites bash commands into
// `'/usr/bin/sandbox-exec' -f '<profile>' -- /bin/sh -c '<command>'`; judge the
// wrapped command, not the wrapper.
const SANDBOX_WRAP_RE = /^(?:'[^']*\/sandbox-exec'|\/usr\/bin\/sandbox-exec|sandbox-exec)\s+-f\s+(?:'[^']*'|\S+)\s+--\s+(?:\/bin\/sh|sh)\s+-c\s+'((?:[^']|'\\'')*)'$/;
const SANDBOX_WRAP_PREFIX_RE = /^(?:'[^']*\/sandbox-exec'|\/usr\/bin\/sandbox-exec|sandbox-exec)\s+-f\s+(?:'[^']*'|\S+)\s+--\s+(?:\/bin\/sh|sh)\s+-c\s+'/;
const OPEN_CODE_STOP_TRAP_USR1_TEXT = `trap 'printf "\\n[Command stopped by user]\\n"; exit 130' USR1`;
const OPEN_CODE_STOP_TRAP_TEXT = `${OPEN_CODE_STOP_TRAP_USR1_TEXT}; trap : EXIT`;
const OPEN_CODE_STOP_TRAP_USR1_RE = String.raw`trap 'printf "\\n\[Command stopped by user\]\\n"; exit 130' USR1`;
const OPEN_CODE_STOP_TRAP_RE = `${OPEN_CODE_STOP_TRAP_USR1_RE}; trap : EXIT`;
const OPEN_CODE_STOP_MARKER_RE = new RegExp(
  String.raw`^(?:[ \t]*(?:# hoxi-stop:[^\r\n]*(?:\r?\n(?:[ \t]*(?:` +
    OPEN_CODE_STOP_TRAP_RE +
    String.raw`|` +
    OPEN_CODE_STOP_TRAP_USR1_RE +
    String.raw`|trap : (?:EXIT|\S+))(?:[ \t]*\r?\n|$))?|$)|(?:` +
    OPEN_CODE_STOP_TRAP_RE +
    String.raw`|` +
    OPEN_CODE_STOP_TRAP_USR1_RE +
    String.raw`|trap : EXIT)(?:[ \t]*\r?\n|[ \t]+|$)))+`,
);

export function stripOpenCodeStopMarkerText(raw) {
  const s = String(raw ?? "");
  if (!s.includes("# hoxi-stop:") && !s.includes("trap : EXIT") && !s.includes(OPEN_CODE_STOP_TRAP_USR1_TEXT)) return s;
  return s.replace(OPEN_CODE_STOP_MARKER_RE, "");
}

export function unwrapSandboxCommand(command) {
  let cur = String(command ?? "");
  for (let i = 0; i < 16; i++) {
    let next = stripOpenCodeStopMarkerText(cur);
    const trimmed = next.trim();
    const match = SANDBOX_WRAP_RE.exec(trimmed);
    if (match) {
      next = stripOpenCodeStopMarkerText(match[1].replaceAll("'\\''", "'"));
    } else if (trimmed.endsWith("…")) {
      const prefix = SANDBOX_WRAP_PREFIX_RE.exec(trimmed);
      if (prefix) {
        next = stripOpenCodeStopMarkerText(trimmed.slice(prefix[0].length).replaceAll("'\\''", "'"));
      }
    }
    if (next === cur) break;
    cur = next;
  }
  return normalizeWindowsDrivePaths(cur);
}

export function commandCandidates(input) {
  const out = [];
  pushText(out, input?.patterns);
  pushText(out, input?.pattern);
  const meta = input?.metadata || {};
  pushText(out, meta.command);
  pushText(out, meta.cmd);
  pushText(out, meta.commands);
  if (out.length === 0) pushText(out, input?.title);
  return out.map((cmd) => unwrapSandboxCommand(cmd).trim()).filter(Boolean);
}

export function isWordBoundary(c) {
  return " \t\r\n;&|()<>".includes(c);
}

export function hasUnsafeShellSyntax(command) {
  const s = String(command || "");
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    const prev = i > 0 ? s[i - 1] : "";
    const next = i + 1 < s.length ? s[i + 1] : "";
    if (quote === "'") {
      if (c === "'") {
        if (s.startsWith("\\''", i + 1)) {
          i += 3;
          continue;
        }
        quote = "";
        if (next && !isWordBoundary(next)) return true;
      }
      continue;
    }
    if (c === "\\" || c === "`") return true;
    if (c === "$" && next && !(quote === '"' && next === '"') && DOLLAR_EXPAND_RE.test(next)) {
      return true;
    }
    if (quote === '"') {
      if (c === '"') {
        quote = "";
        if (next && !isWordBoundary(next)) return true;
      }
      continue;
    }
    if (c === "*" || c === "?" || c === "[") return true;
    if (c === "'" || c === '"') {
      if (prev && !isWordBoundary(prev) && prev !== "=") return true;
      quote = c;
    }
  }
  return quote !== "";
}

export function shellWords(s) {
  const words = [];
  let cur = "";
  let inWord = false;
  let quote = "";
  for (let i = 0; i < s.length; i++) {
    const c = s[i];
    if (quote) {
      if (quote === "'" && c === "'" && s.startsWith("\\''", i + 1)) {
        cur += "'";
        i += 3;
        continue;
      }
      if (c === quote) {
        quote = "";
      } else {
        cur += c;
      }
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

export function isWorktreeCD(segment, worktree) {
  const wt = String(worktree || "").trim();
  if (!isAbsPolicyPath(wt) || isWindowsDriveRoot(wt)) return false;
  const raw = literalCDTarget(stripCDNullRedirects(String(segment || "").trim()));
  if (raw === null) return false;
  const base = cleanPolicyPath(wt);
  const target = cleanPolicyPath(joinPolicyPath(base, raw));
  return !isWindowsDriveRoot(target) && target !== "/" && !isSensitiveExternalPath(target) && !isSecretPath(target) && !isProtectedShellReadPath(target) &&
    policyPathWithin(base, target);
}

export function normalizeAbsoluteTool(word) {
  if (!word.startsWith("/")) return word;
  const slash = word.lastIndexOf("/");
  const dir = cleanPolicyPath(word.slice(0, slash) || "/");
  const base = word.slice(slash + 1);
  if (!TOOLCHAIN_BASES.has(base) || !SYSTEM_TOOL_DIRS.has(dir)) return word;
  return base;
}

export function splitCommandChain(command) {
  return splitCommandChainWithPipes(command).segments;
}

export function splitCommandChainWithPipes(command) {
  return splitShellCommandWithPipes(stripOpenCodeStopMarkerText(command));
}

export function stripNullRedirects(words) {
  const out = [];
  for (let i = 0; i < words.length; i++) {
    const w = words[i];
    if (DEV_NULL_WORD_RE.test(w) || DUP_STREAM_WORD_RE.test(w)) continue;
    if (REDIRECT_WORD_RE.test(w) && i + 1 < words.length && words[i + 1] === "/dev/null") {
      i++;
      continue;
    }
    if (/[<>]/.test(w)) return null;
    out.push(w);
  }
  return out;
}

function isReadOnlyGitBranch(args) {
  if (args.length === 0 || args[0] !== "branch") return false;
  let listing = false;
  for (const arg of args.slice(1)) {
    if (arg === "--list") {
      listing = true;
    } else if (GIT_BRANCH_SHORT_RE.test(arg) || GIT_BRANCH_LONG_RE.test(arg)) {
      continue;
    } else if (!listing || arg.startsWith("-")) {
      return false;
    }
  }
  return true;
}

function isReadOnlyGitInspectSubcommand(args) {
  if (args.length === 0) return false;
  if (args[0] === "remote") {
    if (args.length === 1) return true;
    if (args.length === 2 && (args[1] === "-v" || args[1] === "--verbose")) return true;
    if (args.length === 3 && args[1] === "get-url" && !args[2].startsWith("-")) return true;
    return args.length === 4 && args[1] === "show" && args[2] === "-n" && !args[3].startsWith("-");
  }
  if (args[0] === "tag") {
    if (args.length === 1) return true;
    if (args[1] !== "-l" && args[1] !== "--list") return false;
    return !args.slice(2).some((a) => a.startsWith("-") && !GIT_TAG_LIST_FLAG_RE.test(a));
  }
  if (args[0] === "stash") {
    return args.length >= 2 && (args[1] === "list" || args[1] === "show") && noneMatch(args.slice(2), GIT_OUTPUT_RE);
  }
  return false;
}

function noneMatch(args, re) {
  return !args.some((a) => re.test(a));
}

function toolArgsSafe(cmd, args) {
  if (cmd === "fd") return noneMatch(args, FD_EXEC_RE);
  if (cmd === "rg") return noneMatch(args, RG_EXEC_RE);
  if (cmd === "pytest") return noneMatch(args, PYTEST_WRITE_RE);
  if (cmd === "tsc") return noneMatch(args, TSC_WRITE_RE);
  if (cmd === "sort") return noneMatch(args, SORT_WRITE_RE);
  return true;
}

function goArgsSafe(sub, args) {
  const blocked = sub === "env" ? GO_ENV_WRITE_FLAGS : GO_UNSAFE_FLAGS;
  for (const a of args) {
    if (!a.startsWith("-")) continue;
    const name = a.replace(/^--?/, "").split("=", 1)[0];
    if (blocked.has(name)) return false;
  }
  return true;
}

function npmArgsSafe(args) {
  for (const a of args) {
    if (a === "--") return true;
    if (a.startsWith("-")) return false;
  }
  return true;
}

function isSafeRelSubdirArg(raw) {
  const p = String(raw || "").trim();
  if (!p || p === "." || p.startsWith("-") || p.startsWith("~") || p.startsWith("/") || p.startsWith("\\") || /^[A-Za-z]:/.test(p)) {
    return false;
  }
  const parts = p.split(/[\\/]+/).filter(Boolean);
  if (parts.includes("..")) return false;
  return !isProtectedPath(p) && !isSecretPath(p) && !isSensitiveExternalPath(p);
}

function stripSafeGitGlobalArgs(args) {
  let i = 0;
  while (i < args.length) {
    const a = args[i];
    if (a === "--no-pager") {
      i++;
    } else if (a === "-C") {
      if (i + 1 >= args.length || !isSafeRelSubdirArg(args[i + 1])) return null;
      i += 2;
    } else if (a.startsWith("-C") && a.length > 2) {
      if (!isSafeRelSubdirArg(a.slice(2))) return null;
      i++;
    } else {
      return args.slice(i);
    }
  }
  return null;
}

function stripSafePackageDirFlags(args, longFlag, shortFlag) {
  let i = 0;
  while (i < args.length) {
    const a = args[i];
    if (longFlag && a === longFlag) {
      if (i + 1 >= args.length || !isSafeRelSubdirArg(args[i + 1])) return null;
      i += 2;
    } else if (longFlag && a.startsWith(longFlag + "=")) {
      if (!isSafeRelSubdirArg(a.slice(longFlag.length + 1))) return null;
      i++;
    } else if (shortFlag && a === shortFlag) {
      if (i + 1 >= args.length || !isSafeRelSubdirArg(args[i + 1])) return null;
      i += 2;
    } else {
      return args.slice(i);
    }
  }
  return null;
}

function isSafeWords(words) {
  const [cmd, ...args] = words;
  const arg = (i) => (i < args.length ? args[i] : "");
  if (SIMPLE_SAFE_TOOLS.has(cmd)) return toolArgsSafe(cmd, args);
  if (cmd === "git") {
    const gitArgs = stripSafeGitGlobalArgs(args);
    if (!gitArgs || gitArgs.length === 0) return false;
    if (isReadOnlyGitBranch(gitArgs) || isReadOnlyGitInspectSubcommand(gitArgs) || (gitArgs[0] === "worktree" && gitArgs[1] === "list")) return true;
    return GIT_READ_SUBCOMMANDS.has(gitArgs[0]) && noneMatch(gitArgs.slice(1), GIT_OUTPUT_RE);
  }
  if (cmd === "go") {
    return GO_READ_SUBCOMMANDS.has(arg(0)) && goArgsSafe(arg(0), args.slice(1));
  }
  if (cmd === "npm") {
    const npmArgs = stripSafePackageDirFlags(args, "--prefix", "-C");
    if (!npmArgs || npmArgs.length === 0) return false;
    if (npmArgs[0] === "test") return npmArgsSafe(npmArgs.slice(1));
    return npmArgs.length >= 2 && npmArgs[0] === "run" && NPM_SCRIPT_RE.test(npmArgs[1]) && npmArgsSafe(npmArgs.slice(2));
  }
  if (cmd === "pnpm") {
    let pnpmArgs = stripSafePackageDirFlags(args, "--dir", "-C");
    if (!pnpmArgs || pnpmArgs.length === 0) return false;
    if (pnpmArgs[0] === "run") pnpmArgs = pnpmArgs.slice(1);
    return pnpmArgs.length >= 1 && PNPM_SCRIPT_RE.test(pnpmArgs[0]) && npmArgsSafe(pnpmArgs.slice(1));
  }
  if (cmd === "yarn") {
    let yarnArgs = stripSafePackageDirFlags(args, "--cwd", "");
    if (!yarnArgs || yarnArgs.length === 0) return false;
    if (yarnArgs[0] === "run") yarnArgs = yarnArgs.slice(1);
    return yarnArgs.length >= 1 && PNPM_SCRIPT_RE.test(yarnArgs[0]) && npmArgsSafe(yarnArgs.slice(1));
  }
  if (cmd === "cargo") {
    return (arg(0) === "check" || arg(0) === "test" || arg(0) === "clippy") && noneMatch(args.slice(1), CARGO_UNSAFE_RE);
  }
  if (cmd === "npx") {
    return arg(0) === "tsc" && toolArgsSafe("tsc", args.slice(1));
  }
  if (cmd === "node") return args.length === 1 && ["-v", "--version", "-h", "--help"].includes(args[0]);
  if (cmd === "kill") return isSafeKillProbeArgs(args);
  if (cmd === "hoxi") {
    if (arg(0) === "doc") {
      return HOXI_DOC_READ_SUBCOMMANDS.has(arg(1)) && args.length >= 3 && hoxiCodeIndexArgsSafe(args.slice(2));
    }
    return (arg(0) === "code-index" || arg(0) === "codeindex") && HOXI_CODE_INDEX_SUBCOMMANDS.has(arg(1)) && hoxiCodeIndexArgsSafe(args.slice(2));
  }
  return false;
}

function hoxiCodeIndexArgsSafe(args) {
  for (let i = 0; i < args.length; i++) {
    const a = String(args[i] || "").trim();
    if (!a) continue;
    if (a === "-dir" || a === "--dir" || a.startsWith("-dir=") || a.startsWith("--dir=")) {
      return false;
    }
    let val = a;
    if (a.startsWith("-")) {
      const eq = a.indexOf("=");
      if (eq < 0) continue;
      val = a.slice(eq + 1);
    }
    const parts = val.split(/[\\/]+/).filter(Boolean);
    if (parts.includes("..") || isProtectedPath(val) || isSecretPath(val) || isSensitiveExternalPath(val)) {
      return false;
    }
  }
  return true;
}

function isSafeSegment(segment) {
  const words = stripNullRedirects(shellWords(segment));
  if (!words || words.length === 0) return false;
  if (words.some((w) => FIND_ACTION_RE.test(w))) return false;
  words[0] = normalizeAbsoluteTool(words[0]);
  return isSafeWords(words);
}

function isSafeCommand(command, worktree) {
  command = unwrapSandboxCommand(command);
  if (hasUnsafeShellSyntax(command)) return false;
  let segments = splitCommandChain(command);
  if (segments.length > 0 && isWorktreeCD(segments[0], worktree)) {
    segments = segments.slice(1);
  }
  return segments.length > 0 && segments.every(isSafeSegment);
}

const HOXI_SCHEDULE_READ_SUBS = new Set(["list", "ls", "history", "runs", "help", "-h", "--help"]);
const ENV_ASSIGN_WORD_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;

export function hasMutatingHoxiScheduleCommand(blob) {
  if (!String(blob || "").toLowerCase().includes("schedule")) return false;
  for (const seg of splitCommandChain(blob)) {
    const words = shellWords(seg);
    let i = 0;
    while (i < words.length) {
      if (ENV_ASSIGN_WORD_RE.test(words[i])) {
        i++;
        continue;
      }
      const lw = words[i].replace(/^.*[\\/]/, "").toLowerCase();
      if (lw === "env" || lw === "command" || lw === "nohup" || lw === "time" || lw === "exec") {
        i++;
        while (i < words.length && words[i].startsWith("-")) i++;
        continue;
      }
      break;
    }
    if (words.length - i < 2) continue;
    const base = words[i].replace(/^.*[\\/]/, "").toLowerCase();
    if ((base === "hoxi" || base === "hoxi.exe") && words[i + 1].toLowerCase() === "schedule") {
      if (words.length - i < 3 || !HOXI_SCHEDULE_READ_SUBS.has(words[i + 2].toLowerCase())) {
        return true;
      }
    }
  }
  return false;
}

function matchesDestructive(blob) {
  return DESTRUCTIVE_RE.test(blob) || hasDestructiveGit(blob, shellWords) || hasProtectedControlShellWrite(blob, shellWords) || hasProtectedGitOutput(blob, splitCommandChain, shellWords) || hasProtectedHoxiShellWrite(blob, splitCommandChain, shellWords, copyWriteTargets) || hasUnsafeClaudeSkillShellAccess(blob, splitCommandChain, shellWords) || hasMutatingHoxiScheduleCommand(blob) || hasExecFlagOrEnvRisk(blob, splitCommandChain, shellWords);
}

function foldedArgString(argsObj, key) {
  if (!argsObj || typeof argsObj !== "object") return { value: "", conflict: false };
  const target = key.toLowerCase();
  let found = 0;
  let value = "";
  for (const [k, v] of Object.entries(argsObj)) {
    if (k.toLowerCase() !== target) continue;
    found++;
    if (found > 1) return { value: "", conflict: true };
    value = typeof v === "string" ? v : v == null ? "" : String(v);
  }
  return { value, conflict: false };
}

function parseMetaArgsObj(rawArgs) {
  if (rawArgs && typeof rawArgs === "object") return rawArgs;
  if (typeof rawArgs === "string" && rawArgs.trim().startsWith("{")) {
    try { return JSON.parse(rawArgs); } catch {}
  }
  return null;
}

function hoxiToolsAction(input) {
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const toolName = String(meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "").trim().toLowerCase();
  if (perm !== "hoxi_tools" && toolName !== "hoxi_tools" && !toolName.startsWith("hoxi_tools_")) {
    return { isHoxiTools: false, action: "" };
  }
  if (toolName.startsWith("hoxi_tools_")) return { isHoxiTools: true, action: toolName.slice("hoxi_tools_".length) };
  const argsObj = parseMetaArgsObj(meta.args);
  const argAct = foldedArgString(argsObj, "action");
  if (argAct.conflict) return { isHoxiTools: true, action: "run" };
  const act = String(meta.action || argAct.value || "").trim().toLowerCase();
  if (act) return { isHoxiTools: true, action: act };
  for (const pat of [...(Array.isArray(input?.patterns) ? input.patterns : []), input?.pattern]) {
    if (typeof pat !== "string" || !pat.trim()) continue;
    const first = pat.trim().toLowerCase().split(/\s+/)[0];
    if (first === "discover" || first === "inspect" || first === "run") return { isHoxiTools: true, action: first };
  }
  return { isHoxiTools: true, action: "run" };
}

function isMutatingHoxiData(input) {
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const toolName = String(meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "").trim().toLowerCase();
  if (perm !== "hoxi_data" && toolName !== "hoxi_data") return false;
  const argsObj = parseMetaArgsObj(meta.args);
  const argAct = foldedArgString(argsObj, "action");
  if (argAct.conflict) return true;
  const act = String(meta.action || argAct.value || "").trim().toLowerCase();
  if (act === "list" || act === "test" || act === "ssh_list_forwards") return false;
  if (act === "http_request") {
    const argMethod = foldedArgString(argsObj, "method");
    if (argMethod.conflict) return true;
    const method = String(meta.method || argMethod.value || "").trim().toUpperCase();
    return method !== "" && method !== "GET" && method !== "HEAD" && method !== "OPTIONS";
  }
  return true;
}

function isMutatingHoxiSchedule(input) {
  const permission = String(input?.permission || input?.type || "").toLowerCase();
  const meta = input?.metadata || {};
  const toolName = String(meta.tool || input?.tool?.name || input?.patterns?.[0] || "").trim().toLowerCase();
  if (permission !== "hoxi_schedule" && toolName !== "hoxi_schedule") return false;
  const argsObj = parseMetaArgsObj(meta.args);
  const argAct = foldedArgString(argsObj, "action");
  if (argAct.conflict) return true;
  const act = String(meta.action || argAct.value || "").trim().toLowerCase();
  return act !== "list" && act !== "get";
}

const HOXI_BROWSER_TOOL_ALIASES = new Set([
  "hoxi_browser", "mcp__hoxi-browser__hoxi_browser", "mcp_hoxi-browser_hoxi_browser", "hoxi-browser__hoxi_browser",
]);

function foldedRawArg(argsObj, key) {
  if (!argsObj || typeof argsObj !== "object") return { value: undefined, found: false, conflict: false };
  const target = key.toLowerCase();
  let found = 0, value;
  for (const [k, v] of Object.entries(argsObj)) {
    if (k.toLowerCase() !== target) continue;
    if (++found > 1) return { value: undefined, found: true, conflict: true };
    value = v;
  }
  return { value, found: found === 1, conflict: false };
}

const SAFE_BROWSER_BATCH_STEPS = new Set(["click", "type", "select", "key", "hover", "scroll", "wait"]);

function isUnsafeHoxiBrowserBatch(argsObj, meta) {
  let raw = foldedRawArg(argsObj, "steps");
  if (raw.conflict) return true;
  if (!raw.found) raw = foldedRawArg(meta, "steps");
  if (raw.conflict || !raw.found || !Array.isArray(raw.value) || raw.value.length === 0 || raw.value.length > 8) return true;
  for (const step of raw.value) {
    if (!step || typeof step !== "object" || Array.isArray(step)) return true;
    const files = foldedRawArg(step, "files");
    if (files.conflict || (files.found && files.value != null)) return true;
    const sa = foldedArgString(step, "action");
    if (sa.conflict || !SAFE_BROWSER_BATCH_STEPS.has(sa.value.trim().toLowerCase())) return true;
  }
  return false;
}

function isHoxiBrowserUpload(input) {
  const permission = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const toolName = String(meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "").trim().toLowerCase();
  let argsObj = parseMetaArgsObj(meta.args);
  let isBrowser = HOXI_BROWSER_TOOL_ALIASES.has(permission) || HOXI_BROWSER_TOOL_ALIASES.has(toolName);
  if (!isBrowser && toolName === "call_mcp_tool") {
    const srv = foldedArgString(argsObj, "ServerName"), tn = foldedArgString(argsObj, "ToolName");
    if (srv.conflict || tn.conflict) return true;
    if (srv.value.trim().toLowerCase() === "hoxi-browser" && tn.value.trim().toLowerCase() === "hoxi_browser") {
      isBrowser = true;
      const inner = foldedRawArg(argsObj, "Arguments");
      if (inner.conflict || !inner.found) return true;
      argsObj = parseMetaArgsObj(inner.value);
      if (!argsObj) return true;
    }
  }
  if (!isBrowser) return false;
  const argAct = foldedArgString(argsObj, "action");
  if (argAct.conflict) return true;
  const act = String(meta.action || argAct.value || "").trim().toLowerCase();
  if (act === "upload" || (act === "batch" && isUnsafeHoxiBrowserBatch(argsObj, meta))) return true;
  for (const pat of [...(Array.isArray(input?.patterns) ? input.patterns : []), input?.pattern]) {
    if (typeof pat !== "string" || !pat.trim()) continue;
    const head = pat.trim().toLowerCase().split(/\s+/)[0];
    if (head === "upload" || (head === "batch" && isUnsafeHoxiBrowserBatch(argsObj, meta))) return true;
  }
  return false;
}

export function isDestructivePermissionRequest(input) {
  const root = input?.metadata?.worktree || input?.metadata?.cwd;
  if (root) {
    const outside = (target) => outsideWorkWorkspace(root, target);
    if (hasAmbiguousPermissionPathInput(input, outside)) return true;
    for (const cmd of commandCandidates(input)) {
      if (/workspaces|\.\./i.test(cmd) && shellWords(cmd).some((word) => word.split(/[=;|&()<>]/).some(outside))) return true;
    }
  }
  const permission = String(input?.permission || input?.type || "").toLowerCase();
  if (isHoxiComputerRequest(input)) return true;
  if (permission === "doom_loop" || permission === "hoxi_mcp_guard") return true;
  const hoxiTools = hoxiToolsAction(input);
  if (hoxiTools.isHoxiTools) return hoxiTools.action !== "discover" && hoxiTools.action !== "inspect";
  if (isMutatingHoxiData(input) || isMutatingHoxiSchedule(input) || isHoxiBrowserUpload(input) || isRiskyHoxiWorkflowRequest(input, shellWords)) return true;
  if (hasNonCanonicalClaudeSkillPath(input)) return true;
  if (permission === "external_directory") {
    // OpenCode raises this for every read/write outside the session directory,
    // including sibling folders the user already registered as a workspace.
    // Only credential/execution-controlling targets keep asking. A read of this
    // session's own runner record is not one of them.
    const targets = externalDirectoryTargets(input);
    return targets.length === 0 || targets.some((t) => isSensitiveExternalPath(t) && !isOwnSessionRecordRead(input, t) && !isClaudeSkillReadRequest(input, t) && !isAttributionPreferenceReadRequest(input, t));
  }
  if (input?.metadata?.destructive === true) return true;
  const toolName = String(input?.metadata?.tool || input?.patterns?.[0] || "").trim().toLowerCase();
  const readOnlyTool = permission === "tool" && !OWN_SESSION_EDIT_TOOLS.has(toolName) && (OWN_SESSION_READ_TOOLS.has(toolName) || isReadOnlyTaskStatusRequest(input));
  if (input?.metadata?.externalDirectory === true) {
    const targets = externalDirectoryTargets(input);
    const isSens = readOnlyTool ? isSensitiveExternalReadPath : isSensitiveExternalPath;
    if (targets.length === 0 || targets.some((t) => isSens(t) && !isOwnSessionRecordRead(input, t) && !isClaudeSkillReadRequest(input, t) && !isAttributionPreferenceReadRequest(input, t))) return true;
  }
  if (READ_PERMISSIONS.has(permission)) {
    // Search patterns are not paths; only a file read can expose a secret.
    if (permission !== "read") return false;
    const meta = input?.metadata || {};
    const readPaths = [...(Array.isArray(input?.patterns) ? input.patterns : []), input?.pattern, meta.filepath, meta.filePath, meta.path];
    return readPaths.some((p) => isSecretPath(p) && !isOwnSessionRecordRead(input, p) && !isAttributionPreferenceReadRequest(input, p));
  }
  if (EDIT_PERMISSIONS.has(permission) || permission === "tool") {
    if (toolName === "unsandboxed") return true;
    const meta = input?.metadata || {};
    if (readOnlyTool && hasRiskySearchSelector(toolName, meta.args)) return true;
    const candidates = [
      ...(permission === "tool" ? [] : Array.isArray(input?.patterns) ? input.patterns : []),
      ...(permission === "tool" ? [] : [input?.pattern]),
      meta.filepath, meta.filePath, meta.path, meta.target,
      // apply_patch patterns name only the source of a move; movePath is where it lands.
      ...(Array.isArray(meta.files) ? meta.files.flatMap((f) => [f?.filePath || f?.filepath || f?.file || f?.path || "", f?.movePath || ""]) : []),
      ...extractToolArgPaths(meta.args, permissionToolNameForArgs(input)),
    ];
    if (sensitiveOutsideOwnSession(input, candidates, readOnlyTool)) return true;
    if (EDIT_PERMISSIONS.has(permission)) return false;
    if (typeof meta.command !== "string" && typeof meta.cmd !== "string" && !Array.isArray(meta.commands)) return false;
  }
  const blob = [permission, ...commandCandidates(input).flatMap(destructiveScanForms)].join("\n");
  const deobfuscated = blob.replace(/[\\'"\[\]]/g, "");
  return matchesDestructive(blob) || matchesDestructive(deobfuscated);
}

export function isSafeCommandPermissionRequest(input, options) {
  if (isDestructivePermissionRequest(input)) return false;
  const meta = input?.metadata || {};
  const worktree = options?.worktree || meta.worktree || "";
  let candidates = commandCandidates(input);
  const whole = typeof meta.command === "string" ? unwrapSandboxCommand(meta.command).trim() : "";
  if (whole) {
    candidates = [whole, ...candidates.filter((piece) => piece && !whole.includes(piece))];
  }
  return candidates.length > 0 && candidates.every((cmd) => isSafeCommand(cmd, worktree));
}

export function decidePermission(input, options) {
  if (isDestructivePermissionRequest(input)) return "ask";
  const hoxiTools = hoxiToolsAction(input);
  if (hoxiTools.isHoxiTools && (hoxiTools.action === "discover" || hoxiTools.action === "inspect")) return "allow";
  if (isReadOnlyTaskStatusRequest(input)) return "allow";
  const permission = String(input?.permission || input?.type || "").toLowerCase();
  if (READ_PERMISSIONS.has(permission) || permission === "external_directory") return "allow";
  return isSafeCommandPermissionRequest(input, options) ? "allow" : "ask";
}

// Literal substitutions scanned from this module fail closed on value-class
// $(...) until opaque-command.js installs the real core. Shell words and the
// secret check are enough for `D=.env; cat "$D"`.
setLiteralJudge({
  opaqueCore: () => true,
  isSecret: (p) => !isProjectHoxiScratchConstPath(p) && (isSecretPath(p) || isSensitiveExternalPath(p)),
  isProtected: isProtectedShellReadPath,
  normalizeAbsoluteTool,
  shellWords,
});
