// web/src/store/orchestration-inline.ts
// Inline subtask plan card bindings, single-flight creation, legacy recovery,
// confirmed session directory lookup, and unified turn-end auto-start orchestration.
import { createSignal } from "solid-js";
import { errorMessageOf, httpErrorStatus } from "../services/http";
import type {
  ConvoyPlan,
  ConvoyPlanRequest,
  ConvoyScopeErrorPayload,
} from "../services/orchestration-api";
import { extractVisibleAssistantText } from "./assistant-text";
import { isAnyPortalMode } from "./portal-mode";
import { parseMarkdownBlocks, parseNestedBlockquote } from "./markdown-blocks";
import type { BlockToken } from "./markdown-types";
import {
  createConvoyPlan,
  evictCachedConvoyPlan,
  fetchConvoyPlan,
  forgetSessionConvoyPlans,
  getCachedConvoyPlan,
  isConvoyPlanEvicted,
  recordSessionConvoyPlan,
} from "./orchestration";
import {
  isSubtaskPlanCodeBlockLang,
  mayContainSubtaskPlanCodeBlock,
  parseSubtaskPlanBlock,
  type ParsedSubtaskPlan,
} from "./orchestration-parser";
import {
  clearInlineConvoyValidationError,
  forgetSessionInlineConvoyDrafts,
  isInlineSubtaskCardEditing,
  prepareInlineConvoyPlanRequest,
  requiresManualConfirmForInlineCard,
  setInlineConvoyValidationError,
} from "./orchestration-inline-draft";
import {
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  doesConvoyPlanMatchSubtaskPlan,
  hasContradictingExplicitSubtaskScope,
  normalizeComparablePlansForRecovery,
  type SubtaskPlanComparable,
} from "./orchestration-scope";
import { hasTasksOutsideWorkspace, parseConvoyScopeError } from "./orchestration-scope-check";
import { hasOlderSessionHistory } from "./session-history";
import { indexedSession, registerSessionIndexListener } from "./session-index";
import {
  clearSessionLiveStreamedMessages,
  consumeLiveStreamedAssistantMessage,
  hasAnyLiveStreamedAssistantMessages,
  hasLiveStreamedAssistantMessagesForSession,
  isLiveAssistantTurnCompletedNormally,
  isLiveAssistantTurnSettledAbnormally,
  isLiveStreamedAssistantMessage,
  isSessionBusy,
  isSessionDeleted,
  isSessionIDArchived,
  listLiveStreamedAssistantMessageIDs,
  sessionDirectory,
} from "./session-query";
import { resolveParentSessionID } from "./subagent-sessions";
import { readStorageRecord, workspace, writeStorageJSON } from "./workspace-state";

const INLINE_CONVOY_STORAGE_KEY = "hoxi.inlineConvoyByKey";
const MAX_STORED_INLINE_CONVOYS = 100;
const MAX_TRACKED_INLINE_KEYS = 200;

export interface ExtractedScopedSubtaskBlock {
  code: string;
  blockScopeKey: string;
}

function collectScopedSubtaskBlocks(
  blocks: readonly BlockToken[],
  baseScopeKey: string,
  depth: number,
  out: ExtractedScopedSubtaskBlock[]
): void {
  for (let i = 0; i < blocks.length; i++) {
    const block = blocks[i];
    const scope = baseScopeKey ? `${baseScopeKey}:b${i}` : `b${i}`;
    if (block.type === "code" && isSubtaskPlanCodeBlockLang(block.lang)) {
      out.push({ code: block.code, blockScopeKey: scope });
      continue;
    }
    if (block.type === "blockquote" && depth < 2) {
      const nested = parseNestedBlockquote(block.text);
      if (nested) collectScopedSubtaskBlocks(nested, scope, depth + 1, out);
      continue;
    }
    if (block.type === "details" && depth < 2 && block.body) {
      collectScopedSubtaskBlocks(parseMarkdownBlocks(block.body), scope, depth + 1, out);
    }
  }
}

