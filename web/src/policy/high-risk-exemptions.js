// JS mirror of internal/runner/shellpolicy/high_risk_exemptions.go.
// Pure lexical classifier aligned with Go via testdata/high-risk-exemptions.cases.json.
// Symlink resolution and final authorization always happen in the Go gate.
import { maskCommandDataArguments } from "./command-data-args.js";
import { unwrapCommandPrefixes } from "./command-wrappers.js";
import {
  EDIT_PERMISSIONS, OWN_SESSION_EDIT_TOOLS, OWN_SESSION_READ_TOOLS, READ_PERMISSIONS,
  externalDirectoryTargets, extractToolArgPaths, hasNonCanonicalClaudeSkillPath, hasProtectedHoxiShellWrite, hasRiskySearchSelector,
  hasUnsafeClaudeSkillShellAccess, isAttributionPreferenceReadRequest, isAttributionPreferenceTarget,
  isClaudeSkillReadPath, isClaudeSkillReadRequest, isOwnSessionRecordRead, isProjectClaudeConfigReadPath,
  isProjectHoxiBareDir, isProjectHoxiMemorySessionReadPath, isProjectHoxiScratchConstPath, isProjectHoxiScratchPath, isProjectHoxiScratchReadPath,
  isProtectedPath, isReadOnlyTaskStatusRequest, isRoutineHoxiSubpath, isSecretPath, isSensitiveExternalPath,
  isSensitiveExternalReadPath, permissionToolNameForArgs, stripWorktreePrefix,
} from "./external-path-risk.js";
import { classifyExecFlagOrEnvRisk } from "./exec-flag-risk.js";
import { hasProtectedGitOutput } from "./git-output.js";
import { BACKGROUND_CONTROL_PATTERN } from "./hoxi-path-risk.js";
import {
  ENVRC_FILE_PATTERN, ENV_FILE_PATTERN, KEY_FILE_PATTERN, commandCandidates,
  hasMutatingHoxiScheduleCommand, isDestructivePermissionRequest, normalizeAbsoluteTool,
  shellWords, splitCommandChain, splitCommandChainWithPipes, stripOpenCodeStopMarkerText, unwrapSandboxCommand,
} from "./permission-policy.js";
import { cleanPolicyPath, isWindowsDriveRoot, joinPolicyPath } from "./policy-paths.js";
import { stripNonShellQuotedHeredocs } from "./quoted-heredoc-syntax.js";
import { inlineScriptTool } from "./script-interpreter.js";
import { concretizeLiterals, eraseSubshells, findSubshellSpans, shellExpansionNames } from "./shell-constants.js";
import { destructiveScanForms, extractProcessSubstitutions, joinLineContinuations, shellCommandScanForms, stripLiteralHeredocs, stripSafeHeredocs } from "./shell-substitution.js";
import {
  assignsReferencedVar, isGlobCommandWord, isLocalOnlyGitWords,
  isSafeVarDirLiteralBinaryWord, isSubshellBoundary, splitTrustedCommandSegments,
} from "./trusted-case-split.js";
import { isSafeLiteralAssignedBinaryWord } from "./trusted-exec-helpers.js";
import { isCredentialEnvName, unattendedScriptCategoryWith } from "./unattended-policy.js";
import { INDIRECT_EXPANSION, parseUnattendedScript } from "./unattended-shell.js";

export const HIGH_RISK_EXEMPTIONS = [
  "env_secrets", "system_credentials", "credential_egress",
  "publish_deploy", "git_force_push", "privilege_system",
  "process_control", "destructive_delete", "dynamic_exec",
];

export const HIGH_RISK_EXEMPTION_SET = new Set(HIGH_RISK_EXEMPTIONS);

