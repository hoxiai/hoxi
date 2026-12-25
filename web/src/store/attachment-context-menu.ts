// web/src/store/attachment-context-menu.ts
// Shared context menu state and clipboard/download/open actions for conversation
// attachments (images, files, audio, video) and the fullscreen image preview.
import { createSignal } from "solid-js";
import { isAnyPortalMode } from "./portal-mode";
import { saveBlobWithFeedback } from "./file-save";
import {
  buildGatewayFetchHeaders,
  isLocalLoopbackHTTPURL,
  isRemoteHTTPResourceURL,
} from "../services/clipboard";
import {
  openAttachmentInInspector,
  openExternalFile,
  openFileInInspector,
} from "./inspector";

export type AttachmentMenuKind = "image" | "file" | "audio" | "video";

export interface AttachmentMenuTarget {
  kind: AttachmentMenuKind;
  src: string;
  filename?: string;
  mime?: string;
  localPath?: string;
  directory?: string;
  sessionID?: string;
  ownerID?: string;
  downloadUrl?: string;
  onPreview?: () => void;
  onOpenOriginal?: () => void;
  originalLabel?: string;
}

export interface AttachmentContextMenuState {
  clientX: number;
  clientY: number;
  target: AttachmentMenuTarget;
}

export interface AttachmentActionFeedback {
  text: string;
  tone: "ok" | "error";
}

export interface ResolvedAttachmentActions {
  filename: string;
  downloadHref: string;
  canCopyImage: boolean;
  canCopyAttachment: boolean;
  canDownload: boolean;
  canPreview: boolean;
  canOpenInInspector: boolean;
  openInInspectorLabel?: string;
  canOpenExternal: boolean;
  externalFilePath?: string;
  externalFileDir?: string;
  copyMeta?: { kind: "link" | "path" | "filename"; value: string };
}

const [menuState, setMenuState] = createSignal<AttachmentContextMenuState | null>(null);
const [feedbackState, setFeedbackState] = createSignal<AttachmentActionFeedback | null>(null);
let feedbackTimer: ReturnType<typeof setTimeout> | undefined;

export const attachmentContextMenu = menuState;
export const attachmentActionFeedback = feedbackState;

export function openAttachmentContextMenu(
  event: MouseEvent,
  target: AttachmentMenuTarget
): void {
  const src = (target.src || "").trim();
  const downloadUrl = (target.downloadUrl || "").trim();
  if (!src && !downloadUrl && !target.localPath) return;
  event.preventDefault();
  event.stopPropagation();
  setMenuState({
    clientX: event.clientX,
    clientY: event.clientY,
    target: {
      ...target,
      src,
      downloadUrl: downloadUrl || undefined,
    },
  });
}

export function closeAttachmentContextMenu(): void {
  setMenuState(null);
}

export function showAttachmentActionFeedback(
  text: string,
  tone: "ok" | "error" = "ok"
): void {
  const cleaned = text.trim();
  if (!cleaned) return;
  setFeedbackState({ text: cleaned, tone });
  if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
  feedbackTimer = setTimeout(() => {
    feedbackTimer = undefined;
    setFeedbackState(null);
  }, tone === "error" ? 3200 : 2000);
}

export function clearAttachmentActionFeedback(): void {
  if (feedbackTimer !== undefined) {
    clearTimeout(feedbackTimer);
    feedbackTimer = undefined;
  }
  setFeedbackState(null);
}

function isRemoteHttpURL(url: string): boolean {
  return isRemoteHTTPResourceURL(url);
}

function cleanGatewayAttachmentPath(url: string): string {
  const trimmed = url.trim();
  if (!trimmed) return "";
  try {
    const parsed = new URL(
      trimmed,
      typeof window !== "undefined" ? window.location.origin : "http://localhost"
    );
    return parsed.pathname;
  } catch {
    return stripQueryAndHash(trimmed);
  }
}

function parseStagedFileURL(url: string): { path: string; directory?: string } | null {
  const raw = url.trim();
  if (!raw.startsWith("/api/hoxi/file/content?") && !raw.includes("/api/hoxi/file/content?")) {
    return null;
  }
  try {
    const parsed = new URL(
      raw,
      typeof window !== "undefined" ? window.location.origin : "http://localhost"
    );
    if (parsed.pathname !== "/api/hoxi/file/content") return null;
    const stagedPath = (parsed.searchParams.get("path") || "").trim();
    if (!stagedPath) return null;
    const dir = (parsed.searchParams.get("directory") || "").trim() || undefined;
    return { path: stagedPath, directory: dir };
  } catch {
    return null;
  }
}

