// web/src/components/timeline/ComposerShelf.tsx
import { createEffect, createMemo, createSignal, For, on, onCleanup, Show } from "solid-js";
import {
  ChevronDown,
  ChevronUp,
  ExternalLink,
  GitBranch,
  GitMerge,
  LoaderCircle,
  MessageSquareShare,
  MessageSquareText,
  Workflow,
  X,
} from "lucide-solid";
import {
  buildConvoyCompletionSummaryPrompt,
  clearReviewComments,
  collectCurrentTaskTurns,
  concurrentLocalPeerSessions,
  currentTaskHistoryScope,
  dismissSessionSpawnedConvoyPlan,
  dismissSharedBranchNotice,
  forgetSessionTaskHistory,
  formatConvoyElapsed,
  formatConvoyTaskTitle,
  getSessionSpawnedConvoyPlans,
  isActionableApprovalSession,
  isConvoyPlanSettled,
  isConvoyPlanTerminal,
  isSessionBusy,
  isSessionDeleted,
  isSharedBranchNoticeDismissed,
  hasOlderSessionHistory,
  loadCurrentTaskHistory,
  mergeConvoyPlan,
  openFileInInspector,
  recordSessionConvoyPlan,
  removeReviewComment,
  resolveEffectiveSandboxMode,
  resolveRootSessionID,
  selectSession,
  setWorkspace,
  sortConvoyTasksForMonitor,
  submitSessionPrompt,
  subscribeConvoyPlanPolling,
  summarizeConvoyPlanCounts,
  switchActiveSessionSandboxMode,
  workspace,
  type ConvoyPlan,
  type ConvoyTaskState,
} from "../../store/workspace";
import { isWorkSurface } from "../layout/surface-extension";
import ApprovalGateCard from "../approval/ApprovalGateCard";
import QuestionDock from "../approval/QuestionDock";
import { FileIcon } from "../icons";
import ChangedFilesSummary from "./ChangedFilesSummary";
import { ConvoyFinalizeBadge, ConvoyStatusIcon, convoyStatusLabel, PlanProgressBar } from "./inline-subtask-rows";
import PendingRequestRecoveryBanner from "./PendingRequestRecoveryBanner";
import PlanFollowupBar from "./PlanFollowupBar";
import AwaitingReplyBanner from "./AwaitingReplyBanner";
import RevertBanner from "./RevertBanner";
import TaskProgressCard from "./TaskProgressCard";
import { collectCycleChangedFiles } from "./tool-card-state";
import { filterVisibleTurnsByRevert } from "./turn-window";
import { t } from "../../i18n";

