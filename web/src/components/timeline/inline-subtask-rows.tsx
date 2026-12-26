// web/src/components/timeline/inline-subtask-rows.tsx
import { createMemo, For, Index, Show } from "solid-js";
import {
  CheckCircle2,
  ChevronDown,
  ChevronRight,
  ExternalLink,
  LoaderCircle,
  MinusCircle,
  Sparkles,
  Trash2,
  XCircle,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  formatConvoyElapsed,
  formatConvoyScopeSummary,
  formatConvoyTaskTitle,
  formatEditableTargetPathsInput,
  isSandboxMergeConflictError,
  isSubtaskRowExpanded,
  MAX_CONVOY_TARGET_PATHS,
  resolveEditableTargetPaths,
  resolveSessionDelegatedAgent,
  toggleSubtaskRowExpanded,
  type BuildConvoyTaskSpecsResult,
  type ConvoyFinalizeStatus,
  type ConvoyFinalizeTurnStatus,
  type ConvoyMonitorGroups,
  type ConvoyPlan,
  type ConvoyPlanCounts,
  type ConvoyTaskState,
  type ConvoyTaskStatus,
  type EditableConvoyTaskInput,
  type SubagentEntry,
} from "../../store/workspace";
import { DelegatedAgentBadge } from "./DelegatedAgentBadge";

export function formatConvoyBuildSpecsError(
  result: Exclude<BuildConvoyTaskSpecsResult, { specs: unknown }>
): string {
  switch (result.error) {
    case "empty":
      return t("timeline.convoyEmptyTasks");
    case "unclosed-quote":
      return t("timeline.convoyInvalidTargetPaths");
    case "too-many-targets":
      return t("timeline.convoyTooManyTargetPaths", { max: MAX_CONVOY_TARGET_PATHS });
    case "self-dependency":
      return t("timeline.convoySelfDependency", { id: result.taskID });
    case "unknown-dependency":
      return t("timeline.convoyUnknownDependency", { id: result.taskID, dep: result.depID });
    case "duplicate-task-id":
      return t("timeline.convoyDuplicateTaskID", { id: result.taskID });
    case "invalid-dependencies":
      return t("timeline.convoyInvalidDependencies", { id: result.taskID });
    case "dependency-cycle":
      return t("timeline.convoyDependencyCycle");
    default:
      return t("timeline.convoyInvalidTasks");
  }
}

export type EditableSubtask = EditableConvoyTaskInput;

export function ConvoyTaskScopeInputs(props: {
  directory: string;
  targetPaths: string;
  compact?: boolean;
  taskIndex?: number;
  directoryExternal?: boolean;
  onDirectoryInput: (value: string) => void;
  onTargetPathsInput: (value: string) => void;
}) {
  const baseClass = () =>
    props.compact
      ? "rounded border bg-[var(--bg-inset)] px-2 py-0.5 font-mono text-[11.5px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
      : "rounded-lg border bg-[var(--bg-inset)] px-2 py-1 font-mono text-[11.5px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]";
  const dirBorderClass = () =>
    props.directoryExternal ? "border-amber-500/60" : "border-[var(--border-strong)]";
  return (
    <div class="flex flex-wrap items-center gap-1.5">
      <input
        value={props.directory}
        onInput={(e) => props.onDirectoryInput(e.currentTarget.value)}
        placeholder={t("timeline.convoyTaskDirectoryPlaceholder")}
        aria-label={t("timeline.convoyTaskDirectoryLabel")}
        data-convoy-field="directory"
        data-convoy-task-index={props.taskIndex}
        class={`w-48 ${baseClass()} ${dirBorderClass()}`}
      />
      <input
        value={props.targetPaths}
        onInput={(e) => props.onTargetPathsInput(e.currentTarget.value)}
        placeholder={t("timeline.convoyTaskTargetPathsPlaceholder")}
        aria-label={t("timeline.convoyTaskTargetPathsLabel")}
        data-convoy-field="targetPaths"
        data-convoy-task-index={props.taskIndex}
        class={`min-w-[180px] flex-1 ${baseClass()} border-[var(--border-strong)]`}
      />
    </div>
  );
}

