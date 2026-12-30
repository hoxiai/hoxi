import { produce, unwrap } from "solid-js/store";
import type { MessageInfo } from "../services/sse-types";
import {
  estimateSessionFullToolOutputBytes,
  forgetSessionToolOutputs,
  forgetSubagentLinks,
  normalizeMessagePartInPlace,
  orderSameStepReasoningPartsInPlace,
} from "./message-lookup";
import { setWorkspace, workspace } from "./workspace-state";
import type { MessageTurn } from "./workspace-state";
import { invalidateSessionDiffReads } from "./session-diffs";
import { forgetSessionHistory } from "./session-history";
import { forgetSessionTaskHistory } from "./task-history";
import { forgetSessionTaskOverview } from "./task-overview";
import { forgetSessionMarkdownImages } from "./markdown-images";
import { compactSettledPartUnderPressure, inlineToolMediaRevision } from "./tool-memory";

export const MAX_RESIDENT_TRANSCRIPTS = 8;
export const MAX_RESIDENT_TRANSCRIPT_BYTES = 16 * 1024 * 1024;
export const COLD_TRANSCRIPT_IDLE_MS = 24 * 60 * 60 * 1000;
export const hydratedSessionIDs = new Set<string>();
const lastUsed = new Map<string, number>();
const lastUsedAt = new Map<string, number>();
const pendingReads = new Map<string, number>();
const retainedFocusedSessions = new Map<string, number>();
let accessSequence = 0;

/**
 * Retains an extra session ID (e.g. a pinned in-window multi-session viewer or
 * a single-instance desktop floating hub) so SSE streams stay at foreground
 * cadence and transcript LRU trimming does not evict it while visible.
 */
export function retainFocusedSession(id: string | null | undefined): () => void {
  const clean = (id || "").trim();
  if (!clean) return () => {};
  retainedFocusedSessions.set(clean, (retainedFocusedSessions.get(clean) ?? 0) + 1);
  touchSessionTranscript(clean);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const remaining = (retainedFocusedSessions.get(clean) ?? 1) - 1;
    if (remaining > 0) retainedFocusedSessions.set(clean, remaining);
    else retainedFocusedSessions.delete(clean);
  };
}

export function isFocusedSessionRetained(id: string | null | undefined): boolean {
  if (!id) return false;
  return retainedFocusedSessions.has(id);
}

export function getRetainedFocusedSessionIDs(): string[] {
  return Array.from(retainedFocusedSessions.keys());
}

export function touchSessionTranscript(id: string, now = Date.now()): void {
  lastUsed.set(id, ++accessSequence);
  lastUsedAt.set(id, now);
}

// Protect snapshots while they are being fetched so an eviction cannot be
// immediately undone by a late response to an older request.
export function beginSessionTranscriptRead(id: string): () => void {
  pendingReads.set(id, (pendingReads.get(id) ?? 0) + 1);
  touchSessionTranscript(id);
  return () => {
    const remaining = (pendingReads.get(id) ?? 1) - 1;
    if (remaining > 0) pendingReads.set(id, remaining);
    else pendingReads.delete(id);
  };
}

export function isReadingSessionTranscript(id: string): boolean {
  return pendingReads.has(id);
}

function valueBytes(value: unknown, depth = 0): number {
  if (depth > 16 || value == null) return 0;
  if (typeof value === "string") return value.length * 2;
  if (Array.isArray(value)) return value.reduce((total, item) => total + 16 + valueBytes(item, depth + 1), 0);
  if (typeof value === "object") {
    let total = 0;
    for (const [key, item] of Object.entries(value)) total += 32 + key.length * 2 + valueBytes(item, depth + 1);
    return total;
  }
  return 8;
}

let settledToolStateBytesRev = -1;
let settledToolStateBytes = new WeakMap<object, number>();

