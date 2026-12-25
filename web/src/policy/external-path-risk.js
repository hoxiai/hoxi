// Path, secret, and session-record risk helpers shared by permission-policy.js
// and OpenCode tool wrappers. Mirrors internal/runner/external_path_risk.go and
// the path predicates in internal/runner/approval_decision.go.
import { unwrapCommandPrefixes } from "./command-wrappers.js";
import { cleanPolicyPath } from "./policy-paths.js";
import {
  PROTECTED_PATH_SEGMENTS,
  SENSITIVE_BASENAMES,
  SENSITIVE_ENV_BASENAME_RE,
  SENSITIVE_KEY_BASENAME_RE,
  SENSITIVE_PATH_FRAGMENTS,
  SENSITIVE_PATH_PREFIXES,
  SENSITIVE_WINDOWS_STARTUP_FRAGMENT,
  SENSITIVE_WINDOWS_SYSTEM_PATH_RE,
  isGlobalClaudeHomePath,
  isGlobalHoxiHomePath,
  isProjectClaudeConfigReadPath,
  isProjectHoxiBareDir,
  isProjectHoxiDocReadPath,
  isProjectHoxiMemorySessionReadPath,
  isProjectHoxiScratchConstPath,
  isProjectHoxiScratchPath,
  isProjectHoxiScratchReadPath,
  stripWorktreePrefix,
} from "./hoxi-path-risk.js";

export {
  isGlobalClaudeHomePath,
  isGlobalHoxiHomePath,
  isProjectClaudeConfigReadPath,
  isProjectHoxiBareDir,
  isProjectHoxiDocReadPath,
  isProjectHoxiMemorySessionReadPath,
  isProjectHoxiScratchConstPath,
  isProjectHoxiScratchPath,
  isProjectHoxiScratchReadPath,
  stripWorktreePrefix,
};

export const READ_PERMISSIONS = new Set(["read", "glob", "grep", "list", "lsp", "todoread"]);

export const EDIT_PERMISSIONS = new Set([
  "edit", "write", "patch", "multiedit", "multi_edit", "apply_patch", "notebookedit", "notebook_edit",
  "write_to_file", "write_file", "create_file", "edit_file", "replace", "replace_file_content",
  "multi_replace_file_content", "sed_file",
]);

const CLAUDE_SKILL_CREDENTIAL_NAMES = new Set(["auth.json", "credentials.json", "token.json", "tokens.json", "secrets.json", "oauth.json"]);
const CLAUDE_SKILL_SHELL_READ_TOOLS = new Set(["cat", "head", "tail", "grep", "rg", "sed", "awk", "jq", "diff", "cmp", "stat", "file", "ls", "find", "wc", "nl", "cut"]);
const CLAUDE_SKILL_READ_TOOL_DIRS = new Set(["/usr/local/go/bin", "/usr/local/bin", "/opt/homebrew/bin", "/usr/bin", "/bin", "/usr/sbin", "/sbin"]);

function hasPathSubpath(slash, rel) {
  return slash === rel || slash.startsWith(`${rel}/`) || slash.endsWith(`/${rel}`) || slash.includes(`/${rel}/`);
}

export function isRoutineHoxiSubpath(slash) {
  return (
    hasPathSubpath(slash, ".hoxi/skills") ||
    hasPathSubpath(slash, ".agents/skills") ||
    hasPathSubpath(slash, ".hoxi/attachments") ||
    hasPathSubpath(slash, ".hoxi/work/packages") ||
    hasPathSubpath(slash, ".hoxi/work/runtimes")
  );
}