export function extractScopedSubtaskBlocksFromMarkdown(
  text: string,
  baseScopeKey: string
): ExtractedScopedSubtaskBlock[] {
  const visible = extractVisibleAssistantText(text);
  if (!visible || !mayContainSubtaskPlanCodeBlock(visible)) return [];
  const out: ExtractedScopedSubtaskBlock[] = [];
  collectScopedSubtaskBlocks(parseMarkdownBlocks(visible), baseScopeKey, 0, out);
  return out;
}

function loadStoredInlineConvoyMap(): Record<string, string> {
  const parsed = readStorageRecord<unknown>(INLINE_CONVOY_STORAGE_KEY);
  const out: Record<string, string> = {};
  for (const [k, v] of Object.entries(parsed)) {
    if (typeof k === "string" && typeof v === "string" && v.trim()) {
      out[k] = v.trim();
    }
  }
  return out;
}

function saveStoredInlineConvoyMap(map: Record<string, string>): Record<string, string> {
  const entries = Object.entries(map);
  const trimmed =
    entries.length > MAX_STORED_INLINE_CONVOYS
      ? Object.fromEntries(entries.slice(entries.length - MAX_STORED_INLINE_CONVOYS))
      : map;
  writeStorageJSON(INLINE_CONVOY_STORAGE_KEY, trimmed);
  return trimmed;
}

const [inlineConvoyByKey, setInlineConvoyByKey] = createSignal<Record<string, string>>(
  loadStoredInlineConvoyMap()
);
const mountedInlineCardsByLegacyKey = new Map<string, Map<string, ParsedSubtaskPlan>>();
const autoStartedInlineKeys = new Set<string>();
const pausedAutoStartSessions = new Set<string>();

interface InFlightInlineCreate {
  token: number;
  parentSessionID?: string;
  promise: Promise<ConvoyPlan>;
}

interface InlineCreateErrorEntry {
  message: string;
  scopeError?: ConvoyScopeErrorPayload;
}

let inlineBindingTokenSeq = 0;
const latestInlineBindingTokenByKey = new Map<string, number>();
const inFlightInlineCreates = new Map<string, InFlightInlineCreate>();
const inlineCreateErrorByKey = new Map<string, InlineCreateErrorEntry>();
const [inlineCreateRev, setInlineCreateRev] = createSignal(0);

function setBoundedMapEntry<V>(map: Map<string, V>, key: string, value: V, limit: number): void {
  map.delete(key);
  map.set(key, value);
  while (map.size > limit) {
    const oldest = map.keys().next().value;
    if (oldest === undefined) break;
    map.delete(oldest);
  }
}

function bumpInlineBindingToken(cardKey: string): number {
  const next = ++inlineBindingTokenSeq;
  if (cardKey) {
    setBoundedMapEntry(latestInlineBindingTokenByKey, cardKey, next, MAX_TRACKED_INLINE_KEYS);
  }
  return next;
}

function hasConfirmedSessionOwnership(sid: string): boolean {
  if (workspace.worktreeBySession[sid]?.directory) return true;
  if (workspace.sessions.some((s) => s.id === sid)) return true;
  const indexed = indexedSession(sid);
  if (indexed?.directory) return true;
  const parentID = indexed?.parentID;
  if (parentID) {
    if (workspace.worktreeBySession[parentID]?.directory) return true;
    if (indexedSession(parentID)?.directory) return true;
    if (workspace.sessions.find((s) => s.id === parentID)?.directory) return true;
  }
  const activeProjectID = (workspace.activeProjectID || "").trim();
  if (indexed?.projectID && activeProjectID && indexed.projectID === activeProjectID) {
    return true;
  }
  return false;
}

/**
 * Resolves the workspace directory for an inline convoy plan without ever
 * falling back to the foreground project's rootDir when a session belongs to
 * another project or its directory ownership has not yet been confirmed.
 */
export function resolveInlineConvoyDirectory(sessionID?: string | null): string {
  const sid = (sessionID || "").trim();
  if (!sid) return (workspace.rootDir || "").trim();
  const dir = (sessionDirectory(sid) || "").trim();
  if (!dir) return "";
  if (sid === workspace.activeSessionID) return dir;
  return hasConfirmedSessionOwnership(sid) ? dir : "";
}

