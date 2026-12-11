// web/src/store/orchestration-inline-draft.ts
// Per-card inline subtask draft state, editing flags, validation errors, and
// unified ConvoyPlanRequest preparation shared by manual Start and turn-end autoStart.
import { createSignal } from "solid-js";
import type { ConvoyPlanRequest } from "../services/orchestration-api";
import { resolveConvoyModelForSession } from "./orchestration";
import type { ParsedSubtaskPlan } from "./orchestration-parser";
import {
  buildConvoyTaskSpecs,
  type ConvoyTaskSpecsValidationError,
  type EditableConvoyTaskInput,
} from "./orchestration-scope";
import { isLiveStreamedAssistantMessage } from "./session-query";
import { canDelegateSubagentsInSession } from "./subagent-config";

const MAX_TRACKED_INLINE_DRAFTS = 200;
const MAX_TRACKED_MANUAL_CONFIRM_KEYS = 512;
const MAX_TRACKED_EVICTED_TURNS = 256;

export interface InlineSubtaskCardDraft {
  autoReport: boolean;
  editing: boolean;
  tasksEdited: boolean;
  title: string;
  concurrency: number;
  tasks: EditableConvoyTaskInput[];
}

export type PrepareInlineConvoyRequestResult =
  | { request: ConvoyPlanRequest }
  | { error: ConvoyTaskSpecsValidationError };

const inlineDraftByKey = new Map<string, InlineSubtaskCardDraft>();
const inlineValidationErrorByKey = new Map<string, ConvoyTaskSpecsValidationError>();
const manualConfirmRequiredKeys = new Set<string>();
const evictedLiveDraftTurns = new Set<string>();

function setBoundedEntry<V>(map: Map<string, V>, key: string, value: V, limit: number): void {
  map.delete(key);
  map.set(key, value);
  while (map.size > limit) {
    const oldest = map.keys().next().value;
    if (oldest === undefined) break;
    map.delete(oldest);
  }
}

function parseCardKeySessionAndMessage(cardKey: string): { sid: string; msgID: string } | null {
  const firstSep = cardKey.indexOf("::");
  if (firstSep <= 0) return null;
  const sid = cardKey.slice(0, firstSep);
  const secondSep = cardKey.indexOf("::", firstSep + 2);
  if (secondSep <= firstSep + 2) return null;
  const blockScope = cardKey.slice(firstSep + 2, secondSep);
  const colonIdx = blockScope.indexOf(":");
  if (colonIdx <= 0) return null;
  return { sid, msgID: blockScope.slice(0, colonIdx) };
}

function isLivePendingInlineDraftKey(cardKey: string): boolean {
  const parsed = parseCardKeySessionAndMessage(cardKey);
  if (!parsed) return false;
  return isLiveStreamedAssistantMessage(parsed.sid, parsed.msgID);
}

function formatEvictedTurnKey(sid: string, msgID: string): string {
  return `${sid}\0${msgID}`;
}

function isTurnInEvictedLiveDrafts(cardKey: string, sessionID?: string | null): boolean {
  const parsed = parseCardKeySessionAndMessage(cardKey);
  if (!parsed) return false;
  const sid = (sessionID || "").trim() || parsed.sid;
  return Boolean(sid && evictedLiveDraftTurns.has(formatEvictedTurnKey(sid, parsed.msgID)));
}

function pruneNonLiveEvictionRecords(): void {
  for (const key of Array.from(manualConfirmRequiredKeys)) {
    if (!isLivePendingInlineDraftKey(key)) {
      manualConfirmRequiredKeys.delete(key);
    }
  }
  for (const turnKey of Array.from(evictedLiveDraftTurns)) {
    const sep = turnKey.indexOf("\0");
    if (sep <= 0 || !isLiveStreamedAssistantMessage(turnKey.slice(0, sep), turnKey.slice(sep + 1))) {
      evictedLiveDraftTurns.delete(turnKey);
    }
  }
}

