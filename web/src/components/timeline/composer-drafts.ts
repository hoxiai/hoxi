// web/src/components/timeline/composer-drafts.ts
import { type Accessor, createComputed, createEffect, createSignal, onCleanup, type Setter, untrack } from "solid-js";
import type { PromptAttachment } from "../../services/api";
import {
  drainNextQueuedPrompt,
  flushPendingDelegationComposerFill,
  flushEditingQueuedPromptToQueue,
  getComposerSkill,
  getComposerSubagent,
  hasEditingQueuedPrompt,
  migrateRootlessComposerSubagent,
  normalizeFolderPath,
  parseHoxiContextPrompt,
  popStashedComposerDraft,
  prepareComposerSubmission,
  selectComposerSkill,
  selectComposerSubagent,
  serializeContextEnvelopes,
  workspace,
  type ComposerContextAttachment,
  type ContextEnvelope,
  type DroppedFolderItem,
} from "../../store/workspace";

export type { DroppedFolderItem };

// Run only after restoring the destination draft. Forwarded quotes are chips,
// not editable instructions or live @mentions inside the destination text.
export function bindDelegationResult(
  enabled: Accessor<boolean>,
  setText: Setter<string>,
  setCursorOffset: Setter<number>,
  focusEnd: (length: number) => void,
  addContext: (envelope: ContextEnvelope) => void
) {
  createEffect(() => {
    if (!enabled() || hasEditingQueuedPrompt(workspace.activeSessionID)) return;
    flushPendingDelegationComposerFill((result, context) => {
      if (context) addContext(context);
      const next = setText((draft) => draft && result ? `${draft}\n\n${result}` : draft || result);
      setCursorOffset(next.length);
      focusEnd(next.length);
    });
  });
}

export type AttachmentKind =
  | "image"
  | "pdf"
  | "audio"
  | "video"
  | "spreadsheet"
  | "document"
  | "text";

export interface ImageItem {
  id: string;
  filename: string;
  mime: string;
  dataUrl: string;
  previewUrl?: string;
  size?: number;
  kind?: AttachmentKind;
}

export interface CollapsedPasteItem {
  id: string;
  lines: number;
  chars: number;
  preview: string;
  content: string;
}

export interface SessionComposerDraft {
  text: string;
  images: ImageItem[];
  pastes: CollapsedPasteItem[];
  contexts?: ComposerContextAttachment[];
  folders?: DroppedFolderItem[];
  notice?: string | null;
}

let contextAttachmentSeq = 0;

export function createContextAttachment(envelope: ContextEnvelope): ComposerContextAttachment {
  return {
    id: `ctx_${Date.now()}_${++contextAttachmentSeq}_${Math.random().toString(36).slice(2, 6)}`,
    ...(envelope.source ? { source: { ...envelope.source } } : {}),
    items: envelope.items.map((item) => ({
      ...item,
      ...(item.ref ? { ref: { ...item.ref, ...(item.ref.resolve ? { resolve: { ...item.ref.resolve } } : {}) } } : {}),
    })),
  };
}

export function createContextAttachments() {
  const [contexts, setContexts] = createSignal<ComposerContextAttachment[]>([]);

  const addContexts = (envelopes: ContextEnvelope[], append = true) => {
    const valid = envelopes.filter((env) => env && Array.isArray(env.items) && env.items.length > 0);
    if (valid.length === 0) return;
    const created = valid.map(createContextAttachment);
    setContexts((prev) => (append ? [...prev, ...created] : created));
  };

  const addContext = (envelope: ContextEnvelope, append = true) => {
    addContexts([envelope], append);
  };

  const removeContext = (id: string) => {
    setContexts((prev) => prev.filter((c) => c.id !== id));
  };

  const removeContextItem = (attachmentId: string, itemIndex: number) => {
    setContexts((prev) =>
      prev
        .map((att) =>
          att.id === attachmentId
            ? { ...att, items: att.items.filter((_, idx) => idx !== itemIndex) }
            : att
        )
        .filter((att) => att.items.length > 0)
    );
  };

  const clearContexts = () => setContexts([]);
  const replaceContexts = (items: ComposerContextAttachment[]) => setContexts(items);

  const serializeIntoPrompt = (typedText: string): string => {
    const list = contexts();
    if (list.length === 0) return typedText.trim();
    const envelopes: ContextEnvelope[] = list.map((att) => ({
      version: 1,
      ...(att.source ? { source: att.source } : {}),
      items: att.items,
    }));
    return serializeContextEnvelopes(envelopes, typedText);
  };

  const extractFromPromptText = (rawText: string, append = false): string => {
    const parsed = parseHoxiContextPrompt(rawText);
    if (!parsed.hasContext) {
      if (!append) clearContexts();
      return rawText;
    }
    addContexts(parsed.envelopes, append);
    return parsed.bodyText;
  };

  return {
    contexts,
    addContext,
    addContexts,
    removeContext,
    removeContextItem,
    clearContexts,
    replaceContexts,
    serializeIntoPrompt,
    extractFromPromptText,
  };
}

