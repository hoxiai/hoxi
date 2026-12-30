// web/src/store/tool-memory.ts
// Bounded reactive memory management for tool parts, outputs, large inputs,
// and inline screenshot data URLs during long (300-500 step) agent runs.
import { createSignal } from "solid-js";
import type { MessagePart } from "../services/sse-types";

export const MAX_REACTIVE_TOOL_OUTPUT_CHARS = 32 * 1024;
export const MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS = 16 * 1024;
export const MAX_REACTIVE_INLINE_DATA_URI_CHARS = 2 * 1024;
const MAX_FULL_TOOL_OUTPUT_LRU = 64;
export const MAX_FULL_TOOL_OUTPUT_BYTES = 4 * 1024 * 1024;
export const MAX_INLINE_TOOL_MEDIA_ITEMS = 12;
export const MAX_INLINE_TOOL_MEDIA_BYTES = 12 * 1024 * 1024;
const MAX_HOISTED_UI_VIEW_SOURCE_CHARS = 512_000;
const MAX_HOISTED_UI_VIEW_CHARS = 256 * 1024;

export const TOOL_EDIT_PAYLOAD_KEYS = [
  "Target",
  "Replacement",
  "Content",
  "content",
  "TargetContent",
  "targetContent",
  "ReplacementContent",
  "replacementContent",
  "ReplacementChunks",
  "edits",
  "Edits",
  "file_text",
  "CodeContent",
  "codeContent",
  "oldString",
  "newString",
  "old_string",
  "new_string",
  "patch",
  "diff",
  "patchText",
] as const;

const EDIT_PAYLOAD_KEY_SET = new Set<string>(TOOL_EDIT_PAYLOAD_KEYS);

interface CachedToolOutput {
  text: string;
  sessionID?: string;
  bytes: number;
}

interface InlineToolMediaEntry {
  sessionID?: string;
  bytes: number;
  evict: () => boolean;
}

const fullToolOutputCache = new Map<string, CachedToolOutput>();
let fullToolOutputCacheBytes = 0;

const inlineToolMediaRegistry = new Map<string, InlineToolMediaEntry>();
let inlineToolMediaBytes = 0;
const [inlineToolMediaRevision, setInlineToolMediaRevision] = createSignal(0);

export { inlineToolMediaRevision };

export function detachSlicedString(text: string): string {
  if (typeof structuredClone === "function") {
    return structuredClone(text);
  }
  return JSON.parse(JSON.stringify(text)) as string;
}

function deleteCachedToolOutput(partID: string): void {
  const existing = fullToolOutputCache.get(partID);
  if (!existing) return;
  fullToolOutputCache.delete(partID);
  fullToolOutputCacheBytes = Math.max(0, fullToolOutputCacheBytes - existing.bytes);
}

function deleteInlineToolMedia(key: string, runEvict: boolean): boolean {
  const existing = inlineToolMediaRegistry.get(key);
  if (!existing) return false;
  inlineToolMediaRegistry.delete(key);
  inlineToolMediaBytes = Math.max(0, inlineToolMediaBytes - existing.bytes);
  if (runEvict) {
    try {
      return existing.evict();
    } catch {
      /* ignore */
    }
  }
  return false;
}

function trackInlineToolMedia(key: string, sessionID: string | undefined, bytes: number, evict: () => boolean): void {
  deleteInlineToolMedia(key, false);
  let evictedAny = false;
  while (
    inlineToolMediaRegistry.size >= MAX_INLINE_TOOL_MEDIA_ITEMS ||
    (inlineToolMediaRegistry.size > 0 && inlineToolMediaBytes + bytes > MAX_INLINE_TOOL_MEDIA_BYTES)
  ) {
    const oldest = inlineToolMediaRegistry.keys().next().value;
    if (oldest === undefined) break;
    if (deleteInlineToolMedia(oldest, true)) evictedAny = true;
  }
  inlineToolMediaRegistry.set(key, { sessionID, bytes, evict });
  inlineToolMediaBytes += bytes;
  if (evictedAny) setInlineToolMediaRevision((v) => v + 1);
}