const EX_DESTRUCTIVE_DELETE_RE =
  /(?:^|[\s;&|()<>\x60'"=:\/{},$])(?:(?:rm|rmdir|unlink|shred|truncate|srm)(?:\.(?:exe|cmd|bat))?)(?:$|[\s;&|()<>\x60'"\\{},$])/i;
const EX_FIND_DELETE_RE = /\bfind\b[^\n;&|]*\s-delete\b/i;
const EX_FIND_EXEC_RE = /\bfind\b[^\n;&|]*\s-(?:exec\w*|ok\w*|fprint\w*|fls)\b/i;
const EX_GIT_DISCARD_RE =
  /\bgit\b[^\n;&|]*?\b(?:reset\b[^\n;&|]*\s--h(?:a\S*)?(?:[=\s]|$)|checkout\b[^\n;&|]*(?:\s--(?:\s|$)|\s-[a-zA-Z]*f[a-zA-Z]*(?:\s|$)|\s\.(?:[;&|]|\s|\/|$))|stash\s+(?:drop|clear)\b|switch\b[^\n;&|]*(?:\s-[a-zA-Z]*f[a-zA-Z]*(?:\s|$)|\s--f(?:o(?:r\S*)?)?(?:[=\s]|$)|\s--di(?:s(?:c\S*)?)?(?:[=\s]|$)))/;
const EX_GIT_FORCE_PUSH_RE =
  /\bgit\b[^\n;&|]*?\b(?:branch\b[^\n;&|]*(?:\s--(?:delete|force)(?:[=\s]|$)|\s-[a-zA-Z]*[dDf][a-zA-Z]*(?:\s|$))|worktree\s+(?:remove|prune)\b|push\b[^\n;&|]*(?:\s--f(?:o(?:r\S*)?)?(?:[=\s]|$)|\s--d(?:e(?:l\S*)?)?(?:[=\s]|$)|\s--mi\S*|\s--pru\S*|\s-[a-zA-Z]*[fd][a-zA-Z]*(?:\s|$)|\s\+\S|\s:\S))/;
const EX_GIT_CLEAN_RESTORE_RE = /\bgit\b[^\n;&|()]*?\b(?:clean\b[^\n;&|()]*\s-[a-zA-Z]*f[^\n;&|()]*|restore\b[^\n;&|()]*)/g;
const SAFE_GIT_RESTORE_STAGED_RE =
  /^git(?:\s+(?:-C\s+[^\s<>$`]+|--no-pager|--bare|--git-dir=[^\s<>$`]+|--work-tree=[^\s<>$`]+))*\s+restore((?:\s+(?:-[Sq]+|--staged|--quiet))+)(?:\s+--)?(?:\s+[^\s<>$`-][^\s<>$`]*)+(?:\s+(?:2?>\s*\/dev\/null|2>&1))*\s*$/;
const SAFE_GIT_RESTORE_HAS_STAGED_RE = /(?:\s-[qS]*S[qS]*|\s--staged)(?:\s|$)/;
const SAFE_GIT_CLEAN_DRY_RUN_RE =
  /^git(?:\s+(?:-C\s+[^\s<>$`]+|--no-pager))*\s+clean((?:\s+(?:-[fdxXnq]+|--force|--dry-run|--quiet))+)(?:\s+--)?(?:\s+[^\s<>$`-][^\s<>$`]*)*(?:\s+(?:2?>\s*\/dev\/null|2>&1))*\s*$/;
const SAFE_GIT_CLEAN_HAS_DRY_RUN_RE = /(?:\s-[fdxXnq]*n[fdxXnq]*|\s--dry-run)(?:\s|$)/;
const EX_PRIVILEGE_RE =
  /(?:^|[\s;&|()<>\x60'"=:\/{},$])(?:mkfs(?:\.[a-z0-9]+)?|(?:sudo|chmod|chown|dd|diskutil|reboot|shutdown)(?:\.(?:exe|cmd|bat))?)(?:$|[\s;&|()<>\x60'"\\{},$])/i;
const EX_SUDO_RE =
  /(?:^|[;&|(\n]|&&|\|\|)\s*(?:nohup\s+|time\s+|exec\s+|command\s+|env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)*\s+)*(?:sudo|su|doas)\b/i;
const EX_PROCESS_RE =
  /(?:^|[\s;&|()<>\x60'"=:\/{},$])killall(?:\.(?:exe|cmd|bat))?(?:$|[\s;&|()<>\x60'"\\{},$])|\bkill\s+(?:(?:(?:-0\s+)*(?:-(?:[1-9a-mo-rt-z][a-z0-9]*|[sn][a-z0-9]+|0[a-z0-9]+|-)\s+|-[sn]\s+(?:[1-9a-z][a-z0-9]*|0[a-z0-9]+)\s+))+[-?\d%]|(?:-[1-9]\d*|[1-9?%]|0(?:\s|$)))|\bpkill\b/i;
const EX_ENV_FILE_RE = new RegExp(ENV_FILE_PATTERN, "i");
const EX_DOTENV_GLOB_RE = /(?:^|[\s'"=(@<>:,/])[^\s;&|'"]*\*\.env(?:\.[A-Za-z0-9_.-]+)?(?:$|[\s;&|)'"*?])/gi;
const EX_SYSTEM_CRED_RE = new RegExp(
  [
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.(?:ssh|aws|gnupg|kube|azure|codex)(?:$|[\s;&|)'"/*?:,])`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?(?:\.config\/(?:gh|gcloud|opencode)|\.local\/share\/opencode)(?:\/|$|[\s;&|)'"*?])`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?library\/keychains(?:\/|$|[\s;&|)'"*?])`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:[^\s;&|]*\/)?\.(?:netrc|npmrc|pypirc|git-credentials|credentials\.json|claude\.json)(?:$|[\s;&|)'"*?])`,
    String.raw`\.claude\/\.credentials\.json`,
    String.raw`\.docker\/config\.json`,
    String.raw`(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.cargo\/credentials`,
    KEY_FILE_PATTERN,
    String.raw`\$\{?XDG_CONFIG_HOME\}?\/(?:gh|gcloud|opencode)(?:\/|$|[\s;&|)'"*?])`,
    String.raw`(?:google\/chrome|chromium|bravesoftware|microsoft(?:\\?\s|_)?edge|vivaldi|opera|arc\/user(?:\\?\s|_)?data|firefox|mozilla|library\/cookies|library\/safari)[^;&|\n]*?[\/\\](?:cookies(?:\.sqlite|\.binarycookies)?|login(?:\\?\s|_)data|web(?:\\?\s|_)data|logins\.json|key4\.db)(?:$|[\s'";&|)*?-])`,
  ].join("|"),
  "i",
);
const EX_EGRESS_RE =
  /(?:^|[;&|(\n'"`]|&&|\|\|)\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+|nohup\s+|time\s+|exec\s+|command\s+|env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)*\s+)*(?:\S*\/)?(?:curl|wget|http)\s+[^\n;&|]*?(?:authorization|bearer|x-api-key|\$\{?[A-Za-z_][A-Za-z0-9_]*(?:_KEY|_TOKEN|_SECRET)\b)/i;
const EX_PUBLISH_RE = new RegExp(
  [
    String.raw`\b(?:npm|pnpm|yarn|bun|cargo)\s+(?:-r\s+|--recursive\s+)?publish\b`,
    String.raw`\bgh\s+(?:release\s+create|pr\s+merge)\b`,
    String.raw`\btwine\s+upload\b`,
    String.raw`\bgem\s+push\b`,
    String.raw`\bdocker\s+(?:push|system\s+prune|rm|rmi)\b`,
    String.raw`\bterraform\s+(?:destroy|apply)\b`,
    String.raw`\bkubectl\s+(?:apply|delete)\b`,
    String.raw`\bhelm\s+(?:install|upgrade)\b`,
    String.raw`(?:\.\/)?scripts\/ai-release\.sh\b`,
  ].join("|"),
  "i",
);
const EX_PIPE_TO_SHELL_RE = /\b(curl|wget)\b[^\n|]*\|\s*(?:(?:sudo|su|doas|nohup|time|exec|command)\s+)*(?:sh|bash|zsh)\b/i;
const EX_DOWNLOADER_RE = /(?:^|[\s;&|(])(?:\S*\/)?(?:curl|wget)\b/i;
const EX_SHELL_SCRIPT_RUN_RE = /(?:^|[\s;&|(])(?:\S*\/)?(?:ba|z)?sh[ \t]+(?:-o[ \t]+\S+[ \t]+|-\S+[ \t]+)*["']?([^\s;&|()<>'"]+\.(?:sh|bash|zsh))/gi;
const EX_SSH_EXEC_OPT_RE = /(?:proxycommand|localcommand|permitlocalcommand|knownhostscommand)/i;
const EX_NON_EXEMPTABLE_RE = new RegExp(
  [
    String.raw`[>|]\s*(?:\/etc\/|(?:\~|\$HOME|\$\{HOME\})\/\.(?:zshrc|zshenv|zprofile|bashrc|bash_profile|profile|ssh\b|gnupg\b|netrc\b|npmrc\b))`,
    String.raw`(?:>>?|\b(?:cp|mv|install|ln|rsync|tee)\b[^\n;&|]*|\bsed\b[^\n;&|]*[ \t]-[a-z0-9]*i[^\n;&|]*)[ \t]*(?:[^\s;&|]*\/)?\.(?:git\/(?:hooks\/|config\b)|opencode\/|claude\/|agents\/|hoxi\/(?:skills|commands|agents|hooks|memory)\/|vscode\/settings\.json\b|gemini\/(?:settings|config\/hooks)\.json\b)`,
    String.raw`(?:>>?|\b(?:cp|mv|install|ln|rsync|tee)\b[^\n;&|]*|\bsed\b[^\n;&|]*[ \t]-[a-z0-9]*i[^\n;&|]*)[ \t]*(?:[^\s;&|]*\/)?hoxi\.json(?:$|[\s;&|)'"*?])`,
    ENVRC_FILE_PATTERN,
    BACKGROUND_CONTROL_PATTERN,
    String.raw`\.hoxi\/(?:models|media-roles|intake|collab(?:-(?:joined|ops))?|schedules|auth|tunnel(?:-dev)?|node-relay(?:-dev)?|cloudflared|pairing|relay-keys|work-apps|dataprofiles|approval-policy|hoxi)\.(?:json|db)`,
    String.raw`(?:^|[\s'"=(@<>:,])(?:~|\$HOME|\$\{HOME\})\/\.hoxi(?:\/[*?]|\/?(?:$|[\s;&|)'"]))`,
    String.raw`\/api\/hoxi\/(?:tools\/run|dataprofiles\b|intake\b|collab\b|ops\b|work\/joined-collabs\b|schedules\b|computer\/(?:action|grant|pause|stop))\b`,
    String.raw`(?:^|[\s;&|(])(?:export\s+|env(?:\s+-\S+)*\s+)?BASH_ENV=`,
  ].join("|"),
  "i",
);

const DEOB_RE = /[\\'"[\]]/g;
const ENV_ASSIGN_RE = /^[A-Za-z_][A-Za-z0-9_]*=/;
const SENSITIVE_ENV_BASE_RE =
  /^\.en(?:v(?:\.(?:local|prod(?:uction)?|dev(?:elopment)?|stag(?:e|ing)|test(?:ing)?|ci|preview|secret\w*|key\w*|private\w*|bak|backup)(?:\.local)?)?|\?|\*)$/i;
const SENSITIVE_KEY_BASE_RE = /\.(?:pem|key|p12|pfx)$/i;
const WIN_SYSTEM_RE = /^[a-z]:\/windows\/(?:$|system32\/|syswow64\/|sysnative\/)/i;
const WIN_STARTUP_FRAG = "/appdata/roaming/microsoft/windows/start menu/programs/startup/";

const DESTRUCTIVE_TARGET_TOOLS = new Set(["rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown", "mv", "cp"]);
const DYNAMIC_TARGET_DESTRUCTIVE_TOOLS = new Set(["rm", "rmdir", "unlink", "shred", "truncate", "srm", "chmod", "chown"]);
const SUDO_VALUE_FLAGS = new Set(["-u", "-g", "-C", "-h", "-p", "-r", "-t", "-T", "-U", "-D"]);
const NETWORK_TOOLS = new Set([
  "curl", "wget", "http", "https", "xh", "httpie", "nc", "ncat", "netcat", "socat",
  "telnet", "ssh", "scp", "sftp", "rsync", "ftp", "tftp", "openssl", "gh", "git", "aws", "gcloud", "az",
  "dig", "nslookup", "host", "ping", "mail", "sendmail",
]);
const SHELL_KEYWORDS = new Set(["if", "then", "else", "elif", "fi", "do", "done", "while", "until", "case", "esac", "!", "{", "}"]);
const SYSTEM_ROOT_PREFIXES = [
  "/etc/", "/private/etc/", "/root/", "/var/root/", "/private/var/root/",
  "/system/", "/usr/", "/bin/", "/sbin/",
  "/library/launchagents/", "/library/launchdaemons/", "/library/startupitems/",
];
const SYSTEM_CRED_FRAGMENTS = [
  "/.config/opencode/", "/.local/share/opencode/", "/.config/gh/", "/.config/gcloud/",
  "/.codex/", "/.ssh/", "/.aws/", "/.gnupg/", "/.kube/", "/.docker/", "/.azure/",
  "/library/keychains/",
];
const SYSTEM_CRED_BASENAMES = new Set([
  ".git-credentials", ".netrc", ".npmrc", ".pypirc", ".curlrc", ".wgetrc",
  "authorized_keys", "id_rsa", "id_ed25519", "id_ecdsa", "id_dsa",
  ".credentials.json", ".claude.json", "oauth_creds.json", "jetski-standalone-oauth-token",
]);
const SHELL_DOTFILES = new Set([
  ".zshrc", ".zshenv", ".zprofile", ".zlogin",
  ".bashrc", ".bash_profile", ".bash_login", ".profile",
  ".gitconfig", ".envrc",
]);
const NON_EXEMPTABLE_HOXI_FRAGMENTS = [
  "/.hoxi/", "/.config/hoxi/", "/.config/claude/",
  "/library/launchagents/", "/library/launchdaemons/", "/library/startupitems/",
];

function optsOutOfSandbox(command) {
  for (const raw of String(command || "").split(/\r?\n/)) {
    const line = raw.trim();
    if (!line) continue;
    if (line === "# hoxi:unsandboxed" || line.startsWith("# hoxi:unsandboxed ")) return true;
    if (line.startsWith("#")) continue;
    return false;
  }
  return false;
}

function hasDestructiveGitCleanOrRestore(blob) {
  for (const [m] of blob.matchAll(EX_GIT_CLEAN_RESTORE_RE)) {
    const r = SAFE_GIT_RESTORE_STAGED_RE.exec(m);
    if (r && SAFE_GIT_RESTORE_HAS_STAGED_RE.test(r[1])) continue;
    const c = SAFE_GIT_CLEAN_DRY_RUN_RE.exec(m);
    if (c && SAFE_GIT_CLEAN_HAS_DRY_RUN_RE.test(c[1])) continue;
    return true;
  }
  return false;
}

function hasDotEnvGlob(s) {
  for (const [m] of s.matchAll(EX_DOTENV_GLOB_RE)) {
    const lower = m.toLowerCase();
    if (lower.includes(".env.example") || lower.includes(".env.sample") || lower.includes(".env.template")) continue;
    return true;
  }
  return false;
}

function referencesCredentialEnvVar(s) {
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
      if (m && isCredentialEnvName(m[1])) return true;
      continue;
    }
    const m = /^([A-Za-z_][A-Za-z0-9_]*)/.exec(s.slice(i + 1));
    if (m && isCredentialEnvName(m[1])) return true;
  }
  return false;
}

function runsScriptNamedElsewhere(command) {
  for (const m of command.matchAll(EX_SHELL_SCRIPT_RUN_RE)) {
    const base = m[1].replace(/\\/g, "/").split("/").pop();
    if (base && command.split(base).length - 1 > 1) return true;
  }
  return false;
}

function hasBraceObfuscatedRisk(form) {
  const { segments } = splitCommandChainWithPipes(joinLineContinuations(form));
  for (const seg of segments) {
    const words = unquotedBraceTokens(seg);
    for (let idx = 0; idx < words.length; idx++) {
      const tok = words[idx];
      if (!tok.raw || !tok.hasUnquotedBrace || tok.raw.includes("$")) continue;
      if (tok.raw.startsWith("--exclude=") || tok.raw.startsWith("--exclude-dir=")) continue;
      const open = tok.raw.indexOf("{");
      const close = tok.raw.indexOf("}", open + 1);
      if (open < 0 || close < 0 || tok.raw.slice(open + 1, close).includes("{")) {
        if (idx === 0) return true;
        continue;
      }
      const inner = tok.raw.slice(open + 1, close);
      if (!inner.includes(",")) continue;
      const alts = inner.split(",");
      if (alts.length > 64) {
        if (idx === 0) return true;
        continue;
      }
      const prefix = tok.raw.slice(0, open);
      const suffix = tok.raw.slice(close + 1);
      for (const alt of alts) {
        const item = prefix + alt + suffix;
        if (idx === 0 && (EX_DESTRUCTIVE_DELETE_RE.test(item) || EX_PRIVILEGE_RE.test(item) || EX_SUDO_RE.test(item))) {
          return true;
        }
        const check = item.startsWith("-") && item.includes("=") ? item.slice(item.indexOf("=") + 1) : item;
        if (isSecretPath(check) || EX_SYSTEM_CRED_RE.test(check) || EX_ENV_FILE_RE.test(check)) {
          return true;
        }
      }
    }
  }
  return false;
}

function unquotedBraceTokens(seg) {
  const out = [];
  let cur = "", quote = "", inWord = false, hasBrace = false;
  const flush = () => {
    if (!inWord) return;
    if (!(out.length === 0 && (SHELL_KEYWORDS.has(cur) || ENV_ASSIGN_RE.test(cur)))) {
      out.push({ raw: cur, hasUnquotedBrace: hasBrace });
    }
    cur = "";
    inWord = false;
    hasBrace = false;
  };
  for (let i = 0; i < seg.length; i++) {
    const c = seg[i];
    if (quote === "'") {
      if (c === "'") quote = "";
      else { cur += c; inWord = true; }
      continue;
    }
    if (c === "\\" && i + 1 < seg.length) { cur += seg[++i]; inWord = true; continue; }
    if (quote === '"') {
      if (c === '"') quote = "";
      else { cur += c; inWord = true; }
      continue;
    }
    if (c === "'" || c === '"') { quote = c; inWord = true; continue; }
    if (c === " " || c === "\t" || c === "\n" || c === "\r") { flush(); continue; }
    if (c === "{" || c === "}") hasBrace = true;
    cur += c;
    inWord = true;
  }
  flush();
  return out;
}

function classifySecretReadPath(acc, rawPath) {
  const trimmed = String(rawPath || "").trim();
  const cand = trimmed.replace(/[/*]+$/, "") || trimmed;
  const slash = stripWorktreePrefix(cand.replace(/\\/g, "/").replace(/\/+$/, "").toLowerCase()).replace(/\/+$/, "");
  if (!slash) { acc.nonExemptable = true; return; }
  const slashDir = slash + "/";
  const normDir = "/" + slashDir.replace(/^\/+/, "");
  const base = slash.slice(slash.lastIndexOf("/") + 1);
  if (
    isAttributionPreferenceTarget(rawPath) ||
    SHELL_DOTFILES.has(base) ||
    /(?:^|\/)(?:hoxi\.json|\.vscode\/settings\.json|\.gemini\/(?:settings|config\/hooks)\.json)$/.test(slash) ||
    SYSTEM_ROOT_PREFIXES.some((p) => slashDir.startsWith(p)) ||
    WIN_SYSTEM_RE.test(slashDir) ||
    slashDir.includes(WIN_STARTUP_FRAG) ||
    NON_EXEMPTABLE_HOXI_FRAGMENTS.some((f) => normDir.includes(f) && !isRoutineHoxiSubpath(slash) && !(f === "/.hoxi/" && (isProjectHoxiScratchPath(rawPath) || isProjectHoxiBareDir(rawPath) || isProjectHoxiScratchReadPath(rawPath) || isProjectHoxiMemorySessionReadPath(rawPath)))) ||
    (normDir.includes("/.claude/") && base !== ".credentials.json" && !isClaudeSkillReadPath(rawPath, false) && !isProjectClaudeConfigReadPath(rawPath)) ||
    normDir.includes("/.git/") ||
    base === ".git"
  ) {
    acc.nonExemptable = true;
    return;
  }
  let matched = false;
  if (SENSITIVE_ENV_BASE_RE.test(base)) { acc.cats.add("env_secrets"); matched = true; }
  if (
    SYSTEM_CRED_BASENAMES.has(base) ||
    SENSITIVE_KEY_BASE_RE.test(base) ||
    slash.endsWith("/.cargo/credentials") ||
    SYSTEM_CRED_FRAGMENTS.some((f) => normDir.includes(f))
  ) {
    acc.cats.add("system_credentials");
    matched = true;
  }
  if (!matched) acc.nonExemptable = true;
}

function isRootOrHomeDestructiveTarget(tok) {
  const raw = String(tok || "").trim().replace(/\\/g, "/");
  const cleaned = raw.replace(/\/+$/, "");
  if (
    !cleaned ||
    cleaned === "/*" ||
    cleaned === "~" ||
    cleaned === "~/*" ||
    cleaned === "$HOME" ||
    cleaned === "${HOME}" ||
    cleaned === "$HOME/*" ||
    cleaned === "${HOME}/*" ||
    isWindowsDriveRoot(cleaned)
  ) {
    return true;
  }
  if (!/[$`*]/.test(raw) && raw.startsWith("/")) {
    const norm = cleanPolicyPath(raw);
    if (norm === "/" || isWindowsDriveRoot(norm)) return true;
  }
  return false;
}

function isNonExemptableDestructiveTarget(tok, cwd, allowScratchConst = false) {
  const check = (p) => {
    let raw = String(p || "").trim();
    if (!raw) return false;
    if (!/[$`*]/.test(raw)) raw = cleanPolicyPath(raw);
    const slash = raw.replace(/\\/g, "/").replace(/\/+$/, "").toLowerCase();
    if (!slash) return false;
    const stripped = stripWorktreePrefix(slash).replace(/\/+$/, "");
    const slashDir = stripped + "/";
    const normDir = "/" + slashDir.replace(/^\/+/, "");
    const base = stripped.slice(stripped.lastIndexOf("/") + 1);
    if (allowScratchConst && isProjectHoxiScratchConstPath(raw)) return false;
    if (isProtectedPath(raw) || SHELL_DOTFILES.has(base)) return true;
    if (SYSTEM_ROOT_PREFIXES.some((pre) => slashDir.startsWith(pre))) return true;
    if (WIN_SYSTEM_RE.test(slashDir) || slashDir.includes(WIN_STARTUP_FRAG)) return true;
    if (NON_EXEMPTABLE_HOXI_FRAGMENTS.some((f) => normDir.includes(f) && !isRoutineHoxiSubpath(stripped) && !(f === "/.hoxi/" && (isProjectHoxiScratchPath(raw) || (allowScratchConst && isProjectHoxiScratchConstPath(raw)))))) return true;
    return false;
  };
  if (check(tok)) return true;
  if (cwd && !tok.startsWith("/") && !tok.startsWith("~") && !/[$`]/.test(tok)) {
    if (check(joinPolicyPath(cwd, tok))) return true;
  }
  return false;
}

function classifyBashFormText(acc, form, isRaw, worktree = "") {
  const ef = classifyExecFlagOrEnvRisk(form, splitCommandChain, shellWords);
  if (ef.nonExemptable) acc.nonExemptable = true;
  if (ef.dynamicExec) acc.cats.add("dynamic_exec");
  if (ef.deleteFlag) {
    acc.cats.add("destructive_delete");
    if (ef.deleteTargets.some((tok) => isRootOrHomeDestructiveTarget(tok) || isNonExemptableDestructiveTarget(tok, worktree, false))) {
      acc.nonExemptable = true;
    }
  }
  if (
    hasProtectedGitOutput(form, splitCommandChain, shellWords) ||
    hasProtectedHoxiShellWrite(form, splitCommandChain, shellWords) ||
    hasUnsafeClaudeSkillShellAccess(form, splitCommandChain, shellWords) ||
    hasMutatingHoxiScheduleCommand(form) ||
    EX_NON_EXEMPTABLE_RE.test(form)
  ) {
    acc.nonExemptable = true;
  }
  if (
    EX_DESTRUCTIVE_DELETE_RE.test(form) ||
    EX_FIND_DELETE_RE.test(form) ||
    EX_GIT_DISCARD_RE.test(form) ||
    hasDestructiveGitCleanOrRestore(form)
  ) {
    acc.cats.add("destructive_delete");
  }
  if (EX_GIT_FORCE_PUSH_RE.test(form)) acc.cats.add("git_force_push");
  if (EX_PRIVILEGE_RE.test(form) || EX_SUDO_RE.test(form)) acc.cats.add("privilege_system");
  if (EX_PROCESS_RE.test(form)) acc.cats.add("process_control");
  if (EX_ENV_FILE_RE.test(form) || hasDotEnvGlob(form) || (isRaw && referencesCredentialEnvVar(form))) {
    acc.cats.add("env_secrets");
  }
  if (EX_SYSTEM_CRED_RE.test(form)) acc.cats.add("system_credentials");
  if (EX_EGRESS_RE.test(form)) acc.cats.add("credential_egress");
  if (EX_PUBLISH_RE.test(form)) acc.cats.add("publish_deploy");
  if (
    EX_PIPE_TO_SHELL_RE.test(form) ||
    EX_FIND_EXEC_RE.test(form) ||
    (isRaw && EX_DOWNLOADER_RE.test(form) && runsScriptNamedElsewhere(form))
  ) {
    acc.cats.add("dynamic_exec");
  }
}

function classifyBashSegments(acc, command, worktree, depth, checkSyntax = true) {
  if (depth > 4) return;
  let joined = joinLineContinuations(command);
  const spans = findSubshellSpans(joined);
  if (spans && spans.length > 0) {
    let hasSubshell = false;
    for (const [s, e] of spans) {
      if (!isSubshellBoundary(joined, s)) continue;
      hasSubshell = true;
      classifyBashSegments(acc, joined.slice(s + 1, e), worktree, depth + 1, checkSyntax);
    }
    if (hasSubshell) joined = eraseSubshells(joined);
  }
  const segments = splitTrustedCommandSegments(stripOpenCodeStopMarkerText(joined));
  for (const seg of segments) {
    let words = shellWords(seg);
    while (words.length > 0 && (SHELL_KEYWORDS.has(words[0]) || ENV_ASSIGN_RE.test(words[0]))) words = words.slice(1);
    if (words.length === 0) continue;
    const unwrapped = unwrapCommandPrefixes(words, normalizeAbsoluteTool);
    if (!unwrapped || unwrapped.words.length === 0) continue;
    words = unwrapped.words;
    if (checkSyntax && (isGlobCommandWord(words[0]) || (assignsReferencedVar(joined, words[0]) && !isSafeVarDirLiteralBinaryWord(words[0], joined) && !isSafeLiteralAssignedBinaryWord(words[0], joined)))) {
      acc.nonExemptable = true;
      continue;
    }
    let base = normalizeAbsoluteTool(words[0].replaceAll("\\", "")).replace(/^.*[\\/]/, "").toLowerCase();
    if (base === "sudo" || base === "doas") {
      let i = 1;
      while (i < words.length) {
        const w = words[i];
        if (w === "--") { i++; break; }
        if (w.startsWith("-")) {
          i += (base === "sudo" && SUDO_VALUE_FLAGS.has(w)) || (base === "doas" && (w === "-u" || w === "-C")) ? 2 : 1;
          continue;
        }
        if (ENV_ASSIGN_RE.test(w)) { i++; continue; }
        break;
      }
      words = words.slice(i);
      if (words.length === 0) continue;
      const innerUnwrapped = unwrapCommandPrefixes(words, normalizeAbsoluteTool);
      if (innerUnwrapped && innerUnwrapped.words.length > 0) words = innerUnwrapped.words;
      if (checkSyntax && isGlobCommandWord(words[0])) { acc.nonExemptable = true; continue; }
      base = normalizeAbsoluteTool(words[0].replaceAll("\\", "")).replace(/^.*[\\/]/, "").toLowerCase();
    }
    if (DESTRUCTIVE_TARGET_TOOLS.has(base)) {
      const checkDynamic = DYNAMIC_TARGET_DESTRUCTIVE_TOOLS.has(base);
      const allowScratchConst = base === "cp" || base === "mv";
      for (const arg of words.slice(1)) {
        const tok = arg.trim();
        if (!tok || tok.startsWith("-")) continue;
        if (checkDynamic && (tok.includes("$(") || tok.includes("`") || tok.includes("__hoxi_cmdsub__"))) acc.cats.add("dynamic_exec");
        if (isRootOrHomeDestructiveTarget(tok) || isNonExemptableDestructiveTarget(tok, worktree, allowScratchConst)) {
          acc.nonExemptable = true;
          break;
        }
      }
    }
    if (base === "sh" || base === "bash" || base === "zsh" || base === "dash") {
      for (let i = 1; i < words.length; i++) {
        const a = words[i];
        if (a === "--") break;
        if (a === "-o" || a === "+o") { i++; continue; }
        if (a === "-c" || (a.startsWith("-") && !a.startsWith("--") && a.slice(1).includes("c"))) {
          if (words[i + 1]) classifyBashSegments(acc, words[i + 1], worktree, depth + 1, true);
          break;
        }
        if (!a.startsWith("-") && !a.startsWith("+")) break;
      }
    }
    if (base === "su") {
      for (let i = 1; i < words.length; i++) {
        if ((words[i] === "-c" || words[i] === "--command") && words[i + 1]) {
          classifyBashSegments(acc, words[i + 1], worktree, depth + 1, true);
          break;
        }
        if (words[i].startsWith("--command=")) {
          classifyBashSegments(acc, words[i].slice("--command=".length), worktree, depth + 1, true);
          break;
        }
      }
    }
    if (base === "eval" && words.length > 1) {
      classifyBashSegments(acc, words.slice(1).join(" "), worktree, depth + 1, true);
    }
    if ((base === "ssh" || base === "scp") && words.some((w, i) => (w === "-o" && EX_SSH_EXEC_OPT_RE.test(words[i + 1] || "")) || (w.startsWith("-o") && w.length > 2 && EX_SSH_EXEC_OPT_RE.test(w.slice(2))))) {
      acc.cats.add("dynamic_exec");
    }
    if (base === "security" && words.slice(1).some((w) => /^find-(?:generic|internet)-password$|^dump-keychain$/.test(w.toLowerCase()))) {
      acc.cats.add("system_credentials");
    }
  }
}

function classifyDynamicCommand(acc, cmd) {
  let text = unwrapSandboxCommand(cmd);
  const names = shellExpansionNames(text);
  if (names && names.some((n) => isCredentialEnvName(n))) acc.cats.add("env_secrets");
  const lit = concretizeLiterals(text);
  if (lit.status === "secret") {
    classifyBashCommand(acc, lit.text, "");
    text = lit.text;
  } else if (lit.status === "applied") {
    text = lit.text;
  }
  const sc = parseUnattendedScript(text);
  if (!sc) {
    acc.nonExemptable = true;
    return;
  }
  let hasNetwork = false;
  const walk = (node, src, depth) => {
    for (const v of node.vars || []) {
      if (v === INDIRECT_EXPANSION) {
        acc.cats.add("env_secrets");
        acc.cats.add("dynamic_exec");
      } else if (isCredentialEnvName(v)) {
        acc.cats.add("env_secrets");
      }
    }
    if (!node.dataOnly) {
      for (const seg of node.segs || []) {
        let words = seg.words || [];
        while (words.length > 0 && !words[0].dynamic && (SHELL_KEYWORDS.has(words[0].text) || ENV_ASSIGN_RE.test(words[0].text))) {
          words = words.slice(1);
        }
        if (words.length === 0) continue;
        const first = words[0];
        const base = first.dynamic ? "" : normalizeAbsoluteTool(first.text).replace(/^.*[\\/]/, "").toLowerCase();
        if (NETWORK_TOOLS.has(base) && (base !== "git" || !isLocalOnlyGitWords(words))) hasNetwork = true;
        if (base === "eval") acc.cats.add("dynamic_exec");
        if (base === "env" && words.length === 1) acc.cats.add("env_secrets");
        if (base === "printenv") acc.cats.add("env_secrets");
        if (base === "export" && (words.length === 1 || (words.length === 2 && words[1].text === "-p"))) acc.cats.add("env_secrets");
        if (base === "osascript" && /do\s+shell\s+script/i.test(words.map((w) => w.text).join(" "))) {
          acc.cats.add("privilege_system");
          acc.cats.add("dynamic_exec");
        }
        if (
          seg.stdin === "procsub" ||
          ((seg.stdin === "heredoc" || seg.stdin === "herestring") && seg.stdinDynamic && /[$][(]|`/.test(seg.stdinText || "") && (inlineScriptTool(base) || /^(?:ba|z|da|k|mk|ya|c|tc)?sh$/.test(base))) ||
          words.some((w) => w.procSub || w.text === "/dev/stdin" || w.text === "/dev/fd/0")
        ) {
          acc.cats.add("dynamic_exec");
        }
        if (seg.pipedIn) {
          let pWords = words;
          while (pWords.length > 0 && !pWords[0].dynamic) {
            const pb = normalizeAbsoluteTool(pWords[0].text).replace(/^.*[\\/]/, "").toLowerCase();
            if (pb === "sudo" || pb === "doas" || pb === "nohup" || pb === "time" || pb === "exec" || pb === "command") {
              pWords = pWords.slice(1);
              while (pWords.length > 0 && !pWords[0].dynamic && pWords[0].text.startsWith("-")) pWords = pWords.slice(1);
              continue;
            }
            if (/^(?:ba|z|da)?sh$/.test(pb)) acc.cats.add("dynamic_exec");
            break;
          }
        }
      }
    }
    for (const child of node.children || []) {
      if (child.src && !child.dataOnly && depth < 3) classifyBashCommand(acc, child.src, "");
      walk(child, child.src || src, depth + 1);
    }
  };
  walk(sc, text, 0);
  if (hasNetwork && (acc.cats.has("env_secrets") || acc.cats.has("system_credentials"))) {
    acc.cats.add("credential_egress");
  }
  const cat = unattendedScriptCategoryWith(text, () => "", { allowAnyNodeFlags: true });
  if (cat === "egress") acc.cats.add("credential_egress");
  else if (cat === "privilege") acc.cats.add("privilege_system");
}

const syntaxHelpers = {
  splitCommandChainWithPipes, shellWords, normalizeAbsoluteTool,
  findSubshellSpans, eraseSubshells, joinLineContinuations, extractProcessSubstitutions,
};

function classifyBashCommand(acc, cmd, worktree) {
  const raw = unwrapSandboxCommand(cmd).trim();
  if (!raw) {
    acc.nonExemptable = true;
    return;
  }
  if (optsOutOfSandbox(raw)) acc.cats.add("dynamic_exec");
  if (/(?:^|[\s;&|(])(?:export\s+|env(?:\s+-\S+)*\s+)?BASH_ENV=/.test(maskCommandDataArguments(stripSafeHeredocs(raw)))) {
    acc.nonExemptable = true;
  }
  const forms = destructiveScanForms(cmd);
  for (const form of forms) {
    classifyBashFormText(acc, form, true, worktree);
    const deob = form.replace(DEOB_RE, "");
    if (deob !== form) classifyBashFormText(acc, deob, false, worktree);
  }
  const stripped = raw.includes("<<") ? stripNonShellQuotedHeredocs(raw, syntaxHelpers) : null;
  const baseShellForms = shellCommandScanForms(cmd);
  let shellForms = stripped !== null ? shellCommandScanForms(stripped) : baseShellForms;
  if (stripped === null && raw.includes("<<")) {
    const norm = raw.replaceAll("\r\n", "\n");
    const outer = stripLiteralHeredocs(norm, true);
    if (outer !== null && outer !== norm) shellForms = [...baseShellForms, ...shellCommandScanForms(outer)];
  }
  const seenShell = new Set(shellForms);
  for (const shellForm of shellForms) {
    if (hasBraceObfuscatedRisk(shellForm)) acc.nonExemptable = true;
    classifyBashSegments(acc, shellForm, worktree, 0, true);
  }
  for (const form of forms) {
    if (!seenShell.has(form)) classifyBashSegments(acc, form, worktree, 0, false);
  }
}

/**
 * Classifies a permission request into exemptable high-risk categories and/or
 * non-exemptable structural floors. Mirrors ClassifyHighRiskRequest in Go.
 */
export function classifyHighRiskRequest(input, options = {}) {
  const acc = { cats: new Set(), nonExemptable: false };
  const perm = String(input?.permission || input?.type || "").toLowerCase().trim();
  const meta = input?.metadata || {};
  const tool = String(meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "")
    .toLowerCase()
    .trim();
  const worktree = String(options?.worktree || meta.worktree || "").trim();

  if (perm === "hoxi_computer" || tool === "hoxi_computer" || perm === "doom_loop") {
    return { categories: [], nonExemptable: true };
  }
  if (perm === "hoxi_tools" || tool === "hoxi_tools" || tool.startsWith("hoxi_tools_")) {
    const act = String(meta.action || "").toLowerCase();
    return { categories: [], nonExemptable: act !== "discover" && act !== "inspect" };
  }
  if (perm === "hoxi_data" || tool === "hoxi_data" || perm === "hoxi_schedule" || tool === "hoxi_schedule") {
    return { categories: [], nonExemptable: isDestructivePermissionRequest(input) };
  }
  if (hasNonCanonicalClaudeSkillPath(input)) {
    return { categories: [], nonExemptable: true };
  }
  if (perm === "external_directory") {
    const targets = externalDirectoryTargets(input);
    if (targets.length === 0) return { categories: [], nonExemptable: true };
    for (const t of targets) {
      if (!isSensitiveExternalPath(t) || isOwnSessionRecordRead(input, t) || isClaudeSkillReadRequest(input, t) || isAttributionPreferenceReadRequest(input, t)) {
        continue;
      }
      classifySecretReadPath(acc, t);
    }
    return finish(acc);
  }
  if (READ_PERMISSIONS.has(perm)) {
    if (perm !== "read") return finish(acc);
    const paths = [
      ...(Array.isArray(input?.patterns) ? input.patterns : []),
      input?.pattern,
      meta.filepath,
      meta.filePath,
      meta.path,
    ].filter((p) => typeof p === "string" && p.trim());
    for (const p of paths) {
      if (isSecretPath(p) && !isOwnSessionRecordRead(input, p) && !isAttributionPreferenceReadRequest(input, p)) {
        classifySecretReadPath(acc, p);
      }
    }
    return finish(acc);
  }

  const isBash =
    perm === "bash" ||
    perm === "shell" ||
    perm === "run_command" ||
    typeof meta.command === "string" ||
    typeof meta.cmd === "string" ||
    Array.isArray(meta.commands);
  if (EDIT_PERMISSIONS.has(perm) || (perm === "tool" && !isBash)) {
    if (tool === "unsandboxed") {
      acc.cats.add("dynamic_exec");
      return finish(acc);
    }
    const readOnlyTool = perm === "tool" && !OWN_SESSION_EDIT_TOOLS.has(tool) && (OWN_SESSION_READ_TOOLS.has(tool) || isReadOnlyTaskStatusRequest(input));
    if (!readOnlyTool) {
      if (isDestructivePermissionRequest(input)) acc.nonExemptable = true;
      return finish(acc);
    }
    if (hasRiskySearchSelector(tool, meta.args)) {
      acc.nonExemptable = true;
      return finish(acc);
    }
    const paths = [
      meta.filepath,
      meta.filePath,
      meta.path,
      meta.target,
      ...(Array.isArray(meta.files) ? meta.files.flatMap((f) => [f?.filePath || f?.filepath || f?.file || f?.path || "", f?.movePath || ""]) : []),
      ...extractToolArgPaths(meta.args, permissionToolNameForArgs(input)),
    ].filter((p) => typeof p === "string" && p.trim());
    if (paths.some((p) => { const t = p.trim(); return t.startsWith("~") && t !== "~" && !t.startsWith("~/") && !t.startsWith("~\\"); })) {
      acc.nonExemptable = true;
      return finish(acc);
    }
    if (paths.length === 0) {
      if (meta.destructive === true || meta.externalDirectory === true) acc.nonExemptable = true;
      return finish(acc);
    }
    let matchedAny = false;
    for (const p of paths) {
      if (isOwnSessionRecordRead(input, p) || isAttributionPreferenceReadRequest(input, p) || isClaudeSkillReadRequest(input, p)) continue;
      if (isSecretPath(p) || isSensitiveExternalReadPath(p)) {
        matchedAny = true;
        classifySecretReadPath(acc, p);
      }
    }
    if (!matchedAny && (meta.destructive === true || meta.externalDirectory === true)) acc.nonExemptable = true;
    return finish(acc);
  }

  if (isBash) {
    if (meta.destructive === true) return { categories: [], nonExemptable: true };
    const candidates = commandCandidates(input);
    if (candidates.length === 0) return { categories: [], nonExemptable: true };
    for (const cmd of candidates) {
      classifyBashCommand(acc, cmd, worktree);
      classifyDynamicCommand(acc, cmd);
    }
    if (!acc.nonExemptable && acc.cats.size === 0 && isDestructivePermissionRequest(input)) {
      acc.nonExemptable = true;
    }
    return finish(acc);
  }

  if (isDestructivePermissionRequest(input)) acc.nonExemptable = true;
  return finish(acc);
}

function finish(acc) {
  return {
    categories: HIGH_RISK_EXEMPTIONS.filter((id) => acc.cats.has(id)),
    nonExemptable: acc.nonExemptable,
  };
}

/**
 * Reports whether `policy` actively exempts every high-risk category matched
 * by `input` (only in desktop `auto` or `trusted` modes, never structural floors).
 */
export function isHighRiskExempted(input, policy, options = {}) {
  const mode = policy?.mode;
  const list = Array.isArray(policy?.highRiskExemptions) ? policy.highRiskExemptions : [];
  if ((mode !== "auto" && mode !== "trusted") || list.length === 0) return false;
  const active = new Set(list.filter((id) => HIGH_RISK_EXEMPTION_SET.has(id)));
  if (active.size === 0) return false;
  const cls = classifyHighRiskRequest(input, options);
  if (cls.nonExemptable || cls.categories.length === 0) return false;
  return cls.categories.every((cat) => active.has(cat));
}
