// web/src/components/timeline/composer-hooks.ts
import { type Accessor, createComputed, createMemo, createSignal, on, onCleanup } from "solid-js";
import { t } from "../../i18n";
import {
  appSettings,
  createPromptHistory,
  errorMessageOf,
  isSessionDeleted,
  isSessionTaskActive,
  resolveEffectiveSandboxMode,
  stagePromptFile,
  surfaceMode,
  switchActiveSessionSandboxMode,
  uploadPromptAttachment,
  workspace,
} from "../../store/workspace";
import type { PromptAttachment } from "../../services/api";
import {
  applyAutocompleteToken,
  applySlashCommandToken,
  createComposerAutocomplete,
  expandContextMentions,
  findAutocompleteToken,
  inspectActiveSlashCommand,
  inspectPromptContextMentions,
  removeLeadingSlashCommand,
  resolveContextMentionsForSend,
  resolveSentSlashCommand,
  type ActiveSlashCommandInfo,
  type AutocompleteItem,
  type AutocompleteToken,
  type ContextMentionChipInfo,
} from "./composer-autocomplete";
import {
  bindDelegationResult,
  bumpDraftEpoch,
  composerDraftKey,
  createContextAttachment,
  createContextAttachments,
  createPasteCollapse,
  createSessionDraftSync,
  getDraftEpoch,
  sessionDrafts,
  setSessionDraft,
  type AttachmentKind,
  type CollapsedPasteItem,
  type DroppedFolderItem,
  type ImageItem,
  type SessionComposerDraft,
} from "./composer-drafts";
import {
  createFolderReferences,
  HOXI_FOLDER_DRAG_MIME,
  MAX_DROPPED_FOLDERS,
  parseFolderReferencesFromPrompt,
  resolveEffectiveFolderScope,
  serializeFolderReferences,
  type ParsedFolderPrompt,
} from "./composer-folders";
import {
  createComposerDropCoordinator,
  extractInternalFolderDrop,
  extractWebDroppedEntries,
  isAcceptedComposerDrag,
  readDroppedWebDirectory,
} from "./composer-drop";
import { createComposerPasteHandler } from "./composer-paste";

export {
  applyAutocompleteToken,
  applySlashCommandToken,
  bindDelegationResult,
  bumpDraftEpoch,
  composerDraftKey,
  createComposerAutocomplete,
  createContextAttachment,
  createContextAttachments,
  createFolderReferences,
  createPasteCollapse,
  createPromptHistory,
  createSessionDraftSync,
  expandContextMentions,
  extractInternalFolderDrop,
  extractWebDroppedEntries,
  findAutocompleteToken,
  getDraftEpoch,
  HOXI_FOLDER_DRAG_MIME,
  inspectActiveSlashCommand,
  inspectPromptContextMentions,
  isAcceptedComposerDrag,
  MAX_DROPPED_FOLDERS,
  parseFolderReferencesFromPrompt,
  readDroppedWebDirectory,
  removeLeadingSlashCommand,
  resolveContextMentionsForSend,
  resolveEffectiveFolderScope,
  resolveSentSlashCommand,
  serializeFolderReferences,
  type ActiveSlashCommandInfo,
  type AttachmentKind,
  type AutocompleteItem,
  type AutocompleteToken,
  type CollapsedPasteItem,
  type ContextMentionChipInfo,
  type DroppedFolderItem,
  type ImageItem,
  type ParsedFolderPrompt,
  type SessionComposerDraft,
};