function cacheFullToolOutput(partID: string, fullText: string, sessionID?: string): void {
  if (!partID || !fullText) return;
  deleteCachedToolOutput(partID);
  if (fullText.length * 2 > MAX_FULL_TOOL_OUTPUT_BYTES) {
    const maxChars = Math.floor(MAX_FULL_TOOL_OUTPUT_BYTES / 2);
    fullText = detachSlicedString(fullText.slice(0, maxChars));
  }
  const entryBytes = fullText.length * 2;
  while (
    fullToolOutputCache.size >= MAX_FULL_TOOL_OUTPUT_LRU ||
    (fullToolOutputCache.size > 0 && fullToolOutputCacheBytes + entryBytes > MAX_FULL_TOOL_OUTPUT_BYTES)
  ) {
    const oldest = fullToolOutputCache.keys().next().value;
    if (oldest === undefined) break;
    deleteCachedToolOutput(oldest);
  }
  fullToolOutputCache.set(partID, { text: fullText, sessionID, bytes: entryBytes });
  fullToolOutputCacheBytes += entryBytes;
}

export function getFullToolOutput(partID: string): string | undefined {
  if (!partID) return undefined;
  const entry = fullToolOutputCache.get(partID);
  if (!entry) return undefined;
  fullToolOutputCache.delete(partID);
  fullToolOutputCache.set(partID, entry);
  return entry.text;
}

export function estimateSessionFullToolOutputBytes(sessionID: string): number {
  if (!sessionID) return 0;
  let total = 0;
  for (const entry of fullToolOutputCache.values()) {
    if (entry.sessionID === sessionID) total += entry.bytes;
  }
  for (const entry of inlineToolMediaRegistry.values()) {
    if (entry.sessionID === sessionID) total += entry.bytes;
  }
  return total;
}

export function forgetSessionToolOutputs(sessionIDs: Iterable<string>): void {
  const ids = new Set(sessionIDs);
  if (ids.size === 0) return;
  for (const [partID, entry] of fullToolOutputCache) {
    if (entry.sessionID && ids.has(entry.sessionID)) {
      deleteCachedToolOutput(partID);
    }
  }
  for (const [key, entry] of inlineToolMediaRegistry) {
    if (entry.sessionID && ids.has(entry.sessionID)) {
      deleteInlineToolMedia(key, false);
    }
  }
}

export function releaseToolMemoryCaches(evictInlineMedia = false): void {
  fullToolOutputCache.clear();
  fullToolOutputCacheBytes = 0;
  if (evictInlineMedia) {
    let evictedAny = false;
    for (const key of Array.from(inlineToolMediaRegistry.keys())) {
      if (deleteInlineToolMedia(key, true)) evictedAny = true;
    }
    if (evictedAny) setInlineToolMediaRevision((v) => v + 1);
  }
}

function isPlainObject(v: unknown): v is Record<string, unknown> {
  return Boolean(v) && typeof v === "object" && !Array.isArray(v);
}

function tryParseJsonObject(raw: string): Record<string, unknown> | null {
  const trimmed = raw.trim();
  if (!trimmed || trimmed.length > MAX_HOISTED_UI_VIEW_SOURCE_CHARS) return null;
  if (trimmed[0] === "{" && trimmed[trimmed.length - 1] === "}") {
    try {
      const parsed: unknown = JSON.parse(trimmed);
      return isPlainObject(parsed) ? parsed : null;
    } catch {
      /* fall through */
    }
  }
  const first = trimmed.indexOf("{");
  const last = trimmed.lastIndexOf("}");
  if (first >= 0 && last > first) {
    try {
      const parsed: unknown = JSON.parse(trimmed.slice(first, last + 1));
      return isPlainObject(parsed) ? parsed : null;
    } catch {
      return null;
    }
  }
  return null;
}

function unwrapStructuredOutput(rawOutput: string): Record<string, unknown> | null {
  const outer = tryParseJsonObject(rawOutput);
  if (!outer) return null;
  if (isPlainObject(outer.structuredContent)) return outer.structuredContent;
  if (isPlainObject(outer.result)) {
    if (isPlainObject(outer.result.structuredContent)) return outer.result.structuredContent;
    if (Array.isArray(outer.result.content)) {
      for (const item of outer.result.content) {
        if (isPlainObject(item) && item.type === "text" && typeof item.text === "string") {
          const inner = tryParseJsonObject(item.text);
          if (inner) return inner;
        }
      }
    }
    return outer.result;
  }
  if (Array.isArray(outer.content)) {
    for (const item of outer.content) {
      if (isPlainObject(item) && item.type === "text" && typeof item.text === "string") {
        const inner = tryParseJsonObject(item.text);
        if (inner) return inner;
      }
    }
  }
  return outer;
}