export const convoyStatusColor: Record<ConvoyTaskStatus, string> = {
  queued: "text-[var(--text-muted)]",
  running: "text-[var(--accent-primary)]",
  succeeded: "text-[var(--ok-text)]",
  failed: "text-[var(--danger-text)]",
  blocked: "text-[var(--danger-text)]",
  cancelled: "text-[var(--text-muted)]",
};

export function convoyStatusLabel(status: ConvoyTaskStatus): string {
  switch (status) {
    case "queued":
      return t("timeline.convoyQueued");
    case "running":
      return t("timeline.convoyRunning");
    case "succeeded":
      return t("timeline.convoySucceeded");
    case "failed":
      return t("timeline.convoyFailed");
    case "blocked":
      return t("timeline.convoyBlocked");
    default:
      return t("timeline.convoyCancelled");
  }
}

export function ConvoyStatusIcon(props: { status: ConvoyTaskStatus; size?: number }) {
  const iconSize = () => props.size ?? 13;
  return (
    <Show
      when={props.status === "running"}
      fallback={
        <Show
          when={props.status === "succeeded"}
          fallback={
            <Show
              when={props.status === "failed" || props.status === "blocked"}
              fallback={
                <MinusCircle
                  size={iconSize()}
                  class={`shrink-0 ${convoyStatusColor[props.status]}`}
                />
              }
            >
              <XCircle
                size={iconSize()}
                class={`shrink-0 ${convoyStatusColor[props.status]}`}
              />
            </Show>
          }
        >
          <CheckCircle2
            size={iconSize()}
            class={`shrink-0 ${convoyStatusColor[props.status]}`}
          />
        </Show>
      }
    >
      <LoaderCircle
        size={iconSize()}
        class="shrink-0 animate-spin text-[var(--accent-primary)]"
      />
    </Show>
  );
}

export function PlanProgressBar(props: { counts: ConvoyPlanCounts; heightClass?: string }) {
  const pct = (n: number) => `${(n / Math.max(1, props.counts.total)) * 100}%`;
  return (
    <div
      class={`flex w-full overflow-hidden bg-[var(--border-subtle)]/75 ${
        props.heightClass ?? "h-[2.5px]"
      }`}
    >
      <Show when={props.counts.succeeded > 0}>
        <div
          class="bg-[var(--ok-text)] transition-[width] duration-300"
          style={{ width: pct(props.counts.succeeded) }}
        />
      </Show>
      <Show when={props.counts.attention > 0}>
        <div
          class="bg-[var(--danger-text)] transition-[width] duration-300"
          style={{ width: pct(props.counts.attention) }}
        />
      </Show>
      <Show when={props.counts.running > 0}>
        <div
          class="bg-[var(--accent-primary)] animate-pulse transition-[width] duration-300"
          style={{ width: pct(props.counts.running) }}
        />
      </Show>
    </div>
  );
}

