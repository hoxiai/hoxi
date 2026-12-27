// web/src/__tests__/rich-views.test.ts
import { assertDeepEqual, assertEqual, assertTrue as assert, describe, it } from "./test-harness";
import type { MessagePart, ToolPart } from "../services/sse-types";
import {
  registerToolRichViewResolver,
  type StructuredRichViewSpec,
} from "../store/rich-view-registry";
import {
  parseHoxiContextPrompt,
  serializeContextEnvelopes,
} from "../store/context-protocol";
import {
  isRichCardsCodeBlockLang,
  isRichMetricsCodeBlockLang,
} from "../store/document-viewer";
import {
  buildContextEnvelopeFromEntities,
  buildContextEnvelopeFromImages,
  buildContextEnvelopeFromMetric,
  extractExplicitToolUiView,
  extractMarkdownParagraphGallery,
  extractSingleMarkdownImage,
  formatRichViewToReadableMarkdown,
  isSafePortalImageSrc,
  normalizeStructuredRichView,
  parseRichMarkdownBlock,
  replaceRichFencesForReadableExport,
  resolveToolRichView,
  richEntitiesToTable,
  sanitizeRichLinkURL,
  sanitizeRichMediaURL,
} from "../components/timeline/rich-view-spec";
import {
  filterVisibleTurnRenderItems,
  groupAssistantParts,
  isLiveTailActivityGroupIndex,
  stabilizeTurnRenderItems,
} from "../components/timeline/context-activity-turns";

function makeToolPart(
  id: string,
  tool: string,
  output: string,
  metadata?: Record<string, unknown>,
  attachments?: Array<{ url: string; mime: string; filename?: string }>
): ToolPart {
  return {
    id,
    callID: `call_${id}`,
    sessionID: "ses_rich_1",
    messageID: "msg_rich_1",
    type: "tool",
    tool,
    state: {
      status: "completed",
      input: {},
      output,
      title: tool,
      metadata: metadata ?? {},
      time: { start: 100, end: 200 },
      ...(attachments ? { attachments } : {}),
    },
  };
}

