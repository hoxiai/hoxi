import { tool } from "./plugin_tool.js";

export function createComputerTool() {
  const args = {
    action: tool.schema.enum(["status", "apps", "state", "screenshot", "wait", "focus", "move", "click", "drag", "scroll", "type", "key"]),
    app: tool.schema.string().max(256).optional(),
    windowID: tool.schema.string().max(64).optional(),
    observationID: tool.schema.string().max(64).optional(),
    elementID: tool.schema.number().int().min(1).max(300).optional(),
    x: tool.schema.number().finite().optional(), y: tool.schema.number().finite().optional(),
    endX: tool.schema.number().finite().optional(), endY: tool.schema.number().finite().optional(),
    deltaX: tool.schema.number().int().optional(), deltaY: tool.schema.number().int().optional(),
    button: tool.schema.enum(["left", "right", "middle"]).optional(),
    clickCount: tool.schema.number().int().min(1).max(3).optional(),
    text: tool.schema.string().max(8192).optional(), key: tool.schema.string().max(128).optional(),
    clear: tool.schema.boolean().optional(),
    seconds: tool.schema.number().finite().min(1).max(60).optional(),
    condition: tool.schema.object({
      kind: tool.schema.enum(["element_present", "element_absent", "window_changed"]),
      name: tool.schema.string().max(256).optional(),
      role: tool.schema.string().max(80).optional(),
    }).strict().optional(),
    screenshot: tool.schema.boolean().optional(),
  };
  const schema = tool.schema.object(args);
  return tool({
    description: "Inspect and control an authorized macOS or Windows desktop app. Pass 'app' only on state/screenshot to request a native confirmation for another running app. " +
      "Read the specific window first. Each observationID and its elementIDs apply only to the returned windowID. Prefer targeting visible controls via elementID on click, move, scroll, or type — elementID enables non-intrusive background semantic execution (without stealing focus or moving the user's cursor, even when occluded) and revalidates changed controls. Manual coordinates are relative to the original window bounds, not screenshot pixels. " +
      "Input requires desktop approval unless continuous input is enabled. inputStatus='dispatched' only means input was sent; dispatchTier reports 'semantic', 'background', or 'foreground' (with optional fallbackReason). observationStatus='observed' includes a fresh observationID; 'unavailable' requires a new read, not a repeat of the action. For partial/uncertain input, inspect before trying again. If an action returns user_active_foreground_deferred, wait briefly instead of interrupting the user; if background_mode_requires_foreground or action_not_supported_in_background_mode is returned, the user pinned background-only mode so prefer elementID or inform the user. Use screenshot=true for a post-input JPEG. " +
      "Use wait (1..60s, default 5) to wait without input. Pass windowID and condition={kind:'element_present' or 'element_absent', name:<exact visible name>, role:<optional exact role>} or condition={kind:'window_changed'} with the previous windowID to detect a different top visible window of the same app. Check conditionStatus for matched or timed_out. " +
      "For type, clear=true replaces existing text; key (e.g. Enter or Tab) follows the text as part of the same action. Newlines are sent as Shift+Enter. Protected apps and password fields are blocked.",
    args,
    async execute(input, context) {
      if (!context.sessionID || !context.directory) throw new Error("Computer use requires a Hoxi session scope");
      const base = process.env.HOXI_GATEWAY_URL;
      const token = process.env.HOXI_BROWSER_TOKEN;
      if (!base || !token) throw new Error("Hoxi desktop computer control is unavailable");
      const action = schema.parse(input);
      context.abort.throwIfAborted();
      const url = new URL(base.replace(/\/$/, "") + "/api/hoxi/computer/action");
      url.searchParams.set("sessionID", context.sessionID);
      url.searchParams.set("directory", context.directory);
      // Input approval is enforced by Go through /api/hoxi/permission, including
      // callers that do not use this plugin. Never replace it with client-only approval.
      const response = await fetch(url, { method: "POST", redirect: "error", signal: context.abort,
        headers: { "Content-Type": "application/json", "X-Hoxi-Agent": "true", Authorization: "Bearer " + token }, body: JSON.stringify(action) });
      if (!response.ok) throw new Error(`Hoxi computer HTTP ${response.status}: ${await response.text()}`);
      const { image, ...state } = await response.json();
      return { title: "Computer: " + action.action, output: JSON.stringify(state),
        ...(typeof image === "string" && image ? { attachments: [{ type: "file", mime: "image/jpeg", filename: "computer.jpg", url: "data:image/jpeg;base64," + image }] } : {}) };
    },
  });
}
