// web/src/components/timeline/inline-subtask-footer.tsx
import { Show } from "solid-js";
import {
  CheckCircle2,
  GitMerge,
  History,
  LoaderCircle,
  MessageSquareShare,
  Play,
  Plus,
  RotateCcw,
  Square,
} from "lucide-solid";
import { t } from "../../i18n";
import { isConvoyPlanTerminal, type ConvoyPlan } from "../../store/workspace";
import { ConvoyFinalizeBadge } from "./inline-subtask-rows";

export type InlinePlanRestoreState = "unbound" | "checking" | "awaiting-history" | "failed";

export function DraftSubtaskFooter(props: {
  editing: boolean;
  autoReport: boolean;
  taskCount: number;
  starting: boolean;
  hasDirectory: boolean;
  restoreState: InlinePlanRestoreState;
  loadingHistory: boolean;
  onAddTask: () => void;
  onToggleAutoReport: (checked: boolean) => void;
  onStart: () => void;
  onLoadFullHistory: () => void;
  onRetryRestore: () => void;
}) {
  const isChecking = () => props.restoreState === "checking";
  return (
    <div class="space-y-1.5 pt-0.5">
      <Show when={props.restoreState === "awaiting-history"}>
        <div class="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)]/80 px-2.5 py-1.5 text-[11.5px] text-[var(--text-secondary)]">
          {t("timeline.inlineSubtasksAwaitingHistoryNotice")}
        </div>
      </Show>
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex items-center gap-3">
          <Show when={props.editing}>
            <button
              type="button"
              onClick={props.onAddTask}
              class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              <Plus size={11} />
              <span>{t("timeline.convoyAddTask")}</span>
            </button>
          </Show>
          <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-muted)] cursor-pointer select-none">
            <input
              type="checkbox"
              checked={props.autoReport}
              onChange={(e) => props.onToggleAutoReport(e.currentTarget.checked)}
              class="rounded accent-[var(--accent-primary)]"
            />
            <span>{t("timeline.inlineSubtasksAutoReport")}</span>
          </label>
        </div>

        <Show when={props.restoreState === "unbound" || props.restoreState === "checking"}>
          <button
            type="button"
            disabled={props.starting || isChecking() || !props.hasDirectory}
            onClick={props.onStart}
            class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
          >
            <Show
              when={!props.starting && !isChecking()}
              fallback={<LoaderCircle size={12} class="animate-spin" />}
            >
              <Play size={11} class="fill-current" />
            </Show>
            <span>{t("timeline.inlineSubtasksStartBtn", { count: props.taskCount })}</span>
          </button>
        </Show>

        <Show when={props.restoreState === "awaiting-history"}>
          <button
            type="button"
            disabled={props.loadingHistory}
            onClick={props.onLoadFullHistory}
            class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
          >
            <Show
              when={!props.loadingHistory}
              fallback={<LoaderCircle size={12} class="animate-spin" />}
            >
              <History size={12} />
            </Show>
            <span>{t("timeline.inlineSubtasksLoadHistoryBtn")}</span>
          </button>
        </Show>

        <Show when={props.restoreState === "failed"}>
          <button
            type="button"
            onClick={props.onRetryRestore}
            class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <RotateCcw size={12} />
            <span>{t("timeline.inlineSubtasksRestoreRetryBtn")}</span>
          </button>
        </Show>
      </div>
    </div>
  );
}

export function LiveSubtaskFooter(props: {
  plan: ConvoyPlan;
  hasSession: boolean;
  canRetry: boolean;
  retrying: boolean;
  merging: boolean;
  summarizing: boolean;
  onCancel: () => void;
  onRetry: () => void;
  onResetPlan: () => void;
  onMerge: () => void;
  onSummarizeInChat: () => void;
}) {
  return (
    <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
      <div class="flex items-center gap-1.5">
        <Show when={!isConvoyPlanTerminal(props.plan.status)}>
          <button
            type="button"
            onClick={props.onCancel}
            class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Square size={10} />
            <span>{t("timeline.convoyCancel")}</span>
          </button>
        </Show>
        <Show when={props.canRetry}>
          <button
            type="button"
            disabled={props.retrying}
            onClick={props.onRetry}
            class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
          >
            <Show
              when={!props.retrying}
              fallback={<LoaderCircle size={11} class="animate-spin" />}
            >
              <RotateCcw size={11} />
            </Show>
            <span>{t("timeline.convoyRetry")}</span>
          </button>
        </Show>
        <Show when={isConvoyPlanTerminal(props.plan.status)}>
          <button
            type="button"
            onClick={props.onResetPlan}
            class="rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
          >
            {t("timeline.convoyNewPlan")}
          </button>
        </Show>
      </div>

      <div class="flex items-center gap-1.5">
        <Show
          when={
            props.plan.status === "succeeded" &&
            props.plan.isolated &&
            (props.plan.mergedAt || props.plan.finalizeStatus !== "pending") &&
            props.hasSession
          }
        >
          <Show
            when={!props.plan.mergedAt}
            fallback={
              <span class="inline-flex items-center gap-1 rounded-lg bg-[var(--ok-surface)]/70 px-2.5 py-1 text-[11px] font-medium text-[var(--ok-text)]">
                <CheckCircle2 size={11} />
                <span>{t("timeline.inlineSubtasksMergedBadge")}</span>
              </span>
            }
          >
            <button
              type="button"
              disabled={props.merging}
              onClick={props.onMerge}
              class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)]/60 px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-40 cursor-pointer"
            >
              <Show
                when={!props.merging}
                fallback={<LoaderCircle size={11} class="animate-spin" />}
              >
                <GitMerge size={11} />
              </Show>
              <span>{t("timeline.inlineSubtasksMergeBtn")}</span>
            </button>
          </Show>
        </Show>

        <ConvoyFinalizeBadge status={props.plan.finalizeStatus} />

        <Show
          when={
            isConvoyPlanTerminal(props.plan.status) &&
            props.plan.finalizeStatus !== "pending" &&
            props.hasSession
          }
        >
          <button
            type="button"
            disabled={props.summarizing}
            onClick={props.onSummarizeInChat}
            class={`inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer ${
              props.plan.finalizeStatus === "dispatched"
                ? "border border-[var(--border-strong)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                : "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
            }`}
          >
            <Show
              when={!props.summarizing}
              fallback={<LoaderCircle size={11} class="animate-spin" />}
            >
              <MessageSquareShare size={11} />
            </Show>
            <span>{t("timeline.inlineSubtasksSummarizeBtn")}</span>
          </button>
        </Show>
      </div>
    </div>
  );
}
