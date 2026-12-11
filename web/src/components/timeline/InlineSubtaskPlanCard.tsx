// web/src/components/timeline/InlineSubtaskPlanCard.tsx
import {
  batch, createEffect, createMemo, createRenderEffect, createSignal, For, onCleanup, Show, untrack,
} from "solid-js";
import {
  CheckCircle2, Edit3, GitMerge, LoaderCircle, MessageSquareShare,
  Play, Plus, RotateCcw, Square, Workflow,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  bindInlineConvoyPlan, buildConvoyCompletionSummaryPrompt, buildConvoyConflictResolutionPrompt,
  buildConvoyTaskSpecs, cancelConvoyPlan, canDelegateSubagentsInSession,
  clearBoundInlineConvoyPlan, computeLegacySubtaskPlanCardKey, computeSubtaskPlanCardKey,
  createConvoyPlan, errorMessageOf, fetchConvoyPlan, getBoundInlineConvoyPlanID,
  getCachedConvoyPlan, hasLegacyInlineConvoyBinding, isConvoyPlanSettled, isConvoyPlanTerminal,
  isLiveStreamedAssistantMessage, isSessionBusy, isSubtaskRowExpanded,
  listSessionDelegatableSubagents, MAX_CONVOY_TARGET_PATHS, mergeConvoyPlan,
  migrateLegacyInlineConvoyPlan, parseSubtaskPlanBlock, recordSessionConvoyPlan,
  resolveConvoyModelForSession, restoreInlineConvoyPlan, retainMountedInlineSubtaskCard, retryConvoyPlan, selectSession, sessionDirectory,
  setSubtaskRowsExpanded, sortConvoyTasksForMonitor, submitSessionPrompt, summarizeConvoyPlanCounts,
  workspace, type ConvoyPlan, type ConvoyTaskState,
} from "../../store/workspace";
import {
  CollapsibleSubtaskGroup, ConvoyFinalizeBadge, ConvoyNoticeBanner, convoyStatusColor,
  convoyStatusLabel, DraftSubtaskList, LiveSubtaskRow, PlanProgressBar, type EditableSubtask,
} from "./inline-subtask-rows";
import { useMarkdownStreaming } from "./stream-reveal";

const MAX_AUTO_STARTED_INLINE_KEYS = 200;
const autoStartedInlineKeys = new Set<string>();
function rememberAutoStartedInlineKey(key: string): void {
  if (!key) return;
  autoStartedInlineKeys.add(key);
  if (autoStartedInlineKeys.size > MAX_AUTO_STARTED_INLINE_KEYS) {
    const oldest = autoStartedInlineKeys.values().next().value;
    if (oldest !== undefined) autoStartedInlineKeys.delete(oldest);
  }
}
const LARGE_PLAN_THRESHOLD = 5;