export function estimateTranscriptBytes(turns: MessageTurn[], sessionID?: string): number {
  const mediaRev = inlineToolMediaRevision();
  if (mediaRev !== settledToolStateBytesRev) {
    settledToolStateBytes = new WeakMap<object, number>();
    settledToolStateBytesRev = mediaRev;
  }
  const rawTurns = unwrap(turns);
  let bytes = rawTurns.length * 256;
  const sid = sessionID ?? rawTurns[0]?.info?.sessionID;
  if (sid) bytes += estimateSessionFullToolOutputBytes(sid);
  for (const turn of rawTurns) {
    for (const part of turn.parts) {
      bytes += 256;
      if (part.type === "text" || part.type === "reasoning") bytes += (part.text?.length ?? 0) * 2;
      else if (part.type === "file") bytes += (part.url?.length ?? 0) * 2;
      else if (part.type === "tool") {
        const state = part.state;
        const settled = state.status === "completed" || state.status === "error";
        let stateBytes = settled ? settledToolStateBytes.get(state) : undefined;
        if (stateBytes === undefined) {
          stateBytes = valueBytes(state);
          if (settled) settledToolStateBytes.set(state, stateBytes);
        }
        bytes += stateBytes;
      }
    }
  }
  return bytes;
}

function protectedTranscripts(ids: Iterable<string> = Object.keys(workspace.messagesBySession)): Set<string> {
  const protectedIDs = new Set(pendingReads.keys());
  const parents = new Map<string, string | undefined>();
  for (const [id, entry] of Object.entries(unwrap(workspace.sessionIndex))) {
    if (entry?.parentID) parents.set(id, entry.parentID);
  }
  for (const session of unwrap(workspace.sessions)) {
    if (session.parentID) parents.set(session.id, session.parentID);
  }
  const ancestors = new Set<string>();
  const seedAncestors = (start: string | null | undefined) => {
    let cur = start;
    while (cur && !ancestors.has(cur)) {
      ancestors.add(cur);
      protectedIDs.add(cur);
      cur = parents.get(cur) ?? null;
    }
  };
  seedAncestors(workspace.activeSessionID);
  for (const focusedID of retainedFocusedSessions.keys()) {
    seedAncestors(focusedID);
  }
  // Inline subagent views and the active/retained conversations keep their whole family.
  for (const id of ids) {
    let current: string | undefined = id;
    const visited = new Set<string>();
    while (current && !visited.has(current)) {
      if (ancestors.has(current)) { protectedIDs.add(id); break; }
      visited.add(current);
      current = parents.get(current);
    }
    const status = workspace.statusBySession[id]?.type;
    if (status === "busy" || status === "retry" || workspace.loadingMessagesBySession[id] ||
        workspace.queuedPromptsBySession[id]?.length || workspace.pendingSteerBySession[id]?.length ||
        workspace.composerDraftEditBySession[id] ||
        unwrap(workspace.messagesBySession[id])?.some((turn) => turn.info.id.startsWith("optimistic_"))) protectedIDs.add(id);
  }
  for (const request of workspace.pendingPermissions) {
    protectedIDs.add(request.sessionID);
    const subID = request.subagentSessionID || request.metadata?.subagentSessionID;
    if (typeof subID === "string" && subID) protectedIDs.add(subID);
  }
  for (const request of workspace.pendingQuestions) {
    protectedIDs.add(request.sessionID);
    if (typeof request.subagentSessionID === "string" && request.subagentSessionID) {
      protectedIDs.add(request.subagentSessionID);
    }
  }
  return protectedIDs;
}

const KEEP_RECENT_TURNS_UNDER_PRESSURE = 4;
const KEEP_RECENT_PARTS_IN_ACTIVE_TURN = 24;

// A diff event can arrive without a resident message list. Under pressure drop
// all reconstructible idle bodies, including those diffs, without walking large
// tool payloads to size them or deleting persistent snapshots.
export function releaseIdleSessionMemory(aggressive = false): void {
  const ids = new Set([
    ...Object.keys(workspace.messagesBySession),
    ...Object.keys(workspace.diffsBySession),
    ...Object.keys(workspace.worktreeDiffsBySession),
  ]);
  ids.delete("__root__");
  const keep = protectedTranscripts(ids);
  evictResidentTranscriptIDs([...ids].filter((id) => !keep.has(id)), { preserveTaskPreferences: true });
  compactProtectedSessionMemory(keep, aggressive);
  if (!saveSessionTurnsTimer) {
    cachedSessionTurnsBundle = null;
    lastFlushedSessionTurnsJSON = "";
  }
}