function rememberEvictedLiveDraft(victimKey: string): void {
  manualConfirmRequiredKeys.delete(victimKey);
  manualConfirmRequiredKeys.add(victimKey);
  if (manualConfirmRequiredKeys.size > MAX_TRACKED_MANUAL_CONFIRM_KEYS) {
    pruneNonLiveEvictionRecords();
  }
  while (manualConfirmRequiredKeys.size > MAX_TRACKED_MANUAL_CONFIRM_KEYS) {
    let oldest: string | undefined;
    for (const candidate of manualConfirmRequiredKeys) {
      if (candidate !== victimKey) {
        oldest = candidate;
        break;
      }
    }
    if (oldest === undefined) break;
    manualConfirmRequiredKeys.delete(oldest);
    const parsed = parseCardKeySessionAndMessage(oldest);
    if (parsed?.sid && parsed?.msgID && isLiveStreamedAssistantMessage(parsed.sid, parsed.msgID)) {
      const turnKey = formatEvictedTurnKey(parsed.sid, parsed.msgID);
      evictedLiveDraftTurns.delete(turnKey);
      evictedLiveDraftTurns.add(turnKey);
      while (evictedLiveDraftTurns.size > MAX_TRACKED_EVICTED_TURNS) {
        const oldestTurn = evictedLiveDraftTurns.values().next().value;
        if (oldestTurn === undefined) break;
        evictedLiveDraftTurns.delete(oldestTurn);
      }
    }
  }
}

function setBoundedDraftEntry(key: string, value: InlineSubtaskCardDraft): void {
  inlineDraftByKey.delete(key);
  inlineDraftByKey.set(key, value);
  while (inlineDraftByKey.size > MAX_TRACKED_INLINE_DRAFTS) {
    // Prefer evicting historical / non-live drafts so pending live autoStart
    // cards retain user choices (autoMerge=false, edits, open editing).
    let victim: string | undefined;
    for (const candidate of inlineDraftByKey.keys()) {
      if (candidate === key) continue;
      if (!isLivePendingInlineDraftKey(candidate)) {
        victim = candidate;
        break;
      }
    }
    if (victim === undefined) {
      // Every tracked draft belongs to a live turn: evict the oldest other
      // live draft and downgrade it to manual confirmation rather than silently
      // falling back to default autoMerge=true / unedited tasks.
      for (const candidate of inlineDraftByKey.keys()) {
        if (candidate !== key) {
          victim = candidate;
          break;
        }
      }
      if (victim === undefined) break;
      rememberEvictedLiveDraft(victim);
    }
    inlineDraftByKey.delete(victim);
    inlineValidationErrorByKey.delete(victim);
    bumpDraftKeySignal(victim);
  }
}

export function requiresManualConfirmForInlineCard(
  cardKey: string,
  sessionID?: string | null
): boolean {
  const clean = cardKey.trim();
  if (!clean) return false;
  if (manualConfirmRequiredKeys.has(clean)) return true;
  if (inlineDraftByKey.has(clean)) return false;
  return isTurnInEvictedLiveDrafts(clean, sessionID);
}

export function clearManualConfirmForInlineCard(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  manualConfirmRequiredKeys.delete(clean);
}

export function parsedSubtaskPlanToEditableTasks(
  plan: ParsedSubtaskPlan
): EditableConvoyTaskInput[] {
  const invalidDepIndices = new Set(plan.invalidDependencyTaskIndices ?? []);
  const dupRawByIdx = plan.duplicateRawIDByIndex ?? {};
  return plan.tasks.map((item, idx) => ({
    id: item.id,
    title: item.title ?? "",
    prompt: item.prompt,
    agent: item.agent ?? "",
    depends: (item.dependsOn ?? []).join(", "),
    ...(invalidDepIndices.has(idx) ? { dependsInvalid: true } : {}),
    ...(dupRawByIdx[idx] ? { duplicateRawID: dupRawByIdx[idx] } : {}),
    directory: item.directory ?? "",
    targetPaths: [...(item.targetPaths ?? [])],
    targetPathsDirty: false,
  }));
}