describe("rich views — URL sanitization, schema bounds & Markdown parsers", () => {
  it("sanitizes link and media URLs strictly", () => {
    assertEqual(sanitizeRichLinkURL("https://example.com/p/1"), "https://example.com/p/1");
    assertEqual(sanitizeRichLinkURL("http://127.0.0.1:8080/preview"), "http://127.0.0.1:8080/preview");
    assertEqual(sanitizeRichLinkURL("javascript:alert(1)"), undefined);
    assertEqual(sanitizeRichLinkURL("data:text/html,<script>1</script>"), undefined);
    assertEqual(sanitizeRichLinkURL("file:///etc/passwd"), undefined);
    assertEqual(sanitizeRichLinkURL("https://example.com/\nfoo"), undefined);

    assertEqual(sanitizeRichMediaURL("https://cdn.example.com/a.webp"), "https://cdn.example.com/a.webp");
    assertEqual(sanitizeRichMediaURL("/api/hoxi/attachments/att_1"), "/api/hoxi/attachments/att_1");
    assertEqual(sanitizeRichMediaURL("data:image/png;base64,iVBORw0KGgo="), "data:image/png;base64,iVBORw0KGgo=");
    assertEqual(sanitizeRichMediaURL("assets/hero.png"), "assets/hero.png");
    assertEqual(sanitizeRichMediaURL("../secret.png"), undefined);
    assertEqual(sanitizeRichMediaURL("javascript:alert(1)"), undefined);
    assertEqual(sanitizeRichMediaURL("data:text/html;base64,PHNjcmlwdD4="), undefined);

    // Portal image allowlist blocks desktop-only file/attachment routes and SVG data URLs
    assertEqual(isSafePortalImageSrc("https://cdn.example.com/a.webp"), true);
    assertEqual(isSafePortalImageSrc("/api/hoxi/collab/portal/attachments/att_1"), true);
    assertEqual(isSafePortalImageSrc("/api/hoxi/work/joined/j1/proxy/attachments/att_2"), true);
    assertEqual(isSafePortalImageSrc("data:image/png;base64,iVBORw0KGgo="), true);
    assertEqual(isSafePortalImageSrc("/api/hoxi/file/content?path=.env"), false);
    assertEqual(isSafePortalImageSrc("/api/hoxi/attachments/att_desktop"), false);
    assertEqual(isSafePortalImageSrc("data:image/svg+xml,<svg/>"), false);
    assertEqual(isSafePortalImageSrc("data:image/svg+xml;base64,PHN2Zz4="), false);
    assertEqual(isSafePortalImageSrc("/api/hoxi/collab/portal/attachments/../../secret"), false);
    assertEqual(isSafePortalImageSrc("assets/hero.png"), false);
  });

  it("parses hoxi-cards and hoxi-metrics fenced blocks and enforces safe bounds", () => {
    assert(isRichCardsCodeBlockLang("hoxi-cards"), "hoxi-cards recognized");
    assert(isRichCardsCodeBlockLang("cards"), "cards recognized");
    assert(isRichMetricsCodeBlockLang("hoxi-metrics"), "hoxi-metrics recognized");
    assert(isRichMetricsCodeBlockLang("metrics"), "metrics recognized");

    const cardsSpec = parseRichMarkdownBlock(
      "hoxi-cards",
      JSON.stringify({
        title: "Top Picks",
        badge: "Verified",
        badgeTone: "success",
        entities: [
          {
            id: "sku-1",
            title: "Cotton Hoodie",
            subtitle: "420g heavyweight",
            badge: "Ready",
            badgeTone: "ok",
            thumbnailUrl: "https://cdn.example.com/hoodie.jpg",
            url: "javascript:alert(1)",
            metrics: [
              { label: "Price", value: "$39.90", tone: "primary" },
              { label: "Margin", value: "42%", tone: "positive" },
            ],
            tags: ["Bestseller"],
          },
        ],
      })
    );
    assert(cardsSpec !== null, "cards block parsed");
    assertEqual(cardsSpec!.title, "Top Picks");
    assertEqual(cardsSpec!.badgeTone, "ok");
    assertEqual(cardsSpec!.entities?.length, 1);
    assertEqual(cardsSpec!.entities?.[0].url, undefined, "unsafe entity URL stripped");
    assertEqual(cardsSpec!.entities?.[0].metrics?.[0].tone, "accent");
    assertEqual(cardsSpec!.entities?.[0].metrics?.[1].tone, "ok");

    const table = richEntitiesToTable(cardsSpec!.entities!);
    assert(table !== null, "entities convert to table");
    assertEqual(table!.headers.includes("Price"), true);
    assertEqual(table!.rows[0][0], "Cotton Hoodie");

    const metricArray = parseRichMarkdownBlock(
      "hoxi-metrics",
      JSON.stringify([
        { label: "Revenue", value: "$12,400", delta: "+18%", tone: "ok" },
        { label: "ROAS", value: "3.4x", tone: "accent" },
      ])
    );
    assert(metricArray !== null, "metric array shorthand parsed");
    assertEqual(metricArray!.metrics?.length, 2);

    // Reject malformed or empty JSON
    assertEqual(parseRichMarkdownBlock("hoxi-cards", "{bad json"), null);
    assertEqual(normalizeStructuredRichView({ title: "Empty only" }), null);

    // Enforce bounded item counts
    const huge = normalizeStructuredRichView({
      entities: Array.from({ length: 40 }, (_, i) => ({ title: `Item ${i + 1}` })),
      metrics: Array.from({ length: 20 }, (_, i) => ({ label: `M${i}`, value: String(i) })),
    });
    assertEqual(huge?.entities?.length, 24);
    assertEqual(huge?.metrics?.length, 12);
  });

  it("detects multi-image and single-image Markdown paragraphs cleanly", () => {
    const gallery = extractMarkdownParagraphGallery(
      "![Front](https://cdn.example.com/1.png)\n![Back](https://cdn.example.com/2.png)"
    );
    assert(gallery !== null, "two consecutive images form gallery");
    assertEqual(gallery!.length, 2);
    assertEqual(gallery![0].alt, "Front");

    assertEqual(
      extractMarkdownParagraphGallery("Compare ![Front](https://cdn.example.com/1.png) and ![Back](https://cdn.example.com/2.png)"),
      null,
      "prose mixed with images stays normal paragraph"
    );
    assertEqual(
      extractMarkdownParagraphGallery("![Bad](javascript:alert(1)) ![Ok](https://cdn.example.com/2.png)"),
      null,
      "unsafe image URL rejected"
    );

    const single = extractSingleMarkdownImage("![Main](assets/main.png)");
    assert(single !== null && single.src === "assets/main.png", "single image paragraph extracted");
    assertEqual(extractSingleMarkdownImage("Text ![Main](assets/main.png)"), null);
  });
});

