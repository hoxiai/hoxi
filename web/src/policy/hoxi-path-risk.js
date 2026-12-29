// Shared .hoxi global-home vs project-scratch path classification.
// Mirrors internal/runner/shellpolicy/hoxi_path_risk.go and path constants
// in internal/runner/shellpolicy/external_path_risk.go.
import { cleanPolicyPath, isAbsPolicyPath, joinPolicyPath } from "./policy-paths.js";

export const BACKGROUND_CONTROL_PATTERN = String.raw`(?:\.hoxi/(?:browser-profile-background|computer-background-only|approval-project-grants\.json)|/api/hoxi/(?:computer/background-only|permission/project-grants))(?:$|[/\s;&|)'"*?.])`;

// A .env-style secret file, .envrc, or private key file under any directory.
// Shared across permission-policy.js, unattended-policy.js, and workflow-tool.js.
export const ENV_FILE_PATTERN = String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.en(?:v(?:\.(?:local|prod(?:uction)?|dev(?:elopment)?|stag(?:e|ing)|test(?:ing)?|ci|preview|secret\w*|key\w*|private\w*|bak|backup)(?:\.local)?)?|\?|\*)(?:$|[\s;&|)'"*?])`;
export const ENVRC_FILE_PATTERN = String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.envrc(?:$|[\s;&|)'"*?])`;
export const KEY_FILE_PATTERN = String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?(?:\*|[A-Za-z0-9_?][A-Za-z0-9_.*?-]*|\.[A-Za-z0-9_?][A-Za-z0-9_.*?-]*)\.(?:pem|key|p12|pfx)(?:$|[\s;&|)'"*?])`;

export const PROTECTED_PATH_SEGMENTS = new Set([".git", ".agents", ".opencode", ".claude", ".hoxi", ".envrc"]);

// Shell/credential dotfiles and OS-level execution hooks are the only
// cross-directory targets that stay manual: everything else outside the
// session directory (sibling workspace folders, SDK caches) is routine.
export const SENSITIVE_BASENAMES = new Set([
  ".zshrc", ".zshenv", ".zprofile", ".zlogin",
  ".bashrc", ".bash_profile", ".bash_login", ".profile",
  ".gitconfig", ".git-credentials", ".netrc", ".npmrc",
  ".pypirc", ".curlrc", ".wgetrc", ".envrc", "authorized_keys",
  "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", ".credentials.json", ".claude.json",
  "oauth_creds.json", "jetski-standalone-oauth-token",
]);

export const SENSITIVE_PATH_PREFIXES = ["/etc/", "/private/etc/", "/root/", "/var/root/", "/private/var/root/"];
export const SENSITIVE_WINDOWS_SYSTEM_PATH_RE = /^[a-z]:\/windows\/(?:$|system32\/|syswow64\/|sysnative\/)/i;
export const SENSITIVE_WINDOWS_STARTUP_FRAGMENT = "/appdata/roaming/microsoft/windows/start menu/programs/startup/";

export const SENSITIVE_PATH_FRAGMENTS = [
  "/.config/opencode/", "/.local/share/opencode/", "/.config/hoxi/", "/.config/claude/", "/.config/gh/", "/.config/gcloud/",
  "/.codex/", "/.hoxi/", "/.claude/", "/.ssh/", "/.aws/", "/.gnupg/", "/.kube/", "/.docker/", "/.azure/",
  "/library/keychains/", "/library/launchagents/", "/library/launchdaemons/", "/library/startupitems/",
];

export const SENSITIVE_ENV_BASENAME_RE =
  /^\.en(?:v(?:\.(?:local|prod(?:uction)?|dev(?:elopment)?|stag(?:e|ing)|test(?:ing)?|ci|preview|secret\w*|key\w*|private\w*|bak|backup)(?:\.local)?)?|\?|\*)$/i;
export const SENSITIVE_KEY_BASENAME_RE = /\.(?:pem|key|p12|pfx)$/i;

const HOXI_RESERVED_SUBDIRS = new Set([
  "skills", "commands", "agents", "hooks", "memory", "worktrees", "sessions",
  "apple-signing", "browser-profile", "browser-profile-sessions", "browser-profile-stores", "browser-profile-background",
  "engine-data", "engine-state", "sandbox", "bin", "orchestration",
  "workspaces", "work", "code-index",
]);

const HOXI_PROTECTED_STATE_FILES = [
  "models.json", "auto-pools.json", "workspaces.json", "auth.json", "device-id",
  "telemetry.json", "tunnel.json", "tunnel-dev.json", "node-relay.json", "node-relay-dev.json",
  "pairing.json", "cloudflared.json", "approval-audit.json", "approval-policy.json",
  "approval-project-grants.json",
  "relay-keys.json", "app-grants.json", "app-grants.json.lock", "runtime-endpoint.json",
  "runtime-endpoint.json.lock", "git-attribution.json", "browser-settings.json", "agy-strict-proxy", "computer-background-only",
  "window-state.json", "work-apps.json", "dataprofiles.json", "dataprofiles.json.lock",
  "host-daemon.json", "remote-hosts.json", "remote-hosts.json.lock", "intake.json",
  "intake.json.lock", "collab.json", "collab.json.lock", "collab-joined.json",
  "collab-joined.json.lock", "collab-ops.json", "collab-ops.json.lock", "schedules.json",
  "schedules.json.lock", "media-roles.json", "media-roles.json.lock", "reclaim.json",
  "reclaim.json.lock", "task-ledger.json", "task-ledger.json.lock",
  "overlay-state.json", "mcp-tool-baselines.json",
];

const HOXI_EXTRA_STATE_FILES = [
  "approval-deferred.json", "privacy.json", "config.json", "settings.json", "hooks.json",
  "hoxi.json", "opencode.json", "model-pricing-cache.json", "provider-breakers.json",
  "provider-telemetry.json", "hoxi.db", "runner.db", "opencode.db",
  "credentials.json", "credentials.key",
];

const HOXI_EXTRA_KEY_EXTS = [".p8", ".jks", ".keystore", ".kdbx", ".ppk", ".asc", ".gpg"];

// Keep in sync with internal/runner/shellpolicy/hoxi_path_risk.go.
const PROJECT_CLAUDE_SAFE_DOC_SUBDIRS = new Set(["commands", "agents", "rules"]);
const PROJECT_CLAUDE_SAFE_READ_FILES = new Set(["launch.json", "claude.md"]);
const PROJECT_CLAUDE_BLOCKED_NAMES = new Set([
  "settings.json", "settings.local.json", "hooks.json",
  "credentials.json", ".credentials.json", "oauth_creds.json",
]);

// Mirrors isCredentialEnvName in internal/runner/shellpolicy & sandbox_env.go.
const CREDENTIAL_ENV_NAMES = new Set([
  "SSH_AUTH_SOCK", "SSH_AGENT_PID", "GPG_AGENT_INFO", "GIT_ASKPASS", "SSH_ASKPASS",
  "SUDO_ASKPASS", "KUBECONFIG", "DOCKER_CONFIG", "NETRC", "AWS_SHARED_CREDENTIALS_FILE",
  "AWS_CONFIG_FILE", "GIT_CONFIG_PARAMETERS", "GIT_CONFIG_COUNT",
]);
const CREDENTIAL_ENV_FRAGMENTS = [
  "TOKEN", "SECRET", "PASSWORD", "PASSWD", "CREDENTIAL", "APIKEY", "API_KEY", "ACCESS_KEY", "PRIVATE_KEY",
];
const CREDENTIAL_ENV_PARTS = new Set(["AUTH", "PAT", "AUTHTOKEN"]);
const NON_CREDENTIAL_ENV_NAMES = new Set([
  "MAX_TOKENS", "INPUT_TOKENS", "OUTPUT_TOKENS", "PROMPT_TOKENS",
  "COMPLETION_TOKENS", "TOTAL_TOKENS", "CONTEXT_TOKENS", "CACHE_TOKENS",
  "TOKEN_COUNT", "TOKEN_LIMIT", "TOKEN_BUDGET", "MAX_OUTPUT_TOKENS", "MAX_INPUT_TOKENS",
  "CACHE_KEY", "SORT_KEY", "I18N_KEY", "LOCALE_KEY", "PRIMARY_KEY", "FOREIGN_KEY",
  "GROUP_KEY", "PARTITION_KEY", "ROUTE_KEY", "QUERY_KEY", "STATE_KEY", "STORAGE_KEY",
  "FILTER_KEY", "LABEL_KEY", "TITLE_KEY", "ITEM_KEY", "ROW_KEY", "COL_KEY",
  "COLUMN_KEY", "FIELD_KEY", "INDEX_KEY", "MAP_KEY", "HOT_KEY", "SHORTCUT_KEY",
  "FILE_PAT", "GREP_PAT", "SEARCH_PAT", "TEST_PAT", "GLOB_PAT", "REGEX_PAT",
  "MATCH_PAT", "URL_PAT", "LINE_PAT", "PATH_PAT", "NAME_PAT",
]);

export function isCredentialEnvNameLexical(name) {
  const upper = String(name ?? "").trim().toUpperCase();
  if (!upper || NON_CREDENTIAL_ENV_NAMES.has(upper)) return false;
  if (CREDENTIAL_ENV_NAMES.has(upper) || upper.startsWith("GIT_CONFIG_KEY_") || upper.startsWith("GIT_CONFIG_VALUE_")) return true;
  if (CREDENTIAL_ENV_FRAGMENTS.some((f) => upper.includes(f))) return true;
  if (upper.split("_").some((p) => CREDENTIAL_ENV_PARTS.has(p))) return true;
  return upper.endsWith("_KEY");
}

function referencesCredentialEnvVarLexical(s) {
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
      if (c === '"') {
        quote = "";
        continue;
      }
    } else if (c === "'" || c === '"') {
      quote = c;
      continue;
    }
    if (c !== "$" || i + 1 >= s.length) continue;
    if (s[i + 1] === "{") {
      const m = /^\{[!#]?([A-Za-z_][A-Za-z0-9_]*)/.exec(s.slice(i + 1));
      if (m && isCredentialEnvNameLexical(m[1])) return true;
      continue;
    }
    const m = /^([A-Za-z_][A-Za-z0-9_]*)/.exec(s.slice(i + 1));
    if (m && isCredentialEnvNameLexical(m[1])) return true;
  }
  return false;
}

function isValidWorkWorkspaceIdent(seg) {
  return Boolean(seg && seg.length <= 64 && /^[a-z0-9][a-z0-9_-]*$/.test(seg));
}

function isValidWorkWorkspaceStoreSeg(seg) {
  if (!seg || seg === "." || seg === ".." || seg.length > 257 || seg.includes("..")) return false;
  if (seg.startsWith("~")) {
    const hexPart = seg.slice(1);
    return hexPart.length >= 2 && hexPart.length % 2 === 0 && /^[0-9a-f]+$/.test(hexPart);
  }
  return /^[a-z0-9][a-z0-9_.-]*$/.test(seg);
}

function matchGlobalHoxiHomePrefix(slash) {
  if (!slash) return null;
  const homeRoot = configuredHoxiHomeSlash();
  if (homeRoot) {
    const rootDir = `${homeRoot}/`;
    if (!SENSITIVE_PATH_PREFIXES.some((sp) => rootDir.startsWith(sp)) && slash.startsWith(rootDir)) {
      return slash.slice(rootDir.length);
    }
  }
  const userHome = configuredUserHomeSlash();
  if (userHome) {
    const userHoxiDir = `${userHome}/.hoxi/`;
    if (!SENSITIVE_PATH_PREFIXES.some((sp) => userHoxiDir.startsWith(sp)) && slash.startsWith(userHoxiDir)) {
      return slash.slice(userHoxiDir.length);
    }
  }
  for (const prefix of ["~/.hoxi/", "$home/.hoxi/", "${home}/.hoxi/"]) {
    if (slash.startsWith(prefix)) return slash.slice(prefix.length);
  }
  const parts = slash.replace(/^\/+/, "").split("/");
  const isSafeUserSeg = (u) => Boolean(u && u !== "." && u !== ".." && !/[*?[\]{}$`\\]/.test(u));
  if (slash.startsWith("/")) {
    if (parts.length >= 4 && (parts[0] === "users" || parts[0] === "home") && isSafeUserSeg(parts[1]) && parts[2] === ".hoxi") {
      return parts.slice(3).join("/");
    }
    if (parts.length >= 5 && parts[0] === "private" && (parts[1] === "users" || parts[1] === "home") && isSafeUserSeg(parts[2]) && parts[3] === ".hoxi") {
      return parts.slice(4).join("/");
    }
  } else if (parts.length >= 5 && parts[0].length === 2 && parts[0][1] === ":" && parts[1] === "users" && isSafeUserSeg(parts[2]) && parts[3] === ".hoxi") {
    return parts.slice(4).join("/");
  }
  return null;
}

function splitWorkAppWorkspacePathLexical(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed || /[\x00\r\n]/.test(trimmed)) return null;
  const slash = trimmed.replaceAll("\\", "/").toLowerCase().replace(/\/+$/, "");
  const rest = matchGlobalHoxiHomePrefix(slash);
  if (rest === null) return null;
  const parts = rest.split("/");
  if (parts.length < 4 || parts[0] !== "workspaces") return null;
  const [, scopeSeg, appSeg, storeSeg] = parts;
  if (!isValidWorkWorkspaceIdent(scopeSeg) || !/^[a-z0-9][a-z0-9._-]{0,127}$/.test(appSeg) ||
      appSeg.includes("..") || ["current", "versions", "hoxi.json"].includes(appSeg) || isHoxiProtectedStateFilename(appSeg) || !isValidWorkWorkspaceStoreSeg(storeSeg)) {
    return null;
  }
  const stack = [];
  for (const seg of parts.slice(4)) {
    if (!seg || seg === ".") continue;
    if (seg === "..") return null;
    stack.push(seg);
  }
  // A leaf may be a file in a storeless workspace, even if it looks like a store ID.
  if (!stack.length) {
    if (isHoxiDisallowedScratchSeg(storeSeg, false) || isHoxiProtectedStateFilename(storeSeg) || storeSeg.endsWith(".env")) return null;
    stack.push(storeSeg);
  }
  return { wsKey: `${scopeSeg}/${appSeg}/${storeSeg}`, rel: stack.join("/") };
}

export function stripWorktreePrefix(slash) {
  const ws = splitWorkAppWorkspacePathLexical(slash);
  if (ws) slash = ws.rel;
  const marker = "/.hoxi/worktrees/";
  const idx = slash.lastIndexOf(marker);
  if (idx !== -1) {
    const rest = slash.slice(idx + marker.length);
    const nextSlash = rest.indexOf("/");
    return nextSlash === -1 ? "" : rest.slice(nextSlash + 1);
  }
  if (slash.startsWith(".hoxi/worktrees/")) {
    const rest = slash.slice(".hoxi/worktrees/".length);
    const nextSlash = rest.indexOf("/");
    return nextSlash === -1 ? "" : rest.slice(nextSlash + 1);
  }
  return slash;
}

export function isHoxiProtectedStateFilename(name) {
  const lower = String(name || "").trim().toLowerCase();
  if (!lower) return false;
  if (lower.startsWith("app-grants.json.corrupt-")) return true;
  for (const f of HOXI_PROTECTED_STATE_FILES) {
    if (lower === f || lower.startsWith(`${f}.`)) return true;
  }
  for (const f of HOXI_EXTRA_STATE_FILES) {
    if (lower === f || lower.startsWith(`${f}.`) || lower.startsWith(`${f}-`)) return true;
  }
  return false;
}

function hasExtraKeyExt(name) {
  const lower = String(name || "").trim().toLowerCase();
  return HOXI_EXTRA_KEY_EXTS.some((ext) => lower.endsWith(ext));
}

function configuredHoxiHomeSlash() {
  const env = globalThis.process?.env;
  if (!env) return "";
  const custom = env.HOXI_HOME?.trim();
  const userHome = env.HOME?.trim() || env.USERPROFILE?.trim();
  const raw = custom || (userHome ? `${userHome.replace(/[\\/]+$/, "")}/.hoxi` : "");
  if (!raw) return "";
  const cleaned = cleanPolicyPath(raw).replace(/\/+$/, "").toLowerCase();
  if (!cleaned.startsWith("/") && !/^[a-z]:\//.test(cleaned)) return "";
  return cleaned;
}

function hoxiHomeParentBase() {
  const root = configuredHoxiHomeSlash();
  if (!root) return "";
  const lastSlash = root.lastIndexOf("/");
  if (lastSlash <= 0) return "";
  const parent = root.slice(0, lastSlash);
  const base = parent.slice(parent.lastIndexOf("/") + 1).toLowerCase().trim();
  if (!base || base === "." || base === "/") return "";
  return base;
}

function pathMatchesRootSlash(slash, root) {
  return Boolean(root) && (slash === root || slash.startsWith(`${root}/`));
}

function isLexicalUserHomeDotDir(slash, dotDir) {
  for (const rootPrefix of [`/private/var/root/${dotDir}`, `/var/root/${dotDir}`, `/root/${dotDir}`]) {
    if (pathMatchesRootSlash(slash, rootPrefix)) return true;
  }
  const parts = slash.replace(/^\/+/, "").split("/");
  if (slash.startsWith("/")) {
    if (parts.length >= 3 && (parts[0] === "users" || parts[0] === "home") && parts[1] && parts[1] !== ".." && parts[2] === dotDir) {
      return true;
    }
    if (parts.length >= 4 && parts[0] === "private" && (parts[1] === "users" || parts[1] === "home") && parts[2] && parts[2] !== ".." && parts[3] === dotDir) {
      return true;
    }
  } else if (parts.length >= 4 && parts[0].length === 2 && parts[0][1] === ":" && parts[1] === "users" && parts[2] && parts[2] !== ".." && parts[3] === dotDir) {
    return true;
  }
  return false;
}

function isLexicalUserHomeHoxi(slash) {
  return isLexicalUserHomeDotDir(slash, ".hoxi");
}

export function isGlobalHoxiHomePath(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed) return false;
  if (splitWorkAppWorkspacePathLexical(trimmed)) return false;
  const slash = trimmed.replaceAll("\\", "/").toLowerCase().replace(/\/+$/, "");
  if (!slash) return false;
  for (const prefix of ["~/.hoxi", "$home/.hoxi", "${home}/.hoxi", "/.hoxi"]) {
    if (pathMatchesRootSlash(slash, prefix)) return true;
  }
  const cleaned = cleanPolicyPath(trimmed).replace(/\/+$/, "").toLowerCase();
  const homeRoot = configuredHoxiHomeSlash();
  if (homeRoot && (pathMatchesRootSlash(slash, homeRoot) || pathMatchesRootSlash(cleaned, homeRoot))) {
    return true;
  }
  return isLexicalUserHomeHoxi(slash) || isLexicalUserHomeHoxi(cleaned);
}

function configuredClaudeHomeSlash() {
  const env = globalThis.process?.env;
  const userHome = env?.HOME?.trim() || env?.USERPROFILE?.trim();
  if (!userHome) return "";
  const cleaned = cleanPolicyPath(`${userHome.replace(/[\\/]+$/, "")}/.claude`).replace(/\/+$/, "").toLowerCase();
  if (!cleaned.startsWith("/") && !/^[a-z]:\//.test(cleaned)) return "";
  return cleaned;
}

export function isGlobalClaudeHomePath(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed) return false;
  const slash = trimmed.replaceAll("\\", "/").toLowerCase().replace(/\/+$/, "");
  if (!slash) return false;
  for (const prefix of ["~/.claude", "$home/.claude", "${home}/.claude", "/.claude"]) {
    if (pathMatchesRootSlash(slash, prefix)) return true;
  }
  const cleaned = cleanPolicyPath(trimmed).replace(/\/+$/, "").toLowerCase();
  const homeRoot = configuredClaudeHomeSlash();
  if (homeRoot && (pathMatchesRootSlash(slash, homeRoot) || pathMatchesRootSlash(cleaned, homeRoot))) {
    return true;
  }
  return isLexicalUserHomeDotDir(slash, ".claude") || isLexicalUserHomeDotDir(cleaned, ".claude");
}

function splitProjectDotDirPath(rawPath, dotDir, skipGlobal) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed || /[\x00\r\n]/.test(trimmed)) return null;
  if (skipGlobal) {
    if (dotDir === ".hoxi" && isGlobalHoxiHomePath(trimmed)) return null;
    if (dotDir === ".claude" && isGlobalClaudeHomePath(trimmed)) return null;
  }
  let rawSlash = trimmed.replaceAll("\\", "/").toLowerCase();
  const ws = splitWorkAppWorkspacePathLexical(rawSlash);
  if (ws) rawSlash = ws.rel;
  let slash = stripWorktreePrefix(rawSlash);
  if (slash !== rawSlash) {
    if (slash === ".." || slash.startsWith("../")) return null;
    let wtParent = rawSlash.slice(0, rawSlash.length - slash.length);
    const idx = wtParent.lastIndexOf("/.hoxi/worktrees/");
    if (idx >= 0) wtParent = wtParent.slice(0, idx);
    else if (wtParent.startsWith(".hoxi/worktrees/")) wtParent = "";
    if (wtParent) {
      const wtParentSlash = `/${wtParent.replace(/^\/+/, "")}/`;
      if (SENSITIVE_PATH_PREFIXES.some((sp) => wtParentSlash.startsWith(sp))) return null;
      if (SENSITIVE_PATH_FRAGMENTS.some((frag) => wtParentSlash.includes(frag))) return null;
      if (wtParent.replace(/^\/+|\/+$/g, "").split("/").some((seg) => PROTECTED_PATH_SEGMENTS.has(seg))) return null;
    }
  }
  slash = slash.replace(/\/+$/, "");
  if (!slash) return null;
  const isAbs = slash.startsWith("/");
  const parts = slash.replace(/^\/+/, "").split("/");
  let dotIdx = -1;
  for (let i = 0; i < parts.length; i++) {
    if (parts[i] === dotDir) {
      if (dotIdx >= 0) return null;
      dotIdx = i;
    }
  }
  if (dotIdx < 0) return null;
  const prefix = parts.slice(0, dotIdx);
  const suffix = parts.slice(dotIdx + 1);
  if (isAbs && prefix.length === 0) return null;

  let hasParentTraversal = false;
  for (let i = 0; i < prefix.length; i++) {
    const seg = prefix[i];
    if (!seg || seg === ".") continue;
    if (seg === "..") {
      hasParentTraversal = true;
      continue;
    }
    if (i === 0 && (seg === "$pwd" || seg === "${pwd}")) continue;
    if (seg === "~" || seg.startsWith("~") || /[*?[\]{}`$]/.test(seg)) return null;
    if (PROTECTED_PATH_SEGMENTS.has(seg)) return null;
  }
  if (hasParentTraversal) {
    if (prefix.length === 0) return null;
    const last = prefix[prefix.length - 1];
    if (!last || last === "." || last === ".." || last.includes("$")) return null;
    const homeBase = hoxiHomeParentBase();
    if (homeBase && last === homeBase) return null;
  }
  const prefixSlash = `/${prefix.join("/")}/`;
  if (isAbs && SENSITIVE_PATH_PREFIXES.some((sp) => prefixSlash.startsWith(sp))) return null;
  if (SENSITIVE_WINDOWS_SYSTEM_PATH_RE.test(`${prefix.join("/")}/`) || prefixSlash.includes(SENSITIVE_WINDOWS_STARTUP_FRAGMENT)) {
    return null;
  }
  const excludedFrag = `/${dotDir}/`;
  if (SENSITIVE_PATH_FRAGMENTS.some((frag) => frag !== excludedFrag && prefixSlash.includes(frag))) return null;
  return { prefix, suffix };
}

function isHoxiDisallowedScratchSeg(seg, allowGit) {
  if (seg === "hooks" || seg === "hooks.json" || seg === "hoxi.json") return true;
  if (PROTECTED_PATH_SEGMENTS.has(seg) && !(allowGit && seg === ".git")) return true;
  return (
    SENSITIVE_BASENAMES.has(seg) ||
    SENSITIVE_ENV_BASENAME_RE.test(seg) ||
    SENSITIVE_KEY_BASENAME_RE.test(seg) ||
    hasExtraKeyExt(seg)
  );
}

function isSafeDynamicRouteBracketSeg(seg) {
  if (!seg || seg.startsWith(".") || /[*?{}$`\\!^]/.test(seg)) return false;
  let depth = 0;
  for (let i = 0; i < seg.length; i++) {
    const c = seg[i];
    if (c === "[") {
      depth++;
      if (depth > 2) return false;
      if (i + 1 >= seg.length || seg[i + 1] === "]") return false;
      if (seg[i + 1] === "." && !seg.slice(i + 1).startsWith("...")) return false;
    } else if (c === "]") {
      if (depth === 0) return false;
      depth--;
    } else if (depth > 0) {
      if (!/[a-z0-9_.-]/.test(c)) return false;
    }
  }
  if (depth !== 0) return false;
  let stripped = seg.replaceAll("[", "").replaceAll("]", "");
  if (seg.includes("[...") && stripped.startsWith("...")) stripped = stripped.slice(3);
  if (!stripped || stripped === "." || stripped === ".." || stripped.startsWith(".")) return false;
  return !isHoxiDisallowedScratchSeg(stripped, false) && !isHoxiProtectedStateFilename(stripped);
}

const HOXI_SCRATCH_GLOB_BAD_SUBSTRS = [
  ".env", ".key", ".pem", ".p12", ".pfx", ".p8", ".jks", ".keystore", ".kdbx",
  "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa", "authorized_keys", "credentials",
  "hoxi.json", "hooks.json", "settings.json",
];

function isSafeHoxiScratchGlobSeg(seg) {
  if (!seg || seg.startsWith(".") || /[{}$`\\]/.test(seg)) return false;
  if (/[\[\]]/.test(seg) && !isSafeDynamicRouteBracketSeg(seg.replaceAll("*", "x").replaceAll("?", "x"))) {
    return false;
  }
  const stripped = seg.replaceAll("[", "").replaceAll("]", "");
  return !HOXI_SCRATCH_GLOB_BAD_SUBSTRS.some((bad) => seg.includes(bad) || stripped.includes(bad));
}

function isSafeBenignDirnameArg(raw) {
  let arg = String(raw || "").trim();
  if (arg.length >= 2 && ((arg.startsWith('"') && arg.endsWith('"')) || (arg.startsWith("'") && arg.endsWith("'")))) {
    arg = arg.slice(1, -1);
  }
  if (!arg || arg.startsWith("/") || arg.startsWith("~") || arg.startsWith("-") || /[$`\\;|&<>()*?[\]{}"' \t\r\n]/.test(arg)) {
    return false;
  }
  for (const part of arg.replaceAll("\\", "/").split("/")) {
    if (!part || part === "." || part === ".." || part.startsWith(".")) return false;
    const lower = part.toLowerCase();
    if (isHoxiDisallowedScratchSeg(lower, false) || isHoxiProtectedStateFilename(lower)) return false;
  }
  return true;
}

export function isSafeBenignDirnameCmd(inner) {
  const m = /^(dirname|basename)[ \t]+(.+)$/.exec(String(inner || "").trim());
  return Boolean(m && isSafeBenignDirnameArg(m[2]));
}

function replaceBenignScratchDirnameSub(rawPath) {
  const s = String(rawPath || "");
  if (!s.includes("$(")) return s;
  let out = "";
  for (let i = 0; i < s.length; ) {
    if (s[i] === "$" && s[i + 1] === "(") {
      const end = s.indexOf(")", i + 2);
      if (end > i + 2 && isSafeBenignDirnameCmd(s.slice(i + 2, end))) {
        out += "_dirname_";
        i = end + 1;
        continue;
      }
    }
    out += s[i++];
  }
  return out;
}

function matchProjectHoxiScratch(rawPath, allowGlob, allowGitRead, allowDollarTail) {
  if (allowDollarTail) {
    if (referencesCredentialEnvVarLexical(String(rawPath || ""))) return false;
    rawPath = replaceBenignScratchDirnameSub(rawPath);
  }
  const split = splitProjectDotDirPath(rawPath, ".hoxi", true);
  if (!split || split.suffix.length === 0) return false;
  const stack = [];
  let sawDirnameSub = false;
  for (const seg of split.suffix) {
    if (!seg || seg === ".") return false;
    if (seg === "..") {
      if (stack.length === 0 || sawDirnameSub) return false;
      const prev = stack[stack.length - 1];
      if (prev === "_dirname_" || prev === "_hoxi_dirname_" || /[*?[\]{}$`]/.test(prev)) return false;
      stack.pop();
      continue;
    }
    if (seg === "_dirname_" || seg === "_hoxi_dirname_") sawDirnameSub = true;
    if (stack.length === 0) {
      if (/[*?[\]{}$`]/.test(seg)) return false;
      if (HOXI_RESERVED_SUBDIRS.has(seg) || isHoxiProtectedStateFilename(seg) || isHoxiDisallowedScratchSeg(seg, false)) {
        return false;
      }
      stack.push(seg);
      continue;
    }
    if (/[*?[\]{}$`]/.test(seg)) {
      const okBracket = !/[*?{}$`]/.test(seg) && isSafeDynamicRouteBracketSeg(seg);
      const okGlob = allowGlob && isSafeHoxiScratchGlobSeg(seg);
      if (!okBracket && !okGlob) return false;
    }
    if (isHoxiDisallowedScratchSeg(seg, allowGitRead)) return false;
    stack.push(seg);
  }
  if (stack.length === 0) return false;
  const first = stack[0];
  if (/[*?[\]{}$`]/.test(first) || HOXI_RESERVED_SUBDIRS.has(first) || isHoxiProtectedStateFilename(first)) {
    return false;
  }
  for (let i = 0; i < stack.length; i++) {
    if (stack[i] === ".git" && i + 1 < stack.length) {
      const next = stack[i + 1];
      if (next === "config" || next === "hooks") return false;
    }
  }
  const suffixSlash = `/${stack.join("/")}/`;
  if (
    suffixSlash.includes("/.vscode/settings.json/") ||
    suffixSlash.includes("/.gemini/settings.json/") ||
    suffixSlash.includes("/.gemini/config/hooks.json/")
  ) {
    return false;
  }
  if (SENSITIVE_PATH_FRAGMENTS.some((frag) => suffixSlash.includes(frag))) return false;
  return true;
}

export function isProjectHoxiBareDir(rawPath) {
  const split = splitProjectDotDirPath(rawPath, ".hoxi", true);
  return Boolean(split && split.suffix.length === 0);
}

// Reports whether rawPath points to an ordinary project-local runtime/scratch
// artifact inside <project>/.hoxi/ (e.g. .hoxi/homepage-preview.png,
// .hoxi/alerts-smoke/smoke.mjs, ../vpsqc/.hoxi/vue-tsc.log,
// .hoxi/release-1/api/[id].patch.ts, or $PWD/.hoxi/a/../b/index.mjs).
export function isProjectHoxiScratchPath(rawPath) {
  return matchProjectHoxiScratch(rawPath, false, false, false);
}

export function isProjectHoxiScratchReadPath(rawPath) {
  return matchProjectHoxiScratch(rawPath, true, true, false);
}

export function isProjectHoxiScratchConstPath(rawPath) {
  return matchProjectHoxiScratch(rawPath, true, false, true);
}

export function isProjectClaudeConfigReadPath(rawPath) {
  if (typeof rawPath !== "string" || !rawPath || rawPath !== rawPath.trim()) return false;
  const split = splitProjectDotDirPath(rawPath, ".claude", true);
  if (!split || split.suffix.length === 0) return false;
  for (const seg of split.suffix) {
    if (!seg || seg === "." || seg === ".." || /[*?[\]{}$`\\]/.test(seg)) return false;
    if (PROJECT_CLAUDE_BLOCKED_NAMES.has(seg) || seg === "hooks" || seg === "hoxi.json" || PROTECTED_PATH_SEGMENTS.has(seg)) {
      return false;
    }
    if (SENSITIVE_BASENAMES.has(seg) || SENSITIVE_ENV_BASENAME_RE.test(seg) || SENSITIVE_KEY_BASENAME_RE.test(seg) || hasExtraKeyExt(seg)) {
      return false;
    }
  }
  if (split.suffix.length === 1) return PROJECT_CLAUDE_SAFE_READ_FILES.has(split.suffix[0]);
  return PROJECT_CLAUDE_SAFE_DOC_SUBDIRS.has(split.suffix[0]);
}

export function isProjectHoxiDocReadPath(rawPath) {
  if (typeof rawPath !== "string" || !rawPath || rawPath !== rawPath.trim()) return false;
  const split = splitProjectDotDirPath(rawPath, ".hoxi", true);
  if (!split || split.suffix.length < 1) return false;
  if (split.suffix[0] !== "commands" && split.suffix[0] !== "agents") return false;
  for (const seg of split.suffix.slice(1)) {
    if (!seg || seg === "." || seg === ".." || seg.startsWith(".") || /[*?[\]{}$`\\]/.test(seg)) return false;
    if (isHoxiDisallowedScratchSeg(seg, false) || isHoxiProtectedStateFilename(seg)) return false;
  }
  return true;
}

export function isProjectHoxiMemorySessionReadPath(rawPath) {
  if (typeof rawPath !== "string" || !rawPath || rawPath !== rawPath.trim()) return false;
  const split = splitProjectDotDirPath(rawPath, ".hoxi", true);
  if (!split || split.suffix.length < 2 || split.suffix.length > 3) return false;
  if (split.suffix[0] !== "memory" || split.suffix[1] !== "sessions") return false;
  if (split.suffix.length === 2) return true;
  const file = split.suffix[2];
  if (!file || file === "." || file === ".." || file.startsWith(".") || /[*?[\]{}$`\\]/.test(file) || !file.endsWith(".md")) {
    return false;
  }
  return !isHoxiDisallowedScratchSeg(file, false) && !isHoxiProtectedStateFilename(file);
}

function hasDotDotSegment(p) {
  return String(p || "").split(/[\\/]/).includes("..");
}

function isNonFileURL(s) {
  const m = /^([a-z][a-z0-9+.-]*):\/\//i.exec(String(s || ""));
  return Boolean(m && m[1].toLowerCase() !== "file");
}

function extractRelativeHoxiWorkspacesTail(slashTarget) {
  const lower = slashTarget.toLowerCase();
  if (lower === ".hoxi/workspaces" || lower.startsWith(".hoxi/workspaces/")) {
    return slashTarget.slice(".hoxi/".length);
  }
  const idx = lower.indexOf("/.hoxi/workspaces/");
  if (idx >= 0) return slashTarget.slice(idx + "/.hoxi/".length);
  if (lower.endsWith("/.hoxi/workspaces")) return slashTarget.slice(slashTarget.length - "workspaces".length);
  return null;
}

function configuredUserHomeSlash() {
  const env = globalThis.process?.env;
  if (!env) return "";
  const userHome = env.HOME?.trim() || env.USERPROFILE?.trim();
  if (!userHome) return "";
  const cleaned = cleanPolicyPath(userHome).replace(/\/+$/, "").toLowerCase();
  if (!cleaned.startsWith("/") && !/^[a-z]:\//.test(cleaned)) return "";
  return cleaned;
}

function expandWorkWorkspacePathLexical(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed || /[\x00\r\n]/.test(trimmed)) return "";
  const slash = trimmed.replaceAll("\\", "/");
  const lower = slash.toLowerCase();
  if (isAbsPolicyPath(slash)) {
    return cleanPolicyPath(slash).replace(/\/+$/, "").toLowerCase();
  }
  let rest = "";
  if (lower.startsWith("~/")) rest = slash.slice(2);
  else if (lower.startsWith("$home/")) rest = slash.slice("$home/".length);
  else if (lower.startsWith("${home}/")) rest = slash.slice("${home}/".length);
  else return "";
  const lowerRest = rest.toLowerCase();
  const userHome = configuredUserHomeSlash();
  if (lowerRest === ".hoxi" || lowerRest.startsWith(".hoxi/")) {
    const base = userHome ? `${userHome}/.hoxi` : configuredHoxiHomeSlash();
    if (!base) return "";
    return cleanPolicyPath(`${base}${rest.slice(".hoxi".length)}`).replace(/\/+$/, "").toLowerCase();
  }
  if (!userHome) return "";
  return cleanPolicyPath(`${userHome}/${rest}`).replace(/\/+$/, "").toLowerCase();
}

function workWorkspaceRootAndScope(worktree) {
  const root = expandWorkWorkspacePathLexical(worktree);
  if (!root) return null;
  if (root.endsWith("/workspaces")) {
    const rest = matchGlobalHoxiHomePrefix(root + "/");
    return rest?.startsWith("workspaces/") ? { root, scope: "workspaces" } : null;
  }
  if (!root.includes("/workspaces/")) return null;
  const scope = matchGlobalHoxiHomePrefix(root);
  if (!scope?.startsWith("workspaces/")) return null;
  return { root, scope: scope.replace(/\/+$/, "") };
}

export function isAppOnlyWorkWorkspace(worktree) {
  const ws = workWorkspaceRootAndScope(worktree);
  return Boolean(ws && ws.scope.split("/").length === 3);
}

function outsideResolvedWorkWorkspaceTarget(worktree, target, explicitSubdir) {
  const ws = workWorkspaceRootAndScope(worktree);
  if (!ws || ws.scope.split("/").length < 3) return true;
  if (hasDotDotSegment(target)) return true;
  const expanded = expandWorkWorkspacePathLexical(target);
  if (!expanded) return true;
  if (expanded === ws.root) return false;
  if (!expanded.startsWith(ws.root + "/")) return true;
  if (ws.scope.split("/").length === 3) {
    const rel = expanded.slice(ws.root.length + 1);
    return rel.includes("/") || (explicitSubdir && rel !== "");
  }
  return false;
}

// UI mirror only. Go also checks the actual session root and follows symlinks.
export function outsideWorkWorkspace(worktree, target) {
  let raw = String(target || "").trim();
  if (!raw) return false;
  if (raw.toLowerCase().startsWith("file://")) {
    raw = raw.slice("file://".length).replace(/^localhost(?=\/)/i, "");
    if (!raw) return false;
  }
  const slashTarget = raw.replaceAll("\\", "/");
  const lowerTarget = slashTarget.toLowerCase();
  const explicitSubdir = slashTarget.endsWith("/");
  const isHomePrefixed = lowerTarget.startsWith("~/") || lowerTarget.startsWith("$home/") || lowerTarget.startsWith("${home}/");

  if (!isAbsPolicyPath(slashTarget) && !isHomePrefixed) {
    if (isNonFileURL(slashTarget)) return false;
    const tail = extractRelativeHoxiWorkspacesTail(slashTarget);
    if (tail !== null) {
      if (hasDotDotSegment(slashTarget)) return true;
      let checked = false;
      const hoxiHome = configuredHoxiHomeSlash();
      if (hoxiHome) {
        checked = true;
        if (outsideResolvedWorkWorkspaceTarget(worktree, `${hoxiHome}/${tail}`, explicitSubdir)) return true;
      }
      if (outsideResolvedWorkWorkspaceTarget(worktree, `~/.hoxi/${tail}`, explicitSubdir)) return true;
      return !checked;
    }
    const ws = workWorkspaceRootAndScope(worktree);
    if (!ws) {
      const lowerWT = String(worktree || "").trim().replaceAll("\\", "/").toLowerCase();
      return (lowerWT.includes("/workspaces/") || lowerWT.endsWith("/workspaces")) && hasDotDotSegment(slashTarget);
    }
    if (hasDotDotSegment(slashTarget)) return true;
    if (ws.scope.split("/").length < 3) {
      return slashTarget.includes("/") || explicitSubdir;
    }
    const joined = cleanPolicyPath(joinPolicyPath(ws.root, slashTarget)).replace(/\/+$/, "").toLowerCase();
    if (joined === ws.root) return false;
    if (!joined.startsWith(ws.root + "/")) return true;
    if (ws.scope.split("/").length === 3) {
      const rel = joined.slice(ws.root.length + 1);
      return rel.includes("/") || (explicitSubdir && rel !== "");
    }
    return false;
  }

  let matchInput = lowerTarget.replace(/\/+$/, "");
  if (matchInput.endsWith("/workspaces")) matchInput += "/";
  else if (!matchInput.includes("/workspaces/")) return false;
  const rest = matchGlobalHoxiHomePrefix(matchInput);
  if (!rest?.startsWith("workspaces/")) return false;
  return outsideResolvedWorkWorkspaceTarget(worktree, raw, explicitSubdir);
}