export function createInitialInlineSubtaskDraft(
  plan: ParsedSubtaskPlan
): InlineSubtaskCardDraft {
  return {
    autoReport: true,
    editing: false,
    tasksEdited: false,
    title: plan.title,
    concurrency: plan.concurrency,
    tasks: parsedSubtaskPlanToEditableTasks(plan),
  };
}

export function findUnresolvedInlineDraftParseError(
  draft: InlineSubtaskCardDraft | null,
  parsed: ParsedSubtaskPlan | null | undefined
): ConvoyTaskSpecsValidationError | null {
  if (!draft) return parsed?.validationError ?? null;
  const dupCounts = new Map<string, number>();
  for (const item of draft.tasks) {
    if (item.duplicateRawID) {
      dupCounts.set(item.duplicateRawID, (dupCounts.get(item.duplicateRawID) ?? 0) + 1);
    }
  }
  for (const item of draft.tasks) {
    if (item.duplicateRawID && (dupCounts.get(item.duplicateRawID) ?? 0) > 1) {
      return { error: "duplicate-task-id", taskID: item.duplicateRawID };
    }
  }
  for (const item of draft.tasks) {
    if (item.dependsInvalid) {
      return { error: "invalid-dependencies", taskID: item.id.trim() || item.id };
    }
  }
  return !draft.tasksEdited ? (parsed?.validationError ?? null) : null;
}

const initialDraftByParsedPlan = new WeakMap<ParsedSubtaskPlan, InlineSubtaskCardDraft>();
const INLINE_DRAFT_SIGNAL_BUCKETS = 64;
const inlineDraftBucketSignals = Array.from(
  { length: INLINE_DRAFT_SIGNAL_BUCKETS },
  () => createSignal(0)
);

function draftBucketForKey(clean: string): number {
  let h = 2166136261;
  for (let i = 0; i < clean.length; i++) {
    h ^= clean.charCodeAt(i);
    h = Math.imul(h, 16777619);
  }
  return (h >>> 0) % INLINE_DRAFT_SIGNAL_BUCKETS;
}

function trackDraftKeySignal(clean: string): void {
  inlineDraftBucketSignals[draftBucketForKey(clean)]![0]();
}

function bumpDraftKeySignal(clean: string): void {
  inlineDraftBucketSignals[draftBucketForKey(clean)]![1]((v) => v + 1);
}

function getCachedInitialInlineSubtaskDraft(parsed: ParsedSubtaskPlan): InlineSubtaskCardDraft {
  let cached = initialDraftByParsedPlan.get(parsed);
  if (!cached) {
    cached = createInitialInlineSubtaskDraft(parsed);
    initialDraftByParsedPlan.set(parsed, cached);
  }
  return cached;
}

export function getInlineSubtaskCardDraft(
  cardKey: string,
  fallbackPlan?: ParsedSubtaskPlan | null
): InlineSubtaskCardDraft | null {
  const clean = cardKey.trim();
  if (clean) {
    trackDraftKeySignal(clean);
    const saved = inlineDraftByKey.get(clean);
    if (saved) return saved;
  }
  return fallbackPlan ? getCachedInitialInlineSubtaskDraft(fallbackPlan) : null;
}

export function updateInlineSubtaskCardDraft(
  cardKey: string,
  fallbackPlan: ParsedSubtaskPlan,
  updater: (prev: InlineSubtaskCardDraft) => InlineSubtaskCardDraft
): void {
  const clean = cardKey.trim();
  if (!clean) return;
  const existing = inlineDraftByKey.get(clean);
  if (!existing && isTurnInEvictedLiveDrafts(clean)) {
    // Re-opening a draft from a turn that overflowed manualConfirmRequiredKeys
    // must keep manual confirmation pinned so Edit -> Done cannot bypass it.
    manualConfirmRequiredKeys.delete(clean);
    manualConfirmRequiredKeys.add(clean);
  }
  const base = existing ?? createInitialInlineSubtaskDraft(fallbackPlan);
  const next = updater(base);
  setBoundedDraftEntry(clean, next);
  bumpDraftKeySignal(clean);
}