export function DraftSubtaskList(props: {
  cardKey: string;
  tasks: EditableSubtask[];
  editing: boolean;
  externalTaskIndices?: ReadonlySet<number>;
  showAgentControls?: boolean;
  agentOptions?: readonly SubagentEntry[];
  defaultMode?: string;
  onUpdateTask: (index: number, patch: Partial<EditableSubtask>) => void;
  onRemoveTask: (index: number) => void;
}) {
  const defaultModeLabel = () => props.defaultMode?.trim() || "build";
  return (
    <Show
      when={props.editing}
      fallback={
        <div class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 divide-y divide-[var(--border-subtle)]/65">
          <For each={props.tasks}>
            {(task, idx) => {
              const rowKey = () => `draft:${props.cardKey || "draft"}:${idx()}:${task.id || ""}`;
              const expanded = () => isSubtaskRowExpanded(rowKey());
              const isExternal = () => Boolean(props.externalTaskIndices?.has(idx()));
              const scopeSummary = () =>
                formatConvoyScopeSummary(task.directory, resolveEditableTargetPaths(task).paths);
              return (
                <div>
                  <button
                    type="button"
                    onClick={() => toggleSubtaskRowExpanded(rowKey())}
                    aria-expanded={expanded()}
                    class="flex w-full items-center gap-2 px-3 py-1.5 text-left text-[12px] hover:bg-[var(--bg-hover)]/50 transition-colors cursor-pointer"
                  >
                    <span class="shrink-0 font-mono text-[10.5px] text-[var(--text-faint)] w-4 text-right tabular-nums">
                      {idx() + 1}
                    </span>
                    <Show when={props.showAgentControls !== false && task.agent.trim()}>
                      {(agentID) => (
                        <DelegatedAgentBadge agent={agentID()} size="xs" />
                      )}
                    </Show>
                    <span class="min-w-0 flex-1 truncate font-medium text-[var(--text-primary)]">
                      {formatConvoyTaskTitle(task, 96)}
                    </span>
                    <Show when={scopeSummary()}>
                      {(scope) => (
                        <span
                          title={t("timeline.convoyTaskScopeLabel", { scope: scope() })}
                          data-convoy-scope-external={isExternal() ? "true" : undefined}
                          class={`inline-flex shrink-0 items-center gap-1 rounded px-1.5 py-0.5 font-mono text-[10px] max-w-[220px] ${
                            isExternal()
                              ? "border border-amber-500/35 bg-amber-500/10 text-amber-700 dark:text-amber-300"
                              : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                          }`}
                        >
                          <span class="truncate">{scope()}</span>
                          <Show when={isExternal()}>
                            <span class="shrink-0 rounded bg-amber-500/15 px-1 py-px font-sans text-[9.5px] font-medium text-amber-700 dark:text-amber-300">
                              {t("timeline.folderChipExternal")}
                            </span>
                          </Show>
                        </span>
                      )}
                    </Show>
                    <span class="shrink-0 font-mono text-[10.5px] text-[var(--text-faint)]">
                      {task.id}
                    </span>
                    <Show when={task.depends.trim()}>
                      <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)] max-w-[140px] truncate">
                        {t("timeline.inlineSubtasksDependsShort", {
                          ids: task.depends.trim(),
                        })}
                      </span>
                    </Show>
                    <span class="shrink-0 text-[var(--text-faint)]">
                      {expanded() ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
                    </span>
                  </button>
                  <Show when={expanded()}>
                    <div class="border-t border-[var(--border-subtle)]/50 bg-[var(--bg-inset)]/45 px-3.5 py-2 space-y-1.5 text-[12px] leading-relaxed text-[var(--text-secondary)] whitespace-pre-wrap break-words">
                      <Show when={scopeSummary()}>
                        {(scope) => (
                          <div class="font-mono text-[10.5px] text-[var(--text-muted)]">
                            {t("timeline.convoyTaskScopeLabel", { scope: scope() })}
                          </div>
                        )}
                      </Show>
                      <div>{task.prompt}</div>
                    </div>
                  </Show>
                </div>
              );
            }}
          </For>
        </div>
      }
    >
      <div class="space-y-2">
        <Index each={props.tasks}>
          {(task, idx) => (
            <div class="rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/85 px-3 py-2 space-y-1.5">
              <div class="flex flex-wrap items-center gap-1.5">
                <input
                  value={task().id}
                  onInput={(e) => props.onUpdateTask(idx, { id: e.currentTarget.value })}
                  placeholder={t("timeline.convoyTaskID")}
                  class="w-24 rounded border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-0.5 font-mono text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
                <input
                  value={task().title}
                  onInput={(e) => props.onUpdateTask(idx, { title: e.currentTarget.value })}
                  placeholder={t("timeline.convoyTaskTitlePlaceholder")}
                  class="min-w-[140px] flex-1 rounded border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-0.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
                <Show when={props.showAgentControls !== false && ((props.agentOptions?.length ?? 0) > 0 || task().agent.trim())}>
                  <select
                    value={task().agent}
                    onChange={(e) => props.onUpdateTask(idx, { agent: e.currentTarget.value })}
                    title={t("timeline.subtaskAgentLabel")}
                    class="max-w-[136px] rounded border border-[var(--border-strong)] bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
                  >
                    <option value="">{t("timeline.subtaskAgentDefault", { mode: defaultModeLabel() })}</option>
                    <Show
                      when={
                        task().agent.trim() &&
                        !(props.agentOptions ?? []).some((opt) => opt.id === task().agent.trim())
                      }
                    >
                      <option value={task().agent.trim()}>@{task().agent.trim()}</option>
                    </Show>
                    <For each={props.agentOptions ?? []}>
                      {(opt) => <option value={opt.id}>@{opt.id}</option>}
                    </For>
                  </select>
                </Show>
                <input
                  value={task().depends}
                  onInput={(e) => props.onUpdateTask(idx, { depends: e.currentTarget.value })}
                  placeholder={t("timeline.convoyDependsPlaceholder")}
                  class="w-40 rounded border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-0.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
                <button
                  type="button"
                  onClick={() => props.onRemoveTask(idx)}
                  disabled={props.tasks.length <= 1}
                  title={t("timeline.convoyRemoveTask")}
                  class="rounded p-1 text-[var(--text-muted)] hover:text-[var(--danger-text)] disabled:opacity-30 cursor-pointer"
                >
                  <Trash2 size={12} />
                </button>
              </div>
              <ConvoyTaskScopeInputs
                compact
                taskIndex={idx}
                directoryExternal={Boolean(props.externalTaskIndices?.has(idx))}
                directory={task().directory}
                targetPaths={formatEditableTargetPathsInput(task())}
                onDirectoryInput={(directory) => props.onUpdateTask(idx, { directory })}
                onTargetPathsInput={(targetPathsInput) =>
                  props.onUpdateTask(idx, { targetPathsInput, targetPathsDirty: true })
                }
              />
              <textarea
                value={task().prompt}
                onInput={(e) => props.onUpdateTask(idx, { prompt: e.currentTarget.value })}
                rows={2}
                class="w-full resize-y rounded border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
              />
            </div>
          )}
        </Index>
      </div>
    </Show>
  );
}

