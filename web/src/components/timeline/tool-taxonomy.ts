// web/src/components/timeline/tool-taxonomy.ts
import type { IconName } from "../icons";
import { t } from "../../i18n";
import type { MessagePart } from "../../services/sse-types";
import { resolveAgentReportView } from "./agent-report-display";
import { isMcpBrowserCall, isMcpComputerCall, isMcpToolName, resolveMcpToolDisplay } from "./mcp-tool-display";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

// Canonical tool names emitted by the local CLI runtimes. The Go runner
// normalizes most of them already, but persisted history and child sessions can
// still carry the raw identifier, so display and grouping resolve both forms.
const SHELL_TOOLS = new Set([
  "bash", "shell", "terminal", "execute_command", "run_command",
  "run_shell_command", "cmd_command", "cmd", "command", "powershell", "pwsh",
]);
const READ_TOOLS = new Set([
  "read", "read_file", "view_file", "read_many_files", "read_file_content", "open_file",
]);
const SEARCH_TOOLS = new Set([
  "grep", "grep_search", "search_file_content", "ripgrep", "rg", "search_file", "search",
  "hoxi_code_index", "code_search", "symbol_inspect", "impact_analysis",
]);
const LIST_TOOLS = new Set([
  "glob", "find", "find_by_name", "list", "ls", "list_dir", "list_directory", "list_files",
]);
const TODO_TOOLS = new Set([
  "todowrite",
  "todoread",
  "todo_write",
  "write_todos",
  "update_steps",
  "update_plan",
  "taskcreate",
  "taskupdate",
  "tasklist",
]);
const TASK_TOOLS = new Set([
  "task", "agent", "invoke_subagent", "manage_subagents", "define_subagent",
  "browser_subagent", "spawn_agent",
]);
const QUESTION_TOOLS = new Set(["question", "ask_question", "plan_consent"]);
const WEB_SEARCH_TOOLS = new Set(["websearch", "search_web", "web_search", "google_web_search"]);
const WEB_FETCH_TOOLS = new Set(["webfetch", "web_fetch", "read_url_content", "fetch_url"]);
const WRITE_TOOLS = new Set(["write", "write_file", "write_to_file", "create_file"]);
const PATCH_TOOLS = new Set(["patch", "apply_patch"]);
const EDIT_TOOLS = new Set([
  "edit", "edit_file", "replace", "replace_file_content", "multi_replace_file_content",
  "sed_file", "str_replace", "str_replace_editor", "notebook_edit",
]);
const MESSAGE_TOOLS = new Set(["send_message", "send_command_input"]);
const RESOURCE_TOOLS = new Set(["read_resource", "list_resources"]);
const WAIT_TOOLS = new Set(["wait", "wait_5_seconds", "schedule"]);

function lower(tool: string): string {
  return (tool || "").toLowerCase();
}

export function isMcpTool(tool: string): boolean {
  return isMcpToolName(tool);
}

export function isShellTool(tool: string): boolean {
  const name = lower(tool);
  if (isMcpTool(name)) return false;
  return SHELL_TOOLS.has(name) || name.includes("bash") || name.includes("shell");
}

export function isReadTool(tool: string): boolean {
  const name = lower(tool);
  if (name === "video_read" || isMcpTool(name)) return false;
  return READ_TOOLS.has(name) || name.endsWith("_read");
}

export function isSearchTool(tool: string): boolean {
  const name = lower(tool);
  if (isMcpTool(name)) return false;
  return SEARCH_TOOLS.has(name) || name.includes("grep");
}

export function isListTool(tool: string): boolean {
  return LIST_TOOLS.has(lower(tool));
}

export function isSearchOrListTool(tool: string): boolean {
  return isSearchTool(tool) || isListTool(tool);
}

export function isTodoTool(tool: string): boolean {
  return TODO_TOOLS.has(lower(tool));
}

export function isTaskTool(tool: string): boolean {
  const name = lower(tool);
  if (isMcpTool(name)) return false;
  return TASK_TOOLS.has(name) || name.includes("subagent");
}

export function isQuestionTool(tool: string): boolean {
  return QUESTION_TOOLS.has(lower(tool));
}

export function isAgentReportTool(tool: string): boolean {
  return lower(tool) === "agent_report";
}

export function isSkillTool(tool: string): boolean {
  return lower(tool) === "skill";
}

export function isComputerTool(tool: string, part?: ToolPart): boolean {
  const name = lower(tool);
  if (isMcpTool(name)) {
    return isMcpComputerCall(part) || name.endsWith("__hoxi_computer");
  }
  return name === "hoxi_computer";
}