describe("rich views — tool resolution, promotion, gallery grouping & hoxi-context round-trip", () => {
  it("prioritizes explicit uiView over registered resolvers and promotes up to 2 cards", () => {
    const unregister = registerToolRichViewResolver(
      "test-fallback-resolver",
      (part) => {
        if (part.tool !== "custom_lookup") return null;
        return {
          schemaVersion: "hoxi.ui/v1",
          title: "Fallback View",
          promote: true,
          metrics: [{ label: "Count", value: "9" }],
        };
      },
      5
    );
    try {
      const explicitPart = makeToolPart(
        "t_exp",
        "custom_lookup",
        JSON.stringify({
          uiView: {
            title: "Explicit View",
            promote: true,
            metrics: [{ label: "Score", value: "98" }],
          },
        })
      );
      const fallbackPart = makeToolPart("t_fb", "custom_lookup", JSON.stringify({ raw: true }));
      const thirdPart = makeToolPart(
        "t_3",
        "other_tool",
        JSON.stringify({
          uiView: { title: "Third Promoted", promote: true, metrics: [{ label: "X", value: "3" }] },
        })
      );
      const nonPromoted = makeToolPart(
        "t_np",
        "non_promoted",
        JSON.stringify({
          uiView: { title: "Inline Only", promote: false, metrics: [{ label: "Y", value: "1" }] },
        })
      );

      assertEqual(resolveToolRichView(explicitPart)?.title, "Explicit View");
      assertEqual(resolveToolRichView(fallbackPart)?.title, "Fallback View");
      assertEqual(extractExplicitToolUiView(nonPromoted.state.status === "completed" ? nonPromoted.state.output : "")?.promote, false);

      const grouped = groupAssistantParts([explicitPart, fallbackPart, thirdPart, nonPromoted]);
      const richItems = grouped.filter((it) => it.kind === "rich-view");
      assertEqual(richItems.length, 2, "at most 2 promoted rich views per activity group");
      if (richItems[0].kind === "rich-view" && richItems[1].kind === "rich-view") {
        assertEqual(richItems[0].spec.title, "Fallback View");
        assertEqual(richItems[1].spec.title, "Third Promoted");
      }

      const stabilized = stabilizeTurnRenderItems(grouped, groupAssistantParts([explicitPart, fallbackPart, thirdPart, nonPromoted]));
      assert(stabilized === grouped, "stabilizeTurnRenderItems preserves identity for rich-view items");
    } finally {
      unregister();
    }
  });

  it("collapses >= 2 consecutive image file parts into a media-gallery while keeping single image as single", () => {
    const imgTool = makeToolPart(
      "t_img",
      "hoxi_image",
      "done",
      {},
      [
        { url: "/api/hoxi/attachments/img_1", mime: "image/png", filename: "v1.png" },
        { url: "/api/hoxi/attachments/img_2", mime: "image/png", filename: "v2.png" },
      ]
    );
    const grouped = groupAssistantParts([imgTool]);
    assertEqual(grouped.length, 2);
    assertEqual(grouped[0].kind, "activity-group");
    assertEqual(grouped[1].kind, "media-gallery");
    if (grouped[1].kind === "media-gallery") {
      assertEqual(grouped[1].parts.length, 2);
    }

    const singleFile: MessagePart = {
      id: "f_one",
      sessionID: "ses_rich_1",
      messageID: "msg_rich_1",
      type: "file",
      mime: "image/png",
      filename: "solo.png",
      url: "/api/hoxi/attachments/solo",
    };
    const soloGrouped = groupAssistantParts([singleFile]);
    assertEqual(soloGrouped.length, 1);
    assertEqual(soloGrouped[0].kind, "single");
  });

  it("round-trips entity, gallery, and metric selections through hoxi-context v1 and formats readable exports", () => {
    const entityEnv = buildContextEnvelopeFromEntities(
      [
        {
          id: "p-42",
          title: "Insulated Bottle",
          subtitle: "750ml",
          badge: "Ready",
          entityType: "product",
          metrics: [{ label: "Price", value: "$24.90" }],
          ref: { id: "p-42", uri: "hoxi://catalog/p-42", resolve: { mcpTool: "catalog_get" } },
        },
      ],
      { appId: "catalog", appName: "Catalog" }
    );
    const serialized = `${serializeContextEnvelopes([entityEnv])}\n\nCompare margins`;
    const parsed = parseHoxiContextPrompt(serialized);
    assert(parsed.hasContext, "serialized envelope parses back");
    assertEqual(parsed.envelopes[0].items[0].title, "Insulated Bottle");
    assertEqual(parsed.envelopes[0].items[0].ref?.resolve?.mcpTool, "catalog_get");
    assertEqual(parsed.bodyText, "Compare margins");

    const imgEnv = buildContextEnvelopeFromImages([
      { id: "img-a", src: "https://cdn.example.com/a.png", alt: "Hero A" },
    ]);
    assertEqual(imgEnv.items[0].entityType, "image");
    assertEqual(imgEnv.items[0].title, "Hero A");

    const metricEnv = buildContextEnvelopeFromMetric(
      { label: "7d Revenue", value: "$4,820", delta: "+12%" },
      "Store Overview"
    );
    assertEqual(metricEnv.items[0].kind, "snapshot");
    assertEqual(metricEnv.items[0].title, "Store Overview · 7d Revenue");

    const md = [
      "Summary:",
      "```hoxi-cards",
      JSON.stringify({
        title: "Candidates",
        entities: [{ title: "Item A", badge: "Top", metrics: [{ label: "Price", value: "$19" }] }],
      }),
      "```",
    ].join("\n");
    const exported = replaceRichFencesForReadableExport(md);
    assert(!exported.includes("```hoxi-cards"), "rich fence converted for export");
    assert(exported.includes("**Candidates**") && exported.includes("**Item A** [Top]"), "readable export preserves key info");
  });

  it("renders gallery-only and qrImage-only rich blocks to readable Markdown without falling back to raw JSON", () => {
    const galleryMd = [
      "Assets:",
      "```hoxi-cards",
      JSON.stringify({
        gallery: [
          {
            src: "https://cdn.example.com/front.png",
            alt: "Front [v1]",
            caption: "Hero angle",
            badge: "HD",
          },
          "https://cdn.example.com/back.png",
        ],
      }),
      "```",
    ].join("\n");
    const exportedGallery = replaceRichFencesForReadableExport(galleryMd);
    assert(!exportedGallery.includes("```hoxi-cards"), "gallery-only block must not fall back to raw JSON fence");
    assert(
      exportedGallery.includes("- ![Front v1](https://cdn.example.com/front.png) — [HD] Hero angle"),
      "gallery item preserves alt, badge, and caption"
    );
    assert(
      exportedGallery.includes("- ![Image 2](https://cdn.example.com/back.png)"),
      "bare gallery image URL gets readable fallback alt"
    );

    const qrMd = [
      "Receipt:",
      "```hoxi-cards",
      JSON.stringify({
        qrImage: {
          src: "data:image/png;base64,iVBORw0KGgo=",
          label: "Scan to pay",
          caption: "Order #42",
        },
      }),
      "```",
    ].join("\n");
    const exportedQr = replaceRichFencesForReadableExport(qrMd);
    assert(!exportedQr.includes("```hoxi-cards"), "qrImage-only block must not fall back to raw JSON fence");
    assert(
      exportedQr.includes("**Scan to pay** — Order #42") &&
        exportedQr.includes("![Scan to pay](data:image/png;base64,iVBORw0KGgo=)"),
      "qrImage export includes label, caption, and Markdown image"
    );

    const minimalQr = formatRichViewToReadableMarkdown({
      schemaVersion: "hoxi.ui/v1",
      qrImage: { src: "https://cdn.example.com/qr.png" },
    });
    assertEqual(minimalQr, "![QR Code](https://cdn.example.com/qr.png)");
  });

  it("keeps isLiveTailActivityGroupIndex true when only promoted rich-view or synthetic media follow", () => {
    const richTool = makeToolPart(
      "t_live_rich",
      "shopark_briefing",
      JSON.stringify({
        uiView: { title: "Patrol Briefing", promote: true, metrics: [{ label: "Alerts", value: "3" }] },
      })
    );
    const singleImgTool = makeToolPart(
      "t_live_img_one",
      "hoxi_image",
      "done",
      {},
      [{ url: "/api/hoxi/attachments/one", mime: "image/png", filename: "one.png" }]
    );
    const galleryTool = makeToolPart(
      "t_live_img_two",
      "hoxi_image",
      "done",
      {},
      [
        { url: "/api/hoxi/attachments/g1", mime: "image/png", filename: "g1.png" },
        { url: "/api/hoxi/attachments/g2", mime: "image/png", filename: "g2.png" },
      ]
    );
    const plainTool = makeToolPart("t_live_plain", "bash", "ok");
    const visibleText: MessagePart = {
      id: "txt_after",
      sessionID: "ses_rich_1",
      messageID: "msg_rich_1",
      type: "text",
      text: "## Final Report\nHere is the substantive report after completing all steps.",
    };
    const realFile: MessagePart = {
      id: "file_real",
      sessionID: "ses_rich_1",
      messageID: "msg_rich_1",
      type: "file",
      mime: "image/png",
      filename: "manual.png",
      url: "/api/hoxi/attachments/manual",
    };

    const withRich = groupAssistantParts([richTool, plainTool]);
    assertDeepEqual(withRich.map((i) => i.kind), ["activity-group", "rich-view"]);
    assertEqual(isLiveTailActivityGroupIndex(withRich, 0), true);
    assertEqual(isLiveTailActivityGroupIndex(withRich, 1), false);
    assertEqual(isLiveTailActivityGroupIndex(withRich, -1), false);
    assertEqual(isLiveTailActivityGroupIndex(withRich, 2), false);

    const withSingleMedia = groupAssistantParts([singleImgTool]);
    assertDeepEqual(withSingleMedia.map((i) => i.kind), ["activity-group", "single"]);
    assertEqual(isLiveTailActivityGroupIndex(withSingleMedia, 0), true);

    const withGalleryAndRich = groupAssistantParts([galleryTool, richTool]);
    assertDeepEqual(withGalleryAndRich.map((i) => i.kind), ["activity-group", "media-gallery", "rich-view"]);
    assertEqual(isLiveTailActivityGroupIndex(withGalleryAndRich, 0), true);

    const closedByText = groupAssistantParts([richTool, visibleText]);
    assertDeepEqual(closedByText.map((i) => i.kind), ["activity-group", "rich-view", "single"]);
    assertEqual(isLiveTailActivityGroupIndex(closedByText, 0), false);

    const closedByRealFile = groupAssistantParts([richTool, realFile]);
    assertDeepEqual(closedByRealFile.map((i) => i.kind), ["activity-group", "rich-view", "single"]);
    assertEqual(isLiveTailActivityGroupIndex(closedByRealFile, 0), false);

    // Mixed media-gallery containing a synthetic promoted image + a non-synthetic file ends the activity group
    const mixedGallery = groupAssistantParts([singleImgTool, realFile]);
    assertDeepEqual(mixedGallery.map((i) => i.kind), ["activity-group", "media-gallery"]);
    assertEqual(isLiveTailActivityGroupIndex(mixedGallery, 0), false);

    const secondRichTool = makeToolPart(
      "t_live_rich_2",
      "shopark_briefing",
      JSON.stringify({
        uiView: { title: "Second Briefing", promote: true, metrics: [{ label: "Open", value: "1" }] },
      })
    );
    const twoGroups = groupAssistantParts([richTool, visibleText, secondRichTool]);
    assertDeepEqual(
      twoGroups.map((i) => i.kind),
      ["activity-group", "rich-view", "single", "activity-group", "rich-view"]
    );
    assertEqual(isLiveTailActivityGroupIndex(twoGroups, 0), false);
    assertEqual(isLiveTailActivityGroupIndex(twoGroups, 3), true);

    // Unrelated promoted rich-view whose source part ID is not in the group does not count as its tail
    assertEqual(
      isLiveTailActivityGroupIndex(
        [
          { kind: "activity-group", parts: [plainTool] },
          {
            kind: "rich-view",
            partID: "unrelated#rich",
            spec: { schemaVersion: "hoxi.ui/v1", metrics: [{ label: "A", value: "1" }] },
          },
        ],
        0
      ),
      false
    );
  });

  it("defers promoted rich-view cards for a running live tail activity group and restores them once it finishes", () => {
    const earlyRichTool = makeToolPart(
      "t_early_rich",
      "shopark_inbox",
      JSON.stringify({
        uiView: { title: "Approval Inbox", promote: true, metrics: [{ label: "Pending", value: "4" }] },
      })
    );
    const galleryTool = makeToolPart(
      "t_mid_gallery",
      "hoxi_image",
      "done",
      {},
      [
        { url: "/api/hoxi/attachments/m1", mime: "image/png", filename: "m1.png" },
        { url: "/api/hoxi/attachments/m2", mime: "image/png", filename: "m2.png" },
      ]
    );
    const runningStep: ToolPart = {
      id: "t_running_step",
      callID: "call_running",
      sessionID: "ses_rich_1",
      messageID: "msg_rich_1",
      type: "tool",
      tool: "bash",
      state: { status: "running", input: { command: "npm test" }, time: { start: 300 } },
    };

    // groupAssistantParts itself preserves promoted rich-view grouping semantics,
    // and ToolCard inline resolution remains unaffected.
    const rawWhileRunning = groupAssistantParts([earlyRichTool, galleryTool, runningStep]);
    assertDeepEqual(rawWhileRunning.map((i) => i.kind), ["activity-group", "media-gallery", "rich-view"]);
    assertEqual(resolveToolRichView(earlyRichTool)?.title, "Approval Inbox");

    // While live tail is running: rich-view is deferred, multi-image gallery stays promoted,
    // and the activity group remains recognized as the live tail group.
    const liveVisible = filterVisibleTurnRenderItems(rawWhileRunning, true);
    assertDeepEqual(liveVisible.map((i) => i.kind), ["activity-group", "media-gallery"]);
    assertEqual(isLiveTailActivityGroupIndex(liveVisible, 0), true);

    const stabilizedLive = stabilizeTurnRenderItems(
      liveVisible,
      filterVisibleTurnRenderItems(groupAssistantParts([earlyRichTool, galleryTool, runningStep]), true)
    );
    assert(stabilizedLive === liveVisible, "stabilizeTurnRenderItems keeps array identity while rich-view is deferred");

    // Once the turn is no longer busy, the deferred rich-view is shown and prior group/gallery identities are kept.
    const completedVisible = stabilizeTurnRenderItems(
      stabilizedLive,
      filterVisibleTurnRenderItems(rawWhileRunning, false)
    );
    assertDeepEqual(completedVisible.map((i) => i.kind), ["activity-group", "media-gallery", "rich-view"]);
    assert(completedVisible[0] === stabilizedLive[0], "activity-group reference preserved on completion");
    assert(completedVisible[1] === stabilizedLive[1], "media-gallery reference preserved on completion");

    // When visible text follows while still busy, the earlier group has ended so its rich-view appears immediately.
    const streamingText: MessagePart = {
      id: "txt_stream",
      sessionID: "ses_rich_1",
      messageID: "msg_rich_1",
      type: "text",
      text: "## Phase 1 Summary\nDetailed findings from the completed inspection.",
    };
    const busyWithText = stabilizeTurnRenderItems(
      stabilizedLive,
      filterVisibleTurnRenderItems(
        groupAssistantParts([earlyRichTool, galleryTool, runningStep, streamingText]),
        true
      )
    );
    assertDeepEqual(busyWithText.map((i) => i.kind), ["activity-group", "media-gallery", "rich-view", "single"]);
    assertEqual(isLiveTailActivityGroupIndex(busyWithText, 0), false);
    assert(busyWithText[0] === stabilizedLive[0], "activity-group reference preserved when text follows");
    assert(busyWithText[1] === stabilizedLive[1], "media-gallery reference preserved when text follows");

    // Streaming delta on the trailing text keeps both activity-group and rich-view references stable.
    const streamingTextNext: MessagePart = { ...streamingText, text: "Summary of findings... updated." };
    const busyWithTextDelta = stabilizeTurnRenderItems(
      busyWithText,
      filterVisibleTurnRenderItems(
        groupAssistantParts([earlyRichTool, galleryTool, runningStep, streamingTextNext]),
        true
      )
    );
    assert(busyWithTextDelta[0] === busyWithText[0], "activity-group ref stable across text delta");
    assert(busyWithTextDelta[1] === busyWithText[1], "media-gallery ref stable across text delta");
    assert(busyWithTextDelta[2] === busyWithText[2], "rich-view ref stable across text delta");

    // Multi-phase busy turn: completed earlier group's rich-view stays visible while new tail group defers its rich-view.
    const secondRichTool = makeToolPart(
      "t_second_rich",
      "shopark_inbox",
      JSON.stringify({
        uiView: { title: "Second Inbox", promote: true, metrics: [{ label: "Pending", value: "2" }] },
      })
    );
    const multiPhase = filterVisibleTurnRenderItems(
      groupAssistantParts([earlyRichTool, streamingText, secondRichTool]),
      true
    );
    assertDeepEqual(multiPhase.map((i) => i.kind), ["activity-group", "rich-view", "single", "activity-group"]);
    assertEqual(isLiveTailActivityGroupIndex(multiPhase, 0), false);
    assertEqual(isLiveTailActivityGroupIndex(multiPhase, 3), true);
  });
});
