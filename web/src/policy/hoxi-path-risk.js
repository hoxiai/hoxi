// Shared .hoxi global-home vs project-scratch path classification.
// Mirrors internal/runner/shellpolicy/hoxi_path_risk.go and path constants
// in internal/runner/shellpolicy/external_path_risk.go.
import { cleanPolicyPath } from "./policy-paths.js";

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
  "skills", "commands", "agents", "hooks", "worktrees", "sessions",
  "apple-signing", "browser-profile", "browser-profile-sessions", "browser-profile-stores",
  "engine-data", "engine-state", "sandbox", "bin", "orchestration",
  "workspaces", "work", "code-index",
]);

const HOXI_PROTECTED_STATE_FILES = [
  "models.json", "auto-pools.json", "workspaces.json", "auth.json", "device-id",
  "telemetry.json", "tunnel.json", "tunnel-dev.json", "node-relay.json", "node-relay-dev.json",
  "pairing.json", "cloudflared.json", "approval-audit.json", "approval-policy.json",
  "relay-keys.json", "app-grants.json", "app-grants.json.lock", "runtime-endpoint.json",
  "runtime-endpoint.json.lock", "git-attribution.json", "browser-settings.json",
  "window-state.json", "work-apps.json", "dataprofiles.json", "dataprofiles.json.lock",
  "host-daemon.json", "remote-hosts.json", "remote-hosts.json.lock", "intake.json",
  "intake.json.lock", "collab.json", "collab.json.lock", "collab-joined.json",
  "collab-joined.json.lock", "collab-ops.json", "collab-ops.json.lock", "schedules.json",
  "schedules.json.lock", "media-roles.json", "media-roles.json.lock", "reclaim.json",
  "reclaim.json.lock", "task-ledger.json", "task-ledger.json.lock",
];

const HOXI_EXTRA_STATE_FILES = [
  "approval-deferred.json", "privacy.json", "config.json", "settings.json", "hooks.json",
  "hoxi.json", "opencode.json", "model-pricing-cache.json", "provider-breakers.json",
  "provider-telemetry.json", "hoxi.db", "runner.db", "opencode.db",
];

const HOXI_EXTRA_KEY_EXTS = [".p8", ".jks", ".keystore", ".kdbx", ".ppk", ".asc", ".gpg"];

