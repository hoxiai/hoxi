// web/src/components/timeline/mcp-tool-display.ts
// Display-only parser and summarizer for MCP tool calls across all Hoxi
// runtimes (native `mcp_call_tool` / `mcp_list_tools`, Antigravity
// `call_mcp_tool`, and Claude Code / OpenCode / Gemini `mcp__<server>__<tool>`).
// Never use these labels or redacted previews for approval or security decisions.
import type { IconName } from "../icons";
import { t } from "../../i18n";
import type { MessagePart } from "../../services/sse-types";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

export interface ParsedMcpToolCall {
  kind: "call" | "list";
  server: string;
  toolName: string;
  args: Record<string, unknown>;
  builtinTool?: string;
}

export interface McpToolDisplay {
  icon: IconName;
  action: string;
  label: string;
  full: string;
  server: string;
  toolName: string;
  builtinTool?: string;
}

const BUILTIN_MCP_TOOLS = new Set([
  "hoxi_browser",
  "hoxi_ask_question",
  "hoxi_run_workflow",
  "hoxi_policy_status",
  "hoxi_code_index",
  "hoxi_computer",
  "hoxi_image",
  "hoxi_video",
  "hoxi_speech",
  "hoxi_music",
  "hoxi_sound",
  "hoxi_data",
  "hoxi_tools",
  "hoxi_apps_discover",
  "hoxi_app_invoke",
  "hoxi_app_ask",
]);

const SENSITIVE_KEY_RE =
  /token|secret|password|passwd|api[_-]?key|auth|cookie|credential|private[_-]?key|bearer|signature|base64|data[_-]?url|headers?|env/i;

const SECRET_VALUE_RE =
  /^(?:bearer\s+|basic\s+|sk-[a-z0-9_-]{12,}|gh[pousr]_[a-z0-9_]{12,}|eyJ[a-zA-Z0-9_-]{10,}\.|data:[^;]+;base64,)/i;

const SKIP_FALLBACK_KEYS = new Set([
  "limit", "offset", "page", "pageSize", "page_size", "perPage", "per_page",
  "cursor", "dryRun", "dry_run", "confirm", "confirmed", "confirmationToken",
  "confirmation_token", "format", "lang", "language", "locale", "currency",
  "timezone", "verbose", "debug", "includeDetails", "include_details",
  "listOnly", "list_only", "maxWidth", "max_width", "quality",
  "recordMediaMap", "record_media_map", "timeoutMs", "timeout_ms",
]);

const PATH_KEYS = [
  "fileName", "filename", "file_name",
  "localPath", "local_path", "localFilePath", "local_file_path",
  "filePath", "file_path", "imagePath", "image_path", "path", "Path",
];

const TITLE_KEYS = [
  "title", "Title", "productTitle", "product_title",
  "name", "Name", "storeName", "store_name", "displayName", "display_name",
  "subject", "label", "heading",
];

const QUERY_KEYS = [
  "query", "Query", "keyword", "keywords", "search", "q", "pattern", "sql", "prompt",
];

const ID_KEYS = [
  "sku", "SKU", "productId", "product_id", "orderId", "order_id",
  "catalogItemId", "catalog_item_id", "attachId", "attach_id",
  "offerId", "offer_id", "targetStoreId", "storeId", "store_id",
  "issueNumber", "issue_number", "prNumber", "pr_number",
  "slug", "handle", "domain", "repo", "repository",
  "entityId", "entity_id", "id", "ID", "sessionId", "session_id",
];

const URL_KEYS = [
  "imageUrl", "image_url", "url", "URL", "Url", "uri", "URI",
  "endpoint", "siteUrl", "site_url",
];

const NESTED_CONTAINER_KEYS = [
  "entry", "product", "store", "item", "draft", "payload", "data",
  "brief", "record", "order", "customer", "company", "campaign",
  "page", "post", "article", "proposal", "request",
];

const BATCH_ARRAY_KEYS = [
  "entityIds", "entity_ids", "productIds", "product_ids",
  "attachIds", "attach_ids", "ids", "items", "products",
  "entries", "files", "records", "updates", "rules",
];