export function hasAutoStartedInlineKey(key: string): boolean {
  const clean = key.trim();
  return Boolean(clean && autoStartedInlineKeys.has(clean));
}

export function rememberAutoStartedInlineKey(key: string): void {
  const clean = key.trim();
  if (!clean) return;
  autoStartedInlineKeys.delete(clean);
  autoStartedInlineKeys.add(clean);
  while (autoStartedInlineKeys.size > MAX_TRACKED_INLINE_KEYS) {
    const oldest = autoStartedInlineKeys.values().next().value;
    if (oldest === undefined) break;
    autoStartedInlineKeys.delete(oldest);
  }
}

function markPausedAutoStartSession(sid: string): void {
  pausedAutoStartSessions.delete(sid);
  pausedAutoStartSessions.add(sid);
  while (pausedAutoStartSessions.size > MAX_TRACKED_INLINE_KEYS) {
    const oldest = pausedAutoStartSessions.values().next().value;
    if (oldest === undefined) break;
    pausedAutoStartSessions.delete(oldest);
  }
}

export function revokePausedInlineConvoyAutoStart(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  pausedAutoStartSessions.delete(sid);
}

export function forgetSessionInlineConvoyState(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  pausedAutoStartSessions.delete(sid);
  forgetSessionInlineConvoyDrafts(sid);
  forgetSessionConvoyPlans(sid);
  const prefix = `${sid}::`;
  let createChanged = false;
  for (const [key, entry] of Array.from(inFlightInlineCreates.entries())) {
    if (key.startsWith(prefix) || entry.parentSessionID === sid) {
      bumpInlineBindingToken(key);
      inFlightInlineCreates.delete(key);
      createChanged = true;
    }
  }
  for (const key of Array.from(autoStartedInlineKeys)) {
    if (key.startsWith(prefix)) {
      autoStartedInlineKeys.delete(key);
    }
  }
  for (const key of Array.from(inlineCreateErrorByKey.keys())) {
    if (key.startsWith(prefix)) {
      inlineCreateErrorByKey.delete(key);
      createChanged = true;
    }
  }
  setInlineConvoyByKey((prev) => {
    let changed = false;
    const next: Record<string, string> = {};
    for (const [k, v] of Object.entries(prev)) {
      if (k.startsWith(prefix)) {
        changed = true;
        bumpInlineBindingToken(k);
        continue;
      }
      next[k] = v;
    }
    if (!changed) return prev;
    saveStoredInlineConvoyMap(next);
    return next;
  });
  if (createChanged) setInlineCreateRev((v) => v + 1);
}

export function isInlineConvoyCreating(cardKey: string): boolean {
  void inlineCreateRev();
  const clean = cardKey.trim();
  return Boolean(clean && inFlightInlineCreates.has(clean));
}

export function getInlineConvoyCreateError(cardKey: string): string | null {
  void inlineCreateRev();
  const clean = cardKey.trim();
  return clean ? (inlineCreateErrorByKey.get(clean)?.message ?? null) : null;
}

export function getInlineConvoyCreateScopeError(cardKey: string): ConvoyScopeErrorPayload | null {
  void inlineCreateRev();
  const clean = cardKey.trim();
  return clean ? (inlineCreateErrorByKey.get(clean)?.scopeError ?? null) : null;
}

export function clearInlineConvoyCreateError(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  if (inlineCreateErrorByKey.delete(clean)) {
    setInlineCreateRev((v) => v + 1);
  }
}

export function getBoundInlineConvoyPlanID(cardKey: string): string | undefined {
  return inlineConvoyByKey()[cardKey];
}

export function hasLegacyInlineConvoyBinding(legacyKey: string): boolean {
  const clean = legacyKey.trim();
  return Boolean(clean && inlineConvoyByKey()[clean]);
}

export function getLegacyInlineConvoyPlanID(
  legacyKey: string,
  currentCardKey?: string
): string | undefined {
  const cleanLegacy = legacyKey.trim();
  if (!cleanLegacy) return undefined;
  const map = inlineConvoyByKey();
  const planID = map[cleanLegacy];
  if (!planID) return undefined;
  const cleanCurrent = (currentCardKey || "").trim();
  for (const [k, v] of Object.entries(map)) {
    if (v === planID && k !== cleanLegacy && k !== cleanCurrent) return undefined;
  }
  return planID;
}

