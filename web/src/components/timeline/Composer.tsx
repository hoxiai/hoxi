// web/src/components/timeline/Composer.tsx
import { batch, createComputed, createEffect, createMemo, createSignal, lazy, on, onCleanup, Show, Suspense } from "solid-js";
import {
  activeDirectory, appSettings, bindComposerQueuedEditBridge, cancelQueuedEditInComposer, canSteerSession,
  defaultWorkspaceDir, drainNextQueuedPrompt, errorMessageOf, expandContextMentions,
  forkFromMessage, getComposerSkill, getComposerSkillNotice, getComposerSubagent,
  hasAsyncContextMentions, hasEditingQueuedPrompt, isPureLocalSlashCommand, isSessionBusy,
  isSessionDeleted, listSessionDelegatableSubagents, loadSkillDetail, loadSkillsCatalog,
  openSettingsModal, removeReviewComment, REVIEW_BLOCK_HEADER, selectComposerSkill,
  selectComposerSubagent, sessionAIConfig, sessionDirectory, sessionNeedsModelSelection,
  sessionRuntimeForID, setComposerSkillNotice, setWorkspace, spawnBackgroundSubtask,
  stopSessionTask, submitSessionPrompt,
  switchActiveSessionEngine, switchWorkspace, workspace,
} from "../../store/workspace";
import ComposerShelf from "./ComposerShelf";
import SessionGoalBar from "./SessionGoalBar";
import {
  ComposerAttachmentChips,
  ComposerAutocompletePopover,
  ComposerBottomToolbar,
  ComposerEnhancePreview,
  ComposerTextArea,
} from "./composer-subcomponents";

const CodeSearchModal = lazy(() => import("../codeindex/CodeSearchModal"));
const ConvoyModal = lazy(() => import("../orchestration/ConvoyModal"));
import { isWorkSurface } from "../layout/surface-extension";
import {
  bindDelegationResult, createComposerAutocomplete, createComposerSandbox, createContextAttachments, createFolderReferences,
  createImageAttachments, createPasteCollapse, createPromptHistory, createSessionDraftSync,
  inspectPromptContextMentions, resolveContextMentionsForSend,
} from "./composer-hooks";
import type { ContextEnvelope } from "../../store/workspace";
import { locale, t } from "../../i18n";
import { createComposerKeyDownHandler } from "./composer-keyboard";
import { hoxiAPI } from "../../services/api";
import type { CodeIndexResult } from "../../services/code-index-api";
import type { RecallResult } from "../../services/recall-api";

