// web/src/components/timeline/SideChatDrawer.tsx
// Non-intrusive read-only side-chat drawer beside the active session timeline.
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  AlertCircle,
  AlertTriangle,
  ArrowUp,
  ArrowUpRight,
  Check,
  Copy,
  Eye,
  GitBranch,
  LoaderCircle,
  MessageCircle,
  Quote,
  RotateCcw,
  Sparkles,
  Square,
  Trash2,
  Workflow,
  X,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  appSettings,
  cancelSideChat,
  clearSessionSideChat,
  clearSideChatQuote,
  closeSideChat,
  formatSideChatModelDisplay,
  isSideChatBusy,
  openProviderModal,
  resolveSideChatModelState,
  retrySideChatEntry,
  sessionDirectory,
  sideChatEntriesFor,
  sideChatOpen,
  sideChatQuote,
  spawnBackgroundSubtask,
  submitSideChatQuestion,
  workspace,
} from "../../store/workspace";
import { ProviderIcon } from "../icons";
import { Presence } from "../motion/Presence";
import { createIMECompositionGuard } from "./composer-keyboard";
import MarkdownView from "./MarkdownView";
import SideChatModelPicker from "./SideChatModelPicker";

const isMac =
  typeof navigator !== "undefined" &&
  /Mac|iPhone|iPad|iPod/i.test(navigator.platform || navigator.userAgent);

function formatBytesKB(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  return `${(bytes / 1024).toFixed(1)} KB`;
}

function formatDuration(ms: number): string {
  if (ms < 1000) return `${Math.max(1, Math.round(ms))}ms`;
  return `${(ms / 1000).toFixed(1)}s`;
}

