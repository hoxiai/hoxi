// web/src/store/prompt-queue.ts
// Per-session queue of prompts typed while the agent is busy, plus dispatch
// bookkeeping. Pure state operations; sending is done by workspace-session-messages.
import { createSignal } from "solid-js";
import type { SkillSelection } from "../services/api";
import { sessionAIConfig } from "./session-ai";
import { isSessionDeleted } from "./session-query";
import {
  setWorkspace,
  workspace,
  type ComposerDraftEdit,
  type QueuedPromptAttachment,
  type QueuedPromptItem,
  type SelectedModel,
} from "./workspace-state";

export interface EditingQueuedPromptState {
  item: QueuedPromptItem;
  index: number;
  mountedInComposer?: boolean;
  switchedFromAnotherQueuedItem?: boolean;
}

export interface PreparedComposerSubmission {
  prompt: string;
  mode: "plan" | "build" | null;
}

export interface LiveQueuedEditDraft {
  text: string;
  mode?: PreparedComposerSubmission["mode"];
  attachments: QueuedPromptAttachment[];
  skillSelection?: SkillSelection;
  subagent?: string;
}

export interface StashedComposerDraft<TImage = any, TPaste = any, TContext = any, TFolder = any> {
  text: string;
  images: TImage[];
  pastes: TPaste[];
  contexts?: TContext[];
  folders?: TFolder[];
  skillSelection?: SkillSelection | null;
  subagent?: string | null;
}

type QueueDrain = { requested: boolean };
const drainingBySession = new Map<string, QueueDrain>();
const lastPromptDispatchAtBySession = new Map<string, number>();
const promptDispatchSeqBySession = new Map<string, number>();
const editingBySession = new Map<string, EditingQueuedPromptState>();
const [queueEditRevision, setQueueEditRevision] = createSignal(0);
const stashedDraftBySession = new Map<string, StashedComposerDraft>();
let liveDraftGetter: ((sessionID: string) => LiveQueuedEditDraft | null) | null = null;
let activeCancelHandler: ((sessionID: string) => boolean) | null = null;

function cloneQueuedPromptItem(item: QueuedPromptItem): QueuedPromptItem {
  return {
    id: item.id,
    sessionID: item.sessionID,
    text: item.text,
    createdAt: item.createdAt,
    ...(item.forward ? { forward: { ...item.forward } } : {}),
    agent: item.agent,
    ...(item.subagent ? { subagent: item.subagent } : {}),
    model: item.model ? { ...item.model } : undefined,
    effort: item.effort,
    ...(item.fastMode ? { fastMode: true } : {}),
    attachments: (item.attachments ?? []).map((a) => ({ ...a })),
    ...(item.skillSelection ? { skillSelection: { ...item.skillSelection } } : {}),
    ...(item.system ? { system: item.system } : {}),
  };
}

export function registerQueuedEditDraftGetter(
  getter: ((sessionID: string) => LiveQueuedEditDraft | null) | null
) {
  liveDraftGetter = getter;
}

// Optimistic turns of prompts that were already on screen as queued bubbles.
// They take the bubble's place, so replaying the new-message fade-in would
// make text the reader was looking at blink out and back in.
const MAX_SHOWN_QUEUED_TURNS = 64;
const shownQueuedTurnIDs = new Set<string>();

export function markQueuedTurnShown(turnID: string) {
  if (shownQueuedTurnIDs.size >= MAX_SHOWN_QUEUED_TURNS) {
    const oldest = shownQueuedTurnIDs.values().next().value;
    if (oldest !== undefined) shownQueuedTurnIDs.delete(oldest);
  }
  shownQueuedTurnIDs.add(turnID);
}

export function wasQueuedTurnShown(turnID: string): boolean {
  return shownQueuedTurnIDs.has(turnID);
}

export function markSessionPromptDispatched(sessionID: string) {
  lastPromptDispatchAtBySession.set(sessionID, Date.now());
  promptDispatchSeqBySession.set(sessionID, (promptDispatchSeqBySession.get(sessionID) ?? 0) + 1);
}