export function LiveSubtaskRow(props: {
  planID: string;
  taskID: string;
  resolveTask: (taskID: string) => ConvoyTaskState | undefined;
  nowMs: number;
  onOpenSession: (sessionID: string) => void;
}) {
  const task = () => props.resolveTask(props.taskID);
  const rowKey = () => `live:${props.planID}:${props.taskID}`;
  const expanded = () => isSubtaskRowExpanded(rowKey());
  const elapsed = () => {
    const current = task();
    return current ? formatConvoyElapsed(current.startedAt, current.endedAt, props.nowMs) : "";
  };
  const displayTitle = () => {
    const current = task();
    return current ? formatConvoyTaskTitle(current, 92) : props.taskID;
  };
  const showDepsInline = () => {
    const current = task();
    return Boolean(current?.dependsOn && current.dependsOn.length > 0) &&
      (current?.status === "queued" || current?.status === "blocked");
  };
  const showStatusTag = () => {
    const status = task()?.status;
    return status === "blocked" || status === "cancelled";
  };

  const rowToneClass = () => {
    switch (task()?.status) {
      case "running":
        return "bg-[var(--accent-surface)]/25";
      case "failed":
      case "blocked":
        return "bg-[var(--danger-surface)]/25";
      default:
        return "";
    }
  };

  const titleToneClass = () => {
    switch (task()?.status) {
      case "running":
      case "failed":
      case "blocked":
        return "font-medium text-[var(--text-primary)]";
      case "succeeded":
        return "text-[var(--text-primary)]";
      default:
        return "text-[var(--text-secondary)]";
    }
  };

  return (
    <Show when={task()}>
      {(current) => (
        <div class={rowToneClass()}>
          <div class="flex items-center gap-1.5 px-3 py-1.5 text-[12px]">
            <button
              type="button"
              onClick={() => toggleSubtaskRowExpanded(rowKey())}
              aria-expanded={expanded()}
              class="flex min-w-0 flex-1 items-center gap-2 text-left cursor-pointer group"
            >
              <ConvoyStatusIcon status={current().status} />
              <Show when={current().agent?.trim() || resolveSessionDelegatedAgent(current().sessionID)}>
                {(agentID) => (
                  <DelegatedAgentBadge agent={agentID()} size="xs" />
                )}
              </Show>
              <span class={`min-w-0 flex-1 truncate ${titleToneClass()}`}>
                {displayTitle()}
              </span>
              <Show when={showStatusTag()}>
                <span class={`shrink-0 text-[10.5px] font-medium ${convoyStatusColor[current().status]}`}>
                  {convoyStatusLabel(current().status)}
                </span>
              </Show>
              <span class="shrink-0 font-mono text-[10.5px] text-[var(--text-faint)]">
                {current().id}
              </span>
              <Show when={showDepsInline()}>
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
              <span class="shrink-0 text-[var(--text-faint)] group-hover:text-[var(--text-secondary)]">
                {expanded() ? <ChevronDown size={12} /> : <ChevronRight size={12} />}
              </span>
            </button>

            <Show when={current().sessionID}>
              <button
                type="button"
                onClick={() => props.onOpenSession(current().sessionID!)}
                title={t("timeline.convoyOpenSession")}
                aria-label={t("timeline.convoyOpenSession")}
                class="shrink-0 rounded p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
              >
                <ExternalLink size={12} />
              </button>
            </Show>
          </div>

          {/* Errors always surface directly without requiring an extra click */}
          <Show when={current().error && !expanded()}>
            <div class="px-8 pb-2 text-[11.5px] leading-snug text-[var(--danger-text)] break-words">
              {current().error}
            </div>
          </Show>

          <Show when={expanded()}>
            <div class="border-t border-[var(--border-subtle)]/50 bg-[var(--bg-inset)]/45 px-3.5 py-2 space-y-1.5 text-[11.5px]">
              <Show when={formatConvoyScopeSummary(current().directory, current().targetPaths)}>
                {(scope) => (
                  <div class="font-mono text-[10.5px] text-[var(--text-muted)]">
                    {t("timeline.convoyTaskScopeLabel", { scope: scope() })}
                  </div>
                )}
              </Show>
              <Show when={current().dependsOn && current().dependsOn!.length > 0}>
                <div class="font-mono text-[10.5px] text-[var(--text-muted)]">
                  {t("timeline.inlineSubtasksDependsOn", {
                    ids: (current().dependsOn ?? []).join(", "),
                  })}
                </div>
              </Show>
              <Show when={current().error}>
                <p class="whitespace-pre-wrap break-words text-[var(--danger-text)]">
                  {current().error}
                </p>
              </Show>
              <Show when={current().summary}>
                <div class="space-y-0.5">
                  <div class="text-[10.5px] font-medium text-[var(--text-muted)]">
                    {t("timeline.inlineSubtasksSummaryLabel")}
                  </div>
                  <p class="whitespace-pre-wrap break-words leading-relaxed text-[var(--text-secondary)]">
                    {current().summary}
                  </p>
                </div>
              </Show>
              <div class="space-y-0.5">
                <div class="text-[10.5px] font-medium text-[var(--text-muted)]">
                  {t("timeline.inlineSubtasksPromptLabel")}
                </div>
                <p class="whitespace-pre-wrap break-words leading-relaxed text-[var(--text-muted)]">
                  {current().prompt}
                </p>
              </div>
            </div>
          </Show>
        </div>
      )}
    </Show>
  );
}

