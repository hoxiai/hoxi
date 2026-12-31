// web/src/__tests__/mcp-tool-display.test.ts
import { assertEqual, assertTrue, describe, it } from "./test-harness";
import { dictionaries, setLocale } from "../i18n";
import {
  extractDescription,
  extractTargetFile,
  formatToolDisplayName,
  isBrowserTool,
  isComputerTool,
  isEditingTool,
  isMcpTool,
  isReadTool,
  isShellTool,
  kiloToolIconName,
} from "../components/timeline/tool-card-helpers";
import { resolveMcpToolDisplay } from "../components/timeline/mcp-tool-display";
import { parseAppMeshToolPayload } from "../components/timeline/AppMeshToolBody";
import { buildMentionSuggestions } from "../components/timeline/composer-mention-helpers";
import { summarizeStepTarget } from "../components/timeline/context-activity-summary";
import {
  extractRawAppMentionIds,
  extractUserTurnAppMentions,
  hasAppMentionSyntax,
  registerAppMentionVisualResolver,
  resolveAppMentionVisual,
  serializeContextEnvelopes,
  splitTextWithAppMentions,
} from "../store/workspace";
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
      output: (state as { output?: string }).output ?? "ok",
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
        ServerName: "work-local-store",
        ToolName: "store_local_media_upload",
        Arguments: { localPath: "/Users/dev/Desktop/products/hero-01.jpg", token: "secret-tok-123" },
      },
    });
    assertEqual(formatToolDisplayName(upload.tool, upload), zh.actionMcp);
    assertEqual(extractTargetFile(upload), null);
    assertEqual(extractDescription(upload), "store_local_media_upload · hero-01.jpg");
    assertEqual(resolveMcpToolDisplay(upload)?.full, "work-local-store / store_local_media_upload · hero-01.jpg");
    assertEqual(summarizeStepTarget(upload), "store_local_media_upload · hero-01.jpg");

    const saveDraft = mkTool("call_mcp_tool", {
      input: {
        ServerName: "store-mcp",
        ToolName: "store_product_save_draft",
        Arguments: { title: "\u6237\u5916\u9632\u6c34\u51b2\u950b\u8863", sku: "JK-001" },
      },
    });
    assertEqual(extractDescription(saveDraft), "store_product_save_draft · \u6237\u5916\u9632\u6c34\u51b2\u950b\u8863");

    const publish = mkTool("call_mcp_tool", {
      input: {
        ServerName: "store-mcp",
        ToolName: "store_entity_publish",
        Arguments: { entityType: "product", entityId: 1042 },
      },
    });
    assertEqual(extractDescription(publish), "store_entity_publish · product #1042");

    const storeStatus = mkTool("call_mcp_tool", {
      input: {
        ServerName: "store-mcp",
        ToolName: "commerce.store.status",
        Arguments: {},
      },
    });
    assertEqual(extractDescription(storeStatus), "store-mcp / commerce.store.status");

    const approvalRecord = mkTool("call_mcp_tool", {
      input: {
        ServerName: "work-local-store",
        ToolName: "store_local_approval_inbox",
        Arguments: { action: "record", entry: { title: "New product publish review", entityType: "product", entityId: 99 } },
      },
    });
    assertEqual(extractDescription(approvalRecord), "store_local_approval_inbox · record · New product publish review");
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

    const editLikeMcp = mkTool("mcp__store__store_product_edit", {
      input: { path: "/remote/product/12", productId: "p-12" },
    });
    assertEqual(isEditingTool(editLikeMcp.tool), false);
    assertEqual(isReadTool("mcp__store__order_read"), false);
    assertEqual(isShellTool("mcp__runner__bash_exec"), false);
    assertEqual(extractTargetFile(editLikeMcp), null);
    assertEqual(extractDescription(editLikeMcp), "store_product_edit · 12");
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
      input: { server: "store-mcp", tool: "store_product_save_draft" },
    });
    assertEqual(formatToolDisplayName(listServer.tool, listServer), zh.actionMcpList);
    assertEqual(extractDescription(listServer), "store-mcp / store_product_save_draft");

    const listAllDone = mkTool("mcp_list_tools", {
      status: "completed",
      input: {},
      title: "3 MCP servers",
    });
    assertEqual(extractDescription(listAllDone), "3 MCP servers");

    const pendingRaw = mkTool("call_mcp_tool", {
      status: "pending",
      input: {},
      raw: '{"ServerName":"store-mcp","ToolName":"store_product_save_draft","Arguments":',
    });
    assertEqual(extractDescription(pendingRaw), "store_product_save_draft");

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

    const computerCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-computer",
        ToolName: "hoxi_computer",
        Arguments: { action: "click", elementID: 7 },
      },
    });
    assertTrue(isComputerTool(computerCall.tool, computerCall));
    assertEqual(kiloToolIconName(computerCall.tool, computerCall), "window-cursor");
    assertEqual(formatToolDisplayName(computerCall.tool, computerCall), zh.actionComputer);
    assertEqual(extractDescription(computerCall), "click #7");

    const computerShot = mkTool("mcp__hoxi-computer__hoxi_computer", {
      input: { action: "screenshot", app: "WeChat" },
    });
    assertTrue(isComputerTool(computerShot.tool, computerShot));
    assertEqual(formatToolDisplayName(computerShot.tool, computerShot), zh.actionComputer);
    assertEqual(extractDescription(computerShot), "screenshot WeChat");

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

    const policyCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-workflow",
        ToolName: "hoxi_policy_status",
        Arguments: { appId: "1688", storeId: "store-1688-default" },
      },
    });
    assertEqual(formatToolDisplayName(policyCall.tool, policyCall), zh.actionPolicyStatus);
    assertEqual(extractDescription(policyCall), "1688 · store-1688-default");

    const appDiscoverCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-app-mesh",
        ToolName: "hoxi_apps_discover",
        Arguments: { appId: "storeapp", capability: "commerce." },
      },
    });
    assertEqual(formatToolDisplayName(appDiscoverCall.tool, appDiscoverCall), zh.actionAppDiscover);
    assertEqual(extractDescription(appDiscoverCall), "storeapp · commerce.");

    const appInvokeCall = mkTool("mcp__hoxi-app-mesh__hoxi_app_invoke", {
      input: {
        targetAppId: "storeapp",
        capability: "commerce.product.import",
        accountRef: "acct_0123456789abcdef",
      },
    });
    assertEqual(formatToolDisplayName(appInvokeCall.tool, appInvokeCall), zh.actionAppInvoke);
    assertEqual(extractDescription(appInvokeCall), "storeapp · commerce.product.import");

    const appAskCall = mkTool("call_mcp_tool", {
      input: {
        ServerName: "hoxi-app-mesh",
        ToolName: "hoxi_app_ask",
        Arguments: {
          targetAppId: "storeapp",
          accessMode: "read",
          goal: "Summarize yesterday unshipped orders",
        },
      },
    });
    assertEqual(kiloToolIconName(appAskCall.tool, appAskCall), "task");
    assertEqual(formatToolDisplayName(appAskCall.tool, appAskCall), zh.actionAppAsk);
    assertEqual(extractDescription(appAskCall), "storeapp · read — Summarize yesterday unshipped orders");
  });

  it("parses structured hoxi-app-mesh tool results safely and supports extension @mention items", () => {
    const askPart = mkTool("call_mcp_tool", {
      input: { ServerName: "hoxi-app-mesh", ToolName: "hoxi_app_ask", Arguments: { targetAppId: "storeapp", goal: "check" } },
      output: JSON.stringify({
        ok: true,
        targetAppId: "storeapp",
        targetApp: "StoreApp",
        accountLabel: "US Store",
        targetSessionId: "ses_target_42",
        accessMode: "read",
        summary: "3 orders pending fulfillment",
        durationMs: 1420,
        pendingApprovalsCount: 1,
      }),
    });
    const parsedAsk = parseAppMeshToolPayload(askPart);
    assertTrue(parsedAsk !== null, "expected parsed hoxi_app_ask payload");
    assertEqual(parsedAsk!.kind, "hoxi_app_ask");
    assertEqual(parsedAsk!.targetApp, "StoreApp");
    assertEqual(parsedAsk!.accountLabel, "US Store");
    assertEqual(parsedAsk!.targetSessionId, "ses_target_42");
    assertEqual(parsedAsk!.pendingApprovalsCount, 1);

    const invokePart = mkTool("mcp__hoxi-app-mesh__hoxi_app_invoke", {
      input: { targetAppId: "storeapp", capability: "commerce.product.import" },
      output: JSON.stringify({
        ok: true,
        targetAppId: "storeapp",
        capability: "commerce.product.import",
        access: "write_draft",
        uiTarget: { deepLink: "hoxi://app/storeapp/products", tabId: "products" },
        entityUris: ["hoxi://workspace/product/lamp", "https://evil.example/ignored"],
        result: { draftId: "drf_1" },
      }),
    });
    const parsedInvoke = parseAppMeshToolPayload(invokePart);
    assertTrue(parsedInvoke !== null, "expected parsed hoxi_app_invoke payload");
    assertEqual(parsedInvoke!.uiTarget?.appId, "storeapp");
    assertEqual(parsedInvoke!.uiTarget?.tabId, "products");
    assertEqual(parsedInvoke!.entityUris?.length, 1);

    const evilLinkPart = mkTool("mcp__hoxi-app-mesh__hoxi_app_invoke", {
      input: { targetAppId: "storeapp", capability: "commerce.product.import" },
      output: JSON.stringify({
        ok: true,
        targetAppId: "storeapp",
        uiTarget: { deepLink: "javascript:alert(1)" },
      }),
    });
    assertEqual(parseAppMeshToolPayload(evilLinkPart)?.uiTarget, undefined);

    const suggestions = buildMentionSuggestions({
      query: "store",
      subagents: [],
      extraItems: [
        {
          type: "app",
          label: "@app:storeapp",
          detail: "StoreApp",
          insertText: "@app:storeapp ",
          app: { id: "storeapp", name: "StoreApp", delegateEnabled: true, capabilityCount: 2 },
        },
      ],
      contextItems: [{ type: "context", label: "@changes", detail: "Changes", insertText: "@changes " }],
      files: [],
    });
    assertEqual(suggestions[0]?.type, "app");
    assertEqual(suggestions[0]?.label, "@app:storeapp");
    assertEqual(suggestions[0]?.app?.delegateEnabled, true);
  });

  it("splits and resolves @app:<id> mentions across ASCII/CJK boundaries while ignoring emails and quotes", () => {
    const cjkLet = "\u8ba9";
    const cjkEdit = "\u5e2e\u6211\u526a\u8f91\uff0c\u518d\u770b";
    const cjkPlease = "\u8bf7";
    const cjkSync = "\u526a\u7247\u5e76\u540c\u6b65";
    const cjkDelegate = "\u59d4\u6258";
    const cjkHandle = "\u5904\u7406";
    assertTrue(hasAppMentionSyntax(`${cjkLet}@app:videoapp${cjkEdit}@app:storeapp.`));
    assertTrue(!hasAppMentionSyntax("contact user@app:storeapp or foo@bar.com"));

    assertEqual(
      extractRawAppMentionIds(`${cjkLet}@app:videoapp${cjkEdit}@app:storeapp. ${cjkLet}@app:videoapp`).join(","),
      "videoapp,storeapp"
    );

    const segments = splitTextWithAppMentions(`${cjkPlease}@app:videoapp${cjkSync}@app:storeapp.`);
    assertEqual(segments.length, 5);
    assertEqual(segments[0].type, "text");
    assertEqual(segments[0].text, cjkPlease);
    assertEqual(segments[1].type, "app");
    assertEqual(segments[1].text, "@app:videoapp");
    assertEqual(segments[1].appId, "videoapp");
    assertEqual(segments[2].text, cjkSync);
    assertEqual(segments[3].type, "app");
    assertEqual(segments[3].text, "@app:storeapp");
    assertEqual(segments[4].text, ".");

    const quotedPrompt = serializeContextEnvelopes(
      [{ version: 1, items: [{ kind: "quote", title: "Note", content: "@app:quotedapp should be ignored" }] }],
      `${cjkDelegate}@app:videoapp${cjkHandle}`
    );
    const turnApps = extractUserTurnAppMentions([
      { id: "p1", sessionID: "ses_1", messageID: "msg_1", type: "text", text: quotedPrompt },
    ]);
    assertEqual(turnApps.join(","), "videoapp");

    const unregister = registerAppMentionVisualResolver("test-resolver", (appId) =>
      appId === "videoapp"
        ? { appId: "videoapp", name: "VideoApp", iconGlyph: "V", delegateEnabled: true, status: "ready" }
        : null
    );
    try {
      assertEqual(resolveAppMentionVisual("videoapp")?.name, "VideoApp");
      assertEqual(resolveAppMentionVisual("unknown"), null);
    } finally {
      unregister();
    }
    assertEqual(resolveAppMentionVisual("videoapp"), null);
  });
});
