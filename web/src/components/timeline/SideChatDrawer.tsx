// web/src/components/timeline/SideChatDrawer.tsx
// Non-intrusive read-only side-chat drawer beside the active session timeline.
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { Check, Copy, MessagesSquare, Quote, Send, Square, Trash2, X } from "lucide-solid";
import { t } from "../../i18n";
import {
  cancelSideChat,
  clearSessionSideChat,
  clearSideChatQuote,
  closeSideChat,
  isSideChatBusy,
  sideChatEntriesFor,
  sideChatOpen,
  sideChatQuote,
  submitSideChatQuestion,
  workspace,
} from "../../store/workspace";
import MarkdownView from "./MarkdownView";

function formatBytesKB(bytes: number): string {
  if (bytes < 1024) return `${bytes} B`;
  return `${(bytes / 1024).toFixed(1)} KB`;
}

export default function SideChatDrawer() {
  const [draft, setDraft] = createSignal("");
  const [copiedID, setCopiedID] = createSignal<string | null>(null);
  let inputRef: HTMLTextAreaElement | undefined;
  let scrollRef: HTMLDivElement | undefined;
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  const sessionID = createMemo(() => workspace.activeSessionID);
  const entries = createMemo(() => sideChatEntriesFor(sessionID()));
  const busy = createMemo(() => isSideChatBusy(sessionID()));

  const selectedModel = createMemo(() => {
    const sid = sessionID();
    const ai = sid ? workspace.aiBySession[sid] : undefined;
    if (ai?.model?.modelID) {
      return { providerID: ai.model.providerID, modelID: ai.model.modelID };
    }
    if (workspace.defaultAI.model?.modelID) {
      return {
        providerID: workspace.defaultAI.model.providerID,
        modelID: workspace.defaultAI.model.modelID,
      };
    }
    return undefined;
  });

  const lastModelLabel = createMemo(() => {
    const list = entries();
    for (let i = list.length - 1; i >= 0; i--) {
      if (list[i].modelID) {
        return list[i].providerID ? `${list[i].providerID}/${list[i].modelID}` : list[i].modelID!;
      }
    }
    const sel = selectedModel();
    if (sel?.modelID) {
      return sel.providerID ? `${sel.providerID}/${sel.modelID}` : sel.modelID;
    }
    return t("timeline.sideChatDefaultModel");
  });

  createEffect(() => {
    sessionID();
    setDraft("");
  });

  createEffect(() => {
    if (!sideChatOpen()) return;
    queueMicrotask(() => inputRef?.focus());
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        ev.preventDefault();
        closeSideChat();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown));
  });

  createEffect(() => {
    if (!sideChatOpen()) return;
    sessionID();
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
  });

  const handleSend = async () => {
    const sid = sessionID();
    if (!sid || busy()) return;
    const text = draft().trim();
    const quote = sideChatQuote();
    if (!text && !quote) return;
    const model = selectedModel();
    setDraft("");
    await submitSideChatQuestion(sid, text, {
      providerID: model?.providerID,
      modelID: model?.modelID,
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

  return (
    <Show when={sideChatOpen() && sessionID()}>
      {(sid) => (
        <aside
          data-hoxi-side-chat-drawer="true"
          aria-label={t("timeline.sideChatTitle")}
          class="absolute top-2 right-2 bottom-2 z-30 flex w-[min(420px,calc(100%-16px))] flex-col overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)]/98 shadow-2xl backdrop-blur-md"
        >
          <div class="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)] px-3.5 py-2.5">
            <div class="flex min-w-0 items-center gap-2">
              <MessagesSquare size={15} class="shrink-0 text-[var(--accent-primary)]" />
              <div class="min-w-0">
                <div class="flex items-center gap-1.5">
                  <span class="truncate text-[13px] font-semibold text-[var(--text-primary)]">
                    {t("timeline.sideChatTitle")}
                  </span>
                  <span class="rounded-full border border-[var(--border-subtle)] bg-[var(--bg-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-secondary)]">
                    {t("timeline.sideChatReadOnlyBadge")}
                  </span>
                </div>
                <div class="truncate text-[11px] text-[var(--text-muted)]">
                  {t("timeline.sideChatModelHint", { model: lastModelLabel() })}
                </div>
              </div>
            </div>
            <div class="flex shrink-0 items-center gap-1">
              <Show when={entries().length > 0}>
                <button
                  type="button"
                  onClick={() => clearSessionSideChat(sid())}
                  title={t("timeline.sideChatClear")}
                  class="inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  <Trash2 size={13.5} />
                </button>
              </Show>
              <button
                type="button"
                onClick={closeSideChat}
                title={t("common.close")}
                class="inline-flex h-7 w-7 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
              >
                <X size={14} />
              </button>
            </div>
          </div>

          <div ref={scrollRef} class="flex-1 space-y-3 overflow-y-auto px-3.5 py-3 text-[12.5px]">
            <Show
              when={entries().length > 0}
              fallback={
                <div class="rounded-xl border border-dashed border-[var(--border-subtle)] bg-[var(--bg-surface)]/50 p-3.5 text-[12px] leading-relaxed text-[var(--text-secondary)]">
                  {t("timeline.sideChatEmptyHint")}
                </div>
              }
            >
              <For each={entries()}>
                {(entry) => (
                  <div class="space-y-2">
                    <div class="ml-6 rounded-xl bg-[var(--accent-surface)]/75 px-3 py-2 text-[var(--text-primary)]">
                      <Show when={entry.quote}>
                        {(q) => (
                          <div class="mb-1.5 line-clamp-3 border-l-2 border-[var(--accent-primary)]/60 pl-2 text-[11px] text-[var(--text-secondary)]">
                            {q()}
                          </div>
                        )}
                      </Show>
                      <div class="whitespace-pre-wrap break-words">
                        {entry.question || t("timeline.sideChatExplainQuote")}
                      </div>
                    </div>

                    <div class="mr-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-surface)] px-3 py-2.5">
                      <Show when={entry.status === "pending"}>
                        <div class="flex items-center gap-2 text-[12px] text-[var(--text-muted)]">
                          <span class="inline-block h-2 w-2 animate-pulse rounded-full bg-[var(--accent-primary)]" />
                          <span>{t("timeline.sideChatThinking")}</span>
                        </div>
                      </Show>
                      <Show when={entry.status === "error"}>
                        <div class="text-[12px] text-[var(--danger-text)]">
                          {entry.error || t("timeline.modelRequestFailed")}
                        </div>
                      </Show>
                      <Show when={entry.status === "answered" && entry.answer}>
                        {(ans) => (
                          <div class="space-y-2">
                            <div class="prose-sm max-w-none break-words text-[var(--text-primary)]">
                              <MarkdownView content={ans()} density="compact" readOnly />
                            </div>
                            <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)]/70 pt-1.5 text-[10.5px] text-[var(--text-muted)]">
                              <span class="truncate">
                                <Show when={entry.snapshot}>
                                  {(snap) =>
                                    t("timeline.sideChatSnapshotMeta", {
                                      included: snap().turnsIncluded,
                                      total: snap().totalTurns,
                                      size: formatBytesKB(snap().bytes),
                                    })
                                  }
                                </Show>
                              </span>
                              <button
                                type="button"
                                onClick={() => void handleCopy(entry.id, ans())}
                                class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                              >
                                <Show when={copiedID() === entry.id} fallback={<Copy size={11} />}>
                                  <Check size={11} class="text-[var(--ok-text)]" />
                                </Show>
                                <span>{copiedID() === entry.id ? t("common.copied") : t("common.copy")}</span>
                              </button>
                            </div>
                          </div>
                        )}
                      </Show>
                    </div>
                  </div>
                )}
              </For>
            </Show>
          </div>

          <div class="border-t border-[var(--border-subtle)] bg-[var(--bg-surface)]/80 p-2.5">
            <Show when={sideChatQuote()}>
              {(q) => (
                <div class="mb-2 flex items-start gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2.5 py-1.5 text-[11px] text-[var(--text-secondary)]">
                  <Quote size={12} class="mt-0.5 shrink-0 text-[var(--accent-primary)]" />
                  <span class="line-clamp-2 flex-1 break-words">{q()}</span>
                  <button
                    type="button"
                    onClick={clearSideChatQuote}
                    class="shrink-0 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                  >
                    <X size={12} />
                  </button>
                </div>
              )}
            </Show>
            <div class="flex items-end gap-1.5">
              <textarea
                ref={inputRef}
                rows={2}
                value={draft()}
                onInput={(ev) => setDraft(ev.currentTarget.value)}
                onKeyDown={(ev) => {
                  if (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing) {
                    ev.preventDefault();
                    void handleSend();
                  }
                }}
                placeholder={t("timeline.sideChatPlaceholder")}
                class="min-h-[42px] max-h-[120px] flex-1 resize-none rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-canvas)] px-2.5 py-2 text-[12.5px] text-[var(--text-primary)] placeholder:text-[var(--text-muted)] focus:border-[var(--accent-primary)] focus:outline-none"
              />
              <Show
                when={busy()}
                fallback={
                  <button
                    type="button"
                    disabled={!draft().trim() && !sideChatQuote()}
                    onClick={() => void handleSend()}
                    title={t("timeline.sideChatSend")}
                    class="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-[var(--accent-primary)] text-[var(--accent-foreground)] transition-opacity disabled:opacity-40 cursor-pointer disabled:cursor-not-allowed"
                  >
                    <Send size={14} />
                  </button>
                }
              >
                <button
                  type="button"
                  onClick={() => cancelSideChat(sid())}
                  title={t("common.cancel")}
                  class="inline-flex h-9 w-9 shrink-0 items-center justify-center rounded-xl bg-[var(--danger-surface)] text-[var(--danger-text)] cursor-pointer"
                >
                  <Square size={13} />
                </button>
              </Show>
            </div>
          </div>
        </aside>
      )}
    </Show>
  );
}