export function CollapsibleSubtaskGroup(props: {
  groupKey: string;
  label: string;
  taskIDs: string[];
  resolveTask: (taskID: string) => ConvoyTaskState | undefined;
  planID: string;
  nowMs: number;
  onOpenSession: (sessionID: string) => void;
}) {
  const expanded = () => isSubtaskRowExpanded(props.groupKey);
  const previewIDs = createMemo(() => {
    const ids = props.taskIDs.slice(0, 4);
    return props.taskIDs.length > 4 ? `${ids.join(", ")}…` : ids.join(", ");
  });

  return (
    <div>
      <button
        type="button"
        onClick={() => toggleSubtaskRowExpanded(props.groupKey)}
        aria-expanded={expanded()}
        class="flex w-full items-center gap-2 bg-[var(--bg-inset)]/35 px-3 py-1.5 text-left text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
      >
        {expanded() ? (
          <ChevronDown size={12} class="shrink-0" />
        ) : (
          <ChevronRight size={12} class="shrink-0" />
        )}
        <span class="font-medium text-[var(--text-secondary)]">{props.label}</span>
        <Show when={!expanded()}>
          <span class="min-w-0 flex-1 truncate font-mono text-[10.5px] text-[var(--text-faint)]">
            {previewIDs()}
          </span>
        </Show>
      </button>
      <Show when={expanded()}>
        <div class="divide-y divide-[var(--border-subtle)]/65 border-t border-[var(--border-subtle)]/60">
          <For each={props.taskIDs}>
            {(taskID) => (
              <LiveSubtaskRow
                planID={props.planID}
                taskID={taskID}
                resolveTask={props.resolveTask}
                nowMs={props.nowMs}
                onOpenSession={props.onOpenSession}
              />
            )}
          </For>
        </div>
      </Show>
    </div>
  );
}

