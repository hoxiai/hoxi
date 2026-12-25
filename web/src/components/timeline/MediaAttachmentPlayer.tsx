// web/src/components/timeline/MediaAttachmentPlayer.tsx
// Inline audio and video attachment player shared by user messages, assistant
// messages, queued prompts, and expanded tool cards, with enlarged modal preview
// playback for videos.
import { createEffect, createMemo, createSignal, Match, Show, Switch } from "solid-js";
import { AlertCircle, ExternalLink, Maximize2 } from "lucide-solid";
import type { MessagePart } from "../../services/sse-types";
import {
  downloadAttachmentTarget,
  isLoopbackMediaURL,
  openAttachmentContextMenu,
  openAttachmentTargetExternally,
  openVideoPreview,
  resolveAttachmentMenuActions,
  resolveMediaPlaybackURL,
  savedFileToast,
  sessionDirectory,
  showAttachmentActionFeedback,
  workspace,
} from "../../store/workspace";
import { Icon } from "../icons";
import { t } from "../../i18n";

export interface MediaAttachmentPart {
  id?: string;
  sessionID?: string;
  url: string;
  mime?: string;
  filename?: string;
}

export function isAudioFilePart(fp: { mime?: string; url?: string; filename?: string }): boolean {
  const m = (fp.mime || "").toLowerCase();
  return (
    m.startsWith("audio/") ||
    /^data:audio\//i.test(fp.url || "") ||
    /\.(mp3|wav|m4a|aac|ogg|oga|opus|flac)$/i.test(fp.filename || "")
  );
}

export function isVideoFilePart(fp: { mime?: string; url?: string; filename?: string }): boolean {
  const m = (fp.mime || "").toLowerCase();
  return (
    m.startsWith("video/") ||
    /^data:video\//i.test(fp.url || "") ||
    /\.(mp4|mov|webm|mkv|avi|m4v)$/i.test(fp.filename || "")
  );
}

