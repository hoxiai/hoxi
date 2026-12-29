// web/src/store/tool-memory.ts
// Bounded reactive memory management for tool parts, outputs, large inputs,
// and inline screenshot data URLs during long (300-500 step) agent runs.
import type { MessagePart } from "../services/sse-types";

export const MAX_REACTIVE_TOOL_OUTPUT_CHARS = 32 * 1024;
export const MAX_REACTIVE_TOOL_INPUT_FIELD_CHARS = 16 * 1024;
export const MAX_REACTIVE_INLINE_DATA_URI_CHARS = 2 * 1024;
const MAX_FULL_TOOL_OUTPUT_LRU = 64;
export const MAX_FULL_TOOL_OUTPUT_BYTES = 4 * 1024 * 1024;
export const MAX_INLINE_TOOL_MEDIA_ITEMS = 12;
export const MAX_INLINE_TOOL_MEDIA_BYTES = 12 * 1024 * 1024;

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
  evict: () => void;
}

const fullToolOutputCache = new Map<string, CachedToolOutput>();
let fullToolOutputCacheBytes = 0;

const inlineToolMediaRegistry = new Map<string, InlineToolMediaEntry>();
let inlineToolMediaBytes = 0;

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

function deleteInlineToolMedia(key: string, runEvict: boolean): void {
  const existing = inlineToolMediaRegistry.get(key);
  if (!existing) return;
  inlineToolMediaRegistry.delete(key);
  inlineToolMediaBytes = Math.max(0, inlineToolMediaBytes - existing.bytes);
  if (runEvict) {
    try {
      existing.evict();
    } catch {
      /* ignore */
    }
  }
}

function trackInlineToolMedia(key: string, sessionID: string | undefined, bytes: number, evict: () => void): void {
  deleteInlineToolMedia(key, false);
  while (
    inlineToolMediaRegistry.size >= MAX_INLINE_TOOL_MEDIA_ITEMS ||
    (inlineToolMediaRegistry.size > 0 && inlineToolMediaBytes + bytes > MAX_INLINE_TOOL_MEDIA_BYTES)
  ) {
    const oldest = inlineToolMediaRegistry.keys().next().value;
    if (oldest === undefined) break;
    deleteInlineToolMedia(oldest, true);
  }
  inlineToolMediaRegistry.set(key, { sessionID, bytes, evict });
  inlineToolMediaBytes += bytes;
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
    for (const key of Array.from(inlineToolMediaRegistry.keys())) {
      deleteInlineToolMedia(key, true);
    }
  }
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
      }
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
      cacheFullToolOutput(part.id, out, part.sessionID);
      state.output = compactHeadString(out, MAX_REACTIVE_TOOL_OUTPUT_CHARS);
      state.metadata = {
        ...(state.metadata || {}),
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
