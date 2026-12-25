import { getGatewayToken, setGatewayToken } from "../services/http";
import {
  attachmentActionFeedback,
  attachmentContextMenu,
  clearAttachmentActionFeedback,
  closeAttachmentContextMenu,
  deriveAttachmentFilename,
  downloadAttachmentTarget,
  openAttachmentContextMenu,
  openAttachmentTargetInInspector,
  resolveAttachmentMenuActions,
  showAttachmentActionFeedback,
} from "../store/attachment-context-menu";
import { setWorkspace, workspace } from "../store/workspace-state";
import { assertEqual, assertTrue, describe, it } from "./test-harness";

describe("attachment context menu state and resolution", () => {
  it("opens, prevents default, and closes cleanly", () => {
    assertEqual(attachmentContextMenu(), null);
    let prevented = false;
    let stopped = false;
    const evt = {
      clientX: 120,
      clientY: 240,
      preventDefault: () => {
        prevented = true;
      },
      stopPropagation: () => {
        stopped = true;
      },
    } as unknown as MouseEvent;

    openAttachmentContextMenu(evt, {
      kind: "image",
      src: "/api/hoxi/attachments/att_1700_abcdef/content",
      filename: "diagram.png",
    });

    assertEqual(prevented, true);
    assertEqual(stopped, true);
    assertEqual(attachmentContextMenu()?.clientX, 120);
    assertEqual(attachmentContextMenu()?.clientY, 240);
    assertEqual(attachmentContextMenu()?.target.filename, "diagram.png");

    closeAttachmentContextMenu();
    assertEqual(attachmentContextMenu(), null);
  });

  it("ignores blank targets without preventing default", () => {
    let prevented = false;
    const evt = {
      clientX: 10,
      clientY: 20,
      preventDefault: () => {
        prevented = true;
      },
      stopPropagation: () => {},
    } as unknown as MouseEvent;

    openAttachmentContextMenu(evt, { kind: "image", src: "   " });
    assertEqual(prevented, false);
    assertEqual(attachmentContextMenu(), null);
  });

  it("resolves actions for gateway image attachments in desktop vs portal mode", () => {
    const desktop = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "/api/hoxi/attachments/att_1700_abcdef/content",
        filename: "chart.png",
        onPreview: () => {},
      },
      { portalMode: false }
    );
    assertEqual(desktop.canCopyImage, true);
    assertEqual(desktop.canCopyAttachment, false);
    assertEqual(desktop.canDownload, true);
    assertEqual(desktop.canPreview, true);
    assertEqual(desktop.canOpenInInspector, true);
    assertEqual(desktop.canOpenExternal, true);
    assertEqual(desktop.externalFilePath, "/api/hoxi/attachments/att_1700_abcdef/content");
    assertEqual(desktop.copyMeta?.kind, "filename");
    assertEqual(desktop.copyMeta?.value, "chart.png");

    const portal = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "/api/hoxi/attachments/att_1700_abcdef/content",
        filename: "chart.png",
      },
      { portalMode: true }
    );
    assertEqual(portal.canCopyImage, true);
    assertEqual(portal.canDownload, true);
    assertEqual(portal.canOpenInInspector, false);
    assertEqual(portal.canOpenExternal, false);
  });

  it("resolves workspace relative images, remote images, staged videos, and generic files", () => {
    const localImg = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "data:image/png;base64,AAA",
        localPath: "docs/arch.png",
      },
      { portalMode: false }
    );
    assertEqual(localImg.filename, "arch.png");
    assertEqual(localImg.canOpenExternal, true);
    assertEqual(localImg.externalFilePath, "docs/arch.png");
    assertEqual(localImg.copyMeta?.kind, "path");
    assertEqual(localImg.copyMeta?.value, "docs/arch.png");

    const remoteImg = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "https://example.com/assets/hero.webp?v=2",
      },
      { portalMode: false }
    );
    assertEqual(remoteImg.filename, "hero.webp");
    assertEqual(remoteImg.canCopyImage, true);
    assertEqual(remoteImg.canOpenExternal, false);
    assertEqual(remoteImg.copyMeta?.kind, "link");
    assertEqual(remoteImg.copyMeta?.value, "https://example.com/assets/hero.webp?v=2");

    const stagedVideo = resolveAttachmentMenuActions(
      {
        kind: "video",
        src: "/api/hoxi/file/content?path=.hoxi%2Fattachments%2Fdemo.mp4&directory=%2Ftmp%2Frepo",
        filename: "demo.mp4",
        onPreview: () => {},
      },
      { portalMode: false }
    );
    assertEqual(stagedVideo.canCopyImage, false);
    assertEqual(stagedVideo.canCopyAttachment, true);
    assertEqual(stagedVideo.canDownload, true);
    assertEqual(stagedVideo.canPreview, true);
    assertEqual(stagedVideo.canOpenExternal, true);
    assertEqual(stagedVideo.externalFilePath, ".hoxi/attachments/demo.mp4");
    assertEqual(stagedVideo.externalFileDir, "/tmp/repo");
    assertEqual(stagedVideo.copyMeta?.kind, "path");
    assertEqual(stagedVideo.copyMeta?.value, ".hoxi/attachments/demo.mp4");

    const previewedVideo = resolveAttachmentMenuActions(
      {
        kind: "video",
        src: "https://example.com/media/demo.mp4",
        filename: "demo.mp4",
      },
      { portalMode: false }
    );
    assertEqual(previewedVideo.canPreview, false);
    assertEqual(previewedVideo.copyMeta?.kind, "link");
    assertEqual(previewedVideo.copyMeta?.value, "https://example.com/media/demo.mp4");

    const prevPath = workspace.inspectedFilePath;
    const prevOpen = workspace.inspectorOpen;
    const prevTab = workspace.inspectorTab;
    try {
      const openedStagedLoopback = openAttachmentTargetInInspector({
        kind: "video",
        src: "/api/hoxi/file/content?path=inputs%2Fdemo.mp4&directory=%2Ftmp%2Frepo&raw=1",
        downloadUrl: "http://127.0.0.1:5420/api/hoxi/file/content?path=inputs%2Fdemo.mp4&directory=%2Ftmp%2Frepo&raw=1",
        filename: "demo.mp4",
      });
      assertEqual(openedStagedLoopback, true);
      assertEqual(workspace.inspectedFilePath, "inputs/demo.mp4");
    } finally {
      setWorkspace({
        inspectedFilePath: prevPath,
        inspectorOpen: prevOpen,
        inspectorTab: prevTab,
      });
    }

    const pdfFile = resolveAttachmentMenuActions(
      {
        kind: "file",
        src: "/api/hoxi/attachments/att_1700_abcdef/content",
        filename: "spec.pdf",
        mime: "application/pdf",
      },
      { portalMode: false }
    );
    assertEqual(pdfFile.canCopyImage, false);
    assertEqual(pdfFile.canOpenInInspector, true);
    assertEqual(pdfFile.canOpenExternal, true);
    assertEqual(pdfFile.filename, "spec.pdf");
  });

  it("derives sensible fallback filenames for data URLs, captions, and gateway URLs", () => {
    assertEqual(
      deriveAttachmentFilename({ kind: "image", src: "data:image/webp;base64,AA", mime: "image/webp" }),
      "image.webp"
    );
    assertEqual(
      deriveAttachmentFilename({ kind: "image", src: "data:image/jpeg;base64,AA", filename: "Architecture Diagram" }),
      "Architecture Diagram.jpg"
    );
    assertEqual(
      deriveAttachmentFilename({ kind: "audio", src: "/api/hoxi/attachments/att_1_ab/content", mime: "audio/wav" }),
      "audio.wav"
    );
    assertEqual(
      deriveAttachmentFilename({ kind: "video", src: "/api/hoxi/attachments/att_1_ab/content", mime: "video/webm" }),
      "video.webm"
    );
  });

  it("tracks transient action feedback cleanly", () => {
    clearAttachmentActionFeedback();
    assertEqual(attachmentActionFeedback(), null);
    showAttachmentActionFeedback("Image copied", "ok");
    assertTrue(attachmentActionFeedback() !== null);
    assertEqual(attachmentActionFeedback()?.text, "Image copied");
    assertEqual(attachmentActionFeedback()?.tone, "ok");
    clearAttachmentActionFeedback();
    assertEqual(attachmentActionFeedback(), null);
  });

  it("never exposes loopback URLs or hoxiToken as remote links and sends X-Hoxi-Token on loopback fetches", async () => {
    const loopbackAtt = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "http://127.0.0.1:5410/api/hoxi/attachments/att_1700_abcdef/content?hoxiToken=secret_boot_tok",
        filename: "preview.png",
      },
      { portalMode: false }
    );
    assertEqual(loopbackAtt.copyMeta?.kind, "filename");
    assertEqual(loopbackAtt.copyMeta?.value, "preview.png");
    assertEqual(loopbackAtt.externalFilePath, "/api/hoxi/attachments/att_1700_abcdef/content");

    const loopbackStaged = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "http://127.0.0.1:5410/api/hoxi/file/content?path=docs%2Fpic.png&directory=%2Frepo&hoxiToken=secret_boot_tok",
        localPath: "docs/pic.png",
      },
      { portalMode: false }
    );
    assertEqual(loopbackStaged.copyMeta?.kind, "path");
    assertEqual(loopbackStaged.copyMeta?.value, "docs/pic.png");

    const loopbackJoined = resolveAttachmentMenuActions(
      {
        kind: "image",
        src: "http://127.0.0.1:5410/api/hoxi/work/joined-collabs/jcol_1/proxy/attachments/att_9?hoxiToken=secret_boot_tok",
        filename: "mockup.png",
      },
      { portalMode: false }
    );
    assertEqual(loopbackJoined.copyMeta?.kind, "filename");
    assertEqual(loopbackJoined.copyMeta?.value, "mockup.png");

    const prevToken = getGatewayToken();
    const prevFetch = globalThis.fetch;
    let seenTokenHeader: string | null = null;
    setGatewayToken("tok_loopback_hdr");
    try {
      globalThis.fetch = (async (_input: RequestInfo | URL, init?: RequestInit) => {
        seenTokenHeader = new Headers(init?.headers || {}).get("X-Hoxi-Token");
        return new Response("fail", { status: 500 });
      }) as typeof fetch;

      // On failure, a loopback URL must NOT fall back to opening a cross-site _blank anchor.
      const ok = await downloadAttachmentTarget({
        kind: "file",
        src: "http://127.0.0.1:5410/api/hoxi/attachments/att_1700_abcdef/content",
        filename: "report.pdf",
      });
      assertEqual(seenTokenHeader, "tok_loopback_hdr");
      assertEqual(ok, false);
    } finally {
      globalThis.fetch = prevFetch;
      setGatewayToken(prevToken);
    }
  });
});
