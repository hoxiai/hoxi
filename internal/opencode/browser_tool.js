import { tool } from "./plugin_tool.js";

const actions = [
  "navigate", "back", "forward", "reload", "click", "hover", "drag", "type", "select", "key",
  "scroll", "wait", "dialog", "upload", "batch", "locate", "network", "downloads", "snapshot", "screenshot", "diagnostics", "evaluate",
  "tab_new", "tab_select", "tab_close", "close",
];

const batchStepActions = ["click", "type", "select", "key", "hover", "scroll", "wait"];

const readOnlyActions = new Set(["snapshot", "screenshot", "diagnostics", "wait", "locate", "network", "downloads"]);

function compactBrowserSnapshotForModel(state) {
  const controls = state?.snapshot?.controls;
  if (!Array.isArray(controls) || controls.length === 0) return state;
  let stripped = false;
  const slim = controls.map((ctrl) => {
    if (!ctrl || typeof ctrl !== "object" || !ctrl.ref || (!("selector" in ctrl) && !("shadowPath" in ctrl))) {
      return ctrl;
    }
    stripped = true;
    const { selector: _omitted, shadowPath: _omittedShadow, ...rest } = ctrl;
    return rest;
  });
  if (!stripped) return state;
  return { ...state, snapshot: { ...state.snapshot, controls: slim } };
}

