// JS mirror of isHoxiBrowserUpload in internal/runner/shellpolicy/tool_actions.go.

const HOXI_BROWSER_TOOL_ALIASES = new Set([
  "hoxi_browser",
  "mcp__hoxi-browser__hoxi_browser",
  "mcp_hoxi-browser_hoxi_browser",
  "hoxi-browser__hoxi_browser",
]);

const SERVER_KEYS = ["servername", "server", "server_name"];
const TOOL_KEYS = ["toolname", "tool", "tool_name", "name"];
const ARG_KEYS = ["arguments", "args"];
const SAFE_BROWSER_BATCH_STEPS = new Set(["click", "type", "select", "key", "hover", "scroll", "wait"]);

function parseArgsObj(rawArgs) {
  if (rawArgs && typeof rawArgs === "object" && !Array.isArray(rawArgs)) return rawArgs;
  if (typeof rawArgs === "string" && rawArgs.trim().startsWith("{")) {
    try {
      const parsed = JSON.parse(rawArgs);
      if (parsed && typeof parsed === "object" && !Array.isArray(parsed)) return parsed;
    } catch {
      // Ignore malformed JSON.
    }
  }
  return null;
}

function foldedStringAny(argsObj, keys) {
  if (!argsObj || typeof argsObj !== "object") return { value: "", conflict: false };
  let matches = 0;
  let value = "";
  for (const [k, raw] of Object.entries(argsObj)) {
    const lk = k.trim().toLowerCase();
    if (!keys.includes(lk)) continue;
    matches++;
    if (matches > 1) return { value: "", conflict: true };
    value = typeof raw === "string" ? raw : raw == null ? "" : String(raw);
  }
  return { value, conflict: false };
}

function foldedRawAny(argsObj, keys) {
  if (!argsObj || typeof argsObj !== "object") return { value: undefined, found: false, conflict: false };
  let matches = 0;
  let value;
  for (const [k, raw] of Object.entries(argsObj)) {
    const lk = k.trim().toLowerCase();
    if (!keys.includes(lk)) continue;
    if (++matches > 1) return { value: undefined, found: true, conflict: true };
    value = raw;
  }
  return { value, found: matches === 1, conflict: false };
}

function anyFoldedEquals(argsObj, want, keys) {
  if (!argsObj || typeof argsObj !== "object") return false;
  for (const [k, raw] of Object.entries(argsObj)) {
    const lk = k.trim().toLowerCase();
    if (!keys.includes(lk)) continue;
    const val = typeof raw === "string" ? raw : raw == null ? "" : String(raw);
    if (val.trim().toLowerCase() === want) return true;
  }
  return false;
}

function isUnsafeHoxiBrowserBatch(argsObj, meta) {
  let raw = foldedRawAny(argsObj, ["steps"]);
  if (raw.conflict) return true;
  if (!raw.found) raw = foldedRawAny(meta, ["steps"]);
  if (raw.conflict || !raw.found || !Array.isArray(raw.value) || raw.value.length === 0 || raw.value.length > 8) return true;
  for (const step of raw.value) {
    if (!step || typeof step !== "object" || Array.isArray(step)) return true;
    const files = foldedRawAny(step, ["files"]);
    if (files.conflict || (files.found && files.value != null)) return true;
    const sa = foldedStringAny(step, ["action"]);
    if (sa.conflict || !SAFE_BROWSER_BATCH_STEPS.has(sa.value.trim().toLowerCase())) return true;
  }
  return false;
}

export function isHoxiBrowserUpload(input) {
  const permission = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const firstPat = Array.isArray(input?.patterns) ? input.patterns[0] : "";
  const toolName = String(meta.tool || input?.tool?.name || firstPat || "").trim().toLowerCase();
  let argsObj = parseArgsObj(meta.args);
  let isBrowser = HOXI_BROWSER_TOOL_ALIASES.has(permission) || HOXI_BROWSER_TOOL_ALIASES.has(toolName);
  if (!isBrowser && (toolName === "call_mcp_tool" || toolName === "mcp_call_tool")) {
    if (!argsObj) return false;
    const srv = foldedStringAny(argsObj, SERVER_KEYS);
    const tn = foldedStringAny(argsObj, TOOL_KEYS);
    if (srv.conflict || tn.conflict) {
      return anyFoldedEquals(argsObj, "hoxi-browser", SERVER_KEYS) ||
        anyFoldedEquals(argsObj, "hoxi_browser", TOOL_KEYS);
    }
    if (srv.value.trim().toLowerCase() === "hoxi-browser" || tn.value.trim().toLowerCase() === "hoxi_browser") {
      isBrowser = true;
      const inner = foldedRawAny(argsObj, ARG_KEYS);
      if (inner.conflict || !inner.found) return true;
      argsObj = parseArgsObj(inner.value);
      if (!argsObj) return true;
    }
  }
  if (!isBrowser) return false;
  const argAct = foldedStringAny(argsObj, ["action"]);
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
