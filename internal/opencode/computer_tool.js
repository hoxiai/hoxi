import { tool } from "./plugin_tool.js";

export function createComputerTool() {
  const coordSpaceSchema = tool.schema.enum(["window", "image", "normalized"]).optional();
  const modifiersSchema = tool.schema.array(tool.schema.enum(["Control", "Alt", "Shift", "Meta"])).max(4).optional();
  const regionSchema = tool.schema.object({
    x: tool.schema.number().finite().min(0).max(16384),
    y: tool.schema.number().finite().min(0).max(16384),
    width: tool.schema.number().finite().min(1).max(16384),
    height: tool.schema.number().finite().min(1).max(16384),
  }).strict().optional();
  const stepSchema = tool.schema.object({
    action: tool.schema.enum(["focus", "move", "click", "drag", "scroll", "type", "key"]),
    elementID: tool.schema.number().int().min(1).max(300).optional(),
    x: tool.schema.number().finite().optional(), y: tool.schema.number().finite().optional(),
    endX: tool.schema.number().finite().optional(), endY: tool.schema.number().finite().optional(),
    coordinateSpace: coordSpaceSchema,
    deltaX: tool.schema.number().int().optional(), deltaY: tool.schema.number().int().optional(),
    button: tool.schema.enum(["left", "right", "middle"]).optional(),
    clickCount: tool.schema.number().int().min(1).max(3).optional(),
    modifiers: modifiersSchema,
    target: tool.schema.string().min(1).max(256).optional(),
    refine: tool.schema.boolean().optional(),
    text: tool.schema.string().max(8192).optional(), key: tool.schema.string().max(128).optional(),
    clear: tool.schema.boolean().optional(),
    paste: tool.schema.boolean().optional(),
    imagePath: tool.schema.string().min(1).max(1024).optional(),
  }).strict();
  const args = {
    action: tool.schema.enum(["status", "apps", "state", "screenshot", "wait", "locate", "menu", "batch", "focus", "move", "click", "drag", "scroll", "type", "key"]),
    app: tool.schema.string().max(256).optional(),
    windowID: tool.schema.string().max(64).optional(),
    observationID: tool.schema.string().max(64).optional(),
    elementID: tool.schema.number().int().min(1).max(300).optional(),
    x: tool.schema.number().finite().optional(), y: tool.schema.number().finite().optional(),
    endX: tool.schema.number().finite().optional(), endY: tool.schema.number().finite().optional(),
    coordinateSpace: coordSpaceSchema,
    deltaX: tool.schema.number().int().optional(), deltaY: tool.schema.number().int().optional(),
    button: tool.schema.enum(["left", "right", "middle"]).optional(),
    clickCount: tool.schema.number().int().min(1).max(3).optional(),
    modifiers: modifiersSchema,
    target: tool.schema.string().min(1).max(256).optional(),
    refine: tool.schema.boolean().optional(),
    text: tool.schema.string().max(8192).optional(), key: tool.schema.string().max(128).optional(),
    clear: tool.schema.boolean().optional(),
    paste: tool.schema.boolean().optional(),
    imagePath: tool.schema.string().min(1).max(1024).optional(),
    seconds: tool.schema.number().finite().min(1).max(60).optional(),
    condition: tool.schema.object({
      kind: tool.schema.enum(["element_present", "element_absent", "text_present", "text_absent", "window_changed", "ui_stable", "badge_changed"]),
      name: tool.schema.string().max(256).optional(),
      role: tool.schema.string().max(80).optional(),
      match: tool.schema.enum(["exact", "contains"]).optional(),
    }).strict().optional(),
    screenshot: tool.schema.boolean().optional(),
    annotate: tool.schema.boolean().optional(),
    ocr: tool.schema.boolean().optional(),
    region: regionSchema,
    menuPath: tool.schema.array(tool.schema.string().min(1).max(128)).min(1).max(6).optional(),
    steps: tool.schema.array(stepSchema).min(1).max(8).optional(),
  };
  const schema = tool.schema.object(args);
  return tool({
    description: "Inspect and control an authorized macOS, Windows, or Linux desktop app. Pass 'app' only on state/screenshot to request a native confirmation for another running app. " +
      "Read the specific window first. Screenshots overlay numbered Set-of-Mark elementID badges by default (pass annotate=false for raw pixels) and automatically fuse local OS OCR text boxes (role='OCRText') when accessibility controls are sparse (pass ocr=true to force). Pass region={x,y,width,height} on screenshot to zoom into a high-resolution crop. " +
      "Prefer targeting visible controls via elementID on click, move, scroll, or type — elementID enables non-intrusive background semantic execution and revalidates changed controls. For unlabeled icons or canvas targets without AX/OCR nodes when a BYOK grounding model is configured, use action='locate' with target='<visual description>' (or pass target directly on click/move/scroll/type; optional refine=true for 2x zoom refinement). When using manual coordinates on a screenshot, pass coordinateSpace='image' (pixel coords on the returned screenshot, including zoomed crops) or coordinateSpace='normalized' (0..1000) so Hoxi scales accurately; default is 'window' (original window bounds). " +
      "Use action='menu' (macOS native AXMenuBar; Windows menus appear directly in window elements) without menuPath to list native app menu bar items, or with menuPath=['File','Save'] to trigger a menu item semantically in the background. Use action='batch' with steps (up to 8 sequential actions sharing one observationID/windowID) for deterministic multi-step forms/workflows; batch stops immediately on UI divergence and returns a fresh observation. Use modifiers=['Meta'|'Control'|'Alt'|'Shift'] on click for modified clicks. " +
      "Input requires desktop approval unless continuous input is enabled. Receipts include dispatchTier, changed, and structured diff (added/removed/valueChanged/focusChanged). Use wait (1..60s, default 5) with condition kinds element_present/element_absent (match='exact'|'contains'), text_present/text_absent, window_changed, ui_stable, or badge_changed (macOS zero-screenshot Dock unread badge wait; windowID optional). " +
      "For type, clear=true replaces existing text; paste=true uses atomic clipboard paste (saving/restoring the user's clipboard) for reliable long or CJK text; imagePath pastes a workspace image file (mutually exclusive with text); key (e.g. Enter or Tab) follows the text/image as part of the same action. Protected apps and password fields are blocked.",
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