export function migrateLegacyInlineConvoyPlan(
  legacyKey: string,
  newCardKey: string,
  planID: string
): boolean {
  const cleanLegacy = legacyKey.trim();
  const cleanNew = newCardKey.trim();
  const cleanID = planID.trim();
  if (!cleanLegacy || !cleanNew || !cleanID) return false;
  let migrated = false;
  setInlineConvoyByKey((prev) => {
    if (prev[cleanNew] === cleanID) {
      migrated = true;
      if (!(cleanLegacy in prev) || cleanLegacy === cleanNew) return prev;
      const next = { ...prev };
      delete next[cleanLegacy];
      saveStoredInlineConvoyMap(next);
      return next;
    }
    if (prev[cleanLegacy] !== cleanID) return prev;
    for (const [k, v] of Object.entries(prev)) {
      if (v === cleanID && k !== cleanLegacy && k !== cleanNew) return prev;
    }
    const next = { ...prev, [cleanNew]: cleanID };
    if (cleanLegacy !== cleanNew) delete next[cleanLegacy];
    saveStoredInlineConvoyMap(next);
    migrated = true;
    return next;
  });
  if (migrated) {
    bumpInlineBindingToken(cleanNew);
    clearInlineConvoyCreateError(cleanNew);
  }
  return migrated;
}

export function retainMountedInlineSubtaskCard(
  cardKey: string,
  legacyKey: string,
  plan: ParsedSubtaskPlan
): () => void {
  const cleanCard = cardKey.trim();
  const cleanLegacy = legacyKey.trim();
  if (!cleanCard || !cleanLegacy) return () => {};
  let group = mountedInlineCardsByLegacyKey.get(cleanLegacy);
  if (!group) {
    group = new Map();
    mountedInlineCardsByLegacyKey.set(cleanLegacy, group);
  }
  group.set(cleanCard, plan);
  return () => {
    const active = mountedInlineCardsByLegacyKey.get(cleanLegacy);
    if (!active) return;
    active.delete(cleanCard);
    if (active.size === 0) mountedInlineCardsByLegacyKey.delete(cleanLegacy);
  };
}

function writeBoundInlineConvoyPlan(cleanKey: string, cleanID: string): void {
  setInlineConvoyByKey((prev) => {
    if (prev[cleanKey] === cleanID) return prev;
    const next = { ...prev, [cleanKey]: cleanID };
    return saveStoredInlineConvoyMap(next);
  });
}

export function bindInlineConvoyPlan(cardKey: string, planID: string): void {
  const cleanKey = cardKey.trim();
  const cleanID = planID.trim();
  if (!cleanKey || !cleanID) return;
  bumpInlineBindingToken(cleanKey);
  inlineCreateErrorByKey.delete(cleanKey);
  writeBoundInlineConvoyPlan(cleanKey, cleanID);
  setInlineCreateRev((v) => v + 1);
}

export function clearBoundInlineConvoyPlan(cardKey: string): void {
  const cleanKey = cardKey.trim();
  if (!cleanKey) return;
  bumpInlineBindingToken(cleanKey);
  inFlightInlineCreates.delete(cleanKey);
  inlineCreateErrorByKey.delete(cleanKey);
  setInlineConvoyByKey((prev) => {
    if (!(cleanKey in prev)) return prev;
    const next = { ...prev };
    delete next[cleanKey];
    return saveStoredInlineConvoyMap(next);
  });
  setInlineCreateRev((v) => v + 1);
}

export function clearBoundInlineConvoyPlanIfMatches(
  cardKey: string,
  expectedPlanID: string
): boolean {
  const cleanKey = cardKey.trim();
  const cleanExpected = expectedPlanID.trim();
  if (!cleanKey || !cleanExpected) return false;
  let cleared = false;
  setInlineConvoyByKey((prev) => {
    if (prev[cleanKey] !== cleanExpected) return prev;
    const next = { ...prev };
    delete next[cleanKey];
    cleared = true;
    return saveStoredInlineConvoyMap(next);
  });
  if (cleared) {
    bumpInlineBindingToken(cleanKey);
    inFlightInlineCreates.delete(cleanKey);
    inlineCreateErrorByKey.delete(cleanKey);
    setInlineCreateRev((v) => v + 1);
  }
  return cleared;
}