export function lastPromptDispatchedAt(sessionID: string): number {
  return lastPromptDispatchAtBySession.get(sessionID) || 0;
}

export function promptDispatchSeq(sessionID: string): number {
  return promptDispatchSeqBySession.get(sessionID) || 0;
}

export function enqueueSessionPrompt(
  sessionID: string,
  text: string,
  options?: {
    forward?: QueuedPromptItem["forward"];
    agent?: string;
    subagent?: string;
    model?: SelectedModel;
    effort?: QueuedPromptItem["effort"];
    fastMode?: boolean;
    attachments?: QueuedPromptAttachment[];
    skillSelection?: SkillSelection;
    system?: string;
  }
): QueuedPromptItem {
  const config = sessionAIConfig(sessionID);
  const model = options?.model || config.model;
  const fastMode = options?.fastMode ?? config.fastMode;
  const subagent = options?.subagent?.trim();
  const item: QueuedPromptItem = {
    id: `q_${Date.now()}_${Math.random().toString(36).slice(2, 7)}`,
    sessionID,
    text,
    createdAt: Date.now(),
    ...(options?.forward ? { forward: { ...options.forward } } : {}),
    agent: options?.agent || config.agent,
    ...(subagent ? { subagent } : {}),
    model: model ? { ...model } : undefined,
    effort: options?.effort ?? config.effort,
    ...(fastMode ? { fastMode: true } : {}),
    attachments: (options?.attachments ?? []).map((a) => ({ ...a })),
    ...(options?.skillSelection ? { skillSelection: { ...options.skillSelection } } : {}),
    ...(options?.system?.trim() ? { system: options.system.trim() } : {}),
  };
  const current = workspace.queuedPromptsBySession[sessionID] ?? [];
  setWorkspace("queuedPromptsBySession", sessionID, [...current, item]);
  return item;
}

export function removeQueuedPrompt(sessionID: string, itemID: string) {
  const current = workspace.queuedPromptsBySession[sessionID] ?? [];
  setWorkspace("queuedPromptsBySession", sessionID, current.filter((item) => item.id !== itemID));
}

export function hasEditingQueuedPrompt(sessionID?: string | null): boolean {
  queueEditRevision();
  return Boolean(sessionID && editingBySession.has(sessionID));
}

function setQueueEdit(sessionID: string, entry?: EditingQueuedPromptState): void {
  if (entry) editingBySession.set(sessionID, entry);
  else if (!editingBySession.delete(sessionID)) return;
  setQueueEditRevision((n) => n + 1);
}

export function getEditingQueuedPrompt(
  sessionID?: string | null
): EditingQueuedPromptState | undefined {
  return sessionID ? editingBySession.get(sessionID) : undefined;
}

export function isQueuedPromptDrainBlocked(sessionID: string): boolean {
  const entry = editingBySession.get(sessionID);
  return Boolean(entry && entry.index <= 0);
}

export function takeEditingQueuedPrompt(
  sessionID: string
): EditingQueuedPromptState | undefined {
  const entry = editingBySession.get(sessionID);
  if (entry) setQueueEdit(sessionID);
  return entry;
}

export function restoreEditingQueuedPrompt(
  sessionID: string,
  entry: EditingQueuedPromptState
) {
  if (!isSessionDeleted(sessionID)) {
    setQueueEdit(sessionID, entry);
  }
}

