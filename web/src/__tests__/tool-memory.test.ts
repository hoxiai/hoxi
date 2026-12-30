import { describe, it, assertEqual, assertTrue } from "./test-harness";
import {
  compactSettledPartUnderPressure,
  compactToolPartOutputInPlace,
  forgetSessionToolOutputs,
  getFullToolOutput,
  inlineToolMediaRevision,
  MAX_INLINE_TOOL_MEDIA_ITEMS,
  MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS,
  MAX_REACTIVE_TOOL_OUTPUT_CHARS,
  releaseToolMemoryCaches,
} from "../store/tool-memory";
import { estimateTranscriptBytes } from "../store/session-transcripts";
import { resolveToolMediaAttachments } from "../components/timeline/tool-card-helpers";
import { resolvePromotedMediaParts } from "../components/timeline/context-activity-turns";
import { resolveToolRichView } from "../components/timeline/rich-view-spec";
import { resolveTruncatedOutputChars } from "../components/timeline/ToolOutputView";
import { resolveToolFileDiffs } from "../components/timeline/tool-card-state";
import type { ToolPart } from "../services/sse-types";
import type { MessageTurn } from "../store/workspace-state";

describe("tool-memory long-session compaction & media bounds", () => {
  it("keeps tail-only edits and patch inputs lossless and trims non-edit previews only once", () => {
    const prefix = "const a = 1;\n".repeat(200);
    const edit = { oldString: prefix + "old", newString: prefix + "new" };
    const part: ToolPart = {
      id: "prt_tail", sessionID: "ses_tail", messageID: "msg_tail", type: "tool", callID: "call_tail", tool: "edit",
      state: { status: "completed", input: { filePath: "demo.ts", ...edit, extra: [prefix] }, output: "ok", metadata: {},
        title: "Edit", time: { start: 1, end: 2 } },
    };
    const before = resolveToolFileDiffs(part, true, "demo.ts");
    assertEqual(before.length, 1);
    assertEqual(before[0].additions, 1);
    assertTrue(compactSettledPartUnderPressure(part, true));
    assertEqual(JSON.stringify(resolveToolFileDiffs(part, true, "demo.ts")), JSON.stringify(before));
    const preview = (part.state.input.extra as string[])[0];
    assertTrue(preview.includes(`${prefix.length - 2048} chars trimmed`));
    assertTrue(!compactSettledPartUnderPressure(part, true));
    assertEqual((part.state.input.extra as string[])[0], preview);
    const patch = prefix + "@@\n-old\n+new";
    part.state.input = { patch, edits: [{ ...edit }] };
    compactSettledPartUnderPressure(part, true);
    assertEqual(part.state.input.patch, patch);
    assertEqual((part.state.input.edits as typeof edit[])[0].newString, edit.newString);
  });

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

  it("bumps inlineToolMediaRevision on eviction & Level 2 release, bounds error screenshots, and invalidates memos/promoted/bytes caches", () => {
    releaseToolMemoryCaches(true);
    const startRev = inlineToolMediaRevision();
    const bigDataUri = "data:image/png;base64," + "M".repeat(32_000);

    // Error tool part with inline screenshot + HTTP screenshot in metadata.mediaAttachments
    const errorShotPart: ToolPart = {
      id: "prt_err_shot",
      sessionID: "ses_media_rev",
      messageID: "msg_err_shot",
      type: "tool",
      callID: "call_err_shot",
      tool: "hoxi_browser",
      state: {
        status: "error",
        input: { action: "click" },
        error: "element not found",
        metadata: {
          mediaAttachments: [
            { mime: "image/png", url: bigDataUri, filename: "fail.png" },
            { mime: "image/png", url: "/api/hoxi/attachments/fail.png", filename: "fail-http.png" },
          ],
        },
        time: { start: 1, end: 2 },
      },
    };
    compactToolPartOutputInPlace(errorShotPart);
    assertEqual(inlineToolMediaRevision(), startRev, "no eviction yet should not bump revision");

    // Promotable generated image tool with inline data URL
    const imgGenPart: ToolPart = {
      id: "prt_gen_img",
      sessionID: "ses_media_rev",
      messageID: "msg_gen_img",
      type: "tool",
      callID: "call_gen_img",
      tool: "hoxi_image",
      state: {
        status: "completed",
        input: { prompt: "sunset" },
        output: "generated",
        title: "hoxi_image",
        metadata: {},
        attachments: [{ type: "file", mime: "image/png", url: bigDataUri, filename: "sunset.png" }],
        time: { start: 2, end: 3 },
      },
    };
    compactToolPartOutputInPlace(imgGenPart);

    // Seed promotedToolMediaCache and settledToolStateBytes before eviction
    assertEqual(resolvePromotedMediaParts(imgGenPart).length, 1, "promoted media initially cached");
    const turn: MessageTurn = {
      info: { id: "msg_gen_img", sessionID: "ses_media_rev", role: "assistant", time: { created: 1, completed: 3 } },
      parts: [imgGenPart, errorShotPart],
    };
    const bytesBefore = estimateTranscriptBytes([turn], "ses_media_rev");
    assertTrue(bytesBefore > 100_000, "initial transcript bytes include inline base64 screenshots");

    assertEqual(
      resolveToolMediaAttachments(errorShotPart.state).length,
      2,
      "error part initially exposes inline + HTTP attachments"
    );

    try {
      // Level 2 aggressive release evicts inline screenshots on both completed and error parts
      releaseToolMemoryCaches(true);
      assertTrue(inlineToolMediaRevision() > startRev, "Level 2 release must increment inlineToolMediaRevision");
      assertEqual(
        resolveToolMediaAttachments(errorShotPart.state).length,
        1,
        "resolveToolMediaAttachments must drop evicted inline data URL while keeping HTTP URL"
      );
      assertEqual(
        (errorShotPart.state.metadata?.mediaAttachments as Array<{ url: string }>)[0].url,
        "",
        "error metadata inline screenshot must be cleared on Level 2 release"
      );
      assertEqual(
        (errorShotPart.state.metadata?.mediaAttachments as Array<{ url: string }>)[1].url,
        "/api/hoxi/attachments/fail.png",
        "error metadata HTTP screenshot must stay intact"
      );
      assertEqual(
        resolvePromotedMediaParts(imgGenPart).length,
        0,
        "promotedToolMediaCache must invalidate after inlineToolMediaRevision bump"
      );
      const bytesAfter = estimateTranscriptBytes([turn], "ses_media_rev");
      assertTrue(
        bytesAfter < bytesBefore - 100_000,
        "settledToolStateBytes must invalidate and reflect evicted inline media bytes"
      );

      // Eviction via MAX_INLINE_TOOL_MEDIA_ITEMS cap must also bump inlineToolMediaRevision and evict error screenshots
      const revBeforeCap = inlineToolMediaRevision();
      const firstErr: ToolPart = {
        id: "prt_cap_err_0",
        sessionID: "ses_cap_err",
        messageID: "msg_cap_err_0",
        type: "tool",
        callID: "call_cap_err_0",
        tool: "hoxi_computer",
        state: {
          status: "error",
          input: {},
          error: "timeout",
          metadata: { mediaAttachments: [{ mime: "image/jpeg", url: "data:image/jpeg;base64," + "E".repeat(2048) }] },
          time: { start: 1, end: 2 },
        },
      };
      compactToolPartOutputInPlace(firstErr);
      for (let i = 1; i <= MAX_INLINE_TOOL_MEDIA_ITEMS; i++) {
        compactToolPartOutputInPlace({
          id: `prt_cap_err_${i}`,
          sessionID: "ses_cap_err",
          messageID: `msg_cap_err_${i}`,
          type: "tool",
          callID: `call_cap_err_${i}`,
          tool: "hoxi_computer",
          state: {
            status: "error",
            input: {},
            error: "timeout",
            metadata: { mediaAttachments: [{ mime: "image/jpeg", url: "data:image/jpeg;base64," + "E".repeat(2048) }] },
            time: { start: i, end: i + 1 },
          },
        });
      }
      assertTrue(
        inlineToolMediaRevision() > revBeforeCap,
        "boundInlineMediaList eviction must increment inlineToolMediaRevision"
      );
      assertEqual(
        (firstErr.state.metadata?.mediaAttachments as Array<{ url: string }>)[0].url,
        "",
        "oldest error inline screenshot must be evicted past MAX_INLINE_TOOL_MEDIA_ITEMS"
      );
    } finally {
      forgetSessionToolOutputs(["ses_media_rev", "ses_cap_err"]);
      releaseToolMemoryCaches(true);
    }
  });

  it("preserves >32KB hoxi.ui/v1 rich views across output compaction and Level 1 cache release, and flags truncated output", () => {
    const wrappedPayload = JSON.stringify({
      rawDump: "r".repeat(MAX_REACTIVE_TOOL_OUTPUT_CHARS + 8000),
      uiView: {
        title: "Wrapped Store Report",
        promote: true,
        metrics: [{ label: "Orders", value: "142", tone: "ok" }],
      },
    });
    const rootPayload = JSON.stringify({
      schemaVersion: "hoxi.ui/v1",
      title: "Root Rich Catalog",
      entities: Array.from({ length: 30 }, (_, i) => ({
        id: `sku_${i}`,
        title: `Product ${i}`,
        subtitle: "d".repeat(1200),
      })),
      extraRaw: "z".repeat(12_000),
    });
    const mcpPayload = JSON.stringify({
      content: [
        {
          type: "text",
          text: JSON.stringify({
            blob: "m".repeat(MAX_REACTIVE_TOOL_OUTPUT_CHARS + 5000),
            uiView: { title: "MCP Envelope Card", metrics: [{ label: "Status", value: "Live" }] },
          }),
        },
      ],
    });
    const plainOversized = "plain log line\n".repeat(3000);

    const makeCompleted = (id: string, output: string): ToolPart => ({
      id,
      sessionID: "ses_rich_compact",
      messageID: `msg_${id}`,
      type: "tool",
      callID: `call_${id}`,
      tool: "store_report",
      state: {
        status: "completed",
        input: {},
        output,
        title: "store_report",
        metadata: {},
        time: { start: 1, end: 2 },
      },
    });

    const wrappedPart = makeCompleted("prt_rich_wrapped", wrappedPayload);
    const rootPart = makeCompleted("prt_rich_root", rootPayload);
    const mcpPart = makeCompleted("prt_rich_mcp", mcpPayload);
    const plainPart = makeCompleted("prt_plain_big", plainOversized);

    compactToolPartOutputInPlace(wrappedPart);
    compactToolPartOutputInPlace(rootPart);
    compactToolPartOutputInPlace(mcpPart);
    compactToolPartOutputInPlace(plainPart);

    if (
      wrappedPart.state.status !== "completed" ||
      rootPart.state.status !== "completed" ||
      mcpPart.state.status !== "completed" ||
      plainPart.state.status !== "completed"
    ) {
      throw new Error("expected completed states");
    }

    assertEqual(wrappedPart.state.output.length, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
    assertEqual(plainPart.state.metadata.uiView, undefined, "plain text output must not hoist uiView");

    // While full output is still cached, truncation notice must remain suppressed (0)
    assertEqual(
      resolveTruncatedOutputChars(plainPart.id, plainPart.state.metadata),
      0,
      "truncation notice suppressed while full output cache holds full text"
    );

    // Clear full output cache (Level 1 memory pressure) BEFORE resolving rich views
    releaseToolMemoryCaches(false);
    assertEqual(getFullToolOutput(wrappedPart.id), undefined);
    assertEqual(getFullToolOutput(plainPart.id), undefined);

    // After Level 1 cache eviction, truncation notice reports exact omitted char count
    assertEqual(
      resolveTruncatedOutputChars(plainPart.id, plainPart.state.metadata),
      plainOversized.length - MAX_REACTIVE_TOOL_OUTPUT_CHARS,
      "truncation notice activates once full output cache is cleared"
    );

    // All three >32KB hoxi.ui/v1 outputs still resolve cleanly after compaction + Level 1 eviction
    const resolvedWrapped = resolveToolRichView(wrappedPart);
    assertEqual(resolvedWrapped?.title, "Wrapped Store Report");
    assertEqual(resolvedWrapped?.promote, true);
    assertEqual(resolvedWrapped?.metrics?.[0]?.value, "142");

    const resolvedRoot = resolveToolRichView(rootPart);
    assertEqual(resolvedRoot?.title, "Root Rich Catalog");
    assertEqual(resolvedRoot?.entities?.length, 24, "hoisted root rich view preserves bounded 24 entities");

    const resolvedMcp = resolveToolRichView(mcpPart);
    assertEqual(resolvedMcp?.title, "MCP Envelope Card");
    assertEqual(resolvedMcp?.metrics?.[0]?.value, "Live");

    forgetSessionToolOutputs(["ses_rich_compact"]);
  });

  it("preserves >16KB MultiEdit input.edits / input.Edits and input.file_text intact for inline diff previews", () => {
    const hugeOld = "const oldLine = 1;\n".repeat(1100);
    const hugeNew = "const newLine = 2;\n".repeat(1100);
    const hugeFileText = "export const payload = 'hello';\n".repeat(700);
    const hugeNotes = "n".repeat(MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS + 3000);
    assertTrue(hugeOld.length > MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS);
    assertTrue(hugeFileText.length > MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS);

    const multiEditPart: ToolPart = {
      id: "prt_multiedit_big",
      sessionID: "ses_edit_keep",
      messageID: "msg_me",
      type: "tool",
      callID: "call_me",
      tool: "MultiEdit",
      state: {
        status: "completed",
        input: {
          file_path: "src/app.ts",
          edits: [{ old_string: hugeOld, new_string: hugeNew }],
          Edits: [{ old_string: hugeOld, new_string: hugeNew }],
          notes: hugeNotes,
        },
        output: "ok",
        title: "MultiEdit",
        metadata: {},
        time: { start: 1, end: 2 },
      },
    };
    const fileTextPart: ToolPart = {
      id: "prt_filetext_big",
      sessionID: "ses_edit_keep",
      messageID: "msg_ft",
      type: "tool",
      callID: "call_ft",
      tool: "write",
      state: {
        status: "completed",
        input: {
          path: "src/generated.ts",
          file_text: hugeFileText,
          notes: hugeNotes,
        },
        output: "ok",
        title: "write",
        metadata: {},
        time: { start: 1, end: 2 },
      },
    };

    compactToolPartOutputInPlace(multiEditPart);
    compactToolPartOutputInPlace(fileTextPart);

    const edits = multiEditPart.state.input.edits as Array<{ old_string: string; new_string: string }>;
    const capEdits = multiEditPart.state.input.Edits as Array<{ old_string: string; new_string: string }>;
    assertEqual(edits[0].old_string, hugeOld, "input.edits[].old_string must not be truncated");
    assertEqual(edits[0].new_string, hugeNew, "input.edits[].new_string must not be truncated");
    assertEqual(capEdits[0].new_string, hugeNew, "input.Edits[].new_string must not be truncated");
    assertEqual(fileTextPart.state.input.file_text, hugeFileText, "input.file_text must not be truncated");
    assertTrue(
      String(multiEditPart.state.input.notes).includes("chars truncated"),
      "non-edit oversized input fields must still be compacted"
    );

    const multiDiffs = resolveToolFileDiffs(multiEditPart, true, "src/app.ts");
    assertEqual(multiDiffs[0]?.before, hugeOld, "MultiEdit inline diff preview preserves full before text");
    assertEqual(multiDiffs[0]?.after, hugeNew, "MultiEdit inline diff preview preserves full after text");
    const fileDiffs = resolveToolFileDiffs(fileTextPart, true, "src/generated.ts");
    assertEqual(fileDiffs[0]?.after, hugeFileText, "file_text inline diff preview preserves full content");
  });
});
