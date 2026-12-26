// web/src/store/message-clipboard.ts
// Rich clipboard coordinator for conversation messages and attachments.
// Preserves text + all attachment kinds (image, video, audio, PDF, document,
// spreadsheet, code/text) across Copy -> Paste inside Hoxi, while writing
// clean OS clipboard payloads (plain text, PNG image, or native file URLs on
// desktop) for external apps and invalidating stale entries on external copies.
import { hoxiAPI } from "../services/api";
import {
  fetchAttachmentResourceBlob,
  isRemoteHTTPResourceURL,
  readClipboardAttachments,
  writeClipboardFiles,
  type ClipboardFileRef,
  type NativeClipboardReadResult,
} from "../services/clipboard";
import { writeDesktopClipboard } from "../services/desktop-events";
import { isWailsDesktopWebView } from "../services/http";
import { isAnyPortalMode } from "./portal-mode";

export interface MessageClipboardAttachment {
  filename: string;
  mime: string;
  url: string;
  size?: number;
  sourceSessionID?: string;
  sourceDirectory?: string;
}

export interface CopyMessageClipboardInput {
  text?: string;
  attachments?: Array<{
    url?: string;
    mime?: string;
    filename?: string;
    size?: number;
    sourceSessionID?: string;
    sourceDirectory?: string;
  }>;
  sourceSessionID?: string;
  sourceDirectory?: string;
}

export interface MatchedMessageClipboardPaste {
  insertText: string;
  attachments: MessageClipboardAttachment[];
  /** When true, the caller should preventDefault() on the paste event instead of inserting OS plainText. */
  suppressDefaultText: boolean;
}

type OSClipboardMode = "text" | "image" | "files" | "none";

interface StoredMessageClipboard {
  id: string;
  clipboardText: string;
  insertText: string;
  attachments: MessageClipboardAttachment[];
  osMode: OSClipboardMode;
  osFileNames?: string[];
  copiedAt: number;
  windowBlurredAfterCopy: boolean;
}

const MAX_CLIPBOARD_ATTACHMENTS = 6;
const IMAGE_EXT_RE = /\.(png|jpe?g|webp|gif|bmp|tiff?|svg|heic|heif|avif)$/i;
const VIDEO_EXT_RE = /\.(mp4|mov|webm|mkv|avi|m4v)$/i;
const AUDIO_EXT_RE = /\.(mp3|wav|m4a|aac|ogg|oga|opus|flac)$/i;

let currentEntry: StoredMessageClipboard | null = null;
let copySeq = 0;
let listenersBound = false;
let handledDomCopyEvent: Event | null = null;

function normalizeLineEndings(raw: string): string {
  return raw.replace(/\r\n?/g, "\n");
}

