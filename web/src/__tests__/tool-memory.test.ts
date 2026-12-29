import { describe, it, assertEqual, assertTrue } from "./test-harness";
import {
  compactToolPartOutputInPlace,
  forgetSessionToolOutputs,
  getFullToolOutput,
  MAX_INLINE_TOOL_MEDIA_ITEMS,
  MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS,
  MAX_REACTIVE_TOOL_OUTPUT_CHARS,
  releaseToolMemoryCaches,
} from "../store/tool-memory";
import type { ToolPart } from "../services/sse-types";

describe("tool-memory long-session compaction & media bounds", () => {
  it("compacts running, error, and completed stdout/stderr and oversized non-edit inputs while preserving edit diffs", () => {
    const huge = "x".repeat(MAX_REACTIVE_TOOL_OUTPUT_CHARS + 5000);
    const hugeInput = "a".repeat(MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS + 4000);
    const hugeEdit = "b".repeat(MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS + 4000);

    const runningPart: ToolPart = {
      id: "prt_run_1",
      sessionID: "ses_mem_1",
      messageID: "msg_1",
      type: "tool",
      callID: "call_1",
      tool: "bash",
      state: {
        status: "running",
        input: {
          command: "echo hi",
          blob: hugeInput,
          inlineImg: "data:image/png;base64," + "A".repeat(4000),
          oldString: hugeEdit,
        },
        metadata: {
          stdout: huge + "TAIL_MARKER",
          stderr: huge,
        },
        time: { start: 1 },
      },
    };
    compactToolPartOutputInPlace(runningPart);
    assertTrue(
      String(runningPart.state.metadata?.stdout).length <= MAX_REACTIVE_TOOL_OUTPUT_CHARS + 16,
      "running stdout must be bounded"
    );
    assertTrue(
      String(runningPart.state.metadata?.stdout).includes("TAIL_MARKER"),
      "running stdout compaction should preserve tail progress"
    );
    assertTrue(
      String(runningPart.state.input.blob).length < hugeInput.length,
      "oversized non-edit input must be compacted"
    );
    assertTrue(
      String(runningPart.state.input.inlineImg).includes("data URI omitted"),
      "large inline data URI in input must be compacted"
    );
    assertEqual(
      runningPart.state.input.oldString,
      hugeEdit,
      "edit payload keys must remain lossless for diff previews"
    );

    const errorPart: ToolPart = {
      id: "prt_err_1",
      sessionID: "ses_mem_1",
      messageID: "msg_2",
      type: "tool",
      callID: "call_2",
      tool: "mcp",
      state: {
        status: "error",
        input: {},
        error: huge,
        metadata: { stderr: huge },
        time: { start: 1, end: 2 },
      },
    };
    compactToolPartOutputInPlace(errorPart);
    if (errorPart.state.status !== "error") throw new Error("expected error state");
    assertEqual(errorPart.state.error.length, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
    assertEqual(String(errorPart.state.metadata?.stderr).length, MAX_REACTIVE_TOOL_OUTPUT_CHARS);

    forgetSessionToolOutputs(["ses_mem_1"]);
  });

  it("evicts oldest inline data:image tool attachments when exceeding MAX_INLINE_TOOL_MEDIA_ITEMS while keeping HTTP URLs", () => {
    const parts: ToolPart[] = [];
    const total = MAX_INLINE_TOOL_MEDIA_ITEMS + 4;
    for (let i = 0; i < total; i++) {
      const part: ToolPart = {
        id: `prt_shot_${i}`,
        sessionID: "ses_shots",
        messageID: `msg_${i}`,
        type: "tool",
        callID: `call_${i}`,
        tool: "hoxi_browser",
        state: {
          status: "completed",
          input: { action: "screenshot" },
          output: "ok",
          title: "screenshot",
          metadata: {},
          attachments: [
            {
              type: "file",
              mime: "image/jpeg",
              url: "data:image/jpeg;base64," + "Z".repeat(2048),
            },
            {
              type: "file",
              mime: "image/jpeg",
              url: `/api/hoxi/attachments/shot_${i}.jpg`,
            },
          ],
          time: { start: i, end: i + 1 },
        },
      };
      compactToolPartOutputInPlace(part);
      parts.push(part);
    }

    // First 4 inline data URLs must have been evicted, latest retained, and HTTP URLs untouched.
    for (let i = 0; i < 4; i++) {
      const st = parts[i].state;
      if (st.status === "completed") {
        assertEqual(st.attachments?.[0]?.url, "", `inline screenshot ${i} should be evicted`);
        assertEqual(
          st.attachments?.[1]?.url,
          `/api/hoxi/attachments/shot_${i}.jpg`,
          "HTTP attachment URL must never be evicted"
        );
      }
    }
    const last = parts[total - 1].state;
    if (last.status === "completed") {
      assertTrue(
        Boolean(last.attachments?.[0]?.url.startsWith("data:image/jpeg;base64,")),
        "most recent inline screenshot must be retained"
      );
    }

    forgetSessionToolOutputs(["ses_shots"]);
  });

  it("compacts oversized nested MCP Arguments payloads and reclaims active caches under renderer memory pressure", () => {
    const hugeVue = "<template>" + "<div>x</div>".repeat(3000) + "</template>";
    const hugeOut = "o".repeat(MAX_REACTIVE_TOOL_OUTPUT_CHARS + 4000);
    const mcpPart: ToolPart = {
      id: "prt_mcp_nested",
      sessionID: "ses_active",
      messageID: "msg_nested",
      type: "tool",
      callID: "call_nested",
      tool: "call_mcp_tool",
      state: {
        status: "completed",
        input: {
          ServerName: "storeapp-mcp",
          ToolName: "storeapp_theme_private_changeset_save",
          Arguments: {
            storeId: 10,
            sourceFiles: [
              { path: "decor/sections/StoreAboutPage.vue", action: "write", content: hugeVue },
            ],
            previewDataUri: "data:image/png;base64," + "P".repeat(4000),
          },
        },
        output: hugeOut,
        title: "storeapp-mcp:storeapp_theme_private_changeset_save",
        metadata: {},
        attachments: [
          { type: "file", mime: "image/png", url: "data:image/png;base64," + "Q".repeat(2048) },
        ],
        time: { start: 1, end: 2 },
      },
    };
    compactToolPartOutputInPlace(mcpPart);

    const args = mcpPart.state.input.Arguments as {
      sourceFiles: Array<{ content: string }>;
      previewDataUri: string;
    };
    assertTrue(
      args.sourceFiles[0].content.length < hugeVue.length &&
        args.sourceFiles[0].content.includes("chars truncated"),
      "nested MCP sourceFiles[].content must be compacted"
    );
    assertTrue(
      args.previewDataUri.includes("data URI omitted"),
      "nested MCP inline data URI must be compacted"
    );
    assertEqual(getFullToolOutput("prt_mcp_nested"), hugeOut, "full output cached before pressure");

    // Level 1 pressure releases full output cache but preserves recent inline screenshot.
    releaseToolMemoryCaches(false);
    assertEqual(getFullToolOutput("prt_mcp_nested"), undefined, "level 1 pressure must clear full output cache");
    if (mcpPart.state.status === "completed") {
      assertTrue(
        Boolean(mcpPart.state.attachments?.[0]?.url.startsWith("data:image/png;base64,")),
        "level 1 pressure should retain active inline screenshot"
      );
    }

    // Level 2 aggressive pressure also evicts inline screenshot data URIs.
    releaseToolMemoryCaches(true);
    if (mcpPart.state.status === "completed") {
      assertEqual(mcpPart.state.attachments?.[0]?.url, "", "level 2 pressure must evict inline media data URI");
    }
  });
});
