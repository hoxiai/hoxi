import { hoxiAPI } from "../services/api";

export const MAX_MARKDOWN_IMAGE_CACHE_BYTES = 16 * 1024 * 1024;
const MAX_CACHED_IMAGES = 40;
const MAX_CONCURRENT_LOADS = 2;
const cache = new Map<string, { url: string; bytes: number; sessionID?: string }>();
const inflight = new Map<string, { promise: Promise<string | null>; sessionID?: string; valid: boolean }>();
const queue: Array<() => void> = [];
let cacheBytes = 0;
let activeLoads = 0;
let cacheGeneration = 0;

export function releaseMarkdownImageCache(): void {
  cacheGeneration++;
  cache.clear();
  cacheBytes = 0;
}

function imageKey(path: string, directory: string, sessionID?: string): string {
  return `${directory}\0${sessionID ?? ""}\0${path}`;
}

function deleteImage(key: string): void {
  const entry = cache.get(key);
  if (!entry) return;
  cache.delete(key);
  cacheBytes -= entry.bytes;
}

export function getCachedMarkdownImage(path: string, directory: string, sessionID?: string): string | undefined {
  const key = imageKey(path, directory, sessionID);
  const entry = cache.get(key);
  if (!entry) return undefined;
  cache.delete(key);
  cache.set(key, entry);
  return entry.url;
}

export function markdownImageCacheUsage(): { entries: number; bytes: number } {
  return { entries: cache.size, bytes: cacheBytes };
}

export function forgetSessionMarkdownImages(sessionIDs: Iterable<string>): void {
  const ids = new Set(sessionIDs);
  for (const [key, entry] of cache) if (entry.sessionID && ids.has(entry.sessionID)) deleteImage(key);
  for (const [key, entry] of inflight) {
    if (entry.sessionID && ids.has(entry.sessionID)) {
      entry.valid = false;
      inflight.delete(key);
    }
  }
}

function cacheImage(key: string, url: string, sessionID?: string): void {
  const bytes = url.length * 2; // Conservative UTF-16 budget, independent of engine string compression.
  deleteImage(key);
  // A large image may still be displayed by its consumer without pinning it in the shared cache.
  if (bytes > MAX_MARKDOWN_IMAGE_CACHE_BYTES) return;
  while (cache.size >= MAX_CACHED_IMAGES || cacheBytes + bytes > MAX_MARKDOWN_IMAGE_CACHE_BYTES) {
    const oldest = cache.keys().next().value;
    if (oldest === undefined) break;
    deleteImage(oldest);
  }
  cache.set(key, { url, bytes, sessionID });
  cacheBytes += bytes;
}

function runImageLoad<T>(task: () => Promise<T>): Promise<T> {
  return new Promise<T>((resolve, reject) => {
    const run = () => {
      activeLoads++;
      Promise.resolve().then(task).then(resolve, reject).finally(() => {
        activeLoads--;
        queue.shift()?.();
      });
    };
    if (activeLoads < MAX_CONCURRENT_LOADS) run();
    else queue.push(run);
  });
}

// Result cards share the two-load budget, but not the Markdown URL cache:
// generated files can be overwritten at the same path between turns.
async function readResultAsset(path: string, directory: string, sessionID: string, signal: AbortSignal) {
  if (signal.aborted || !directory || !sessionID) return {};
  const res = await hoxiAPI.readFileContent(path, directory, sessionID, undefined, { preview: "summary", signal });
  if (signal.aborted || res.outsideWorkspace) return {};
  const size = res.size;
  if (!res.content || res.encoding !== "base64" || !res.mimeType?.startsWith("image/")) return { size };
  return { size, url: `data:${res.mimeType};base64,${res.content}` };
}

export function loadResultImage(path: string, directory: string, sessionID: string | undefined, signal: AbortSignal) {
  return runImageLoad(async () => (await readResultAsset(path, directory, sessionID || "", signal)).url ?? null)
    .catch(() => null);
}

export function loadResultFileSummary(path: string, directory: string, sessionID: string, signal: AbortSignal) {
  return runImageLoad(async (): Promise<{ size?: number; thumbnail?: string }> => {
    const { size, url } = await readResultAsset(path, directory, sessionID, signal);
    if (!url || signal.aborted) return { size };
    // Decode only as an image (never inject SVG markup). Retain just a small
    // raster, not the original base64 or animated image in every turn.
    const image = new Image();
    image.src = url;
    try {
      await image.decode();
      if (signal.aborted || !image.naturalWidth || !image.naturalHeight) return { size };
      const canvas = document.createElement("canvas");
      const scale = Math.min(1, 96 / Math.max(image.naturalWidth, image.naturalHeight));
      canvas.width = Math.max(1, Math.round(image.naturalWidth * scale));
      canvas.height = Math.max(1, Math.round(image.naturalHeight * scale));
      const ctx = canvas.getContext("2d");
      if (!ctx) return { size };
      ctx.drawImage(image, 0, 0, canvas.width, canvas.height);
      return { size, thumbnail: canvas.toDataURL() };
    } catch {
      return { size };
    }
  });
}

export function loadMarkdownImage(path: string, directory: string, sessionID?: string): Promise<string | null> {
  const key = imageKey(path, directory, sessionID);
  const hit = getCachedMarkdownImage(path, directory, sessionID);
  if (hit) return Promise.resolve(hit);
  const pending = inflight.get(key);
  if (pending) return pending.promise;
  const entry = { promise: Promise.resolve<string | null>(null), sessionID, valid: true };
  const generation = cacheGeneration;
  const request = runImageLoad(async () => {
    if (!entry.valid) return null;
    return hoxiAPI.readFileContent(path, directory || undefined, sessionID)
    .then((res) => {
      if (typeof res.size === "number" && res.size > 8 * 1024 * 1024) return null;
      const mime = (res.mimeType || "").toLowerCase();
      if (res.type === "binary" && res.encoding === "base64") {
        if (!mime.startsWith("image/")) return null;
        const url = `data:${mime};base64,${res.content}`;
        if (entry.valid && generation === cacheGeneration) cacheImage(key, url, sessionID);
        return url;
      }
      const isSvg = mime.startsWith("image/svg") || /\.svg$/i.test(path);
      if (isSvg && typeof res.content === "string" && res.content.trim()) {
        const url = `data:image/svg+xml;utf8,${encodeURIComponent(res.content)}`;
        if (entry.valid && generation === cacheGeneration) cacheImage(key, url, sessionID);
        return url;
      }
      return null;
    }).catch(() => null);
  }).finally(() => { if (inflight.get(key) === entry) inflight.delete(key); });
  entry.promise = request;
  inflight.set(key, entry);
  return request;
}