// This port is lexical; Go additionally resolves links and checks the concrete
// destination stays inside the installed skill root. A wildcard is range-only.
export function isClaudeSkillReadPath(rawPath, directoryScope = false) {
  if (typeof rawPath !== "string") return false;
  const slash = rawPath.trim().replaceAll("\\", "/");
  if (claudeSkillPathHasAmbiguousInput(rawPath) || !slash || /[\0\r\n$`]/.test(slash) || (!slash.startsWith("/") && !/^[a-z]:\//i.test(slash))) return false;
  const parts = slash.replace(/\/+$/, "").split("/").filter((p) => p !== "" && p !== ".");
  if (parts.includes("..")) return false;
  if (directoryScope && ["*", "**"].includes(parts[parts.length - 1])) parts.pop();
  if (parts.some((p) => /[*?\[\]]/.test(p))) return false;
  const lower = parts.map((p) => p.toLowerCase());
  const index = lower.findIndex((p, i) => p === ".claude" && lower[i + 1] === "skills");
  if (index < 0) return false;
  const parent = (slash.startsWith("/") ? "/" : "") + parts.slice(0, index).join("/");
  if (isProtectedPath(parent) || isSensitiveExternalPath(parent) || lower.slice(0, index).some((p) => PROTECTED_PATH_SEGMENTS.has(p))) return false;
  const parentSlash = "/" + parent.toLowerCase().replace(/^\/+/, "") + "/";
  if (SENSITIVE_PATH_FRAGMENTS.some((p) => parentSlash.includes(p)) || SENSITIVE_PATH_PREFIXES.some((p) => parentSlash.startsWith(p))) return false;
  const suffix = lower.slice(index + 2);
  if (suffix.some((p) => PROTECTED_PATH_SEGMENTS.has(p) || SENSITIVE_BASENAMES.has(p) || CLAUDE_SKILL_CREDENTIAL_NAMES.has(p) || SENSITIVE_ENV_BASENAME_RE.test(p) ||
    /(?:\.(?:key|pem|p12|pfx|jks|keystore|ppk|asc|gpg)|^id_[a-z0-9_.-]+)$/i.test(p))) return false;
  if (SENSITIVE_PATH_FRAGMENTS.some((p) => ("/" + suffix.join("/") + "/").includes(p)) || isProtectedPath(suffix.join("/"))) return false;
  return true;
}

// A bare external_directory request grants scope only; write/execute requests
// still pass their own tool gate, and cannot claim the read-only exemption here.
export function isClaudeSkillReadRequest(input, target) {
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  let tool = [meta.tool, input?.tool?.name].find((v) => typeof v === "string" && v.trim()) || "";
  if (!tool && perm === "tool") tool = input?.patterns?.[0] || "";
  tool = String(tool).trim().toLowerCase();
  if (meta.destructive === true || typeof meta.command === "string" || typeof meta.cmd === "string" || Array.isArray(meta.commands) ||
    OWN_SESSION_EDIT_TOOLS.has(perm) || OWN_SESSION_EDIT_TOOLS.has(tool)) return false;
  const readTool = READ_PERMISSIONS.has(tool) || OWN_SESSION_READ_TOOLS.has(tool);
  if (perm === "external_directory") return (!tool || readTool) && isClaudeSkillReadPath(target, true);
  return (READ_PERMISSIONS.has(perm) || (perm === "tool" && readTool)) && isClaudeSkillReadPath(target);
}

export function hasUnsafeClaudeSkillShellAccess(command, splitCommandChain, shellWords) {
  const keywords = new Set(["while", "until", "do", "done", "if", "then", "else", "elif", "fi", "!"]);
  const isSkillPath = (arg) => (arg.startsWith("/") || arg.startsWith("~/") || /^[a-z]:[\\/]/i.test(arg)) &&
    (arg.replaceAll("\\", "/").toLowerCase() + "/").includes("/.claude/skills/");
  for (const segment of splitCommandChain(command)) {
    let words = shellWords(segment);
    while (words.length && (keywords.has(words[0]) || /^[A-Za-z_][A-Za-z0-9_]*=/.test(words[0]))) words = words.slice(1);
    const parsed = unwrapCommandPrefixes(words);
    if (!parsed || parsed.lookupOnly || !parsed.words.length) continue;
    words = parsed.words;
    const base = words[0].slice(words[0].lastIndexOf("/") + 1);
    if (isSkillPath(words[0])) return true;
    const readTool = CLAUDE_SKILL_SHELL_READ_TOOLS.has(base) &&
      (!words[0].includes("/") || CLAUDE_SKILL_READ_TOOL_DIRS.has(words[0].slice(0, words[0].lastIndexOf("/"))));
    for (let arg of words.slice(1)) {
      if (arg.startsWith("-") && arg.includes("=")) arg = arg.slice(arg.indexOf("=") + 1);
      if (isSkillPath(arg) && (!readTool || !isClaudeSkillReadPath(arg))) return true;
    }
  }
  return false;
}

export function claudeSkillPathHasAmbiguousInput(raw) {
  if (typeof raw !== "string" || !("/" + raw.replaceAll("\\", "/").toLowerCase() + "/").includes("/.claude/skills/")) return false;
  const wrongSeparator = raw.includes("\\") && !/^[a-z]:[\\/]/i.test(raw) && !raw.startsWith("\\\\");
  return raw !== raw.trim() || wrongSeparator;
}

export function hasNonCanonicalClaudeSkillPath(input) {
  return hasAmbiguousPermissionPathInput(input, claudeSkillPathHasAmbiguousInput);
}

export function hasAmbiguousPermissionPathInput(input, invalidPath) {
  const check = (v) => {
    if (typeof v === "string") return invalidPath(v);
    if (Array.isArray(v)) return v.some(check);
    if (v && typeof v === "object") return ["movePath", ...TOOL_ARG_PATH_KEYS].some((key) => check(v[key]));
    return false;
  };
  const perm = String(input?.permission || input?.type || "").toLowerCase(), meta = input?.metadata || {};
  if (["read", "external_directory"].includes(perm) && [input?.patterns, input?.pattern, input?.always].some(check)) return true;
  if (["filepath", "filePath", "path", "target", "parentDir", "dir", "directories", "files"].some((key) => check(meta[key]))) return true;
  let args = meta.args;
  if (typeof args === "string") { try { args = JSON.parse(args); } catch {} }
  if (args && typeof args === "object" && !Array.isArray(args) && isEditSnippetTargetKey(permissionToolNameForArgs(input), args)) {
    return ["movePath", ...TOOL_ARG_PATH_KEYS]
      .filter((key) => key.toLowerCase() !== "target")
      .some((key) => check(args[key]));
  }
  return check(args);
}

// Node-side explanation can use its trusted process environment, never request
// metadata. Without it (e.g. a browser) stay conservative. Go is authoritative
// and additionally verifies the real root and target, including symlinks.
export function isAttributionPreferenceTarget(raw) {
  const env = globalThis.process?.env;
  const userHome = env?.HOME?.trim() || env?.USERPROFILE?.trim();
  if (!env || (!env.HOXI_HOME?.trim() && !userHome)) return false;
  const home = env.HOXI_HOME?.trim() || userHome.replace(/[\\/]+$/, "") + "/.hoxi";
  const root = home.replaceAll("\\", "/").replace(/\/+$/, "");
  if ((!root.startsWith("/") && !/^[a-z]:\//i.test(root)) || typeof raw !== "string") return false;
  const actual = raw.trim().replaceAll("\\", "/");
  const expected = root + "/git-attribution.json";
  return env?.OS === "Windows_NT" ? actual.toLowerCase() === expected.toLowerCase() : actual === expected;
}

export function isAttributionPreferenceReadPath(raw) {
  if (!isAttributionPreferenceTarget(raw) || raw !== raw.trim() || /[\0\r\n\t$`*?\[\]{}]/.test(raw)) return false;
  if (raw.includes("\\") && !/^[a-z]:[\\/]/i.test(raw) && !raw.startsWith("\\\\")) return false;
  const slash = raw.replaceAll("\\", "/");
  if (!slash.startsWith("/") && !/^[a-z]:\//i.test(slash)) return false;
  const parts = slash.split("/");
  if (parts.includes(".") || parts.includes("..")) return false;
  const root = parts.slice(0, -1).join("/").toLowerCase();
  if (parts.slice(0, -1).some((p) => p.toLowerCase() !== ".hoxi" && PROTECTED_PATH_SEGMENTS.has(p.toLowerCase()))) return false;
  const rootSlash = "/" + root.replace(/^\/+/, "") + "/";
  return !SENSITIVE_PATH_PREFIXES.some((p) => rootSlash.startsWith(p)) &&
    !SENSITIVE_PATH_FRAGMENTS.some((p) => p !== "/.hoxi/" && rootSlash.includes(p));
}

export function isAttributionPreferenceReadRequest(input, target) {
  if (!isAttributionPreferenceReadPath(target) || hasAmbiguousPermissionPathInput(input, (p) =>
    p !== "" && !isAttributionPreferenceReadPath(p))) return false;
  const meta = input?.metadata || {}, perm = String(input?.permission || input?.type || "").toLowerCase();
  let tool = [meta.tool, input?.tool?.name].find((v) => typeof v === "string" && v.trim()) || "";
  if (!tool && perm === "tool") tool = input?.patterns?.[0] || "";
  tool = String(tool).trim().toLowerCase();
  if (meta.destructive === true || typeof meta.command === "string" || typeof meta.cmd === "string" || Array.isArray(meta.commands) ||
    OWN_SESSION_EDIT_TOOLS.has(perm) || OWN_SESSION_EDIT_TOOLS.has(tool)) return false;
  const readTool = READ_PERMISSIONS.has(tool) || OWN_SESSION_READ_TOOLS.has(tool);
  if (tool && !readTool) return false;
  return perm === "external_directory" ? readTool : READ_PERMISSIONS.has(perm) || (perm === "tool" && readTool);
}

// Reading these can expose credentials; mirrors isSecretFilePath in
// internal/runner/external_path_risk.go and OpenCode's own `*.env` read rule.
export function isSecretPath(rawPath) {
  if (typeof rawPath !== "string") return false;
  if (isAttributionPreferenceTarget(rawPath)) return true;
  if (isClaudeSkillReadPath(rawPath)) return false;
  const rawSlash = rawPath.trim().replaceAll("\\", "/").toLowerCase().replace(/\/+$/, "");
  const slash = stripWorktreePrefix(rawSlash).replace(/\/+$/, "");
  if (!slash) return false;
  const base = slash.slice(slash.lastIndexOf("/") + 1);
  if (SENSITIVE_BASENAMES.has(base) || SENSITIVE_ENV_BASENAME_RE.test(base) || SENSITIVE_KEY_BASENAME_RE.test(base)) return true;
  if (
    isRoutineHoxiSubpath(slash) ||
    isProjectHoxiScratchPath(rawPath) ||
    isProjectHoxiBareDir(rawPath) ||
    isProjectHoxiScratchReadPath(rawPath) ||
    isProjectHoxiMemorySessionReadPath(rawPath) ||
    isProjectHoxiDocReadPath(rawPath) ||
    isProjectClaudeConfigReadPath(rawPath)
  ) {
    return false;
  }
  const normalized = slash.replace(/^\/+/, "");
  return SENSITIVE_PATH_FRAGMENTS.some((p) => `/${normalized}/`.includes(p));
}

export function isSensitiveExternalPath(rawPath) {
  return isSensitiveExternalPathWith(rawPath, true);
}

export function isSensitiveExternalReadPath(rawPath) {
  return isSensitiveExternalPathWith(rawPath, false);
}

function isSensitiveExternalPathWith(rawPath, checkProtected) {
  if (typeof rawPath !== "string") return false;
  if (isAttributionPreferenceTarget(rawPath)) return true;
  if (!checkProtected && isClaudeSkillReadPath(rawPath)) return false;
  const trimmed = rawPath.trim();
  if (!trimmed) return false;
  const candidates = [trimmed];
  const stripped = trimmed.replace(/\/?\*+$/, "");
  if (stripped && stripped !== trimmed) candidates.push(stripped);
  for (const cand of candidates) {
    const rawSlash = cand.replaceAll("\\", "/").toLowerCase().replace(/\/+$/, "");
    const slash = stripWorktreePrefix(rawSlash).replace(/\/+$/, "") || "/";
    const slashDir = slash === "/" ? "/" : `${slash}/`;
    const base = slash.slice(slash.lastIndexOf("/") + 1);
    if (SENSITIVE_BASENAMES.has(base) || SENSITIVE_ENV_BASENAME_RE.test(base) || SENSITIVE_KEY_BASENAME_RE.test(base)) return true;
    if (isRoutineHoxiSubpath(slash) || isProjectHoxiScratchPath(cand)) continue;
    if (!checkProtected && (isProjectHoxiBareDir(cand) || isProjectHoxiScratchReadPath(cand) || isProjectHoxiMemorySessionReadPath(cand) || isProjectHoxiDocReadPath(cand) || isProjectClaudeConfigReadPath(cand))) {
      continue;
    }
    if (checkProtected && isProtectedPath(cand)) return true;
    if (SENSITIVE_PATH_PREFIXES.some((p) => slashDir.startsWith(p))) return true;
    if (SENSITIVE_WINDOWS_SYSTEM_PATH_RE.test(slashDir) || slashDir.includes(SENSITIVE_WINDOWS_STARTUP_FRAGMENT)) return true;
    const normalizedDir = `/${slashDir.replace(/^\/+/, "")}`;
    if (SENSITIVE_PATH_FRAGMENTS.some((p) => normalizedDir.includes(p))) return true;
  }
  return false;
}

export function isProtectedPath(rawPath) {
  if (typeof rawPath !== "string" || !rawPath.trim()) return false;
  if (isGlobalHoxiHomePath(rawPath)) return true;
  const rawSlash = rawPath.trim().replaceAll("\\", "/").toLowerCase();
  const cleaned = /[$`*]/.test(rawSlash) ? rawSlash : cleanPolicyPath(rawSlash);
  const slash = stripWorktreePrefix(cleaned);
  if (!slash) return false;
  const hasSubstTraversal = rawSlash.includes("..") && (rawSlash.includes("$(") || rawSlash.includes("_dirname_") || rawSlash.includes("_hoxi_dirname_"));
  if (!hasSubstTraversal && hasPathSubpath(slash, ".hoxi/attachments")) {
    return false;
  }
  if (isProjectHoxiScratchPath(rawPath)) return false;
  if (
    slash === "hoxi.json" ||
    slash.endsWith("/hoxi.json") ||
    slash === ".vscode/settings.json" ||
    slash.endsWith("/.vscode/settings.json") ||
    slash === ".gemini/settings.json" ||
    slash.endsWith("/.gemini/settings.json") ||
    slash === ".gemini/config/hooks.json" ||
    slash.endsWith("/.gemini/config/hooks.json")
  ) {
    return true;
  }
  const parts = slash.split("/").filter(Boolean);
  return parts.some((p) => PROTECTED_PATH_SEGMENTS.has(p));
}

export function isProtectedShellReadPath(rawPath) {
  if (typeof rawPath !== "string" || !rawPath.trim()) return false;
  if (isClaudeSkillReadPath(rawPath)) return false;
  const slash = stripWorktreePrefix(rawPath.trim().replaceAll("\\", "/").toLowerCase());
  if (
    isRoutineHoxiSubpath(slash) ||
    isProjectHoxiScratchPath(rawPath) ||
    isProjectHoxiBareDir(rawPath) ||
    isProjectHoxiScratchReadPath(rawPath) ||
    isProjectHoxiMemorySessionReadPath(rawPath) ||
    isProjectHoxiDocReadPath(rawPath) ||
    isProjectClaudeConfigReadPath(rawPath)
  ) {
    return false;
  }
  return isProtectedPath(rawPath);
}

const TOOL_ARG_PATH_KEYS = [
  "Path", "AbsolutePath", "absolute_path", "TargetFile", "target_file", "file_path", "filePath",
  "filepath", "File", "file", "path", "paths", "pathPrefix", "outputPath", "inputPaths", "target", "DirectoryPath", "directory_path",
  "dir_path", "dirPath", "SearchPath", "search_path", "SearchDirectory", "search_directory",
  "Directory", "directory", "NotebookPath", "notebook_path",
];

function toolArgsObject(rawArgs) {
  if (typeof rawArgs === "string" && rawArgs.trim().startsWith("{")) {
    try {
      return JSON.parse(rawArgs);
    } catch {
      return null;
    }
  }
  return rawArgs && typeof rawArgs === "object" ? rawArgs : null;
}

const MAX_SELECTOR_BRACE_DEPTH = 6;
const MAX_SELECTOR_BRACE_CANDIDATES = 64;

function isRiskySearchSelectorAtom(p) {
  return (
    p.startsWith("/") ||
    p.startsWith("~") ||
    p[1] === ":" ||
    `/${p}/`.includes("/../") ||
    isSecretPath(p) ||
    isSensitiveExternalReadPath(p)
  );
}

function expandSelectorBraces(p, depth) {
  if (!p.includes("{") && !p.includes("}")) return [p];
  if (depth >= MAX_SELECTOR_BRACE_DEPTH) return null;
  const openIdx = p.indexOf("{");
  if (openIdx === -1) return null;
  if (p.slice(0, openIdx).includes("}")) return null;
  let closeIdx = -1;
  let nesting = 0;
  const parts = [];
  let partStart = openIdx + 1;
  for (let i = openIdx; i < p.length; i++) {
    const ch = p[i];
    if (ch === "{") {
      nesting++;
    } else if (ch === "}") {
      nesting--;
      if (nesting === 0) {
        parts.push(p.slice(partStart, i));
        closeIdx = i;
        break;
      }
    } else if (ch === "," && nesting === 1) {
      parts.push(p.slice(partStart, i));
      partStart = i + 1;
    }
  }
  if (closeIdx === -1) return null;
  if (p.slice(openIdx + 1, closeIdx).includes("..")) return null;
  const prefix = p.slice(0, openIdx);
  const suffix = p.slice(closeIdx + 1);
  const out = [];
  for (const part of parts) {
    const expandedPart = expandSelectorBraces(part, depth + 1);
    if (!expandedPart) return null;
    for (const ep of expandedPart) {
      if (isRiskySearchSelectorAtom(ep.trim())) return null;
      const rest = expandSelectorBraces(`${prefix}${ep}${suffix}`, depth + 1);
      if (!rest || out.length + rest.length > MAX_SELECTOR_BRACE_CANDIDATES) return null;
      out.push(...rest);
    }
  }
  return out;
}

function isRiskySearchSelectorPattern(p) {
  if (!p.includes("{") && !p.includes("}")) return isRiskySearchSelectorAtom(p);
  const candidates = expandSelectorBraces(p, 0);
  if (!candidates) return true;
  return candidates.some((cand) => isRiskySearchSelectorAtom(cand.trim()));
}

export function hasRiskySearchSelector(tool, rawArgs) {
  const args = toolArgsObject(rawArgs);
  if (!args) return false;
  const normTool = String(tool || "").trim().toLowerCase();
  const checkPattern = normTool !== "grep" && normTool !== "search_file_content";
  for (const [key, rawVal] of Object.entries(args)) {
    const lk = String(key || "").trim().toLowerCase();
    if (lk !== "glob" && lk !== "include" && !(checkPattern && lk === "pattern")) continue;
    for (const value of Array.isArray(rawVal) ? rawVal : [rawVal]) {
      if (typeof value !== "string") continue;
      let p = value.trim();
      if (p.startsWith('"') && p.endsWith('"')) {
        try { p = JSON.parse(p).trim(); } catch { return true; }
      }
      p = p.replaceAll("\\", "/");
      if (isRiskySearchSelectorPattern(p)) return true;
    }
  }
  return false;
}

const TOOL_ARG_PATH_KEYS_LOWER = new Set(TOOL_ARG_PATH_KEYS.map((k) => k.trim().toLowerCase()));

export function permissionToolNameForArgs(input) {
  const meta = input?.metadata || {};
  const metaTool = typeof meta.tool === "string" ? meta.tool.trim().toLowerCase() : "";
  if (metaTool) return metaTool;
  const objTool = typeof input?.tool?.name === "string" ? input.tool.name.trim().toLowerCase() : "";
  if (objTool) return objTool;
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  if (perm === "tool") {
    const firstPat = Array.isArray(input?.patterns) && typeof input.patterns[0] === "string" ? input.patterns[0] : input?.pattern;
    return String(firstPat || "").trim().toLowerCase();
  }
  return perm;
}

function isEditSnippetTargetKey(tool, obj) {
  if (String(tool || "").trim().toLowerCase() !== "edit_file" || !obj || typeof obj !== "object" || Array.isArray(obj)) {
    return false;
  }
  let hasPath = false;
  let hasReplacement = false;
  let targetKeys = 0;
  let targetIsString = false;
  for (const [key, val] of Object.entries(obj)) {
    const lk = String(key || "").trim().toLowerCase();
    if (lk === "target") {
      targetKeys++;
      targetIsString = typeof val === "string";
    } else if (lk === "replacement") {
      hasReplacement = true;
    } else if (TOOL_ARG_PATH_KEYS_LOWER.has(lk)) {
      if ((typeof val === "string" && val.trim()) || (Array.isArray(val) && val.some((x) => typeof x === "string" && x.trim()))) {
        hasPath = true;
      }
    }
  }
  return hasPath && hasReplacement && targetKeys === 1 && targetIsString;
}

export function extractToolArgPaths(rawArgs, tool = "") {
  const obj = toolArgsObject(rawArgs);
  if (!obj) return [];
  const skipTarget = isEditSnippetTargetKey(tool, obj);
  const out = [];
  for (const [key, val] of Object.entries(obj)) {
    const lk = String(key || "").trim().toLowerCase();
    if (skipTarget && lk === "target") continue;
    if (!TOOL_ARG_PATH_KEYS_LOWER.has(lk)) continue;
    if (typeof val === "string" && val.trim()) {
      out.push(val.trim());
    } else if (Array.isArray(val)) {
      for (const item of val) {
        if (typeof item === "string" && item.trim()) {
          out.push(item.trim());
        }
      }
    }
  }
  return out;
}

export function externalDirectoryTargets(input) {
  const meta = input?.metadata || {};
  const out = [];
  for (const value of [
    ...(Array.isArray(input?.patterns) ? input.patterns : []),
    input?.pattern, ...(Array.isArray(input?.always) ? input.always : []),
    meta.filepath, meta.filePath, meta.path, meta.target, meta.parentDir, meta.dir,
    ...(Array.isArray(meta.directories) ? meta.directories : []),
    ...(Array.isArray(meta.files) ? meta.files.map((f) => f?.filePath || f?.filepath || f?.file || f?.path || "") : []),
    ...extractToolArgPaths(meta.args, permissionToolNameForArgs(input)),
  ]) {
    if (typeof value === "string" && value.trim()) out.push(value.trim());
  }
  return out;
}

// Reads of the requesting session's own ~/.hoxi/sessions/<id>/ record.
// Edits stay sensitive. No session id, another session, or ~/.hoxi itself
// stays sensitive. Both the Hoxi id and the runtime ExternalID match.
export const OWN_SESSION_READ_TOOLS = new Set([
  "read", "glob", "grep", "list", "lsp", "todoread", "hoxi_code_index",
  "code_search", "symbol_inspect", "impact_analysis",
  "ls", "notebookread", "notebook_read",
  "read_file", "read_many_files", "view_file", "view_file_outline", "view_code_item", "list_dir", "list_directory", "find_by_name", "grep_search",
  "search_file_content", "read_resource", "list_resources", "read_browser_page", "browser_get_dom",
  "browser_get_network_request", "browser_list_network_requests", "list_browser_pages",
  "capture_browser_console_logs", "capture_browser_screenshot", "list_permissions", "list_plugin_accounts",
  "search_marketplace", "command_status", "wait", "wait_5_seconds",
]);

export const OWN_SESSION_EDIT_TOOLS = new Set([
  ...EDIT_PERMISSIONS, "insert_edit_into_file", "str_replace_editor", "str_replace_based_edit_tool",
]);

export function isReadOnlyTaskStatusRequest(input) {
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  if (perm && perm !== "tool" && perm !== "manage_task" && perm !== "manage_subagents") return false;
  const meta = input?.metadata || {};
  const tool = [meta.tool, input?.tool?.name, perm, input?.patterns?.[0]]
    .map((v) => String(v || "").trim().toLowerCase())
    .find((v) => v === "manage_task" || v === "manage_subagents");
  if (!tool) return false;
  let argsObj = meta.args && typeof meta.args === "object" ? meta.args : null;
  if (!argsObj && typeof meta.args === "string" && meta.args.trim().startsWith("{")) {
    try { argsObj = JSON.parse(meta.args); } catch {}
  }
  let raw = String(meta.action ?? argsObj?.Action ?? argsObj?.action ?? "").trim();
  if (raw.length >= 2 && raw.startsWith('"') && raw.endsWith('"')) {
    try { raw = String(JSON.parse(raw)).trim(); } catch {}
  }
  const act = raw.toLowerCase();
  return tool === "manage_task" ? act === "status" || act === "list" : act === "list";
}

export function isOwnSessionRecordRead(input, rawPath) {
  if (!pathUnderOwnSession(rawPath, requestSessionIDs(input))) return false;
  const perm = String(input?.permission || input?.type || "").toLowerCase();
  const tool = String(input?.metadata?.tool || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "").trim().toLowerCase();
  if (OWN_SESSION_EDIT_TOOLS.has(perm) || OWN_SESSION_EDIT_TOOLS.has(tool)) return false;
  if (perm === "external_directory") return true;
  return perm === "read" || READ_PERMISSIONS.has(perm) || OWN_SESSION_READ_TOOLS.has(perm) || OWN_SESSION_READ_TOOLS.has(tool) || isReadOnlyTaskStatusRequest(input);
}

function requestSessionIDs(input) {
  const meta = input?.metadata || {};
  const ids = [];
  for (const v of [input?.sessionID, input?.externalID, meta.sessionID, meta.externalID, meta.externalId]) {
    const id = typeof v === "string" ? v.trim() : "";
    if (validSessionID(id) && !ids.includes(id)) ids.push(id);
  }
  return ids;
}

function validSessionID(id) {
  return id !== "" && id !== "." && id !== ".." && id.length <= 200 && !/[\\/:*?]/.test(id);
}

function pathUnderOwnSession(raw, ids) {
  return ids.length > 0 && sessionPathCandidates(raw).some((cand) => sessionPathMatches(cand, ids));
}

function sessionPathCandidates(raw) {
  if (typeof raw !== "string" || !raw.trim()) return [];
  const trimmed = raw.trim();
  const stripped = trimmed.replace(/\*+$/, "").replace(/\/+$/, "");
  return stripped && stripped !== trimmed ? [trimmed, stripped] : [trimmed];
}

function sessionPathMatches(raw, ids) {
  let slash = raw.trim().replaceAll("\\", "/");
  if (slash.startsWith("~/")) slash = `HOME/${slash.slice(2)}`;
  if (slash.includes("..")) return false;
  const parts = slash.split("/").filter((p) => p !== "" && p !== ".");
  for (let i = 0; i + 2 < parts.length; i++) {
    if (parts[i] === ".hoxi" && parts[i + 1] === "sessions" && ids.includes(parts[i + 2])) return true;
  }
  return false;
}

export function sensitiveOutsideOwnSession(input, paths, readOnly = false) {
  const isRisky = readOnly ? (p) => isSecretPath(p) || isSensitiveExternalReadPath(p) : (p) => isProtectedPath(p) || isSensitiveExternalPath(p);
  return paths.some((p) => isRisky(p) && !isOwnSessionRecordRead(input, p) && !isAttributionPreferenceReadRequest(input, p));
}

const HOXI_REDIRECT_WORD_RE = /^(?:\d*|&)>>?$/;
const HOXI_ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const HOXI_SHELL_KEYWORDS = new Set(["if", "then", "else", "elif", "fi", "do", "done", "for", "while", "until", "case", "esac", "in", "!", "{", "}"]);
const HOXI_WRITE_CMDS = new Set(["cp", "mv", "install", "ln", "rsync", "tee"]);

function isProtectedHoxiWriteCandidate(target) {
  if (!String(target || "").toLowerCase().includes(".hoxi")) return false;
  return isProtectedPath(target) && !isProjectHoxiScratchConstPath(target);
}

function extractAttachedOutRedirectTarget(word) {
  const idx = word.indexOf(">");
  if (idx === -1) return "";
  let i = idx + 1;
  if (i < word.length && word[i] === ">") i++;
  if (i >= word.length || word[i] === "&") return "";
  return word.slice(i);
}

export function hasProtectedHoxiShellWrite(command, splitCommandChain, shellWords, resolveCopyTargets = null) {
  if (typeof command !== "string" || !command.toLowerCase().includes(".hoxi")) return false;
  for (const seg of splitCommandChain(command)) {
    let words = shellWords(seg);
    while (words.length > 0 && HOXI_SHELL_KEYWORDS.has(words[0])) words = words.slice(1);
    for (let i = 0; i < words.length; i++) {
      const w = words[i];
      if ((HOXI_REDIRECT_WORD_RE.test(w) || w.endsWith(">")) && i + 1 < words.length) {
        if (isProtectedHoxiWriteCandidate(words[i + 1])) return true;
        i++;
        continue;
      }
      const target = extractAttachedOutRedirectTarget(w);
      if (target && isProtectedHoxiWriteCandidate(target)) return true;
    }
    while (words.length > 0 && HOXI_ENV_ASSIGN_RE.test(words[0])) words = words.slice(1);
    const unwrapped = unwrapCommandPrefixes(words);
    if (!unwrapped || unwrapped.lookupOnly || unwrapped.words.length === 0) continue;
    const cmdWords = unwrapped.words;
    const rawCmd = cmdWords[0].replaceAll("\\", "");
    const base = rawCmd.slice(rawCmd.lastIndexOf("/") + 1).toLowerCase();
    let isWriteCmd = HOXI_WRITE_CMDS.has(base);
    if (!isWriteCmd && base === "sed") {
      for (let i = 1; i < cmdWords.length; i++) {
        const a = cmdWords[i];
        if (a === "--") break;
        if (a === "--in-place" || a.startsWith("--in-place=") || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("i"))) {
          isWriteCmd = true;
          break;
        }
      }
    }
    if (isRecursiveBareHoxiTraversal(base, cmdWords.slice(1))) return true;
    if (!isWriteCmd) continue;
    let targets = cmdWords.slice(1);
    if ((base === "cp" || base === "rsync") && typeof resolveCopyTargets === "function") {
      const parsed = resolveCopyTargets(base, targets);
      if (parsed) targets = parsed;
    }
    for (const a of targets) {
      if (isProtectedHoxiWriteCandidate(a)) return true;
    }
  }
  return false;
}

const HOXI_RECURSIVE_READ_CMDS = new Set(["find", "fd", "rg", "ripgrep", "ag", "ack", "tree", "du", "tar", "zip"]);
function isRecursiveBareHoxiTraversal(base, args) {
  let recursive = HOXI_RECURSIVE_READ_CMDS.has(base);
  if (!recursive && (base === "grep" || base === "egrep" || base === "fgrep")) {
    for (const a of args) {
      if (a === "--") break;
      if (a === "--recursive" || a === "--dereference-recursive" || (a.startsWith("-") && !a.startsWith("--") && /[rR]/.test(a.slice(1)))) {
        recursive = true;
        break;
      }
    }
  } else if (!recursive && base === "ls") {
    for (const a of args) {
      if (a === "--") break;
      if (a === "--recursive" || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("R"))) {
        recursive = true;
        break;
      }
    }
  }
  return recursive && args.some((a) => isProjectHoxiBareDir(a));
}