export function isBrowserTool(tool: string, part?: ToolPart): boolean {
  const name = lower(tool);
  if (isMcpTool(name)) {
    return isMcpBrowserCall(part) || name.endsWith("__hoxi_browser");
  }
  return name === "hoxi_browser" || name.startsWith("browser_") || name.startsWith("capture_browser_") ||
    name === "click_browser_pixel" || name === "execute_browser_javascript" || name === "open_browser_url";
}

export function isImageGenTool(tool: string): boolean {
  const name = lower(tool);
  return name === "hoxi_image" || name === "generate_image";
}

export function isVideoGenTool(tool: string): boolean {
  const name = lower(tool);
  return name === "hoxi_video" || name === "generate_video";
}

export function isVideoReadTool(tool: string): boolean {
  return lower(tool) === "video_read";
}

export function isSpeechGenTool(tool: string): boolean {
  const name = lower(tool);
  return name === "hoxi_speech" || name === "generate_speech";
}

export function isGeneratedAudioTool(tool: string): boolean {
  return isSpeechGenTool(tool) || lower(tool) === "hoxi_music" || lower(tool) === "hoxi_sound";
}

function isWebSearchTool(tool: string): boolean {
  return WEB_SEARCH_TOOLS.has(lower(tool));
}

function isWebFetchTool(tool: string): boolean {
  const name = lower(tool);
  return WEB_FETCH_TOOLS.has(name) || name.includes("webfetch") || name.includes("fetch");
}

function isWriteTool(tool: string): boolean {
  const name = lower(tool);
  return WRITE_TOOLS.has(name) || name.includes("write");
}

function isPatchTool(tool: string): boolean {
  return PATCH_TOOLS.has(lower(tool)) || lower(tool).includes("patch");
}

function isEditTool(tool: string): boolean {
  const name = lower(tool);
  return EDIT_TOOLS.has(name) || name.includes("edit") || name.includes("replace");
}

export function isEditingTool(tool: string): boolean {
  const name = lower(tool);
  if (isMcpTool(name) || isTodoTool(name) || isReadTool(name) || isSearchOrListTool(name)) return false;
  return isWriteTool(name) || isPatchTool(name) || isEditTool(name);
}

export function kiloToolIconName(tool: string, part?: ToolPart): IconName {
  const name = lower(tool);
  if (isMcpTool(name)) {
    if (part) return resolveMcpToolDisplay(part)?.icon ?? "mcp";
    if (name.endsWith("__hoxi_browser") || name.endsWith("__hoxi_computer")) return "window-cursor";
    if (name.endsWith("__hoxi_ask_question")) return "bubble-5";
    return "mcp";
  }
  if (isShellTool(name)) return "console";
  if (isEditingTool(name)) return "code-lines";
  if (isReadTool(name)) return "glasses";
  if (isListTool(name)) return "bullet-list";
  if (isSearchTool(name) || isWebSearchTool(name)) return "magnifying-glass-menu";
  if (isComputerTool(name) || isBrowserTool(name) || isWebFetchTool(name) || isWebSearchTool(name))
    return "window-cursor";
  if (isTodoTool(name)) return "checklist";
  if (isTaskTool(name)) return "task";
  if (isSkillTool(name)) return "brain";
  if (name === "plan_consent") return "checklist";
  if (name === "agent_report") return part ? resolveAgentReportView(part).icon : "comment";
  if (isQuestionTool(name)) return "bubble-5";
  if (isImageGenTool(name)) return "photo";
  if (isVideoGenTool(name) || isVideoReadTool(name)) return "video";
  if (isGeneratedAudioTool(name)) return "speech-bubble";
  if (name === "hoxi_data" || name === "hoxi_remote") return "server";
  if (name === "agent_wait" || name === "agent_status") return "task";
  return "mcp";
}