function pickBoundedUiView(raw: Record<string, unknown>): Record<string, unknown> | undefined {
  const metrics = Array.isArray(raw.metrics) ? raw.metrics.slice(0, 12) : undefined;
  const rawEntities = Array.isArray(raw.entities)
    ? raw.entities
    : Array.isArray(raw.cards)
      ? raw.cards
      : Array.isArray(raw.items)
        ? raw.items
        : undefined;
  const entities = rawEntities ? rawEntities.slice(0, 24) : undefined;
  const rawGallery = Array.isArray(raw.gallery)
    ? raw.gallery
    : Array.isArray(raw.images)
      ? raw.images
      : undefined;
  const gallery = rawGallery ? rawGallery.slice(0, 24) : undefined;
  const links = Array.isArray(raw.links) ? raw.links.slice(0, 6) : undefined;
  const qrImage = isPlainObject(raw.qrImage)
    ? raw.qrImage
    : isPlainObject(raw.qrcode)
      ? raw.qrcode
      : undefined;
  const hasContent = Boolean(
    (metrics && metrics.length > 0) ||
      (entities && entities.length > 0) ||
      (gallery && gallery.length > 0) ||
      (links && links.length > 0) ||
      qrImage
  );
  if (!hasContent) return undefined;

  const picked: Record<string, unknown> = { schemaVersion: "hoxi.ui/v1" };
  for (const key of ["title", "subtitle", "badge", "badgeTone", "tone", "note"] as const) {
    const val = raw[key];
    if (typeof val === "string") picked[key] = val.length > 512 ? val.slice(0, 512) : val;
    else if (typeof val === "number" && Number.isFinite(val)) picked[key] = val;
  }
  if (typeof raw.promote === "boolean") picked.promote = raw.promote;
  if (raw.layout === "list" || raw.layout === "grid") picked.layout = raw.layout;
  if (isPlainObject(raw.source)) picked.source = raw.source;
  if (metrics && metrics.length > 0) picked.metrics = metrics;
  if (entities && entities.length > 0) picked.entities = entities;
  if (gallery && gallery.length > 0) picked.gallery = gallery;
  if (links && links.length > 0) picked.links = links;
  if (qrImage) picked.qrImage = qrImage;

  try {
    const serialized = JSON.stringify(picked);
    if (!serialized || serialized.length > MAX_HOISTED_UI_VIEW_CHARS) return undefined;
    return JSON.parse(serialized) as Record<string, unknown>;
  } catch {
    return undefined;
  }
}

function extractHoistableUiViewFromOutput(rawOutput: string): Record<string, unknown> | undefined {
  if (
    !rawOutput ||
    rawOutput.length > MAX_HOISTED_UI_VIEW_SOURCE_CHARS ||
    (!rawOutput.includes("uiView") && !rawOutput.includes("hoxi.ui/v1"))
  ) {
    return undefined;
  }
  const payload = unwrapStructuredOutput(rawOutput);
  if (!payload) return undefined;
  if (isPlainObject(payload.uiView)) {
    const fromField = pickBoundedUiView(payload.uiView);
    if (fromField) return fromField;
  }
  if (payload.schemaVersion === "hoxi.ui/v1") {
    return pickBoundedUiView(payload);
  }
  return undefined;
}

const MAX_TOOL_INPUT_COMPACT_DEPTH = 6;

function compactHeadString(text: string, limit: number): string {
  return detachSlicedString(text.slice(0, limit));
}

function compactTailString(text: string, limit: number): string {
  const prefix = "[... earlier streaming output trimmed ...]\n";
  const tailLen = Math.max(1024, limit - prefix.length);
  return detachSlicedString(prefix + text.slice(text.length - tailLen));
}

function compactInputString(v: string): string | null {
  if (v.startsWith("data:") && v.length > MAX_REACTIVE_INLINE_DATA_URI_CHARS) {
    return detachSlicedString(`${v.slice(0, 128)}… [${v.length} chars data URI omitted]`);
  }
  if (v.length > MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS) {
    return detachSlicedString(
      `${v.slice(0, MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS)}\n… [${v.length - MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS} chars truncated]`
    );
  }
  return null;
}

