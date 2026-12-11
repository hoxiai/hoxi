// web/src/store/orchestration-inline.ts
// Inline subtask plan card bindings, per-card single-flight creation,
// legacy recovery, and turn-end auto-start orchestration.
import { createSignal } from "solid-js";
import { errorMessageOf, httpErrorStatus } from "../services/http";
import type { ConvoyPlan, ConvoyPlanRequest } from "../services/orchestration-api";
import { isAnyPortalMode } from "./intake-portal";
import {
  createConvoyPlan,
  fetchConvoyPlan,
  getCachedConvoyPlan,
  isSubtaskPlanCodeBlockLang,
  parseSubtaskPlanBlock,
  recordSessionConvoyPlan,
  resolveConvoyModelForSession,
  type ParsedSubtaskPlan,
} from "./orchestration";
import {
  computeLegacySubtaskPlanCardKey,
  computeSubtaskPlanCardKey,
  doesConvoyPlanMatchSubtaskPlan,
  hasContradictingExplicitSubtaskScope,
  normalizeComparablePlansForRecovery,
  validateConvoyTaskSpecs,
  type SubtaskPlanComparable,
} from "./orchestration-scope";
import { hasOlderSessionHistory } from "./session-history";
import {
  consumeLiveStreamedAssistantMessage,
  isLiveAssistantTurnCompletedNormally,
  isLiveAssistantTurnSettledAbnormally,
  isSessionBusy,
  listLiveStreamedAssistantMessageIDs,
  sessionDirectory,
} from "./session-query";
import { canDelegateSubagentsInSession } from "./subagent-config";
import { resolveParentSessionID } from "./subagent-sessions";
import { readStorageRecord, workspace, writeStorageJSON } from "./workspace-state";

const INLINE_CONVOY_STORAGE_KEY = "hoxi.inlineConvoyByKey";
const MAX_STORED_INLINE_CONVOYS = 100;
const MAX_TRACKED_INLINE_KEYS = 200;

export interface ExtractedScopedSubtaskBlock {
  code: string;
  blockScopeKey: string;
}

export type SubtaskMarkdownBlockExtractor = (
  text: string,
  baseScopeKey: string
) => ExtractedScopedSubtaskBlock[];

let markdownBlockExtractor: SubtaskMarkdownBlockExtractor | null = null;