export function flushEditingQueuedPromptToQueue(
  sessionID: string,
  override?: LiveQueuedEditDraft | null
): QueuedPromptItem | null {
  const entry = editingBySession.get(sessionID);
  if (!entry) return null;
  setQueueEdit(sessionID);
  if (workspace.composerDraftEditBySession[sessionID]?.id === entry.item.id) {
    setWorkspace("composerDraftEditBySession", sessionID, undefined);
  }
  const live = entry.mountedInComposer
    ? (override !== undefined ? override : liveDraftGetter?.(sessionID) ?? null)
    : null;
  const nextText = live ? live.text.trim() : "";
  const nextAttachments = live ? live.attachments : [];
  const nextSkill = live ? live.skillSelection : undefined;
  const nextSubagent = live ? live.subagent?.trim() || undefined : undefined;
  const hasLiveContent =
    Boolean(live) &&
    (nextText.length > 0 || nextAttachments.length > 0 || Boolean(nextSkill));
  const base = cloneQueuedPromptItem(entry.item);
  const restored: QueuedPromptItem = hasLiveContent
    ? {
        ...base,
        text: live!.text,
        agent: live!.mode ?? base.agent,
        attachments: nextAttachments.map((a) => ({ ...a })),
        ...(nextSkill ? { skillSelection: { ...nextSkill } } : {}),
        ...(nextSubagent ? { subagent: nextSubagent } : {}),
      }
    : base;
  if (hasLiveContent && !nextSkill) {
    delete restored.skillSelection;
  }
  if (hasLiveContent && !nextSubagent) {
    delete restored.subagent;
  }
  restoreQueuedPromptAt(sessionID, restored, entry.index);
  return restored;
}

export function cancelEditingQueuedPrompt(sessionID: string): QueuedPromptItem | null {
  const entry = editingBySession.get(sessionID);
  if (!entry) return null;
  setQueueEdit(sessionID);
  if (workspace.composerDraftEditBySession[sessionID]?.id === entry.item.id) {
    setWorkspace("composerDraftEditBySession", sessionID, undefined);
  }
  const restored = cloneQueuedPromptItem(entry.item);
  restoreQueuedPromptAt(sessionID, restored, entry.index);
  return restored;
}

export function commitEditingQueuedPromptToQueue(
  sessionID: string,
  options: {
    text: string;
    agent?: string;
    subagent?: string;
    model?: SelectedModel;
    effort?: QueuedPromptItem["effort"];
    fastMode?: boolean;
    attachments?: QueuedPromptAttachment[];
    skillSelection?: SkillSelection;
    system?: string;
  }
): QueuedPromptItem | null {
  const entry = editingBySession.get(sessionID);
  if (!entry) return null;
  setQueueEdit(sessionID);
  const config = sessionAIConfig(sessionID);
  const model = options.model || entry.item.model || config.model;
  const fastMode = options.fastMode ?? entry.item.fastMode ?? config.fastMode;
  const sys = options.system?.trim() || entry.item.system?.trim();
  const subagent = options.subagent?.trim();
  const updated: QueuedPromptItem = {
    id: entry.item.id,
    sessionID,
    text: options.text,
    createdAt: entry.item.createdAt,
    agent: options.agent || entry.item.agent || config.agent,
    ...(subagent ? { subagent } : {}),
    model: model ? { ...model } : undefined,
    effort: options.effort ?? entry.item.effort ?? config.effort,
    ...(fastMode ? { fastMode: true } : {}),
    attachments: (options.attachments ?? []).map((a) => ({ ...a })),
    ...(options.skillSelection ? { skillSelection: { ...options.skillSelection } } : {}),
    ...(sys ? { system: sys } : {}),
  };
  restoreQueuedPromptAt(sessionID, updated, entry.index);
  return updated;
}

export function editQueuedPrompt(sessionID: string, itemID: string) {
  const prevEditing = editingBySession.get(sessionID);
  const wasMountedInComposer = Boolean(prevEditing?.mountedInComposer);
  if (prevEditing) {
    flushEditingQueuedPromptToQueue(sessionID);
  }
  const current = workspace.queuedPromptsBySession[sessionID] ?? [];
  const targetIdx = current.findIndex((item) => item.id === itemID);
  if (targetIdx < 0) return;
  const target = cloneQueuedPromptItem(current[targetIdx]);
  setQueueEdit(sessionID, {
    item: target,
    index: targetIdx,
    mountedInComposer: false,
    switchedFromAnotherQueuedItem: wasMountedInComposer,
  });
  removeQueuedPrompt(sessionID, itemID);
  setWorkspace("composerDraftEditBySession", sessionID, {
    id: target.id,
    text: target.text,
    attachments: target.attachments.map((a) => ({ ...a })),
    skillSelection: target.skillSelection ? { ...target.skillSelection } : undefined,
    ...(target.subagent ? { subagent: target.subagent } : {}),
    queuedEdit: true,
  });
}

