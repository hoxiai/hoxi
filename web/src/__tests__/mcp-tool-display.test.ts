// web/src/__tests__/mcp-tool-display.test.ts
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import { dictionaries, setLocale } from "../i18n";
import {
  extractDescription,
  extractTargetFile,
  formatToolDisplayName,
  isBrowserTool,
  isEditingTool,
  isMcpTool,
  isReadTool,
  isShellTool,
  kiloToolIconName,
} from "../components/timeline/tool-card-helpers";
import { resolveMcpToolDisplay } from "../components/timeline/mcp-tool-display";
import { summarizeStepTarget } from "../components/timeline/context-activity-summary";
import type { MessagePart } from "../services/sse-types";

type ToolPart = Extract<MessagePart, { type: "tool" }>;

function mkTool(tool: string, state: Partial<ToolPart["state"]> & { status?: ToolPart["state"]["status"] } = {}): ToolPart {
  const status = state.status ?? "completed";
  if (status === "pending") {
    return {
      id: "prt_mcp_1",
      sessionID: "ses_1",
      messageID: "msg_1",
      type: "tool",
      tool,
      callID: "call_mcp_1",
      state: {
        status: "pending",
        input: (state as { input?: Record<string, unknown> }).input ?? {},
        raw: (state as { raw?: string }).raw ?? "",
        ...(state.title ? { title: state.title } : {}),
      },
    };
  }
  if (status === "running") {
    return {
      id: "prt_mcp_1",
      sessionID: "ses_1",
      messageID: "msg_1",
      type: "tool",
      tool,
      callID: "call_mcp_1",
      state: {
        status: "running",
        input: state.input ?? {},
        ...(state.title ? { title: state.title } : {}),
        time: { start: 1 },
      },
    };
  }
  if (status === "error") {
    return {
      id: "prt_mcp_1",
      sessionID: "ses_1",
      messageID: "msg_1",
      type: "tool",
      tool,
      callID: "call_mcp_1",
      state: {
        status: "error",
        input: state.input ?? {},
        error: (state as { error?: string }).error ?? "-32005 RATE_LIMITED MCP write rate limit exceeded",
        ...(state.title ? { title: state.title } : {}),
        time: { start: 1, end: 2 },
      },
    };
  }
  return {
    id: "prt_mcp_1",
    sessionID: "ses_1",
    messageID: "msg_1",
    type: "tool",
    tool,
    callID: "call_mcp_1",
    state: {
      status: "completed",
      input: state.input ?? {},
      output: "ok",
      title: state.title ?? "",
      metadata: {},
      time: { start: 1, end: 2 },
    },
  };
}