const draftResetEpochByKey = new Map<string, number>();
export const getDraftEpoch = (key: string) => draftResetEpochByKey.get(key) ?? 0;
export const bumpDraftEpoch = (key: string) => {
  draftResetEpochByKey.set(key, getDraftEpoch(key) + 1);
};

export function composerDraftKey(
  sessionID?: string | null,
  directory?: string | null
): string {
  if (sessionID) return sessionID;
  const clean = normalizeFolderPath(directory ?? workspace.rootDir);
  return clean ? `__new__:${clean}` : "__new__";
}

const MAX_SESSION_DRAFTS = 64;
export const sessionDrafts = new Map<string, SessionComposerDraft>();

export function setSessionDraft(key: string, draft: SessionComposerDraft) {
  if (sessionDrafts.has(key)) sessionDrafts.delete(key);
  sessionDrafts.set(key, draft);
  while (sessionDrafts.size > MAX_SESSION_DRAFTS) {
    const oldest = sessionDrafts.keys().next().value;
    if (oldest === undefined) break;
    const evicted = sessionDrafts.get(oldest);
    if (evicted && typeof URL !== "undefined" && typeof URL.revokeObjectURL === "function") {
      for (const item of evicted.images) {
        if (item.previewUrl?.startsWith("blob:")) {
          try {
            URL.revokeObjectURL(item.previewUrl);
          } catch {
            /* ignore */
          }
        }
      }
    }
    sessionDrafts.delete(oldest);
  }
}

export function computePasteMeta(content: string): {
  lines: number;
  chars: number;
  preview: string;
} {
  const lineList = content.split(/\r\n|\n|\r/);
  const firstNonEmpty =
    lineList.map((l) => l.trim()).find((l) => l.length > 0) || "Pasted text";
  return {
    lines: lineList.length,
    chars: content.length,
    preview: firstNonEmpty.slice(0, 48),
  };
}

/**
 * Ported from kilocode usePasteCollapse.ts:
 * Collapses large multi-line pastes (>= 10 lines or >= 600 chars) into compact chips
 * above the Composer so pasting stack traces or code doesn't flood the input box.
 */
export function createPasteCollapse() {
  const [pastes, setPastes] = createSignal<CollapsedPasteItem[]>([]);

  const handleTextPaste = (ev: ClipboardEvent): boolean => {
    const raw = ev.clipboardData?.getData("text/plain") ?? "";
    if (!raw) return false;
    const meta = computePasteMeta(raw);
    if (meta.lines < 10 && meta.chars < 600) {
      return false;
    }
    ev.preventDefault();
    setPastes((prev) => [
      ...prev,
      {
        id: `pst_${Date.now()}_${Math.random().toString(36).slice(2, 6)}`,
        ...meta,
        content: raw,
      },
    ]);
    return true;
  };

  const updatePaste = (id: string, nextContent: string) => {
    if (!nextContent.trim()) {
      setPastes((prev) => prev.filter((p) => p.id !== id));
      return;
    }
    const meta = computePasteMeta(nextContent);
    setPastes((prev) =>
      prev.map((p) => (p.id === id ? { ...p, ...meta, content: nextContent } : p))
    );
  };

  const removePaste = (id: string) => {
    setPastes((prev) => prev.filter((p) => p.id !== id));
  };

  const clearPastes = () => setPastes([]);
  const replacePastes = (items: CollapsedPasteItem[]) => setPastes(items);

  const expandIntoPrompt = (typedText: string): string => {
    const blocks = pastes().map((p) => p.content.trim());
    if (blocks.length === 0) return typedText.trim();
    const joinedBlocks = blocks.join("\n\n");
    return typedText.trim()
      ? `${joinedBlocks}\n\n${typedText.trim()}`
      : joinedBlocks;
  };

  return {
    pastes,
    handleTextPaste,
    updatePaste,
    removePaste,
    clearPastes,
    replacePastes,
    expandIntoPrompt,
  };
}

export interface DraftImageAttachmentsBridge {
  images: Accessor<ImageItem[]>;
  notice: Accessor<string | null>;
  setNotice: (val: string | null) => void;
  replaceImages: (items: ImageItem[]) => void;
  toPromptAttachments: () => PromptAttachment[];
}

