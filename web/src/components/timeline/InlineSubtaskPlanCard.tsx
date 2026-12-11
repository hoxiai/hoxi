// web/src/components/timeline/InlineSubtaskPlanCard.tsx
import {
  batch, createEffect, createMemo, createRenderEffect, createSignal, For, onCleanup, Show, untrack,
} from "solid-js";
import { Edit3, LoaderCircle, Workflow } from "lucide-solid";
import { t } from "../../i18n";
import {
  autoStartLiveTurnConvoyPlans, buildConvoyCompletionSummaryPrompt,
  buildConvoyConflictResolutionPrompt, cancelConvoyPlan, canDelegateSubagentsInSession,
  clearBoundInlineConvoyPlan, clearBoundInlineConvoyPlanIfMatches, clearInlineConvoyCreateError,
  clearInlineConvoyValidationError, clearManualConfirmForInlineCard,
  computeLegacySubtaskPlanCardKey, computeSubtaskPlanCardKey,
  ensureFullSessionHistory, errorMessageOf,
  findUnresolvedInlineDraftParseError,
  getBoundInlineConvoyPlanID, getCachedConvoyPlan, isConvoyPlanEvicted, getInlineConvoyCreateError,
  getInlineConvoyValidationError, getInlineSubtaskCardDraft, getLegacyInlineConvoyPlanID,
  hasOlderSessionHistory, isConvoyPlanSettled, isConvoyPlanTerminal,
  isInlineConvoyCreating, isLiveAssistantTurnCompletedNormally, isLiveAssistantTurnInProgress,
  isSubtaskRowExpanded, listSessionDelegatableSubagents, mergeConvoyPlan,
  migrateLegacyInlineConvoyPlan, parseSubtaskPlanBlock, partitionConvoyTasksForMonitor,
  prepareInlineConvoyPlanRequest, recordSessionConvoyPlan, rememberAutoStartedInlineKey,
  resolveInlineConvoyDirectory, restoreInlineConvoyPlan, retainMountedInlineSubtaskCard,
  retryConvoyPlan, selectSession, setInlineConvoyValidationError, setSubtaskRowsExpanded,
  startInlineConvoyPlan, submitSessionPrompt, subscribeConvoyPlanPolling, summarizeConvoyPlanCounts,
  updateInlineSubtaskCardDraft, workspace, type ConvoyPlan, type ConvoyTaskState,
} from "../../store/workspace";
import {
  ConvoyNoticeBanner, convoyStatusColor, convoyStatusLabel, DraftSubtaskList,
  formatConvoyBuildSpecsError, LiveSubtaskMonitorList, PlanProgressBar, type EditableSubtask,
} from "./inline-subtask-rows";
import {
  DraftSubtaskFooter, LiveSubtaskFooter, type InlinePlanRestoreState,
} from "./inline-subtask-footer";

const LARGE_PLAN_THRESHOLD = 5;