function compactProtectedSessionMemory(keep: Set<string>, aggressive: boolean): void {
  if (keep.size === 0) return;
  const foregroundIDs = new Set<string>();
  if (workspace.activeSessionID) foregroundIDs.add(workspace.activeSessionID);
  for (const focusedID of retainedFocusedSessions.keys()) foregroundIDs.add(focusedID);

  setWorkspace(produce((state) => {
    for (const id of keep) {
      if (aggressive && !foregroundIDs.has(id)) {
        if (state.diffsBySession[id] !== undefined) {
          invalidateSessionDiffReads(id);
          delete state.diffsBySession[id];
        }
        if (state.worktreeDiffsBySession[id] !== undefined) {
          delete state.worktreeDiffsBySession[id];
        }
      }
      const turns = state.messagesBySession[id];
      if (!Array.isArray(turns) || turns.length === 0) continue;
      const compactTurnCutoff = Math.max(0, turns.length - KEEP_RECENT_TURNS_UNDER_PRESSURE);
      for (let i = 0; i < turns.length; i++) {
        const turn = turns[i];
        if (!turn || turn.info?.role !== "assistant" || !Array.isArray(turn.parts)) continue;
        if (i < compactTurnCutoff) {
          if (!turn.info?.time?.completed) continue;
          for (const part of turn.parts) {
            compactSettledPartUnderPressure(part, aggressive);
          }
          continue;
        }
        // Single long autonomous turns can accumulate 300-500 parts before
        // completing; shrink only already-settled parts well behind the live tail.
        if (turn.parts.length > KEEP_RECENT_PARTS_IN_ACTIVE_TURN) {
          const partCutoff = turn.parts.length - KEEP_RECENT_PARTS_IN_ACTIVE_TURN;
          for (let j = 0; j < partCutoff; j++) {
            const part = turn.parts[j];
            if (part.type === "reasoning" && !part.time?.end) continue;
            compactSettledPartUnderPressure(part, aggressive);
          }
        }
      }
    }
  }));
}

function evictResidentTranscriptIDs(evicted: string[], options?: { preserveTaskPreferences: boolean }): void {
  if (!evicted.length) return;
  forgetSessionMarkdownImages(evicted);
  forgetSessionToolOutputs(evicted);
  forgetSubagentLinks(evicted);
  if (!options?.preserveTaskPreferences) forgetSessionTaskOverview(evicted);
  setWorkspace(produce((state) => {
    for (const id of evicted) {
      invalidateSessionDiffReads(id);
      delete state.messagesBySession[id];
      delete state.diffsBySession[id];
      delete state.worktreeDiffsBySession[id];
      hydratedSessionIDs.delete(id);
      forgetSessionHistory(id);
      forgetSessionTaskHistory(id);
      lastUsed.delete(id);
      lastUsedAt.delete(id);
    }
  }));
}

// Release resident bodies and local turn snapshots for archived/cold sessions
// immediately, while respecting active/busy/pending-approval protections.
export function evictSessionTranscriptsNow(sessionIDs: string[]): string[] {
  if (!sessionIDs.length) return [];
  const protectedIDs = protectedTranscripts();
  const unprotected: string[] = [];
  const resident: string[] = [];
  const seen = new Set<string>();
  for (const id of sessionIDs) {
    if (!id || seen.has(id) || protectedIDs.has(id)) continue;
    seen.add(id);
    unprotected.push(id);
    if (workspace.messagesBySession[id] !== undefined) {
      resident.push(id);
    }
  }
  if (resident.length) {
    evictResidentTranscriptIDs(resident);
  }
  if (unprotected.length) {
    evictCachedSessionTurns(unprotected);
  }
  return resident;
}