export function beginComposerDraftEdit<TImage = any, TPaste = any, TContext = any, TFolder = any>(
  sessionID: string,
  draft: ComposerDraftEdit,
  currentComposer: StashedComposerDraft<TImage, TPaste, TContext, TFolder>
): { replaceComposer: boolean; priorDraftText: string } {
  consumeComposerDraftEdit(sessionID);
  if (draft.queuedEdit) {
    const editing = editingBySession.get(sessionID);
    const hasUnsentContent =
      currentComposer.text.trim().length > 0 ||
      currentComposer.images.length > 0 ||
      currentComposer.pastes.length > 0 ||
      (currentComposer.contexts?.length ?? 0) > 0 ||
      (currentComposer.folders?.length ?? 0) > 0 ||
      Boolean(currentComposer.skillSelection) ||
      Boolean(currentComposer.subagent);
    if (
      !editing?.switchedFromAnotherQueuedItem &&
      !stashedDraftBySession.has(sessionID) &&
      hasUnsentContent
    ) {
      stashedDraftBySession.set(sessionID, {
        text: currentComposer.text,
        images: [...currentComposer.images],
        pastes: [...currentComposer.pastes],
        ...(currentComposer.contexts?.length ? { contexts: [...currentComposer.contexts] } : {}),
        ...(currentComposer.folders?.length ? { folders: [...currentComposer.folders] } : {}),
        skillSelection: currentComposer.skillSelection
          ? { ...currentComposer.skillSelection }
          : null,
        subagent: currentComposer.subagent ?? null,
      });
    }
    if (editing) {
      editing.mountedInComposer = true;
      editing.switchedFromAnotherQueuedItem = false;
    }
    return { replaceComposer: true, priorDraftText: "" };
  }
  if (editingBySession.has(sessionID)) {
    flushEditingQueuedPromptToQueue(sessionID);
    const stashed = popStashedComposerDraft<TImage, TPaste, TContext, TFolder>(sessionID);
    return { replaceComposer: true, priorDraftText: stashed?.text ?? "" };
  }
  return { replaceComposer: false, priorDraftText: currentComposer.text };
}

export function popStashedComposerDraft<TImage = any, TPaste = any, TContext = any, TFolder = any>(
  sessionID?: string | null
): StashedComposerDraft<TImage, TPaste, TContext, TFolder> | undefined {
  if (!sessionID) return undefined;
  const stashed = stashedDraftBySession.get(sessionID);
  if (stashed) stashedDraftBySession.delete(sessionID);
  return stashed as StashedComposerDraft<TImage, TPaste, TContext, TFolder> | undefined;
}

export function pushStashedComposerDraft<TImage = any, TPaste = any, TContext = any, TFolder = any>(
  sessionID: string,
  draft: StashedComposerDraft<TImage, TPaste, TContext, TFolder>
) {
  stashedDraftBySession.set(sessionID, draft);
}

export function cancelQueuedEditInComposer(sessionID?: string | null): boolean {
  if (!sessionID || !editingBySession.has(sessionID)) return false;
  if (activeCancelHandler) return activeCancelHandler(sessionID);
  cancelEditingQueuedPrompt(sessionID);
  return true;
}