export function LiveSubtaskMonitorList(props: {
  planID: string;
  groups: ConvoyMonitorGroups;
  resolveTask: (taskID: string) => ConvoyTaskState | undefined;
  nowMs: number;
  onOpenSession: (sessionID: string) => void;
}) {
  return (
    <div class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 divide-y divide-[var(--border-subtle)]/65">
      <Show
        when={props.groups.compactAll}
        fallback={
          <>
            <For each={props.groups.primaryIDs}>
              {(taskID) => (
                <LiveSubtaskRow
                  planID={props.planID}
                  taskID={taskID}
                  resolveTask={props.resolveTask}
                  nowMs={props.nowMs}
                  onOpenSession={props.onOpenSession}
                />
              )}
            </For>
            <Show when={props.groups.queuedIDs.length > 0}>
              <CollapsibleSubtaskGroup
                groupKey={`group:${props.planID}:queued`}
                label={t("timeline.inlineSubtasksGroupQueued", {
                  count: props.groups.queuedIDs.length,
                })}
                taskIDs={props.groups.queuedIDs}
                resolveTask={props.resolveTask}
                planID={props.planID}
                nowMs={props.nowMs}
                onOpenSession={props.onOpenSession}
              />
            </Show>
            <Show when={props.groups.doneIDs.length > 0}>
              <CollapsibleSubtaskGroup
                groupKey={`group:${props.planID}:done`}
                label={t("timeline.inlineSubtasksGroupDone", {
                  count: props.groups.doneIDs.length,
                })}
                taskIDs={props.groups.doneIDs}
                resolveTask={props.resolveTask}
                planID={props.planID}
                nowMs={props.nowMs}
                onOpenSession={props.onOpenSession}
              />
            </Show>
            <Show when={props.groups.cancelledIDs.length > 0}>
              <CollapsibleSubtaskGroup
                groupKey={`group:${props.planID}:cancelled`}
                label={t("timeline.inlineSubtasksGroupCancelled", {
                  count: props.groups.cancelledIDs.length,
                })}
                taskIDs={props.groups.cancelledIDs}
                resolveTask={props.resolveTask}
                planID={props.planID}
                nowMs={props.nowMs}
                onOpenSession={props.onOpenSession}
              />
            </Show>
          </>
        }
      >
        <For each={props.groups.allSortedIDs}>
          {(taskID) => (
            <LiveSubtaskRow
              planID={props.planID}
              taskID={taskID}
              resolveTask={props.resolveTask}
              nowMs={props.nowMs}
              onOpenSession={props.onOpenSession}
            />
          )}
        </For>
      </Show>
    </div>
  );
}