export interface DraftFolderRefsBridge {
  folders: Accessor<DroppedFolderItem[]>;
  replaceFolders: (items: DroppedFolderItem[]) => void;
  serializeIntoPrompt: (typedText: string) => string;
}

export function createSessionDraftSync(params: {
  sessionID: Accessor<string | null>;
  directory?: Accessor<string>;
  enabled?: Accessor<boolean>;
  resetRequest?: Accessor<number>;
  text: Accessor<string>;
  setText: Setter<string>;
  imgAttach: DraftImageAttachmentsBridge;
  pasteCollapse: ReturnType<typeof createPasteCollapse>;
  contextAttach?: ReturnType<typeof createContextAttachments>;
  folderRefs?: DraftFolderRefsBridge;
  onAfterRestore: () => void;
}) {
  let activeSessionID = params.sessionID();
  let activeDir = normalizeFolderPath(params.directory?.() ?? workspace.rootDir);
  let activeKey = composerDraftKey(activeSessionID, activeDir);
  let wasEnabled = params.enabled ? params.enabled() : true;
  let resetRequest = params.resetRequest?.();
  let disposed = false;
  const expandInput = (body = params.text()) => {
    const expanded = params.pasteCollapse.expandIntoPrompt(body);
    const withContexts = params.contextAttach ? params.contextAttach.serializeIntoPrompt(expanded) : expanded;
    return params.folderRefs ? params.folderRefs.serializeIntoPrompt(withContexts) : withContexts;
  };
  const prepareSubmission = () => prepareComposerSubmission(params.text(), activeDir, expandInput);
  const saveOutgoingDraft = () => {
    if (activeSessionID && hasEditingQueuedPrompt(activeSessionID)) {
      const submission = prepareSubmission();
      flushEditingQueuedPromptToQueue(activeSessionID, {
        text: submission.prompt,
        mode: submission.mode,
        attachments: params.imgAttach.toPromptAttachments(),
        skillSelection: getComposerSkill(activeSessionID, activeDir) ?? undefined,
        subagent: getComposerSubagent(activeSessionID, activeDir) ?? undefined,
      });
      const stashed = popStashedComposerDraft<ImageItem, CollapsedPasteItem, ComposerContextAttachment, DroppedFolderItem>(activeSessionID);
      selectComposerSkill(activeSessionID, stashed?.skillSelection ?? null, undefined, activeDir);
      selectComposerSubagent(activeSessionID, stashed?.subagent ?? null, activeDir);
      if (stashed && (stashed.text.trim() || stashed.images.length || stashed.pastes.length || stashed.contexts?.length || stashed.folders?.length)) {
        setSessionDraft(activeKey, {
          text: stashed.text,
          images: stashed.images,
          pastes: stashed.pastes,
          ...(stashed.contexts?.length ? { contexts: stashed.contexts } : {}),
          ...(stashed.folders?.length ? { folders: stashed.folders } : {}),
          notice: null,
        });
      } else {
        sessionDrafts.delete(activeKey);
      }
      void drainNextQueuedPrompt(activeSessionID);
      return;
    }
    const contexts = params.contextAttach?.contexts() ?? [];
    const folders = params.folderRefs?.folders() ?? [];
    const draft: SessionComposerDraft = {
      text: params.text(),
      images: params.imgAttach.images(),
      pastes: params.pasteCollapse.pastes(),
      ...(contexts.length > 0 ? { contexts } : {}),
      ...(folders.length > 0 ? { folders } : {}),
      notice: params.imgAttach.notice(),
    };
    if (draft.text.trim() || draft.images.length || draft.pastes.length || contexts.length || folders.length || draft.notice) {
      setSessionDraft(activeKey, draft);
    } else {
      sessionDrafts.delete(activeKey);
    }
  };
  onCleanup(() => {
    if (wasEnabled) saveOutgoingDraft();
    disposed = true;
  });
  const isCurrentTarget = (sessionID: string | null, directory: string) =>
    !disposed && composerDraftKey(params.sessionID(), params.directory?.()) === composerDraftKey(sessionID, directory);

  const sync = () => {
    const nowEnabled = params.enabled ? params.enabled() : true;
    if (!nowEnabled) {
      if (wasEnabled) {
        untrack(() => saveOutgoingDraft());
        wasEnabled = false;
      }
      return;
    }
    const nextSessionID = params.sessionID();
    const nextDir = normalizeFolderPath(params.directory?.() ?? workspace.rootDir);
    const nextKey = composerDraftKey(nextSessionID, nextDir);
    const request = params.resetRequest?.();
    const reset = request !== resetRequest;
    resetRequest = request;
    const justEnabled = !wasEnabled;
    wasEnabled = true;
    if (nextKey === activeKey && !justEnabled) {
      if (reset) params.onAfterRestore();
      return;
    }

    untrack(() => {
      if (!justEnabled) {
        saveOutgoingDraft();
      }

      // If the user typed in the rootless "__new__" state before choosing their
      // first folder, carry that unsent draft into the newly selected workspace.
      if (
        !justEnabled &&
        !activeSessionID &&
        !activeDir &&
        !nextSessionID &&
        nextDir &&
        !sessionDrafts.has(nextKey) &&
        sessionDrafts.has(activeKey)
      ) {
        setSessionDraft(nextKey, sessionDrafts.get(activeKey)!);
        sessionDrafts.delete(activeKey);
      }
      if (!justEnabled && !activeSessionID && !activeDir && !nextSessionID && nextDir) {
        migrateRootlessComposerSubagent(nextDir);
      }

      activeKey = nextKey;
      activeSessionID = nextSessionID;
      activeDir = nextDir;
      const saved = sessionDrafts.get(nextKey);
      params.setText(saved?.text ?? "");
      params.imgAttach.replaceImages(saved?.images ?? []);
      params.pasteCollapse.replacePastes(saved?.pastes ?? []);
      params.contextAttach?.replaceContexts(saved?.contexts ?? []);
      params.folderRefs?.replaceFolders(saved?.folders ?? []);
      params.imgAttach.setNotice(saved?.notice ?? null);
      params.onAfterRestore();
    });
  };

  const initial = sessionDrafts.get(activeKey);
  if (initial) {
    params.setText(initial.text);
    params.imgAttach.replaceImages(initial.images);
    params.pasteCollapse.replacePastes(initial.pastes);
    params.contextAttach?.replaceContexts(initial.contexts ?? []);
    params.folderRefs?.replaceFolders(initial.folders ?? []);
    params.imgAttach.setNotice(initial.notice ?? null);
    params.onAfterRestore();
  }
  createComputed(sync);

  const clearCurrentDraft = (targetSessionID?: string | null, targetDir?: string | null) => {
    const key =
      targetSessionID !== undefined || targetDir !== undefined
        ? composerDraftKey(targetSessionID, targetDir)
        : composerDraftKey(params.sessionID(), params.directory?.() ?? workspace.rootDir);
    bumpDraftEpoch(key);
    sessionDrafts.delete(key);
  };

  const restoreFailedDraft = (
    draft: SessionComposerDraft,
    sessionID: string | null,
    directory: string,
    notice: string
  ) => {
    const key = composerDraftKey(sessionID, directory);
    const active = isCurrentTarget(sessionID, directory);
    const existing = active
      ? {
          text: params.text(),
          images: params.imgAttach.images(),
          pastes: params.pasteCollapse.pastes(),
          contexts: params.contextAttach?.contexts() ?? [],
          folders: params.folderRefs?.folders() ?? [],
        }
      : sessionDrafts.get(key);
    const mergeItems = <T extends { id: string }>(failed: T[], current: T[] = []) =>
      Array.from(new Map([...failed, ...current].map((item) => [item.id, item])).values());
    const mergedContexts = mergeItems(draft.contexts ?? [], existing?.contexts ?? []);
    const mergedFolders = mergeItems(draft.folders ?? [], existing?.folders ?? []);
    const restored: SessionComposerDraft = {
      text:
        existing?.text && existing.text !== draft.text
          ? [draft.text, existing.text].filter(Boolean).join("\n\n")
          : draft.text,
      images: mergeItems(draft.images, existing?.images),
      pastes: mergeItems(draft.pastes, existing?.pastes),
      ...(mergedContexts.length > 0 ? { contexts: mergedContexts } : {}),
      ...(mergedFolders.length > 0 ? { folders: mergedFolders } : {}),
      notice,
    };
    setSessionDraft(key, restored);
    if (!active) return;
    params.setText(restored.text);
    params.imgAttach.replaceImages(restored.images);
    params.pasteCollapse.replacePastes(restored.pastes);
    params.contextAttach?.replaceContexts(mergedContexts);
    params.folderRefs?.replaceFolders(mergedFolders);
    params.imgAttach.setNotice(notice);
    params.onAfterRestore();
  };

  return { clearCurrentDraft, restoreFailedDraft, isCurrentTarget, sync, expandInput, prepareSubmission };
}
