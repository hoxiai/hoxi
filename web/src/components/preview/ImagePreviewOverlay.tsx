// web/src/components/preview/ImagePreviewOverlay.tsx
import { createEffect, createMemo, createSignal, onCleanup, onMount, Show } from "solid-js";
import { Portal } from "solid-js/web";
import {
  AlertCircle,
  Check,
  Copy,
  Download,
  ExternalLink,
  Maximize2,
  Minimize2,
  X,
  ZoomIn,
  ZoomOut,
} from "lucide-solid";
import {
  attachmentContextMenu,
  closeAttachmentContextMenu,
  closeImagePreview,
  copyImageSourceToClipboard,
  downloadAttachmentTarget,
  imageViewer,
  isLoopbackMediaURL,
  isMacDesktopPlatform,
  openAttachmentContextMenu,
  openAttachmentTargetExternally,
  resolveAttachmentMenuActions,
  resolveMediaPlaybackURL,
  savedFileToast,
  showAttachmentActionFeedback,
  type ImageViewerPayload,
} from "../../store/workspace";
import { t } from "../../i18n";

const MIN_SCALE = 0.25;
const MAX_SCALE = 8;

function clampScale(value: number): number {
  return Math.min(MAX_SCALE, Math.max(MIN_SCALE, value));
}

function VideoPreviewStage(props: {
  payload: ImageViewerPayload;
  onContextMenu: (ev: MouseEvent) => void;
  onDownload: () => void;
}) {
  const playbackSrc = createMemo(() => resolveMediaPlaybackURL(props.payload.src));
  const corsMode = createMemo(() =>
    isLoopbackMediaURL(playbackSrc()) ? "anonymous" : undefined,
  );
  const [videoError, setVideoError] = createSignal(false);
  const menuActions = createMemo(() =>
    resolveAttachmentMenuActions({
      kind: "video",
      src: props.payload.src,
      downloadUrl: props.payload.downloadUrl || playbackSrc(),
      filename: props.payload.filename || props.payload.alt,
      mime: props.payload.mime,
      localPath: props.payload.localPath,
    }),
  );

  let videoEl: HTMLVideoElement | undefined;
  let lastTime = props.payload.initialTime ?? 0;
  let appliedInitialTime = false;

  const applyInitialTimeAndPlay = () => {
    if (appliedInitialTime || !videoEl) return;
    appliedInitialTime = true;
    const startAt = props.payload.initialTime;
    if (typeof startAt === "number" && Number.isFinite(startAt) && startAt > 0) {
      const targetTime =
        Number.isFinite(videoEl.duration) && videoEl.duration > 0
          ? Math.min(startAt, Math.max(0, videoEl.duration - 0.05))
          : startAt;
      try {
        videoEl.currentTime = targetTime;
        lastTime = targetTime;
      } catch {
        /* ignore if stream is not yet seekable */
      }
    }
    if (props.payload.autoplay !== false && videoEl.paused) {
      void videoEl.play?.().catch(() => {});
    }
  };

  onMount(() => {
    if (videoEl && videoEl.readyState >= 1) {
      applyInitialTimeAndPlay();
    }
    videoEl?.focus?.({ preventScroll: true });
  });

  onCleanup(() => {
    const canSyncTime =
      !videoError() &&
      Boolean(videoEl) &&
      videoEl!.readyState >= 1 &&
      (appliedInitialTime || !props.payload.initialTime);
    const finalTime =
      videoEl && Number.isFinite(videoEl.currentTime) ? videoEl.currentTime : lastTime;
    videoEl?.pause();
    if (canSyncTime) {
      props.payload.onVideoClose?.(finalTime);
    }
  });

  return (
    <div
      class={`flex min-h-[240px] flex-1 items-center justify-center overflow-hidden ${
        videoError() ? "bg-[var(--bg-canvas)] p-6" : "bg-black"
      }`}
      onContextMenu={props.onContextMenu}
    >
      <Show
        when={!videoError()}
        fallback={
          <div class="flex max-w-md flex-col items-center justify-center gap-3 text-center">
            <AlertCircle size={20} class="text-amber-500" />
            <span
              role="alert"
              class="text-[12px] leading-relaxed text-[var(--text-secondary)]"
            >
              {t("timeline.videoPlaybackFailed")}
            </span>
            <div class="flex flex-wrap items-center justify-center gap-2">
              <Show when={menuActions().canOpenExternal}>
                <button
                  type="button"
                  onClick={() => {
                    void openAttachmentTargetExternally(
                      {
                        kind: "video",
                        src: props.payload.src,
                        downloadUrl: props.payload.downloadUrl || playbackSrc(),
                        filename: props.payload.filename || props.payload.alt,
                        mime: props.payload.mime,
                        localPath: props.payload.localPath,
                      },
                      "open",
                    ).then((ok) => {
                      if (!ok) {
                        showAttachmentActionFeedback(
                          t("timeline.openExternalFailed"),
                          "error",
                        );
                      }
                    });
                  }}
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                >
                  <ExternalLink size={13} />
                  <span>{t("inspector.files.openInDefaultApp")}</span>
                </button>
              </Show>
              <Show when={menuActions().canDownload}>
                <button
                  type="button"
                  onClick={props.onDownload}
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <Download size={13} />
                  <span>{t("timeline.downloadVideo")}</span>
                </button>
              </Show>
            </div>
          </div>
        }
      >
        <video
          ref={(el) => {
            videoEl = el;
          }}
          controls
          autoplay={props.payload.autoplay !== false}
          preload="metadata"
          playsinline
          crossOrigin={corsMode()}
          src={playbackSrc()}
          aria-label={props.payload.filename || props.payload.alt || "video"}
          onLoadedMetadata={applyInitialTimeAndPlay}
          onTimeUpdate={(ev) => {
            if (Number.isFinite(ev.currentTarget.currentTime)) {
              lastTime = ev.currentTarget.currentTime;
            }
          }}
          onError={() => setVideoError(true)}
          class="block max-h-[76vh] w-full bg-black object-contain outline-none"
        />
      </Show>
    </div>
  );
}