/**
 * Single-flight per-card convoy creation: switching away and back (or remounting)
 * shares the in-flight promise instead of launching a second plan, and a late
 * response can never overwrite a newer binding or a reset card.
 */
export function startInlineConvoyPlan(
  cardKey: string,
  request: ConvoyPlanRequest
): Promise<ConvoyPlan> {
  const cleanKey = cardKey.trim();
  const parentSid = (request.parentSessionID || "").trim();
  if (parentSid && isSessionDeleted(parentSid)) {
    return Promise.reject(new Error("Session has been deleted"));
  }
  if (cleanKey) {
    const existing = inFlightInlineCreates.get(cleanKey);
    if (existing) return existing.promise;
    const boundID = getBoundInlineConvoyPlanID(cleanKey);
    if (boundID) {
      const cached = getCachedConvoyPlan(boundID);
      if (cached) return Promise.resolve(cached);
      return fetchConvoyPlan(boundID);
    }
  }
  const token = bumpInlineBindingToken(cleanKey);
  if (cleanKey) {
    inlineCreateErrorByKey.delete(cleanKey);
  }
  const promise = createConvoyPlan(request)
    .then((created) => {
      const parentGone = Boolean(parentSid && isSessionDeleted(parentSid));
      if (cleanKey && !parentGone) {
        const currentToken = latestInlineBindingTokenByKey.get(cleanKey);
        const currentInFlight = inFlightInlineCreates.get(cleanKey);
        const stillCurrent =
          currentToken === token &&
          (!currentInFlight || currentInFlight.token === token) &&
          !getBoundInlineConvoyPlanID(cleanKey);
        if (stillCurrent) {
          writeBoundInlineConvoyPlan(cleanKey, created.id);
        }
      }
      if (parentSid && !parentGone) {
        recordSessionConvoyPlan(parentSid, created);
      }
      return created;
    })
    .catch((err) => {
      const parentGone = Boolean(parentSid && isSessionDeleted(parentSid));
      if (cleanKey && !parentGone && latestInlineBindingTokenByKey.get(cleanKey) === token) {
        const scopeError = parseConvoyScopeError(err) ?? undefined;
        setBoundedMapEntry(
          inlineCreateErrorByKey,
          cleanKey,
          { message: errorMessageOf(err, "Error"), ...(scopeError ? { scopeError } : {}) },
          MAX_STORED_INLINE_CONVOYS
        );
      }
      throw err;
    })
    .finally(() => {
      if (cleanKey && inFlightInlineCreates.get(cleanKey)?.token === token) {
        inFlightInlineCreates.delete(cleanKey);
        setInlineCreateRev((v) => v + 1);
      }
    });

  if (cleanKey) {
    inFlightInlineCreates.set(cleanKey, {
      token,
      ...(parentSid ? { parentSessionID: parentSid } : {}),
      promise,
    });
    setInlineCreateRev((v) => v + 1);
  }
  return promise;
}

function extractSubtaskPlansFromMarkdown(text: string): ParsedSubtaskPlan[] {
  const out: ParsedSubtaskPlan[] = [];
  for (const block of extractScopedSubtaskBlocksFromMarkdown(text, "")) {
    const parsed = parseSubtaskPlanBlock(block.code);
    if (parsed) out.push(parsed);
  }
  return out;
}

function extractSessionSubtaskPlans(sessionID?: string | null): ParsedSubtaskPlan[] {
  const sid = (sessionID || "").trim();
  if (!sid) return [];
  const out: ParsedSubtaskPlan[] = [];
  for (const turn of workspace.messagesBySession[sid] ?? []) {
    if (turn.info.role !== "assistant") continue;
    for (const part of turn.parts) {
      if (part.type === "text" && part.text) {
        out.push(...extractSubtaskPlansFromMarkdown(part.text));
      }
    }
  }
  return out;
}