// Run periodically from App. Only durable idle bodies/diffs are released;
// session metadata, drafts, model choices and unread/approval state stay intact.
export function trimSessionTranscripts(
  maxSessions = MAX_RESIDENT_TRANSCRIPTS,
  maxBytes = MAX_RESIDENT_TRANSCRIPT_BYTES,
  maxIdleMs = COLD_TRANSCRIPT_IDLE_MS,
  now = Date.now(),
): string[] {
  const ids = Object.keys(workspace.messagesBySession).filter((id) => workspace.messagesBySession[id] !== undefined);
  const present = new Set(ids);
  for (const id of lastUsed.keys()) if (!present.has(id) && !pendingReads.has(id)) lastUsed.delete(id);
  for (const id of lastUsedAt.keys()) if (!present.has(id) && !pendingReads.has(id)) lastUsedAt.delete(id);
  const protectedIDs = protectedTranscripts();
  const entries = ids.map((id) => {
    let touchedAt = lastUsedAt.get(id);
    if (touchedAt === undefined) {
      touchedAt = now;
      lastUsedAt.set(id, touchedAt);
    }
    return {
      id,
      bytes: estimateTranscriptBytes(workspace.messagesBySession[id], id),
      used: lastUsed.get(id) ?? 0,
      touchedAt,
    };
  });
  let bytes = entries.reduce((total, entry) => total + entry.bytes, 0);
  let count = entries.length;
  const coldEvicted: string[] = [];
  const evicted: string[] = [];
  const evictedSet = new Set<string>();

  if (maxIdleMs > 0) {
    for (const entry of entries) {
      if (protectedIDs.has(entry.id)) continue;
      if (now - entry.touchedAt >= maxIdleMs) {
        coldEvicted.push(entry.id);
        evicted.push(entry.id);
        evictedSet.add(entry.id);
        bytes -= entry.bytes;
        count--;
      }
    }
  }

  for (const entry of entries.sort((a, b) => a.used - b.used)) {
    if (count <= maxSessions && bytes <= maxBytes) break;
    if (protectedIDs.has(entry.id) || evictedSet.has(entry.id)) continue;
    evicted.push(entry.id);
    evictedSet.add(entry.id);
    bytes -= entry.bytes;
    count--;
  }
  if (evicted.length) {
    evictResidentTranscriptIDs(evicted);
  }
  if (coldEvicted.length) {
    evictCachedSessionTurns(coldEvicted);
  }
  if (maxIdleMs > 0) {
    pruneColdCachedSessionTurns(maxIdleMs, now, protectedIDs);
  }
  return evicted;
}

// ---------------------------------------------------------------------------
// Stale-While-Revalidate Local Session Turns Snapshot Cache (Kilo pattern)
// ---------------------------------------------------------------------------

const SESSION_TURNS_CACHE_KEY = "hoxi.session-turns-cache:v1";
const MAX_CACHED_SESSIONS = 12;
const MAX_SNAPSHOT_TURNS_PER_SESSION = 20;
const MAX_SNAPSHOT_PART_CHARS = 16_384;
const MAX_SNAPSHOT_BUNDLE_CHARS = 600_000;

interface CachedSessionTurnsBundle {
  order: string[];
  entries: Record<string, MessageTurn[]>;
  savedAt?: Record<string, number>;
}

let cachedSessionTurnsBundle: CachedSessionTurnsBundle | null = null;
let saveSessionTurnsTimer: ReturnType<typeof setTimeout> | null = null;
let lastFlushedSessionTurnsJSON = "";
const serializedTurnsMemo = new WeakMap<MessageTurn[], string>();

function stringifyCachedTurns(turns: MessageTurn[]): string {
  const cached = serializedTurnsMemo.get(turns);
  if (cached !== undefined) return cached;
  const raw = JSON.stringify(turns);
  serializedTurnsMemo.set(turns, raw);
  return raw;
}

function loadSessionTurnsBundle(): CachedSessionTurnsBundle {
  if (cachedSessionTurnsBundle) return cachedSessionTurnsBundle;
  try {
    const raw = typeof localStorage !== "undefined" ? localStorage.getItem(SESSION_TURNS_CACHE_KEY) : null;
    if (raw) {
      const parsed = JSON.parse(raw);
      if (parsed && typeof parsed === "object" && Array.isArray(parsed.order) && typeof parsed.entries === "object") {
        const savedAt =
          parsed.savedAt && typeof parsed.savedAt === "object" && !Array.isArray(parsed.savedAt)
            ? (parsed.savedAt as Record<string, number>)
            : {};
        cachedSessionTurnsBundle = {
          order: parsed.order as string[],
          entries: parsed.entries as Record<string, MessageTurn[]>,
          savedAt,
        };
        lastFlushedSessionTurnsJSON = raw;
        return cachedSessionTurnsBundle;
      }
    }
  } catch {
    /* ignore storage errors */
  }
  cachedSessionTurnsBundle = { order: [], entries: {}, savedAt: {} };
  return cachedSessionTurnsBundle;
}