export default function InlineSubtaskPlanCard(props: {
  code: string;
  blockScopeKey?: string;
  ref?: (el: HTMLElement) => void;
}) {
  const parsed = createMemo(() => parseSubtaskPlanBlock(props.code));
  const sessionID = () => workspace.activeSessionID;
  const directory = createMemo(
    () => (sessionID() ? sessionDirectory(sessionID()!) : "") || workspace.rootDir || ""
  );

  const cardKey = createMemo(() => {
    const p = parsed();
    return p ? computeSubtaskPlanCardKey(p, sessionID(), props.blockScopeKey) : "";
  });
  const legacyCardKey = createMemo(() => {
    const p = parsed();
    return p ? computeLegacySubtaskPlanCardKey(p, sessionID()) : "";
  });
  const cardMessageID = createMemo(() => {
    const scope = (props.blockScopeKey || "").trim();
    const sep = scope.indexOf(":");
    return sep > 0 ? scope.slice(0, sep) : "";
  });
  const markdownStreaming = useMarkdownStreaming();
  const [sawSelfStreaming, setSawSelfStreaming] = createSignal(false);
  createEffect(() => {
    if (markdownStreaming()) setSawSelfStreaming(true);
  });
  createRenderEffect(() => {
    const p = parsed();
    const key = cardKey();
    const legacy = legacyCardKey();
    if (!p || !key || !legacy) return;
    onCleanup(retainMountedInlineSubtaskCard(key, legacy, p));
  });

  const [editing, setEditing] = createSignal(false);
  const [title, setTitle] = createSignal("");
  const [concurrency, setConcurrency] = createSignal(3);
  const [tasks, setTasks] = createSignal<EditableSubtask[]>([]);
  const [autoReport, setAutoReport] = createSignal(true);
  const [plan, setPlan] = createSignal<ConvoyPlan | null>(null);
  const [starting, setStarting] = createSignal(false);
  const [retrying, setRetrying] = createSignal(false);
  const [merging, setMerging] = createSignal(false);
  const [summarizing, setSummarizing] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());

  let initializedSig = "";
  let fetchGen = 0;

  const canDelegateAgents = createMemo(() => canDelegateSubagentsInSession(sessionID()));
  const delegatableAgents = createMemo(() =>
    listSessionDelegatableSubagents(sessionID(), {
      primaryMode: "build",
      includeHidden: true,
    })
  );

  // Sync initial parsed tasks when the block finishes streaming
  createEffect(() => {
    const p = parsed();
    if (!p) return;
    const sig = `${p.title}::${p.concurrency}::${p.tasks
      .map(
        (item) =>
          `${item.id}:${item.agent ?? ""}:${item.title ?? ""}:${item.directory ?? ""}:${(item.targetPaths ?? []).join(",")}:${(item.dependsOn ?? []).join(",")}:${item.prompt}`
      )
      .join("|")}`;
    if (sig === initializedSig) return;
    initializedSig = sig;
    setTitle(p.title);
    setConcurrency(p.concurrency);
    setTasks(
      p.tasks.map((item) => ({
        id: item.id,
        title: item.title ?? "",
        prompt: item.prompt,
        agent: item.agent ?? "",
        depends: (item.dependsOn ?? []).join(", "),
        directory: item.directory ?? "",
        targetPaths: [...(item.targetPaths ?? [])],
        targetPathsDirty: false,
      }))
    );
  });

  // Restore bound plan (including unambiguous pre-upgrade legacy bindings)
  createEffect(() => {
    const p = parsed();
    const sid = sessionID();
    const key = cardKey();
    const legacy = legacyCardKey();
    if (!p || !key) return;
    const exactID = getBoundInlineConvoyPlanID(key);
    if (exactID && untrack(() => plan()?.id) === exactID) return;
    if (!exactID && !hasLegacyInlineConvoyBinding(legacy)) return;
    const gen = ++fetchGen;
    restoreInlineConvoyPlan(p, sid, key, legacy)
      .then((restored) => {
        if (!restored || gen !== fetchGen || untrack(cardKey) !== key) return;
        batch(() => {
          if (restored.legacyKey && !migrateLegacyInlineConvoyPlan(restored.legacyKey, key, restored.plan.id)) {
            return;
          }
          setPlan(restored.plan);
          recordSessionConvoyPlan(sid, restored.plan);
        });
      })
      .catch(() => {});
  });

  // Mirror SSE-pushed plan snapshots into this card immediately
  createEffect(() => {
    const id = plan()?.id;
    const cached = id ? getCachedConvoyPlan(id) : undefined;
    if (cached && cached !== untrack(plan)) setPlan(cached);
  });

  // Poll live status while tasks are running or backend finalization is pending
  createEffect(() => {
    const current = plan();
    if (!current || isConvoyPlanSettled(current)) return;
    const activeID = current.id;
    const ownerSessionID = sessionID();
    let disposed = false;
    const timer = setInterval(() => {
      fetchConvoyPlan(activeID)
        .then((next) => {
          if (disposed || untrack(() => plan()?.id) !== next.id) return;
          setPlan(next);
          recordSessionConvoyPlan(ownerSessionID, next);
        })
        .catch(() => {});
    }, 1500);
    onCleanup(() => {
      disposed = true;
      clearInterval(timer);
    });
  });

  // Tick elapsed duration clock only while at least one task is running
  createEffect(() => {
    const current = plan();
    if (!current || !current.tasks.some((item) => item.status === "running")) return;
    setNowMs(Date.now());
    const timer = setInterval(() => setNowMs(Date.now()), 1000);
    onCleanup(() => clearInterval(timer));
  });

  onCleanup(() => {
    fetchGen++;
  });

  const updateTask = (index: number, patch: Partial<EditableSubtask>) => {
    setTasks((current) => current.map((item, i) => (i === index ? { ...item, ...patch } : item)));
  };

  const addTask = () => {
    setTasks((current) => [
      ...current,
      { id: `task-${current.length + 1}`, title: "", prompt: "", agent: "", depends: "", directory: "", targetPaths: [] },
    ]);
  };

  const removeTask = (index: number) => {
    setTasks((current) => (current.length <= 1 ? current : current.filter((_, i) => i !== index)));
  };

  const onStart = async () => {
    const dir = directory().trim();
    if (!dir || starting()) return;
    const built = buildConvoyTaskSpecs(tasks(), { allowAgent: canDelegateAgents() });
    if ("error" in built) {
      setError(
        built.error === "unclosed-quote"
          ? t("timeline.convoyInvalidTargetPaths")
          : built.error === "too-many-targets"
            ? t("timeline.convoyTooManyTargetPaths", { max: MAX_CONVOY_TARGET_PATHS })
            : t("timeline.convoyInvalidTasks")
      );
      return;
    }
    setStarting(true);
    setError(null);
    const sid = sessionID();
    const key = cardKey();
    const selected = resolveConvoyModelForSession(sid);
    try {
      const created = await createConvoyPlan({
        directory: dir,
        ...(sid ? { parentSessionID: sid, autoFinalize: autoReport(), autoMerge: autoReport() } : {}),
        ...(title().trim() ? { title: title().trim() } : {}),
        mode: "build",
        ...selected,
        concurrency: concurrency(),
        tasks: built.specs,
      });
      setPlan(created);
      setEditing(false);
      if (key) bindInlineConvoyPlan(key, created.id);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setStarting(false);
    }
  };

  // Auto-launch background subtasks only for live-observed turns (never historical cards)
  createEffect(() => {
    const p = parsed();
    const sid = sessionID();
    const key = cardKey();
    const legacy = legacyCardKey();
    const dir = directory().trim();
    const msgID = cardMessageID();
    const liveCard = (msgID && sid && isLiveStreamedAssistantMessage(sid, msgID)) || sawSelfStreaming();
    if (!p?.autoStart || !key || !dir || !liveCard) return;
    if ((sid && isSessionBusy(sid)) || markdownStreaming()) return;
    if (plan() || starting() || editing() || tasks().length === 0) return;
    if (
      getBoundInlineConvoyPlanID(key) ||
      hasLegacyInlineConvoyBinding(legacy) ||
      autoStartedInlineKeys.has(key)
    ) {
      return;
    }
    rememberAutoStartedInlineKey(key);
    void onStart();
  });

  const onCancel = async () => {
    const current = plan();
    if (!current || isConvoyPlanTerminal(current.status)) return;
    try {
      const updated = await cancelConvoyPlan(current.id);
      setPlan(updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    }
  };

  const onRetry = async () => {
    const current = plan();
    if (!current || retrying()) return;
    setRetrying(true);
    setError(null);
    try {
      const updated = await retryConvoyPlan(current.id);
      setPlan(updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setRetrying(false);
    }
  };

  const onMerge = async () => {
    const current = plan();
    const sid = sessionID();
    if (!current || !sid || merging()) return;
    setMerging(true);
    setError(null);
    try {
      const updated = await mergeConvoyPlan(current.id, sid);
      setPlan(updated);
      recordSessionConvoyPlan(sid, updated);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setMerging(false);
    }
  };

  const onSummarizeInChat = async () => {
    const current = plan();
    const sid = sessionID();
    if (!current || !sid || summarizing()) return;
    setSummarizing(true);
    try {
      await submitSessionPrompt(buildConvoyCompletionSummaryPrompt(current), sid);
    } catch (err) {
      setError(errorMessageOf(err, t("common.error")));
    } finally {
      setSummarizing(false);
    }
  };

  const onResetPlan = () => {
    const key = cardKey();
    if (key) {
      rememberAutoStartedInlineKey(key);
      clearBoundInlineConvoyPlan(key);
    }
    setPlan(null);
    setError(null);
  };

  const openTaskSession = (targetSessionID: string) => {
    void selectSession(targetSessionID);
  };

  const draftRowKeys = createMemo(() => {
    const key = cardKey() || "draft";
    return tasks().map((item, idx) => `draft:${key}:${item.id || idx}`);
  });

  const allDraftExpanded = createMemo(() => {
    const keys = draftRowKeys();
    return keys.length > 0 && keys.every((key) => isSubtaskRowExpanded(key));
  });

  const liveCounts = createMemo(() => summarizeConvoyPlanCounts(plan()?.tasks ?? []));

  const liveTaskByID = createMemo(() => {
    const map = new Map<string, ConvoyTaskState>();
    for (const item of plan()?.tasks ?? []) {
      map.set(item.id, item);
    }
    return map;
  });

  const resolveLiveTask = (taskID: string) => liveTaskByID().get(taskID);

  const liveGroups = createMemo(() => {
    const current = plan();
    if (!current) {
      return {
        compactAll: false,
        allSortedIDs: [] as string[],
        primaryIDs: [] as string[],
        queuedIDs: [] as string[],
        doneIDs: [] as string[],
        cancelledIDs: [] as string[],
      };
    }
    const allSorted = sortConvoyTasksForMonitor(current.tasks);
    const terminal = isConvoyPlanTerminal(current.status);
    const primaryIDs = allSorted
      .filter(
        (item) => item.status === "running" || item.status === "failed" || item.status === "blocked"
      )
      .map((item) => item.id);
    const queuedIDs = allSorted
      .filter((item) => item.status === "queued")
      .map((item) => item.id);
    const doneIDs = allSorted
      .filter((item) => item.status === "succeeded")
      .map((item) => item.id);
    const cancelledIDs = allSorted
      .filter((item) => item.status === "cancelled")
      .map((item) => item.id);
    const compactAll =
      allSorted.length <= LARGE_PLAN_THRESHOLD || (terminal && primaryIDs.length === 0);
    return {
      compactAll,
      allSortedIDs: allSorted.map((item) => item.id),
      primaryIDs,
      queuedIDs,
      doneIDs,
      cancelledIDs,
    };
  });

  const canRetry = createMemo(() => {
    const current = plan();
    if (!current || !isConvoyPlanTerminal(current.status)) return false;
    return (
      current.tasks.every((task) => task.status !== "running") &&
      current.tasks.some((task) => task.status !== "succeeded")
    );
  });

  return (
    <div
      ref={(el) => props.ref?.(el)}
      class="my-2.5 overflow-hidden rounded-xl border border-[var(--border-strong)]/80 bg-[var(--bg-elevated)]/92 shadow-sm"
    >
      <Show
        when={parsed()}
        fallback={
          <div class="flex items-center gap-2.5 px-3.5 py-3 text-[12px] text-[var(--text-muted)]">
            <LoaderCircle size={14} class="shrink-0 animate-spin text-[var(--accent-primary)]" />
            <span>{t("timeline.inlineSubtasksDrafting")}</span>
          </div>
        }
      >
        {/* Header */}
        <div class="flex flex-wrap items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 px-3.5 py-2">
          <div class="flex items-center gap-2 min-w-0">
            <Workflow size={14} class="shrink-0 text-[var(--accent-primary)]" />
            <span class="truncate text-[13px] font-semibold text-[var(--text-primary)]">
              {plan()?.title || title() || t("timeline.convoyTitle")}
            </span>
            <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
              {t("timeline.inlineSubtasksBadge")}
            </span>
          </div>

          <div class="flex items-center gap-2 shrink-0 text-[11px] text-[var(--text-muted)]">
            <Show
              when={plan()}
              fallback={
                <>
                  <span>{t("timeline.inlineSubtasksCount", { count: tasks().length })}</span>
                  <Show when={!editing() && tasks().length > 0}>
                    <button
                      type="button"
                      onClick={() => setSubtaskRowsExpanded(draftRowKeys(), !allDraftExpanded())}
                      class="rounded-md px-1.5 py-0.5 text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      {allDraftExpanded()
                        ? t("timeline.inlineSubtasksCollapseAll")
                        : t("timeline.inlineSubtasksExpandAll")}
                    </button>
                  </Show>
                  <button
                    type="button"
                    onClick={() => setEditing((v) => !v)}
                    class="inline-flex items-center gap-1 rounded-md border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  >
                    <Edit3 size={11} />
                    <span>
                      {editing()
                        ? t("timeline.inlineSubtasksDoneEditBtn")
                        : t("timeline.inlineSubtasksEditBtn")}
                    </span>
                  </button>
                </>
              }
            >
              {(livePlan) => (
                <div class="flex items-center gap-2">
                  <Show when={liveCounts().running > 0}>
                    <span class="inline-flex items-center gap-1 rounded-full bg-[var(--accent-surface)]/70 px-2 py-0.5 font-medium text-[var(--accent-primary)]">
                      {t("timeline.inlineSubtasksStatusRunning", { count: liveCounts().running })}
                    </span>
                  </Show>
                  <Show when={liveCounts().attention > 0}>
                    <span class="inline-flex items-center gap-1 rounded-full bg-[var(--danger-surface)]/75 px-2 py-0.5 font-medium text-[var(--danger-text)]">
                      {t("timeline.inlineSubtasksStatusAttention", {
                        count: liveCounts().attention,
                      })}
                    </span>
                  </Show>
                  <Show when={liveCounts().queued > 0}>
                    <span>
                      {t("timeline.inlineSubtasksStatusQueued", { count: liveCounts().queued })}
                    </span>
                  </Show>
                  <span class="font-mono tabular-nums text-[var(--text-secondary)]">
                    {liveCounts().succeeded}/{liveCounts().total}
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

        <Show when={plan()}>
          <PlanProgressBar counts={liveCounts()} />
        </Show>

        <ConvoyNoticeBanner
          error={error()}
          plan={plan()}
          canResolveConflict={Boolean(plan() && sessionID())}
          onResolveConflict={(err) => {
            const p = plan();
            const sid = sessionID();
            if (!p || !sid) return;
            setError(null);
            void submitSessionPrompt(buildConvoyConflictResolutionPrompt(p, err), sid);
          }}
        />

        {/* Body: Pre-launch vs Live Plan */}
        <Show
          when={plan()}
          fallback={
            <div class="p-3 space-y-2.5">
              <Show when={editing()}>
                <div class="flex flex-wrap items-center gap-2 pb-0.5">
                  <input
                    value={title()}
                    onInput={(e) => setTitle(e.currentTarget.value)}
                    placeholder={t("timeline.convoyTitlePlaceholder")}
                    class="min-w-[180px] flex-1 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                  />
                  <label class="inline-flex items-center gap-1.5 text-[12px] text-[var(--text-muted)]">
                    {t("timeline.convoyConcurrency")}
                    <select
                      value={concurrency()}
                      onChange={(e) => setConcurrency(Number(e.currentTarget.value))}
                      class="rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-1.5 py-1 text-[12px] text-[var(--text-primary)] outline-none cursor-pointer"
                    >
                      <For each={[1, 2, 3, 4, 5, 6, 8]}>
                        {(val) => <option value={val}>{val}</option>}
                      </For>
                    </select>
                  </label>
                </div>
              </Show>

              <DraftSubtaskList
                cardKey={cardKey()}
                tasks={tasks()}
                editing={editing()}
                showAgentControls={canDelegateAgents()}
                agentOptions={delegatableAgents()}
                onUpdateTask={updateTask}
                onRemoveTask={removeTask}
              />

              {/* Footer Actions */}
              <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                <div class="flex items-center gap-3">
                  <Show when={editing()}>
                    <button
                      type="button"
                      onClick={addTask}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      <Plus size={11} />
                      <span>{t("timeline.convoyAddTask")}</span>
                    </button>
                  </Show>
                  <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-muted)] cursor-pointer select-none">
                    <input
                      type="checkbox"
                      checked={autoReport()}
                      onChange={(e) => setAutoReport(e.currentTarget.checked)}
                      class="rounded accent-[var(--accent-primary)]"
                    />
                    <span>{t("timeline.inlineSubtasksAutoReport")}</span>
                  </label>
                </div>

                <button
                  type="button"
                  disabled={starting() || !directory().trim()}
                  onClick={() => void onStart()}
                  class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
                >
                  <Show
                    when={!starting()}
                    fallback={<LoaderCircle size={12} class="animate-spin" />}
                  >
                    <Play size={11} class="fill-current" />
                  </Show>
                  <span>{t("timeline.inlineSubtasksStartBtn", { count: tasks().length })}</span>
                </button>
              </div>
            </div>
          }
        >
          {(livePlan) => (
            <div class="p-2.5 space-y-2">
              <div class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/75 divide-y divide-[var(--border-subtle)]/65">
                <Show
                  when={liveGroups().compactAll}
                  fallback={
                    <>
                      <For each={liveGroups().primaryIDs}>
                        {(taskID) => (
                          <LiveSubtaskRow
                            planID={livePlan().id}
                            taskID={taskID}
                            resolveTask={resolveLiveTask}
                            nowMs={nowMs()}
                            onOpenSession={openTaskSession}
                          />
                        )}
                      </For>
                      <Show when={liveGroups().queuedIDs.length > 0}>
                        <CollapsibleSubtaskGroup
                          groupKey={`group:${livePlan().id}:queued`}
                          label={t("timeline.inlineSubtasksGroupQueued", {
                            count: liveGroups().queuedIDs.length,
                          })}
                          taskIDs={liveGroups().queuedIDs}
                          resolveTask={resolveLiveTask}
                          planID={livePlan().id}
                          nowMs={nowMs()}
                          onOpenSession={openTaskSession}
                        />
                      </Show>
                      <Show when={liveGroups().doneIDs.length > 0}>
                        <CollapsibleSubtaskGroup
                          groupKey={`group:${livePlan().id}:done`}
                          label={t("timeline.inlineSubtasksGroupDone", {
                            count: liveGroups().doneIDs.length,
                          })}
                          taskIDs={liveGroups().doneIDs}
                          resolveTask={resolveLiveTask}
                          planID={livePlan().id}
                          nowMs={nowMs()}
                          onOpenSession={openTaskSession}
                        />
                      </Show>
                      <Show when={liveGroups().cancelledIDs.length > 0}>
                        <CollapsibleSubtaskGroup
                          groupKey={`group:${livePlan().id}:cancelled`}
                          label={t("timeline.inlineSubtasksGroupCancelled", {
                            count: liveGroups().cancelledIDs.length,
                          })}
                          taskIDs={liveGroups().cancelledIDs}
                          resolveTask={resolveLiveTask}
                          planID={livePlan().id}
                          nowMs={nowMs()}
                          onOpenSession={openTaskSession}
                        />
                      </Show>
                    </>
                  }
                >
                  <For each={liveGroups().allSortedIDs}>
                    {(taskID) => (
                      <LiveSubtaskRow
                        planID={livePlan().id}
                        taskID={taskID}
                        resolveTask={resolveLiveTask}
                        nowMs={nowMs()}
                        onOpenSession={openTaskSession}
                      />
                    )}
                  </For>
                </Show>
              </div>

              {/* Live / Completed Controls */}
              <div class="flex flex-wrap items-center justify-between gap-2 pt-0.5">
                <div class="flex items-center gap-1.5">
                  <Show when={!isConvoyPlanTerminal(livePlan().status)}>
                    <button
                      type="button"
                      onClick={() => void onCancel()}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                    >
                      <Square size={10} />
                      <span>{t("timeline.convoyCancel")}</span>
                    </button>
                  </Show>
                  <Show when={canRetry()}>
                    <button
                      type="button"
                      disabled={retrying()}
                      onClick={() => void onRetry()}
                      class="inline-flex items-center gap-1 rounded-lg border border-[var(--border-strong)] px-2.5 py-1 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
                    >
                      <Show
                        when={!retrying()}
                        fallback={<LoaderCircle size={11} class="animate-spin" />}
                      >
                        <RotateCcw size={11} />
                      </Show>
                      <span>{t("timeline.convoyRetry")}</span>
                    </button>
                  </Show>
                  <Show when={isConvoyPlanTerminal(livePlan().status)}>
                    <button
                      type="button"
                      onClick={onResetPlan}
                      class="rounded-lg border border-[var(--border-strong)] px-2 py-1 text-[11px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                    >
                      {t("timeline.convoyNewPlan")}
                    </button>
                  </Show>
                </div>

                <div class="flex items-center gap-1.5">
                  <Show
                    when={
                      livePlan().status === "succeeded" &&
                      livePlan().isolated &&
                      (livePlan().mergedAt || livePlan().finalizeStatus !== "pending") &&
                      sessionID()
                    }
                  >
                    <Show
                      when={!livePlan().mergedAt}
                      fallback={
                        <span class="inline-flex items-center gap-1 rounded-lg bg-[var(--ok-surface)]/70 px-2.5 py-1 text-[11px] font-medium text-[var(--ok-text)]">
                          <CheckCircle2 size={11} />
                          <span>{t("timeline.inlineSubtasksMergedBadge")}</span>
                        </span>
                      }
                    >
                      <button
                        type="button"
                        disabled={merging()}
                        onClick={() => void onMerge()}
                        class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)]/60 px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-40 cursor-pointer"
                      >
                        <Show
                          when={!merging()}
                          fallback={<LoaderCircle size={11} class="animate-spin" />}
                        >
                          <GitMerge size={11} />
                        </Show>
                        <span>{t("timeline.inlineSubtasksMergeBtn")}</span>
                      </button>
                    </Show>
                  </Show>

                  <ConvoyFinalizeBadge status={livePlan().finalizeStatus} />

                  <Show
                    when={
                      isConvoyPlanTerminal(livePlan().status) &&
                      livePlan().finalizeStatus !== "pending" &&
                      sessionID()
                    }
                  >
                    <button
                      type="button"
                      disabled={summarizing()}
                      onClick={() => void onSummarizeInChat()}
                      class={`inline-flex items-center gap-1.5 rounded-lg px-2.5 py-1 text-[11px] font-medium disabled:opacity-40 cursor-pointer ${
                        livePlan().finalizeStatus === "dispatched"
                          ? "border border-[var(--border-strong)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                          : "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
                      }`}
                    >
                      <Show
                        when={!summarizing()}
                        fallback={<LoaderCircle size={11} class="animate-spin" />}
                      >
                        <MessageSquareShare size={11} />
                      </Show>
                      <span>{t("timeline.inlineSubtasksSummarizeBtn")}</span>
                    </button>
                  </Show>
                </div>
              </div>
            </div>
          )}
        </Show>
      </Show>
    </div>
  );
}