// Unlike the sandbox settings menu, the overlap hint applies to this draft
// only. Keep the choice even if the peer finishes before the user sends.
export function createComposerSandbox(sending: Accessor<boolean>) {
  const [switching, setSwitching] = createSignal(false);
  const [selected, setSelected] = createSignal(false);
  const sessionID = () => workspace.activeSessionID;
  const isolatedDraft = () => !sessionID() && selected();
  let generation = 0;
  let stagedID: string | undefined;
  const resetDraft = () => { generation++; stagedID = undefined; setSelected(false); };
  createComputed(on([() => workspace.rootDir, () => workspace.activeProjectID,
    () => workspace.newThreadRequest, surfaceMode, () => appSettings.defaultSandboxMode], resetDraft));
  // Activation precedes transport admission. If the new session is cleaned
  // up after a failed first send, its restored draft still needs isolation.
  createComputed(on(sessionID, (id) => { if (id && id !== stagedID) resetDraft(); }));
  onCleanup(() => { generation++; });
  const mode = createMemo(() => isolatedDraft() ? "worktree" : resolveEffectiveSandboxMode(sessionID()));
  const disabled = () => switching() || sending() || isSessionTaskActive(sessionID());
  const toggle = async (next: "local" | "worktree", onlyHere = false) => {
    if (disabled() || mode() === next) return;
    if (!sessionID() && (onlyHere || isolatedDraft())) {
      if (next === "local") resetDraft();
      else if (workspace.rootDir && surfaceMode() === "code") setSelected(true);
      return;
    }
    setSwitching(true);
    try {
      await switchActiveSessionSandboxMode(next);
    } catch (err) {
      console.error("switch session sandbox failed:", err);
    } finally {
      setSwitching(false);
    }
  };
  const captureDraft = () => {
    if (sessionID()) return;
    const current = generation;
    const ownsDraft = () => generation === current && !sessionID();
    return {
      isolated: isolatedDraft(),
      ownsDraft,
      stage: (id: string) => { if (ownsDraft()) stagedID = id; },
      accepted: () => { if (generation === current) resetDraft(); },
    };
  };
  return { mode, switching, disabled, toggle, captureDraft, isolatedDraft };
}

export const MAX_ATTACHMENTS = 6;
export const MAX_ATTACHMENT_BYTES = 15 * 1024 * 1024;
export const MAX_IMAGE_DIMENSION_PX = 2048;

const DIRECT_IMAGE_MIMES = new Set([
  "image/png",
  "image/jpeg",
  "image/webp",
  "image/gif",
]);

const IMAGE_FILENAME_RE = /\.(png|jpe?g|webp|gif|bmp|tiff?|svg|heic|heif|avif)$/i;
const AUDIO_FILENAME_RE = /\.(mp3|wav|m4a|aac|ogg|oga|opus|flac)$/i;
const VIDEO_FILENAME_RE = /\.(mp4|mov|webm|mkv|avi|m4v)$/i;
const STAGED_MEDIA_OR_ARCHIVE_RE =
  /\.(mp4|mov|mkv|webm|avi|m4v|mp3|wav|m4a|aac|flac|ogg|opus|srt|vtt|ass|zip|tar|gz)$/i;

export function shouldStageFileToWorkspace(file: File): boolean {
  const mime = (file.type || "").toLowerCase();
  const name = file.name || "";
  if (mime.startsWith("video/") || mime.startsWith("audio/")) return true;
  if (STAGED_MEDIA_OR_ARCHIVE_RE.test(name)) return true;
  return file.size > MAX_ATTACHMENT_BYTES;
}
const SPREADSHEET_FILENAME_RE = /\.(xlsx|xls|ods|csv|tsv)$/i;
const DOCUMENT_FILENAME_RE = /\.(docx|doc|pptx|ppt|rtf)$/i;
const TEXT_FILENAME_RE =
  /\.(txt|md|markdown|json|jsonl|ya?ml|toml|xml|log|ini|conf|sh|bash|zsh|py|go|tsx?|jsx?|rs|java|c|cpp|h|hpp|cs|rb|php|swift|kt|dart|sql|html|css|scss|vue|svelte)$/i;