export async function restoreInlineConvoyPlan(
  parsed: ParsedSubtaskPlan,
  sessionID: string | null | undefined,
  cardKey: string,
  legacyKey: string
): Promise<{ plan: ConvoyPlan; legacyKey?: string } | null> {
  const exactID = getBoundInlineConvoyPlanID(cardKey);
  if (exactID) {
    try {
      return { plan: await fetchConvoyPlan(exactID) };
    } catch (err) {
      if (httpErrorStatus(err) === 404) {
        evictCachedConvoyPlan(exactID);
        clearBoundInlineConvoyPlanIfMatches(cardKey, exactID);
        return null;
      }
      throw err;
    }
  }
  const sid = (sessionID || "").trim();
  // Never guess or delete a legacy binding while older turns remain unloaded.
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  const legacyID = getLegacyInlineConvoyPlanID(legacyKey, cardKey);
  if (!legacyID) return null;
  let loaded: ConvoyPlan;
  try {
    loaded = await fetchConvoyPlan(legacyID);
  } catch (err) {
    if (httpErrorStatus(err) === 404) {
      evictCachedConvoyPlan(legacyID);
      clearBoundInlineConvoyPlanIfMatches(legacyKey, legacyID);
      return null;
    }
    throw err;
  }
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  const planParent = (loaded.parentSessionID || "").trim();
  if (sid && planParent && planParent !== sid) return null;

  const sessionLegacyMatches = extractSessionSubtaskPlans(sid).filter(
    (candidate) => computeLegacySubtaskPlanCardKey(candidate, sid) === legacyKey
  );
  const mountedLegacyMatches = Array.from(
    mountedInlineCardsByLegacyKey.get(legacyKey.trim())?.values() ?? []
  );
  const planDir = loaded.directory || resolveInlineConvoyDirectory(sid);
  const allComparable: SubtaskPlanComparable[] = [
    loaded,
    parsed,
    ...sessionLegacyMatches,
    ...mountedLegacyMatches,
  ];
  const { directory: effectiveDir, plans: normalized } =
    await normalizeComparablePlansForRecovery(planDir, allComparable, sid);
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
    return null;
  }
  if (isConvoyPlanEvicted(loaded.id)) {
    clearBoundInlineConvoyPlanIfMatches(legacyKey, legacyID);
    return null;
  }
  const normLoaded = normalized[0];
  const normParsed = normalized[1];
  const normSessionMatches = normalized.slice(2, 2 + sessionLegacyMatches.length);
  const normMountedMatches = normalized.slice(2 + sessionLegacyMatches.length);

  if (hasContradictingExplicitSubtaskScope(normLoaded, normParsed, effectiveDir)) return null;

  const candidates = Math.max(normSessionMatches.length, normMountedMatches.length);
  if (candidates > 1) {
    if (!doesConvoyPlanMatchSubtaskPlan(normLoaded, normParsed, sid, effectiveDir)) return null;
    if (
      normSessionMatches.length > 1 &&
      normSessionMatches.filter((c) => doesConvoyPlanMatchSubtaskPlan(normLoaded, c, sid, effectiveDir))
        .length !== 1
    ) {
      return null;
    }
    if (
      normMountedMatches.length > 1 &&
      normMountedMatches.filter((c) => doesConvoyPlanMatchSubtaskPlan(normLoaded, c, sid, effectiveDir))
        .length !== 1
    ) {
      return null;
    }
  }
  return { plan: loaded, legacyKey };
}

/**
 * Single decision entry for turn-end inline convoy autoStart (used both by
 * background idle handlers and by mounted cards witnessing turn completion).
 * Reads only visible assistant body text (stripping leading `<think>` blocks),
 * honors per-card saved edits and autoReport preferences, pauses when directory
 * ownership is unconfirmed, and skips drafts currently open for editing.
 */
