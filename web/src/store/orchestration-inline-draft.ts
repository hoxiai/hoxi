// web/src/store/orchestration-inline-draft.ts
// Per-card inline subtask draft state, editing flags, validation errors, and
// unified ConvoyPlanRequest preparation shared by manual Start and turn-end autoStart.
import { createSignal } from "solid-js";
import type { ConvoyPlanRequest } from "../services/orchestration-api";
import { resolveConvoyModelForSession, type ParsedSubtaskPlan } from "./orchestration";
import {
  buildConvoyTaskSpecs,
  type ConvoyTaskSpecsValidationError,
  type EditableConvoyTaskInput,
} from "./orchestration-scope";
import { canDelegateSubagentsInSession } from "./subagent-config";

const MAX_TRACKED_INLINE_DRAFTS = 200;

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

const editingInlineCardKeys = new Set<string>();
const inlineDraftByKey = new Map<string, InlineSubtaskCardDraft>();
const inlineValidationErrorByKey = new Map<string, ConvoyTaskSpecsValidationError>();
const [inlineDraftRev, setInlineDraftRev] = createSignal(0);

function setBoundedEntry<V>(map: Map<string, V>, key: string, value: V, limit: number): void {
  map.delete(key);
  map.set(key, value);
  while (map.size > limit) {
    const oldest = map.keys().next().value;
    if (oldest === undefined) break;
    map.delete(oldest);
  }
}

export function parsedSubtaskPlanToEditableTasks(
  plan: ParsedSubtaskPlan
): EditableConvoyTaskInput[] {
  return plan.tasks.map((item) => ({
    id: item.id,
    title: item.title ?? "",
    prompt: item.prompt,
    agent: item.agent ?? "",
    depends: (item.dependsOn ?? []).join(", "),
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

export function getInlineSubtaskCardDraft(
  cardKey: string,
  fallbackPlan?: ParsedSubtaskPlan | null
): InlineSubtaskCardDraft | null {
  void inlineDraftRev();
  const clean = cardKey.trim();
  if (clean) {
    const saved = inlineDraftByKey.get(clean);
    if (saved) return saved;
  }
  return fallbackPlan ? createInitialInlineSubtaskDraft(fallbackPlan) : null;
}

export function updateInlineSubtaskCardDraft(
  cardKey: string,
  fallbackPlan: ParsedSubtaskPlan,
  updater: (prev: InlineSubtaskCardDraft) => InlineSubtaskCardDraft
): void {
  const clean = cardKey.trim();
  if (!clean) return;
  const base = inlineDraftByKey.get(clean) ?? createInitialInlineSubtaskDraft(fallbackPlan);
  const next = updater(base);
  setBoundedEntry(inlineDraftByKey, clean, next, MAX_TRACKED_INLINE_DRAFTS);
  if (next.editing) {
    editingInlineCardKeys.add(clean);
  } else {
    editingInlineCardKeys.delete(clean);
  }
  setInlineDraftRev((v) => v + 1);
}

export function clearInlineSubtaskCardDraft(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  const removedDraft = inlineDraftByKey.delete(clean);
  const removedEditing = editingInlineCardKeys.delete(clean);
  const removedErr = inlineValidationErrorByKey.delete(clean);
  if (removedDraft || removedEditing || removedErr) {
    setInlineDraftRev((v) => v + 1);
  }
}

export function isInlineSubtaskCardEditing(cardKey: string): boolean {
  void inlineDraftRev();
  const clean = cardKey.trim();
  if (!clean) return false;
  const saved = inlineDraftByKey.get(clean);
  if (saved) return saved.editing;
  return editingInlineCardKeys.has(clean);
}

export function setInlineSubtaskCardEditing(cardKey: string, editing: boolean): void {
  const clean = cardKey.trim();
  if (!clean) return;
  if (editing) {
    editingInlineCardKeys.add(clean);
  } else {
    editingInlineCardKeys.delete(clean);
  }
  const saved = inlineDraftByKey.get(clean);
  if (saved && saved.editing !== editing) {
    setBoundedEntry(inlineDraftByKey, clean, { ...saved, editing }, MAX_TRACKED_INLINE_DRAFTS);
    setInlineDraftRev((v) => v + 1);
  }
}

export function getInlineConvoyValidationError(
  cardKey: string
): ConvoyTaskSpecsValidationError | null {
  void inlineDraftRev();
  const clean = cardKey.trim();
  return clean ? (inlineValidationErrorByKey.get(clean) ?? null) : null;
}

export function setInlineConvoyValidationError(
  cardKey: string,
  error: ConvoyTaskSpecsValidationError
): void {
  const clean = cardKey.trim();
  if (!clean) return;
  setBoundedEntry(inlineValidationErrorByKey, clean, error, MAX_TRACKED_INLINE_DRAFTS);
  setInlineDraftRev((v) => v + 1);
}

export function clearInlineConvoyValidationError(cardKey: string): void {
  const clean = cardKey.trim();
  if (!clean) return;
  if (inlineValidationErrorByKey.delete(clean)) {
    setInlineDraftRev((v) => v + 1);
  }
}

export function forgetSessionInlineConvoyDrafts(sessionID?: string | null): void {
  const sid = (sessionID || "").trim();
  if (!sid) return;
  const prefix = `${sid}::`;
  let changed = false;
  for (const key of Array.from(inlineDraftByKey.keys())) {
    if (key.startsWith(prefix)) {
      inlineDraftByKey.delete(key);
      changed = true;
    }
  }
  for (const key of Array.from(inlineValidationErrorByKey.keys())) {
    if (key.startsWith(prefix)) {
      inlineValidationErrorByKey.delete(key);
      changed = true;
    }
  }
  for (const key of Array.from(editingInlineCardKeys)) {
    if (key.startsWith(prefix)) {
      editingInlineCardKeys.delete(key);
      changed = true;
    }
  }
  if (changed) setInlineDraftRev((v) => v + 1);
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
  if (!draft.tasksEdited && parsed.validationError) {
    return { error: parsed.validationError };
  }
  const allowAgent = canDelegateSubagentsInSession(sid || null);
  const built = buildConvoyTaskSpecs(draft.tasks, { allowAgent });
  if ("error" in built) {
    return { error: built };
  }
  const selectedModel = resolveConvoyModelForSession(sid || null);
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