function compactNestedInputValue(
  value: unknown,
  depth: number,
  seen: WeakSet<object>
): void {
  if (!value || typeof value !== "object" || depth > MAX_TOOL_INPUT_COMPACT_DEPTH) return;
  if (seen.has(value)) return;
  seen.add(value);
  if (Array.isArray(value)) {
    for (let i = 0; i < value.length; i++) {
      const item = value[i];
      if (typeof item === "string") {
        const compacted = compactInputString(item);
        if (compacted !== null) value[i] = compacted;
      } else if (item && typeof item === "object") {
        compactNestedInputValue(item, depth + 1, seen);
      }
    }
    return;
  }
  const obj = value as Record<string, unknown>;
  for (const [k, v] of Object.entries(obj)) {
    if (depth === 0 && EDIT_PAYLOAD_KEY_SET.has(k)) continue;
    if (typeof v === "string") {
      const compacted = compactInputString(v);
      if (compacted !== null) obj[k] = compacted;
    } else if (v && typeof v === "object") {
      compactNestedInputValue(v, depth + 1, seen);
    }
  }
}

function compactToolInputInPlace(input: Record<string, unknown> | undefined): void {
  if (!input || typeof input !== "object") return;
  compactNestedInputValue(input, 0, new WeakSet<object>());
}

function boundInlineMediaList(
  partID: string,
  sessionID: string | undefined,
  bucket: string,
  items: unknown
): void {
  if (!Array.isArray(items) || items.length === 0) return;
  for (let idx = 0; idx < items.length; idx++) {
    const item = items[idx] as Record<string, unknown> | null | undefined;
    if (!item || typeof item !== "object") continue;
    const url = typeof item.url === "string" ? item.url : "";
    if (!url.startsWith("data:image/")) continue;
    const bytes = url.length * 2;
    const key = `${partID}:${bucket}:${idx}`;
    trackInlineToolMedia(key, sessionID, bytes, () => {
      if (typeof item.url === "string" && item.url.startsWith("data:image/")) {
        item.url = "";
        return true;
      }
      return false;
    });
  }
}