export interface ComposerQueuedEditBridgeParams<TImage = any, TPaste = any, TContext = any, TFolder = any> {
  sessionID: () => string | null;
  getText: () => string;
  setText: (text: string) => void;
  setCursorOffset: (offset: number) => void;
  getExpandedText: () => string | PreparedComposerSubmission;
  getPromptAttachments: () => QueuedPromptAttachment[];
  getImages: () => TImage[];
  replaceImages: (items: TImage[]) => void;
  restoreFromAttachments: (atts: QueuedPromptAttachment[]) => void;
  getPastes: () => TPaste[];
  replacePastes: (items: TPaste[]) => void;
  getContexts?: () => TContext[];
  replaceContexts?: (items: TContext[]) => void;
  getFolders?: () => TFolder[];
  replaceFolders?: (items: TFolder[]) => void;
  extractFoldersFromText?: (raw: string, append?: boolean) => string;
  extractContextsFromText?: (raw: string, append?: boolean) => string;
  getSelectedSkill: () => SkillSelection | null;
  selectSkill: (
    sessionID: string | null,
    skill: SkillSelection | null,
    directory?: string
  ) => void;
  getSelectedSubagent?: () => string | null;
  selectSubagent?: (
    sessionID: string | null,
    subagent: string | null,
    directory?: string
  ) => void;
  resetHistoryCursor: () => void;
  focusEnd: (len: number) => void;
  onDrain: (sessionID: string) => void;
}

export function bindComposerQueuedEditBridge<TImage = any, TPaste = any, TContext = any, TFolder = any>(
  params: ComposerQueuedEditBridgeParams<TImage, TPaste, TContext, TFolder>
) {
  const getter = (sid: string): LiveQueuedEditDraft | null => {
    if (sid !== params.sessionID()) return null;
    const expanded = params.getExpandedText();
    return {
      ...(typeof expanded === "string" ? { text: expanded } : { text: expanded.prompt, mode: expanded.mode }),
      attachments: params.getPromptAttachments(),
      skillSelection: params.getSelectedSkill() ?? undefined,
      subagent: params.getSelectedSubagent?.() ?? undefined,
    };
  };
  const applyInputs = (
    id: string | null,
    nextText: string,
    images: TImage[],
    pastes: TPaste[],
    contexts: TContext[],
    folders: TFolder[],
    skill: SkillSelection | null,
    subagent: string | null,
    directory?: string,
    focus = false
  ) => {
    params.resetHistoryCursor();
    params.setText(nextText);
    params.setCursorOffset(nextText.length);
    params.replacePastes(pastes);
    params.replaceImages(images);
    params.replaceContexts?.(contexts);
    params.replaceFolders?.(folders);
    params.selectSkill(id, skill, directory);
    params.selectSubagent?.(id, subagent, directory);
    if (focus) params.focusEnd(nextText.length);
  };
  const cancelHandler = (sid: string): boolean => {
    if (!editingBySession.has(sid)) return false;
    cancelEditingQueuedPrompt(sid);
    const stashed = popStashedComposerDraft<TImage, TPaste, TContext, TFolder>(sid);
    if (sid === params.sessionID()) {
      applyInputs(
        sid,
        stashed?.text ?? "",
        stashed?.images ?? [],
        stashed?.pastes ?? [],
        stashed?.contexts ?? [],
        stashed?.folders ?? [],
        stashed?.skillSelection ?? null,
        stashed?.subagent ?? null,
        undefined,
        true
      );
    }
    params.onDrain(sid);
    return true;
  };
  liveDraftGetter = getter;
  activeCancelHandler = cancelHandler;

  return {
    syncDraftEdit: () => {
      const id = params.sessionID();
      if (!id) return;
      const draft = workspace.composerDraftEditBySession[id];
      if (!draft) return;
      const { replaceComposer, priorDraftText } = beginComposerDraftEdit(id, draft, {
        text: params.getText(),
        images: params.getImages(),
        pastes: params.getPastes(),
        contexts: params.getContexts?.() ?? [],
        folders: params.getFolders?.() ?? [],
        skillSelection: params.getSelectedSkill(),
        subagent: params.getSelectedSubagent?.() ?? null,
      });
      params.resetHistoryCursor();
      if (replaceComposer) {
        params.replacePastes([]);
        params.replaceImages([]);
        params.replaceContexts?.([]);
        params.replaceFolders?.([]);
        params.selectSkill(id, draft.skillSelection ?? null);
        params.selectSubagent?.(id, draft.subagent ?? null);
      } else {
        if (draft.skillSelection) params.selectSkill(id, draft.skillSelection);
        if (draft.subagent) params.selectSubagent?.(id, draft.subagent);
      }
      const withoutFolders = params.extractFoldersFromText
        ? params.extractFoldersFromText(draft.text || "", !replaceComposer)
        : (draft.text || "");
      const cleanDraftText = params.extractContextsFromText
        ? params.extractContextsFromText(withoutFolders, !replaceComposer)
        : withoutFolders;
      const nextText =
        priorDraftText.trim() && cleanDraftText
          ? `${priorDraftText}\n${cleanDraftText}`
          : cleanDraftText || priorDraftText;
      params.setText(nextText);
      params.setCursorOffset(nextText.length);
      if (draft.attachments?.length) {
        params.restoreFromAttachments(draft.attachments);
      }
      params.focusEnd(nextText.length);
    },
    popStashedBeforeSend: (draftSessionID: string | null) =>
      draftSessionID && hasEditingQueuedPrompt(draftSessionID)
        ? popStashedComposerDraft<TImage, TPaste, TContext, TFolder>(draftSessionID)
        : undefined,
    applyAfterClear: (
      draftSessionID: string | null,
      directory: string,
      isCurrent: boolean,
      stashed?: StashedComposerDraft<TImage, TPaste, TContext, TFolder>
    ) => {
      if (isCurrent) {
        applyInputs(
          draftSessionID,
          stashed?.text ?? "",
          stashed?.images ?? [],
          stashed?.pastes ?? [],
          stashed?.contexts ?? [],
          stashed?.folders ?? [],
          stashed?.skillSelection ?? null,
          stashed?.subagent ?? null,
          directory,
          false
        );
      } else {
        params.selectSkill(draftSessionID, stashed?.skillSelection ?? null, directory);
        params.selectSubagent?.(draftSessionID, stashed?.subagent ?? null, directory);
      }
    },
    rollbackStashedOnError: (
      restoreID: string | null,
      isCurrent: boolean,
      stashed?: StashedComposerDraft<TImage, TPaste, TContext, TFolder>
    ) => {
      if (!stashed || !restoreID) return false;
      pushStashedComposerDraft(restoreID, stashed);
      if (isCurrent) {
        params.setText("");
        params.replacePastes([]);
        params.replaceImages([]);
        params.replaceContexts?.([]);
        params.replaceFolders?.([]);
      }
      params.selectSkill(restoreID, null);
      params.selectSubagent?.(restoreID, null);
      return true;
    },
    dispose: () => {
      if (liveDraftGetter === getter) liveDraftGetter = null;
      if (activeCancelHandler === cancelHandler) activeCancelHandler = null;
    },
  };
}

