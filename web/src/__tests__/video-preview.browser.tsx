import { render } from "solid-js/web";
import AttachmentContextMenu from "../components/preview/AttachmentContextMenu";
import ImagePreviewOverlay from "../components/preview/ImagePreviewOverlay";
import { MediaAttachmentPlayer } from "../components/timeline/MediaAttachmentPlayer";
import { t } from "../i18n";
import {
  attachmentContextMenu,
  closeAttachmentContextMenu,
} from "../store/attachment-context-menu";
import {
  closeImagePreview,
  imageViewer,
  openImagePreview,
  openVideoPreview,
} from "../store/image-viewer";
import "../styles.css";
import { assertEqual, assertTrue } from "./test-harness";

async function until(check: () => boolean, message: string, timeoutMs = 4000) {
  const start = performance.now();
  while (!check()) {
    if (performance.now() - start > timeoutMs) throw new Error(message);
    await new Promise((resolve) => setTimeout(resolve, 15));
  }
}

async function createSampleWebmURL(): Promise<string> {
  const canvas = document.createElement("canvas");
  canvas.width = 160;
  canvas.height = 90;
  const ctx = canvas.getContext("2d");
  if (!ctx || typeof MediaRecorder === "undefined" || !canvas.captureStream) {
    throw new Error("Canvas MediaRecorder unavailable in browser test environment");
  }
  const stream = canvas.captureStream(15);
  const mime = MediaRecorder.isTypeSupported("video/webm;codecs=vp8")
    ? "video/webm;codecs=vp8"
    : "video/webm";
  const recorder = new MediaRecorder(stream, { mimeType: mime });
  const chunks: BlobPart[] = [];
  recorder.ondataavailable = (ev) => {
    if (ev.data.size > 0) chunks.push(ev.data);
  };
  const stopped = new Promise<void>((resolve) => {
    recorder.onstop = () => resolve();
  });
  recorder.start();
  for (let i = 0; i < 12; i++) {
    ctx.fillStyle = i % 2 === 0 ? "#1f2937" : "#2563eb";
    ctx.fillRect(0, 0, canvas.width, canvas.height);
    ctx.fillStyle = "#ffffff";
    ctx.fillText(`f${i}`, 12, 24);
    await new Promise((resolve) => setTimeout(resolve, 40));
  }
  recorder.stop();
  await stopped;
  for (const track of stream.getTracks()) track.stop();
  return URL.createObjectURL(new Blob(chunks, { type: "video/webm" }));
}