export function MediaAttachmentPlayer(props: {
  part: Extract<MessagePart, { type: "file" }> | MediaAttachmentPart;
  compact?: boolean;
}) {
  const audio = createMemo(() => isAudioFilePart(props.part));
  const video = createMemo(() => !audio() && isVideoFilePart(props.part));
  const mediaSrc = createMemo(() => resolveMediaPlaybackURL(props.part.url));
  const corsMode = createMemo(() => (isLoopbackMediaURL(mediaSrc()) ? "anonymous" : undefined));
  const [videoError, setVideoError] = createSignal(false);
  const videoMenuActions = createMemo(() =>
    video()
      ? resolveAttachmentMenuActions({
          kind: "video",
          src: props.part.url,
          downloadUrl: mediaSrc(),
          filename: props.part.filename,
          mime: props.part.mime,
        })
      : null,
  );
  let inlineVideoEl: HTMLVideoElement | undefined;

  createEffect(() => {
    void mediaSrc();
    setVideoError(false);
  });

  const handleOpenVideoPreview = () => {
    const inlineVideo = inlineVideoEl;
    const currentTime =
      inlineVideo && Number.isFinite(inlineVideo.currentTime) && inlineVideo.currentTime > 0
        ? inlineVideo.currentTime
        : undefined;
    inlineVideo?.pause();
    openVideoPreview({
      src: props.part.url,
      alt: props.part.filename || "video",
      filename: props.part.filename,
      mime: props.part.mime,
      downloadUrl: mediaSrc(),
      initialTime: currentTime,
      autoplay: true,
      onVideoClose: (time) => {
        if (
          inlineVideo &&
          inlineVideo.isConnected &&
          inlineVideo.readyState >= 1 &&
          Number.isFinite(time) &&
          time >= 0
        ) {
          try {
            inlineVideo.currentTime = time;
          } catch {
            /* ignore if inline video metadata is not seekable */
          }
        }
      },
    });
  };

  return (
    <Switch>
      <Match when={audio()}>
        <div
          data-part-id={props.part.id}
          onContextMenu={(e) => {
            const sid = ("sessionID" in props.part ? props.part.sessionID : undefined) || workspace.activeSessionID || undefined;
            openAttachmentContextMenu(e, {
              kind: "audio",
              src: props.part.url,
              downloadUrl: mediaSrc(),
              filename: props.part.filename,
              mime: props.part.mime,
              sessionID: sid,
              directory: sessionDirectory(sid ?? null) || workspace.rootDir || undefined,
            });
          }}
          class={`my-1 flex flex-col gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-3 py-2 ${
            props.compact ? "w-[260px] max-w-full" : "w-[320px] max-w-full"
          }`}
        >
          <div class="flex items-center justify-between gap-2 text-[11px]">
            <span class="truncate font-mono text-[var(--text-secondary)]">
              {props.part.filename || "audio"}
            </span>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                void downloadAttachmentTarget({
                  kind: "audio",
                  src: props.part.url,
                  downloadUrl: mediaSrc(),
                  filename: props.part.filename || "audio",
                  mime: props.part.mime,
                }).then((ok) => {
                  if (!ok && savedFileToast()?.result.status !== "error") {
                    showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
                  }
                });
              }}
              class="shrink-0 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              title={t("timeline.downloadAudio")}
            >
              <Icon name="download" size="small" />
            </button>
          </div>
          <audio
            controls
            preload="metadata"
            crossOrigin={corsMode()}
            src={mediaSrc()}
            class="h-8 w-full"
          />
        </div>
      </Match>
      <Match when={video()}>
        <div
          data-part-id={props.part.id}
          onContextMenu={(e) => {
            const sid = ("sessionID" in props.part ? props.part.sessionID : undefined) || workspace.activeSessionID || undefined;
            openAttachmentContextMenu(e, {
              kind: "video",
              src: props.part.url,
              downloadUrl: mediaSrc(),
              filename: props.part.filename,
              mime: props.part.mime,
              sessionID: sid,
              directory: sessionDirectory(sid ?? null) || workspace.rootDir || undefined,
              onPreview: !videoError() ? handleOpenVideoPreview : undefined,
            });
          }}
          class={`my-1 overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] ${
            props.compact ? "max-w-[280px]" : "max-w-[460px]"
          }`}
        >
          <Show
            when={!videoError()}
            fallback={
              <div class="flex flex-col items-center justify-center gap-2 bg-[var(--bg-inset)] px-3 py-4 text-center">
                <AlertCircle size={16} class="text-amber-500" />
                <span class="text-[11px] leading-snug text-[var(--text-secondary)]">
                  {t("timeline.videoPlaybackFailed")}
                </span>
                <Show when={videoMenuActions()?.canOpenExternal}>
                  <button
                    type="button"
                    onClick={() => {
                      void openAttachmentTargetExternally(
                        {
                          kind: "video",
                          src: props.part.url,
                          downloadUrl: mediaSrc(),
                          filename: props.part.filename,
                          mime: props.part.mime,
                        },
                        "open",
                      ).then((ok) => {
                        if (!ok) {
                          showAttachmentActionFeedback(t("timeline.openExternalFailed"), "error");
                        }
                      });
                    }}
                    class="inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                  >
                    <ExternalLink size={11} />
                    <span>{t("inspector.files.openInDefaultApp")}</span>
                  </button>
                </Show>
              </div>
            }
          >
            <div class="group/video relative bg-black/85">
              <video
                ref={(el) => {
                  inlineVideoEl = el;
                }}
                controls
                preload="metadata"
                playsinline
                crossOrigin={corsMode()}
                src={mediaSrc()}
                onError={() => setVideoError(true)}
                class={`block w-full bg-black/85 object-contain ${
                  props.compact ? "max-h-48" : "max-h-[340px]"
                }`}
              />
              <button
                type="button"
                data-video-preview-trigger="overlay"
                onClick={(e) => {
                  e.stopPropagation();
                  handleOpenVideoPreview();
                }}
                aria-label={t("timeline.previewVideoTooltip")}
                title={t("timeline.previewVideoTooltip")}
                class="absolute right-2 top-2 z-10 inline-flex items-center gap-1 rounded-lg border border-white/15 bg-black/65 px-2 py-1 text-[11px] font-medium text-white/95 opacity-0 backdrop-blur-sm transition-opacity hover:bg-black/85 group-hover/video:opacity-100 focus-visible:opacity-100 cursor-pointer"
              >
                <Maximize2 size={12} />
                <span>{t("timeline.previewFullSize")}</span>
              </button>
            </div>
          </Show>
          <div class="flex items-center justify-between gap-2 px-2.5 py-1.5 text-[11px]">
            <Show
              when={!videoError()}
              fallback={
                <span class="truncate font-mono text-[var(--text-secondary)]">
                  {props.part.filename || "video"}
                </span>
              }
            >
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  handleOpenVideoPreview();
                }}
                title={t("timeline.previewVideoTooltip")}
                class="min-w-0 flex-1 truncate text-left font-mono text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:underline cursor-pointer"
              >
                {props.part.filename || "video"}
              </button>
            </Show>
            <div class="flex shrink-0 items-center gap-1">
              <Show when={!videoError()}>
                <button
                  type="button"
                  data-video-preview-trigger="footer"
                  onClick={(e) => {
                    e.stopPropagation();
                    handleOpenVideoPreview();
                  }}
                  aria-label={t("timeline.previewVideoTooltip")}
                  title={t("timeline.previewVideoTooltip")}
                  class="inline-flex items-center justify-center rounded p-0.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <Maximize2 size={12} />
                </button>
              </Show>
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  void downloadAttachmentTarget({
                    kind: "video",
                    src: props.part.url,
                    downloadUrl: mediaSrc(),
                    filename: props.part.filename || "video",
                    mime: props.part.mime,
                  }).then((ok) => {
                    if (!ok && savedFileToast()?.result.status !== "error") {
                      showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
                    }
                  });
                }}
                class="inline-flex items-center justify-center rounded p-0.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                title={t("timeline.downloadVideo")}
              >
                <Icon name="download" size="small" />
              </button>
            </div>
          </div>
        </div>
      </Match>
    </Switch>
  );
}