export function classifyAttachmentKind(filename: string, mime: string): AttachmentKind | null {
  const lowerMime = (mime || "").toLowerCase().trim().split(";")[0];
  const name = (filename || "").trim();
  if (lowerMime.startsWith("image/") || IMAGE_FILENAME_RE.test(name)) {
    return "image";
  }
  if (lowerMime === "application/pdf" || /\.pdf$/i.test(name)) {
    return "pdf";
  }
  if (lowerMime.startsWith("audio/") || AUDIO_FILENAME_RE.test(name)) {
    return "audio";
  }
  if (lowerMime.startsWith("video/") || VIDEO_FILENAME_RE.test(name)) {
    return "video";
  }
  if (
    lowerMime === "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet" ||
    lowerMime === "application/vnd.ms-excel" ||
    lowerMime === "application/excel" ||
    lowerMime === "application/x-excel" ||
    lowerMime === "application/x-msexcel" ||
    lowerMime === "application/vnd.oasis.opendocument.spreadsheet" ||
    lowerMime === "text/csv" ||
    lowerMime === "application/csv" ||
    lowerMime === "text/tab-separated-values" ||
    SPREADSHEET_FILENAME_RE.test(name)
  ) {
    return "spreadsheet";
  }
  if (
    lowerMime === "application/vnd.openxmlformats-officedocument.wordprocessingml.document" ||
    lowerMime === "application/msword" ||
    lowerMime === "application/vnd.openxmlformats-officedocument.presentationml.presentation" ||
    lowerMime === "application/vnd.ms-powerpoint" ||
    lowerMime === "application/rtf" ||
    lowerMime === "text/rtf" ||
    DOCUMENT_FILENAME_RE.test(name)
  ) {
    return "document";
  }
  if (
    lowerMime.startsWith("text/") ||
    lowerMime === "application/json" ||
    lowerMime === "application/xml" ||
    lowerMime === "application/javascript" ||
    lowerMime === "application/typescript" ||
    lowerMime === "application/x-yaml" ||
    TEXT_FILENAME_RE.test(name)
  ) {
    return "text";
  }
  return null;
}

function normalizeAttachmentMime(mime: string, filename: string, kind: AttachmentKind): string {
  const lower = (mime || "").toLowerCase().trim().split(";")[0];
  const ext = (filename.split(".").pop() || "").toLowerCase();
  if (kind === "pdf") return "application/pdf";
  if (kind === "audio") {
    if (lower.startsWith("audio/")) return lower;
    if (ext === "mp3") return "audio/mpeg";
    if (ext === "wav") return "audio/wav";
    if (ext === "m4a") return "audio/mp4";
    if (ext === "aac") return "audio/aac";
    if (ext === "flac") return "audio/flac";
    if (ext === "ogg" || ext === "oga" || ext === "opus") return "audio/ogg";
    return "audio/webm";
  }
  if (kind === "video") {
    if (lower.startsWith("video/")) return lower;
    if (ext === "mov") return "video/quicktime";
    if (ext === "webm") return "video/webm";
    if (ext === "mkv") return "video/x-matroska";
    if (ext === "avi") return "video/x-msvideo";
    return "video/mp4";
  }
  if (kind === "spreadsheet") {
    if (ext === "xlsx") {
      return "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet";
    }
    if (ext === "xls") return "application/vnd.ms-excel";
    if (ext === "ods") return "application/vnd.oasis.opendocument.spreadsheet";
    if (ext === "tsv") return "text/tab-separated-values";
    if (ext === "csv") return "text/csv";
    return lower || "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet";
  }
  if (kind === "document") {
    if (ext === "docx") {
      return "application/vnd.openxmlformats-officedocument.wordprocessingml.document";
    }
    if (ext === "doc") return "application/msword";
    if (ext === "pptx") {
      return "application/vnd.openxmlformats-officedocument.presentationml.presentation";
    }
    if (ext === "ppt") return "application/vnd.ms-powerpoint";
    if (ext === "rtf") return "application/rtf";
    return lower || "application/vnd.openxmlformats-officedocument.wordprocessingml.document";
  }
  if (kind === "text") {
    if (lower.startsWith("text/") || lower === "application/json" || lower === "application/xml") {
      return lower;
    }
    if (ext === "md" || ext === "markdown") return "text/markdown";
    if (ext === "json" || ext === "jsonl") return "application/json";
    return "text/plain";
  }
  if (lower === "image/jpg") return "image/jpeg";
  if (lower.startsWith("image/")) return lower;
  if (ext === "jpg" || ext === "jpeg") return "image/jpeg";
  if (ext === "webp") return "image/webp";
  if (ext === "gif") return "image/gif";
  return "image/png";
}