export function clearInlineSubtaskCardDraft(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  const removedDraft = inlineDraftByKey.delete(clean);
  const removedErr = inlineValidationErrorByKey.delete(clean);
  manualConfirmRequiredKeys.delete(clean);
  if (removedDraft || removedErr) {
    bumpDraftKeySignal(clean);
  }
}

export function isInlineSubtaskCardEditing(cardKey: string): boolean {
  const clean = cardKey.trim();
  if (!clean) return false;
  trackDraftKeySignal(clean);
  return Boolean(inlineDraftByKey.get(clean)?.editing);
}

export function getInlineConvoyValidationError(
  cardKey: string
): ConvoyTaskSpecsValidationError | null {
  const clean = cardKey.trim();
  if (!clean) return null;
  trackDraftKeySignal(clean);
  return inlineValidationErrorByKey.get(clean) ?? null;
}

export function setInlineConvoyValidationError(
  cardKey: string,
  error: ConvoyTaskSpecsValidationError
): void {
  const clean = cardKey.trim();
  if (!clean) return;
  setBoundedEntry(inlineValidationErrorByKey, clean, error, MAX_TRACKED_INLINE_DRAFTS);
  bumpDraftKeySignal(clean);
}

export function clearInlineConvoyValidationError(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  if (inlineValidationErrorByKey.delete(clean)) {
    bumpDraftKeySignal(clean);
  }
}

export function forgetSessionInlineConvoyDrafts(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  const prefix = `${sid}::`;
  const touchedKeys = new Set<string>();
  for (const key of Array.from(inlineDraftByKey.keys())) {
    if (key.startsWith(prefix)) {
      inlineDraftByKey.delete(key);
      touchedKeys.add(key);
    }
  }
  for (const key of Array.from(inlineValidationErrorByKey.keys())) {
    if (key.startsWith(prefix)) {
      inlineValidationErrorByKey.delete(key);
      touchedKeys.add(key);
    }
  }
  for (const key of Array.from(manualConfirmRequiredKeys)) {
    if (key.startsWith(prefix)) {
      manualConfirmRequiredKeys.delete(key);
    }
  }
  const turnPrefix = `${sid}\0`;
  for (const turnKey of Array.from(evictedLiveDraftTurns)) {
    if (turnKey.startsWith(turnPrefix)) {
      evictedLiveDraftTurns.delete(turnKey);
    }
  }
  for (const key of touchedKeys) {
    bumpDraftKeySignal(key);
  }
}

/**
 * Unified request builder shared by manual card starts and turn-end autoStart
 * so user edits, validation checks, and autoMerge/autoFinalize preferences are
 * always evaluated identically from the per-card draft store.
 */
export function prepareInlineConvoyPlanRequest(params: {
  parsed: ParsedSubtaskPlan;
  cardKey: string;
  sessionID?: string | null;
  directory: string;
}): PrepareInlineConvoyRequestResult {
  const { parsed, cardKey, sessionID, directory } = params;
  const sid = (sessionID || "").trim();
  const draft =
    getInlineSubtaskCardDraft(cardKey, parsed) ?? createInitialInlineSubtaskDraft(parsed);
  const unresolvedParseErr = findUnresolvedInlineDraftParseError(draft, parsed);
  if (unresolvedParseErr) {
    return { error: unresolvedParseErr };
  }
  const selectedModel = resolveConvoyModelForSession(sid || null);
  const modelOverride =
    selectedModel.providerID && selectedModel.model
      ? { providerID: selectedModel.providerID, modelID: selectedModel.model }
      : null;
  const allowAgent = canDelegateSubagentsInSession(sid || null, modelOverride);
  const built = buildConvoyTaskSpecs(draft.tasks, { allowAgent });
  if ("error" in built) {
    return { error: built };
  }
  const title = draft.title.trim();
  return {
    request: {
      directory: directory.trim(),
      ...(sid
        ? {
            parentSessionID: sid,
            autoFinalize: draft.autoReport,
            autoMerge: draft.autoReport,
          }
        : {}),
      ...(title ? { title } : {}),
      mode: "build",
      ...selectedModel,
      concurrency: draft.concurrency,
      tasks: built.specs,
    },
  };
}