export function formatToolDisplayName(tool: string, part?: ToolPart): string {
  if (!tool) return "";
  const name = lower(tool);
  if (name === "agent_report") {
    return part ? resolveAgentReportView(part).action : t("toolCard.actionSystemMessage");
  }
  if (name === "agent_wait" || WAIT_TOOLS.has(name)) {
    return part?.state.metadata?.waitingFor === "subagents"
      ? t("toolCard.actionWaitSubagents")
      : t("toolCard.actionWait");
  }
  if (name === "agent_status" || name === "manage_subagents") return t("toolCard.actionCheckSubagents");
  if (name === "goal_report") return t("toolCard.actionGoalReport");
  if (name === "plan_consent") return t("toolCard.actionPlanConsent");
  if (isMcpTool(name)) {
    if (part) {
      const mcp = resolveMcpToolDisplay(part);
      if (mcp) return mcp.action;
    }
    if (name === "mcp_list_tools") return t("toolCard.actionMcpList");
    if (name.endsWith("__hoxi_browser")) return t("toolCard.actionBrowser");
    if (name.endsWith("__hoxi_computer")) return t("toolCard.actionComputer");
    if (name.endsWith("__hoxi_ask_question")) return t("toolCard.actionQuestion");
    if (name.endsWith("__hoxi_run_workflow")) return t("toolCard.actionWorkflow");
    if (name.endsWith("__hoxi_policy_status")) return t("toolCard.actionPolicyStatus");
    if (name.endsWith("__hoxi_apps_discover")) return t("toolCard.actionAppDiscover");
    if (name.endsWith("__hoxi_app_invoke")) return t("toolCard.actionAppInvoke");
    if (name.endsWith("__hoxi_app_ask")) return t("toolCard.actionAppAsk");
    return t("toolCard.actionMcp");
  }
  if (isQuestionTool(name)) return t("toolCard.actionQuestion");
  if (isComputerTool(name)) return t("toolCard.actionComputer");
  if (isBrowserTool(name)) return t("toolCard.actionBrowser");
  if (name === "hoxi_code_index" || name === "code_search" || name === "symbol_inspect" || name === "impact_analysis") {
    return t("toolCard.actionCodeIndex");
  }
  if (name === "hoxi_tools") return t("toolCard.actionTools");
  if (name === "hoxi_data" || name === "hoxi_remote") return t("toolCard.actionData");
  if (isImageGenTool(name)) return t("toolCard.actionImage");
  if (isVideoGenTool(name)) return t("toolCard.actionVideo");
  if (isVideoReadTool(name)) return t("toolCard.actionVideoRead");
  if (isSpeechGenTool(name)) return t("toolCard.actionSpeech");
  if (name === "hoxi_music") return t("toolCard.actionMusic");
  if (name === "hoxi_sound") return t("toolCard.actionSound");
  if (isSkillTool(name)) return t("toolCard.actionSkill");
  if (isShellTool(name)) return t("toolCard.actionShell");
  if (isTodoTool(name)) return t("toolCard.actionTodo");
  if (isTaskTool(name)) return t("toolCard.actionSubagent");
  if (isReadTool(name)) return t("toolCard.actionRead");
  if (isPatchTool(name)) return t("toolCard.actionPatch");
  if (isWriteTool(name)) return t("toolCard.actionWrite");
  if (isEditTool(name)) return t("toolCard.actionEdit");
  if (name === "notebook_execution") return t("toolCard.actionNotebook");
  if (isWebSearchTool(name)) return t("toolCard.actionWebSearch");
  if (isWebFetchTool(name)) return t("toolCard.actionWebFetch");
  if (isSearchTool(name) || name.includes("search")) return t("toolCard.actionSearch");
  if (name === "find" || name === "find_by_name") return t("toolCard.actionFind");
  if (isListTool(name)) return t("toolCard.actionList");
  if (MESSAGE_TOOLS.has(name)) return t("toolCard.actionMessage");
  if (name === "command_status") return t("toolCard.actionCommandStatus");
  if (name === "manage_task") return t("toolCard.actionBackgroundTask");
  if (name === "generate_image") return t("toolCard.actionImage");
  if (RESOURCE_TOOLS.has(name)) return t("toolCard.actionResource");
  if (name === "run_workflow") return t("toolCard.actionWorkflow");
  if (name === "finish") return t("toolCard.actionFinish");
  return tool;
}

// A persisted title that is just the tool identifier (e.g. "run_command" from
// an Antigravity step without toolSummary) must not replace the localized label.
const BARE_TOOL_WORDS = new Set([
  "read", "write", "edit", "bash", "shell", "glob", "grep", "list", "ls", "task",
  "agent", "question", "skill", "webfetch", "websearch", "browser", "monitor",
]);

export function isRawToolIdentifier(text: string, tool?: string): boolean {
  const value = (text || "").trim().toLowerCase();
  if (!value) return false;
  if (tool && value === lower(tool)) return true;
  if (/^[a-z][a-z0-9]*(?:_[a-z0-9]+)+$/.test(value)) return true;
  return BARE_TOOL_WORDS.has(value);
}

export function meaningfulToolTitle(title: string | undefined, tool?: string): string {
  const value = (title || "").trim();
  if (!value || isRawToolIdentifier(value, tool)) return "";
  return value;
}