export function consumeComposerDraftEdit(sessionID: string) {
  setWorkspace("composerDraftEditBySession", sessionID, undefined);
}

export function restoreQueuedPromptAt(sessionID: string, item: QueuedPromptItem, index: number) {
  if (isSessionDeleted(sessionID)) return;
  const current = workspace.queuedPromptsBySession[sessionID] ?? [];
  if (current.some((existing) => existing.id === item.id)) return;
  const next = current.slice();
  const clamped = Math.max(0, Math.min(index, next.length));
  next.splice(clamped, 0, item);
  setWorkspace("queuedPromptsBySession", sessionID, next);
}

/** Coalesce idle notifications while the previous prompt's receipt is in flight. */
export function beginQueueDrain(sessionID: string): QueueDrain | undefined {
  const active = drainingBySession.get(sessionID);
  if (active) {
    active.requested = true;
    return undefined;
  }
  const drain = { requested: false };
  drainingBySession.set(sessionID, drain);
  return drain;
}

export function endQueueDrain(sessionID: string, drain: QueueDrain): boolean {
  if (drainingBySession.get(sessionID) !== drain) return false;
  drainingBySession.delete(sessionID);
  return drain.requested;
}

export function forgetPromptQueueState(sessionIDs: string[]): void {
  for (const id of sessionIDs) {
    drainingBySession.delete(id);
    lastPromptDispatchAtBySession.delete(id);
    promptDispatchSeqBySession.delete(id);
    setQueueEdit(id);
    stashedDraftBySession.delete(id);
  }
}