export default function ImagePreviewOverlay() {
  const [fullscreen, setFullscreen] = createSignal(false);
  const [scale, setScale] = createSignal(1);
  const [offset, setOffset] = createSignal({ x: 0, y: 0 });
  const [dragging, setDragging] = createSignal(false);
  const [copied, setCopied] = createSignal(false);
  let dragOrigin = { x: 0, y: 0 };
  let offsetOrigin = { x: 0, y: 0 };
  let copyRequestId = 0;
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  const clearCopyTimer = () => {
    if (copyTimer !== undefined) clearTimeout(copyTimer);
    copyTimer = undefined;
  };

  const resetZoom = () => {
    setScale(1);
    setOffset({ x: 0, y: 0 });
    setDragging(false);
  };

  const toggleFullscreen = () => {
    setFullscreen((prev) => !prev);
    resetZoom();
  };

  createEffect(() => {
    const payload = imageViewer();
    clearCopyTimer();
    setCopied(false);
    setFullscreen(false);
    if (payload) resetZoom();
  });

  onCleanup(() => {
    copyRequestId++;
    clearCopyTimer();
  });

  const zoomBy = (factor: number) =>
    setScale((prev) => clampScale(prev * factor));

  const handleCopyImage = () => {
    const payload = imageViewer();
    if (!payload?.src || payload.kind === "video") return;
    const requestId = ++copyRequestId;
    void copyImageSourceToClipboard(payload.src).then((ok) => {
      // Every open has a new payload, even when reopening the same source.
      if (requestId !== copyRequestId || imageViewer() !== payload) return;
      if (ok) {
        setCopied(true);
        clearCopyTimer();
        copyTimer = setTimeout(() => {
          copyTimer = undefined;
          setCopied(false);
        }, 1800);
        showAttachmentActionFeedback(t("timeline.copiedImage"), "ok");
      } else {
        showAttachmentActionFeedback(t("timeline.copyImageFailed"), "error");
      }
    });
  };

  const handleDownloadMedia = () => {
    const payload = imageViewer();
    if (!payload?.src) return;
    const isVideo = payload.kind === "video";
    void downloadAttachmentTarget({
      kind: isVideo ? "video" : "image",
      src: payload.src,
      filename: payload.filename || payload.alt,
      mime: payload.mime,
      localPath: payload.localPath,
      downloadUrl:
        payload.downloadUrl ||
        (isVideo ? resolveMediaPlaybackURL(payload.src) : undefined),
    }).then((ok) => {
      if (!ok && savedFileToast()?.result.status !== "error") {
        showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
      }
    });
  };

  const handleContextMenu = (ev: MouseEvent) => {
    const payload = imageViewer();
    if (!payload?.src) return;
    const isVideo = payload.kind === "video";
    openAttachmentContextMenu(ev, {
      kind: isVideo ? "video" : "image",
      src: payload.src,
      filename: payload.filename || payload.alt,
      mime: payload.mime,
      localPath: payload.localPath,
      downloadUrl:
        payload.downloadUrl ||
        (isVideo ? resolveMediaPlaybackURL(payload.src) : undefined),
      onOpenOriginal: payload.onOpenOriginal
        ? () => {
            payload.onOpenOriginal?.();
            closeImagePreview();
          }
        : undefined,
      originalLabel: payload.originalLabel,
    });
  };

  const handleWheel = (ev: WheelEvent) => {
    if (imageViewer()?.kind === "video") return;
    ev.preventDefault();
    const factor = ev.deltaY < 0 ? 1.12 : 1 / 1.12;
    zoomBy(factor);
  };

  const handlePointerDown = (ev: PointerEvent) => {
    if (ev.button !== 0) return;
    setDragging(true);
    dragOrigin = { x: ev.clientX, y: ev.clientY };
    offsetOrigin = offset();
    (ev.currentTarget as HTMLElement).setPointerCapture?.(ev.pointerId);
  };

  const handlePointerMove = (ev: PointerEvent) => {
    if (!dragging()) return;
    setOffset({
      x: offsetOrigin.x + (ev.clientX - dragOrigin.x),
      y: offsetOrigin.y + (ev.clientY - dragOrigin.y),
    });
  };

  const handlePointerUp = () => setDragging(false);

  const handleKeyDown = (ev: KeyboardEvent) => {
    const payload = imageViewer();
    if (!payload) return;
    if (ev.key === "Escape") {
      ev.preventDefault();
      ev.stopImmediatePropagation();
      if (attachmentContextMenu()) {
        closeAttachmentContextMenu();
      } else if (fullscreen()) {
        toggleFullscreen();
      } else {
        closeImagePreview();
      }
      return;
    }
    if (payload.kind === "video") return;
    if ((ev.metaKey || ev.ctrlKey) && !ev.altKey && ev.key.toLowerCase() === "c") {
      const sel = typeof window !== "undefined" ? window.getSelection()?.toString() : "";
      if (!sel) {
        ev.preventDefault();
        handleCopyImage();
      }
      return;
    }
    if (ev.key === "+" || ev.key === "=") {
      ev.preventDefault();
      zoomBy(1.25);
    } else if (ev.key === "-" || ev.key === "_") {
      ev.preventDefault();
      zoomBy(1 / 1.25);
    } else if (ev.key === "0") {
      ev.preventDefault();
      resetZoom();
    }
  };

  const listenKeys = (ev: KeyboardEvent) => handleKeyDown(ev);
  window.addEventListener("keydown", listenKeys, { capture: true });
  onCleanup(() =>
    window.removeEventListener("keydown", listenKeys, { capture: true }),
  );

  return (
    <Show when={imageViewer()}>
      {(payload) => {
        const isVideo = () => payload().kind === "video";
        const downloadLabel = () =>
          isVideo() ? t("timeline.downloadVideo") : t("timeline.downloadImage");
        const fullscreenLabel = () =>
          fullscreen() ? t("timeline.exitFullscreen") : t("timeline.enterFullscreen");
        const dialogSize = () => isVideo()
          ? "max-h-[90vh] w-[min(90vw,1120px)] max-w-[94vw] min-w-[300px]"
          : "max-h-[86vh] max-w-[92vw] min-w-[260px]";
        return (
          <Portal>
            <div
              class={`fixed inset-0 z-[120] flex items-center justify-center bg-[var(--overlay-backdrop)] select-none ${
                fullscreen() ? "" : "p-4 sm:p-6 backdrop-blur-[2px]"
              }`}
              onClick={(ev) => {
                if (ev.target === ev.currentTarget) closeImagePreview();
              }}
            >
              <div
                class={`flex flex-col overflow-hidden bg-[var(--bg-panel)] ${
                  fullscreen()
                    ? "h-full w-full"
                    : `hoxi-elevation-4 rounded-xl border border-[var(--border-subtle)] ${dialogSize()}`
                }`}
                onWheel={handleWheel}
              >
                <div
                  class="flex shrink-0 items-center justify-between gap-3 border-b border-[var(--border-subtle)] px-3.5 py-2 text-[var(--text-secondary)]"
                  classList={{ "sm:pl-[96px]": fullscreen() && isMacDesktopPlatform() }}
                >
                  <div
                    class="min-w-0 truncate text-[12px] font-medium"
                    title={payload().filename || payload().alt}
                  >
                    {payload().filename || payload().alt}
                  </div>
                  <div class="flex shrink-0 items-center gap-0.5">
                    <Show when={payload().onOpenOriginal}>
                      <button
                        type="button"
                        onClick={() => {
                          payload().onOpenOriginal?.();
                          closeImagePreview();
                        }}
                        class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1.5 text-[12px] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <ExternalLink size={13} />
                        <span>
                          {payload().originalLabel ||
                            t("timeline.openInInspectorTooltip")}
                        </span>
                      </button>
                    </Show>
                    <Show when={!isVideo()}>
                      <button
                        type="button"
                        onClick={handleCopyImage}
                        aria-label={copied() ? t("timeline.copiedImage") : t("timeline.copyImage")}
                        title={copied() ? t("timeline.copiedImage") : t("timeline.copyImage")}
                        class="rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <Show when={copied()} fallback={<Copy size={15} />}>
                          <Check size={15} class="text-[var(--ok-text)]" />
                        </Show>
                      </button>
                    </Show>
                    <button
                      type="button"
                      onClick={handleDownloadMedia}
                      aria-label={downloadLabel()}
                      title={downloadLabel()}
                      class="rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      <Download size={15} />
                    </button>
                    <Show when={!isVideo()}>
                      <button
                        type="button"
                        onClick={() => zoomBy(1 / 1.25)}
                        aria-label={t("timeline.zoomOut")}
                        title={t("timeline.zoomOut")}
                        class="rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <ZoomOut size={16} />
                      </button>
                      <button
                        type="button"
                        onClick={() => zoomBy(1.25)}
                        aria-label={t("timeline.zoomIn")}
                        title={t("timeline.zoomIn")}
                        class="rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <ZoomIn size={16} />
                      </button>
                      <button
                        type="button"
                        onClick={toggleFullscreen}
                        aria-label={fullscreenLabel()}
                        title={fullscreenLabel()}
                        class="rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <Show when={fullscreen()} fallback={<Maximize2 size={15} />}>
                          <Minimize2 size={15} />
                        </Show>
                      </button>
                    </Show>
                    <button
                      type="button"
                      onClick={() => closeImagePreview()}
                      aria-label={t("common.close")}
                      title={t("common.close")}
                      class="ml-1 rounded-lg p-2 hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      <X size={17} />
                    </button>
                  </div>
                </div>
                <Show
                  when={isVideo() ? payload() : undefined}
                  keyed
                  fallback={
                    <>
                      <div
                        class={`flex flex-1 items-center justify-center overflow-hidden bg-[var(--bg-canvas)] ${
                          fullscreen() ? "min-h-0" : "min-h-[120px] p-3"
                        }`}
                        onPointerDown={handlePointerDown}
                        onPointerMove={handlePointerMove}
                        onPointerUp={handlePointerUp}
                        onPointerCancel={handlePointerUp}
                        onContextMenu={handleContextMenu}
                        classList={{
                          "cursor-grab": scale() > 1,
                          "cursor-grabbing": dragging(),
                        }}
                      >
                        <img
                          src={payload().src}
                          alt={payload().alt}
                          draggable={false}
                          class={`object-contain ${fullscreen() ? "h-full w-full" : "max-h-[70vh] max-w-full"}`}
                          style={{
                            transform: `translate3d(${offset().x}px, ${offset().y}px, 0) scale(${scale()})`,
                            transition: dragging()
                              ? "none"
                              : "transform 120ms ease-out",
                            "will-change": "transform",
                          }}
                        />
                      </div>
                      <button
                        type="button"
                        onClick={resetZoom}
                        aria-label={t("timeline.resetZoom")}
                        title={t("timeline.resetZoom")}
                        class="shrink-0 self-center cursor-pointer rounded-lg px-3 py-1.5 font-mono text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                      >
                        {Math.round(scale() * 100)}%
                      </button>
                    </>
                  }
                >
                  {(videoPayload) => (
                    <VideoPreviewStage
                      payload={videoPayload}
                      onContextMenu={handleContextMenu}
                      onDownload={handleDownloadMedia}
                    />
                  )}
                </Show>
              </div>
            </div>
          </Portal>
        );
      }}
    </Show>
  );
}
