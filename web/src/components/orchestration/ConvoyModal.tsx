// web/src/components/orchestration/ConvoyModal.tsx
import { createEffect, createMemo, createSignal, For, Index, onCleanup, Show, untrack } from "solid-js";
import { Presence } from "../motion/Presence";
import {
  CheckCircle2, ExternalLink, GitMerge, LoaderCircle, MessageSquareShare, Play, Plus,
  RotateCcw, Sparkles, Square, Trash2, Workflow, X,
} from "lucide-solid";
import { locale, t } from "../../i18n";
import { HelpTip } from "../settings/setting-controls";
import {
  ConvoyFinalizeBadge, ConvoyNoticeBanner, ConvoyStatusIcon, ConvoyTaskScopeInputs,
  formatConvoyBuildSpecsError, PlanProgressBar, type EditableSubtask,
} from "../timeline/inline-subtask-rows";
import { DelegatedAgentBadge } from "../timeline/DelegatedAgentBadge";
import {
  buildConvoyCompletionSummaryPrompt, buildConvoyConflictResolutionPrompt, buildConvoyTaskSpecs,
  cancelConvoyPlan, canDelegateSubagentsInSession, createConvoyHistoryLoader, createConvoyPlan,
  draftConvoyPlan, errorMessageOf, formatConvoyElapsed, formatConvoyScopeSummary,
  formatConvoyTaskTitle, formatEditableTargetPathsInput, getCachedConvoyPlan, isConvoyPlanEvicted, isConvoyPlanSettled,
  listSessionDelegatableSubagents, mergeConvoyPlan,
  recordSessionConvoyPlan, resolveConvoyModelForSession, resolveSessionDelegatedAgent,
  retryConvoyPlan, selectSession, sortConvoyTasksForMonitor, submitSessionPrompt,
  subscribeConvoyPlanPolling, summarizeConvoyPlanCounts, workspace,
  type ConvoyPlan, type ConvoyTaskState, type ConvoyTaskStatus,
} from "../../store/workspace";

function newTask(index: number): EditableSubtask {
  return { id: `task-${index}`, title: "", prompt: "", agent: "", depends: "", directory: "", targetPaths: [] };
}

function isTerminal(status: ConvoyTaskStatus): boolean {
  return status === "succeeded" || status === "failed" || status === "cancelled";
}

const statusColor: Record<string, string> = {
  queued: "text-[var(--text-muted)]",
  running: "text-[var(--accent-primary)]",
  succeeded: "text-[var(--ok-text)]",
  failed: "text-[var(--danger-text)]",
  blocked: "text-[var(--danger-text)]",
  cancelled: "text-[var(--text-muted)]",
};