export function isMcpToolName(tool: string): boolean {
  const name = (tool || "").trim().toLowerCase();
  return (
    name === "call_mcp_tool" ||
    name === "mcp_call_tool" ||
    name === "mcp_list_tools" ||
    name.startsWith("mcp__")
  );
}

function asTrimmedString(value: unknown): string {
  return typeof value === "string" ? value.trim() : "";
}

function firstNonEmptyString(obj: Record<string, unknown>, keys: readonly string[]): string {
  for (const key of keys) {
    const val = asTrimmedString(obj[key]);
    if (val) return val;
  }
  return "";
}

function isPlainRecord(value: unknown): value is Record<string, unknown> {
  return Boolean(value) && typeof value === "object" && !Array.isArray(value);
}

function unwrapArgsObject(raw: unknown): Record<string, unknown> {
  if (isPlainRecord(raw)) return raw;
  if (typeof raw === "string") {
    const trimmed = raw.trim();
    if (trimmed.startsWith("{") && trimmed.endsWith("}")) {
      try {
        const parsed = JSON.parse(trimmed);
        if (isPlainRecord(parsed)) return parsed;
      } catch {
        // Ignore partial or malformed JSON while streaming.
      }
    }
  }
  return {};
}

function parseServerToolTitle(title: string | undefined): { server: string; toolName: string } {
  const raw = (title || "").trim();
  if (!raw || /\s/.test(raw)) return { server: "", toolName: "" };
  const sep = raw.includes(":") ? ":" : raw.includes("/") ? "/" : "";
  if (!sep) return { server: "", toolName: "" };
  const idx = raw.indexOf(sep);
  if (idx <= 0 || idx >= raw.length - 1) return { server: "", toolName: "" };
  return { server: raw.slice(0, idx).trim(), toolName: raw.slice(idx + 1).trim() };
}

function basenameOf(rawPath: string): string {
  const clean = rawPath.trim().replace(/[/\\]+$/, "");
  const idx = Math.max(clean.lastIndexOf("/"), clean.lastIndexOf("\\"));
  return idx >= 0 && idx < clean.length - 1 ? clean.slice(idx + 1) : clean;
}

function truncateText(text: string, maxChars: number): string {
  const compact = text.replace(/\s+/g, " ").trim();
  if (!compact) return "";
  return compact.length > maxChars ? `${compact.slice(0, maxChars - 1)}…` : compact;
}