export function autoStartLiveTurnConvoyPlans(
  sessionID?: string | null,
  options?: { messageID?: string | null }
): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  if (isSessionDeleted(sid) || isSessionIDArchived(sid)) {
    pausedAutoStartSessions.delete(sid);
    clearSessionLiveStreamedMessages(sid);
    return;
  }
  if (isAnyPortalMode() || isSessionBusy(sid) || workspace.interruptedBySession[sid]) {
    return;
  }
  if (resolveParentSessionID(sid)) return;
  const targetMsgID = (options?.messageID || "").trim();
  const liveMsgIDs = targetMsgID
    ? isLiveStreamedAssistantMessage(sid, targetMsgID)
      ? [targetMsgID]
      : []
    : listLiveStreamedAssistantMessageIDs(sid);
  if (liveMsgIDs.length === 0) {
    pausedAutoStartSessions.delete(sid);
    return;
  }

  const dir = resolveInlineConvoyDirectory(sid);
  const turns = workspace.messagesBySession[sid] ?? [];
  let pausedAny = false;

  for (const msgID of liveMsgIDs) {
    if (!isLiveAssistantTurnCompletedNormally(sid, msgID)) {
      if (isLiveAssistantTurnSettledAbnormally(sid, msgID)) {
        consumeLiveStreamedAssistantMessage(sid, msgID);
      }
      continue;
    }
    if (!dir) {
      // Directory ownership is not yet confirmed: pause creation rather than
      // guessing the foreground project's rootDir.
      pausedAny = true;
      continue;
    }
    consumeLiveStreamedAssistantMessage(sid, msgID);
    const turn = turns.find((item) => item.info.id === msgID);
    if (!turn || turn.info.role !== "assistant") continue;
    for (const part of turn.parts) {
      if (part.type !== "text" || !part.text) continue;
      const baseScope = part.messageID ? `${part.messageID}:${part.id}` : part.id;
      const blocks = extractScopedSubtaskBlocksFromMarkdown(part.text, baseScope);
      for (const block of blocks) {
        const parsed = parseSubtaskPlanBlock(block.code);
        if (!parsed?.autoStart) continue;
        const key = computeSubtaskPlanCardKey(parsed, sid, block.blockScopeKey);
        const legacy = computeLegacySubtaskPlanCardKey(parsed, sid);
        if (
          !key ||
          isInlineSubtaskCardEditing(key) ||
          requiresManualConfirmForInlineCard(key, sid) ||
          getBoundInlineConvoyPlanID(key) ||
          hasLegacyInlineConvoyBinding(legacy) ||
          hasAutoStartedInlineKey(key) ||
          isInlineConvoyCreating(key)
        ) {
          continue;
        }
        const prepared = prepareInlineConvoyPlanRequest({
          parsed,
          cardKey: key,
          sessionID: sid,
          directory: dir,
        });
        if ("error" in prepared) {
          setInlineConvoyValidationError(key, prepared.error);
          continue;
        }
        clearInlineConvoyValidationError(key);
        if (hasTasksOutsideWorkspace(prepared.request.tasks, dir)) {
          // Pause autoStart when tasks target paths outside the active workspace
          // so the card can prompt the user to review or add the folder explicitly.
          continue;
        }
        rememberAutoStartedInlineKey(key);
        void startInlineConvoyPlan(key, prepared.request).catch(() => {});
      }
    }
  }

  if (pausedAny) {
    markPausedAutoStartSession(sid);
  } else if (!targetMsgID || listLiveStreamedAssistantMessageIDs(sid).length === 0) {
    pausedAutoStartSessions.delete(sid);
  }
}

registerSessionIndexListener((sessionIDs) => {
  if (pausedAutoStartSessions.size === 0 && !hasAnyLiveStreamedAssistantMessages()) {
    return;
  }
  for (const rawID of sessionIDs) {
    const sid = (rawID || "").trim();
    if (!sid) continue;
    const isPaused = pausedAutoStartSessions.has(sid);
    const hasLive = hasLiveStreamedAssistantMessagesForSession(sid);
    if (!isPaused && !hasLive) continue;
    if (isSessionIDArchived(sid) || isSessionDeleted(sid)) {
      pausedAutoStartSessions.delete(sid);
      clearSessionLiveStreamedMessages(sid);
      continue;
    }
    if (!isPaused) continue;
    if (!resolveInlineConvoyDirectory(sid)) continue;
    pausedAutoStartSessions.delete(sid);
    autoStartLiveTurnConvoyPlans(sid);
  }
});
