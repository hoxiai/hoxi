// Mirrors internal/runner/shellpolicy/workflow_tool.go.
// Shared fixture internal/runner/shellpolicy/testdata/permission-request.cases.json
// keeps both ports aligned.
import {
  BACKGROUND_CONTROL_PATTERN,
  ENVRC_FILE_PATTERN,
  ENV_FILE_PATTERN,
  KEY_FILE_PATTERN,
} from "./hoxi-path-risk.js";
import { grantableInlineCodeCategory, unattendedInlineCodeCategory } from "./inline-script-capability.js";
import { classifyWrappedHighRisk } from "./protected-shell-write.js";

const HOXI_WORKFLOW_TOOL_ALIASES = new Set([
  "hoxi_run_workflow",
  "mcp__hoxi-workflow__hoxi_run_workflow",
  "mcp__hoxi_workflow__hoxi_run_workflow",
  "mcp_hoxi-workflow_hoxi_run_workflow",
  "hoxi-workflow__hoxi_run_workflow",
]);

const WORKFLOW_INTERNAL_TOKEN_RE = /\b(?:HOXI_WF_TOKEN|HOXI_WF_URL|HOXI_HOOK_TOKEN|_WF_TOKEN|_WF_URL)\b|mcp_config\.json/i;
const WORKFLOW_SCRIPT_CAPABILITY_RE = /\b(?:subprocess|system|popen\w*|spawn\w*|exec\w*|fork\w*|pty|commands|shell_exec|passthru|proc_open|open3|ctypes|cffi|dlopen|eval|compile|importlib|getattr|vars|globals|pickle|marshal|environ|getenv|putenv|ENV|socket|urllib\d?|requests|httpx|aiohttp|http|https|smtplib|ftplib|telnetlib|paramiko|net|tls|dgram|undici|fetch|XMLHttpRequest|WebSocket|LWP|URI|ObjC|NSTask|Function)\b|__\w+__|child_process|worker_threads|process\s*\.\s*(?:env|binding|dlopen|mainModule)|sys\s*\.\s*modules|\brequire\s*\(\s*[^'"\s)]|\bimport\s*\(|Deno\s*\.\s*(?:run|Command|env)|Bun\s*\.\s*(?:spawn|env|\$)|Net::|HTTP::|IO::Socket|%x|\bqx\b|[Dd]o\s+[Ss]hell\s+[Ss]cript|`/;
const WORKFLOW_PUBLISH_RE = /(?:^|[;&|(\n]|&&|\|\|)\s*(?:nohup\s+|time\s+|exec\s+|command\s+|env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)*\s+)*(?:git(?:\s+-C\s+\S+|\s+-c\s+\S+|\s+--git-dir=\S+|\s+--work-tree=\S+)*\s+push|gh\s+(?:release\s+create|pr\s+merge)|(?:npm|pnpm|yarn|bun)\s+(?:-r\s+|--recursive\s+)?publish|cargo\s+publish|twine\s+upload|gem\s+push|docker\s+push|terraform\s+(?:apply|destroy)|kubectl\s+(?:apply|delete)|helm\s+(?:install|upgrade)|(?:\.\/)?scripts\/ai-release\.sh)\b/i;
const WORKFLOW_SUDO_RE = /(?:^|[;&|(\n]|&&|\|\|)\s*(?:nohup\s+|time\s+|exec\s+|command\s+|env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)*\s+)*(?:sudo|su|doas)\b/i;
const WORKFLOW_EGRESS_RE = /(?:^|[;&|(\n'"`]|&&|\|\|)\s*(?:[A-Za-z_][A-Za-z0-9_]*=\S*\s+|nohup\s+|time\s+|exec\s+|command\s+|env(?:\s+[A-Za-z_][A-Za-z0-9_]*=\S*)*\s+)*(?:\S*\/)?(?:curl|wget|http)\s+[^\n;&|]*?(?:(?:authorization|x-api-key)\s*:|\bbearer\s+\S|--oauth2-bearer\b|\$\{?[A-Za-z_][A-Za-z0-9_]*(?:_KEY|_TOKEN|_SECRET)\b)/i;
const WORKFLOW_SECRET_RE = new RegExp(
  /(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/(?:\.ssh|\.aws|\.gnupg|\.kube|\.azure|\.codex)(?:\/|$)|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.docker\/config\.json|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.config\/(?:gh|gcloud|opencode)(?:\/|$)|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.local\/share\/opencode(?:\/|$)|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.(?:netrc|npmrc|pypirc|git-credentials|claude\.json)\b|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.cargo\/credentials|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/Library\/Keychains(?:\/|$)|(?:^|[\s'"=(<>:,])(?:~|\$HOME|\$\{HOME\})\/\.hoxi\/(?:relay-keys|work-apps|dataprofiles|tunnel(?:-dev)?|node-relay(?:-dev)?|auth|cloudflared|pairing|approval-policy|models|media-roles|intake|collab(?:-(?:joined|ops))?|schedules|hoxi)\.(?:json|db)\b/.source
    + "|" + BACKGROUND_CONTROL_PATTERN
    + "|" + ENV_FILE_PATTERN
    + "|" + ENVRC_FILE_PATTERN
    + "|" + KEY_FILE_PATTERN,
  "i",
);

function parseArgsObj(rawArgs) {
  if (rawArgs && typeof rawArgs === "object" && !Array.isArray(rawArgs)) return rawArgs;
  if (typeof rawArgs === "string" && rawArgs.trim().startsWith("{")) {
    try {
      const parsed = JSON.parse(rawArgs);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) return parsed;
    } catch {}
  }
  return null;
}

function foldedRawArg(argsObj, key) {
  if (!argsObj || typeof argsObj !== "object") return { value: undefined, found: false, conflict: false };
  const target = key.toLowerCase();
  let found = 0;
  let value;
  for (const [k, v] of Object.entries(argsObj)) {
    if (k.toLowerCase() !== target) continue;
    if (++found > 1) return { value: undefined, found: true, conflict: true };
    value = v;
  }
  return { value, found: found === 1, conflict: false };
}

function foldedArgString(argsObj, key) {
  const res = foldedRawArg(argsObj, key);
  if (res.conflict) return { value: "", conflict: true };
  if (!res.found || res.value == null) return { value: "", conflict: false };
  return { value: typeof res.value === "string" ? res.value : String(res.value), conflict: false };
}

function isWorkflowServerName(srv) {
  const s = String(srv || "").trim().toLowerCase();
  return s === "hoxi-workflow" || s === "hoxi_workflow";
}

function extractHoxiWorkflowScript(input) {
  const permission = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const toolName = String(
    meta.tool || input?.tool?.name || (Array.isArray(input?.patterns) ? input.patterns[0] : "") || "",
  ).trim().toLowerCase();
  let argsObj = parseArgsObj(meta.args);
  let isWorkflow = false;
  let direct = false;

  if (HOXI_WORKFLOW_TOOL_ALIASES.has(permission) || HOXI_WORKFLOW_TOOL_ALIASES.has(toolName)) {
    isWorkflow = true;
    direct = true;
  } else if (toolName === "call_mcp_tool") {
    const srv = foldedArgString(argsObj, "ServerName");
    const tn = foldedArgString(argsObj, "ToolName");
    if (srv.conflict || tn.conflict) return { isWorkflow: true, script: "", malformed: true };
    if (isWorkflowServerName(srv.value) && tn.value.trim().toLowerCase() === "hoxi_run_workflow") {
      isWorkflow = true;
      const inner = foldedRawArg(argsObj, "Arguments");
      if (inner.conflict || !inner.found) return { isWorkflow: true, script: "", malformed: true };
      argsObj = parseArgsObj(inner.value);
      if (!argsObj) return { isWorkflow: true, script: "", malformed: true };
    }
  } else if (toolName === "mcp_call_tool") {
    const srv = foldedArgString(argsObj, "server");
    const tn = foldedArgString(argsObj, "tool");
    if (srv.conflict || tn.conflict) return { isWorkflow: true, script: "", malformed: true };
    if (isWorkflowServerName(srv.value) && tn.value.trim().toLowerCase() === "hoxi_run_workflow") {
      isWorkflow = true;
      const inner = foldedRawArg(argsObj, "arguments");
      if (inner.conflict || !inner.found) return { isWorkflow: true, script: "", malformed: true };
      argsObj = parseArgsObj(inner.value);
      if (!argsObj) return { isWorkflow: true, script: "", malformed: true };
    }
  }

  if (!isWorkflow) return { isWorkflow: false, script: "", malformed: false };

  let raw = foldedRawArg(argsObj, "script");
  if (raw.conflict) return { isWorkflow: true, script: "", malformed: true };
  if (direct) {
    const metaRaw = foldedRawArg(meta, "script");
    if (metaRaw.conflict) return { isWorkflow: true, script: "", malformed: true };
    if (raw.found && metaRaw.found) {
      if (typeof raw.value !== "string" || typeof metaRaw.value !== "string" || raw.value !== metaRaw.value) {
        return { isWorkflow: true, script: "", malformed: true };
      }
    } else if (!raw.found && metaRaw.found) {
      raw = metaRaw;
    }
  }
  if (!raw.found || typeof raw.value !== "string" || !raw.value.trim()) {
    return { isWorkflow: true, script: "", malformed: true };
  }
  return { isWorkflow: true, script: raw.value, malformed: false };
}

function scanWorkflowText(text, shellWordsFn) {
  const wrapped = classifyWrappedHighRisk(text, shellWordsFn);
  if (WORKFLOW_PUBLISH_RE.test(text) || wrapped.publish || wrapped.gitPush) return "publish";
  if (WORKFLOW_SUDO_RE.test(text) || wrapped.privilege) return "privilege";
  if (WORKFLOW_EGRESS_RE.test(text)) return "egress";
  if (WORKFLOW_SECRET_RE.test(text)) return "secret";
  return "";
}

export function isRiskyHoxiWorkflowRequest(input, shellWordsFn) {
  const { isWorkflow, script, malformed } = extractHoxiWorkflowScript(input);
  if (!isWorkflow) return false;
  if (malformed) return true;
  if (WORKFLOW_INTERNAL_TOKEN_RE.test(script)) return true;
  const scanText = (text) => scanWorkflowText(text, shellWordsFn);
  if (unattendedInlineCodeCategory("python3", script, WORKFLOW_SCRIPT_CAPABILITY_RE, scanText, WORKFLOW_SECRET_RE)) {
    return true;
  }
  if (grantableInlineCodeCategory("python3", script, scanText, WORKFLOW_SECRET_RE)) {
    return true;
  }
  return false;
}