function isSafeDisplayValue(key: string, value: string): boolean {
  if (!value) return false;
  if (SENSITIVE_KEY_RE.test(key)) return false;
  if (SECRET_VALUE_RE.test(value)) return false;
  // Skip large base64/hash-like opaque blobs with no whitespace.
  if (value.length > 96 && !/\s/.test(value) && !/^https?:\/\//i.test(value)) return false;
  return true;
}

function compactUrlPreview(rawUrl: string): string {
  const trimmed = rawUrl.trim();
  if (!trimmed) return "";
  if (/^https?:\/\//i.test(trimmed)) {
    try {
      const parsed = new URL(trimmed);
      const segs = parsed.pathname.split("/").filter(Boolean);
      const tail = segs[segs.length - 1] || "";
      if (tail && /\.[a-z0-9]{2,5}$/i.test(tail)) return tail;
      const pathPart = parsed.pathname && parsed.pathname !== "/" ? parsed.pathname : "";
      return `${parsed.host}${pathPart}`;
    } catch {
      return trimmed;
    }
  }
  return trimmed;
}

function scalarIdString(value: unknown): string {
  if (typeof value === "string") return value.trim();
  if (typeof value === "number" && Number.isFinite(value)) return String(value);
  return "";
}

function extractCoreTarget(args: Record<string, unknown>, depth = 0): string {
  // 1. Explicit summary field when non-empty and safe.
  for (const key of ["toolSummary", "summary"]) {
    const val = asTrimmedString(args[key]);
    if (val && isSafeDisplayValue(key, val)) return val;
  }

  // 2. File / local asset path -> clean basename.
  for (const key of PATH_KEYS) {
    const val = asTrimmedString(args[key]);
    if (val && isSafeDisplayValue(key, val)) {
      return basenameOf(val);
    }
  }

  // 3. Human-readable title / name.
  for (const key of TITLE_KEYS) {
    const val = asTrimmedString(args[key]);
    if (val && isSafeDisplayValue(key, val)) return val;
  }

  // 4. GitHub-style owner + repo pair.
  const owner = asTrimmedString(args.owner);
  const repo = asTrimmedString(args.repo ?? args.repository);
  if (owner && repo && isSafeDisplayValue("owner", owner) && isSafeDisplayValue("repo", repo)) {
    const issue = scalarIdString(args.issueNumber ?? args.issue_number ?? args.prNumber ?? args.pr_number);
    return issue ? `${owner}/${repo} #${issue}` : `${owner}/${repo}`;
  }

  // 5. Search / query / SQL / prompt.
  for (const key of QUERY_KEYS) {
    const val = asTrimmedString(args[key]);
    if (val && isSafeDisplayValue(key, val)) {
      if (key === "sql" || key === "prompt") return val;
      return `"${val}"`;
    }
  }

  // 6. Entity type paired with ID or batch IDs (e.g. product #1042 / product · 3 items).
  const entityType = firstNonEmptyString(args, ["entityType", "entity_type", "resourceType", "resource_type", "resource", "kind", "type"]);
  const entityId = scalarIdString(args.entityId ?? args.entity_id ?? args.productId ?? args.product_id ?? args.orderId ?? args.order_id ?? args.id ?? args.ID);
  if (entityType && isSafeDisplayValue("entityType", entityType)) {
    if (entityId && isSafeDisplayValue("entityId", entityId)) {
      return `${entityType} #${entityId}`;
    }
    for (const batchKey of BATCH_ARRAY_KEYS) {
      const list = args[batchKey];
      if (Array.isArray(list) && list.length > 0) {
        return `${entityType} (${t("toolCard.jsonItemsCount", { count: list.length })})`;
      }
    }
  }

  // 7. Curated identifier keys.
  for (const key of ID_KEYS) {
    const val = scalarIdString(args[key]);
    if (val && isSafeDisplayValue(key, val)) {
      if (key === "id" || key === "ID" || key === "entityId" || key === "entity_id") {
        return `#${val}`;
      }
      return val;
    }
  }

  // 8. URL / URI / endpoint.
  for (const key of URL_KEYS) {
    const val = asTrimmedString(args[key]);
    if (val && isSafeDisplayValue(key, val)) {
      return compactUrlPreview(val);
    }
  }

  // 9. One level into common domain wrapper objects (e.g. entry, product, store, brief).
  if (depth === 0) {
    for (const containerKey of NESTED_CONTAINER_KEYS) {
      const nested = args[containerKey];
      if (isPlainRecord(nested)) {
        const inner = extractCoreTarget(nested, 1);
        if (inner) return inner;
      }
    }
  }

  // 10. Batch array count.
  for (const batchKey of BATCH_ARRAY_KEYS) {
    const list = args[batchKey];
    if (Array.isArray(list) && list.length > 0) {
      return t("toolCard.jsonItemsCount", { count: list.length });
    }
  }

  // 11. Safe scalar fallback (skip pagination/meta/secret keys).
  if (depth === 0) {
    for (const [key, raw] of Object.entries(args)) {
      if (SKIP_FALLBACK_KEYS.has(key) || SENSITIVE_KEY_RE.test(key)) continue;
      if (typeof raw === "string") {
        const val = raw.trim();
        if (val && isSafeDisplayValue(key, val)) {
          return val.length <= 3 ? `${key}=${val}` : val;
        }
      } else if (typeof raw === "number" && Number.isFinite(raw)) {
        return `${key}=${raw}`;
      }
    }
  }

  return "";
}

export function summarizeMcpArgs(args: Record<string, unknown>, maxChars = 48): { compact: string; full: string } {
  if (!args || Object.keys(args).length === 0) return { compact: "", full: "" };
  const action = firstNonEmptyString(args, ["action", "op", "operation", "mode", "method"]);
  const safeAction = action && isSafeDisplayValue("action", action) ? action : "";
  const restArgs = safeAction ? Object.fromEntries(Object.entries(args).filter(([k]) => k !== "action" && k !== "op" && k !== "operation" && k !== "mode" && k !== "method")) : args;
  const target = extractCoreTarget(restArgs);
  const full = safeAction && target
    ? `${safeAction} · ${target}`
    : target || safeAction;
  return {
    compact: truncateText(full, maxChars),
    full: full.replace(/\s+/g, " ").trim(),
  };
}

export function formatBrowserActionSummary(input: Record<string, unknown>): string {
  const action = asTrimmedString(input.action);
  const sel = asTrimmedString(input.selector) ||
    (typeof input.x === "number" && typeof input.y === "number"
      ? `(${Math.round(input.x)}, ${Math.round(input.y)})`
      : "");
  if ((action === "navigate" || action === "tab_new") && asTrimmedString(input.url)) {
    return `${action} ${asTrimmedString(input.url)}`;
  }
  if (action === "click" || action === "hover") return sel ? `${action} ${sel}` : action;
  if (action === "type" || action === "select") {
    const rawText = typeof input.text === "string" ? input.text : "";
    const txt = rawText.length > 28 ? `${rawText.slice(0, 28)}…` : rawText;
    const keySuf = action === "type" && asTrimmedString(input.key) ? ` + ${asTrimmedString(input.key)}` : "";
    return `${action}${sel ? ` ${sel}` : ""}${txt ? ` "${txt}"` : ""}${keySuf}`;
  }
  if (action === "wait") {
    const ms = typeof input.timeoutMs === "number" ? ` (${input.timeoutMs}ms)` : "";
    return `wait${sel ? ` ${sel}` : ""}${ms}`;
  }
  if (action === "key" && asTrimmedString(input.key)) return `key ${asTrimmedString(input.key)}`;
  if (action === "scroll") return `scroll Δ(${input.deltaX ?? 0}, ${input.deltaY ?? 0})`;
  if (action === "tab_select" && asTrimmedString(input.tabID)) return `tab_select ${asTrimmedString(input.tabID)}`;
  return action;
}

function formatQuestionArgsSummary(args: Record<string, unknown>): string {
  const questions = Array.isArray(args.questions) ? args.questions : [];
  const first = questions.find(isPlainRecord);
  if (!first) return "";
  return truncateText(asTrimmedString(first.header) || asTrimmedString(first.question), 56);
}

function serverStem(server: string): string {
  let s = server.trim().toLowerCase();
  if (!s) return "";
  s = s.replace(/^(?:work[-_](?:local|remote)[-_]|work[-_]|mcp[-_])/, "");
  s = s.replace(/(?:[-_]local[-_]service|[-_]remote[-_]mcp|[-_]mcp|[-_]service|[-_]server)$/, "");
  return s;
}

function toolHasServerPrefix(server: string, toolName: string): boolean {
  const stem = serverStem(server);
  if (stem.length < 3) return false;
  const lowerTool = toolName.trim().toLowerCase();
  return (
    lowerTool === stem ||
    lowerTool.startsWith(`${stem}_`) ||
    lowerTool.startsWith(`${stem}.`) ||
    lowerTool.startsWith(`${stem}-`) ||
    lowerTool.startsWith(`${stem}/`)
  );
}

function extractPendingRawFields(raw: string): Record<string, unknown> {
  const out: Record<string, unknown> = {};
  for (const key of ["server", "tool", "ServerName", "ToolName", "serverName", "toolName", "server_name", "tool_name", "action", "title", "name", "fileName", "localPath", "path", "url", "query"]) {
    const m = raw.match(new RegExp(`"${key}"\\s*:\\s*"((?:[^"\\\\]|\\\\.)*)`));
    if (!m?.[1]) continue;
    try {
      out[key] = JSON.parse(`"${m[1]}"`);
    } catch {
      out[key] = m[1].replace(/\\"/g, '"').replace(/\\n/g, " ");
    }
  }
  return out;
}

export function parseMcpToolCall(
  part: ToolPart,
  resolvedInput?: Record<string, unknown>
): ParsedMcpToolCall | null {
  const rawTool = (part.tool || "").trim();
  const lowerTool = rawTool.toLowerCase();
  if (!isMcpToolName(lowerTool)) return null;

  let input = resolvedInput ?? (isPlainRecord(part.state.input) ? part.state.input : {});
  if (Object.keys(input).length === 0 && part.state.status === "pending" && typeof part.state.raw === "string" && part.state.raw) {
    input = extractPendingRawFields(part.state.raw);
  }
  const fromTitle = parseServerToolTitle(part.state.title);

  if (lowerTool === "mcp_list_tools") {
    const server = firstNonEmptyString(input, ["server", "ServerName", "serverName", "server_name"]) || fromTitle.server;
    const toolName = firstNonEmptyString(input, ["tool", "ToolName", "toolName", "tool_name"]) || fromTitle.toolName;
    return { kind: "list", server, toolName, args: {} };
  }

  let server = "";
  let toolName = "";
  let args: Record<string, unknown> = {};

  if (lowerTool.startsWith("mcp__")) {
    const rest = rawTool.slice("mcp__".length);
    const sep = rest.indexOf("__");
    if (sep > 0 && sep + 2 < rest.length) {
      server = rest.slice(0, sep).trim();
      toolName = rest.slice(sep + 2).trim();
    } else {
      toolName = rest.trim();
    }
    args = input;
  } else {
    server = firstNonEmptyString(input, ["ServerName", "serverName", "server_name", "server"]) || fromTitle.server;
    toolName = firstNonEmptyString(input, ["ToolName", "toolName", "tool_name", "tool"]) || fromTitle.toolName;
    args = unwrapArgsObject(input.Arguments ?? input.arguments ?? input.args);
  }

  const lowerTarget = toolName.toLowerCase();
  const builtinTool = BUILTIN_MCP_TOOLS.has(lowerTarget) ? lowerTarget : undefined;
  return { kind: "call", server, toolName, args, builtinTool };
}

export function formatComputerActionSummary(input: Record<string, unknown>): string {
  const action = asTrimmedString(input.action);
  const app = asTrimmedString(input.app);
  const target =
    typeof input.elementID === "number" && input.elementID > 0
      ? `#${input.elementID}`
      : asTrimmedString(input.target)
        ? `"${truncateText(asTrimmedString(input.target), 28)}"`
        : typeof input.x === "number" && typeof input.y === "number"
          ? `(${Math.round(input.x)}, ${Math.round(input.y)})`
          : "";
  if ((action === "state" || action === "screenshot") && app) return `${action} ${app}`;
  if (action === "click" || action === "move") {
    const btn = typeof input.button === "string" && input.button && input.button !== "left" ? ` ${input.button}` : "";
    const cnt = typeof input.clickCount === "number" && input.clickCount > 1 ? ` ×${input.clickCount}` : "";
    return `${action}${btn}${cnt}${target ? ` ${target}` : ""}`;
  }
  if (action === "drag" && typeof input.endX === "number" && typeof input.endY === "number") {
    return `drag ${target} → (${Math.round(input.endX)}, ${Math.round(input.endY)})`.trim();
  }
  if (action === "type") {
    const keySuffix = asTrimmedString(input.key) ? ` + ${asTrimmedString(input.key)}` : "";
    const imgPath = asTrimmedString(input.imagePath);
    if (imgPath) {
      const base = imgPath.split(/[\\/]/).pop() || imgPath;
      return `paste image${target ? ` ${target}` : ""} ${base}${keySuffix}`;
    }
    if (typeof input.text === "string") {
      const verb = input.paste === true ? "paste" : "type";
      const snippet = input.text.length > 32 ? `${input.text.slice(0, 32)}…` : input.text;
      return `${verb}${target ? ` ${target}` : ""} "${snippet}"${keySuffix}`;
    }
  }
  if (action === "key" && asTrimmedString(input.key)) return `key ${asTrimmedString(input.key)}`;
  if (action === "scroll") return `scroll Δ(${input.deltaX ?? 0}, ${input.deltaY ?? 0})`;
  if (action === "wait") {
    const sec = typeof input.seconds === "number" ? `${input.seconds}s` : "5s";
    const cond = input.condition && typeof input.condition === "object" && !Array.isArray(input.condition)
      ? asTrimmedString((input.condition as Record<string, unknown>).kind)
      : "";
    return `wait ${cond ? `${cond} ` : ""}${sec}${input.screenshot ? " + screenshot" : ""}`;
  }
  if (action === "locate" && target) return `locate ${target}`;
  if (action === "menu" && Array.isArray(input.menuPath) && input.menuPath.length > 0) {
    return `menu ${input.menuPath.filter((v): v is string => typeof v === "string").join(" → ")}`;
  }
  if (action === "batch" && Array.isArray(input.steps)) return `batch (${input.steps.length})`;
  return action;
}

export function isMcpBrowserCall(part?: ToolPart, resolvedInput?: Record<string, unknown>): boolean {
  if (!part) return false;
  return parseMcpToolCall(part, resolvedInput)?.builtinTool === "hoxi_browser";
}

export function isMcpComputerCall(part?: ToolPart, resolvedInput?: Record<string, unknown>): boolean {
  if (!part) return false;
  return parseMcpToolCall(part, resolvedInput)?.builtinTool === "hoxi_computer";
}

function resolveBuiltinMcpDisplay(parsed: ParsedMcpToolCall): McpToolDisplay | null {
  const args = parsed.args;
  switch (parsed.builtinTool) {
    case "hoxi_browser": {
      const label = formatBrowserActionSummary(args);
      return {
        icon: "window-cursor",
        action: t("toolCard.actionBrowser"),
        label,
        full: label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_ask_question": {
      const label = formatQuestionArgsSummary(args);
      return {
        icon: "bubble-5",
        action: t("toolCard.actionQuestion"),
        label,
        full: label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_run_workflow": {
      const rawDesc = firstNonEmptyString(args, ["description", "Description", "summary", "toolSummary"]);
      const label = truncateText(rawDesc, 60);
      return {
        icon: "mcp",
        action: t("toolCard.actionWorkflow"),
        label,
        full: rawDesc || label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_policy_status": {
      const target = [asTrimmedString(args.appId), asTrimmedString(args.storeId)]
        .filter(Boolean)
        .join(" · ");
      return {
        icon: "mcp",
        action: t("toolCard.actionPolicyStatus"),
        label: truncateText(target, 48),
        full: target,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_code_index": {
      const act = asTrimmedString(args.action);
      const target = firstNonEmptyString(args, ["symbol", "query", "path", "filePath", "pathPrefix"]);
      const label = [act, target].filter(Boolean).join(" ");
      return {
        icon: "magnifying-glass-menu",
        action: t("toolCard.actionCodeIndex"),
        label,
        full: label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_computer": {
      const label = formatComputerActionSummary(args);
      return {
        icon: "window-cursor",
        action: t("toolCard.actionComputer"),
        label,
        full: label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_image":
    case "hoxi_video":
    case "hoxi_speech":
    case "hoxi_music":
    case "hoxi_sound": {
      const icon: IconName =
        parsed.builtinTool === "hoxi_image"
          ? "photo"
          : parsed.builtinTool === "hoxi_video"
            ? "video"
            : "speech-bubble";
      const actionKey =
        parsed.builtinTool === "hoxi_image"
          ? "toolCard.actionImage"
          : parsed.builtinTool === "hoxi_video"
            ? "toolCard.actionVideo"
            : parsed.builtinTool === "hoxi_speech"
              ? "toolCard.actionSpeech"
              : parsed.builtinTool === "hoxi_music"
                ? "toolCard.actionMusic"
                : "toolCard.actionSound";
      const raw = asTrimmedString(args.outputPath) || asTrimmedString(args.prompt) || asTrimmedString(args.text);
      const label = truncateText(raw, 48);
      return {
        icon,
        action: t(actionKey),
        label,
        full: raw || label,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_data":
    case "hoxi_tools": {
      const isData = parsed.builtinTool === "hoxi_data";
      const act = asTrimmedString(args.action);
      const target = isData
        ? [act === "http_request" ? (asTrimmedString(args.method).toUpperCase() || "GET") : act, asTrimmedString(args.profile), asTrimmedString(args.endpoint)].filter(Boolean).join(" ")
        : [act, asTrimmedString(args.provider), asTrimmedString(args.endpoint) || asTrimmedString(args.query)].filter(Boolean).join(" ");
      return {
        icon: isData ? "server" : "mcp",
        action: t(isData ? "toolCard.actionData" : "toolCard.actionTools"),
        label: target,
        full: target,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_apps_discover": {
      const target = [asTrimmedString(args.appId), asTrimmedString(args.capability), asTrimmedString(args.entityType)]
        .filter(Boolean)
        .join(" · ");
      return {
        icon: "mcp",
        action: t("toolCard.actionAppDiscover"),
        label: truncateText(target, 48),
        full: target,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_app_invoke": {
      const app = asTrimmedString(args.targetAppId);
      const cap = asTrimmedString(args.capability);
      const target = [app, cap].filter(Boolean).join(" · ");
      return {
        icon: "mcp",
        action: t("toolCard.actionAppInvoke"),
        label: truncateText(target, 56),
        full: target,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    case "hoxi_app_ask": {
      const app = asTrimmedString(args.targetAppId);
      const mode = asTrimmedString(args.accessMode);
      const goal = asTrimmedString(args.goal);
      const head = [app, mode].filter(Boolean).join(" · ");
      const full = [head, goal].filter(Boolean).join(" — ");
      return {
        icon: "task",
        action: t("toolCard.actionAppAsk"),
        label: truncateText(full || head, 64),
        full: full || head,
        server: parsed.server,
        toolName: parsed.toolName,
        builtinTool: parsed.builtinTool,
      };
    }
    default:
      return null;
  }
}

export function resolveMcpToolDisplay(
  part: ToolPart,
  resolvedInput?: Record<string, unknown>
): McpToolDisplay | null {
  const parsed = parseMcpToolCall(part, resolvedInput);
  if (!parsed) return null;

  if (parsed.kind === "list") {
    const rawTitle = asTrimmedString(part.state.title);
    const nonRawTitle = rawTitle && rawTitle.toLowerCase() !== "mcp_list_tools" ? rawTitle : "";
    const target = parsed.server && parsed.toolName
      ? `${parsed.server} / ${parsed.toolName}`
      : parsed.server || parsed.toolName || nonRawTitle;
    return {
      icon: "mcp",
      action: t("toolCard.actionMcpList"),
      label: target,
      full: target,
      server: parsed.server,
      toolName: parsed.toolName,
    };
  }

  const builtin = resolveBuiltinMcpDisplay(parsed);
  if (builtin) return builtin;

  const fullTool = parsed.server && parsed.toolName
    ? `${parsed.server} / ${parsed.toolName}`
    : parsed.toolName || parsed.server;
  const compactTool = parsed.server && parsed.toolName
    ? (toolHasServerPrefix(parsed.server, parsed.toolName) ? parsed.toolName : `${parsed.server} / ${parsed.toolName}`)
    : fullTool;
  const argPreview = summarizeMcpArgs(parsed.args);
  const label = compactTool && argPreview.compact
    ? `${compactTool} · ${argPreview.compact}`
    : compactTool || argPreview.compact;
  const full = fullTool && argPreview.full
    ? `${fullTool} · ${argPreview.full}`
    : fullTool || argPreview.full;

  return {
    icon: "mcp",
    action: t("toolCard.actionMcp"),
    label,
    full,
    server: parsed.server,
    toolName: parsed.toolName,
  };
}