function isGatewayAttachmentURL(url: string): boolean {
  return /\/api\/hoxi\/attachments\/att_[A-Za-z0-9_-]+(?:\/|$|\?)/.test(url.trim());
}

function stripQueryAndHash(raw: string): string {
  return raw.split(/[?#]/, 1)[0] || "";
}

function basenameOfPath(raw: string): string {
  const cleaned = stripQueryAndHash(raw).replace(/\\/g, "/");
  const parts = cleaned.split("/").filter(Boolean);
  return parts.length > 0 ? parts[parts.length - 1] : "";
}

function defaultExtForTarget(kind: AttachmentMenuKind, mime?: string, src?: string): string {
  const m = (mime || "").toLowerCase();
  const dataMimeMatch = (src || "").trim().match(/^data:([^;,]+)/i);
  const effectiveMime = m || (dataMimeMatch ? dataMimeMatch[1].toLowerCase() : "");
  if (kind === "image") {
    if (effectiveMime.includes("jpeg") || effectiveMime.includes("jpg")) return ".jpg";
    if (effectiveMime.includes("webp")) return ".webp";
    if (effectiveMime.includes("gif")) return ".gif";
    if (effectiveMime.includes("svg")) return ".svg";
    if (effectiveMime.includes("avif")) return ".avif";
    return ".png";
  }
  if (kind === "audio") {
    if (effectiveMime.includes("wav")) return ".wav";
    if (effectiveMime.includes("ogg")) return ".ogg";
    if (effectiveMime.includes("m4a") || effectiveMime.includes("mp4")) return ".m4a";
    return ".mp3";
  }
  if (kind === "video") {
    if (effectiveMime.includes("webm")) return ".webm";
    if (effectiveMime.includes("quicktime")) return ".mov";
    return ".mp4";
  }
  return "";
}

function ensureMediaExtension(name: string, target: AttachmentMenuTarget): string {
  const cleaned = name.replace(/[<>:"/\\|?*\x00-\x1f]+/g, "_").trim();
  if (!cleaned) {
    return `${target.kind === "file" ? "attachment" : target.kind}${defaultExtForTarget(target.kind, target.mime, target.src)}`;
  }
  if (target.kind === "file") return cleaned;
  if (/\.[a-z0-9]{2,5}$/i.test(cleaned)) return cleaned;
  return `${cleaned}${defaultExtForTarget(target.kind, target.mime, target.downloadUrl || target.src)}`;
}

export function deriveAttachmentFilename(target: AttachmentMenuTarget): string {
  const explicit = (target.filename || "").trim();
  if (explicit) return ensureMediaExtension(basenameOfPath(explicit) || explicit, target);
  const local = (target.localPath || "").trim();
  if (local) {
    const base = basenameOfPath(local);
    if (base) return ensureMediaExtension(base, target);
  }
  const staged = parseStagedFileURL(target.downloadUrl || target.src);
  if (staged) {
    const base = basenameOfPath(staged.path);
    if (base) return ensureMediaExtension(base, target);
  }
  const url = (target.downloadUrl || target.src || "").trim();
  if (url && !url.startsWith("data:") && !url.startsWith("blob:")) {
    const base = basenameOfPath(url);
    if (base && base !== "content" && !/^att_[A-Za-z0-9_-]+$/.test(base)) {
      try {
        return ensureMediaExtension(decodeURIComponent(base), target);
      } catch {
        return ensureMediaExtension(base, target);
      }
    }
  }
  return ensureMediaExtension("", target);
}

export function resolveAttachmentMenuActions(
  target: AttachmentMenuTarget,
  opts?: { portalMode?: boolean }
): ResolvedAttachmentActions {
  const portalMode = opts?.portalMode ?? isAnyPortalMode();
  const src = (target.src || "").trim();
  const downloadHref = (target.downloadUrl || src).trim();
  const localPath = (target.localPath || "").trim();
  const staged = parseStagedFileURL(downloadHref) || parseStagedFileURL(src);
  const isGatewayAtt = isGatewayAttachmentURL(downloadHref) || isGatewayAttachmentURL(src);
  const remoteSrc = isRemoteHttpURL(src) ? src : "";
  const filename = deriveAttachmentFilename(target);

  let externalFilePath: string | undefined;
  let externalFileDir: string | undefined;
  if (localPath) {
    externalFilePath = localPath;
    externalFileDir = target.directory;
  } else if (staged) {
    externalFilePath = staged.path;
    externalFileDir = staged.directory;
  } else if (isGatewayAtt) {
    externalFilePath = cleanGatewayAttachmentPath(
      isGatewayAttachmentURL(src) ? src : downloadHref
    );
  }

  let copyMeta: ResolvedAttachmentActions["copyMeta"];
  if (localPath) {
    copyMeta = { kind: "path", value: localPath };
  } else if (staged) {
    copyMeta = { kind: "path", value: staged.path };
  } else if (remoteSrc) {
    copyMeta = { kind: "link", value: remoteSrc };
  } else if ((target.filename || "").trim()) {
    copyMeta = { kind: "filename", value: (target.filename || "").trim() };
  }

  const hasInspectorTarget =
    Boolean(target.onOpenOriginal) || Boolean(localPath) || Boolean(staged) || isGatewayAtt;

  return {
    filename,
    downloadHref,
    canCopyImage: target.kind === "image" && Boolean(src),
    canCopyAttachment: target.kind !== "image" && Boolean(src || downloadHref),
    canDownload: Boolean(downloadHref),
    canPreview: (target.kind === "image" || target.kind === "video") && Boolean(target.onPreview),
    canOpenInInspector: !portalMode && hasInspectorTarget,
    openInInspectorLabel: target.originalLabel,
    canOpenExternal: !portalMode && Boolean(externalFilePath),
    externalFilePath,
    externalFileDir,
    copyMeta,
  };
}

function triggerAnchorDownload(href: string, filename: string, openBlank?: boolean): void {
  const link = document.createElement("a");
  link.href = href;
  link.download = filename;
  if (openBlank) {
    link.target = "_blank";
    link.rel = "noreferrer";
  }
  document.body.appendChild(link);
  link.click();
  link.remove();
}

export async function downloadAttachmentTarget(
  target: AttachmentMenuTarget
): Promise<boolean> {
  const resolved = resolveAttachmentMenuActions(target);
  const href = resolved.downloadHref;
  if (!href) return false;

  if (href.startsWith("data:") || href.startsWith("blob:")) {
    try {
      const resp = await fetch(href);
      if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
      const blob = await resp.blob();
      const result = await saveBlobWithFeedback(blob, resolved.filename);
      return result.status !== "error";
    } catch {
      triggerAnchorDownload(href, resolved.filename);
      return true;
    }
  }

  try {
    const resp = await fetch(href, {
      headers: buildGatewayFetchHeaders(href),
    });
    if (!resp.ok) throw new Error(`HTTP ${resp.status}`);
    const blob = await resp.blob();
    const result = await saveBlobWithFeedback(blob, resolved.filename);
    return result.status !== "error";
  } catch {
    if (isRemoteHttpURL(href)) {
      triggerAnchorDownload(href, resolved.filename, true);
      return true;
    }
    return false;
  }
}

export function openAttachmentTargetInInspector(target: AttachmentMenuTarget): boolean {
  if (target.onOpenOriginal) {
    target.onOpenOriginal();
    return true;
  }
  const local = (target.localPath || "").trim();
  if (local) {
    openFileInInspector(local, null, null);
    return true;
  }
  const staged = parseStagedFileURL(target.src) || parseStagedFileURL(target.downloadUrl || "");
  if (staged) {
    openFileInInspector(staged.path, null, null);
    return true;
  }
  return (
    openAttachmentInInspector(target.src, target.filename) ||
    (target.downloadUrl ? openAttachmentInInspector(target.downloadUrl, target.filename) : false)
  );
}

export async function openAttachmentTargetExternally(
  target: AttachmentMenuTarget,
  action: "open" | "reveal"
): Promise<boolean> {
  const resolved = resolveAttachmentMenuActions(target);
  if (!resolved.externalFilePath) return false;
  try {
    await openExternalFile(resolved.externalFilePath, {
      directory: resolved.externalFileDir,
      action,
    });
    return true;
  } catch {
    return false;
  }
}