function stripQueryAndHash(raw: string): string {
  return raw.split(/[?#]/, 1)[0] || "";
}

function basenameOfPath(raw: string): string {
  const cleaned = stripQueryAndHash(raw).replace(/\\/g, "/");
  const parts = cleaned.split("/").filter(Boolean);
  return parts.length > 0 ? parts[parts.length - 1] : "";
}

function parseStagedPathFromURL(raw: string): { path: string; directory?: string } | null {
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

function isGatewayAttachmentRefURL(raw: string): boolean {
  const trimmed = raw.trim();
  return (
    /\/api\/hoxi\/attachments\/att_[A-Za-z0-9_-]+(?:\/|$|\?)/.test(trimmed) ||
    /^hoxi-attachment:\/\/att_[A-Za-z0-9_-]+(?:\/|$|\?)/.test(trimmed)
  );
}

function isDesktopCopyableFileURL(raw: string): boolean {
  return isGatewayAttachmentRefURL(raw) || Boolean(parseStagedPathFromURL(raw));
}

function inferMimeFromInput(url: string, filename: string, mime?: string): string {
  const cleaned = (mime || "").trim().toLowerCase().split(";")[0];
  if (cleaned) return cleaned === "image/jpg" ? "image/jpeg" : cleaned;
  const dataMatch = url.trim().match(/^data:([^;,]+)/i);
  if (dataMatch?.[1]) return dataMatch[1].toLowerCase();
  const ext = (filename.split(".").pop() || "").toLowerCase();
  switch (ext) {
    case "png": return "image/png";
    case "jpg":
    case "jpeg": return "image/jpeg";
    case "webp": return "image/webp";
    case "gif": return "image/gif";
    case "svg": return "image/svg+xml";
    case "mp4":
    case "m4v": return "video/mp4";
    case "mov": return "video/quicktime";
    case "webm": return "video/webm";
    case "mkv": return "video/x-matroska";
    case "avi": return "video/x-msvideo";
    case "mp3": return "audio/mpeg";
    case "wav": return "audio/wav";
    case "m4a": return "audio/mp4";
    case "aac": return "audio/aac";
    case "ogg":
    case "oga":
    case "opus": return "audio/ogg";
    case "flac": return "audio/flac";
    case "pdf": return "application/pdf";
    case "csv": return "text/csv";
    case "json": return "application/json";
    case "md":
    case "markdown": return "text/markdown";
    default: return "application/octet-stream";
  }
}

function deriveFilename(url: string, filename?: string, mime?: string): string {
  const explicit = (filename || "").trim();
  if (explicit) return explicit;
  const staged = parseStagedPathFromURL(url);
  if (staged) {
    const base = basenameOfPath(staged.path);
    if (base) return base;
  }
  if (!url.startsWith("data:") && !url.startsWith("blob:")) {
    const base = basenameOfPath(url);
    if (base && base !== "content" && !/^att_[A-Za-z0-9_-]+$/.test(base)) {
      try {
        return decodeURIComponent(base);
      } catch {
        return base;
      }
    }
  }
  const m = (mime || "").toLowerCase();
  if (m.startsWith("image/")) return "image.png";
  if (m.startsWith("video/")) return "video.mp4";
  if (m.startsWith("audio/")) return "audio.mp3";
  if (m === "application/pdf") return "document.pdf";
  return "attachment";
}

function isImageAttachmentItem(att: { url: string; mime?: string; filename?: string }): boolean {
  const mime = (att.mime || "").toLowerCase();
  return (
    mime.startsWith("image/") ||
    /^data:image\//i.test(att.url || "") ||
    IMAGE_EXT_RE.test(att.filename || "")
  );
}

export function isVideoAttachmentItem(att: { url?: string; mime?: string; filename?: string }): boolean {
  const mime = (att.mime || "").toLowerCase();
  return (
    mime.startsWith("video/") ||
    /^data:video\//i.test(att.url || "") ||
    VIDEO_EXT_RE.test(att.filename || "")
  );
}

export function isAudioAttachmentItem(att: { url?: string; mime?: string; filename?: string }): boolean {
  const mime = (att.mime || "").toLowerCase();
  return (
    mime.startsWith("audio/") ||
    /^data:audio\//i.test(att.url || "") ||
    AUDIO_EXT_RE.test(att.filename || "")
  );
}

export function normalizeMessageClipboardAttachments(
  raw: CopyMessageClipboardInput["attachments"],
  defaults?: { sourceSessionID?: string; sourceDirectory?: string }
): MessageClipboardAttachment[] {
  if (!Array.isArray(raw) || raw.length === 0) return [];
  const out: MessageClipboardAttachment[] = [];
  const seen = new Set<string>();
  for (const item of raw) {
    const url = (item?.url || "").trim();
    if (!url || seen.has(url)) continue;
    seen.add(url);
    const filename = deriveFilename(url, item?.filename, item?.mime);
    const mime = inferMimeFromInput(url, filename, item?.mime);
    const staged = parseStagedPathFromURL(url);
    out.push({
      url,
      filename,
      mime,
      ...(typeof item?.size === "number" && item.size > 0 ? { size: item.size } : {}),
      ...(item?.sourceSessionID || defaults?.sourceSessionID
        ? { sourceSessionID: item?.sourceSessionID || defaults?.sourceSessionID }
        : {}),
      ...(item?.sourceDirectory || staged?.directory || defaults?.sourceDirectory
        ? { sourceDirectory: item?.sourceDirectory || staged?.directory || defaults?.sourceDirectory }
        : {}),
    });
    if (out.length >= MAX_CLIPBOARD_ATTACHMENTS) break;
  }
  return out;
}

function ensureLifecycleListeners(): void {
  if (listenersBound) return;
  if (typeof window === "undefined" || typeof document === "undefined") return;
  listenersBound = true;
  window.addEventListener("blur", () => {
    if (currentEntry) {
      currentEntry.windowBlurredAfterCopy = true;
    }
  });
  document.addEventListener("copy", (ev) => {
    if (handledDomCopyEvent && ev === handledDomCopyEvent) {
      handledDomCopyEvent = null;
      return;
    }
    currentEntry = null;
  });
}

function setCurrentEntry(entry: Omit<StoredMessageClipboard, "id" | "copiedAt" | "windowBlurredAfterCopy">): void {
  ensureLifecycleListeners();
  currentEntry = {
    ...entry,
    id: `mclip_${Date.now()}_${++copySeq}`,
    copiedAt: Date.now(),
    windowBlurredAfterCopy: false,
  };
}

export function clearMessageClipboard(): void {
  currentEntry = null;
}

export function markMessageClipboardBlurredForTest(): void {
  if (currentEntry) currentEntry.windowBlurredAfterCopy = true;
}

export function peekMessageClipboardForTest(): Readonly<StoredMessageClipboard> | null {
  return currentEntry;
}

function blobToDataURL(blob: Blob): Promise<string> {
  return new Promise((resolve, reject) => {
    const reader = new FileReader();
    reader.onload = () => {
      if (typeof reader.result === "string") resolve(reader.result);
      else reject(new Error("Failed to encode image"));
    };
    reader.onerror = () => reject(reader.error || new Error("Failed to read blob"));
    reader.readAsDataURL(blob);
  });
}

function renderImageURLToPngBlob(url: string, crossOrigin?: string): Promise<Blob> {
  return new Promise((resolve, reject) => {
    const img = new Image();
    if (crossOrigin) img.crossOrigin = crossOrigin;
    img.onload = () => {
      try {
        const width = img.naturalWidth || img.width || 1024;
        const height = img.naturalHeight || img.height || 1024;
        const canvas = document.createElement("canvas");
        canvas.width = width;
        canvas.height = height;
        const ctx = canvas.getContext("2d");
        if (!ctx) {
          reject(new Error("Canvas unavailable"));
          return;
        }
        ctx.drawImage(img, 0, 0, width, height);
        canvas.toBlob(
          (blob) => {
            if (blob) resolve(blob);
            else reject(new Error("PNG conversion failed"));
          },
          "image/png"
        );
      } catch (err) {
        reject(err instanceof Error ? err : new Error("Canvas export blocked"));
      }
    };
    img.onerror = () => reject(new Error("Image decode failed"));
    img.src = url;
  });
}

async function blobToPngBlob(blob: Blob): Promise<Blob> {
  const mime = (blob.type || "").toLowerCase();
  if (mime === "image/png") return blob;
  const objectURL = URL.createObjectURL(blob);
  try {
    return await renderImageURLToPngBlob(objectURL);
  } finally {
    URL.revokeObjectURL(objectURL);
  }
}

async function loadImageSourceAsPngBlob(src: string): Promise<Blob> {
  const trimmed = src.trim();
  if (!trimmed) throw new Error("Empty image source");
  try {
    const blob = await fetchAttachmentResourceBlob(trimmed);
    return await blobToPngBlob(blob);
  } catch (err) {
    if (isRemoteHTTPResourceURL(trimmed)) {
      return renderImageURLToPngBlob(trimmed, "anonymous");
    }
    throw err;
  }
}

async function writeBrowserClipboardPng(pngBlobPromise: Promise<Blob>): Promise<boolean> {
  if (
    typeof navigator === "undefined" ||
    !navigator.clipboard?.write ||
    typeof ClipboardItem === "undefined"
  ) {
    return false;
  }
  try {
    // Passing the Promise directly keeps WebKit/Chromium user-gesture activation alive.
    await navigator.clipboard.write([new ClipboardItem({ "image/png": pngBlobPromise })]);
    return true;
  } catch {
    try {
      const resolved = await pngBlobPromise;
      await navigator.clipboard.write([new ClipboardItem({ "image/png": resolved })]);
      return true;
    } catch {
      return false;
    }
  }
}

export async function copyImageSourceToClipboard(
  src: string,
  meta?: {
    filename?: string;
    mime?: string;
    sourceSessionID?: string;
    sourceDirectory?: string;
  }
): Promise<boolean> {
  const trimmed = src.trim();
  if (!trimmed) return false;

  const pngPromise = loadImageSourceAsPngBlob(trimmed);
  // Prevent unhandled rejection if clipboard APIs are unavailable before awaiting.
  pngPromise.catch(() => undefined);

  const recordCopiedImage = () => {
    const normalized = normalizeMessageClipboardAttachments(
      [
        {
          url: trimmed,
          filename: meta?.filename,
          mime: meta?.mime || "image/png",
          sourceSessionID: meta?.sourceSessionID,
          sourceDirectory: meta?.sourceDirectory,
        },
      ],
      {
        sourceSessionID: meta?.sourceSessionID,
        sourceDirectory: meta?.sourceDirectory,
      }
    );
    if (normalized.length > 0) {
      setCurrentEntry({
        clipboardText: "",
        insertText: "",
        attachments: normalized,
        osMode: "image",
      });
    }
  };

  // Inside the Wails desktop WebView, write directly via the native desktop
  // pasteboard endpoint first to avoid WKWebView/WebView2 clipboard restrictions.
  if (isWailsDesktopWebView() && !isAnyPortalMode()) {
    try {
      const pngBlob = await pngPromise;
      const dataUrl = await blobToDataURL(pngBlob);
      await hoxiAPI.writeClipboardImage(dataUrl);
      recordCopiedImage();
      return true;
    } catch {
      const ok = await writeBrowserClipboardPng(pngPromise);
      if (ok) recordCopiedImage();
      return ok;
    }
  }

  if (await writeBrowserClipboardPng(pngPromise)) {
    recordCopiedImage();
    return true;
  }

  // Fallback for local browser sessions talking to the local Hoxi gateway.
  if (!isAnyPortalMode()) {
    try {
      const pngBlob = await pngPromise;
      const dataUrl = await blobToDataURL(pngBlob);
      await hoxiAPI.writeClipboardImage(dataUrl);
      recordCopiedImage();
      return true;
    } catch {
      return false;
    }
  }

  return false;
}

export async function copyAttachmentTextValue(value: string): Promise<boolean> {
  const trimmed = value.trim();
  if (!trimmed) return false;
  try {
    await writeDesktopClipboard(trimmed);
    clearMessageClipboard();
    return true;
  } catch {
    return false;
  }
}

async function tryWriteTextToOSClipboard(text: string): Promise<boolean> {
  try {
    await writeDesktopClipboard(text);
    return true;
  } catch {
    return false;
  }
}

function buildAttachmentOnlyFallbackText(attachments: MessageClipboardAttachment[]): string {
  return attachments
    .map((att) => (isRemoteHTTPResourceURL(att.url) ? att.url : att.filename))
    .filter(Boolean)
    .join("\n");
}

/**
 * Copies a conversation message (text and/or attachments) to the clipboard.
 * - Text + attachments: writes clean plain text to OS clipboard and caches
 *   attachment metadata matched against that exact plain text on paste.
 * - Single image only: writes PNG to OS clipboard so both Hoxi and external
 *   apps can paste the image.
 * - Video / audio / file / multi-attachment only: writes native OS file URLs
 *   on desktop when all attachments are local Hoxi files, falling back to
 *   readable filenames/links on web/portal/remote while keeping full attachment
 *   restoration on paste inside Hoxi.
 */
export async function copyMessageToClipboard(
  input: CopyMessageClipboardInput
): Promise<boolean> {
  const text = (input.text || "").trim();
  const attachments = normalizeMessageClipboardAttachments(input.attachments, {
    sourceSessionID: input.sourceSessionID,
    sourceDirectory: input.sourceDirectory,
  });

  if (!text && attachments.length === 0) return false;

  if (text) {
    const wrote = await tryWriteTextToOSClipboard(text);
    if (!wrote && attachments.length === 0) return false;
    if (attachments.length > 0) {
      setCurrentEntry({
        clipboardText: wrote ? normalizeLineEndings(text) : "",
        insertText: text,
        attachments,
        osMode: wrote ? "text" : "none",
      });
    } else {
      clearMessageClipboard();
    }
    return true;
  }

  // Attachment-only copy: single image -> PNG image on OS clipboard.
  if (attachments.length === 1 && isImageAttachmentItem(attachments[0])) {
    const img = attachments[0];
    const ok = await copyImageSourceToClipboard(img.url, {
      filename: img.filename,
      mime: img.mime,
      sourceSessionID: img.sourceSessionID,
      sourceDirectory: img.sourceDirectory,
    });
    if (ok) return true;
  }

  // Attachment-only copy: desktop local file(s) -> native OS pasteboard file URLs.
  if (!isAnyPortalMode() && attachments.every((att) => isDesktopCopyableFileURL(att.url))) {
    try {
      const refs: ClipboardFileRef[] = attachments.map((att) => ({
        url: att.url,
        filename: att.filename,
        directory: att.sourceDirectory,
        sessionID: att.sourceSessionID,
      }));
      const res = await writeClipboardFiles(refs);
      if (res.ok) {
        const expectedNames =
          res.filenames.length > 0 ? res.filenames : attachments.map((a) => a.filename);
        setCurrentEntry({
          clipboardText: "",
          insertText: "",
          attachments,
          osMode: "files",
          osFileNames: expectedNames,
        });
        return true;
      }
    } catch {
      /* fall through to plain-text sentinel + in-app attachment restoration */
    }
  }

  // Fallback for browser/portal/Linux/remote URLs: keep readable text for external
  // apps while restoring the exact attachments (without stray filename text) in Hoxi.
  const fallbackText = buildAttachmentOnlyFallbackText(attachments);
  const wrote = fallbackText ? await tryWriteTextToOSClipboard(fallbackText) : false;
  setCurrentEntry({
    clipboardText: wrote ? normalizeLineEndings(fallbackText) : "",
    insertText: "",
    attachments,
    osMode: wrote ? "text" : "none",
  });
  return true;
}

/**
 * Records attachments captured during a native DOM `copy` event (Cmd+C inside
 * the conversation transcript) without blocking the browser's own copy behavior.
 */
export function recordDomSelectionClipboardCopy(
  event: Event,
  input: CopyMessageClipboardInput
): void {
  ensureLifecycleListeners();
  handledDomCopyEvent = event;
  const text = (input.text || "").trim();
  const attachments = normalizeMessageClipboardAttachments(input.attachments, {
    sourceSessionID: input.sourceSessionID,
    sourceDirectory: input.sourceDirectory,
  });
  if (attachments.length === 0) {
    clearMessageClipboard();
    return;
  }
  setCurrentEntry({
    clipboardText: normalizeLineEndings(text),
    insertText: text,
    attachments,
    osMode: text ? "text" : "none",
  });
}

function matchesExpectedOSFileNames(plainText: string, expectedNames?: string[]): boolean {
  if (!expectedNames || expectedNames.length === 0) return false;
  const lines = normalizeLineEndings(plainText)
    .split("\n")
    .map((line) => line.trim())
    .filter(Boolean);
  if (lines.length === 0 || lines.length !== expectedNames.length) return false;
  return lines.every((line, idx) => {
    const expected = expectedNames[idx] || "";
    return (
      line === expected ||
      basenameOfPath(line).toLowerCase() === basenameOfPath(expected).toLowerCase()
    );
  });
}

/**
 * Checks whether an incoming Composer paste corresponds to the most recent Hoxi
 * message/attachment copy, returning the attachments and text behavior to apply.
 * Automatically clears stale entries if the OS clipboard was overwritten externally.
 */
export function matchMessageClipboardOnPaste(params: {
  plainText: string;
  hasClipboardFiles: boolean;
}): MatchedMessageClipboardPaste | null {
  const entry = currentEntry;
  if (!entry || entry.attachments.length === 0) return null;

  // A screenshot shortcut or another app can replace the pasteboard without
  // firing blur/copy. File bytes on the paste event take priority over a cache
  // whose identity we cannot verify, even when text/plain is empty.
  if (params.hasClipboardFiles) {
    clearMessageClipboard();
    return null;
  }
  const normalizedPlain = normalizeLineEndings(params.plainText || "");

  if (entry.osMode === "text") {
    if (normalizedPlain !== entry.clipboardText && normalizedPlain.trim() !== entry.clipboardText.trim()) {
      clearMessageClipboard();
      return null;
    }
    return {
      insertText: entry.insertText,
      attachments: entry.attachments.map((att) => ({ ...att })),
      suppressDefaultText: entry.insertText === "",
    };
  }

  if (entry.osMode === "image") {
    if (normalizedPlain.trim().length > 0 || entry.windowBlurredAfterCopy) {
      clearMessageClipboard();
      return null;
    }
    return {
      insertText: "",
      attachments: entry.attachments.map((att) => ({ ...att })),
      suppressDefaultText: true,
    };
  }

  if (entry.osMode === "files") {
    if (entry.windowBlurredAfterCopy) {
      clearMessageClipboard();
      return null;
    }
    if (
      normalizedPlain.trim().length > 0 &&
      !matchesExpectedOSFileNames(normalizedPlain, entry.osFileNames)
    ) {
      clearMessageClipboard();
      return null;
    }
    return {
      insertText: "",
      attachments: entry.attachments.map((att) => ({ ...att })),
      suppressDefaultText: true,
    };
  }

  // osMode === "none" (e.g. clipboard write blocked or pure-attachment selection)
  if (entry.windowBlurredAfterCopy) {
    clearMessageClipboard();
    return null;
  }
  if (normalizedPlain.trim().length > 0 && normalizedPlain.trim() !== entry.clipboardText.trim()) {
    clearMessageClipboard();
    return null;
  }
  return {
    insertText: entry.insertText,
    attachments: entry.attachments.map((att) => ({ ...att })),
    suppressDefaultText: entry.insertText === "" || normalizedPlain.trim() === "",
  };
}

export function readNativeClipboardAttachments(opts?: {
  filesOnly?: boolean;
  directory?: string;
}): Promise<NativeClipboardReadResult> {
  return readClipboardAttachments(opts);
}

export async function fetchClipboardAttachmentFile(
  att: MessageClipboardAttachment
): Promise<File> {
  const blob = await fetchAttachmentResourceBlob(att.url);
  const mime = (blob.type || att.mime || "application/octet-stream").split(";")[0];
  return new File([blob], att.filename || "attachment", { type: mime });
}