function convertDataUrlToPngIfNeeded(
  dataUrl: string,
  mime: string,
  filename: string
): Promise<{ dataUrl: string; mime: string; filename: string }> {
  if (mime === "image/gif" || mime === "image/svg+xml") {
    return Promise.resolve({ dataUrl, mime, filename });
  }
  const needsFormatConvert = !DIRECT_IMAGE_MIMES.has(mime);
  if (!needsFormatConvert && dataUrl.length < 1_600_000) {
    return Promise.resolve({ dataUrl, mime, filename });
  }
  if (typeof document === "undefined" || typeof Image === "undefined") {
    return Promise.resolve({
      dataUrl,
      mime: needsFormatConvert ? "image/png" : mime,
      filename,
    });
  }
  return new Promise((resolve) => {
    const img = new Image();
    img.onload = () => {
      try {
        const rawW = img.naturalWidth || img.width || 1;
        const rawH = img.naturalHeight || img.height || 1;
        const longest = Math.max(rawW, rawH);
        if (!needsFormatConvert && longest <= MAX_IMAGE_DIMENSION_PX) {
          resolve({ dataUrl, mime, filename });
          return;
        }
        const scale = longest > MAX_IMAGE_DIMENSION_PX ? MAX_IMAGE_DIMENSION_PX / longest : 1;
        const targetW = Math.max(1, Math.round(rawW * scale));
        const targetH = Math.max(1, Math.round(rawH * scale));
        const canvas = document.createElement("canvas");
        canvas.width = targetW;
        canvas.height = targetH;
        const ctx = canvas.getContext("2d");
        if (ctx) {
          ctx.imageSmoothingEnabled = true;
          ctx.imageSmoothingQuality = "high";
          ctx.drawImage(img, 0, 0, targetW, targetH);
          const outMime =
            !needsFormatConvert && (mime === "image/jpeg" || mime === "image/webp")
              ? mime
              : "image/png";
          const outUrl =
            outMime === "image/png"
              ? canvas.toDataURL("image/png")
              : canvas.toDataURL(outMime, 0.88);
          const outName = needsFormatConvert
            ? filename.replace(/\.[^.]+$/, "") + ".png"
            : filename;
          resolve({ dataUrl: outUrl, mime: outMime, filename: outName });
          return;
        }
      } catch {
        /* fallback to original dataUrl */
      }
      resolve({ dataUrl, mime: needsFormatConvert ? "image/png" : mime, filename });
    };
    img.onerror = () =>
      resolve({ dataUrl, mime: needsFormatConvert ? "image/png" : mime, filename });
    img.src = dataUrl;
  });
}

/**
 * Supports Cmd+V clipboard screenshot/Finder image paste, drag-and-drop files, and file picker
 * with size/count limits, loading/error feedback, and session-switch stale-read guard.
 */