export default function ConvoyModal(props: {
  open: boolean;
  directory?: string | null;
  onClose: () => void;
}) {
  const [tasks, setTasks] = createSignal<EditableSubtask[]>([newTask(1)]);
  const [title, setTitle] = createSignal("");
  const [goal, setGoal] = createSignal("");
  const [draftedBy, setDraftedBy] = createSignal("");
  const [drafting, setDrafting] = createSignal(false);
  const [concurrency, setConcurrency] = createSignal(3);
  const [autoFinalize, setAutoFinalize] = createSignal(true);
  const [plan, setPlan] = createSignal<ConvoyPlan | null>(null);
  const [history, setHistory] = createSignal<ConvoyPlan[]>([]);
  const [starting, setStarting] = createSignal(false);
  const [retrying, setRetrying] = createSignal(false);
  const [merging, setMerging] = createSignal(false);
  const [summarizing, setSummarizing] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());
  let lastDirectory = "";
  let draftGeneration = 0;
  let viewGeneration = 0;
  const invalidateActions = () => {
    draftGeneration++; viewGeneration++;
    setStarting(false); setRetrying(false); setMerging(false); setSummarizing(false);
  };
  const historyLoader = createConvoyHistoryLoader();
  onCleanup(() => historyLoader.invalidate());

  const canDelegateAgents = createMemo(() =>
    canDelegateSubagentsInSession(workspace.activeSessionID)
  );
  const delegatableAgents = createMemo(() =>
    listSessionDelegatableSubagents(workspace.activeSessionID, {
      primaryMode: "build",
      includeHidden: true,
    })
  );

  const updateTask = (index: number, patch: Partial<EditableSubtask>) => {
    setTasks((current) => current.map((task, i) => (i === index ? { ...task, ...patch } : task)));
  };

  const addTask = () => setTasks((current) => [...current, newTask(current.length + 1)]);
  const removeTask = (index: number) => {
    setTasks((current) => (current.length <= 1 ? current : current.filter((_, i) => i !== index)));
  };

  const statusLabel = (status: ConvoyTaskStatus) => {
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
  };

  createEffect(() => {
    const directory = props.directory?.trim() ?? "";
    if (!props.open || !directory) {
      historyLoader.invalidate();
      return;
    }
    if (directory !== lastDirectory) {
      lastDirectory = directory;
      invalidateActions();
      setPlan(null);
      setError(null);
      setHistory([]);
      setTasks([newTask(1)]);
      setTitle("");
      setGoal("");
      setDraftedBy("");
      setDrafting(false);
    }
    void historyLoader.load(directory).then((plans) => {
      // Stale-read guard: drop responses for another directory or a closed modal.
      if (!plans || untrack(() => !props.open || (props.directory?.trim() ?? "") !== directory)) return;
      const visible = plans.filter(item => !isConvoyPlanEvicted(item.id));
      setHistory(visible);
      if (untrack(() => plan())) return;
      const active = visible.find((item) => !isConvoyPlanSettled(item));
      if (active) setPlan(active);
    });
  });

  // Keep the history entry in sync while the live view polls.
  createEffect(() => {
    const current = plan();
    if (!current) return;
    setHistory((items) => {
      const index = items.findIndex((item) => item.id === current.id);
      if (index < 0) return [current, ...items];
      const next = items.slice();
      next[index] = current;
      return next;
    });
  });

  // Mirror SSE-pushed plan snapshots into the open modal immediately without regressing
  createEffect(() => {
    const current = plan();
    const id = current?.id;
    const cached = id ? getCachedConvoyPlan(id) : undefined;
    if (id && isConvoyPlanEvicted(id)) setPlan(null);
    else if (cached && current && cached !== current && cached.updatedAt >= current.updatedAt) {
      setPlan(cached);
    }
    const items = history();
    const visible = items.filter(item => !isConvoyPlanEvicted(item.id));
    if (visible.length !== items.length) setHistory(visible);
  });

  const activePollingPlanID = createMemo(() => {
    const current = plan();
    return props.open && current && !isConvoyPlanSettled(current) ? current.id : "";
  });

  createEffect(() => {
    const activeID = activePollingPlanID();
    if (!activeID) return;
    const owner = untrack(() => plan()?.parentSessionID);
    const stop = subscribeConvoyPlanPolling(activeID, {
      ownerSessionID: owner,
      onUpdate: (next) => {
        if (untrack(() => plan())?.id === next.id) setPlan(next);
      },
    });
    onCleanup(stop);
  });

  createEffect(() => {
    const current = plan();
    if (!props.open || !current || !current.tasks.some((item) => item.status === "running")) return;
    setNowMs(Date.now());
    const timer = setInterval(() => setNowMs(Date.now()), 1000);
    onCleanup(() => clearInterval(timer));
  });

  const liveCounts = createMemo(() => summarizeConvoyPlanCounts(plan()?.tasks ?? []));
  const liveTaskByID = createMemo(() => {
    const map = new Map<string, ConvoyTaskState>();
    for (const item of plan()?.tasks ?? []) map.set(item.id, item);
    return map;
  });
  const sortedLiveTaskIDs = createMemo(() =>
    sortConvoyTasksForMonitor(plan()?.tasks ?? []).map((item) => item.id)
  );

  const canRetry = createMemo(() => {
    const current = plan();
    if (!current || !isTerminal(current.status)) return false;
    return (
      current.tasks.every((task) => task.status !== "running") &&
      current.tasks.some((task) => task.status !== "succeeded")
    );
  });

  const retry = async () => {
    const current = plan();
    if (!current || retrying()) return;
    const generation = viewGeneration;
    setRetrying(true);
    setError(null);
    try {
      const updated = await retryConvoyPlan(current.id);
      if (updated.parentSessionID) recordSessionConvoyPlan(updated.parentSessionID, updated);
      if (generation === viewGeneration && plan()?.id === current.id) setPlan(updated);
    } catch (err) {
      if (generation === viewGeneration && plan()?.id === current.id) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (generation === viewGeneration) setRetrying(false);
    }
  };

  const openSession = (sessionID?: string) => {
    if (!sessionID) return;
    void selectSession(sessionID);
    props.onClose();
  };

  createEffect(() => {
    if (!props.open) {
      invalidateActions();
      setError(null);
      setDrafting(false);
    }
  });

  const generateDraft = async () => {
    const dir = props.directory?.trim();
    const text = goal().trim();
    if (!dir || !text || drafting()) return;
    const generation = ++draftGeneration;
    setDrafting(true);
    setError(null);
    try {
      const selected = resolveConvoyModelForSession(workspace.activeSessionID);
      const draft = await draftConvoyPlan({
        directory: dir,
        ...(workspace.activeSessionID ? { parentSessionID: workspace.activeSessionID } : {}),
        goal: text,
        locale: locale(),
        ...(selected.providerID && selected.model
          ? { providerID: selected.providerID, modelID: selected.model }
          : {}),
      });
      if (generation !== draftGeneration) return;
      setTitle(draft.title ?? "");
      setConcurrency(draft.concurrency > 0 ? draft.concurrency : 3);
      setDraftedBy(draft.model || "");
      setTasks(
        draft.tasks.length > 0
          ? draft.tasks.map((task) => ({
              id: task.id,
              title: task.title ?? "",
              prompt: task.prompt,
              agent: canDelegateAgents() ? (task.agent ?? "") : "",
              depends: (task.dependsOn ?? []).join(", "),
              directory: task.directory ?? "",
              targetPaths: [...(task.targetPaths ?? [])],
              targetPathsDirty: false,
            }))
          : [newTask(1)]
      );
    } catch (err) {
      if (generation !== draftGeneration) return;
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (generation === draftGeneration) setDrafting(false);
    }
  };

  const start = async () => {
    const dir = props.directory?.trim();
    if (!dir || starting()) return;
    const built = buildConvoyTaskSpecs(tasks(), { allowAgent: canDelegateAgents() });
    if ("error" in built) {
      setError(formatConvoyBuildSpecsError(built));
      return;
    }
    const generation = viewGeneration;
    setStarting(true);
    setError(null);
    const sid = workspace.activeSessionID;
    const selected = resolveConvoyModelForSession(sid);
    try {
      const created = await createConvoyPlan({
        directory: dir,
        ...(sid ? { parentSessionID: sid, autoFinalize: autoFinalize(), autoMerge: autoFinalize() } : {}),
        ...(title().trim() ? { title: title().trim() } : {}),
        ...selected,
        concurrency: concurrency(),
        tasks: built.specs,
      });
      if (generation === viewGeneration && props.open && sid === workspace.activeSessionID && !plan()) setPlan(created);
    } catch (err) {
      if (generation === viewGeneration) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (generation === viewGeneration) setStarting(false);
    }
  };

  const targetSessionID = () => plan()?.parentSessionID || workspace.activeSessionID || "";

  const mergeIntoSession = async () => {
    const current = plan();
    const sid = targetSessionID();
    if (!current || !sid || merging()) return;
    const generation = viewGeneration;
    setMerging(true);
    setError(null);
    try {
      const updated = await mergeConvoyPlan(current.id, sid);
      if (generation === viewGeneration && untrack(plan)?.id === updated.id) setPlan(updated);
      recordSessionConvoyPlan(sid, updated);
    } catch (err) {
      if (generation === viewGeneration && untrack(plan)?.id === current.id) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (generation === viewGeneration) setMerging(false);
    }
  };

  const summarizeInChat = async () => {
    const current = plan();
    const sid = targetSessionID();
    if (!current || !sid || summarizing()) return;
    const generation = viewGeneration;
    setSummarizing(true);
    setError(null);
    try {
      await submitSessionPrompt(buildConvoyCompletionSummaryPrompt(current), sid);
      if (generation === viewGeneration && plan()?.id === current.id) props.onClose();
    } catch (err) {
      if (generation === viewGeneration && plan()?.id === current.id) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (generation === viewGeneration) setSummarizing(false);
    }
  };

  const cancel = async () => {
    const current = plan();
    if (!current || isTerminal(current.status)) return;
    const generation = viewGeneration;
    try {
      const updated = await cancelConvoyPlan(current.id);
      if (updated.parentSessionID) recordSessionConvoyPlan(updated.parentSessionID, updated);
      if (generation === viewGeneration && plan()?.id === current.id) setPlan(updated);
    } catch (err) {
      if (generation === viewGeneration && plan()?.id === current.id) setError(errorMessageOf(err, t("common.error")));
    }
  };

  const reset = () => {
    invalidateActions();
    setPlan(null);
    setError(null);
    setTitle("");
    setGoal("");
    setDraftedBy("");
    setDrafting(false);
  };

  return (
    <Presence when={props.open}>
      {(state) => (
      <div
        data-state={state()}
        class="hoxi-modal-backdrop fixed inset-0 z-[80] flex items-start justify-center px-4 pt-[8vh]"
        onMouseDown={(event) => {
          if (event.target === event.currentTarget) props.onClose();
        }}
      >
        <div class="hoxi-modal-panel hoxi-elevation-4 w-full max-w-3xl overflow-hidden rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)]">
          <div class="flex items-center gap-2 border-b border-[var(--border-subtle)] px-3.5 py-2.5">
            <Workflow size={15} class="shrink-0 text-[var(--accent-primary)]" />
            <div class="flex items-center gap-2 min-w-0">
              <span class="text-[13px] font-semibold text-[var(--text-primary)] truncate">{t("timeline.convoyTitle")}</span>
              <HelpTip text={t("timeline.convoySubtitle")} />
            </div>
            <button
              type="button"
              onClick={props.onClose}
              class="ml-auto rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
            >
              <X size={14} />
            </button>
          </div>

          <ConvoyNoticeBanner
            error={error() ? (plan() ? t("timeline.convoyRunError", { error: error() || "" }) : error()) : null}
            plan={plan()}
            canResolveConflict={Boolean(plan() && targetSessionID())}
            onResolveConflict={(err) => {
              const p = plan();
              const sid = targetSessionID();
              if (!p || !sid) return;
              setError(null);
              void submitSessionPrompt(buildConvoyConflictResolutionPrompt(p, err), sid);
              props.onClose();
            }}
          />

          <Show
            when={plan()}
            fallback={
              <div class="max-h-[60vh] overflow-y-auto p-3">
                <Show when={history().length > 0}>
                  <div class="mb-3">
                    <div class="mb-1.5 text-[11px] font-medium uppercase tracking-wide text-[var(--text-muted)]">
                      {t("timeline.convoyHistory")}
                    </div>
                    <div class="flex flex-col gap-1">
                      <For each={history().slice(0, 6)}>
                        {(item) => (
                          <button
                            type="button"
                            onClick={() => {
                              invalidateActions();
                              setError(null);
                              setPlan(item);
                            }}
                            class="flex items-center gap-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-1.5 text-left text-[12px] hover:bg-[var(--bg-hover)] cursor-pointer"
                          >
                            <ConvoyStatusIcon status={item.status} />
                            <span class="min-w-0 flex-1 truncate text-[var(--text-primary)]">{item.title}</span>
                            <span class={`shrink-0 text-[11px] ${statusColor[item.status]}`}>{statusLabel(item.status)}</span>
                          </button>
                        )}
                      </For>
                    </div>
                  </div>
                </Show>
                <div class="mb-3 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-2">
                  <div class="mb-1.5 flex items-center gap-1.5 text-[11px] font-medium uppercase tracking-wide text-[var(--text-muted)]">
                    <Sparkles size={12} class="text-[var(--accent-primary)]" />
                    {t("timeline.convoyDraftLabel")}
                  </div>
                  <textarea
                    value={goal()}
                    onInput={(event) => setGoal(event.currentTarget.value)}
                    placeholder={t("timeline.convoyDraftPlaceholder")}
                    rows={2}
                    class="w-full resize-y rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1.5 text-[12px] leading-snug text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                  />
                  <div class="mt-1.5 flex items-center gap-2">
                    <p class="min-w-0 flex-1 text-[11px] text-[var(--text-faint)]">
                      {draftedBy()
                        ? t("timeline.convoyDraftBy", { model: draftedBy() })
                        : t("timeline.convoyDraftNote")}
                    </p>
                    <button
                      type="button"
                      onClick={() => void generateDraft()}
                      disabled={drafting() || !props.directory || !goal().trim()}
                      class="inline-flex shrink-0 items-center gap-1.5 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
                    >
                      <Show when={!drafting()} fallback={<LoaderCircle size={12} class="animate-spin" />}>
                        <Sparkles size={12} />
                      </Show>
                      {drafting() ? t("timeline.convoyDraftGenerating") : t("timeline.convoyDraftGenerate")}
                    </button>
                  </div>
                </div>
                <input
                  value={title()}
                  onInput={(event) => setTitle(event.currentTarget.value)}
                  placeholder={t("timeline.convoyTitlePlaceholder")}
                  class="mb-2 w-full rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                />
                <Index each={tasks()}>
                  {(task, index) => (
                    <div class="mb-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-2">
                      <div class="flex flex-wrap items-center gap-2">
                        <input
                          value={task().id}
                          onInput={(event) => updateTask(index, { id: event.currentTarget.value })}
                          placeholder={t("timeline.convoyTaskID")}
                          class="w-28 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 font-mono text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                        />
                        <input
                          value={task().title}
                          onInput={(event) => updateTask(index, { title: event.currentTarget.value })}
                          placeholder={t("timeline.convoyTaskTitlePlaceholder")}
                          class="min-w-[140px] flex-1 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                        />
                        <Show when={canDelegateAgents() && (delegatableAgents().length > 0 || task().agent.trim())}>
                          <select
                            value={task().agent}
                            onChange={(event) => updateTask(index, { agent: event.currentTarget.value })}
                            title={t("timeline.subtaskAgentLabel")}
                            class="max-w-[140px] rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 font-mono text-[11.5px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)] cursor-pointer"
                          >
                            <option value="">{t("timeline.subtaskAgentDefault", { mode: "build" })}</option>
                            <Show
                              when={
                                task().agent.trim() &&
                                !delegatableAgents().some((opt) => opt.id === task().agent.trim())
                              }
                            >
                              <option value={task().agent.trim()}>@{task().agent.trim()}</option>
                            </Show>
                            <For each={delegatableAgents()}>
                              {(opt) => <option value={opt.id}>@{opt.id}</option>}
                            </For>
                          </select>
                        </Show>
                        <input
                          value={task().depends}
                          onInput={(event) => updateTask(index, { depends: event.currentTarget.value })}
                          placeholder={t("timeline.convoyDependsPlaceholder")}
                          class="w-44 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                        />
                        <button
                          type="button"
                          onClick={() => removeTask(index)}
                          disabled={tasks().length <= 1}
                          title={t("timeline.convoyRemoveTask")}
                          class="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--danger-text)] disabled:opacity-30 cursor-pointer"
                        >
                          <Trash2 size={13} />
                        </button>
                      </div>
                      <div class="mt-1.5">
                        <ConvoyTaskScopeInputs
                          directory={task().directory}
                          targetPaths={formatEditableTargetPathsInput(task())}
                          onDirectoryInput={(directory) => updateTask(index, { directory })}
                          onTargetPathsInput={(targetPathsInput) =>
                            updateTask(index, { targetPathsInput, targetPathsDirty: true })
                          }
                        />
                      </div>
                      <textarea
                        value={task().prompt}
                        onInput={(event) => updateTask(index, { prompt: event.currentTarget.value })}
                        placeholder={t("timeline.convoyTaskPlaceholder")}
                        rows={2}
                        class="mt-2 w-full resize-y rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2 py-1.5 text-[12px] leading-snug text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                      />
                    </div>
                  )}
                </Index>

                <div class="mt-1 flex flex-wrap items-center gap-2">
                  <button
                    type="button"
                    onClick={addTask}
                    class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    <Plus size={12} /> {t("timeline.convoyAddTask")}
                  </button>
                  <Show when={workspace.activeSessionID}>
                    <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-muted)] cursor-pointer select-none">
                      <input
                        type="checkbox"
                        checked={autoFinalize()}
                        onChange={(e) => setAutoFinalize(e.currentTarget.checked)}
                        class="rounded accent-[var(--accent-primary)]"
                      />
                      <span>{t("timeline.inlineSubtasksAutoReport")}</span>
                    </label>
                  </Show>
                  <label class="ml-auto inline-flex items-center gap-1.5 text-[12px] text-[var(--text-muted)]">
                    {t("timeline.convoyConcurrency")}
                    <select
                      value={concurrency()}
                      onChange={(event) => setConcurrency(Number(event.currentTarget.value))}
                      class="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-1.5 py-1 text-[12px] text-[var(--text-primary)] outline-none cursor-pointer"
                    >
                      <For each={[1, 2, 3, 4, 5, 6, 8]}>{(value) => <option value={value}>{value}</option>}</For>
                    </select>
                  </label>
                  <button
                    type="button"
                    onClick={() => void start()}
                    disabled={starting() || !props.directory}
                    class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
                  >
                    <Show when={!starting()} fallback={<LoaderCircle size={13} class="animate-spin" />}>
                      <Play size={12} />
                    </Show>
                    {t("timeline.convoyStart")}
                  </button>
                </div>
              </div>
            }
          >
            <PlanProgressBar counts={liveCounts()} />
            <div class="max-h-[60vh] overflow-y-auto p-3">
              <div class="mb-2 flex items-center justify-between gap-2 px-0.5 text-[11px] text-[var(--text-muted)]">
                <p class="min-w-0 flex-1">
                  {plan()?.isolated ? t("timeline.convoyIsolatedNote") : t("timeline.convoySharedNote")}
                </p>
                <span class="shrink-0 font-mono tabular-nums text-[var(--text-secondary)]">
                  {liveCounts().succeeded}/{liveCounts().total}
                </span>
              </div>
              <div class="overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] divide-y divide-[var(--border-subtle)]/65">
                <For each={sortedLiveTaskIDs()}>
                  {(taskID) => {
                    const task = () => liveTaskByID().get(taskID);
                    const elapsed = () => {
                      const current = task();
                      return current ? formatConvoyElapsed(current.startedAt, current.endedAt, nowMs()) : "";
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
                                {(agentID) => (
                                  <DelegatedAgentBadge agent={agentID()} size="xs" />
                                )}
                              </Show>
                              <span class="min-w-0 flex-1 truncate font-medium text-[var(--text-primary)]">
                                {formatConvoyTaskTitle(current(), 92)}
                              </span>
                              <Show when={formatConvoyScopeSummary(current().directory, current().targetPaths)}>
                                {(scope) => (
                                  <span title={t("timeline.convoyTaskScopeLabel", { scope: scope() })} class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-muted)] max-w-[160px] truncate">{scope()}</span>
                                )}
                              </Show>
                              <Show when={current().status === "blocked" || current().status === "cancelled"}>
                                <span class={`shrink-0 text-[10.5px] font-medium ${statusColor[current().status]}`}>
                                  {statusLabel(current().status)}
                                </span>
                              </Show>
                              <span class="shrink-0 font-mono text-[10.5px] text-[var(--text-faint)]">
                                {current().id}
                              </span>
                              <Show when={current().dependsOn && current().dependsOn!.length > 0 && (current().status === "queued" || current().status === "blocked")}>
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
                                  onClick={() => openSession(current().sessionID)}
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
                              <p class="mt-1 pl-5 break-words text-[11.5px] text-[var(--danger-text)]">{current().error}</p>
                            </Show>
                          </div>
                        )}
                      </Show>
                    );
                  }}
                </For>
              </div>
            </div>
            <div class="flex flex-wrap items-center gap-2 border-t border-[var(--border-subtle)] px-3 py-2">
              <span class={`text-[12px] ${statusColor[plan()?.status ?? "queued"]}`}>{statusLabel(plan()?.status ?? "queued")}</span>
              <ConvoyFinalizeBadge status={plan()?.finalizeStatus} compact />
              <Show when={!isTerminal(plan()?.status ?? "queued")}>
                <button
                  type="button"
                  onClick={() => void cancel()}
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  <Square size={11} /> {t("timeline.convoyCancel")}
                </button>
              </Show>
              <Show when={canRetry()}>
                <button
                  type="button"
                  onClick={() => void retry()}
                  disabled={retrying()}
                  class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 disabled:cursor-not-allowed cursor-pointer"
                >
                  <Show when={!retrying()} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                    <RotateCcw size={11} />
                  </Show>
                  {t("timeline.convoyRetry")}
                </button>
              </Show>
              <div class="ml-auto flex items-center gap-2">
                <Show when={plan()?.status === "succeeded" && plan()?.isolated && (plan()?.mergedAt || (plan()?.finalizeStatus !== "pending" && targetSessionID()))}>
                  <Show
                    when={!plan()?.mergedAt}
                    fallback={
                      <span class="inline-flex items-center gap-1 rounded-lg bg-[var(--ok-surface)]/70 px-2 py-1 text-[11px] font-medium text-[var(--ok-text)]">
                        <CheckCircle2 size={11} />
                        <span>{t("timeline.inlineSubtasksMergedBadge")}</span>
                      </span>
                    }
                  >
                    <button
                      type="button"
                      disabled={merging()}
                      onClick={() => void mergeIntoSession()}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)]/60 px-2 py-1 text-[11.5px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-40 cursor-pointer"
                    >
                      <Show when={!merging()} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                        <GitMerge size={11} />
                      </Show>
                      <span>{t("timeline.inlineSubtasksMergeBtn")}</span>
                    </button>
                  </Show>
                </Show>
                <Show when={isTerminal(plan()?.status ?? "queued") && plan()?.finalizeStatus !== "pending" && targetSessionID()}>
                  <button
                    type="button"
                    disabled={summarizing()}
                    onClick={() => void summarizeInChat()}
                    class={`inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11.5px] font-medium disabled:opacity-40 cursor-pointer ${
                      plan()?.finalizeStatus === "dispatched"
                        ? "border border-[var(--border-strong)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                        : "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
                    }`}
                  >
                    <Show when={!summarizing()} fallback={<LoaderCircle size={11} class="animate-spin" />}>
                      <MessageSquareShare size={11} />
                    </Show>
                    <span>{t("timeline.inlineSubtasksSummarizeBtn")}</span>
                  </button>
                </Show>
                <Show when={isTerminal(plan()?.status ?? "queued")}>
                  <button
                    type="button"
                    onClick={reset}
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
          </Show>
        </div>
      </div>
      )}
    </Presence>
  );
}
