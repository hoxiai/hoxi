// web/src/components/timeline/composer-paste.ts
// Composer clipboard paste coordinator: restores Hoxi copied message attachments
// (images, videos, audio, PDFs, spreadsheets, documents, files) alongside text,
// handles cross-session / cross-workspace re-staging, and reads native desktop
// pasteboard images and staged media/large files.
import type { Accessor } from "solid-js";
import { t } from "../../i18n";
import {
  fetchClipboardAttachmentFile,
  matchMessageClipboardOnPaste,
  normalizeFolderPath,
  readNativeClipboardAttachments,
  type MessageClipboardAttachment,
} from "../../store/workspace";
import { getDraftEpoch, type AttachmentKind, type ImageItem } from "./composer-drafts";

const STAGED_MEDIA_OR_ARCHIVE_NAME_RE =
  /\.(mp4|mov|mkv|webm|avi|m4v|mp3|wav|m4a|aac|flac|ogg|opus|srt|vtt|ass|zip|tar|gz)$/i;

function parseStagedContentURL(raw: string): { path: string; directory?: string } | null {
  const trimmed = raw.trim();
  if (!trimmed.includes("/api/hoxi/file/content?") && !trimmed.includes("/file/content?")) {
    return null;
  }
  try {
    const parsed = new URL(
      trimmed,
      typeof window !== "undefined" ? window.location.origin : "http://localhost"
    );
    if (
      parsed.pathname !== "/api/hoxi/file/content" &&
      parsed.pathname !== "/file/content" &&
      parsed.pathname !== "/api/file/content"
    ) {
      return null;
    }
    const stagedPath = (parsed.searchParams.get("path") || "").trim();
    if (!stagedPath) return null;
    const directory = (parsed.searchParams.get("directory") || "").trim() || undefined;
    return { path: stagedPath, directory };
  } catch {
    return null;
  }
}

function isGatewayAttachmentURL(raw: string): boolean {
  const trimmed = raw.trim();
  return (
    /\/api\/hoxi\/attachments\/att_[A-Za-z0-9_-]+(?:\/|$|\?)/.test(trimmed) ||
    /^hoxi-attachment:\/\/att_[A-Za-z0-9_-]+(?:\/|$|\?)/.test(trimmed)
  );
}

