import { tool } from "./plugin_tool.js";

const toolsActions = ["discover", "inspect", "run"];
const MAX_TOOLS_OUTPUT_CHARS = 32 * 1024;

function truncateToolsOutput(raw) {
  if (typeof raw !== "string" || raw.length <= MAX_TOOLS_OUTPUT_CHARS) return raw;
  const headChars = Math.floor((MAX_TOOLS_OUTPUT_CHARS * 2) / 3);
  const tailChars = MAX_TOOLS_OUTPUT_CHARS - headChars;
  const omitted = raw.length - headChars - tailChars;
  return `${raw.slice(0, headChars)}\n... [${omitted} chars of hoxi_tools output omitted for context budget] ...\n${raw.slice(raw.length - tailChars)}`;
}

export function createToolsGatewayTool() {
  const toolsArgs = {
    action: tool.schema.enum(toolsActions).describe("discover | inspect | run"),
    query: tool.schema
      .string()
      .optional()
      .describe("Natural-language search query for discover (e.g. 'amazon reviews', 'ahrefs backlinks', '小红书达人')"),
    category: tool.schema.string().optional().describe("Optional category slug for discover"),
    limit: tool.schema.number().finite().optional().describe("Max results for discover (default 8, max 30)"),
    provider: tool.schema
      .string()
      .optional()
      .describe("Provider slug for inspect or run (e.g. 'apify', 'dataforseo', 'ahrefs')"),
    endpoint: tool.schema
      .string()
      .optional()
      .describe("Endpoint path/id for inspect or run (e.g. '/v3/merchant/amazon/products/live')"),
    body: tool.schema
      .record(tool.schema.string(), tool.schema.unknown())
      .optional()
      .describe("JSON request body for run"),
    queryParams: tool.schema
      .record(tool.schema.string(), tool.schema.unknown())
      .optional()
      .describe("Optional URL query parameters for run"),
    pathParams: tool.schema
      .record(tool.schema.string(), tool.schema.unknown())
      .optional()
      .describe("Optional path parameters for run"),
    wait: tool.schema.boolean().optional().describe("Wait for async job completion on run (default true)"),
  };
  const toolsSchema = tool.schema.object(toolsArgs);

  return tool({
    description:
      "Use the optional cloud tools gateway: discover -> inspect -> run. Run requires approval and may incur charges. Prefer local tools where possible.",
    args: toolsArgs,
    async execute(input, context) {
      const req = toolsSchema.parse(input);
      const token = process.env.HOXI_BROWSER_TOKEN;
      const rawBase = process.env.HOXI_BROWSER_URL;
      if (!token || !rawBase) throw new Error("Hoxi agent bridge is unavailable");
      const url = new URL(rawBase);
      if (!["http:", "https:"].includes(url.protocol) || !["127.0.0.1", "[::1]"].includes(url.hostname) || url.username || url.password || url.search || url.hash) {
        throw new Error("Hoxi agent bridge requires a loopback URL");
      }
      url.pathname = `/api/hoxi/tools/${req.action}`;
      context.abort.throwIfAborted();
      if (req.action === "inspect" && !req.provider) {
        throw new Error("provider is required for hoxi_tools inspect");
      }
      if (req.action === "run") {
        if (!req.provider || !req.endpoint) {
          throw new Error("provider and endpoint are required for hoxi_tools run");
        }
        if (typeof context.ask !== "function") throw new Error("hoxi_tools run requires approval");
        await context.ask({
          permission: "hoxi_tools",
          patterns: [`run ${req.provider} ${req.endpoint}`],
          always: [],
          metadata: { tool: "hoxi_tools", ...req, sessionID: context.sessionID, directory: context.directory },
        });
      }
      context.abort.throwIfAborted();
      const payload = {};
      if (req.action === "discover") {
        if (req.query) payload.query = req.query;
        if (req.category) payload.category = req.category;
        if (req.limit !== undefined) payload.limit = Math.trunc(req.limit);
      } else if (req.action === "inspect") {
        payload.provider = req.provider;
        if (req.endpoint) payload.endpoint = req.endpoint;
      } else {
        payload.provider = req.provider;
        payload.endpoint = req.endpoint;
        if (req.body) payload.body = req.body;
        if (req.queryParams) payload.queryParams = req.queryParams;
        if (req.pathParams) payload.pathParams = req.pathParams;
        if (req.wait !== undefined) payload.wait = req.wait;
      }
      const response = await fetch(url, {
        method: "POST",
        headers: { "Content-Type": "application/json", Authorization: `Bearer ${token}` },
        body: JSON.stringify(payload),
        signal: context.abort,
        redirect: "error",
      });
      if (!response.ok) throw new Error(`Hoxi tools HTTP ${response.status}: ${await response.text()}`);
      const data = await response.json();
      return {
        title: `HoxiTools: ${req.action}${req.provider ? ` (${req.provider})` : ""}`,
        output: truncateToolsOutput(JSON.stringify(data)),
      };
    },
  });
}