function compactMetadataStreamsInPlace(
  partID: string,
  sessionID: string | undefined,
  meta: Record<string, unknown> | undefined,
  tailMode: boolean
): Record<string, unknown> | undefined {
  if (!meta) return meta;
  let updated = meta;
  const ensureCopy = () => {
    if (updated === meta) updated = { ...meta };
  };
  for (const field of ["output", "stdout", "stderr"] as const) {
    const val = updated[field];
    if (typeof val === "string" && val.length > MAX_REACTIVE_TOOL_OUTPUT_CHARS) {
      if (!tailMode && field === "output") {
        cacheFullToolOutput(partID, val, sessionID);
      }
      ensureCopy();
      updated[field] = tailMode
        ? compactTailString(val, MAX_REACTIVE_TOOL_OUTPUT_CHARS)
        : compactHeadString(val, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
      if (field === "output") {
        updated.truncatedChars = val.length - MAX_REACTIVE_TOOL_OUTPUT_CHARS;
        updated.fullOutputLength = val.length;
      }
    }
  }
  return updated;
}

export function compactToolPartOutputInPlace(part: MessagePart): void {
  if (part.type !== "tool") return;
  const state = part.state;
  compactToolInputInPlace(state.input as Record<string, unknown> | undefined);

  if (state.status === "completed") {
    const out = state.output;
    if (typeof out === "string" && out.length > MAX_REACTIVE_TOOL_OUTPUT_CHARS) {
      const existingMeta = state.metadata as Record<string, unknown> | undefined;
      const hoistedUiView =
        !isPlainObject(existingMeta?.uiView) && !isPlainObject(existingMeta?.structuredContent)
          ? extractHoistableUiViewFromOutput(out)
          : undefined;
      cacheFullToolOutput(part.id, out, part.sessionID);
      state.output = compactHeadString(out, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
      state.metadata = {
        ...(state.metadata || {}),
        ...(hoistedUiView ? { uiView: hoistedUiView } : {}),
        truncatedChars: out.length - MAX_REACTIVE_TOOL_OUTPUT_CHARS,
        fullOutputLength: out.length,
      };
    }
    const nextMeta = compactMetadataStreamsInPlace(
      part.id,
      part.sessionID,
      state.metadata as Record<string, unknown> | undefined,
      false
    );
    if (nextMeta && nextMeta !== state.metadata) {
      state.metadata = nextMeta;
    }
    boundInlineMediaList(part.id, part.sessionID, "att", state.attachments);
    boundInlineMediaList(part.id, part.sessionID, "meta", state.metadata?.mediaAttachments);
    return;
  }

  if (state.status === "error") {
    if (typeof state.error === "string" && state.error.length > MAX_REACTIVE_TOOL_OUTPUT_CHARS) {
      state.error = compactHeadString(state.error, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
    }
    const nextMeta = compactMetadataStreamsInPlace(
      part.id,
      part.sessionID,
      state.metadata as Record<string, unknown> | undefined,
      false
    );
    if (nextMeta && nextMeta !== state.metadata) {
      state.metadata = nextMeta;
    }
    boundInlineMediaList(part.id, part.sessionID, "meta", state.metadata?.mediaAttachments);
    return;
  }

  if (state.status === "running") {
    const nextMeta = compactMetadataStreamsInPlace(
      part.id,
      part.sessionID,
      state.metadata as Record<string, unknown> | undefined,
      true
    );
    if (nextMeta && nextMeta !== state.metadata) {
      state.metadata = nextMeta;
    }
  }
}

function compactNestedValueUnderPressure(
  value: unknown,
  limit: number,
  depth: number,
  seen: WeakSet<object>
): boolean {
  if (!value || typeof value !== "object" || depth > MAX_TOOL_INPUT_COMPACT_DEPTH) return false;
  if (seen.has(value)) return false;
  seen.add(value);
  let changed = false;
  if (Array.isArray(value)) {
    for (let i = 0; i < value.length; i++) {
      const item = value[i];
      if (typeof item === "string" && item.length > limit) {
        value[i] = detachSlicedString(`${item.slice(0, limit)}\n… [${item.length - limit} chars trimmed under memory pressure]`);
        changed = true;
      } else if (item && typeof item === "object") {
        if (compactNestedValueUnderPressure(item, limit, depth + 1, seen)) changed = true;
      }
    }
    return changed;
  }
  const obj = value as Record<string, unknown>;
  for (const [k, v] of Object.entries(obj)) {
    if (typeof v === "string" && v.length > limit) {
      obj[k] = detachSlicedString(`${v.slice(0, limit)}\n… [${v.length - limit} chars trimmed under memory pressure]`);
      changed = true;
    } else if (v && typeof v === "object") {
      if (compactNestedValueUnderPressure(v, limit, depth + 1, seen)) changed = true;
    }
  }
  return changed;
}

/**
 * Aggressively shrinks settled older parts inside resident protected/active
 * sessions under renderer memory pressure (mode 1 / mode 2) so long 300-500
 * step runs do not push WKWebView past its 4 GiB termination limit.
 * Full payloads remain durable on disk and reload on demand.
 */
export function compactSettledPartUnderPressure(part: MessagePart, aggressive: boolean): boolean {
  let changed = false;
  if (part.type === "reasoning") {
    const limit = aggressive ? 1024 : 4096;
    if (typeof part.text === "string" && part.text.length > limit) {
      part.text = detachSlicedString(`${part.text.slice(0, limit)}\n… [${part.text.length - limit} chars trimmed under memory pressure]`);
      changed = true;
    }
    return changed;
  }
  if (part.type !== "tool") return false;
  const state = part.state;
  if (state.status !== "completed" && state.status !== "error") return false;

  const outLimit = aggressive ? 1536 : 4096;
  if (state.status === "completed" && typeof state.output === "string" && state.output.length > outLimit) {
    const fullLen =
      typeof state.metadata?.fullOutputLength === "number"
        ? state.metadata.fullOutputLength
        : state.output.length;
    state.output = compactHeadString(state.output, outLimit);
    state.metadata = {
      ...(state.metadata || {}),
      truncatedChars: Math.max(0, fullLen - outLimit),
      fullOutputLength: fullLen,
      memoryCompacted: true,
    };
    changed = true;
  } else if (state.status === "error" && typeof state.error === "string" && state.error.length > outLimit) {
    state.error = compactHeadString(state.error, outLimit);
    changed = true;
  }

  const meta = state.metadata as Record<string, unknown> | undefined;
  if (meta) {
    let nextMeta = meta;
    for (const field of ["output", "stdout", "stderr"] as const) {
      const val = nextMeta[field];
      if (typeof val === "string" && val.length > outLimit) {
        if (nextMeta === meta) nextMeta = { ...meta };
        nextMeta[field] = compactHeadString(val, outLimit);
        nextMeta.memoryCompacted = true;
        changed = true;
      }
    }
    if (nextMeta !== meta) state.metadata = nextMeta;
  }

  if (aggressive && state.input && typeof state.input === "object") {
    if (compactNestedValueUnderPressure(state.input, 2048, 0, new WeakSet<object>())) {
      changed = true;
    }
  }
  return changed;
}
