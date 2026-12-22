// web/src/components/approval/QuestionDock.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, onMount, Show } from "solid-js";
import { Check, Clock, HelpCircle, LoaderCircle, MessageSquarePlus } from "lucide-solid";
import type { QuestionInfo, QuestionRequest } from "../../services/sse-types";
import {
  appSettings,
  errorMessageOf,
  rejectQuestionRequest,
  replyQuestionRequest,
  sideChatOpen,
  turnUndoModal,
  workspace,
} from "../../store/workspace";
import { formatApprovalCountdown } from "./ApprovalCardPreviews";
import { extractPlanPreview, PlanConsentPreviewCard } from "./plan-consent-preview";
import { t } from "../../i18n";

/**
 * Ported from kilocode QuestionDock.tsx:
 * Renders interactive single/multi-choice questions (`question.asked`)
 * inline above the Composer with multi-tab navigation and custom write-in support.
 */
export default function QuestionDock(props: {
  request: QuestionRequest;
  enableKeyboardShortcuts?: boolean;
}) {
  const questions = createMemo<QuestionInfo[]>(() => props.request.questions ?? []);
  const [activeTab, setActiveTab] = createSignal(0);
  const [selectedByIdx, setSelectedByIdx] = createSignal<Record<number, string[]>>({});
  const [customByIdx, setCustomByIdx] = createSignal<Record<number, string>>({});
  const [showCustomByIdx, setShowCustomByIdx] = createSignal<Record<number, boolean>>({});
  const [sending, setSending] = createSignal(false);
  const [rejecting, setRejecting] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());
  let advanceTimer: ReturnType<typeof setTimeout> | undefined;

  createEffect(() => {
    const exp = Number(props.request.expiresAt ?? 0);
    if (!exp) return;
    setNowMs(Date.now());
    const timer = window.setInterval(() => setNowMs(Date.now()), 1000);
    onCleanup(() => window.clearInterval(timer));
  });

  const remainingSeconds = createMemo(() => {
    const exp = Number(props.request.expiresAt ?? 0);
    if (!exp) return null;
    return Math.max(0, Math.ceil((exp - nowMs()) / 1000));
  });

  const clearAdvanceTimer = () => {
    if (advanceTimer !== undefined) {
      clearTimeout(advanceTimer);
      advanceTimer = undefined;
    }
  };
  onCleanup(clearAdvanceTimer);

  const currentQuestion = createMemo<QuestionInfo | undefined>(
    () => questions()[activeTab()]
  );

  const selectedFor = (idx: number): string[] => selectedByIdx()[idx] ?? [];
  const customFor = (idx: number): string => customByIdx()[idx] ?? "";
  const isCustomOpen = (idx: number): boolean => !!showCustomByIdx()[idx];

  const toggleOption = (idx: number, label: string, multiple?: boolean) => {
    setSelectedByIdx((prev) => {
      const cur = prev[idx] ?? [];
      if (multiple) {
        const next = cur.includes(label)
          ? cur.filter((item) => item !== label)
          : [...cur, label];
        return { ...prev, [idx]: next };
      }
      return { ...prev, [idx]: cur.includes(label) ? [] : [label] };
    });
  };

  const buildAnswers = (): string[][] => {
    return questions().map((_, idx) => {
      const picks = [...selectedFor(idx)];
      const customText = customFor(idx).trim();
      if (customText && !picks.includes(customText)) {
        picks.push(customText);
      }
      return picks;
    });
  };

  const canSubmit = createMemo(() => {
    const qs = questions();
    if (qs.length === 0) return false;
    return buildAnswers().every((ans) => ans.length > 0);
  });

  const onSubmit = async () => {
    if (sending() || rejecting() || !canSubmit()) return;
    setSending(true);
    setError(null);
    try {
      await replyQuestionRequest(props.request, buildAnswers());
    } catch (err) {
      console.error("replyQuestion failed:", err);
      setError(errorMessageOf(err, t("common.error")));
      setSending(false);
    }
  };

  const onDismiss = async () => {
    if (sending() || rejecting()) return;
    setRejecting(true);
    setError(null);
    try {
      await rejectQuestionRequest(props.request);
    } catch (err) {
      console.error("rejectQuestion failed:", err);
      setError(errorMessageOf(err, t("common.error")));
      setRejecting(false);
    }
  };

  // Auto-advance to next unanswered tab on single-choice selection (never on deselect)
  const onOptionClick = (idx: number, label: string, q: QuestionInfo) => {
    const wasSelected = selectedFor(idx).includes(label);
    toggleOption(idx, label, q.multiple);
    clearAdvanceTimer();
    if (!q.multiple && !wasSelected && questions().length > 1 && idx < questions().length - 1) {
      advanceTimer = setTimeout(() => {
        advanceTimer = undefined;
        setActiveTab(idx + 1);
      }, 140);
    }
  };

  // Safe keyboard ergonomics (docked primary instance only) when focus is not inside
  // an interactive control or modal overlay: 1-9 picks option, Enter submits, Esc skips.
  onMount(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (!props.enableKeyboardShortcuts) return;
      if (ev.defaultPrevented || ev.isComposing || ev.metaKey || ev.ctrlKey || ev.altKey) return;
      if (
        appSettings.modalOpen ||
        workspace.arenaModalOpen ||
        sideChatOpen() ||
        turnUndoModal() !== null ||
        sending() ||
        rejecting()
      ) {
        return;
      }
      if (document.querySelector('[role="dialog"], [aria-modal="true"]')) return;
      const target = ev.target as HTMLElement | null;
      if (
        target &&
        (target.tagName === "INPUT" ||
          target.tagName === "TEXTAREA" ||
          target.tagName === "SELECT" ||
          target.isContentEditable)
      ) {
        return;
      }
      if (ev.key >= "1" && ev.key <= "9") {
        const q = currentQuestion();
        const optIdx = Number(ev.key) - 1;
        const opt = q?.options?.[optIdx];
        if (q && opt) {
          ev.preventDefault();
          onOptionClick(activeTab(), opt.label, q);
        }
        return;
      }
      if (ev.key === "Enter" && canSubmit()) {
        if (target?.closest("button, a, [role='button'], [role='menuitem'], [role='option'], summary")) {
          return;
        }
        ev.preventDefault();
        void onSubmit();
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        void onDismiss();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown));
  });

  return (
    <div class="rounded-xl border border-[var(--accent-border)] bg-[var(--bg-elevated)] overflow-hidden shadow-md">
      {/* Header */}
      <div class="flex items-center justify-between gap-2 px-3.5 py-2 border-b border-[var(--border-subtle)] bg-[var(--accent-surface)]/45">
        <div class="flex items-center gap-2 min-w-0">
          <HelpCircle size={14} class="text-[var(--accent-primary)] shrink-0" />
          <span class="text-[12px] font-semibold text-[var(--text-primary)] truncate">
            {props.request.plan ? t("approval.planConsentTitle") : t("approval.questionTitle")}
          </span>
        </div>

        <div class="flex items-center gap-2 shrink-0">
          <Show when={remainingSeconds() !== null}>
            <span
              class={
                (remainingSeconds() ?? 0) <= 60
                  ? "inline-flex items-center gap-1 whitespace-nowrap rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)]/80 px-1.5 py-0.5 font-mono text-[10.5px] tabular-nums text-[var(--danger-text)]"
                  : "inline-flex items-center gap-1 whitespace-nowrap font-mono text-[10.5px] tabular-nums text-[var(--text-muted)]"
              }
              title={t("approval.timeoutHint")}
            >
              <Clock size={10} class="shrink-0" />
              {formatApprovalCountdown(remainingSeconds() ?? 0)}
            </span>
          </Show>

          {/* Multi-question step tabs */}
          <Show when={questions().length > 1}>
            <div class="flex items-center gap-0.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] p-0.5">
              <For each={questions()}>
                {(q, idx) => {
                  const answered = () =>
                    selectedFor(idx()).length > 0 || customFor(idx()).trim().length > 0;
                  return (
                    <button
                      type="button"
                      onClick={() => setActiveTab(idx())}
                      class={`px-2 py-0.5 rounded-md text-[11px] font-medium transition-colors cursor-pointer ${
                        activeTab() === idx()
                          ? "bg-[var(--bg-panel)] text-[var(--text-primary)] shadow-2xs font-semibold"
                          : answered()
                            ? "text-[var(--ok-text)] hover:bg-[var(--bg-hover)]"
                            : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {idx() + 1}. {q.header || `Q${idx() + 1}`}
                    </button>
                  );
                }}
              </For>
            </div>
          </Show>
        </div>
      </div>

      {/* Optional Structured Plan Consent Preview */}
      <Show when={extractPlanPreview(props.request.plan)}>
        {(plan) => (
          <div class="px-3.5 pt-3">
            <PlanConsentPreviewCard plan={plan()} />
          </div>
        )}
      </Show>

      {/* Body */}
      <Show when={currentQuestion()}>
        {(q) => {
          const idx = () => activeTab();
          const picks = () => selectedFor(idx());
          return (
            <div class="px-3.5 py-3 space-y-2.5">
              <div class="flex items-baseline justify-between gap-2">
                <p class="text-[13px] font-medium text-[var(--text-primary)] leading-snug">
                  {q().question}
                </p>
                <Show when={q().multiple}>
                  <span class="shrink-0 text-[11px] text-[var(--text-muted)]">
                    {t("approval.multiSelect")}
                  </span>
                </Show>
              </div>

              {/* Options list */}
              <div class="grid grid-cols-1 gap-1.5 max-h-[210px] overflow-y-auto">
                <For each={q().options}>
                  {(opt, optIdx) => {
                    const isPicked = () => picks().includes(opt.label);
                    return (
                      <button
                        type="button"
                        onClick={() => onOptionClick(idx(), opt.label, q())}
                        class={`flex items-start gap-2.5 rounded-lg border px-3 py-2 text-left transition-all cursor-pointer ${
                          isPicked()
                            ? "border-[var(--accent-primary)] bg-[var(--accent-surface)]/70 text-[var(--text-primary)]"
                            : "border-[var(--border-subtle)] bg-[var(--bg-panel)] hover:bg-[var(--bg-hover)] text-[var(--text-secondary)]"
                        }`}
                      >
                        <span
                          class={`mt-0.5 flex h-5 w-5 shrink-0 items-center justify-center font-mono text-[10.5px] font-semibold tabular-nums ${
                            q().multiple ? "rounded-md" : "rounded-full"
                          } border transition-colors ${
                            isPicked()
                              ? "border-[var(--accent-primary)] bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                              : "border-[var(--border-strong)] bg-[var(--bg-inset)] text-[var(--text-muted)]"
                          }`}
                        >
                          <Show when={isPicked()} fallback={<span>{optIdx() + 1}</span>}>
                            <Check size={11} strokeWidth={3} />
                          </Show>
                        </span>
                        <div class="min-w-0 flex-1">
                          <div class="text-[12px] font-medium text-[var(--text-primary)]">
                            {opt.label}
                          </div>
                          <Show when={opt.description}>
                            <div class="text-[11px] text-[var(--text-muted)] leading-snug mt-0.5">
                              {opt.description}
                            </div>
                          </Show>
                        </div>
                      </button>
                    );
                  }}
                </For>
              </div>

              {/* Custom write-in answer (enabled by default unless custom === false) */}
              <Show when={q().custom !== false}>
                <Show
                  when={isCustomOpen(idx()) || customFor(idx()).length > 0}
                  fallback={
                    <button
                      type="button"
                      onClick={() =>
                        setShowCustomByIdx((prev) => ({ ...prev, [idx()]: true }))
                      }
                      class="inline-flex items-center gap-1.5 text-[12px] text-[var(--accent-primary)] hover:underline cursor-pointer"
                    >
                      <MessageSquarePlus size={12} />
                      <span>
                        {t("approval.customAnswerLabel")}
                      </span>
                    </button>
                  }
                >
                  <input
                    type="text"
                    value={customFor(idx())}
                    onInput={(ev) =>
                      setCustomByIdx((prev) => ({
                        ...prev,
                        [idx()]: ev.currentTarget.value,
                      }))
                    }
                    onKeyDown={(ev) => {
                      if (ev.key === "Enter" && !ev.isComposing && canSubmit()) {
                        ev.preventDefault();
                        void onSubmit();
                      }
                    }}
                    placeholder={t("approval.customAnswerPlaceholder")}
                    class="w-full rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] placeholder:text-[var(--text-faint)] outline-none"
                  />
                </Show>
              </Show>

              <Show when={error()}>
                <div class="text-[11px] text-[var(--danger-text)] font-mono">{error()}</div>
              </Show>
            </div>
          );
        }}
      </Show>

      {/* Footer Actions */}
      <div class="flex items-center justify-between gap-2 px-3.5 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-panel)]/60">
        <Show when={questions().length > 1}>
          <span class="text-[11px] text-[var(--text-muted)]">
            {`${activeTab() + 1} / ${questions().length}`}
          </span>
        </Show>

        <div class="ml-auto flex items-center gap-2">
          <button
            type="button"
            onClick={() => void onDismiss()}
            disabled={sending() || rejecting()}
            class="inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-50 cursor-pointer"
          >
            <span>{t("approval.skipQuestion")}</span>
            <kbd class="hoxi-kbd">Esc</kbd>
          </button>
          <button
            type="button"
            onClick={() => void onSubmit()}
            disabled={!canSubmit() || sending() || rejecting()}
            class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3 py-1 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 transition-opacity cursor-pointer"
          >
            <Show when={!sending()} fallback={<LoaderCircle size={12} class="animate-spin" />}>
              <Check size={12} />
            </Show>
            <span>{t("approval.submitAnswer")}</span>
            <kbd class="hoxi-kbd">↵</kbd>
          </button>
        </div>
      </div>
    </div>
  );
}
