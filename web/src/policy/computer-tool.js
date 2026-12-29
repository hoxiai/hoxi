// JS mirror of isHoxiComputerCall in internal/runner/shellpolicy/tool_actions.go.

const HOXI_COMPUTER_TOOL_ALIASES = new Set([
  "hoxi_computer",
  "mcp__hoxi-computer__hoxi_computer",
  "mcp_hoxi-computer_hoxi_computer",
  "hoxi-computer__hoxi_computer",
]);

const SERVER_KEYS = ["servername", "server", "server_name"];
const TOOL_KEYS = ["toolname", "tool", "tool_name", "name"];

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

function anyFoldedEquals(argsObj, want, keys) {
  for (const [k, raw] of Object.entries(argsObj)) {
    const lk = k.trim().toLowerCase();
    if (!keys.includes(lk)) continue;
    const val = typeof raw === "string" ? raw : raw == null ? "" : String(raw);
    if (val.trim().toLowerCase() === want) return true;
  }
  return false;
}

export function isHoxiComputerRequest(input) {
  const perm = String(input?.permission || input?.type || "").trim().toLowerCase();
  const meta = input?.metadata || {};
  const firstPat = Array.isArray(input?.patterns) ? input.patterns[0] : "";
  const toolName = String(meta.tool || input?.tool?.name || firstPat || "").trim().toLowerCase();
  if (HOXI_COMPUTER_TOOL_ALIASES.has(perm) || HOXI_COMPUTER_TOOL_ALIASES.has(toolName)) {
    return true;
  }
  if (toolName !== "call_mcp_tool" && toolName !== "mcp_call_tool") return false;
  const argsObj = parseArgsObj(meta.args);
  if (!argsObj) return false;
  const srv = foldedStringAny(argsObj, SERVER_KEYS);
  const tn = foldedStringAny(argsObj, TOOL_KEYS);
  if (srv.conflict || tn.conflict) {
    return anyFoldedEquals(argsObj, "hoxi-computer", SERVER_KEYS) ||
      anyFoldedEquals(argsObj, "hoxi_computer", TOOL_KEYS);
  }
  return srv.value.trim().toLowerCase() === "hoxi-computer" ||
    tn.value.trim().toLowerCase() === "hoxi_computer";
}