export default function SideChatDrawer() {
  const [draft, setDraft] = createSignal("");
  const [copiedID, setCopiedID] = createSignal<string | null>(null);
  const [promotedID, setPromotedID] = createSignal<string | null>(null);
  const [promotingID, setPromotingID] = createSignal<string | null>(null);
  const [pickerOpenRequest, setPickerOpenRequest] = createSignal(0);
  const [retainedSessionID, setRetainedSessionID] = createSignal<string | null>(
    workspace.activeSessionID
  );
  let inputRef: HTMLTextAreaElement | undefined;
  let scrollRef: HTMLDivElement | undefined;
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let promoteTimer: ReturnType<typeof setTimeout> | undefined;
  const imeGuard = createIMECompositionGuard();

  createEffect(() => {
    if (workspace.activeSessionID) {
      setRetainedSessionID(workspace.activeSessionID);
    }
  });

  const sessionID = createMemo(() => workspace.activeSessionID);
  const drawerSessionID = createMemo(() => sessionID() ?? retainedSessionID());
  const isVisible = createMemo(() => Boolean(sideChatOpen() && sessionID()));
  const entries = createMemo(() => sideChatEntriesFor(drawerSessionID()));
  const busy = createMemo(() => isSideChatBusy(drawerSessionID()));
  const modelState = createMemo(() => resolveSideChatModelState(drawerSessionID()));

  const adjustHeight = () => {
    if (!inputRef) return;
    inputRef.style.height = "auto";
    inputRef.style.height = `${Math.min(136, Math.max(38, inputRef.scrollHeight))}px`;
  };

  createEffect(() => {
    sessionID();
    imeGuard.reset();
    setDraft("");
    queueMicrotask(adjustHeight);
  });

  createEffect(() => {
    if (!isVisible()) {
      imeGuard.reset();
      return;
    }
    const raf = requestAnimationFrame(() => {
      adjustHeight();
      inputRef?.focus();
    });
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !imeGuard.isIMEKeyEvent(ev) && !ev.defaultPrevented && !appSettings.modalOpen) {
        ev.preventDefault();
        closeSideChat();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    onCleanup(() => {
      cancelAnimationFrame(raf);
      window.removeEventListener("keydown", onKeyDown);
    });
  });

  createEffect(() => {
    if (!isVisible()) return;
    drawerSessionID();
    const list = entries();
    const last = list[list.length - 1];
    // Track list length + last entry status/answer length so arrival of an answer scrolls into view.
    list.length;
    last?.status;
    last?.answer?.length;
    last?.error?.length;
    queueMicrotask(() => {
      if (scrollRef) scrollRef.scrollTop = scrollRef.scrollHeight;
    });
  });

  onCleanup(() => {
    if (copyTimer) clearTimeout(copyTimer);
    if (promoteTimer) clearTimeout(promoteTimer);
  });

  const starterPrompts = createMemo(() => [
    { icon: Sparkles, text: t("timeline.sideChatStarterProgress") },
    { icon: AlertCircle, text: t("timeline.sideChatStarterError") },
    { icon: GitBranch, text: t("timeline.sideChatStarterDesign") },
  ]);

  const applyStarter = (promptText: string) => {
    setDraft(promptText);
    requestAnimationFrame(() => {
      adjustHeight();
      if (inputRef) {
        inputRef.focus();
        inputRef.setSelectionRange(promptText.length, promptText.length);
      }
    });
  };

  const handleSend = async () => {
    const sid = sessionID();
    if (!sid || busy()) return;
    const text = draft().trim();
    const quote = sideChatQuote();
    if (!text && !quote) return;
    const state = modelState();
    if (!state.supported) {
      setPickerOpenRequest((n) => n + 1);
      return;
    }
    setDraft("");
    queueMicrotask(adjustHeight);
    await submitSideChatQuestion(sid, text, {
      providerID: state.model?.providerID,
      modelID: state.model?.modelID,
      runtime: state.runtime,
    });
  };

  const handleRetry = async (entryID: string) => {
    const sid = sessionID();
    if (!sid || busy()) return;
    const state = modelState();
    if (!state.supported) {
      setPickerOpenRequest((n) => n + 1);
      return;
    }
    await retrySideChatEntry(sid, entryID, {
      providerID: state.model?.providerID,
      modelID: state.model?.modelID,
      runtime: state.runtime,
    });
  };

  const handleCopy = async (id: string, text: string) => {
    try {
      await navigator.clipboard.writeText(text);
      setCopiedID(id);
      if (copyTimer) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => setCopiedID(null), 1200);
    } catch {
      /* ignore clipboard error */
    }
  };

  const handlePromoteToSubtask = async (id: string, question: string, answer: string) => {
    const activeSid = sessionID();
    if (!activeSid || promotingID()) return;
    const dir = sessionDirectory(activeSid) || workspace.rootDir;
    if (!dir) return;
    const promptBody = question.trim()
      ? `${question.trim()}\n\nReference context:\n${answer.trim()}`
      : answer.trim();
    setPromotingID(id);
    try {
      await spawnBackgroundSubtask(promptBody, activeSid, dir);
      setPromotedID(id);
      if (promoteTimer) clearTimeout(promoteTimer);
      promoteTimer = setTimeout(() => setPromotedID(null), 1800);
    } catch (err) {
      console.error("promote side-chat to subtask failed:", err);
    } finally {
      setPromotingID(null);
    }
  };

  const modelNoticeText = createMemo(() => {
    const state = modelState();
    if (state.supported) return null;
    switch (state.issue) {
      case "no-providers":
        return t("timeline.sideChatModelNoProvidersNotice");
      case "disconnected":
        return t("timeline.sideChatModelDisconnectedNotice");
      default:
        return t("timeline.sideChatModelPickNeededNotice");
    }
  });

  const canSend = createMemo(() => Boolean(draft().trim() || sideChatQuote()));

  return (
    <Presence when={isVisible()}>
      {(state) => (
        <Show when={drawerSessionID()}>
          {(sid) => (
            <aside
              data-hoxi-side-chat-drawer="true"
              data-state={state()}
              aria-label={t("timeline.sideChatTitle")}
              class="hoxi-side-drawer absolute top-3 right-3 bottom-3 z-40 flex w-[min(436px,calc(100%-24px))] flex-col overflow-hidden rounded-2xl border border-[var(--border-strong)]/80 bg-[var(--bg-panel)]"
            >
              {/* Crisp Header */}
              <header class="flex shrink-0 items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-panel)]/95 px-4 py-3 backdrop-blur-md">
                <div class="flex min-w-0 items-center gap-2.5">
                  <div class="flex h-7 w-7 shrink-0 items-center justify-center rounded-xl border border-[var(--accent-border)]/70 bg-[var(--accent-surface)] text-[var(--accent-primary)]">
                    <MessageCircle size={14} strokeWidth={2.1} />
                  </div>
                  <div class="flex min-w-0 items-center gap-2">
                    <span class="truncate text-[13.5px] font-semibold tracking-[-0.01em] text-[var(--text-primary)]">
                      {t("timeline.sideChatTitle")}
                    </span>
                    <span
                      title={t("timeline.sideChatReadOnlyTooltip")}
                      class="inline-flex shrink-0 items-center gap-1 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2 py-0.5 text-[10.5px] font-medium text-[var(--text-secondary)]"
                    >
                      <Eye size={10.5} class="opacity-75" />
                      <span>{t("timeline.sideChatReadOnlyBadge")}</span>
                    </span>
                  </div>
                </div>
                <div class="flex shrink-0 items-center gap-1">
                  <Show when={entries().length > 0}>
                    <button
                      type="button"
                      onClick={() => clearSessionSideChat(sid())}
                      title={t("timeline.sideChatClear")}
                      aria-label={t("timeline.sideChatClear")}
                      class="hoxi-press inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--danger-surface)] hover:text-[var(--danger-text)] cursor-pointer"
                    >
                      <Trash2 size={13.5} />
                    </button>
                  </Show>
                  <button
                    type="button"
                    onClick={closeSideChat}
                    title={`${t("common.close")} (Esc)`}
                    aria-label={t("common.close")}
                    class="hoxi-press inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <X size={14.5} />
                  </button>
                </div>
              </header>

              {/* Recessed Conversation Well */}
              <div
                ref={scrollRef}
                class="inspector-scroll min-h-0 flex-1 overflow-y-auto bg-[var(--bg-canvas)]/45 px-4 py-4"
              >
                <Show
                  when={entries().length > 0}
                  fallback={
                    <div class="flex min-h-full flex-col items-center justify-center py-6 text-center">
                      <div class="mb-3.5 flex h-12 w-12 items-center justify-center rounded-2xl border border-[var(--accent-border)]/70 bg-[var(--accent-surface)] text-[var(--accent-primary)] shadow-[var(--elevation-1)]">
                        <MessageCircle size={21} strokeWidth={1.9} />
                      </div>
                      <h3 class="text-[14px] font-semibold tracking-[-0.01em] text-[var(--text-primary)]">
                        {t("timeline.sideChatEmptyTitle")}
                      </h3>
                      <p class="mt-1.5 max-w-[312px] text-balance text-[12px] leading-relaxed text-[var(--text-muted)]">
                        {t("timeline.sideChatEmptyHint")}
                      </p>

                      <div class="mt-5 w-full max-w-[348px] space-y-1.5">
                        <For each={starterPrompts()}>
                          {(starter) => {
                            const StarterIcon = starter.icon;
                            return (
                              <button
                                type="button"
                                onClick={() => applyStarter(starter.text)}
                                class="hoxi-press group flex w-full items-center justify-between gap-2.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-2 text-left text-[12px] text-[var(--text-secondary)] shadow-[var(--elevation-1)] hover:border-[var(--accent-border)] hover:text-[var(--text-primary)] cursor-pointer"
                              >
                                <span class="flex min-w-0 items-center gap-2">
                                  <StarterIcon
                                    size={13}
                                    class="shrink-0 text-[var(--text-faint)] transition-colors group-hover:text-[var(--accent-primary)]"
                                  />
                                  <span class="truncate">{starter.text}</span>
                                </span>
                                <ArrowUpRight
                                  size={12.5}
                                  class="shrink-0 text-[var(--text-faint)] opacity-0 transition-opacity group-hover:opacity-80"
                                />
                              </button>
                            );
                          }}
                        </For>
                      </div>

                      <div class="mt-5 flex flex-wrap items-center justify-center gap-x-2.5 gap-y-1 text-[11px] text-[var(--text-faint)]">
                        <span class="inline-flex items-center gap-1">
                          <kbd class="hoxi-kbd">{isMac ? "⌘/" : "Ctrl+/"}</kbd>
                          <span>{t("timeline.sideChatHintToggle")}</span>
                        </span>
                        <span class="opacity-50">·</span>
                        <span>{t("timeline.sideChatHintSelectQuote")}</span>
                      </div>
                    </div>
                  }
                >
                  <div class="space-y-4">
                    <For each={entries()}>
                      {(entry) => {
                        const modelDisplay = () =>
                          formatSideChatModelDisplay(entry.providerID, entry.modelID);
                        return (
                          <div class="space-y-2.5">
                            {/* User Bubble */}
                            <div class="hoxi-item-enter flex justify-end pl-7">
                              <div class="max-w-full rounded-2xl rounded-br-md border border-[var(--accent-border)]/55 bg-[var(--accent-surface)] px-3.5 py-2.5 text-[13px] leading-[1.6] text-[var(--text-primary)] selectable-text">
                                <Show when={entry.quote}>
                                  {(q) => (
                                    <div class="mb-2 rounded-r-lg rounded-l-[3px] border-l-2 border-[var(--accent-primary)]/75 bg-[var(--bg-panel)]/70 px-2.5 py-1.5 text-[11.5px] leading-snug text-[var(--text-secondary)]">
                                      <span class="line-clamp-3 break-words">{q()}</span>
                                    </div>
                                  )}
                                </Show>
                                <div class="whitespace-pre-wrap break-words">
                                  {entry.question || t("timeline.sideChatExplainQuote")}
                                </div>
                              </div>
                            </div>

                            {/* Assistant Card */}
                            <div class="hoxi-item-enter pr-2">
                              <div class="rounded-2xl rounded-tl-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3.5 py-3 shadow-[var(--elevation-1)]">
                                <Show when={entry.status === "pending"}>
                                  <div class="flex items-center gap-2.5 py-0.5 text-[12px] text-[var(--text-secondary)]">
                                    <LoaderCircle
                                      size={14}
                                      class="shrink-0 animate-spin text-[var(--accent-primary)]"
                                    />
                                    <div class="min-w-0 flex-1">
                                      <div class="truncate font-medium text-[var(--text-primary)]">
                                        {t("timeline.sideChatThinking")}
                                      </div>
                                      <Show when={entry.modelID}>
                                        <div class="mt-0.5 flex items-center gap-1.5 text-[11px] text-[var(--text-muted)]">
                                          <Show when={entry.providerID}>
                                            {(pid) => (
                                              <ProviderIcon id={pid()} class="h-3 w-3 shrink-0" />
                                            )}
                                          </Show>
                                          <span class="truncate">{modelDisplay().modelName}</span>
                                        </div>
                                      </Show>
                                    </div>
                                  </div>
                                </Show>

                                <Show when={entry.status === "error"}>
                                  <div class="space-y-2.5">
                                    <div class="flex items-start gap-2 text-[12px] leading-relaxed text-[var(--danger-text)]">
                                      <AlertCircle size={14} class="mt-0.5 shrink-0" />
                                      <span class="min-w-0 flex-1 break-words selectable-text">
                                        {entry.error || t("timeline.modelRequestFailed")}
                                      </span>
                                    </div>
                                    <div class="flex items-center justify-end">
                                      <button
                                        type="button"
                                        disabled={busy()}
                                        onClick={() => void handleRetry(entry.id)}
                                        class="hoxi-press inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2.5 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] disabled:opacity-40 cursor-pointer"
                                      >
                                        <RotateCcw size={11} />
                                        <span>{t("timeline.sideChatRetry")}</span>
                                      </button>
                                    </div>
                                  </div>
                                </Show>

                                <Show when={entry.status === "answered" && entry.answer}>
                                  {(ans) => (
                                    <div class="space-y-2.5">
                                      <div class="prose-sm max-w-none break-words text-[13px] leading-[1.65] text-[var(--text-primary)] selectable-text">
                                        <MarkdownView content={ans()} density="compact" readOnly />
                                      </div>
                                      <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)]/70 pt-2 text-[10.5px] text-[var(--text-muted)]">
                                        <div class="flex min-w-0 items-center gap-1.5">
                                          <Show when={entry.providerID}>
                                            {(pid) => (
                                              <ProviderIcon
                                                id={pid()}
                                                class="h-3 w-3 shrink-0 opacity-85"
                                              />
                                            )}
                                          </Show>
                                          <Show when={entry.modelID}>
                                            <span
                                              class="truncate font-medium text-[var(--text-secondary)]"
                                              title={modelDisplay().fullKey}
                                            >
                                              {modelDisplay().modelName}
                                            </span>
                                          </Show>
                                          <Show when={entry.durationMs && entry.durationMs > 0}>
                                            <span class="shrink-0 opacity-50">·</span>
                                            <span class="shrink-0 tabular-nums">
                                              {formatDuration(entry.durationMs!)}
                                            </span>
                                          </Show>
                                          <Show when={entry.snapshot}>
                                            {(snap) => (
                                              <>
                                                <span class="shrink-0 opacity-50">·</span>
                                                <span
                                                  class="shrink-0 tabular-nums"
                                                  title={t("timeline.sideChatSnapshotMeta", {
                                                    included: snap().turnsIncluded,
                                                    total: snap().totalTurns,
                                                    size: formatBytesKB(snap().bytes),
                                                  })}
                                                >
                                                  {t("timeline.sideChatSnapshotShort", {
                                                    included: snap().turnsIncluded,
                                                    total: snap().totalTurns,
                                                  })}
                                                </span>
                                              </>
                                            )}
                                          </Show>
                                        </div>
                                        <div class="flex shrink-0 items-center gap-1">
                                          <button
                                            type="button"
                                            disabled={promotingID() === entry.id}
                                            title={t("timeline.sideChatPromoteSubtaskTooltip")}
                                            onClick={() => void handlePromoteToSubtask(entry.id, entry.question, ans())}
                                            class="hoxi-press inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-50 cursor-pointer"
                                          >
                                            <Show
                                              when={promotingID() !== entry.id}
                                              fallback={<LoaderCircle size={11} class="animate-spin" />}
                                            >
                                              <Show
                                                when={promotedID() === entry.id}
                                                fallback={<Workflow size={11} />}
                                              >
                                                <Check size={11} class="text-[var(--ok-text)]" />
                                              </Show>
                                            </Show>
                                            <span>
                                              {promotedID() === entry.id
                                                ? t("timeline.sideChatPromoteSubtaskDone")
                                                : t("timeline.sideChatPromoteSubtask")}
                                            </span>
                                          </button>
                                          <button
                                            type="button"
                                            onClick={() => void handleCopy(entry.id, ans())}
                                            class="hoxi-press inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                                          >
                                            <Show
                                              when={copiedID() === entry.id}
                                              fallback={<Copy size={11} />}
                                            >
                                              <Check size={11} class="text-[var(--ok-text)]" />
                                            </Show>
                                            <span>
                                              {copiedID() === entry.id
                                                ? t("common.copied")
                                                : t("common.copy")}
                                            </span>
                                          </button>
                                        </div>
                                      </div>
                                    </div>
                                  )}
                                </Show>
                              </div>
                            </div>
                          </div>
                        );
                      }}
                    </For>
                  </div>
                </Show>
              </div>

              {/* Unified Glass Composer Footer */}
              <div
                data-side-chat-footer="true"
                class="shrink-0 border-t border-[var(--border-subtle)] bg-[var(--bg-panel)] p-3"
              >
                <Show when={modelNoticeText()}>
                  {(notice) => (
                    <div class="mb-2 flex items-center justify-between gap-2 rounded-xl border border-[var(--warn-border)] bg-[var(--warn-surface)] px-2.5 py-1.5 text-[11.5px] text-[var(--warn-text)]">
                      <span class="flex min-w-0 flex-1 items-start gap-1.5 leading-snug">
                        <AlertTriangle size={13} class="mt-0.5 shrink-0" />
                        <span class="min-w-0 break-words">{notice()}</span>
                      </span>
                      <Show when={modelState().issue === "no-providers"}>
                        <button
                          type="button"
                          onClick={() => openProviderModal()}
                          class="hoxi-press shrink-0 rounded-md border border-[var(--warn-border)] bg-[var(--bg-panel)]/85 px-2 py-0.5 text-[11px] font-medium text-[var(--warn-text)] hover:bg-[var(--bg-panel)] cursor-pointer"
                        >
                          {t("timeline.sideChatModelConfigureBtn")}
                        </button>
                      </Show>
                    </div>
                  )}
                </Show>

                <div class="chat-composer-glass flex flex-col rounded-2xl px-3 pt-2.5 pb-2">
                  <Show when={sideChatQuote()}>
                    {(q) => (
                      <div class="mb-2 flex items-start gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/85 px-2.5 py-1.5 text-[11.5px] text-[var(--text-secondary)]">
                        <Quote size={12} class="mt-0.5 shrink-0 text-[var(--accent-primary)]" />
                        <span class="line-clamp-2 flex-1 break-words leading-snug">{q()}</span>
                        <button
                          type="button"
                          onClick={clearSideChatQuote}
                          aria-label={t("common.close")}
                          class="shrink-0 rounded p-0.5 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          <X size={12} />
                        </button>
                      </div>
                    )}
                  </Show>

                  <textarea
                    ref={inputRef}
                    rows={1}
                    value={draft()}
                    onInput={(ev) => {
                      setDraft(ev.currentTarget.value);
                      adjustHeight();
                    }}
                    onCompositionStart={() => imeGuard.onCompositionStart()}
                    onCompositionEnd={(ev) => {
                      imeGuard.onCompositionEnd();
                      setDraft(ev.currentTarget.value);
                      adjustHeight();
                    }}
                    onBlur={() => imeGuard.reset()}
                    onKeyDown={(ev) => {
                      if (imeGuard.isIMEKeyEvent(ev)) return;
                      if (ev.key === "Enter" && !ev.shiftKey) {
                        ev.preventDefault();
                        void handleSend();
                      }
                    }}
                    placeholder={t("timeline.sideChatInputPlaceholder")}
                    class="block min-h-[38px] max-h-[136px] w-full resize-none bg-transparent text-[13px] leading-[1.6] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none selectable-text"
                  />

                  <div class="mt-1.5 flex items-center justify-between gap-2">
                    <SideChatModelPicker
                      sessionID={sid()}
                      openRequest={pickerOpenRequest()}
                      disabled={busy()}
                      onPicked={() => queueMicrotask(() => inputRef?.focus())}
                    />

                    <div class="flex shrink-0 items-center gap-1.5">
                      <Show
                        when={busy()}
                        fallback={
                          <button
                            type="button"
                            disabled={!canSend()}
                            onClick={() => void handleSend()}
                            title={`${t("timeline.sideChatSend")} (Enter)`}
                            aria-label={t("timeline.sideChatSend")}
                            class="hoxi-press inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full bg-[var(--accent-primary)] text-[var(--accent-foreground)] shadow-xs hover:opacity-90 disabled:opacity-30 disabled:cursor-not-allowed cursor-pointer"
                          >
                            <ArrowUp size={15} strokeWidth={2.5} />
                          </button>
                        }
                      >
                        <button
                          type="button"
                          onClick={() => cancelSideChat(sid())}
                          title={t("common.cancel")}
                          aria-label={t("common.cancel")}
                          class="hoxi-press inline-flex h-7 w-7 shrink-0 items-center justify-center rounded-full border border-[var(--danger-border)]/70 bg-[var(--danger-surface)] text-[var(--danger-text)] hover:brightness-95 cursor-pointer"
                        >
                          <Square size={10} class="fill-current" />
                        </button>
                      </Show>
                    </div>
                  </div>
                </div>
              </div>
            </aside>
          )}
        </Show>
      )}
    </Presence>
  );
}
