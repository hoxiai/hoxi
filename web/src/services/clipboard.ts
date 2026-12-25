// web/src/services/clipboard.ts
// Desktop clipboard file-list write, enhanced OS pasteboard attachment reading
// (inline images + disk-staged media/large files), and authenticated attachment
// blob fetching for cross-session/cross-workspace paste materialization.
import {
  getGatewayToken,
  getLoopbackHTTPBase,
  requestJSON,
  resolveDesktopLoopbackURL,
} from "./http";

export interface ClipboardFileRef {
  url: string;
  filename?: string;
  directory?: string;
  sessionID?: string;
}

export interface ClipboardInlineImage {
  filename: string;
  mime: string;
  dataUrl: string;
}

export interface ClipboardStagedFile {
  filename: string;
  mime: string;
  url: string;
  path: string;
  size: number;
}

export interface NativeClipboardReadResult {
  images: ClipboardInlineImage[];
  staged: ClipboardStagedFile[];
}

export function isLocalLoopbackHTTPURL(url: string): boolean {
  const trimmed = url.trim();
  if (!/^https?:\/\//i.test(trimmed)) return false;
  try {
    const parsed = new URL(trimmed);
    const loopbackBase = getLoopbackHTTPBase();
    if (loopbackBase) {
      try {
        if (parsed.origin === new URL(loopbackBase).origin) return true;
      } catch {
        /* ignore invalid loopback base */
      }
    }
    const host = parsed.hostname.toLowerCase();
    return host === "127.0.0.1" || host === "localhost" || host === "::1" || host === "[::1]";
  } catch {
    return false;
  }
}

export function isLocalGatewayResourceURL(url: string): boolean {
  const trimmed = url.trim();
  return trimmed.startsWith("/") || isLocalLoopbackHTTPURL(trimmed);
}

export function isRemoteHTTPResourceURL(url: string): boolean {
  const trimmed = url.trim();
  return /^https?:\/\//i.test(trimmed) && !isLocalLoopbackHTTPURL(trimmed);
}

export function buildGatewayFetchHeaders(url: string): Record<string, string> | undefined {
  if (!isLocalGatewayResourceURL(url)) return undefined;
  const token = getGatewayToken();
  return token ? { "X-Hoxi-Token": token } : undefined;
}

export async function writeClipboardFiles(
  files: ClipboardFileRef[]
): Promise<{ ok: boolean; filenames: string[] }> {
  const res = await requestJSON<{ ok?: boolean; filenames?: string[] }>(
    "/api/hoxi/clipboard/files",
    {
      method: "POST",
      body: JSON.stringify({ files }),
    }
  );
  return {
    ok: Boolean(res?.ok),
    filenames: Array.isArray(res?.filenames) ? res.filenames : [],
  };
}

export async function readClipboardAttachments(opts?: {
  filesOnly?: boolean;
  directory?: string;
}): Promise<NativeClipboardReadResult> {
  const params = new URLSearchParams();
  if (opts?.filesOnly) params.set("filesOnly", "1");
  if (opts?.directory?.trim()) params.set("directory", opts.directory.trim());
  const qs = params.toString();
  const res = await requestJSON<{
    images?: ClipboardInlineImage[];
    staged?: ClipboardStagedFile[];
  }>(`/api/hoxi/clipboard/images${qs ? `?${qs}` : ""}`);
  return {
    images: Array.isArray(res?.images) ? res.images : [],
    staged: Array.isArray(res?.staged) ? res.staged : [],
  };
}

export async function fetchAttachmentResourceBlob(url: string): Promise<Blob> {
  const trimmed = url.trim();
  if (!trimmed) throw new Error("Empty attachment URL");
  const fetchURL = trimmed.startsWith("/") ? resolveDesktopLoopbackURL(trimmed) : trimmed;
  const resp = await fetch(fetchURL, {
    headers: buildGatewayFetchHeaders(trimmed),
  });
  if (!resp.ok) {
    throw new Error(`HTTP ${resp.status}`);
  }
  return resp.blob();
}