export function registerSubtaskMarkdownBlockExtractor(fn: SubtaskMarkdownBlockExtractor): void {
  markdownBlockExtractor = fn;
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

function saveStoredInlineConvoyMap(map: Record<string, string>): void {
  const entries = Object.entries(map);
  const trimmed =
    entries.length > MAX_STORED_INLINE_CONVOYS
      ? Object.fromEntries(entries.slice(entries.length - MAX_STORED_INLINE_CONVOYS))
      : map;
  writeStorageJSON(INLINE_CONVOY_STORAGE_KEY, trimmed);
}

const [inlineConvoyByKey, setInlineConvoyByKey] = createSignal<Record<string, string>>(
  loadStoredInlineConvoyMap()
);
const mountedInlineCardsByLegacyKey = new Map<string, Map<string, ParsedSubtaskPlan>>();
const editingInlineCardKeys = new Set<string>();
const autoStartedInlineKeys = new Set<string>();

interface InFlightInlineCreate {
  token: number;
  promise: Promise<ConvoyPlan>;
}

let inlineBindingTokenSeq = 0;
const latestInlineBindingTokenByKey = new Map<string, number>();
const inFlightInlineCreates = new Map<string, InFlightInlineCreate>();
const inlineCreateErrorByKey = new Map<string, string>();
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

export function setInlineSubtaskCardEditing(cardKey: string, editing: boolean): void {
  const clean = cardKey.trim();
  if (!clean) return;
  if (editing) {
    editingInlineCardKeys.add(clean);
  } else {
    editingInlineCardKeys.delete(clean);
  }
}

export function isInlineConvoyCreating(cardKey: string): boolean {
  void inlineCreateRev();
  const clean = cardKey.trim();
  return Boolean(clean && inFlightInlineCreates.has(clean));
}

export function getInlineConvoyCreateError(cardKey: string): string | null {
  void inlineCreateRev();
  const clean = cardKey.trim();
  return clean ? (inlineCreateErrorByKey.get(clean) ?? null) : null;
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
    editingInlineCardKeys.delete(cleanCard);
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
    saveStoredInlineConvoyMap(next);
    return next;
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
  inlineCreateErrorByKey.delete(cleanKey);
  setInlineConvoyByKey((prev) => {
    if (!(cleanKey in prev)) return prev;
    const next = { ...prev };
    delete next[cleanKey];
    saveStoredInlineConvoyMap(next);
    return next;
  });
  setInlineCreateRev((v) => v + 1);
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
      if (cleanKey) {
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
      if (request.parentSessionID) {
        recordSessionConvoyPlan(request.parentSessionID, created);
      }
      return created;
    })
    .catch((err) => {
      if (cleanKey && latestInlineBindingTokenByKey.get(cleanKey) === token) {
        setBoundedMapEntry(
          inlineCreateErrorByKey,
          cleanKey,
          errorMessageOf(err, "Error"),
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
    inFlightInlineCreates.set(cleanKey, { token, promise });
    setInlineCreateRev((v) => v + 1);
  }
  return promise;
}

function extractSubtaskPlansFromMarkdown(text: string): ParsedSubtaskPlan[] {
  if (
    !text ||
    (!text.includes("hoxi-subtasks") &&
      !text.includes("hoxi-convoy") &&
      !text.includes("subtasks-plan"))
  ) {
    return [];
  }
  const out: ParsedSubtaskPlan[] = [];
  const fenceRe = /(?:^|\n)([`~]{3,})([^\n]*)\n([\s\S]*?)\n\1(?=\n|$)/g;
  for (const match of text.matchAll(fenceRe)) {
    const lang = (match[2] || "").trim().split(/\s+/)[0];
    if (!isSubtaskPlanCodeBlockLang(lang)) continue;
    const parsed = parseSubtaskPlanBlock(match[3] || "");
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
      if (httpErrorStatus(err) === 404) return null;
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
    if (httpErrorStatus(err) === 404) return null;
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
  const planDir = loaded.directory || (sid ? sessionDirectory(sid) : "") || workspace.rootDir || "";
  const allComparable: SubtaskPlanComparable[] = [
    loaded,
    parsed,
    ...sessionLegacyMatches,
    ...mountedLegacyMatches,
  ];
  const { directory: effectiveDir, plans: normalized } =
    await normalizeComparablePlansForRecovery(planDir, allComparable);
  if (sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])) {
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
 * Evaluates live-streamed assistant turns right when their session settles to idle.
 * Normal terminal completions launch valid autoStart plans once and retire the turn's
 * live-streamed flag; abnormal completions or superseded turns retire without launching.
 */
export function autoStartLiveTurnConvoyPlans(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid || isAnyPortalMode() || isSessionBusy(sid) || workspace.interruptedBySession[sid]) {
    return;
  }
  if (resolveParentSessionID(sid)) return;
  const liveMsgIDs = listLiveStreamedAssistantMessageIDs(sid);
  if (liveMsgIDs.length === 0) return;

  const dir = ((sid ? sessionDirectory(sid) : "") || workspace.rootDir || "").trim();
  const turns = workspace.messagesBySession[sid] ?? [];
  const allowAgent = canDelegateSubagentsInSession(sid);
  const selectedModel = resolveConvoyModelForSession(sid);
  const extractor = markdownBlockExtractor;

  for (const msgID of liveMsgIDs) {
    if (!isLiveAssistantTurnCompletedNormally(sid, msgID)) {
      if (isLiveAssistantTurnSettledAbnormally(sid, msgID)) {
        consumeLiveStreamedAssistantMessage(sid, msgID);
      }
      continue;
    }
    consumeLiveStreamedAssistantMessage(sid, msgID);
    if (!dir || !extractor) continue;
    const turn = turns.find((item) => item.info.id === msgID);
    if (!turn || turn.info.role !== "assistant") continue;
    for (const part of turn.parts) {
      if (part.type !== "text" || !part.text) continue;
      if (
        !part.text.includes("hoxi-subtasks") &&
        !part.text.includes("hoxi-convoy") &&
        !part.text.includes("subtasks-plan")
      ) {
        continue;
      }
      const baseScope = part.messageID ? `${part.messageID}:${part.id}` : part.id;
      const blocks = extractor(part.text, baseScope);
      for (const block of blocks) {
        const parsed = parseSubtaskPlanBlock(block.code);
        if (!parsed?.autoStart || parsed.validationError || parsed.tasks.length === 0) continue;
        const specs = parsed.tasks.map((task) => {
          const { agent, ...rest } = task;
          return allowAgent && agent ? { ...rest, agent } : rest;
        });
        if (validateConvoyTaskSpecs(specs)) continue;
        const key = computeSubtaskPlanCardKey(parsed, sid, block.blockScopeKey);
        const legacy = computeLegacySubtaskPlanCardKey(parsed, sid);
        if (
          !key ||
          editingInlineCardKeys.has(key) ||
          getBoundInlineConvoyPlanID(key) ||
          hasLegacyInlineConvoyBinding(legacy) ||
          hasAutoStartedInlineKey(key) ||
          isInlineConvoyCreating(key)
        ) {
          continue;
        }
        rememberAutoStartedInlineKey(key);
        void startInlineConvoyPlan(key, {
          directory: dir,
          parentSessionID: sid,
          autoFinalize: true,
          autoMerge: true,
          ...(parsed.title ? { title: parsed.title } : {}),
          mode: "build",
          ...selectedModel,
          concurrency: parsed.concurrency,
          tasks: specs,
        }).catch(() => {});
      }
    }
  }
}