export default function ComposerShelf() {
  const [reviewsExpanded, setReviewsExpanded] = createSignal(false);
  const [subtasksExpanded, setSubtasksExpanded] = createSignal(false);
  const [mergingPlanID, setMergingPlanID] = createSignal<string | null>(null);
  const [switchingToWorktree, setSwitchingToWorktree] = createSignal(false);
  const [shelfNowMs, setShelfNowMs] = createSignal(Date.now());
  let reviewContainerRef: HTMLDivElement | undefined;
  let subtasksContainerRef: HTMLDivElement | undefined;

  const sessionID = () => workspace.activeSessionID;

  const concurrentLocalPeers = createMemo(() => {
    if (isWorkSurface()) return [];
    const sid = sessionID();
    if (resolveEffectiveSandboxMode(sid) !== "local") return [];
    return concurrentLocalPeerSessions(sid);
  });
  const concurrentPeerIDs = createMemo(() => concurrentLocalPeers().map((p) => p.id));
  const showSharedBranchPill = createMemo(
    () =>
      concurrentPeerIDs().length > 0 &&
      !isSharedBranchNoticeDismissed(sessionID(), concurrentPeerIDs())
  );

  const spawnedPlans = createMemo(() => getSessionSpawnedConvoyPlans(sessionID()));
  const spawnedPlanByID = createMemo(() => {
    const map = new Map<string, ConvoyPlan>();
    for (const plan of spawnedPlans()) map.set(plan.id, plan);
    return map;
  });
  const spawnedPlanIDs = createMemo(() => spawnedPlans().map((plan) => plan.id));
  const activeSpawnedPlans = createMemo(() =>
    spawnedPlans().filter((p) => !isConvoyPlanSettled(p))
  );
  const runningSpawnedPlans = createMemo(() =>
    spawnedPlans().filter((p) => !isConvoyPlanTerminal(p.status))
  );

  const activeSpawnedPlanIDsKey = createMemo(() =>
    activeSpawnedPlans()
      .map((p) => p.id)
      .sort()
      .join(",")
  );

  // Subscribe active spawned convoy plans to the shared store poller keyed by stable IDs
  createEffect(() => {
    const sid = sessionID();
    const key = activeSpawnedPlanIDsKey();
    if (!sid || !key) return;
    const unsubs = key.split(",").map((planID) =>
      subscribeConvoyPlanPolling(planID, { ownerSessionID: sid })
    );
    onCleanup(() => {
      for (const stop of unsubs) stop();
    });
  });

  // The task's older edits are loaded separately from the paged chat transcript.
  const taskHistoryKey = createMemo(() => {
    const id = sessionID();
    return JSON.stringify([id, Boolean(id && isSessionBusy(id)), workspace.connected,
      id ? currentTaskHistoryScope(id) : "", hasOlderSessionHistory(id)]);
  });
  createEffect(on(taskHistoryKey, () => {
    const id = sessionID();
    if (!id) return;
    if (!isSessionBusy(id)) {
      forgetSessionTaskHistory(id);
      return;
    }
    void loadCurrentTaskHistory(id).catch((err) => console.error("load task history failed:", err));
    onCleanup(() => {
      if (!isSessionBusy(id) || isSessionDeleted(id)) {
        forgetSessionTaskHistory(id);
      }
    });
  }));

  // The chip remains transient, but its data is not limited to the newest page.
  const changedFiles = createMemo(() => {
    const id = sessionID();
    if (!id || !isSessionBusy(id)) return [];
    const turns = collectCurrentTaskTurns(id);
    if (turns.length === 0) return [];
    const revert = workspace.sessions.find((s) => s.id === id)?.revert;
    if (revert?.messageID) {
      return collectCycleChangedFiles(
        filterVisibleTurnsByRevert(turns, revert),
        id
      );
    }
    return collectCycleChangedFiles(turns, id);
  });

  const pendingPermissions = createMemo(() => {
    const id = sessionID();
    if (!id) return [];
    return workspace.pendingPermissions.filter(
      (p) =>
        isActionableApprovalSession(p.sessionID) &&
        (p.sessionID === id ||
          p.subagentSessionID === id ||
          p.metadata?.subagentSessionID === id ||
          resolveRootSessionID(p.sessionID) === id)
    );
  });

  const pendingQuestions = createMemo(() => {
    const id = sessionID();
    if (!id) return [];
    return workspace.pendingQuestions.filter(
      (q) =>
        isActionableApprovalSession(q.sessionID) &&
        (q.sessionID === id ||
          q.subagentSessionID === id ||
          resolveRootSessionID(q.sessionID) === id)
    );
  });

  const reviewComments = createMemo(() => {
    const id = sessionID();
    return id ? (workspace.reviewCommentsBySession[id] ?? []) : [];
  });

  const reviewFileCount = createMemo(
    () => new Set(reviewComments().map((c) => c.file)).size
  );

  createEffect(() => {
    if (!reviewsExpanded()) return;
    const onPointerDown = (e: PointerEvent) => {
      if (reviewContainerRef && !reviewContainerRef.contains(e.target as Node)) {
        setReviewsExpanded(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setReviewsExpanded(false);
      }
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("keydown", onKeyDown, { capture: true });
    onCleanup(() => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("keydown", onKeyDown, { capture: true });
    });
  });

  createEffect(() => {
    if (!subtasksExpanded()) return;
    const onPointerDown = (e: PointerEvent) => {
      if (subtasksContainerRef && !subtasksContainerRef.contains(e.target as Node)) {
        setSubtasksExpanded(false);
      }
    };
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key === "Escape") {
        e.preventDefault();
        e.stopPropagation();
        setSubtasksExpanded(false);
      }
    };
    document.addEventListener("pointerdown", onPointerDown, true);
    document.addEventListener("keydown", onKeyDown, { capture: true });
    onCleanup(() => {
      document.removeEventListener("pointerdown", onPointerDown, true);
      document.removeEventListener("keydown", onKeyDown, { capture: true });
    });
  });

  createEffect(() => {
    if (!subtasksExpanded() || activeSpawnedPlans().length === 0) return;
    setShelfNowMs(Date.now());
    const timer = setInterval(() => setShelfNowMs(Date.now()), 1000);
    onCleanup(() => clearInterval(timer));
  });

  return (
    <>
      <Show when={workspace.sessionSetupError}>
        {(message) => (
          <div role="alert" class="mb-2 flex items-start gap-2 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-3 py-2 text-xs text-[var(--danger-text)]">
            <span class="flex-1 whitespace-pre-wrap break-words">{message()}</span>
            <button type="button" aria-label={t("common.close")}
              class="shrink-0 cursor-pointer" onClick={() => setWorkspace("sessionSetupError", null)}>
              <X size={14} />
            </button>
          </div>
        )}
      </Show>
      <PendingRequestRecoveryBanner />
      {/* Kilo QuestionDock: Docked Interactive Questions (question.asked) */}
      <Show when={pendingQuestions().length > 0}>
        <div class="mb-2.5 space-y-2">
          <For each={pendingQuestions()}>
            {(request, idx) => <QuestionDock request={request} enableKeyboardShortcuts={idx() === 0} />}
          </For>
        </div>
      </Show>

      {/* Kilo SessionDock: Docked Permission Approvals (Never scrolls out of view) */}
      <Show when={pendingPermissions().length > 0}>
        <div class="mb-2.5 space-y-2">
          <For each={pendingPermissions()}>
            {(request) => <ApprovalGateCard request={request} />}
          </For>
        </div>
      </Show>

      {/* Context chips share one shelf with the compact task entry on the right. */}
      <div class="flex items-center gap-2">
        <div class="mb-2 flex min-w-0 flex-1 items-center justify-center gap-2 flex-wrap empty:hidden">
          <AwaitingReplyBanner />
          <RevertBanner />
          <PlanFollowupBar />
          <ChangedFilesSummary files={changedFiles()} variant="pill" resetKey={sessionID()} />

          <Show when={showSharedBranchPill()}>
            <div
              title={t("timeline.sharedBranchActiveTooltip", {
                titles: concurrentLocalPeers()
                  .map((p) => p.title?.trim() || p.id)
                  .slice(0, 4)
                  .join(", "),
              })}
              class="inline-flex items-center gap-1.5 rounded-full border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/85 px-2.5 py-1 text-[12px] text-[var(--text-secondary)]"
            >
              <GitBranch size={12} class="shrink-0 text-[var(--accent-primary)]" />
              <span class="truncate max-w-[340px]">
                {t("timeline.sharedBranchActivePill", { count: concurrentLocalPeers().length })}
              </span>
              <Show when={!isSessionBusy(sessionID())}>
                <button
                  type="button"
                  disabled={switchingToWorktree()}
                  onClick={() => {
                    if (switchingToWorktree()) return;
                    setSwitchingToWorktree(true);
                    void switchActiveSessionSandboxMode("worktree")
                      .catch((err) => console.error("switch to worktree failed:", err))
                      .finally(() => setSwitchingToWorktree(false));
                  }}
                  class="rounded bg-[var(--accent-surface)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer shrink-0"
                >
                  {t("timeline.sharedBranchIsolateBtn")}
                </button>
              </Show>
              <button
                type="button"
                aria-label={t("common.close")}
                onClick={() => dismissSharedBranchNotice(sessionID(), concurrentPeerIDs())}
                class="p-0.5 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer shrink-0"
              >
                <X size={11} />
              </button>
            </div>
          </Show>

          <Show when={spawnedPlans().length > 0}>
            <div ref={subtasksContainerRef} class="relative inline-flex items-center">
              <div class="inline-flex items-center gap-1.5 rounded-full border border-[var(--accent-border)] bg-[var(--accent-surface)]/45 px-2.5 py-1 text-[12px]">
                <button
                  type="button"
                  onClick={() => setSubtasksExpanded((v) => !v)}
                  class="inline-flex items-center gap-1.5 text-left cursor-pointer"
                >
                  <Show
                    when={activeSpawnedPlans().length > 0}
                    fallback={<Workflow size={12.5} class="text-[var(--ok-text)] shrink-0" />}
                  >
                    <LoaderCircle size={12.5} class="animate-spin text-[var(--accent-primary)] shrink-0" />
                  </Show>
                  <span class="font-medium text-[var(--text-primary)]">
                    {runningSpawnedPlans().length > 0
                      ? t("timeline.spawnedSubtasksShelfPill", {
                          running: runningSpawnedPlans().reduce(
                            (acc, p) => acc + p.tasks.filter((t) => t.status === "running").length,
                            0
                          ) || runningSpawnedPlans().length,
                          total: spawnedPlans().reduce((acc, p) => acc + p.tasks.length, 0),
                        })
                      : activeSpawnedPlans().length > 0
                        ? t("timeline.spawnedSubtasksShelfFinalizing")
                        : t("timeline.spawnedSubtasksShelfDone", {
                            succeeded: spawnedPlans().reduce(
                              (acc, p) => acc + p.tasks.filter((t) => t.status === "succeeded").length,
                              0
                            ),
                            total: spawnedPlans().reduce((acc, p) => acc + p.tasks.length, 0),
                          })}
                  </span>
                  <span class="text-[var(--text-muted)] inline-flex items-center">
                    {subtasksExpanded() ? <ChevronDown size={12} /> : <ChevronUp size={12} />}
                  </span>
                </button>
              </div>

              <Show when={subtasksExpanded()}>
                <div class="absolute left-1/2 -translate-x-1/2 bottom-[calc(100%+6px)] z-40 w-[min(420px,calc(100vw-32px))] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)]/98 backdrop-blur-xl p-2 shadow-2xl space-y-2 max-h-72 overflow-y-auto">
                  <For each={spawnedPlanIDs()}>
                    {(planID) => {
                      const plan = () => spawnedPlanByID().get(planID);
                      const counts = createMemo(() => summarizeConvoyPlanCounts(plan()?.tasks ?? []));
                      const taskByID = createMemo(() => {
                        const map = new Map<string, ConvoyTaskState>();
                        for (const item of plan()?.tasks ?? []) map.set(item.id, item);
                        return map;
                      });
                      const sortedTaskIDs = createMemo(() =>
                        sortConvoyTasksForMonitor(plan()?.tasks ?? []).map((item) => item.id)
                      );
                      return (
                        <Show when={plan()}>
                          {(currentPlan) => (
                            <div class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/85 text-[12px]">
                              <div class="flex items-center justify-between gap-2 px-2.5 py-1.5">
                                <div class="flex items-center gap-1.5 min-w-0">
                                  <span class="font-semibold text-[var(--text-primary)] truncate">
                                    {currentPlan().title}
                                  </span>
                                  <span class="shrink-0 font-mono text-[10.5px] tabular-nums text-[var(--text-muted)]">
                                    {counts().succeeded}/{counts().total}
                                  </span>
                                </div>
                                <div class="flex items-center gap-1 shrink-0">
                                  <Show
                                    when={
                                      currentPlan().status === "succeeded" &&
                                      currentPlan().isolated &&
                                      !currentPlan().mergedAt &&
                                      currentPlan().finalizeStatus !== "pending" &&
                                      sessionID()
                                    }
                                  >
                                    <button
                                      type="button"
                                      disabled={mergingPlanID() === planID}
                                      onClick={() => {
                                        const sid = sessionID();
                                        if (!sid) return;
                                        setMergingPlanID(planID);
                                        mergeConvoyPlan(planID, sid)
                                          .then((updated) => recordSessionConvoyPlan(sid, updated))
                                          .catch(() => {})
                                          .finally(() => setMergingPlanID(null));
                                      }}
                                      class="inline-flex items-center gap-1 rounded bg-[var(--accent-surface)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                                    >
                                      <GitMerge size={10} />
                                      <span>{t("timeline.inlineSubtasksMergeBtn")}</span>
                                    </button>
                                  </Show>
                                  <ConvoyFinalizeBadge status={currentPlan().finalizeStatus} compact />
                                  <Show
                                    when={
                                      isConvoyPlanTerminal(currentPlan().status) &&
                                      currentPlan().finalizeStatus !== "pending" &&
                                      sessionID()
                                    }
                                  >
                                    <button
                                      type="button"
                                      onClick={() => {
                                        const sid = sessionID();
                                        const latest = plan();
                                        if (!sid || !latest) return;
                                        setSubtasksExpanded(false);
                                        void submitSessionPrompt(buildConvoyCompletionSummaryPrompt(latest), sid);
                                      }}
                                      class={`inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium cursor-pointer ${
                                        currentPlan().finalizeStatus === "dispatched"
                                          ? "border border-[var(--border-strong)] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]"
                                          : "bg-[var(--accent-primary)] text-[var(--accent-foreground)] hover:opacity-90"
                                      }`}
                                    >
                                      <MessageSquareShare size={10} />
                                      <span>{t("timeline.inlineSubtasksSummarizeBtn")}</span>
                                    </button>
                                    <button
                                      type="button"
                                      onClick={() => dismissSessionSpawnedConvoyPlan(sessionID(), planID)}
                                      class="p-0.5 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
                                      title={t("common.close")}
                                    >
                                      <X size={12} />
                                    </button>
                                  </Show>
                                </div>
                              </div>

                              <PlanProgressBar counts={counts()} heightClass="h-[2px]" />

                              <div class="divide-y divide-[var(--border-subtle)]/55">
                                <For each={sortedTaskIDs()}>
                                  {(taskID) => {
                                    const task = () => taskByID().get(taskID);
                                    const elapsed = () => {
                                      const current = task();
                                      return current
                                        ? formatConvoyElapsed(current.startedAt, current.endedAt, shelfNowMs())
                                        : "";
                                    };
                                    const label = () => {
                                      const current = task();
                                      return current ? formatConvoyTaskTitle(current, 56) : taskID;
                                    };
                                    const depsTooltip = () => {
                                      const deps = task()?.dependsOn;
                                      return deps && deps.length > 0
                                        ? t("timeline.inlineSubtasksDependsOn", { ids: deps.join(", ") })
                                        : undefined;
                                    };
                                    return (
                                      <Show when={task()}>
                                        {(currentTask) => (
                                          <div
                                            class={
                                              currentTask().status === "running"
                                                ? "bg-[var(--accent-surface)]/20"
                                                : currentTask().status === "failed" || currentTask().status === "blocked"
                                                  ? "bg-[var(--danger-surface)]/20"
                                                  : ""
                                            }
                                          >
                                            <Show
                                              when={currentTask().sessionID}
                                              fallback={
                                                <div
                                                  title={depsTooltip()}
                                                  class="flex items-center gap-2 px-2.5 py-1.5 text-[11.5px] text-[var(--text-muted)]"
                                                >
                                                  <ConvoyStatusIcon status={currentTask().status} size={12} />
                                                  <span class="min-w-0 flex-1 truncate">{label()}</span>
                                                  <Show when={currentTask().status === "blocked"}>
                                                    <span class="shrink-0 text-[10px] font-medium text-[var(--danger-text)]">
                                                      {convoyStatusLabel(currentTask().status)}
                                                    </span>
                                                  </Show>
                                                  <span class="shrink-0 font-mono text-[10px] text-[var(--text-faint)]">
                                                    {currentTask().id}
                                                  </span>
                                                </div>
                                              }
                                            >
                                              <button
                                                type="button"
                                                onClick={() => {
                                                  setSubtasksExpanded(false);
                                                  void selectSession(currentTask().sessionID!);
                                                }}
                                                title={t("timeline.convoyOpenSession")}
                                                class="flex w-full items-center gap-2 px-2.5 py-1.5 text-left text-[11.5px] text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/75 transition-colors cursor-pointer group"
                                              >
                                                <ConvoyStatusIcon status={currentTask().status} size={12} />
                                                <span class="min-w-0 flex-1 truncate">{label()}</span>
                                                <span class="shrink-0 font-mono text-[10px] text-[var(--text-faint)]">
                                                  {currentTask().id}
                                                </span>
                                                <Show when={elapsed()}>
                                                  <span class="shrink-0 font-mono text-[10px] tabular-nums text-[var(--text-muted)]">
                                                    {elapsed()}
                                                  </span>
                                                </Show>
                                                <ExternalLink
                                                  size={11}
                                                  class="shrink-0 text-[var(--text-faint)] group-hover:text-[var(--accent-primary)] transition-colors"
                                                />
                                              </button>
                                            </Show>
                                            <Show when={currentTask().error}>
                                              <div class="px-7 pb-1.5 text-[10.5px] text-[var(--danger-text)] truncate">
                                                {currentTask().error}
                                              </div>
                                            </Show>
                                          </div>
                                        )}
                                      </Show>
                                    );
                                  }}
                                </For>
                              </div>
                            </div>
                          )}
                        </Show>
                      );
                    }}
                  </For>
                </div>
              </Show>
            </div>
          </Show>

          {/* Queued Inline Diff ReviewComments Pill + Upward Popover */}
          <Show when={reviewComments().length > 0}>
            <div ref={reviewContainerRef} class="relative inline-flex items-center">
              <div class="inline-flex items-center gap-1.5 rounded-full border border-[var(--accent-border)] bg-[var(--accent-surface)]/45 px-2.5 py-1 text-[12px]">
                <button
                  type="button"
                  class="inline-flex items-center gap-1.5 text-left cursor-pointer"
                  onClick={() => setReviewsExpanded((v) => !v)}
                >
                  <MessageSquareText size={12.5} class="text-[var(--accent-primary)] shrink-0" />
                  <span class="font-semibold text-[var(--text-primary)]">
                    {reviewComments().length === 1
                      ? t("timeline.reviewCommentSingular", { count: reviewComments().length })
                      : t("timeline.reviewCommentPlural", { count: reviewComments().length })}
                  </span>
                  <Show when={reviewFileCount() > 1}>
                    <span class="text-[11px] text-[var(--text-muted)]">
                      {t("timeline.filesCount", { count: reviewFileCount() })}
                    </span>
                  </Show>
                  <span class="text-[var(--text-muted)] inline-flex items-center">
                    {reviewsExpanded() ? <ChevronDown size={12} /> : <ChevronUp size={12} />}
                  </span>
                </button>

                <button
                  type="button"
                  class="text-[11px] text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer ml-1"
                  onClick={() => {
                    const id = sessionID();
                    if (id) clearReviewComments(id);
                  }}
                >
                  {t("timeline.clearAll")}
                </button>
              </div>

              <Show when={reviewsExpanded()}>
                <div class="absolute left-1/2 -translate-x-1/2 bottom-[calc(100%+6px)] z-40 w-[min(480px,calc(100vw-32px))] rounded-xl border border-[var(--accent-border)] bg-[var(--bg-elevated)]/98 backdrop-blur-xl p-2.5 shadow-2xl animate-in fade-in zoom-in-95 duration-150">
                  <div class="space-y-1 max-h-48 overflow-y-auto">
                    <For each={reviewComments()}>
                      {(item) => (
                        <div class="flex items-center justify-between gap-2 rounded-lg bg-[var(--bg-panel)]/80 px-2.5 py-1.5 text-[12px]">
                          <div class="flex items-center gap-2 min-w-0 flex-1">
                            <button
                              type="button"
                              onClick={() => openFileInInspector(item.file)}
                              class="inline-flex items-center gap-1.5 font-mono text-[11px] font-medium text-[var(--accent-text)] hover:underline shrink-0 cursor-pointer"
                              title={t("timeline.openInInspectorTooltip")}
                            >
                              <FileIcon
                                node={{ path: item.file, type: "file" }}
                                class="w-3.5 h-3.5 shrink-0"
                              />
                              <span>
                                {item.file}
                                {item.line ? `:${item.line}` : ""}
                              </span>
                              <ExternalLink size={10} />
                            </button>
                            <span class="text-[var(--text-secondary)] truncate">{item.body}</span>
                          </div>
                          <button
                            type="button"
                            onClick={() => {
                              const id = sessionID();
                              if (id) removeReviewComment(id, item.id);
                            }}
                            class="text-[var(--text-muted)] hover:text-[var(--danger-text)] p-0.5 cursor-pointer"
                            title={t("timeline.removeCommentTooltip")}
                          >
                            <X size={12} />
                          </button>
                        </div>
                      )}
                    </For>
                  </div>
                </div>
              </Show>
            </div>
          </Show>
        </div>
        <TaskProgressCard />
      </div>
    </>
  );
}