function snapshotEntryTimestamp(bundle: CachedSessionTurnsBundle, sessionID: string): number {
  const recorded = bundle.savedAt?.[sessionID];
  if (typeof recorded === "number" && Number.isFinite(recorded) && recorded > 0) {
    return recorded;
  }
  const turns = bundle.entries[sessionID];
  if (!Array.isArray(turns)) return 0;
  let latest = 0;
  for (const turn of turns) {
    const t = Math.max(turn.info?.time?.completed || 0, turn.info?.time?.created || 0);
    if (t > latest) latest = t;
  }
  return latest;
}

function serializeSessionTurnsBundle(bundle: CachedSessionTurnsBundle): string {
  // Size each candidate once, then assemble the saved bundle from the newest
  // entries that fit. A single oversized session can be hydrated from the server.
  const emptyBundleLength = '{"order":[],"entries":{},"savedAt":{}}'.length;
  const order: string[] = [];
  const entries: Record<string, MessageTurn[]> = {};
  const savedAt: Record<string, number> = {};
  const serializedEntries: string[] = [];
  const serializedSavedAt: string[] = [];
  let length = emptyBundleLength;
  for (let i = bundle.order.length - 1; i >= 0; i--) {
    const id = bundle.order[i];
    const turns = bundle.entries[id];
    if (!turns) continue;
    const key = JSON.stringify(id);
    const value = stringifyCachedTurns(turns);
    const ts = bundle.savedAt?.[id];
    const savedAtEntry =
      typeof ts === "number" && Number.isFinite(ts) && ts > 0 ? `${key}:${Math.trunc(ts)}` : "";
    const entryLength =
      key.length * 2 +
      value.length +
      1 +
      (savedAtEntry ? savedAtEntry.length + (serializedSavedAt.length > 0 ? 1 : 0) : 0);
    if (entryLength + emptyBundleLength > MAX_SNAPSHOT_BUNDLE_CHARS) continue;
    const nextLength = length + entryLength + (order.length > 0 ? 2 : 0);
    if (nextLength > MAX_SNAPSHOT_BUNDLE_CHARS) break;
    length = nextLength;
    order.push(id);
    entries[id] = turns;
    serializedEntries.push(`${key}:${value}`);
    if (savedAtEntry) {
      savedAt[id] = Math.trunc(ts!);
      serializedSavedAt.push(savedAtEntry);
    }
  }
  bundle.order = order.reverse();
  bundle.entries = entries;
  bundle.savedAt = savedAt;
  return `{"order":${JSON.stringify(bundle.order)},"entries":{${serializedEntries.reverse().join(",")}},"savedAt":{${serializedSavedAt.reverse().join(",")}}}`;
}

function flushSessionTurnsBundleToStorage(): void {
  saveSessionTurnsTimer = null;
  const bundle = cachedSessionTurnsBundle;
  if (!bundle || typeof localStorage === "undefined") return;
  const raw = serializeSessionTurnsBundle(bundle);
  if (raw === lastFlushedSessionTurnsJSON) return;
  try {
    localStorage.setItem(SESSION_TURNS_CACHE_KEY, raw);
    lastFlushedSessionTurnsJSON = raw;
    return;
  } catch {
    /* fall through to quota eviction */
  }
  // If quota exceeded, evict oldest half and retry once
  try {
    const keep = bundle.order.slice(-Math.max(2, Math.floor(bundle.order.length / 2)));
    const trimmed: Record<string, MessageTurn[]> = {};
    const trimmedSavedAt: Record<string, number> = {};
    for (const id of keep) {
      if (bundle.entries[id]) trimmed[id] = bundle.entries[id];
      if (bundle.savedAt?.[id]) trimmedSavedAt[id] = bundle.savedAt[id];
    }
    cachedSessionTurnsBundle = { order: keep, entries: trimmed, savedAt: trimmedSavedAt };
    const trimmedRaw = JSON.stringify(cachedSessionTurnsBundle);
    localStorage.setItem(SESSION_TURNS_CACHE_KEY, trimmedRaw);
    lastFlushedSessionTurnsJSON = trimmedRaw;
  } catch {
    /* ignore storage errors */
  }
}

function saveSessionTurnsBundle(bundle: CachedSessionTurnsBundle): void {
  cachedSessionTurnsBundle = bundle;
  if (typeof localStorage === "undefined") return;
  if (saveSessionTurnsTimer !== null) clearTimeout(saveSessionTurnsTimer);
  saveSessionTurnsTimer = setTimeout(flushSessionTurnsBundleToStorage, 350);
}