export default function Composer() {
  const [text, setText] = createSignal("");
  const [cursorOffset, setCursorOffset] = createSignal(0);
  const [sending, setSending] = createSignal(false);
  const [spawningSubtask, setSpawningSubtask] = createSignal(false);
  const [stopping, setStopping] = createSignal(false);
  const [forking, setForking] = createSignal(false);
  const sandbox = createComposerSandbox(sending);
  const [enhancing, setEnhancing] = createSignal(false);
  const [enhanceError, setEnhanceError] = createSignal<string | null>(null);
  const [enhanceState, setEnhanceState] = createSignal<{ original: string; enhanced: string } | null>(null);
  let enhanceGeneration = 0;
  onCleanup(() => { enhanceGeneration++; });
  const [codeSearchOpen, setCodeSearchOpen] = createSignal(false);
  const [convoyOpen, setConvoyOpen] = createSignal(false);
  const [choosingFolder, setChoosingFolder] = createSignal(false);
  const [modelPickerRequest, setModelPickerRequest] = createSignal(0);
  const chooseFolder = async () => {
    if (choosingFolder()) return;
    const request = workspace.newThreadRequest;
    const directory = workspace.rootDir;
    const id = workspace.activeSessionID;
    setChoosingFolder(true);
    try {
      const result = await hoxiAPI.openDirectoryDialog();
      if (result?.path && workspace.newThreadRequest === request
        && workspace.rootDir === directory && workspace.activeSessionID === id) {
        await switchWorkspace(result.path, false);
        requestAnimationFrame(() => textareaRef?.focus());
      }
    } catch (error) {
      setWorkspace("sessionSetupError", errorMessageOf(error, t("common.error")));
    } finally {
      setChoosingFolder(false);
    }
  };

  let textareaRef: HTMLTextAreaElement | undefined;
  let fileInputRef: HTMLInputElement | undefined;
  let composerBoxRef: HTMLDivElement | undefined;
  let composing = false;
  const [focused, setFocused] = createSignal(false);
  const [imeComposing, setImeComposing] = createSignal(false);
  const [cursorCollapsed, setCursorCollapsed] = createSignal(true);
  const [textareaScrolled, setTextareaScrolled] = createSignal(false);
  const [dismissedGhost, setDismissedGhost] = createSignal<string | null>(null);

  const syncCursor = (el: HTMLTextAreaElement) => {
    const start = el.selectionStart ?? el.value.length;
    const end = el.selectionEnd ?? start;
    setCursorOffset(start);
    setCursorCollapsed(start === end);
    setTextareaScrolled(el.scrollTop > 0);
  };

  const sessionID = () => workspace.activeSessionID;
  createComputed(on([sessionID, () => workspace.rootDir, () => workspace.newThreadRequest, text], (cur, prev) => {
    if (isWorkSurface()) return;
    enhanceGeneration++;
    setEnhancing(false);
    setEnhanceState(null);
    setEnhanceError(null);
    if (!cur[3] || (prev && (cur[0] !== prev[0] || cur[1] !== prev[1] || cur[2] !== prev[2]))) {
      setDismissedGhost(null);
      setTextareaScrolled(false);
    }
  }));
  const busy = createMemo(() => isSessionBusy(sessionID()));
  const canSteer = createMemo(() => {
    const sid = sessionID();
    if (!sid || !busy() || hasEditingQueuedPrompt(sid)) return false;
    const model = workspace.aiBySession[sid]?.model ?? workspace.selectedModel;
    return canSteerSession(sid, model);
  });
  const selectedSkill = createMemo(() => getComposerSkill(sessionID()));
  const skillNotice = createMemo(() => getComposerSkillNotice(sessionID()));
  const delegatedSubagentEntry = createMemo(() => {
    const sid = sessionID();
    const id = getComposerSubagent(sid);
    if (!id) return null;
    return (
      listSessionDelegatableSubagents(sid, { includeHidden: true }).find(
        (item) => item.id.toLowerCase() === id.toLowerCase()
      ) ?? null
    );
  });
  const selectedSubagent = () => delegatedSubagentEntry()?.id ?? null;
  const selectedSubagentMeta = () => {
    const entry = delegatedSubagentEntry();
    return entry ? { readOnly: entry.readOnly, model: entry.model || undefined } : null;
  };
  const openSkillsBrowser = (inspectKey?: string) => {
    const sid = sessionID();
    const dir = sessionDirectory(sid) || workspace.rootDir || "";
    const rt = sessionRuntimeForID(sid);
    setWorkspace({ inspectorOpen: true, inspectorTab: "skills" });
    void loadSkillsCatalog({ sessionID: sid, directory: dir, runtime: rt });
    if (inspectKey) {
      void loadSkillDetail(inspectKey, { sessionID: sid, directory: dir, runtime: rt });
    }
  };

  const insertMention = (reference: string) => {
    const current = text();
    const offset = Math.min(cursorOffset(), current.length);
    const prefix = current.slice(0, offset);
    const suffix = current.slice(offset);
    const separator = prefix.length > 0 && !/\s$/.test(prefix) ? " " : "";
    setText(`${prefix}${separator}${reference} ${suffix}`);
    setCursorOffset(offset + separator.length + reference.length + 1);
    requestAnimationFrame(() => {
      textareaRef?.focus();
      adjustHeight();
    });
  };

  const insertCodeReference = (result: CodeIndexResult) => insertMention(`@${result.path}`);
  const insertSessionReference = (result: RecallResult) => insertMention(`@session:${result.sessionID}`);

  const adjustHeight = () => {
    if (!textareaRef) return;
    textareaRef.style.height = "auto";
    textareaRef.style.height = `${Math.min(180, Math.max(48, textareaRef.scrollHeight))}px`;
  };

  // Kilo Composer Hooks: Autocomplete, Image attachments, Paste Collapse, Prompt History
  const ac = createComposerAutocomplete(
    text,
    setText,
    sessionID,
    (nextCursor) => {
      textareaRef?.focus();
      if (typeof nextCursor === "number") {
        setCursorOffset(nextCursor);
        queueMicrotask(() => {
          textareaRef?.setSelectionRange(nextCursor, nextCursor);
        });
      }
      adjustHeight();
    },
    cursorOffset
  );
  const folderRefs = createFolderReferences(sessionID, () => workspace.rootDir, {
    onNotice: (msg) => imgAttach.setNotice(msg),
  });
  const imgAttach = createImageAttachments(sessionID, () => activeDirectory() ?? "", { folderRefs });
  onCleanup(imgAttach.bindDesktopFileDrop(() => composerBoxRef ?? null, () => !isWorkSurface()));
  createEffect(() => {
    if (workspace.selectedModel && imgAttach.notice() === t("timeline.selectModelToSend")) imgAttach.clearNotice();
  });
  const pasteCollapse = createPasteCollapse();
  const contextAttach = createContextAttachments();
  const promptHistory = createPromptHistory(sessionID, () => workspace.rootDir);
  const ghostSuggestion = createMemo(() => {
    const val = text();
    if (!focused() || imeComposing() || ac.triggerMode() || enhanceState() || textareaScrolled()) return null;
    if (!val || val.includes("\n") || !cursorCollapsed() || cursorOffset() !== val.length) return null;
    const dismissed = dismissedGhost();
    return promptHistory.suggestCompletion(val, dismissed ? new Set([dismissed]) : null);
  });
  const draftSync = createSessionDraftSync({
    sessionID, directory: () => workspace.rootDir, enabled: () => !isWorkSurface(), resetRequest: () => workspace.newThreadRequest,
    text, setText, imgAttach, pasteCollapse, contextAttach, folderRefs,
    onAfterRestore: () => {
      ac.reset();
      if (isWorkSurface()) return;
      requestAnimationFrame(() => { if (!isWorkSurface()) { adjustHeight(); if (!sessionID()) textareaRef?.focus(); } });
    },
  });

  const focusEnd = (len: number) => requestAnimationFrame(() => { adjustHeight(); textareaRef?.focus(); textareaRef?.setSelectionRange(len, len); });
  bindDelegationResult(() => !isWorkSurface() && !sending(), setText, setCursorOffset, focusEnd, contextAttach.addContext);
  const queuedEditBridge = bindComposerQueuedEditBridge({
    sessionID, getText: text, setText, setCursorOffset, getExpandedText: draftSync.prepareSubmission,
    getPromptAttachments: () => imgAttach.toPromptAttachments(), getImages: () => imgAttach.images(),
    replaceImages: (items) => imgAttach.replaceImages(items), restoreFromAttachments: (atts) => imgAttach.restoreFromAttachments(atts),
    getPastes: () => pasteCollapse.pastes(), replacePastes: (items) => pasteCollapse.replacePastes(items),
    getContexts: () => contextAttach.contexts(), replaceContexts: (items) => contextAttach.replaceContexts(items),
    getFolders: () => folderRefs.folders(), replaceFolders: (items) => folderRefs.replaceFolders(items),
    extractFoldersFromText: (raw, append) => folderRefs.extractFromPromptText(raw, append),
    extractContextsFromText: (raw, append) => contextAttach.extractFromPromptText(raw, append),
    getSelectedSkill: () => selectedSkill() ?? null, selectSkill: (id, skill, dir) => selectComposerSkill(id, skill, undefined, dir),
    getSelectedSubagent: () => selectedSubagent() ?? null, selectSubagent: (id, sub, dir) => selectComposerSubagent(id, sub, dir),
    resetHistoryCursor: () => promptHistory.resetHistoryCursor(),
    focusEnd,
    onDrain: (sid) => void drainNextQueuedPrompt(sid),
  });
  onCleanup(() => queuedEditBridge.dispose());

  // Restore draft when user clicks "Edit" on a queued prompt or reverts a user message
  createEffect(() => {
    if (!isWorkSurface()) queuedEditBridge.syncDraftEdit();
  });

  createEffect(() => {
    const onComposerFill = (ev: Event) => {
      if (isWorkSurface()) return;
      const detail = (ev as CustomEvent<{
        text?: string; contexts?: ContextEnvelope[]; appendContexts?: boolean;
        skill?: { key: string; name: string } | null; subagent?: string | null; send?: boolean;
      }>).detail;
      if (!detail) return;
      if (detail.skill !== undefined) selectComposerSkill(sessionID(), detail.skill);
      if (detail.subagent !== undefined) {
        selectComposerSubagent(sessionID(), detail.subagent);
        requestAnimationFrame(() => textareaRef?.focus());
      }
      const hasExplicitContexts = Boolean(detail.contexts && detail.contexts.length > 0);
      if (hasExplicitContexts && detail.contexts) contextAttach.addContexts(detail.contexts, detail.appendContexts !== false);
      const keepExistingDraft = hasExplicitContexts && detail.appendContexts !== false && text().trim().length > 0;
      if (typeof detail.text === "string" && !keepExistingDraft && (detail.text.length > 0 || !hasExplicitContexts)) {
        const strippedFolders = hasExplicitContexts ? detail.text : folderRefs.extractFromPromptText(detail.text, detail.appendContexts === true);
        const nextText = hasExplicitContexts ? detail.text : contextAttach.extractFromPromptText(strippedFolders, detail.appendContexts === true);
        setText(nextText);
        setCursorOffset(nextText.length);
        requestAnimationFrame(() => { adjustHeight(); textareaRef?.focus(); });
      } else if (hasExplicitContexts) {
        requestAnimationFrame(() => { adjustHeight(); textareaRef?.focus(); });
      }
      if (detail.send) queueMicrotask(() => void onSend());
    };
    window.addEventListener("hoxi:composer-fill", onComposerFill);
    onCleanup(() => window.removeEventListener("hoxi:composer-fill", onComposerFill));
  });

  const reviewComments = createMemo(() => {
    const id = sessionID();
    return id ? (workspace.reviewCommentsBySession[id] ?? []) : [];
  });

  const contextMentions = createMemo(() => inspectPromptContextMentions(text(), sessionID()));

  const removeContextMention = (token: string) => {
    const escaped = token.replace(/[.*+?^${}()|[\]\\]/g, "\\$&");
    setText((prev) => prev.replace(new RegExp(`\\s*${escaped}\\s*`, "g"), " ").replace(/^\s+/, ""));
    requestAnimationFrame(adjustHeight);
  };

  const lastMessageID = createMemo(() => {
    const id = sessionID();
    if (!id) return undefined;
    const turns = workspace.messagesBySession[id];
    if (!turns || turns.length === 0) return undefined;
    return turns[turns.length - 1].info.id;
  });

  const canSend = () =>
    (text().trim().length > 0 || Boolean(selectedSkill()) || reviewComments().length > 0 ||
      imgAttach.images().length > 0 || folderRefs.folders().length > 0 ||
      pasteCollapse.pastes().length > 0 || contextAttach.contexts().length > 0) &&
    imgAttach.pendingCount() === 0 && !sending() && !sandbox.switching() && !choosingFolder();

  const formatPayloadWithReviews = (raw: string, comments: Array<{ id: string; file: string; line?: number; body: string }>): { prompt: string; reviewIDs: string[] } => {
    const reviewIDs = comments.map((comment) => comment.id);
    if (comments.length === 0) return { prompt: raw, reviewIDs };
    const reviewLines = comments.map((c) => `- \`${c.line ? `${c.file}:${c.line}` : c.file}\`: ${c.body}`);
    const header = `${REVIEW_BLOCK_HEADER}\n${reviewLines.join("\n")}`;
    return { prompt: raw ? `${header}\n\n${raw}` : header, reviewIDs };
  };

  const onSend = async (sendMode?: "steer" | "queue") => {
    if (choosingFolder()) return;
    const hasPromptBlocks = () => folderRefs.folders().length || contextAttach.contexts().length || pasteCollapse.pastes().length;
    const typed = text();
    if (!sending() && !hasPromptBlocks() && isPureLocalSlashCommand(typed, workspace.rootDir)) {
      const sid = sessionID(), directory = workspace.rootDir;
      try {
        await submitSessionPrompt(typed, sid, { directory, onLocalCommandAccepted: () => {
          promptHistory.recordPrompt(typed.trim(), { directory });
          setEnhanceState(null); setEnhanceError(null); ac.reset();
          setText(""); setCursorOffset(0); pasteCollapse.clearPastes(); imgAttach.clearNotice();
          if (textareaRef) textareaRef.style.height = "48px";
        } });
      } catch (err) {
        if (draftSync.isCurrentTarget(sid, directory)) imgAttach.setNotice(errorMessageOf(err, t("common.error")));
      }
      return;
    }
    if (!sessionID() && !workspace.rootDir) {
      if (isWorkSurface() && defaultWorkspaceDir()) {
        await switchWorkspace(defaultWorkspaceDir(), false);
      } else if (folderRefs.folders().length > 0) {
        const droppedRoot = folderRefs.folders()[0].path;
        draftSync.clearCurrentDraft(null, droppedRoot);
        await switchWorkspace(droppedRoot, false);
        if (!workspace.rootDir) return;
      } else {
        await chooseFolder();
        return;
      }
    }
    if (!sending() && sessionNeedsModelSelection(sessionID())) {
      imgAttach.setNotice(t("timeline.selectModelToSend"));
      setModelPickerRequest((n) => n + 1);
      return;
    }
    const hasReviews = reviewComments().length > 0;
    const submission = hasPromptBlocks() || hasReviews ? draftSync.prepareSubmission() : undefined;
    const withPastes = submission?.prompt ?? draftSync.expandInput();
    const attachments = imgAttach.toPromptAttachments();
    const currentSkill = selectedSkill() ? { ...selectedSkill()! } : undefined;
    const currentSubagent = selectedSubagent() || undefined;
    if ((!withPastes.trim() && !hasReviews && attachments.length === 0 && !currentSkill) || sending() || sandbox.switching()) return;
    setEnhanceState(null);
    setEnhanceError(null);
    const draftSessionID = sessionID();
    const draftDirectory = workspace.rootDir;
    const origin = sandbox.captureDraft();
    let targetSessionID = draftSessionID;
    const draft = {
      text: text(), images: imgAttach.images(), pastes: pasteCollapse.pastes(),
      contexts: contextAttach.contexts(), folders: folderRefs.folders(),
      skill: currentSkill, subagent: currentSubagent,
    };

    if (text().trim()) {
      promptHistory.recordPrompt(text().trim(), { directory: draftDirectory });
    }
    // Busy queue-send buttons disappear when sending starts. Move their focus
    // to the persistent input first so the glass never loses :focus-within.
    if (textareaRef?.closest(".chat-composer-glass")?.contains(document.activeElement)) {
      textareaRef.focus({ preventScroll: true });
    }
    const stashedBeforeQueuedEdit = queuedEditBridge.popStashedBeforeSend(draftSessionID);
    let cleared = false;
    const clearComposerInput = (resolvedID?: string) => {
      if (resolvedID) targetSessionID = resolvedID;
      if (cleared || (origin && !origin.ownsDraft())) return;
      if (resolvedID) origin?.stage(resolvedID);
      cleared = true;
      const isCurrent =
        draftSync.isCurrentTarget(draftSessionID, draftDirectory) ||
        Boolean(targetSessionID && draftSync.isCurrentTarget(targetSessionID, draftDirectory));
      queuedEditBridge.applyAfterClear(draftSessionID, draftDirectory, isCurrent, stashedBeforeQueuedEdit);
      if (isCurrent) {
        if (textareaRef) textareaRef.style.height = "48px";
        if (stashedBeforeQueuedEdit?.text) requestAnimationFrame(adjustHeight);
      }
      setComposerSkillNotice(draftSessionID, null, draftDirectory);
      draftSync.clearCurrentDraft(draftSessionID, draftDirectory);
      if (targetSessionID && targetSessionID !== draftSessionID) {
        selectComposerSkill(targetSessionID, null, undefined, draftDirectory);
        selectComposerSubagent(targetSessionID, null, draftDirectory);
        setComposerSkillNotice(targetSessionID, null, draftDirectory);
        draftSync.clearCurrentDraft(targetSessionID, draftDirectory);
      }
    };
    try {
      const needsAsync = hasAsyncContextMentions(withPastes);
      if (needsAsync) {
        batch(() => {
          setSending(true);
          ac.reset();
          if (draftSessionID) clearComposerInput();
        });
      }
      const comments = (draftSessionID ? workspace.reviewCommentsBySession[draftSessionID] ?? [] : []).map((c) => ({ ...c }));
      const raw = needsAsync ? await resolveContextMentionsForSend(withPastes, draftSessionID)
        : expandContextMentions(withPastes, draftSessionID);
      if (origin && !origin.ownsDraft()) return;
      const payload = formatPayloadWithReviews(raw, comments);
      const shouldSteerNow = sendMode === "steer" && canSteer();
      const sendOpts = {
        directory: draftDirectory,
        draftOrigin: origin,
        attachments,
        skillSelection: currentSkill,
        ...(currentSubagent ? { subagent: currentSubagent } : {}),
        onTurnStaged: clearComposerInput,
        ...(shouldSteerNow ? { forceImmediate: true } : {}),
      };
      const input = submission ? { ...submission, prompt: payload.prompt } : payload.prompt;
      const submit = () => submitSessionPrompt(input, draftSessionID, sendOpts);
      const id = await (needsAsync
        ? submit()
        : batch(() => {
            setSending(true);
            ac.reset();
            if (draftSessionID) clearComposerInput();
            return submit();
          }));
      clearComposerInput(id);
      if (id) origin?.accepted();
      for (const commentID of payload.reviewIDs) removeReviewComment(id, commentID);
    } catch (err) {
      console.error("send prompt failed:", err);
      const restoreID = targetSessionID && !isSessionDeleted(targetSessionID) ? targetSessionID : draftSessionID;
      if (!restoreID && origin && !origin.ownsDraft()) return;
      if (restoreID && isSessionDeleted(restoreID)) return;
      if (
        queuedEditBridge.rollbackStashedOnError(
          restoreID,
          draftSync.isCurrentTarget(restoreID, draftDirectory),
          stashedBeforeQueuedEdit
        )
      ) {
        draftSync.clearCurrentDraft(restoreID, draftDirectory);
      }
      const errMsg = errorMessageOf(err, t("common.error"));
      if (draft.skill && !getComposerSkill(restoreID, draftDirectory)) {
        selectComposerSkill(restoreID, draft.skill, undefined, draftDirectory);
      }
      if (draft.subagent && !getComposerSubagent(restoreID, draftDirectory)) {
        selectComposerSubagent(restoreID, draft.subagent, draftDirectory);
      }
      draftSync.restoreFailedDraft(draft, restoreID, draftDirectory, errMsg);
    } finally {
      setSending(false);
    }
  };

  const resolveEnhanceModel = () => {
    const small = workspace.globalConfig?.small_model;
    if (typeof small === "string" && small.includes("/")) {
      const index = small.indexOf("/");
      return { providerID: small.slice(0, index), modelID: small.slice(index + 1) };
    }
    const selected = workspace.selectedModel;
    if (selected?.providerID && selected?.modelID) return selected;
    return null;
  };

  const onEnhance = async () => {
    const original = enhanceState()?.original || text().trim();
    if (!original || enhancing()) return;
    const model = resolveEnhanceModel();
    if (!model) {
      setEnhanceError(t("timeline.enhanceNoModel"));
      return;
    }
    setEnhancing(true);
    setEnhanceError(null);
    const generation = ++enhanceGeneration;
    try {
      const result = await hoxiAPI.enhancePrompt({
        providerID: model.providerID,
        modelID: model.modelID,
        prompt: original,
        locale: locale(),
      });
      if (generation !== enhanceGeneration) return;
      const enhanced = result?.prompt?.trim();
      if (result?.ok && enhanced) {
        setEnhanceState({ original, enhanced });
      } else {
        setEnhanceError(result?.error || t("timeline.enhanceFailed"));
      }
    } catch (err) {
      if (generation === enhanceGeneration) setEnhanceError(errorMessageOf(err, t("timeline.enhanceFailed")));
    } finally {
      if (generation === enhanceGeneration) setEnhancing(false);
    }
  };

  const acceptEnhance = () => {
    const state = enhanceState();
    if (!state) return;
    setText(state.enhanced);
    setCursorOffset(state.enhanced.length);
    setEnhanceState(null);
    setEnhanceError(null);
    requestAnimationFrame(() => {
      adjustHeight();
      textareaRef?.focus();
      textareaRef?.setSelectionRange(state.enhanced.length, state.enhanced.length);
    });
  };

  const onStop = async () => {
    const id = sessionID();
    if (!id || stopping()) return;
    setStopping(true);
    try {
      await stopSessionTask(id);
    } finally {
      setStopping(false);
    }
  };

  const onSpawnSubtask = async () => {
    const raw = draftSync.expandInput().trim();
    if (!raw || spawningSubtask() || sending()) return;
    if (imgAttach.images().length || imgAttach.pendingCount()) {
      imgAttach.setNotice(t("timeline.commandAttachmentsUnsupported"));
      return;
    }
    const origin = sandbox.captureDraft();
    const draftSessionID = sessionID();
    const draftDirectory = (draftSessionID ? sessionDirectory(draftSessionID) : "") || workspace.rootDir;
    const prevText = text();
    const prevPastes = pasteCollapse.pastes();
    const prevContexts = contextAttach.contexts();
    const prevFolders = folderRefs.folders();
    const prevSubagent = selectedSubagent();
    setSpawningSubtask(true);
    setText("");
    pasteCollapse.clearPastes();
    contextAttach.clearContexts();
    folderRefs.clearFolders();
    selectComposerSubagent(draftSessionID, null, draftDirectory);
    draftSync.clearCurrentDraft(draftSessionID, draftDirectory);
    ac.reset();
    if (textareaRef) textareaRef.style.height = "48px";
    try {
      const payload = await resolveContextMentionsForSend(raw, draftSessionID);
      if (origin && !origin.ownsDraft()) throw new Error(t("timeline.sessionUnavailable"));
      await spawnBackgroundSubtask(payload, draftSessionID, draftDirectory, prevSubagent);
    } catch (err) {
      if (prevSubagent) selectComposerSubagent(draftSessionID, prevSubagent, draftDirectory);
      draftSync.restoreFailedDraft(
        { text: prevText, images: [], pastes: prevPastes, contexts: prevContexts, folders: prevFolders },
        draftSessionID, draftDirectory, errorMessageOf(err, t("common.error"))
      );
    } finally {
      setSpawningSubtask(false);
    }
  };

  const onFork = async () => {
    const id = sessionID();
    if (!id || forking()) return;
    setForking(true);
    try {
      await forkFromMessage(id, lastMessageID());
    } catch (err) {
      console.error("fork failed:", err);
    } finally {
      setForking(false);
    }
  };

  const onKeyDown = createComposerKeyDownHandler({
    isComposing: () => composing,
    hasAutocomplete: () => Boolean(ac.triggerMode()),
    getAutocompleteSuggestions: () => ac.suggestions(),
    getAutocompleteIndex: () => ac.selectedIndex(),
    setAutocompleteIndex: (updater) => ac.setSelectedIndex(updater),
    applyAutocomplete: (item) => ac.applySuggestion(item),
    resetAutocomplete: () => ac.reset(),
    getGhostSuggestion: () => ghostSuggestion(),
    acceptGhostSuggestion: (ghost) => {
      setText(ghost.text);
      setCursorOffset(ghost.text.length);
      setCursorCollapsed(true);
      setDismissedGhost(null);
      requestAnimationFrame(() => {
        adjustHeight();
        textareaRef?.setSelectionRange(ghost.text.length, ghost.text.length);
      });
    },
    dismissGhostSuggestion: (normalized) => setDismissedGhost(normalized),
    cancelQueuedEdit: () => cancelQueuedEditInComposer(sessionID()),
    isBusy: () => busy(),
    onStop: () => void onStop(),
    navigateHistory: (dir) =>
      promptHistory.navigateHistory(dir, text(), textareaRef?.selectionStart ?? 0),
    applyHistoryText: (next) => {
      setText(next);
      setCursorOffset(next.length);
      setCursorCollapsed(true);
      requestAnimationFrame(adjustHeight);
    },
    getSendShortcut: () => appSettings.sendShortcut,
    canSteer: () => canSteer(),
    onSend: () => void onSend(),
    onQueueSend: () => void onSend("queue"),
    onSteerSend: () => void onSend("steer"),
  });

  return (
    <div class="my-auto shrink-0 w-full px-6 pb-4 pt-1">
      <div class="relative mx-auto w-full max-w-[var(--thread-max-width)]">
        {/* Floating @file / @changes / /command Autocomplete Popover */}
        <ComposerAutocompletePopover
          triggerMode={ac.triggerMode()}
          suggestions={ac.suggestions()}
          selectedIndex={ac.selectedIndex()}
          onSelectIndex={(idx) => ac.setSelectedIndex(idx)}
          onApply={(item) => ac.applySuggestion(item)}
        />

        {/* Docked Questions, Approvals, Plan Follow-ups + Contextual Shelf */}
        <SessionGoalBar />
        <ComposerShelf sandbox={sandbox} />

        {/* Main Glass Composer Box */}
        <div
          ref={(el) => { composerBoxRef = el; }}
          class={`chat-composer-glass flex w-full flex-col rounded-2xl px-4 pt-3.5 pb-3 transition-colors ${
            imgAttach.dragging() ? "ring-2 ring-[var(--accent-primary)]" : ""
          }`}
          onDragOver={imgAttach.handleDragOver}
          onDragLeave={imgAttach.handleDragLeave}
          onDrop={imgAttach.handleDrop}
        >
          {/* Kilo Attachment & Collapsed Paste Chips Shelf */}
          <ComposerAttachmentChips
            images={imgAttach.images()}
            folders={folderRefs.folders()}
            activeDirectory={sessionDirectory(sessionID()) || workspace.rootDir}
            onRemoveFolder={folderRefs.removeFolder}
            onAddFolderToWorkspace={(f) => void folderRefs.addFolderToActiveWorkspace(f)}
            isAddingFolder={folderRefs.isAddingFolder}
            pastes={pasteCollapse.pastes()}
            contexts={contextAttach.contexts()}
            onRemoveContext={contextAttach.removeContext}
            onRemoveContextItem={contextAttach.removeContextItem}
            activeCommand={ac.activeCommand()}
            onRemoveCommand={ac.clearActiveCommand}
            contextMentions={contextMentions()}
            onRemoveMention={removeContextMention}
            pendingCount={imgAttach.pendingCount()}
            notice={imgAttach.notice()}
            onDismissNotice={() => imgAttach.clearNotice()}
            selectedSkill={selectedSkill()}
            skillNotice={skillNotice()}
            onDismissSkillNotice={() => setComposerSkillNotice(sessionID(), null)}
            onRemoveSkill={() => selectComposerSkill(sessionID(), null)}
            onInspectSkill={(sk) => openSkillsBrowser(sk.key)}
            selectedSubagent={selectedSubagent()}
            selectedSubagentMeta={selectedSubagentMeta()}
            onRemoveSubagent={() => selectComposerSubagent(sessionID(), null)}
            onOpenSubagents={() => openSettingsModal("subagents")}
            onRemoveImage={(id) => imgAttach.removeImage(id)}
            onUpdatePaste={(id, content) => pasteCollapse.updatePaste(id, content)}
            onRemovePaste={(id) => pasteCollapse.removePaste(id)}
          />

          <input
            ref={fileInputRef}
            type="file"
            accept="image/*,audio/*,video/*,.heic,.heif,.tiff,.tif,.bmp,.webp,.png,.jpg,.jpeg,.gif,.pdf,.mp3,.wav,.m4a,.aac,.ogg,.opus,.flac,.mp4,.mov,.webm,.mkv,.avi,.m4v,.srt,.vtt,.ass,.zip,.xlsx,.xls,.ods,.csv,.tsv,.docx,.doc,.pptx,.ppt,.rtf,.txt,.md,.markdown,.json,.jsonl,.yaml,.yml,.toml,.xml,.log,.py,.go,.ts,.tsx,.js,.jsx,.rs,.java,.c,.cpp,.h,.sh,.sql,.html,.css"
            multiple
            class="hidden"
            onChange={(ev) => {
              const files = ev.currentTarget.files;
              if (files) {
                for (const f of Array.from(files)) imgAttach.addFile(f);
              }
              ev.currentTarget.value = "";
            }}
          />

          <ComposerTextArea
            ref={(el) => { textareaRef = el; }}
            value={text()}
            placeholder={
              busy()
                ? (canSteer() ? t("timeline.steerPlaceholder") : t("timeline.queuePlaceholder"))
                : t("timeline.inputPlaceholder")
            }
            ghostSuffix={ghostSuggestion()?.suffix}
            onPaste={(ev) => {
              if (
                imgAttach.handleClipboardPaste(ev, (fallbackText) => {
                  setText((prev) => prev + fallbackText);
                  requestAnimationFrame(adjustHeight);
                })
              ) return;
              pasteCollapse.handleTextPaste(ev);
            }}
            onInput={(ev) => {
              setFocused(true);
              promptHistory.resetHistoryCursor();
              syncCursor(ev.currentTarget);
              setText(ev.currentTarget.value);
              adjustHeight();
            }}
            onCursorSync={syncCursor}
            onScroll={(top) => setTextareaScrolled(top > 0)}
            onKeyDown={onKeyDown}
            onCompositionStart={() => { composing = true; setImeComposing(true); }}
            onCompositionEnd={(ev) => {
              composing = false;
              setImeComposing(false);
              syncCursor(ev.currentTarget);
              setText(ev.currentTarget.value);
            }}
            onFocus={(el) => { setFocused(true); syncCursor(el); }}
            onBlur={() => { composing = false; setImeComposing(false); setFocused(false); }}
          />

          <ComposerEnhancePreview
            state={enhanceState()}
            error={enhanceError()}
            enhancing={enhancing()}
            onRegenerate={() => void onEnhance()}
            onAccept={acceptEnhance}
            onDiscard={() => { setEnhanceState(null); setEnhanceError(null); }}
          />

          <ComposerBottomToolbar
            workspaceReady={Boolean(workspace.rootDir || (isWorkSurface() && defaultWorkspaceDir()))}
            hasRootDir={Boolean(workspace.rootDir)}
            skillActive={Boolean(selectedSkill())}
            sandboxMode={sandbox.mode()}
            runtime={sessionRuntimeForID(sessionID())}
            canEnhance={Boolean(text().trim())}
            enhancing={enhancing()}
            choosingFolder={choosingFolder()}
            switchingSandbox={sandbox.switching()}
            busy={busy()}
            sessionID={sessionID()}
            directory={sessionDirectory(sessionID()) || workspace.rootDir}
            forking={forking()}
            modelPickerRequest={modelPickerRequest()}
            canSend={canSend()}
            canSteer={canSteer()}
            canSpawnSubtask={Boolean(text().trim() || pasteCollapse.pastes().length > 0 || contextAttach.contexts().length > 0 || folderRefs.folders().length > 0)}
            sending={sending()}
            spawningSubtask={spawningSubtask()}
            stopping={stopping()}
            sendShortcut={appSettings.sendShortcut}
            onAttach={() => fileInputRef?.click()}
            onOpenSkills={() => openSkillsBrowser(selectedSkill()?.key)}
            onOpenCodeSearch={() => setCodeSearchOpen(true)}
            onOpenConvoy={() => setConvoyOpen(true)}
            onSwitchSandbox={(m, onlyHere) => void sandbox.toggle(m, onlyHere)}
            onToggleEngine={() => void switchActiveSessionEngine(sessionRuntimeForID(sessionID()) === "native" ? "opencode" : "native")}
            onEnhance={() => void onEnhance()}
            onChooseFolder={() => void chooseFolder()}
            onFork={onFork}
            onSend={() => void onSend()}
            onQueueSend={() => void onSend("queue")}
            onSteerSend={() => void onSend("steer")}
            onSpawnSubtask={() => void onSpawnSubtask()}
            onStop={() => void onStop()}
            onInsertDictation={insertMention}
            onMediaNotice={(msg) => imgAttach.setNotice(msg)}
          />
        </div>
        <Show when={!workspace.rootDir && !(isWorkSurface() && defaultWorkspaceDir())}>
          <p class="mt-2 px-1 text-xs text-[var(--text-faint)]">{t("timeline.selectFolderHint")}</p>
        </Show>
      </div>
      <Suspense>
        <Show when={createMemo<boolean>((prev) => prev || codeSearchOpen(), false)()}>
          <CodeSearchModal
            open={codeSearchOpen()}
            directory={sessionDirectory(sessionID()) || workspace.rootDir}
            onClose={() => setCodeSearchOpen(false)}
            onSelectCode={insertCodeReference}
            onSelectSession={insertSessionReference}
          />
        </Show>
        <Show when={createMemo<boolean>((prev) => prev || convoyOpen(), false)()}>
          <ConvoyModal
            open={convoyOpen()}
            directory={sessionDirectory(sessionID()) || workspace.rootDir}
            onClose={() => setConvoyOpen(false)}
          />
        </Show>
      </Suspense>
    </div>
  );
}