export default function InlineSubtaskPlanCard(props: {
  code: string;
  blockScopeKey?: string;
  ref?: (el: HTMLElement) => void;
}) {
  const parsed = createMemo(() => parseSubtaskPlanBlock(props.code));
  const sessionID = () => workspace.activeSessionID;
  const directory = createMemo(() => resolveInlineConvoyDirectory(sessionID()));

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

  const draft = createMemo(() => getInlineSubtaskCardDraft(cardKey(), parsed()));
  const editing = () => draft()?.editing ?? false;
  const title = () => draft()?.title ?? "";
  const concurrency = () => draft()?.concurrency ?? 3;
  const tasks = () => draft()?.tasks ?? [];
  const autoReport = () => draft()?.autoReport ?? true;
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
  const starting = createMemo(() => isInlineConvoyCreating(cardKey()));
  const createError = createMemo(() => getInlineConvoyCreateError(cardKey()));
  const [retrying, setRetrying] = createSignal(false);
  const [merging, setMerging] = createSignal(false);
  const [summarizing, setSummarizing] = createSignal(false);
  const [error, setError] = createSignal<string | null>(null);
  const [nowMs, setNowMs] = createSignal(Date.now());
  const displayError = createMemo(() => {
    const local = error();
    if (local) return local;
    const key = cardKey();
    const storedValidation = key ? getInlineConvoyValidationError(key) : null;
    if (storedValidation) return formatConvoyBuildSpecsError(storedValidation);
    const parseErr = findUnresolvedInlineDraftParseError(draft(), parsed());
    if (parseErr) return formatConvoyBuildSpecsError(parseErr);
    return createError() || restoreError();
  });

  let lastCardKey = "";
  let cardGen = 0;
  let fetchGen = 0;
  let disposed = false;
  let armedLiveTurnScope = "";

  // Clear stale bound plan and per-card transient state immediately when this reused card switches keys
  createRenderEffect(() => {
    const key = cardKey();
    if (key === lastCardKey) return;
    lastCardKey = key;
    cardGen++;
    fetchGen++;
    batch(() => {
      setBoundPlanEntry((prev) => (prev && prev.cardKey === key ? prev : null));
      setRestoreState("unbound");
      setRestoreError(null);
      setLoadingFullHistory(false);
      setRetrying(false);
      setMerging(false);
      setSummarizing(false);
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

  // Restore bound plan (distinguishing unbound, checking, awaiting-history, and transient lookup failure)
  createEffect(() => {
    void restoreRetryNonce();
    const p = parsed();
    const sid = sessionID();
    const key = cardKey();
    const legacy = legacyCardKey();
    const creatingNow = starting();
    if (!p || !key || creatingNow) {
      fetchGen++;
      setRestoreState("unbound");
      setRestoreError(null);
      return;
    }
    const exactID = getBoundInlineConvoyPlanID(key);
    if (exactID) {
      if (untrack(() => plan()?.id) === exactID) {
        fetchGen++;
        setRestoreState("unbound");
        setRestoreError(null);
        return;
      }
      const cached = untrack(() => getCachedConvoyPlan(exactID));
      if (cached) {
        fetchGen++;
        batch(() => {
          setPlanForKey(key, cached);
          setRestoreState("unbound");
          setRestoreError(null);
          recordSessionConvoyPlan(sid, cached);
        });
        return;
      }
    }
    const legacyID = exactID ? undefined : getLegacyInlineConvoyPlanID(legacy, key);
    if (!exactID && !legacyID) {
      fetchGen++;
      setRestoreState("unbound");
      setRestoreError(null);
      return;
    }
    const historyIncomplete = Boolean(
      !exactID && sid && (hasOlderSessionHistory(sid) || workspace.loadingMessagesBySession[sid])
    );
    if (!exactID && legacyID && historyIncomplete) {
      fetchGen++;
      setRestoreState("awaiting-history");
      setRestoreError(null);
      return;
    }
    const gen = ++fetchGen;
    setRestoreState("checking");
    setRestoreError(null);
    restoreInlineConvoyPlan(p, sid, key, legacy)
      .then((restored) => {
        if (disposed || gen !== fetchGen || untrack(cardKey) !== key || untrack(starting)) {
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
        if (untrack(plan)) {
          setRestoreState("unbound");
          return;
        }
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
        if (disposed || gen !== fetchGen || untrack(cardKey) !== key) return;
        setRestoreState("failed");
        setRestoreError(errorMessageOf(err, t("timeline.inlineSubtasksRestoreFailed")));
      });
  });

  // Mirror SSE-pushed plan snapshots into this card immediately
  createEffect(() => {
    const key = cardKey();
    const current = plan();
    const cached = current ? getCachedConvoyPlan(current.id) : undefined;
    if (key && current && isConvoyPlanEvicted(current.id)) {
      batch(() => {
        clearBoundInlineConvoyPlanIfMatches(key, current.id);
        setPlanForKey(key, null);
        setRestoreState("unbound");
        setRestoreError(null);
      });
    } else if (key && current && cached && cached !== current) {
      setPlanForKey(key, cached);
    }
  });

  const activePollingPlanID = createMemo(() => {
    const key = cardKey();
    const current = plan();
    return key && current && !isConvoyPlanSettled(current) ? current.id : "";
  });

  // Poll live status via shared store poller while tasks are running or finalization is pending
  createEffect(() => {
    const planID = activePollingPlanID();
    if (!planID) return;
    const key = untrack(cardKey);
    const stop = subscribeConvoyPlanPolling(planID, {
      ownerSessionID: untrack(sessionID),
      onUpdate: (next) => {
        if (!disposed && untrack(cardKey) === key && untrack(() => plan()?.id) === next.id) {
          setPlanForKey(key, next);
        }
      },
    });
    onCleanup(stop);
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
    disposed = true;
    armedLiveTurnScope = "";
    cardGen++;
    fetchGen++;
  });

  const updateDraft = (
    updater: (prev: NonNullable<ReturnType<typeof draft>>) => NonNullable<ReturnType<typeof draft>>
  ) => {
    const key = cardKey();
    const p = parsed();
    if (!key || !p) return;
    updateInlineSubtaskCardDraft(key, p, updater);
  };

  const onToggleEditing = () => {
    updateDraft((prev) => ({ ...prev, editing: !prev.editing }));
  };

  const onToggleAutoReport = (checked: boolean) => {
    updateDraft((prev) => ({ ...prev, autoReport: checked }));
  };

  const onTitleInput = (nextTitle: string) => {
    updateDraft((prev) => ({ ...prev, title: nextTitle }));
  };

  const onConcurrencyChange = (nextConcurrency: number) => {
    updateDraft((prev) => ({ ...prev, concurrency: nextConcurrency }));
  };

  const updateTask = (index: number, patch: Partial<EditableSubtask>) => {
    const key = cardKey();
    setError(null);
    if (key) {
      clearInlineConvoyValidationError(key);
      clearInlineConvoyCreateError(key);
    }
    updateDraft((prev) => ({
      ...prev,
      tasksEdited: true,
      tasks: prev.tasks.map((item, i) => {
        if (i !== index) return item;
        const next: EditableSubtask = { ...item, ...patch };
        if ("depends" in patch) next.dependsInvalid = false;
        if ("id" in patch) next.duplicateRawID = undefined;
        return next;
      }),
    }));
  };

  const addTask = () => {
    const key = cardKey();
    setError(null);
    if (key) {
      clearInlineConvoyValidationError(key);
      clearInlineConvoyCreateError(key);
    }
    updateDraft((prev) => ({
      ...prev,
      tasksEdited: true,
      tasks: [
        ...prev.tasks,
        { id: `task-${prev.tasks.length + 1}`, title: "", prompt: "", agent: "", depends: "", directory: "", targetPaths: [] },
      ],
    }));
  };

  const removeTask = (index: number) => {
    const key = cardKey();
    setError(null);
    if (key) {
      clearInlineConvoyValidationError(key);
      clearInlineConvoyCreateError(key);
    }
    updateDraft((prev) => ({
      ...prev,
      tasksEdited: true,
      tasks: prev.tasks.length <= 1 ? prev.tasks : prev.tasks.filter((_, i) => i !== index),
    }));
  };

  const onLoadFullHistory = async () => {
    const sid = sessionID();
    const key = cardKey();
    const gen = cardGen;
    if (!sid || loadingFullHistory()) return;
    setLoadingFullHistory(true);
    setRestoreError(null);
    try {
      await ensureFullSessionHistory(sid);
    } catch (err) {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) {
        setRestoreError(errorMessageOf(err, t("timeline.inlineSubtasksRestoreFailed")));
      }
    } finally {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) {
        setLoadingFullHistory(false);
      }
    }
  };

  const onRetryRestore = () => {
    setRestoreError(null);
    setRestoreRetryNonce((n) => n + 1);
  };

  const onStart = async () => {
    const p = parsed();
    const dir = directory().trim();
    const key = cardKey();
    if (!p || !dir || starting() || restoreState() !== "unbound" || plan()) return;
    if (key && getBoundInlineConvoyPlanID(key)) return;
    const sid = sessionID();
    const prepared = prepareInlineConvoyPlanRequest({
      parsed: p,
      cardKey: key,
      sessionID: sid,
      directory: dir,
    });
    if ("error" in prepared) {
      if (key) setInlineConvoyValidationError(key, prepared.error);
      setError(formatConvoyBuildSpecsError(prepared.error));
      return;
    }
    fetchGen++;
    setError(null);
    if (key) {
      clearInlineConvoyValidationError(key);
      clearManualConfirmForInlineCard(key);
      rememberAutoStartedInlineKey(key);
      updateInlineSubtaskCardDraft(key, p, (prev) =>
        prev.editing ? { ...prev, editing: false } : prev
      );
    }
    try {
      const created = await startInlineConvoyPlan(key, prepared.request);
      if (disposed || untrack(cardKey) !== key) return;
      if (key && getBoundInlineConvoyPlanID(key) !== created.id) return;
      batch(() => {
        setPlanForKey(key, created);
        setRestoreState("unbound");
        setRestoreError(null);
      });
    } catch (err) {
      if (!disposed && untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    }
  };

  // Delegate live turn-end autoStart to the unified store decision entry only when
  // this card witnesses its live turn complete normally; mounting an already-completed
  // or historical card only restores and displays state.
  createEffect(() => {
    const sid = sessionID();
    const msgID = cardMessageID();
    const turnScope = sid && msgID ? `${sid}\0${msgID}` : "";
    const completedNormally = isLiveAssistantTurnCompletedNormally(sid, msgID);
    if (!completedNormally) {
      if (turnScope && isLiveAssistantTurnInProgress(sid, msgID)) {
        armedLiveTurnScope = turnScope;
      } else if (armedLiveTurnScope === turnScope) {
        armedLiveTurnScope = "";
      }
      return;
    }
    if (!turnScope || armedLiveTurnScope !== turnScope) return;
    armedLiveTurnScope = "";
    untrack(() => autoStartLiveTurnConvoyPlans(sid, { messageID: msgID }));
  });

  const onCancel = async () => {
    const current = plan();
    const key = cardKey();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || isConvoyPlanTerminal(current.status)) return;
    if (boundID && boundID !== current.id) return;
    const gen = cardGen;
    try {
      const updated = await cancelConvoyPlan(current.id);
      if (disposed || gen !== cardGen || untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    }
  };

  const onRetry = async () => {
    const current = plan();
    const key = cardKey();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || retrying()) return;
    if (boundID && boundID !== current.id) return;
    const gen = cardGen;
    setRetrying(true);
    setError(null);
    try {
      const updated = await retryConvoyPlan(current.id);
      if (disposed || gen !== cardGen || untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sessionID(), updated);
    } catch (err) {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setRetrying(false);
    }
  };

  const onMerge = async () => {
    const current = plan();
    const key = cardKey();
    const sid = sessionID();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || !sid || merging()) return;
    if (boundID && boundID !== current.id) return;
    const gen = cardGen;
    setMerging(true);
    setError(null);
    try {
      const updated = await mergeConvoyPlan(current.id, sid);
      if (disposed || gen !== cardGen || untrack(cardKey) !== key || untrack(() => plan()?.id) !== current.id) return;
      setPlanForKey(key, updated);
      recordSessionConvoyPlan(sid, updated);
    } catch (err) {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setMerging(false);
    }
  };

  const onSummarizeInChat = async () => {
    const current = plan();
    const key = cardKey();
    const sid = sessionID();
    const boundID = key ? getBoundInlineConvoyPlanID(key) : undefined;
    if (!current || !key || !sid || summarizing()) return;
    if (boundID && boundID !== current.id) return;
    const gen = cardGen;
    setSummarizing(true);
    try {
      await submitSessionPrompt(buildConvoyCompletionSummaryPrompt(current), sid);
    } catch (err) {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setError(errorMessageOf(err, t("common.error")));
    } finally {
      if (!disposed && gen === cardGen && untrack(cardKey) === key) setSummarizing(false);
    }
  };

  const onResetPlan = () => {
    cardGen++;
    fetchGen++;
    const key = cardKey();
    if (key) {
      rememberAutoStartedInlineKey(key);
      clearInlineConvoyValidationError(key);
      clearBoundInlineConvoyPlan(key);
    }
    batch(() => {
      setBoundPlanEntry(null);
      setRestoreState("unbound");
      setRestoreError(null);
      setLoadingFullHistory(false);
      setRetrying(false);
      setMerging(false);
      setSummarizing(false);
      setError(null);
    });
  };

  const openTaskSession = (targetSessionID: string) => {
    void selectSession(targetSessionID);
  };

  const draftRowKeys = createMemo(() => {
    const key = cardKey() || "draft";
    return tasks().map((item, idx) => `draft:${key}:${idx}:${item.id || ""}`);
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
                    disabled={starting()}
                    onClick={onToggleEditing}
                    class="inline-flex items-center gap-1 rounded-md border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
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
          error={displayError()}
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
                    onInput={(e) => onTitleInput(e.currentTarget.value)}
                    placeholder={t("timeline.convoyTitlePlaceholder")}
                    class="min-w-[180px] flex-1 rounded-lg border border-[var(--border-strong)] bg-[var(--bg-inset)] px-2.5 py-1 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
                  />
                  <label class="inline-flex items-center gap-1.5 text-[12px] text-[var(--text-muted)]">
                    {t("timeline.convoyConcurrency")}
                    <select
                      value={concurrency()}
                      onChange={(e) => onConcurrencyChange(Number(e.currentTarget.value))}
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
                onToggleAutoReport={onToggleAutoReport}
                onStart={() => void onStart()}
                onLoadFullHistory={() => void onLoadFullHistory()}
                onRetryRestore={onRetryRestore}
              />
            </div>
          }
        >
          {(livePlan) => (
            <div class="p-2.5 space-y-2">
              <LiveSubtaskMonitorList
                planID={livePlan().id}
                groups={liveGroups()}
                resolveTask={resolveLiveTask}
                nowMs={nowMs()}
                onOpenSession={openTaskSession}
              />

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