function compactTurnForSnapshot(turn: MessageTurn): MessageTurn {
  const info = { ...turn.info } as MessageInfo & { summary?: unknown };
  delete info.summary;
  return {
    info,
    parts: turn.parts
      .filter((p) => p.type !== "file" || !p.url?.startsWith("data:"))
      .map((p) => {
        if (p.type === "text" || p.type === "reasoning") {
          const text = p.text && p.text.length > MAX_SNAPSHOT_PART_CHARS
            ? p.text.slice(0, MAX_SNAPSHOT_PART_CHARS)
            : p.text;
          return { ...p, text };
        }
        if (p.type === "tool") {
          if (p.state.status === "completed") {
            const out = p.state.output && p.state.output.length > MAX_SNAPSHOT_PART_CHARS
              ? p.state.output.slice(0, MAX_SNAPSHOT_PART_CHARS)
              : p.state.output;
            return {
              ...p,
              state: {
                ...p.state,
                output: out,
                metadata: p.state.metadata
                  ? { ...p.state.metadata, output: undefined, stdout: undefined }
                  : {},
              },
            };
          }
        }
        return p;
      }),
  };
}

export function persistCachedSessionTurns(
  sessionID: string,
  turns: MessageTurn[],
  now = Date.now(),
): void {
  if (!sessionID || !Array.isArray(turns)) return;
  // An empty merged snapshot means the server has no history; drop stale cache seeds.
  if (turns.length === 0) return evictCachedSessionTurns([sessionID]);
  const tail = turns.slice(-MAX_SNAPSHOT_TURNS_PER_SESSION).map(compactTurnForSnapshot);
  const bundle = loadSessionTurnsBundle();
  bundle.order = bundle.order.filter((id) => id !== sessionID);
  bundle.order.push(sessionID);
  bundle.entries[sessionID] = tail;
  (bundle.savedAt ??= {})[sessionID] = now;
  while (bundle.order.length > MAX_CACHED_SESSIONS) {
    const oldest = bundle.order.shift();
    if (oldest) {
      delete bundle.entries[oldest];
      if (bundle.savedAt) delete bundle.savedAt[oldest];
    }
  }
  saveSessionTurnsBundle(bundle);
}

export function readCachedSessionTurns(
  sessionID: string,
  maxAgeMs = COLD_TRANSCRIPT_IDLE_MS,
  now = Date.now(),
): MessageTurn[] | undefined {
  if (!sessionID) return undefined;
  const bundle = loadSessionTurnsBundle();
  const turns = bundle.entries[sessionID];
  if (!Array.isArray(turns) || turns.length === 0) return undefined;
  if (maxAgeMs > 0) {
    const ts = snapshotEntryTimestamp(bundle, sessionID);
    if (ts > 0 && now - ts >= maxAgeMs) {
      evictCachedSessionTurns([sessionID]);
      return undefined;
    }
  }
  for (const turn of turns) {
    for (const part of turn.parts) normalizeMessagePartInPlace(part);
    orderSameStepReasoningPartsInPlace(turn.parts);
  }
  return turns;
}

export function pruneColdCachedSessionTurns(
  maxIdleMs = COLD_TRANSCRIPT_IDLE_MS,
  now = Date.now(),
  protectedIDs?: ReadonlySet<string>,
): string[] {
  if (maxIdleMs <= 0) return [];
  const bundle = loadSessionTurnsBundle();
  const stale: string[] = [];
  for (const id of bundle.order) {
    if (protectedIDs?.has(id)) continue;
    const ts = snapshotEntryTimestamp(bundle, id);
    if (ts > 0 && now - ts >= maxIdleMs) {
      stale.push(id);
    }
  }
  if (stale.length) {
    evictCachedSessionTurns(stale);
  }
  return stale;
}

export function evictCachedSessionTurns(sessionIDs: string[]): void {
  if (!sessionIDs.length) return;
  const bundle = loadSessionTurnsBundle();
  let changed = false;
  const removeSet = new Set(sessionIDs);
  for (const id of sessionIDs) {
    if (bundle.entries[id]) {
      delete bundle.entries[id];
      changed = true;
    }
    if (bundle.savedAt?.[id] !== undefined) {
      delete bundle.savedAt[id];
      changed = true;
    }
  }
  if (changed) {
    bundle.order = bundle.order.filter((id) => !removeSet.has(id));
    saveSessionTurnsBundle(bundle);
  }
}
