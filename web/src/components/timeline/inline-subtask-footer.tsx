// web/src/components/timeline/inline-subtask-footer.tsx
import { For, Show } from "solid-js";
import {
  CheckCircle2,
  Edit3,
  GitMerge,
  History,
  LoaderCircle,
  MessageSquareShare,
  Play,
  Plus,
  RotateCcw,
  Square,
  Workflow,
} from "lucide-solid";
import { t } from "../../i18n";
import { isConvoyPlanTerminal, type ConvoyPlan, type ConvoyPlanCounts } from "../../store/workspace";
import { ConvoyFinalizeBadge, convoyStatusColor, convoyStatusLabel } from "./inline-subtask-rows";

export type InlinePlanRestoreState = "unbound" | "checking" | "awaiting-history" | "failed";

export function DraftSubtaskMetaBar(props: {
  title: string;
  concurrency: number;
  onTitleInput: (nextTitle: string) => void;
  onConcurrencyChange: (nextConcurrency: number) => void;
}) {
  return (
    <div class="flex flex-wrap items-center gap-2 pb-0.5">
      <input
        value={props.title}
        onInput={(e) => props.onTitleInput(e.currentTarget.value)}
        placeholder={t("timeline.convoyTitlePlaceholder")}
        class="min-w-[180px] flex-1 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
      />
      <label class="inline-flex items-center gap-1.5 text-[12px] text-[var(--text-muted)]">
        {t("timeline.convoyConcurrency")}
        <select
          value={props.concurrency}
          onChange={(e) => props.onConcurrencyChange(Number(e.currentTarget.value))}
          class="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-1.5 py-1 text-[12px] text-[var(--text-primary)] outline-none cursor-pointer"
        >
          <For each={[1, 2, 3, 4, 5, 6, 8]}>
            {(val) => <option value={val}>{val}</option>}
          </For>
        </select>
      </label>
    </div>
  );
}

export function InlineSubtaskHeader(props: {
  title: string;
  plan: ConvoyPlan | null;
  taskCount: number;
  editing: boolean;
  starting: boolean;
  allDraftExpanded: boolean;
  liveCounts: ConvoyPlanCounts;
  onToggleExpandAll: () => void;
  onToggleEditing: () => void;
}) {
  return (
    <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 px-3.5 py-2">
      <div class="flex items-center gap-2 min-w-0">
        <Workflow size={14} class="shrink-0 text-[var(--accent-primary)]" />
        <span class="truncate text-[13px] font-semibold text-[var(--text-primary)]">
          {props.plan?.title || props.title || t("timeline.convoyTitle")}
        </span>
        <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
          {t("timeline.inlineSubtasksBadge")}
        </span>
      </div>

      <div class="flex items-center gap-2 shrink-0 text-[11px] text-[var(--text-muted)]">
        <Show
          when={props.plan}
          fallback={
            <>
              <span>{t("timeline.inlineSubtasksCount", { count: props.taskCount })}</span>
              <Show when={!props.editing && props.taskCount > 0}>
                <button
                  type="button"
                  onClick={props.onToggleExpandAll}
                  class="rounded-md px-1.5 py-0.5 text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                >
                  {props.allDraftExpanded
                    ? t("timeline.inlineSubtasksCollapseAll")
                    : t("timeline.inlineSubtasksExpandAll")}
                </button>
              </Show>
              <button
                type="button"
                disabled={props.starting}
                onClick={props.onToggleEditing}
                class="inline-flex items-center gap-1 rounded-md border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
              >
                <Edit3 size={11} />
                <span>
                  {props.editing
                    ? t("timeline.inlineSubtasksDoneEditBtn")
                    : t("timeline.inlineSubtasksEditBtn")}
                </span>
              </button>
            </>
          }
        >
          {(livePlan) => (
            <div class="flex items-center gap-2">
              <Show when={props.liveCounts.running > 0}>
                <span class="inline-flex items-center gap-1 rounded-full bg-[var(--accent-surface)]/70 px-2 py-0.5 font-medium text-[var(--accent-primary)]">
                  {t("timeline.inlineSubtasksStatusRunning", { count: props.liveCounts.running })}
                </span>
              </Show>
              <Show when={props.liveCounts.attention > 0}>
                <span class="inline-flex items-center gap-1 rounded-full bg-[var(--danger-surface)]/75 px-2 py-0.5 font-medium text-[var(--danger-text)]">
                  {t("timeline.inlineSubtasksStatusAttention", {
                    count: props.liveCounts.attention,
                  })}
                </span>
              </Show>
              <Show when={props.liveCounts.queued > 0}>
                <span>
                  {t("timeline.inlineSubtasksStatusQueued", { count: props.liveCounts.queued })}
                </span>
              </Show>
              <span class="font-mono tabular-nums text-[var(--text-secondary)]">
                {props.liveCounts.succeeded}/{props.liveCounts.total}
              </span>
              <Show when={isConvoyPlanTerminal(livePlan().status)}>
                <span class={`font-medium ${convoyStatusColor[livePlan().status]}`}>
                  {convoyStatusLabel(livePlan().status)}
                </span>
              </Show>
            </div>
          )}
        </Show>
      </div>
    </div>
  );
}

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

        <ConvoyFinalizeBadge
          status={props.plan.finalizeStatus}
          turnStatus={props.plan.finalizeTurnStatus}
          hasIssues={props.plan.status === "failed" || Boolean(props.plan.mergeError)}
        />

        <Show
          when={
            isConvoyPlanTerminal(props.plan.status) &&
            props.plan.finalizeStatus !== "pending" &&
            props.plan.finalizeTurnStatus !== "running" &&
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