export async function runBrowserTest(): Promise<string[]> {
  const host = document.createElement("div");
  document.body.append(host);
  const videoUrl = await createSampleWebmURL();

  const dispose = render(
    () => (
      <>
        <MediaAttachmentPlayer
          part={{
            id: "prt_video_1",
            url: videoUrl,
            mime: "video/webm",
            filename: "demo-clip.webm",
          }}
          compact
        />
        <ImagePreviewOverlay />
        <AttachmentContextMenu />
      </>
    ),
    host,
  );

  try {
    const inlineCard = host.querySelector<HTMLElement>('[data-part-id="prt_video_1"]')!;
    const inlineVideo = inlineCard.querySelector<HTMLVideoElement>("video")!;
    assertTrue(Boolean(inlineVideo), "Inline message video should render");
    await until(() => inlineVideo.readyState >= 1, "Inline sample video did not load metadata");

    inlineVideo.muted = true;
    await inlineVideo.play();
    inlineVideo.currentTime = 0.25;
    assertEqual(inlineVideo.paused, false, "Inline video should be playing before expanding");

    // 1. Expand from the footer icon button: pauses inline player and opens enlarged video modal.
    const footerTrigger = inlineCard.querySelector<HTMLButtonElement>(
      'button[data-video-preview-trigger="footer"]',
    )!;
    assertTrue(Boolean(footerTrigger), "Footer video expand button should exist");
    footerTrigger.click();

    assertEqual(imageViewer()?.kind, "video", "Viewer store should enter video mode");
    assertEqual(inlineVideo.paused, true, "Inline video must pause when enlarged preview opens");

    const modalVideo = document.querySelector<HTMLVideoElement>(
      'video[aria-label="demo-clip.webm"]',
    )!;
    assertTrue(Boolean(modalVideo), "Enlarged video element should mount in overlay");
    assertTrue(modalVideo.controls && modalVideo.autoplay, "Overlay video should expose controls and autoplay");
    assertEqual(
      document.querySelector(`button[aria-label="${CSS.escape(t("timeline.zoomIn"))}"]`),
      null,
      "Video preview must not show image zoom controls",
    );
    assertEqual(
      document.querySelector(`button[aria-label="${CSS.escape(t("timeline.copyImage"))}"]`),
      null,
      "Video preview must not show Copy image control",
    );
    assertTrue(
      Boolean(
        document.querySelector(`button[aria-label="${CSS.escape(t("timeline.downloadVideo"))}"]`),
      ),
      "Video preview toolbar should offer Download video",
    );

    await until(() => modalVideo.readyState >= 1, "Enlarged video did not load metadata");
    modalVideo.currentTime = 0.35;

    // 2. Right-click inside the open video preview: menu should NOT offer redundant Preview full size,
    // and first Escape closes only the context menu while second Escape closes the video overlay.
    modalVideo.dispatchEvent(
      new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 120, clientY: 120 }),
    );
    assertTrue(attachmentContextMenu() !== null, "Right-clicking modal video should open context menu");
    const menuItems = [...document.querySelectorAll('[role="menu"] [role="menuitem"]')].map(
      (el) => el.textContent?.trim() || "",
    );
    assertTrue(
      menuItems.includes(t("timeline.downloadVideo")),
      "Modal video context menu should include Download video",
    );
    assertEqual(
      menuItems.includes(t("timeline.previewFullSize")),
      false,
      "Modal video context menu must not redundantly include Preview full size",
    );

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    assertEqual(attachmentContextMenu(), null, "First Escape should dismiss context menu");
    assertEqual(imageViewer()?.kind, "video", "First Escape must keep video modal open");

    window.dispatchEvent(new KeyboardEvent("keydown", { key: "Escape", cancelable: true }));
    assertEqual(imageViewer(), null, "Second Escape should close video preview");
    assertTrue(!modalVideo.isConnected && modalVideo.paused, "Closing preview must stop modal playback");
    assertTrue(
      Math.abs(inlineVideo.currentTime - 0.35) < 0.15,
      `Inline video should sync timestamp back on close (got ${inlineVideo.currentTime})`,
    );

    // 3. Expand via top-right hover button and close via backdrop click.
    const overlayTrigger = inlineCard.querySelector<HTMLButtonElement>(
      'button[data-video-preview-trigger="overlay"]',
    )!;
    overlayTrigger.click();
    const reopenedVideo = document.querySelector<HTMLVideoElement>(
      'video[aria-label="demo-clip.webm"]',
    )!;
    assertTrue(Boolean(reopenedVideo), "Hover expand trigger should open video modal");
    const backdrop = reopenedVideo.closest(".fixed.inset-0") as HTMLElement;
    backdrop.click();
    assertEqual(imageViewer(), null, "Clicking backdrop should close video preview");
    assertTrue(!reopenedVideo.isConnected && reopenedVideo.paused);

    // 4. Right-click on inline video card should offer Preview full size and open the video modal.
    inlineCard.dispatchEvent(
      new MouseEvent("contextmenu", { bubbles: true, cancelable: true, clientX: 90, clientY: 90 }),
    );
    const previewMenuBtn = [...document.querySelectorAll<HTMLButtonElement>('[role="menu"] [role="menuitem"]')]
      .find((btn) => btn.textContent?.trim() === t("timeline.previewFullSize"));
    assertTrue(Boolean(previewMenuBtn), "Inline video context menu should include Preview full size");
    previewMenuBtn!.click();
    assertEqual(imageViewer()?.kind, "video", "Context menu Preview full size should open video preview");
    assertEqual(attachmentContextMenu(), null);

    // 5. Switching from video preview to image preview disposes video cleanly and restores zoom toolbar.
    const activeVideo = document.querySelector<HTMLVideoElement>(
      'video[aria-label="demo-clip.webm"]',
    )!;
    openImagePreview({
      src: "data:image/svg+xml,%3Csvg xmlns='http://www.w3.org/2000/svg' width='20' height='20'/%3E",
      alt: "switched-image",
    });
    assertTrue(!activeVideo.isConnected && activeVideo.paused, "Switching to image must stop video playback");
    assertTrue(
      Boolean(document.querySelector(`button[aria-label="${CSS.escape(t("timeline.zoomIn"))}"]`)),
      "Switching back to image should show zoom controls",
    );

    // 6. Early close before metadata loads must NOT reset caller playback timestamp to 0.
    let earlyCloseSynced = false;
    openVideoPreview({
      src: "/api/hoxi/file/content?path=inputs%2Fpending.mp4&directory=%2Ftmp%2Frepo&raw=1",
      alt: "pending.mp4",
      filename: "pending.mp4",
      mime: "video/mp4",
      initialTime: 14,
      onVideoClose: () => {
        earlyCloseSynced = true;
      },
    });
    closeImagePreview();
    assertEqual(
      earlyCloseSynced,
      false,
      "Closing video preview before metadata loads must not clobber inline playback timestamp",
    );

    // 7. Broken/unsupported staged video shows alert + Open in Default App fallback inside the overlay.
    openVideoPreview({
      src: "/api/hoxi/file/content?path=inputs%2Funsupported.mkv&directory=%2Ftmp%2Frepo&raw=1",
      alt: "unsupported.mkv",
      filename: "unsupported.mkv",
      mime: "video/x-matroska",
    });
    const brokenVideo = document.querySelector<HTMLVideoElement>(
      'video[aria-label="unsupported.mkv"]',
    );
    brokenVideo?.dispatchEvent(new Event("error"));
    await until(
      () => Boolean(document.querySelector('[role="alert"]')),
      "Unsupported modal video did not show error alert",
    );
    const alertText = document.querySelector('[role="alert"]')?.textContent || "";
    assertTrue(
      alertText.includes(t("timeline.videoPlaybackFailed")),
      "Fallback alert should explain video playback failure",
    );
    assertTrue(
      document.body.textContent?.includes(t("inspector.files.openInDefaultApp")) === true,
      "Fallback for staged video should offer Open in Default App",
    );

    closeImagePreview();
    return [
      "inline message video expands into modal player, pauses inline playback, and syncs playback time on close",
      "overlay hides image-only zoom/copy controls and handles nested context-menu + Escape cleanly",
      "hover overlay button, footer button, and context menu Preview full size all open enlarged playback",
      "switching to image preview stops video cleanly and unsupported videos show staged fallback actions",
    ];
  } finally {
    closeAttachmentContextMenu();
    closeImagePreview();
    dispose();
    host.remove();
    URL.revokeObjectURL(videoUrl);
  }
}
