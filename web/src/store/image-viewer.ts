// web/src/store/image-viewer.ts
// Global full-screen image & video preview state shared by chat, markdown and inspector surfaces.
import { createSignal } from "solid-js";

export type MediaViewerKind = "image" | "video";

export interface ImageViewerPayload {
  kind?: MediaViewerKind;
  src: string;
  alt: string;
  filename?: string;
  mime?: string;
  localPath?: string;
  downloadUrl?: string;
  originalLabel?: string;
  onOpenOriginal?: () => void;
  /** Starting playback position in seconds for video previews. */
  initialTime?: number;
  /** Whether video previews should start playing immediately when opened. */
  autoplay?: boolean;
  /** Optional callback receiving the final playback position when a video preview closes. */
  onVideoClose?: (currentTime: number) => void;
}

export type VideoViewerPayload = Omit<ImageViewerPayload, "kind">;

const [viewer, setViewer] = createSignal<ImageViewerPayload | null>(null);

export const imageViewer = viewer;
export const imageViewerOpen = () => viewer() !== null;

export function openImagePreview(payload: ImageViewerPayload): void {
  const src = (payload.src || "").trim();
  if (!src) return;
  const initialTime =
    typeof payload.initialTime === "number" &&
    Number.isFinite(payload.initialTime) &&
    payload.initialTime > 0
      ? payload.initialTime
      : undefined;
  setViewer({
    kind: payload.kind === "video" ? "video" : "image",
    src,
    alt: payload.alt || "",
    filename: payload.filename,
    mime: payload.mime,
    localPath: payload.localPath,
    downloadUrl: payload.downloadUrl,
    originalLabel: payload.originalLabel,
    onOpenOriginal: payload.onOpenOriginal,
    initialTime,
    autoplay: payload.autoplay,
    onVideoClose: payload.onVideoClose,
  });
}

export function openVideoPreview(payload: VideoViewerPayload): void {
  openImagePreview({ ...payload, kind: "video" });
}

export function closeImagePreview(): void {
  setViewer(null);
}