export function createImageAttachments(
  sessionID?: Accessor<string | null>,
  directory?: Accessor<string>,
  options?: {
    resolveStageDirectory?: () => Promise<string | null> | string | null;
    folderRefs?: ReturnType<typeof createFolderReferences>;
  }
) {
  const [images, setImages] = createSignal<ImageItem[]>([]);
  const [dragging, setDragging] = createSignal(false);
  const [pendingCount, setPendingCount] = createSignal(0);
  const [notice, setNotice] = createSignal<string | null>(null);

  const currentKey = () => composerDraftKey(sessionID?.(), directory?.());
  const isValidTarget = (key: string, epoch: number) =>
    epoch === getDraftEpoch(key) && (key.startsWith("__new__") || !isSessionDeleted(key));

  const commitAttachmentForTarget = (
    targetKey: string,
    targetEpoch: number,
    item: ImageItem
  ): boolean => {
    if (!isValidTarget(targetKey, targetEpoch)) return false;
    if (currentKey() !== targetKey) {
      const existing = sessionDrafts.get(targetKey) ?? {
        text: "",
        images: [],
        pastes: [],
      };
      if (existing.images.length >= MAX_ATTACHMENTS) return false;
      setSessionDraft(targetKey, {
        ...existing,
        images: [...existing.images, item],
      });
      return true;
    }
    let committed = false;
    setImages((prev) => {
      if (prev.length >= MAX_ATTACHMENTS) {
        setNotice(t("timeline.attachmentLimitReached", { max: MAX_ATTACHMENTS }));
        return prev;
      }
      committed = true;
      return [...prev, item];
    });
    return committed;
  };

  const revokeBlobPreviewUrl = (url?: string) => {
    if (url && url.startsWith("blob:") && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
      try {
        URL.revokeObjectURL(url);
      } catch {
        /* ignore */
      }
    }
  };

  const addDataUrlImage = (
    item: { filename: string; mime: string; dataUrl: string; size?: number },
    targetKey = currentKey(),
    targetEpoch = getDraftEpoch(targetKey)
  ) => {
    if (!item.dataUrl) return;
    const rawName = item.filename || "screenshot.png";
    const kind = classifyAttachmentKind(rawName, item.mime) ?? "image";
    const normMime = normalizeAttachmentMime(item.mime, rawName, kind);
    const id = `img_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`;

    if (typeof window !== "undefined" && item.dataUrl.startsWith("data:")) {
      setPendingCount((n) => n + 1);
      void uploadPromptAttachment({
        sessionID: targetKey.startsWith("__new__") ? undefined : targetKey,
        filename: rawName,
        mime: normMime,
        dataUrl: item.dataUrl,
      })
        .then((uploaded) => {
          commitAttachmentForTarget(targetKey, targetEpoch, {
            id,
            filename: uploaded.filename || rawName,
            mime: uploaded.mime || normMime,
            dataUrl: uploaded.url || item.dataUrl,
            previewUrl: kind === "image" ? item.dataUrl : undefined,
            size: uploaded.size ?? item.size,
            kind: uploaded.kind || kind,
          });
        })
        .catch(() => {
          commitAttachmentForTarget(targetKey, targetEpoch, {
            id,
            filename: rawName,
            mime: normMime,
            dataUrl: item.dataUrl,
            previewUrl: kind === "image" ? item.dataUrl : undefined,
            size: item.size,
            kind,
          });
        })
        .finally(() => {
          setPendingCount((n) => Math.max(0, n - 1));
        });
      return;
    }

    commitAttachmentForTarget(targetKey, targetEpoch, {
      id,
      filename: rawName,
      mime: normMime,
      dataUrl: item.dataUrl,
      previewUrl: kind === "image" ? item.dataUrl : undefined,
      size: item.size,
      kind,
    });
  };

  const stageFileToWorkspace = async (
    file: File,
    targetKey = currentKey(),
    targetEpoch = getDraftEpoch(targetKey)
  ) => {
    if (targetKey !== currentKey() || !isValidTarget(targetKey, targetEpoch)) return;
    if (images().length + pendingCount() >= MAX_ATTACHMENTS) {
      setNotice(t("timeline.attachmentLimitReached", { max: MAX_ATTACHMENTS }));
      return;
    }
    setPendingCount((n) => n + 1);
    try {
      const targetDir = options?.resolveStageDirectory
        ? await options.resolveStageDirectory()
        : directory?.() || null;
      if (!isValidTarget(targetKey, targetEpoch)) return;
      // Only an explicit workspace resolver may move a new draft to its own
      // resolved directory. Never adopt a different session or a reset draft.
      if (targetKey !== currentKey()) {
        if (!options?.resolveStageDirectory || !targetKey.startsWith("__new__") || !targetDir ||
            sessionID?.() || composerDraftKey(null, targetDir) !== currentKey()) return;
        targetKey = currentKey();
        targetEpoch = getDraftEpoch(targetKey);
      }
      if (!targetDir) {
        setNotice(t("timeline.attachmentReadFailed", { name: file.name }));
        return;
      }
      const data = await stagePromptFile(targetDir, file);
      if (!data.ok || !data.path) {
        if (currentKey() === targetKey && isValidTarget(targetKey, targetEpoch)) {
          setNotice(data.error || t("timeline.attachmentReadFailed", { name: file.name }));
        }
        return;
      }
      const finalName = data.filename || file.name || "media.bin";
      const finalMime = data.mime || file.type || "application/octet-stream";
      const kind = classifyAttachmentKind(finalName, finalMime) ?? "document";
      const mediaUrl =
        data.url ||
        `/api/hoxi/file/content?path=${encodeURIComponent(data.path)}&directory=${encodeURIComponent(targetDir)}&raw=1`;
      let localPreviewUrl: string | undefined;
      if (
        (kind === "audio" || kind === "video" || kind === "image") &&
        typeof URL !== "undefined" &&
        typeof URL.createObjectURL === "function"
      ) {
        try {
          localPreviewUrl = URL.createObjectURL(file);
        } catch {
          localPreviewUrl = undefined;
        }
      }
      const committed = commitAttachmentForTarget(targetKey, targetEpoch, {
        id: `staged_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
        filename: finalName,
        mime: finalMime,
        dataUrl: mediaUrl,
        previewUrl: localPreviewUrl || mediaUrl,
        size: data.size ?? file.size,
        kind,
      });
      if (!committed && localPreviewUrl) {
        revokeBlobPreviewUrl(localPreviewUrl);
      }
    } catch (err) {
      if (currentKey() === targetKey && isValidTarget(targetKey, targetEpoch)) {
        setNotice(errorMessageOf(err, t("timeline.attachmentReadFailed", { name: file.name })));
      }
    } finally {
      setPendingCount((n) => Math.max(0, n - 1));
    }
  };

  const addFile = (
    file: File,
    originKey = currentKey(),
    originEpoch = getDraftEpoch(originKey)
  ) => {
    setNotice(null);
    const rawName = file.name || "screenshot.png";
    if (shouldStageFileToWorkspace(file) && (options?.resolveStageDirectory || directory?.())) {
      void stageFileToWorkspace(file, originKey, originEpoch);
      return;
    }
    const kind = classifyAttachmentKind(rawName, file.type || "");
    if (!kind) {
      setNotice(t("timeline.attachmentUnsupportedType", { name: rawName }));
      return;
    }
    if (file.size > MAX_ATTACHMENT_BYTES) {
      setNotice(
        t("timeline.attachmentTooLarge", {
          name: rawName,
          maxMB: Math.round(MAX_ATTACHMENT_BYTES / (1024 * 1024)),
        })
      );
      return;
    }
    if (images().length + pendingCount() >= MAX_ATTACHMENTS) {
      setNotice(t("timeline.attachmentLimitReached", { max: MAX_ATTACHMENTS }));
      return;
    }

    const normMime = normalizeAttachmentMime(file.type, rawName, kind);
    setPendingCount((n) => n + 1);

    const reader = new FileReader();
    reader.onerror = () => {
      setPendingCount((n) => Math.max(0, n - 1));
      setNotice(t("timeline.attachmentReadFailed", { name: rawName }));
    };
    reader.onload = () => {
      setPendingCount((n) => Math.max(0, n - 1));
      if (typeof reader.result !== "string") {
        setNotice(t("timeline.attachmentReadFailed", { name: rawName }));
        return;
      }
      if (kind === "image") {
        void convertDataUrlToPngIfNeeded(reader.result, normMime, rawName).then((converted) => {
          addDataUrlImage(
            { ...converted, size: file.size },
            originKey,
            originEpoch
          );
        });
      } else {
        addDataUrlImage(
          { filename: rawName, mime: normMime, dataUrl: reader.result, size: file.size },
          originKey,
          originEpoch
        );
      }
    };
    reader.readAsDataURL(file);
  };

  const removeImage = (id: string) => {
    setImages((prev) => {
      const removed = prev.find((item) => item.id === id);
      if (removed) revokeBlobPreviewUrl(removed.previewUrl);
      return prev.filter((item) => item.id !== id);
    });
  };

  const clearImages = () => {
    for (const item of images()) {
      revokeBlobPreviewUrl(item.previewUrl);
    }
    setImages([]);
    setNotice(null);
  };

  const handleClipboardPaste = createComposerPasteHandler({
    sessionID,
    directory,
    hasStageDirectory: () => Boolean(options?.resolveStageDirectory || directory?.()),
    currentKey,
    images,
    pendingCount,
    maxAttachments: MAX_ATTACHMENTS,
    adjustPendingCount: (delta) => setPendingCount((n) => Math.max(0, n + delta)),
    setNotice,
    classifyAttachmentKind,
    normalizeAttachmentMime,
    shouldStageFileToWorkspace,
    commitAttachmentForTarget,
    addDataUrlImage,
    addFile,
    stageFileToWorkspace,
  });

  const dropCoordinator = createComposerDropCoordinator({
    sessionID,
    directory,
    currentKey,
    remainingAttachmentSlots: () => Math.max(0, MAX_ATTACHMENTS - (images().length + pendingCount())),
    addFile,
    canAcceptFile: (file) =>
      classifyAttachmentKind(file.name || "", file.type || "") !== null ||
      shouldStageFileToWorkspace(file),
    setDragging,
    setNotice,
    adjustPendingCount: (delta) => setPendingCount((n) => Math.max(0, n + delta)),
    folderRefs: options?.folderRefs,
  });

  const handleDragOver = (ev: DragEvent) => {
    if (!isAcceptedComposerDrag(ev.dataTransfer)) return;
    ev.preventDefault();
    setDragging(true);
  };

  const handleDragLeave = () => {
    setDragging(false);
  };

  const handleDrop = (ev: DragEvent) => {
    dropCoordinator.handleDrop(ev);
  };

  const toPromptAttachments = (): PromptAttachment[] =>
    images().map((img) => ({
      type: "file",
      mime: img.mime,
      filename: img.filename,
      url: img.dataUrl,
    }));

  const restoreFromAttachments = (atts: PromptAttachment[]) => {
    if (!atts || atts.length === 0) return;
    setImages((prev) => [
      ...prev,
      ...atts.map((a, idx) => ({
        id: `img_restored_${Date.now()}_${idx}`,
        filename: a.filename || "image.png",
        mime: a.mime,
        dataUrl: a.url,
        kind: classifyAttachmentKind(a.filename || "", a.mime || "") ?? "image",
      })),
    ]);
  };

  const replaceImages = (items: ImageItem[]) => {
    setImages(items);
    setNotice(null);
  };

  return {
    images,
    dragging,
    pendingCount,
    notice,
    setNotice,
    clearNotice: () => setNotice(null),
    addFile,
    removeImage,
    clearImages,
    replaceImages,
    handleClipboardPaste,
    handleDragOver,
    handleDragLeave,
    handleDrop,
    bindDesktopFileDrop: dropCoordinator.bindDesktopFileDrop,
    handleNativePathsDrop: dropCoordinator.handleNativePathsDrop,
    toPromptAttachments,
    restoreFromAttachments,
  };
}
