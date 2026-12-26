// web/src/components/orchestration/ConvoyModalLiveSection.tsx
// Live execution task list and action footer for ConvoyModal.
import { For, Show } from "solid-js";
import {
  CheckCircle2,
  ExternalLink,
  GitMerge,
  LoaderCircle,
  MessageSquareShare,
  RotateCcw,
  Square,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  ConvoyFinalizeBadge,
  ConvoyStatusIcon,
  convoyStatusColor,
  convoyStatusLabel,
  PlanProgressBar,
} from "../timeline/inline-subtask-rows";
import { ConvoyAppendBar } from "../timeline/ConvoyAppendBar";
import { DelegatedAgentBadge } from "../timeline/DelegatedAgentBadge";
import {
  formatConvoyElapsed,
  formatConvoyScopeSummary,
  formatConvoyTaskTitle,
  isConvoyPlanAppendable,
  isConvoyPlanTerminal,
  resolveSessionDelegatedAgent,
  type ConvoyPlan,
  type ConvoyPlanCounts,
  type ConvoyTaskState,
} from "../../store/workspace";

export function ConvoyModalLiveSection(props: {
  plan: ConvoyPlan;
  liveCounts: ConvoyPlanCounts;
  sortedLiveTaskIDs: string[];
  resolveTask: (taskID: string) => ConvoyTaskState | undefined;
  nowMs: number;
  targetSessionID: string;
  canRetry: boolean;
  retrying: boolean;
  merging: boolean;
  summarizing: boolean;
  onOpenSession: (sessionID?: string) => void;
  onCancel: () => void;
  onRetry: () => void;
  onMerge: () => void;
  onSummarizeInChat: () => void;
  onAppended?: (plan: ConvoyPlan) => void;
  onReset: () => void;
  onClose: () => void;
}) {
  return (
    <>
      <PlanProgressBar counts={props.liveCounts} />
      <div class="max-h-[60vh] overflow-y-auto p-3">
        <div class="mb-2 flex items-center justify-between gap-2 px-0.5 text-[11px] text-[var(--text-muted)]">
          <p class="min-w-0 flex-1">
            {props.plan.isolated ? t("timeline.convoyIsolatedNote") : t("timeline.convoySharedNote")}
          </p>
          <span class="shrink-0 font-mono tabular-nums text-[var(--text-secondary)]">
            {props.liveCounts.succeeded}/{props.liveCounts.total}
          </span>
        </div>
        <div class="overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] divide-y divide-[var(--border-subtle)]/65">
          <For each={props.sortedLiveTaskIDs}>
            {(taskID) => {
              const task = () => props.resolveTask(taskID);
              const elapsed = () => {
                const current = task();
                return current ? formatConvoyElapsed(current.startedAt, current.endedAt, props.nowMs) : "";
              };
              return (
                <Show when={task()}>
                  {(current) => (
                    <div
                      class={`px-3 py-2 ${
                        current().status === "running"
                          ? "bg-[var(--accent-surface)]/20"
                          : current().status === "failed" || current().status === "blocked"
                            ? "bg-[var(--danger-surface)]/20"
                            : ""
                      }`}
                    >
                      <div class="flex items-center gap-2 text-[12px]">
                        <ConvoyStatusIcon status={current().status} />
                        <Show when={current().agent?.trim() || resolveSessionDelegatedAgent(current().sessionID)}>
                          {(agentID) => <DelegatedAgentBadge agent={agentID()} size="xs" />}
                        </Show>
                        <span class="min-w-0 flex-1 truncate font-medium text-[var(--text-primary)]">
                          {formatConvoyTaskTitle(current(), 92)}
                        </span>
                        <Show when={formatConvoyScopeSummary(current().directory, current().targetPaths)}>
                          {(scope) => (
                            <span
                              title={t("timeline.convoyTaskScopeLabel", { scope: scope() })}
                              class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)] max-w-[160px] truncate"
                            >
                              {scope()}
                            </span>
                          )}
                        </Show>
                        <Show when={current().status === "blocked" || current().status === "cancelled"}>
                          <span class={`shrink-0 text-[10.5px] font-medium ${convoyStatusColor[current().status]}`}>
                            {convoyStatusLabel(current().status)}
                          </span>
                        </Show>
                        <span class="shrink-0 font-mono text-[10.5px] text-[var(--text-faint)]">
                          {current().id}
                        </span>
                        <Show
                          when={
                            current().dependsOn &&
                            current().dependsOn!.length > 0 &&
                            (current().status === "queued" || current().status === "blocked")
                          }
                        >
                          <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)] max-w-[140px] truncate">
                            {t("timeline.inlineSubtasksDependsShort", {
                              ids: (current().dependsOn ?? []).join(", "),
                            })}
                          </span>
                        </Show>
                        <Show when={elapsed()}>
                          <span class="shrink-0 font-mono text-[10.5px] tabular-nums text-[var(--text-muted)]">
                            {elapsed()}
                          </span>
                        </Show>
                        <Show when={current().sessionID}>
                          <button
                            type="button"
                            onClick={() => props.onOpenSession(current().sessionID)}
                            title={t("timeline.convoyOpenSession")}
                            aria-label={t("timeline.convoyOpenSession")}
                            class="shrink-0 rounded-md p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--accent-primary)] cursor-pointer"
                          >
                            <ExternalLink size={12} />
                          </button>
                        </Show>
                      </div>
                      <Show when={current().summary}>
                        <p class="mt-1 pl-5 line-clamp-2 whitespace-pre-wrap break-words text-[11.5px] text-[var(--text-secondary)]">
                          {current().summary}
                        </p>
                      </Show>
                      <Show when={current().error}>
                        <p class="mt-1 pl-5 break-words text-[11.5px] text-[var(--danger-text)]">
                          {current().error}
                        </p>
                      </Show>
                    </div>
                  )}
                </Show>
              );
            }}
          </For>
        </div>
        <Show when={isConvoyPlanAppendable(props.plan)}>
          <div class="mt-2 overflow-hidden rounded-xl border border-[var(--border-subtle)]">
            <ConvoyAppendBar plan={props.plan} onAppended={props.onAppended} />
          </div>
        </Show>
      </div>
      <div class="flex flex-wrap items-center gap-2 border-t border-[var(--border-subtle)] px-3 py-2">
        <span class={`text-[12px] ${convoyStatusColor[props.plan.status]}`}>
          {convoyStatusLabel(props.plan.status)}
        </span>
        <ConvoyFinalizeBadge
          status={props.plan.finalizeStatus}
          turnStatus={props.plan.finalizeTurnStatus}
          hasIssues={props.plan.status === "failed" || Boolean(props.plan.mergeError)}
          compact
        />
        <Show when={!isConvoyPlanTerminal(props.plan.status)}>
          <button
            type="button"
            onClick={props.onCancel}
            class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            <Square size={11} /> {t("timeline.convoyCancel")}
          </button>
        </Show>
        <Show when={props.canRetry}>
          <button
            type="button"
            onClick={props.onRetry}
            disabled={props.retrying}
            class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
          >
            <Show when={!props.retrying} fallback={<LoaderCircle size={11} class="animate-spin" />}>
              <RotateCcw size={11} />
            </Show>
            {t("timeline.convoyRetry")}
          </button>
        </Show>
        <div class="ml-auto flex items-center gap-2">
          <Show
            when={
              props.plan.status === "succeeded" &&
              props.plan.isolated &&
              (props.plan.mergedAt || (props.plan.finalizeStatus !== "pending" && props.targetSessionID))
            }
          >
            <Show
              when={!props.plan.mergedAt}
              fallback={
                <span class="inline-flex items-center gap-1 rounded-lg bg-[var(--ok-surface)]/70 px-2 py-1 text-[11px] font-medium text-[var(--ok-text)]">
                  <CheckCircle2 size={11} />
                  <span>{t("timeline.inlineSubtasksMergedBadge")}</span>
                </span>
              }
            >
              <button
                type="button"
                disabled={props.merging}
                onClick={props.onMerge}
                class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)]/60 px-2 py-1 text-[11.5px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-40 cursor-pointer"
              >
                <Show when={!props.merging} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                  <GitMerge size={11} />
                </Show>
                <span>{t("timeline.inlineSubtasksMergeBtn")}</span>
              </button>
            </Show>
          </Show>
          <Show
            when={
              isConvoyPlanTerminal(props.plan.status) &&
              props.plan.finalizeStatus !== "pending" &&
              props.plan.finalizeTurnStatus !== "running" &&
              props.targetSessionID
            }
          >
            <button
              type="button"
              disabled={props.summarizing}
              onClick={props.onSummarizeInChat}
              class={`inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11.5px] font-medium disabled:opacity-40 cursor-pointer ${
                props.plan.finalizeStatus === "dispatched" && props.plan.finalizeTurnStatus !== "failed"
                  ? "border border-[var(--border-strong)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                  : "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
              }`}
            >
              <Show when={!props.summarizing} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                <MessageSquareShare size={11} />
              </Show>
              <span>{t("timeline.inlineSubtasksSummarizeBtn")}</span>
            </button>
          </Show>
          <Show when={isConvoyPlanTerminal(props.plan.status)}>
            <button
              type="button"
              onClick={props.onReset}
              class="rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              {t("timeline.convoyNewPlan")}
            </button>
          </Show>
          <button
            type="button"
            onClick={props.onClose}
            class="rounded-lg bg-[var(--bg-inset)] px-2 py-1 text-[12px] text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
          >
            {t("timeline.convoyClose")}
          </button>
        </div>
      </div>
    </>
  );
}