function isRemoteURL(raw: string): boolean {
  const trimmed = raw.trim();
  if (!/^https?:\/\//i.test(trimmed)) return false;
  try {
    const host = new URL(trimmed).hostname.toLowerCase();
    return host !== "127.0.0.1" && host !== "localhost" && host !== "::1" && host !== "[::1]";
  } catch {
    return false;
  }
}

function looksLikeCopiedAttachmentFilenames(
  text: string,
  maxFiles: number,
  classifyAttachmentKind: (filename: string, mime: string) => AttachmentKind | null
): boolean {
  const trimmed = text.trim();
  if (!trimmed || trimmed.length > 1024) return false;
  const lines = trimmed
    .split(/\r?\n/)
    .map((l) => l.trim())
    .filter(Boolean);
  if (lines.length === 0 || lines.length > maxFiles) return false;
  return lines.every(
    (line) =>
      !line.includes("://") &&
      (classifyAttachmentKind(line, "") !== null || STAGED_MEDIA_OR_ARCHIVE_NAME_RE.test(line))
  );
}

export interface ComposerPasteCoordinatorParams {
  sessionID?: Accessor<string | null>;
  directory?: Accessor<string>;
  hasStageDirectory: () => boolean;
  currentKey: () => string;
  images: Accessor<ImageItem[]>;
  pendingCount: Accessor<number>;
  maxAttachments: number;
  adjustPendingCount: (delta: number) => void;
  setNotice: (val: string | null) => void;
  classifyAttachmentKind: (filename: string, mime: string) => AttachmentKind | null;
  normalizeAttachmentMime: (mime: string, filename: string, kind: AttachmentKind) => string;
  shouldStageFileToWorkspace: (file: File) => boolean;
  commitAttachmentForTarget: (targetKey: string, targetEpoch: number, item: ImageItem) => boolean;
  addDataUrlImage: (
    item: { filename: string; mime: string; dataUrl: string; size?: number },
    targetKey: string,
    targetEpoch: number
  ) => void;
  addFile: (file: File, targetKey?: string, targetEpoch?: number) => void;
  stageFileToWorkspace: (file: File, targetKey: string, targetEpoch: number) => Promise<void>;
}

export function createComposerPasteHandler(params: ComposerPasteCoordinatorParams) {
  let clipItemSeq = 0;

  const nextClipID = (prefix: string) =>
    `${prefix}_${Date.now()}_${++clipItemSeq}_${Math.random().toString(36).slice(2, 6)}`;

  const commitDirectAttachment = (
    att: MessageClipboardAttachment,
    kind: AttachmentKind,
    normMime: string,
    originKey: string,
    originEpoch: number
  ) => {
    params.commitAttachmentForTarget(originKey, originEpoch, {
      id: nextClipID("clip"),
      filename: att.filename,
      mime: normMime,
      dataUrl: att.url,
      previewUrl:
        kind === "image" || kind === "video" || kind === "audio" ? att.url : undefined,
      size: att.size,
      kind,
    });
  };

  const rematerializeAttachment = (
    att: MessageClipboardAttachment,
    kind: AttachmentKind,
    normMime: string,
    originKey: string,
    originEpoch: number
  ) => {
    params.adjustPendingCount(1);
    let released = false;
    const releasePending = () => {
      if (released) return;
      released = true;
      params.adjustPendingCount(-1);
    };
    void fetchClipboardAttachmentFile(att)
      .then((file) => {
        releasePending();
        if (originEpoch !== getDraftEpoch(originKey)) return;
        if (params.shouldStageFileToWorkspace(file) && params.hasStageDirectory()) {
          void params.stageFileToWorkspace(file, originKey, originEpoch);
          return;
        }
        params.addFile(file, originKey, originEpoch);
      })
      .catch(() => {
        releasePending();
        if (originEpoch !== getDraftEpoch(originKey)) return;
        commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
      })
      .finally(() => {
        releasePending();
      });
  };

  const restoreCopiedAttachments = (
    attachments: MessageClipboardAttachment[],
    originKey: string,
    originEpoch: number
  ) => {
    if (attachments.length === 0) return;
    params.setNotice(null);
    const targetSessionID = params.sessionID?.() ?? null;
    const targetDir = normalizeFolderPath(params.directory?.() || "");
    const existingURLs = new Set(params.images().map((item) => item.dataUrl));
    let reservedSlots = params.images().length + params.pendingCount();

    for (const att of attachments) {
      if (existingURLs.has(att.url)) continue;
      if (reservedSlots >= params.maxAttachments) {
        params.setNotice(t("timeline.attachmentLimitReached", { max: params.maxAttachments }));
        break;
      }
      existingURLs.add(att.url);
      reservedSlots++;

      const kind = params.classifyAttachmentKind(att.filename, att.mime) ?? "document";
      const normMime = params.normalizeAttachmentMime(att.mime, att.filename, kind);

      if (att.url.startsWith("data:")) {
        if ((kind === "video" || kind === "audio") && params.hasStageDirectory()) {
          rematerializeAttachment(att, kind, normMime, originKey, originEpoch);
        } else {
          params.addDataUrlImage(
            { filename: att.filename, mime: normMime, dataUrl: att.url, size: att.size },
            originKey,
            originEpoch
          );
        }
        continue;
      }

      const staged = parseStagedContentURL(att.url);
      if (staged) {
        const srcDir = normalizeFolderPath(staged.directory || att.sourceDirectory || "");
        const inInputs = staged.path.replace(/\\/g, "/").startsWith("inputs/");
        const sameDir = Boolean(targetDir && srcDir && srcDir === targetDir);
        if (sameDir && (inInputs || (kind !== "video" && kind !== "audio"))) {
          commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
        } else if (params.hasStageDirectory() || kind !== "video") {
          rematerializeAttachment(att, kind, normMime, originKey, originEpoch);
        } else {
          commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
        }
        continue;
      }

      if (isGatewayAttachmentURL(att.url)) {
        if (kind === "video") {
          const sameSession = Boolean(
            targetSessionID && att.sourceSessionID && targetSessionID === att.sourceSessionID
          );
          const sameDir =
            !att.sourceDirectory ||
            !targetDir ||
            normalizeFolderPath(att.sourceDirectory) === targetDir;
          if (sameSession && sameDir) {
            commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
          } else {
            rematerializeAttachment(att, kind, normMime, originKey, originEpoch);
          }
        } else {
          commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
        }
        continue;
      }

      if (isRemoteURL(att.url)) {
        rematerializeAttachment(att, kind, normMime, originKey, originEpoch);
        continue;
      }

      commitDirectAttachment(att, kind, normMime, originKey, originEpoch);
    }
  };

  const applyNativeClipboardResult = (
    res: {
      images: Array<{ filename: string; mime: string; dataUrl: string }>;
      staged: Array<{ filename: string; mime: string; url: string; path: string; size: number }>;
    },
    originKey: string,
    originEpoch: number
  ): number => {
    let added = 0;
    for (const item of res.staged) {
      const kind = params.classifyAttachmentKind(item.filename, item.mime) ?? "document";
      const normMime = params.normalizeAttachmentMime(item.mime, item.filename, kind);
      if (
        params.commitAttachmentForTarget(originKey, originEpoch, {
          id: nextClipID("staged_clip"),
          filename: item.filename,
          mime: normMime,
          dataUrl: item.url,
          previewUrl: item.url,
          size: item.size,
          kind,
        })
      ) {
        added++;
      }
    }
    for (const img of res.images) {
      params.addDataUrlImage(img, originKey, originEpoch);
      added++;
    }
    return added;
  };

  return (ev: ClipboardEvent, onFallbackText?: (text: string) => void): boolean => {
    const originKey = params.currentKey();
    const originEpoch = getDraftEpoch(originKey);
    const items = Array.from(ev.clipboardData?.items ?? []);
    const itemFiles: File[] = [];
    const isAcceptedClipboardFile = (f: File) =>
      params.classifyAttachmentKind(f.name || "", f.type || "") !== null ||
      params.shouldStageFileToWorkspace(f);
    for (const item of items) {
      if (item.kind === "file") {
        const f = item.getAsFile();
        if (f && isAcceptedClipboardFile(f)) {
          itemFiles.push(f);
        }
      }
    }
    if (itemFiles.length === 0 && ev.clipboardData?.files?.length) {
      for (const f of Array.from(ev.clipboardData.files)) {
        if (isAcceptedClipboardFile(f)) {
          itemFiles.push(f);
        }
      }
    }

    const plainText = ev.clipboardData?.getData("text/plain") ?? "";

    // First check whether this paste matches a Hoxi message or attachment copy.
    const matched = matchMessageClipboardOnPaste({
      plainText,
      hasClipboardFiles: itemFiles.length > 0,
    });
    if (matched) {
      restoreCopiedAttachments(matched.attachments, originKey, originEpoch);
      if (matched.suppressDefaultText) {
        ev.preventDefault();
        if (matched.insertText) {
          onFallbackText?.(matched.insertText);
        }
        return true;
      }
      // Allow native textarea insertion / pasteCollapse to handle the matching text.
      return false;
    }

    // macOS Finder Cmd+C on a file puts its filename in text/plain (and Finder's file icon in image/*).
    // Prefer reading the actual file URL from NSPasteboard first, except when clipboard already carries
    // a staged media/large file that should stream directly to workspace inputs/.
    if (
      looksLikeCopiedAttachmentFilenames(
        plainText,
        params.maxAttachments,
        params.classifyAttachmentKind
      ) &&
      !itemFiles.some(params.shouldStageFileToWorkspace)
    ) {
      ev.preventDefault();
      params.adjustPendingCount(1);
      let released = false;
      const releasePending = () => {
        if (released) return;
        released = true;
        params.adjustPendingCount(-1);
      };
      void readNativeClipboardAttachments({
        filesOnly: true,
        directory: params.directory?.() || undefined,
      })
        .then((nativeRes) => {
          releasePending();
          const added = applyNativeClipboardResult(nativeRes, originKey, originEpoch);
          if (added > 0) return;
          if (itemFiles.length > 0) {
            for (const f of itemFiles) params.addFile(f, originKey, originEpoch);
          } else {
            onFallbackText?.(plainText);
          }
        })
        .catch(() => {
          releasePending();
          if (itemFiles.length > 0) {
            for (const f of itemFiles) params.addFile(f, originKey, originEpoch);
          } else {
            onFallbackText?.(plainText);
          }
        })
        .finally(() => {
          releasePending();
        });
      return true;
    }

    if (itemFiles.length > 0) {
      ev.preventDefault();
      for (const file of itemFiles) {
        params.addFile(file, originKey, originEpoch);
      }
      return true;
    }

    const html = ev.clipboardData?.getData("text/html") ?? "";
    if (!plainText.trim() && html) {
      const m = html.match(/src=["'](data:image\/([a-zA-Z0-9.+-]+);base64,[^"']+)["']/i);
      if (m?.[1]) {
        ev.preventDefault();
        const ext = (m[2] || "png").toLowerCase().replace("jpeg", "jpg");
        params.addDataUrlImage(
          {
            filename: `clipboard.${ext}`,
            mime: `image/${(m[2] || "png").toLowerCase()}`,
            dataUrl: m[1],
          },
          originKey,
          originEpoch
        );
        return true;
      }
    }

    if (!plainText) {
      ev.preventDefault();
      params.adjustPendingCount(1);
      void readNativeClipboardAttachments({
        directory: params.directory?.() || undefined,
      })
        .then((nativeRes) => {
          applyNativeClipboardResult(nativeRes, originKey, originEpoch);
        })
        .catch(() => {})
        .finally(() => {
          params.adjustPendingCount(-1);
        });
      return true;
    }

    return false;
  };
}