describe("MCP tool display", () => {
  it("formats Antigravity call_mcp_tool with tool name, deduplicated server prefix, and key target", () => {
    setLocale("zh-CN");
    const zh = dictionaries["zh-CN"].toolCard;

    const upload = mkTool("call_mcp_tool", {
      status: "error",
      input: {
        ServerName: "work-local-shopark",
        ToolName: "shopark_local_media_upload",
        Arguments: { localPath: "/Users/hugh/Desktop/products/hero-01.jpg", token: "secret-tok-123" },
      },
    });
    assertEqual(formatToolDisplayName(upload.tool, upload), zh.actionMcp);
    assertEqual(extractTargetFile(upload), null);
    assertEqual(extractDescription(upload), "shopark_local_media_upload · hero-01.jpg");
    assertEqual(resolveMcpToolDisplay(upload)?.full, "work-local-shopark / shopark_local_media_upload · hero-01.jpg");
    assertEqual(summarizeStepTarget(upload), "shopark_local_media_upload · hero-01.jpg");

    const saveDraft = mkTool("call_mcp_tool", {
      input: {
        ServerName: "shopark-mcp",
        ToolName: "shopark_product_save_draft",
        Arguments: { title: "\u6237\u5916\u9632\u6c34\u51b2\u950b\u8863", sku: "JK-001" },
      },
    });
    assertEqual(extractDescription(saveDraft), "shopark_product_save_draft · \u6237\u5916\u9632\u6c34\u51b2\u950b\u8863");

    const publish = mkTool("call_mcp_tool", {
      input: {
        ServerName: "shopark-mcp",
        ToolName: "shopark_entity_publish",
        Arguments: { entityType: "product", entityId: 1042 },
      },
    });
    assertEqual(extractDescription(publish), "shopark_entity_publish · product #1042");

    const storeStatus = mkTool("call_mcp_tool", {
      input: {
        ServerName: "shopark-mcp",
        ToolName: "commerce.store.status",
        Arguments: {},
      },
    });
    assertEqual(extractDescription(storeStatus), "shopark-mcp / commerce.store.status");

    const approvalRecord = mkTool("call_mcp_tool", {
      input: {
        ServerName: "work-local-shopark",
        ToolName: "shopark_local_approval_inbox",
        Arguments: { action: "record", entry: { title: "New product publish review", entityType: "product", entityId: 99 } },
      },
    });
    assertEqual(extractDescription(approvalRecord), "shopark_local_approval_inbox · record · New product publish review");
  });

  it("formats Claude/OpenCode mcp__* tools without misclassifying as file edits/reads/shells", () => {
    setLocale("en-US");
    const en = dictionaries["en-US"].toolCard;

    const ghIssue = mkTool("mcp__github__create_issue", {
      input: { owner: "hoxiai", repo: "hoxi", title: "Show concrete MCP tool details" },
    });
    assertTrue(isMcpTool(ghIssue.tool));
    assertEqual(formatToolDisplayName(ghIssue.tool, ghIssue), en.actionMcp);
    assertEqual(extractDescription(ghIssue), "github / create_issue · Show concrete MCP tool details");

    const editLikeMcp = mkTool("mcp__shopark__shopark_product_edit", {
      input: { path: "/remote/product/12", productId: "p-12" },
    });
    assertEqual(isEditingTool(editLikeMcp.tool), false);
    assertEqual(isReadTool("mcp__shopark__order_read"), false);
    assertEqual(isShellTool("mcp__runner__bash_exec"), false);
    assertEqual(extractTargetFile(editLikeMcp), null);
    assertEqual(extractDescription(editLikeMcp), "shopark_product_edit · 12");
  });

  it("formats native mcp_call_tool, mcp_list_tools, pending streaming raw JSON, and redacts secrets", () => {
    setLocale("zh-CN");
    const zh = dictionaries["zh-CN"].toolCard;

    const runningNative = mkTool("mcp_call_tool", {
      status: "running",
      input: {
        server: "postgres",
        tool: "query",
        arguments: { sql: "SELECT count(*) FROM orders" },
      },
    });
    assertEqual(formatToolDisplayName(runningNative.tool, runningNative), zh.actionMcp);
    assertEqual(extractDescription(runningNative), "postgres / query · SELECT count(*) FROM orders");

    const listServer = mkTool("mcp_list_tools", {
      status: "running",
      input: { server: "shopark-mcp", tool: "shopark_product_save_draft" },
    });
    assertEqual(formatToolDisplayName(listServer.tool, listServer), zh.actionMcpList);
    assertEqual(extractDescription(listServer), "shopark-mcp / shopark_product_save_draft");

    const listAllDone = mkTool("mcp_list_tools", {
      status: "completed",
      input: {},
      title: "3 MCP servers",
    });
    assertEqual(extractDescription(listAllDone), "3 MCP servers");

    const pendingRaw = mkTool("call_mcp_tool", {
      status: "pending",
      input: {},
      raw: '{"ServerName":"shopark-mcp","ToolName":"shopark_product_save_draft","Arguments":',
    });
    assertEqual(extractDescription(pendingRaw), "shopark_product_save_draft");

    const secretOnly = mkTool("mcp_call_tool", {
      input: {
        server: "billing",
        tool: "sync",
        arguments: {
          apiKey: "sk-1234567890abcdef123456",
          authorization: "Bearer eyJhbGciOiJIUzI1NiJ9.payload.sig",
          imageBase64: "data:image/png;base64,iVBORw0KGgoAAAANSUhEUg==",
        },
      },
    });
    assertEqual(extractDescription(secretOnly), "billing / sync");
  });

  it("routes built-in Hoxi MCP wrappers (browser, workflow, question) to their dedicated icon and summary", () => {
    setLocale("zh-CN");
    const zh = dictionaries["zh-CN"].toolCard;

    const browserCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-browser",
        ToolName: "hoxi_browser",
        Arguments: { action: "click", selector: "@e3" },
      },
    });
    assertTrue(isBrowserTool(browserCall.tool, browserCall));
    assertEqual(kiloToolIconName(browserCall.tool, browserCall), "window-cursor");
    assertEqual(formatToolDisplayName(browserCall.tool, browserCall), zh.actionBrowser);
    assertEqual(extractDescription(browserCall), "click @e3");

    const workflowCall = mkTool("mcp__hoxi-workflow__hoxi_run_workflow", {
      input: { description: "Batch upload 12 product photos" },
    });
    assertEqual(formatToolDisplayName(workflowCall.tool, workflowCall), zh.actionWorkflow);
    assertEqual(extractDescription(workflowCall), "Batch upload 12 product photos");

    const questionCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-workflow",
        ToolName: "hoxi_ask_question",
        Arguments: { questions: [{ header: "Store currency", question: "Select default settlement currency" }] },
      },
    });
    assertEqual(kiloToolIconName(questionCall.tool, questionCall), "bubble-5");
    assertEqual(formatToolDisplayName(questionCall.tool, questionCall), zh.actionQuestion);
    assertEqual(extractDescription(questionCall), "Store currency");
  });
});