export function ConvoyFinalizeBadge(props: {
  status?: ConvoyFinalizeStatus;
  turnStatus?: ConvoyFinalizeTurnStatus;
  hasIssues?: boolean;
  compact?: boolean;
}) {
  const pad = () => (props.compact ? "px-1.5 py-0.5 text-[10.5px]" : "px-2.5 py-1 text-[11px]");
  const iconSize = () => (props.compact ? 10 : 11);
  const badge = createMemo(() => {
    if (props.status === "pending") {
      return { tone: "accent" as const, icon: "spin" as const, label: t("timeline.inlineSubtasksFinalizingBadge") };
    }
    if (props.status !== "dispatched") return null;
    if (props.turnStatus === "running") {
      return {
        tone: "accent" as const,
        icon: "spin" as const,
        label: props.hasIssues ? t("timeline.inlineSubtasksHandlingIssuesBadge") : t("timeline.inlineSubtasksHandlingBadge"),
      };
    }
    if (props.turnStatus === "failed") {
      return { tone: "danger" as const, icon: "error" as const, label: t("timeline.inlineSubtasksHandleFailedBadge") };
    }
    if (props.turnStatus === "completed") {
      return {
        tone: "ok" as const,
        icon: "check" as const,
        label: props.hasIssues ? t("timeline.inlineSubtasksHandledIssuesBadge") : t("timeline.inlineSubtasksHandledBadge"),
      };
    }
    return { tone: "ok" as const, icon: "check" as const, label: t("timeline.inlineSubtasksFinalizedBadge") };
  });
  return (
    <Show when={badge()}>
      {(b) => (
        <span
          class={`inline-flex items-center gap-1 rounded-lg font-medium ${pad()} ${
            b().tone === "danger"
              ? "bg-[var(--danger-surface)]/75 text-[var(--danger-text)]"
              : b().tone === "accent"
                ? "bg-[var(--accent-surface)]/70 text-[var(--accent-primary)]"
                : "bg-[var(--ok-surface)]/70 text-[var(--ok-text)]"
          }`}
        >
          <Show when={b().icon === "spin"}><LoaderCircle size={iconSize()} class="animate-spin" /></Show>
          <Show when={b().icon === "check"}><CheckCircle2 size={iconSize()} /></Show>
          <Show when={b().icon === "error"}><XCircle size={iconSize()} /></Show>
          <span>{b().label}</span>
        </span>
      )}
    </Show>
  );
}

export function ConvoyNoticeBanner(props: {
  error: string | null;
  plan: ConvoyPlan | null;
  canResolveConflict: boolean;
  onResolveConflict: (err: string) => void;
}) {
  const conflictError = createMemo(() => {
    const p = props.plan;
    if (!props.canResolveConflict) return "";
    if (p?.finalizeStatus === "dispatched" && p.finalizeTurnStatus !== "failed") return "";
    const taskConflict = p?.tasks.find((item) => item.status === "failed" && item.error && isSandboxMergeConflictError(item.error))?.error ?? "";
    const raw = props.error || p?.mergeError || taskConflict;
    return raw && isSandboxMergeConflictError(raw) ? raw : "";
  });

  const message = createMemo(() => {
    if (props.error) return props.error;
    const p = props.plan;
    if (!p) return null;
    if (p.finalizeError) return t("timeline.inlineSubtasksFinalizeFailed", { error: p.finalizeError });
    if (p.finalizeTurnStatus === "failed" && p.finalizeTurnError) {
      return t("timeline.inlineSubtasksHandleFailedNotice", { error: p.finalizeTurnError });
    }
    if (!p.mergedAt && p.mergeError) {
      return p.finalizeStatus === "dispatched" && p.finalizeTurnStatus !== "failed"
        ? t("timeline.inlineSubtasksMergeConflictNotice")
        : p.mergeError;
    }
    return conflictError() || null;
  });

  return (
    <Show when={message()}>
      {(text) => (
        <div class="flex items-center justify-between gap-2 flex-wrap border-b border-[var(--danger-border)] bg-[var(--danger-surface)]/60 px-3.5 py-1.5 text-[12px] text-[var(--danger-text)] break-words">
          <span class="min-w-0 flex-1">{text()}</span>
          <Show when={conflictError()}>
            {(err) => (
              <button
                type="button"
                onClick={() => props.onResolveConflict(err())}
                class="shrink-0 inline-flex items-center gap-1 rounded-md border border-[var(--danger-border)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] font-semibold text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
              >
                <Sparkles size={11} class="text-[var(--accent-primary)]" />
                <span>{t("timeline.convoyResolveConflictWithAI")}</span>
              </button>
            )}
          </Show>
        </div>
      )}
    </Show>
  );
}
