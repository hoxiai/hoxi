// web/src/components/timeline/InlineSubtaskPlanCard.tsx
import {
  batch, createEffect, createMemo, createRenderEffect, createSignal, For, onCleanup, Show, untrack,
} from "solid-js";
import { Edit3, LoaderCircle, Workflow } from "lucide-solid";
import { t } from "../../i18n";
import {
  bindInlineConvoyPlan, buildConvoyCompletionSummaryPrompt, buildConvoyConflictResolutionPrompt,
  buildConvoyTaskSpecs, cancelConvoyPlan, canDelegateSubagentsInSession,
  clearBoundInlineConvoyPlan, computeLegacySubtaskPlanCardKey, computeSubtaskPlanCardKey,
  createConvoyPlan, ensureFullSessionHistory, errorMessageOf, fetchConvoyPlan,
  getBoundInlineConvoyPlanID, getCachedConvoyPlan, getLegacyInlineConvoyPlanID,
  hasLegacyInlineConvoyBinding, hasOlderSessionHistory, httpErrorStatus, isConvoyPlanSettled,
  isConvoyPlanTerminal, isLiveAssistantTurnCompletedNormally, isSubtaskRowExpanded,
  listSessionDelegatableSubagents, mergeConvoyPlan, migrateLegacyInlineConvoyPlan,
  parseSubtaskPlanBlock, partitionConvoyTasksForMonitor, recordSessionConvoyPlan,
  resolveConvoyModelForSession, restoreInlineConvoyPlan, retainMountedInlineSubtaskCard,
  retryConvoyPlan, selectSession, sessionDirectory, setSubtaskRowsExpanded, submitSessionPrompt,
  summarizeConvoyPlanCounts, workspace, type ConvoyPlan, type ConvoyTaskState,
} from "../../store/workspace";
import {
  CollapsibleSubtaskGroup, ConvoyNoticeBanner, convoyStatusColor, convoyStatusLabel,
  DraftSubtaskList, formatConvoyBuildSpecsError, LiveSubtaskRow, PlanProgressBar,
  type EditableSubtask,
} from "./inline-subtask-rows";
import {
  DraftSubtaskFooter, LiveSubtaskFooter, type InlinePlanRestoreState,
} from "./inline-subtask-footer";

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
  const [boundPlanEntry, setBoundPlanEntry] = createSignal<{
    cardKey: string;
    plan: ConvoyPlan;
  } | null>(null);
  const plan = createMemo(() => {
    const entry = boundPlanEntry();
    const key = cardKey();
    return entry && key && entry.cardKey === key ? entry.plan : null;
  });
  const setPlanForKey = (key: string, next: ConvoyPlan | null) => {
    if (!key || !next) {
      setBoundPlanEntry(null);
      return;
    }
    setBoundPlanEntry({ cardKey: key, plan: next });
  };
  const [restoreState, setRestoreState] = createSignal<InlinePlanRestoreState>("unbound");
  const [restoreError, setRestoreError] = createSignal<string | null>(null);
  const [restoreRetryNonce, setRestoreRetryNonce] = createSignal(0);
  const [loadingFullHistory, setLoadingFullHistory] = createSignal(false);
  const [starting, setStarting] = createSignal(false);
  const [retrying, setRetrying] = createSignal(false);
  const [merging, setMerging] = createSignal(false);
  const [summarizing, setSummarizing] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());

  let initializedSig = "";
  let lastCardKey = "";
  let fetchGen = 0;

  // Clear stale bound plan and per-card transient state immediately when this reused card switches keys
  createRenderEffect(() => {
    const key = cardKey();
    if (key === lastCardKey) return;
    lastCardKey = key;
    fetchGen++;
    batch(() => {
      setBoundPlanEntry((prev) => (prev && prev.cardKey === key ? prev : null));
      setRestoreState("unbound");
      setRestoreError(null);
      setStarting(false);
      setRetrying(false);
      setMerging(false);
      setSummarizing(false);
      setEditing(false);
      setError(null);
    });
  });

  const canDelegateAgents = createMemo(() => canDelegateSubagentsInSession(sessionID()));
  const delegatableAgents = createMemo(() =>
    listSessionDelegatableSubagents(sessionID(), {
      primaryMode: "build",
      includeHidden: true,
    })
  );

  // Sync initial parsed tasks when the block finishes streaming or card key switches
  createEffect(() => {
    const p = parsed();
    const key = cardKey();
    if (!p) return;
    const sig = `${key}::${p.title}::${p.concurrency}::${p.tasks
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
    setError(p.validationError ? formatConvoyBuildSpecsError(p.validationError) : null);
  });

  // Restore bound plan (distinguishing unbound, checking, awaiting-history, and transient lookup failure)
  createEffect(() => {
    void restoreRetryNonce();
    const p = parsed();
    const sid = sessionID();
    const key = cardKey();
    const legacy = legacyCardKey();
    const historyIncomplete = Boolean(
      sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])
    );
    if (!p || !key) {
      setRestoreState("unbound");
      setRestoreError(null);
      return;
    }
    const exactID = getBoundInlineConvoyPlanID(key);
    if (exactID && untrack(() => plan()?.id) === exactID) {
      setRestoreState("unbound");
      setRestoreError(null);
      return;
    }
    const legacyID = exactID ? undefined : getLegacyInlineConvoyPlanID(legacy, key);
    if (!exactID && !legacyID) {
      setRestoreState("unbound");
      setRestoreError(null);
      return;
    }
    if (!exactID && legacyID && historyIncomplete) {
      setRestoreState("awaiting-history");
      setRestoreError(null);
      return;
    }
    const gen = ++fetchGen;
    setRestoreState("checking");
    setRestoreError(null);
    restoreInlineConvoyPlan(p, sid, key, legacy)
      .then((restored) => {
        if (gen !== fetchGen || untrack(cardKey) !== key || untrack(starting)) {
          return;
        }
        if (!restored) {
          const stillIncomplete = Boolean(
            sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])
          );
          if (!exactID && stillIncomplete && getLegacyInlineConvoyPlanID(legacy, key)) {
            setRestoreState("awaiting-history");
          } else {
            setRestoreState("unbound");
          }
          return;
        }
        if (untrack(plan)) return;
        if (restored.legacyKey && getBoundInlineConvoyPlanID(key)) {
          setRestoreState("unbound");
          return;
        }
        if (!restored.legacyKey && getBoundInlineConvoyPlanID(key) !== restored.plan.id) {
          setRestoreState("unbound");
          return;
        }
        batch(() => {
          if (
            restored.legacyKey &&
            !migrateLegacyInlineConvoyPlan(restored.legacyKey, key, restored.plan.id)
          ) {
            setRestoreState("unbound");
            return;
          }
          setPlanForKey(key, restored.plan);
          setRestoreState("unbound");
          setRestoreError(null);
          recordSessionConvoyPlan(sid, restored.plan);
        });
      })
      .catch((err) => {
        if (gen !== fetchGen || untrack(cardKey) !== key) return;
        if (httpErrorStatus(err) === 404) {
          setRestoreState("unbound");
          setRestoreError(null);
          return;
        }
        setRestoreState("failed");
        setRestoreError(errorMessageOf(err, t("timeline.inlineSubtasksRestoreFailed")));
      });
  });

  // Mirror SSE-pushed plan snapshots into this card immediately
  createEffect(() => {
    const key = cardKey();
    const current = plan();
    const cached = current ? getCachedConvoyPlan(current.id) : undefined;
    if (key && current && cached && cached !== current) {
      setPlanForKey(key, cached);
    }
  });

  // Poll live status while tasks are running or backend finalization is pending
  createEffect(() => {
    const key = cardKey();
    const current = plan();
    if (!key || !current || isConvoyPlanSettled(current)) return;
    const activeID = current.id;
    const ownerSessionID = sessionID();
    let disposed = false;
    const timer = setInterval(() => {
      fetchConvoyPlan(activeID)
        .then((next) => {
          if (disposed || untrack(cardKey) !== key || untrack(() => plan()?.id) !== next.id) return;
          setPlanForKey(key, next);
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

  const onLoadFullHistory = async () => {
    const sid = sessionID();
    if (!sid || loadingFullHistory()) return;
    setLoadingFullHistory(true);
    setRestoreError(null);
    try {
      await ensureFullSessionHistory(sid);
    } catch (err) {
      setRestoreError(errorMessageOf(err, t("timeline.inlineSubtasksRestoreFailed")));
    } finally {
      setLoadingFullHistory(false);
    }
  };

  const onRetryRestore = () => {
    setRestoreError(null);
    setRestoreRetryNonce((n) => n + 1);
  };

  const onStart = async () => {
    const dir = directory().trim();
    const key = cardKey();
    if (!dir || starting() || restoreState() !== "unbound" || plan()) return;
    const built = buildConvoyTaskSpecs(tasks(), { allowAgent: canDelegateAgents() });
    if ("error" in built) {
      setError(formatConvoyBuildSpecsError(built));
      return;
    }
    fetchGen++;
    setStarting(true);
    setError(null);
    const sid = sessionID();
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
      if (key) bindInlineConvoyPlan(key, created.id);
      recordSessionConvoyPlan(sid, created);
      if (untrack(cardKey) !== key) return;
      batch(() => {
        setPlanForKey(key, created);
        setRestoreState("unbound");
        setRestoreError(null);
        setEditing(false);
      });
    } catch (err) {
      if (untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (untrack(cardKey) === key) setStarting(false);
    }
  };

  // Auto-launch background subtasks only for normally completed live-streamed assistant turns
  createEffect(() => {
    const p = parsed();
    const sid = sessionID();
    const key = cardKey();
    const legacy = legacyCardKey();
    const dir = directory().trim();
    const msgID = cardMessageID();
    if (!p?.autoStart || !key || !dir) return;
    if (!isLiveAssistantTurnCompletedNormally(sid, msgID)) return;
    if (plan() || starting() || restoreState() !== "unbound" || editing() || tasks().length === 0) {
      return;
    }
    if (p.validationError) {
      setError(formatConvoyBuildSpecsError(p.validationError));
      return;
    }
    const built = buildConvoyTaskSpecs(tasks(), { allowAgent: canDelegateAgents() });
    if ("error" in built) {
      setError(formatConvoyBuildSpecsError(built));
      return;
    }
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
    const key = cardKey();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || isConvoyPlanTerminal(current.status)) return;
    if (boundID && boundID !== current.id) return;
    try {
      const updated = await cancelConvoyPlan(current.id);
      if (untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      if (untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    }
  };

  const onRetry = async () => {
    const current = plan();
    const key = cardKey();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || retrying()) return;
    if (boundID && boundID !== current.id) return;
    setRetrying(true);
    setError(null);
    try {
      const updated = await retryConvoyPlan(current.id);
      if (untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      if (untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (untrack(cardKey) === key) setRetrying(false);
    }
  };

  const onMerge = async () => {
    const current = plan();
    const key = cardKey();
    const sid = sessionID();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || !sid || merging()) return;
    if (boundID && boundID !== current.id) return;
    setMerging(true);
    setError(null);
    try {
      const updated = await mergeConvoyPlan(current.id, sid);
      if (untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sid, updated);
    } catch (err) {
      if (untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (untrack(cardKey) === key) setMerging(false);
    }
  };

  const onSummarizeInChat = async () => {
    const current = plan();
    const key = cardKey();
    const sid = sessionID();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || !sid || summarizing()) return;
    if (boundID && boundID !== current.id) return;
    setSummarizing(true);
    try {
      await submitSessionPrompt(buildConvoyCompletionSummaryPrompt(current), sid);
    } catch (err) {
      if (untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (untrack(cardKey) === key) setSummarizing(false);
    }
  };

  const onResetPlan = () => {
    fetchGen++;
    const key = cardKey();
    if (key) {
      rememberAutoStartedInlineKey(key);
      clearBoundInlineConvoyPlan(key);
    }
    batch(() => {
      setBoundPlanEntry(null);
      setRestoreState("unbound");
      setRestoreError(null);
      setError(null);
    });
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

  const liveGroups = createMemo(() => partitionConvoyTasksForMonitor(plan(), LARGE_PLAN_THRESHOLD));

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
          error={error() || restoreError()}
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

              <DraftSubtaskFooter
                editing={editing()}
                autoReport={autoReport()}
                taskCount={tasks().length}
                starting={starting()}
                hasDirectory={Boolean(directory().trim())}
                restoreState={restoreState()}
                loadingHistory={
                  loadingFullHistory() ||
                  Boolean(sessionID() && workspace.loadingMessagesBySession[sessionID()!])
                }
                onAddTask={addTask}
                onToggleAutoReport={setAutoReport}
                onStart={() => void onStart()}
                onLoadFullHistory={() => void onLoadFullHistory()}
                onRetryRestore={onRetryRestore}
              />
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

              <LiveSubtaskFooter
                plan={livePlan()}
                hasSession={Boolean(sessionID())}
                canRetry={canRetry()}
                retrying={retrying()}
                merging={merging()}
                summarizing={summarizing()}
                onCancel={() => void onCancel()}
                onRetry={() => void onRetry()}
                onResetPlan={onResetPlan}
                onMerge={() => void onMerge()}
                onSummarizeInChat={() => void onSummarizeInChat()}
              />
            </div>
          )}
        </Show>
      </Show>
    </div>
  );
}