export function createBrowserTool() {
  const batchStepSchema = tool.schema.object({
    action: tool.schema.enum(batchStepActions),
    selector: tool.schema.string().optional(),
    text: tool.schema.string().optional(),
    key: tool.schema.string().optional(),
    clear: tool.schema.boolean().optional(),
    timeoutMs: tool.schema.number().int().min(100).max(30000).optional(),
    state: tool.schema.enum(["visible", "hidden", "networkidle"]).optional(),
    button: tool.schema.enum(["left", "right", "middle"]).optional(),
    clickCount: tool.schema.number().int().min(1).max(3).optional(),
    x: tool.schema.number().finite().optional(),
    y: tool.schema.number().finite().optional(),
    deltaX: tool.schema.number().finite().optional(),
    deltaY: tool.schema.number().finite().optional(),
  });
  const regionSchema = tool.schema.object({
    x: tool.schema.number().finite().min(0).max(16384),
    y: tool.schema.number().finite().min(0).max(16384),
    width: tool.schema.number().finite().min(16).max(4096),
    height: tool.schema.number().finite().min(16).max(4096),
  });
  const args = {
    action: tool.schema.enum(actions),
    url: tool.schema.string().optional().describe("HTTP(S) URL for navigate/tab_new, or URL substring filter for wait/network"),
    selector: tool.schema.string().optional().describe("CSS selector, shadow '>>>' selector, :has-text(\"...\")/:text-is(\"...\")/text=... selector, or @eN snapshot ref (e.g. @e3) for click, hover, drag start, type, select, scroll container, upload input, or wait"),
    targetSelector: tool.schema.string().optional().describe("Destination CSS selector or @eN ref for action='drag'"),
    target: tool.schema.string().max(256).optional().describe("Visual description of a UI target for BYOK visual grounding (on action='locate', or on click/hover/type when no selector is set)"),
    refine: tool.schema.boolean().optional().describe("Enable or disable 2-stage zoomed refinement for BYOK visual grounding (locate/target)"),
    region: regionSchema.optional().describe("Viewport CSS sub-rectangle on action='screenshot' for a 2x zoomed high-resolution crop"),
    files: tool.schema.array(tool.schema.string()).min(1).max(10).optional().describe("1..10 workspace-relative non-secret file paths for action='upload'"),
    steps: tool.schema.array(batchStepSchema).min(1).max(8).optional().describe("1..8 sequential same-page UI steps for action='batch' (click, type, select, key, hover, scroll, wait); stops early on error, dialog, popup, or URL change"),
    text: tool.schema.string().optional().describe("Text to type, option value/label for select, visible text for wait, method/status filter for network, filename filter for downloads, prompt reply for dialog, or sync/async JS expression for evaluate"),
    scriptToken: tool.schema.string().optional().describe("hoxi_run_workflow evaluate only: host-issued token for the exact spec.expression passed as text"),
    appId: tool.schema.string().optional().describe("Workflow evaluate: installed Work App ID"),
    scriptKind: tool.schema.string().optional().describe("Workflow evaluate: registered Work App script kind"),
    kind: tool.schema.string().optional().describe("Workflow evaluate: alias of scriptKind; both must match if supplied"),
    scriptSha256: tool.schema.string().regex(/^[0-9a-fA-F]{64}$/).optional().describe("Workflow evaluate: original digest from the app with appId and kind; a hash alone never authorizes JS"),
    readOnly: tool.schema.boolean().optional().describe("Workflow evaluate: optional true from the Work App spec; does not grant permission"),
    frame: tool.schema.string().max(512).optional().describe("Optional target frame for action='evaluate' (matches snapshot iframe:<host> label, URL substring, or exact frameId)"),
    saveTo: tool.schema.string().max(512).optional().describe("Optional workspace-relative path under .hoxi/tmp/ for action='evaluate' or action='network' to write redacted/large JSON to disk and return a compact summary"),
    maxTextChars: tool.schema.number().int().min(1).max(65536).optional().describe("Optional max visible text chars returned in snapshot.text (1..65536) without dropping controls"),
    scope: tool.schema.enum(["full", "main"]).optional().describe("Optional snapshot focus scope (default 'full'); 'main' focuses on main content and filters nav/footer/fixed sidebar noise"),
    maxControls: tool.schema.number().int().min(40).max(200).optional().describe("Optional max controls returned in snapshot.controls (40..200, default 200)"),
    resourceTypes: tool.schema.array(tool.schema.enum(["XHR", "Fetch", "Document"])).min(1).max(3).optional().describe("Optional resource type filter for action='network'"),
    excludeUrl: tool.schema.string().max(1024).optional().describe("Optional regex or comma-separated exclude URL substrings for action='network'"),
    minBodyBytes: tool.schema.number().int().min(0).max(16777216).optional().describe("Optional minimum response body bytes for action='network'"),
    waitForHiddenText: tool.schema.string().max(512).optional().describe("Optional text substring to wait until hidden after navigate/tab_new/reload/back/forward/click before snapshot"),
    waitForSelector: tool.schema.string().max(512).optional().describe("Optional selector to wait until visible after navigate/tab_new/reload/back/forward/click before snapshot"),
    key: tool.schema.string().optional().describe("DOM key name (e.g. Enter, Tab), or trailing key after type"),
    clear: tool.schema.boolean().optional().describe("Clear existing input/textarea/contenteditable value before typing (action='type')"),
    timeoutMs: tool.schema.number().int().min(100).max(30000).optional().describe("Bounded timeout in ms (100..30000 for wait, downloads, navigation actions, or click with post-wait; 100..25000 for evaluate, default 15000)"),
    state: tool.schema.enum(["visible", "hidden", "networkidle"]).optional().describe("Wait condition state for action='wait' (default: visible)"),
    waitUntil: tool.schema.enum(["domcontentloaded", "load", "networkidle"]).optional().describe("Navigation readiness target for navigate, tab_new, reload, back, or forward"),
    button: tool.schema.enum(["left", "right", "middle"]).optional().describe("Mouse button for action='click' (default: left)"),
    clickCount: tool.schema.number().int().min(1).max(3).optional().describe("Click count for action='click' (1..3)"),
    accept: tool.schema.boolean().optional().describe("Accept (true) or dismiss (false) an active alert/confirm/prompt dialog (action='dialog')"),
    annotate: tool.schema.boolean().optional().describe("Overlay @eN Set-of-Marks visual markers on viewport controls during action='screenshot' (use for unlabeled icons/overlays; omit for clean visual QA)"),
    viewportOnly: tool.schema.boolean().optional().describe("Return only viewport controls for action='snapshot' (accepted as no-op on viewport-only screenshot)"),
    includeSnapshot: tool.schema.boolean().optional().describe("Attach a fresh viewport snapshot and compact snapshotDiff after navigate/click/type/select/key/dialog/upload/wait/batch"),
    includeBody: tool.schema.boolean().optional().describe("Include bounded redacted text/JSON previews for action='network' or completed action='downloads'"),
    x: tool.schema.number().finite().optional(),
    y: tool.schema.number().finite().optional(),
    endX: tool.schema.number().finite().optional(),
    endY: tool.schema.number().finite().optional(),
    deltaX: tool.schema.number().finite().optional(),
    deltaY: tool.schema.number().finite().optional(),
    tabID: tool.schema.string().optional(),
  };
  const schema = tool.schema.object(args);

  return tool({
    description:
      "Control the active session browser (Desktop Window, Background persistent headless Chrome, pooled Temporary headless Chrome, or an attached Chrome Link tab). Call navigate with an HTTP(S) URL (optional waitUntil: domcontentloaded|load|networkidle and timeoutMs: 100..30000) to open a page; reload, back, and forward also accept waitUntil and timeoutMs. snapshot, screenshot, diagnostics, network, and downloads only inspect an already-open browser and return empty tabs when idle. snapshot traverses Open & Closed Shadow DOM (via CDP AXTree) and visible iframes, prioritizes on-screen controls, supports scope='main' (filtering nav/footer/fixed sidebars) and maxControls (40..200), and returns visible text, viewport bounds, controls with live @e1..@e200 refs, and scope-aware compact snapshotDiff. Prefer snapshot + @eN refs (or CSS/'>>>' shadow/`:has-text(\"...\")`/`:text-is(\"...\")`/`text=...` selectors) with native actions (click, type, select, batch) over ad-hoc DOM-mutating evaluate JS; pass includeSnapshot=true on interactions to get fresh controls + snapshotDiff in one turn (batch early-stops attach one automatically). Use action='batch' with steps (1..8 sequential click/type/select/key/hover/scroll/wait actions) for multi-field forms or wizards. For unlabeled icons/canvas targets when a BYOK vision grounding model is configured, use action='locate' with target='<visual description>' (or target directly on click/hover/type; refine=true for 2x zoom). screenshot supports annotate=true or region={x,y,width,height} for 2x zoomed crops. Use action='network' (optional resourceTypes, excludeUrl, minBodyBytes, includeBody=true, and saveTo under .hoxi/tmp/ for redacted previews) to inspect XHR/Fetch/Document traffic, and action='downloads' (timeoutMs, includeBody=true) to verify downloaded files. Read-only actions (snapshot, screenshot, diagnostics, wait, locate, network, downloads) skip approval; mutations require approval; manual mode blocks agent control.",
    args,
    async execute(input, context) {
      // Strip unknown fields, including any model-supplied scope or manual override.
      const action = schema.parse(input);
      if (["scriptToken", "appId", "scriptKind", "kind", "scriptSha256", "readOnly"].some(key => action[key] !== undefined)) {
        throw new Error("Work App script metadata is only valid inside hoxi_run_workflow");
      }
      if (!context.sessionID || !context.directory) throw new Error("Browser session scope is required");
      const rawBase = process.env.HOXI_BROWSER_URL || process.env.HOXI_GATEWAY_URL;
      if (!rawBase || !process.env.HOXI_BROWSER_TOKEN) {
        throw new Error("Hoxi browser runtime is unavailable");
      }
      context.abort.throwIfAborted();
      if (!readOnlyActions.has(action.action)) {
        await context.ask({
          permission: "hoxi_browser",
          patterns: [action.action + " " + JSON.stringify(action)],
          always: [],
          metadata: { ...action, sessionID: context.sessionID, directory: context.directory },
        });
      }
      context.abort.throwIfAborted();
      const url = new URL(rawBase.replace(/\/$/, "") + "/api/hoxi/browser/action");
      url.searchParams.set("sessionID", context.sessionID);
      url.searchParams.set("directory", context.directory);
      const response = await fetch(url, {
        method: "POST",
        headers: {
          "Content-Type": "application/json",
          "X-Hoxi-Agent": "true",
          Authorization: "Bearer " + process.env.HOXI_BROWSER_TOKEN,
        },
        body: JSON.stringify(action),
        signal: context.abort,
        redirect: "error",
      });
      if (!response.ok) throw new Error(`Hoxi browser HTTP ${response.status}: ${await response.text()}`);
      const { image, ...state } = await response.json();
      return {
        title: "Browser: " + action.action,
        output: JSON.stringify(compactBrowserSnapshotForModel(state)),
        ...(typeof image === "string" && image
          ? {
              attachments: [
                {
                  type: "file",
                  mime: "image/jpeg",
                  filename: "browser.jpg",
                  url: "data:image/jpeg;base64," + image,
                },
              ],
            }
          : {}),
      };
    },
  });
}