export function stripWorktreePrefix(slash) {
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

function isLexicalUserHomeHoxi(slash) {
  for (const rootPrefix of ["/private/var/root/.hoxi", "/var/root/.hoxi", "/root/.hoxi"]) {
    if (pathMatchesRootSlash(slash, rootPrefix)) return true;
  }
  const parts = slash.replace(/^\/+/, "").split("/");
  if (slash.startsWith("/")) {
    if (parts.length >= 3 && (parts[0] === "users" || parts[0] === "home") && parts[1] && parts[1] !== ".." && parts[2] === ".hoxi") {
      return true;
    }
    if (parts.length >= 4 && parts[0] === "private" && (parts[1] === "users" || parts[1] === "home") && parts[2] && parts[2] !== ".." && parts[3] === ".hoxi") {
      return true;
    }
  } else if (parts.length >= 4 && parts[0].length === 2 && parts[0][1] === ":" && parts[1] === "users" && parts[2] && parts[2] !== ".." && parts[3] === ".hoxi") {
    return true;
  }
  return false;
}

export function isGlobalHoxiHomePath(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed) return false;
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

// Reports whether rawPath points to an ordinary project-local runtime/scratch
// artifact inside <project>/.hoxi/ (e.g. .hoxi/homepage-preview.png,
// .hoxi/alerts-smoke/smoke.mjs, ../vpsqc/.hoxi/vue-tsc.log, or
// $PWD/.hoxi/automation-pg.XXXXXX).
export function isProjectHoxiScratchPath(rawPath) {
  const trimmed = String(rawPath || "").trim();
  if (!trimmed || /[\x00\r\n]/.test(trimmed)) return false;
  if (isGlobalHoxiHomePath(trimmed)) return false;
  const rawSlash = trimmed.replaceAll("\\", "/").toLowerCase();
  let slash = stripWorktreePrefix(rawSlash);
  if (slash !== rawSlash) {
    if (slash === ".." || slash.startsWith("../")) return false;
    let wtParent = rawSlash.slice(0, rawSlash.length - slash.length);
    const idx = wtParent.lastIndexOf("/.hoxi/worktrees/");
    if (idx >= 0) wtParent = wtParent.slice(0, idx);
    else if (wtParent.startsWith(".hoxi/worktrees/")) wtParent = "";
    if (wtParent) {
      const wtParentSlash = `/${wtParent.replace(/^\/+/, "")}/`;
      if (SENSITIVE_PATH_PREFIXES.some((sp) => wtParentSlash.startsWith(sp))) return false;
      if (SENSITIVE_PATH_FRAGMENTS.some((frag) => wtParentSlash.includes(frag))) return false;
      if (wtParent.replace(/^\/+|\/+$/g, "").split("/").some((seg) => PROTECTED_PATH_SEGMENTS.has(seg))) return false;
    }
  }
  slash = slash.replace(/\/+$/, "");
  if (!slash) return false;
  const isAbs = slash.startsWith("/");
  const parts = slash.replace(/^\/+/, "").split("/");
  let hoxiIdx = -1;
  for (let i = 0; i < parts.length; i++) {
    if (parts[i] === ".hoxi") {
      if (hoxiIdx >= 0) return false;
      hoxiIdx = i;
    }
  }
  if (hoxiIdx < 0) return false;
  const prefix = parts.slice(0, hoxiIdx);
  const suffix = parts.slice(hoxiIdx + 1);
  if (suffix.length === 0) return false;
  if (isAbs && prefix.length === 0) return false;

  let hasParentTraversal = false;
  for (let i = 0; i < prefix.length; i++) {
    const seg = prefix[i];
    if (!seg || seg === ".") continue;
    if (seg === "..") {
      hasParentTraversal = true;
      continue;
    }
    if (i === 0 && (seg === "$pwd" || seg === "${pwd}")) continue;
    if (seg === "~" || seg.startsWith("~") || /[*?[\]{}`$]/.test(seg)) return false;
    if (PROTECTED_PATH_SEGMENTS.has(seg)) return false;
  }
  if (hasParentTraversal) {
    if (prefix.length === 0) return false;
    const last = prefix[prefix.length - 1];
    if (!last || last === "." || last === ".." || last.includes("$")) return false;
    const homeBase = hoxiHomeParentBase();
    if (homeBase && last === homeBase) return false;
  }
  const prefixSlash = `/${prefix.join("/")}/`;
  if (isAbs && SENSITIVE_PATH_PREFIXES.some((sp) => prefixSlash.startsWith(sp))) return false;
  if (SENSITIVE_WINDOWS_SYSTEM_PATH_RE.test(`${prefix.join("/")}/`) || prefixSlash.includes(SENSITIVE_WINDOWS_STARTUP_FRAGMENT)) {
    return false;
  }
  if (SENSITIVE_PATH_FRAGMENTS.some((frag) => frag !== "/.hoxi/" && prefixSlash.includes(frag))) return false;

  const first = suffix[0];
  if (HOXI_RESERVED_SUBDIRS.has(first) || isHoxiProtectedStateFilename(first)) return false;
  for (const seg of suffix) {
    if (!seg || seg === "." || seg === ".." || /[*?[\]{}$`]/.test(seg)) return false;
    if (PROTECTED_PATH_SEGMENTS.has(seg) || seg === "hooks" || seg === "hooks.json" || seg === "hoxi.json") return false;
    if (SENSITIVE_BASENAMES.has(seg) || SENSITIVE_ENV_BASENAME_RE.test(seg) || SENSITIVE_KEY_BASENAME_RE.test(seg) || hasExtraKeyExt(seg)) {
      return false;
    }
  }
  const suffixSlash = `/${suffix.join("/")}/`;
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
