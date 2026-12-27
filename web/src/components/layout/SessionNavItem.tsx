// web/src/components/layout/SessionNavItem.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { Bot, Check, ImageDown, Pencil, ShieldAlert, Square } from "lucide-solid";
import {
  countRunningSubagents,
  dismissSessionAwaitingReply,
  filterSidebarSubagents,
  getSubagentVisibleLimit,
  isPlaceholderSessionTitle,
  isSubagentDrawerExpanded,
  loadMoreSubagents,
  openShareImageModal,
  parseCollabSessionTitle,
  partitionVisibleSubagents,
  renameSessionTitle,
  selectSession,
  sessionDirectory,
  setSubagentDrawerExpanded,
  setWorkspace,
  stripWorktreePath,
  workspace,
} from "../../store/workspace";
import { stopSessionTask } from "../../store/workspace-session-messages";
import type { SessionInfo } from "../../services/sse-types";
import { ArcSpinner, Icon, Spinner } from "../icons";
import { downloadSessionExport } from "../timeline/session-export";
import { t } from "../../i18n";
import { badgeFor } from "./left-nav-helpers";
import SessionPullRequestPill from "./SessionPullRequestPill";
import ComputerActivityMark from "../computer/ComputerActivityMark";
import { fetchPullRequests, type ForgePullRequest } from "../../services/forge";
import { useCollapsibleDrawerMount } from "./SessionHistory";
import { SessionRenamePopover } from "./SessionRenamePopover";
import { SubagentNavRow } from "./SubagentNavRow";
import {
  isQuickApprovalPopoverOpen,
  toggleQuickApprovalPopover,
} from "../approval/QuickApprovalPopover";
import {
  formatExactTime,
  useSessionNavTime,
} from "./session-time-helpers";

export interface SessionNavItemProps {
  session: SessionInfo;
  active: boolean;
  canDelete: boolean;
  isArchived?: boolean;
  showBranchIcon?: boolean;
  projectName?: string;
  projectTitle?: string;
  pendingSessions: Set<string>;
  subagents?: SessionInfo[];
  filterQuery?: string;
  onSelect: () => void;
  onSelectSubagent?: (subagentID: string) => void;
  onArchive?: (ev: MouseEvent, sessionID: string) => void;
  onUnarchive?: (ev: MouseEvent, sessionID: string) => void;
  onDiscard: (ev: MouseEvent, sessionID: string) => Promise<void> | void;
}

const EMPTY_SUBAGENTS: SessionInfo[] = [];

export function SessionNavItem(props: SessionNavItemProps) {
  const [editing, setEditing] = createSignal(false);
  const [confirmingDelete, setConfirmingDelete] = createSignal(false);
  const [deleting, setDeleting] = createSignal(false);
  let rowRef: HTMLDivElement | undefined;

  const subagents = () => props.subagents ?? EMPTY_SUBAGENTS;
  const visibleSubagents = createMemo(() => {
    if (props.isArchived) return EMPTY_SUBAGENTS;
    const list = subagents();
    if (list.length === 0) return EMPTY_SUBAGENTS;
    return filterSidebarSubagents(
      list,
      props.pendingSessions,
      workspace.activeSessionID,
      props.filterQuery,
    );
  });
  const hasVisibleSubagents = () => visibleSubagents().length > 0;
  const runningSubagents = createMemo(() => countRunningSubagents(visibleSubagents()));
  const pendingSubagents = createMemo(() => {
    let count = 0;
    for (const sub of visibleSubagents()) {
      if (props.pendingSessions.has(sub.id)) count++;
    }
    return count;
  });
  // Evaluate override state before short-circuiting so ending a live burst
  // releases any manual suppression before the next burst begins.
  const expanded = createMemo(() => {
    const hasVisible = hasVisibleSubagents();
    return isSubagentDrawerExpanded(props.session.id, hasVisible, false) && hasVisible;
  });
  const subagentsMounted = useCollapsibleDrawerMount(expanded);
  const subagentSlice = createMemo(() =>
    subagentsMounted()
      ? partitionVisibleSubagents(
          visibleSubagents(),
          getSubagentVisibleLimit(props.session.id),
          props.pendingSessions,
          workspace.activeSessionID,
        )
      : { visible: [] as SessionInfo[], hiddenCount: 0 },
  );
  const collabBadge = createMemo(() =>
    isPlaceholderSessionTitle(props.session.title)
      ? null
      : parseCollabSessionTitle(props.session.title)
  );
  const displayTitle = () => {
    if (isPlaceholderSessionTitle(props.session.title)) return t("leftNav.newThread");
    const collab = collabBadge();
    if (collab) return collab.cleanTitle;
    return props.session.title || "";
  };
  const hasActiveSubagent = createMemo(() =>
    visibleSubagents().some((sub) => sub.id === workspace.activeSessionID)
  );
  const isEffectiveActive = () =>
    props.active && !(expanded() && hasActiveSubagent());
  const status = () => workspace.statusBySession[props.session.id]?.type;
  const isBusy = () => status() === "busy" || status() === "retry";
  const queuedCount = () =>
    workspace.queuedPromptsBySession[props.session.id]?.length ?? 0;
  const badge = () =>
    props.isArchived
      ? "idle"
      : badgeFor(props.session.id, props.pendingSessions, status(), props.session.awaitingReply);
  const canQuickReview = () => badge() === "approval" && !isEffectiveActive();
  const quickReviewOpen = () =>
    canQuickReview() && isQuickApprovalPopoverOpen({ sessionID: props.session.id });
  const wt = () => workspace.worktreeBySession[props.session.id];
  const [pullRequest, setPullRequest] = createSignal<ForgePullRequest | null>(null);
  let pullRequestGeneration = 0;
  const pullRequestDirectory = createMemo(() => {
    const raw =
      wt()?.directory ||
      props.session.directory ||
      sessionDirectory(props.session.id) ||
      workspace.rootDir;
    return stripWorktreePath(raw) || raw;
  });
  const pullRequestBranch = createMemo(() => wt()?.branch || props.session.branch || "");

  createEffect(() => {
    const directory = pullRequestDirectory();
    const branch = pullRequestBranch();
    const current = ++pullRequestGeneration;
    setPullRequest(null);
    if (!directory || !branch || props.isArchived) return;

    let disposed = false;
    const controller = new AbortController();
    fetchPullRequests(directory, false, controller.signal)
      .then((response) => {
        if (disposed || current !== pullRequestGeneration) return;
        setPullRequest(response.available ? response.pullRequests[branch] ?? null : null);
      })
      .catch(() => {
        if (!disposed && current === pullRequestGeneration) setPullRequest(null);
      });
    onCleanup(() => {
      disposed = true;
      controller.abort();
    });
  });

  createEffect(() => {
    if (isEffectiveActive() && workspace.unreadCompletedBySession[props.session.id]) {
      setWorkspace("unreadCompletedBySession", props.session.id, false);
    }
  });

  createEffect((prevActive) => {
    const active = isEffectiveActive();
    if (active && !prevActive && rowRef && typeof rowRef.scrollIntoView === "function") {
      const rafId = requestAnimationFrame(() => {
        rowRef?.scrollIntoView({ block: "nearest" });
      });
      onCleanup(() => cancelAnimationFrame(rafId));
    }
    return active;
  }, false);

  const finishedTimestamp = () => {
    const local = workspace.sessionFinishedAt[props.session.id];
    const updated = props.session.time?.updated;
    const created = props.session.time?.created;
    return Math.max(local || 0, updated || 0, created || 0);
  };

  const timeText = useSessionNavTime(() => isBusy() ? 0 : finishedTimestamp());
  const fullDateTooltip = () => formatExactTime(finishedTimestamp());
  const rowTooltip = () => {
    const title = isPlaceholderSessionTitle(props.session.title)
      ? t("leftNav.newThread")
      : props.session.title || "";
    return [
      props.projectName ? `[${props.projectName}] ${title}` : title,
      props.projectName && props.projectTitle,
      !isBusy() && fullDateTooltip(),
    ].filter(Boolean).join("\n");
  };

  createEffect(() => {
    if (!confirmingDelete()) return;
    const handlePointerDown = (ev: MouseEvent) => {
      if (rowRef && !rowRef.contains(ev.target as Node)) {
        setConfirmingDelete(false);
      }
    };
    const handleKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape") {
        setConfirmingDelete(false);
      }
    };
    window.addEventListener("pointerdown", handlePointerDown);
    window.addEventListener("keydown", handleKeyDown);
    onCleanup(() => {
      window.removeEventListener("pointerdown", handlePointerDown);
      window.removeEventListener("keydown", handleKeyDown);
    });
  });

  const startEditing = (ev?: MouseEvent) => {
    ev?.stopPropagation();
    setConfirmingDelete(false);
    setEditing(true);
  };

  const commitEdit = (next: string) => {
    if (!editing()) return;
    setEditing(false);
    if (next && next !== props.session.title) {
      void renameSessionTitle(props.session.id, next);
    }
  };

  const [stopping, setStopping] = createSignal(false);

  const handleStop = async (ev: MouseEvent) => {
    ev.stopPropagation();
    if (stopping()) return;
    setStopping(true);
    try {
      await stopSessionTask(props.session.id);
    } finally {
      setStopping(false);
    }
  };

  const handleConfirmDelete = async (ev: MouseEvent) => {
    ev.stopPropagation();
    if (deleting()) return;
    setDeleting(true);
    try {
      await props.onDiscard(ev, props.session.id);
    } finally {
      setDeleting(false);
      setConfirmingDelete(false);
    }
  };

  return (
    <div class="flex flex-col min-w-0">
      <div
        ref={rowRef}
        title={rowTooltip()}
        class={`group/row relative flex items-center justify-between gap-1 rounded-lg px-2.5 py-1.5 cursor-pointer min-w-0 overflow-hidden transition-colors duration-120 ${
          confirmingDelete()
            ? "bg-[var(--danger-surface)] text-[var(--text-primary)] ring-1 ring-[var(--danger-border)]"
            : quickReviewOpen()
              ? "bg-[var(--warn-surface)]/65 text-[var(--text-primary)] ring-1 ring-[var(--warn-border)]"
              : isEffectiveActive()
                ? "bg-[var(--bg-selected)] text-[var(--text-primary)] font-medium"
                : expanded() && hasActiveSubagent()
                  ? "bg-[var(--bg-selected)]/45 text-[var(--text-primary)] hover:bg-[var(--bg-selected)]/70"
                  : badge() === "completed" || badge() === "awaiting"
                    ? "text-[var(--text-primary)] hover:bg-[var(--bg-hover)]/60"
                    : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]/60 hover:text-[var(--text-primary)]"
        }`}
        onClick={() => {
          if (!editing() && !confirmingDelete()) props.onSelect();
        }}
      >
        <div class="relative flex items-center justify-between gap-1 min-w-0 flex-1">
          <div class="flex items-center gap-1.5 min-w-0 flex-1 mr-1">
            <Show when={badge() === "approval"}>
              <Show
                when={canQuickReview()}
                fallback={
                  <span class="shrink-0 w-2 h-2 rounded-full bg-[var(--warn)] animate-pulse" />
                }
              >
                <button
                  type="button"
                  aria-label={t("leftNav.quickReviewTooltip")}
                  aria-expanded={quickReviewOpen()}
                  title={t("leftNav.quickReviewTooltip")}
                  onClick={(ev) => {
                    ev.stopPropagation();
                    if (rowRef) {
                      toggleQuickApprovalPopover(rowRef, { sessionID: props.session.id });
                    }
                  }}
                  class="inline-flex h-4 w-4 -ml-1 shrink-0 items-center justify-center rounded hover:bg-[var(--warn)]/15 transition-colors cursor-pointer"
                >
                  <span class="w-2 h-2 rounded-full bg-[var(--warn)] animate-pulse" />
                </button>
              </Show>
            </Show>
            <Show when={badge() === "awaiting"}>
              <span
                class="shrink-0 w-2 h-2 rounded-full border-[1.5px] border-[var(--warn)] bg-[var(--warn-surface)]"
                title={t("leftNav.awaitingReplyBadge")}
              />
            </Show>
            <Show when={badge() === "completed"}>
              <span
                class="shrink-0 w-2 h-2 rounded-full bg-[var(--accent-primary)]"
                title={t("timeline.turnCompleted")}
              />
            </Show>
            <ComputerActivityMark sessionID={props.session.id} />
            <Show when={collabBadge()}>
              {(cb) => (
                <span
                  class={`shrink-0 rounded border px-1 py-0.5 font-mono text-[10px] font-semibold leading-none tracking-tight ${
                    cb().role === "pm"
                      ? "border-[var(--violet-border)]/75 bg-[var(--violet-surface)] text-[var(--violet-text)]"
                      : cb().role === "op"
                        ? "border-[var(--accent-border)]/75 bg-[var(--accent-surface)] text-[var(--accent-primary)]"
                        : "border-[var(--warn-border)]/75 bg-[var(--warn-surface)] text-[var(--warn-text)]"
                  }`}
                >
                  {cb().role === "pm" ? "PM" : cb().role === "op" ? "OP" : "QA"}
                </span>
              )}
            </Show>
            <span
              class={`session-row-title truncate text-[14px] flex-1 leading-snug ${
                props.isArchived ? "text-[var(--text-muted)]" : ""
              }`}
              onDblClick={(ev) => startEditing(ev)}
            >
              {displayTitle()}
            </span>
          </div>

          {/* Static Badges (PR, Branch, Queue, Time or Loading) shown when not hovered and not confirming delete */}
          <Show when={!confirmingDelete()}>
            <div class="flex items-center gap-1.5 shrink-0 text-[12px] font-mono group-hover/row:opacity-0 group-hover/row:invisible group-has-[:focus-visible]/row:opacity-0 group-has-[:focus-visible]/row:invisible transition-opacity duration-120 ease-out">
              <Show when={pullRequest()}>
                {(pr) => <SessionPullRequestPill pr={pr()} />}
              </Show>

              <Show when={wt()?.isolated && wt()?.branch}>
                <span class="inline-flex items-center gap-0.5 text-[var(--text-faint)] truncate max-w-[68px]">
                  <Show when={props.showBranchIcon}>
                    <Icon name="branch" size="small" class="w-3 h-3" />
                  </Show>
                  <span class="truncate">{wt()?.branch}</span>
                </span>
              </Show>

              <Show when={badge() === "awaiting"}>
                <span
                  class="inline-flex items-center rounded border border-[var(--warn-border)]/75 bg-[var(--warn-surface)] px-1 py-0.2 font-sans text-[10px] font-medium leading-tight text-[var(--warn-text)] shrink-0"
                  title={t("leftNav.awaitingReplyBadge")}
                >
                  {t("leftNav.awaitingReplyPill")}
                </span>
              </Show>

              <Show when={queuedCount() > 0}>
                <span
                  class="inline-flex items-center rounded px-1 py-0.2 text-[11px] font-medium bg-[var(--accent-surface)] text-[var(--accent-primary)] border border-[var(--accent-border)]/60 shrink-0"
                  title={t("timeline.queueCountBadge", { count: queuedCount() })}
                >
                  +{queuedCount()}
                </span>
              </Show>

              {/* Compact activity arc while busy; relative time when finished or idle. */}
              <Show
                when={!isBusy()}
                fallback={
                  <span
                    class="inline-flex items-center text-[var(--accent-primary)] shrink-0 select-none"
                    title={badge() === "approval" ? t("timeline.waitingApprovalBadge") : t("common.working")}
                  >
                    <ArcSpinner active={badge() !== "approval"} />
                  </span>
                }
              >
                <Show when={timeText()}>
                  <span
                    class="text-[10.5px] text-[var(--text-faint)] tabular-nums font-mono shrink-0 select-none"
                    title={fullDateTooltip()}
                  >
                    {timeText()}
                  </span>
                </Show>
              </Show>
            </div>
          </Show>

          {/* Hover Actions / Delete Gate Overlay */}
          <Show when={!editing()}>
            <div
              class={`absolute ${
                hasVisibleSubagents() && !confirmingDelete() ? "right-0" : "-right-1.5"
              } top-1/2 -translate-y-1/2 flex items-center z-10 transition-opacity duration-120 ease-out ${
                confirmingDelete()
                  ? "visible opacity-100 pointer-events-auto"
                  : "invisible opacity-0 pointer-events-none group-hover/row:visible group-hover/row:opacity-100 group-hover/row:pointer-events-auto group-has-[:focus-visible]/row:visible group-has-[:focus-visible]/row:opacity-100 group-has-[:focus-visible]/row:pointer-events-auto"
              }`}
              onClick={(ev) => ev.stopPropagation()}
            >
              {/* Soft horizontal feather mask to prevent hard visual cut over long session titles */}
              <div
                aria-hidden="true"
                class="pointer-events-none h-6 w-5 -mr-1.5 bg-gradient-to-l from-[var(--bg-canvas)]/75 via-[var(--bg-canvas)]/35 to-transparent rounded-l-lg"
              />

              <Show
                when={!confirmingDelete()}
                fallback={
                  <div class="session-action-danger-glass flex items-center gap-1 rounded-lg px-1.5 py-0.5">
                    <button
                      type="button"
                      disabled={deleting()}
                      onClick={(ev) => void handleConfirmDelete(ev)}
                      class="inline-flex items-center gap-0.5 rounded-md bg-[var(--danger-text)] px-1.5 py-0.5 text-[11px] font-medium text-white hover:opacity-90 transition-opacity cursor-pointer shadow-xs"
                      title={t("leftNav.discardConfirm")}
                    >
                      <Show
                        when={!deleting()}
                        fallback={<Spinner class="w-2.5 h-2.5 text-white" />}
                      >
                        <span>{t("leftNav.confirmDelete")}</span>
                      </Show>
                    </button>
                    <button
                      type="button"
                      disabled={deleting()}
                      onClick={(ev) => {
                        ev.stopPropagation();
                        setConfirmingDelete(false);
                      }}
                      class="rounded-md px-1.5 py-0.5 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                    >
                      {t("leftNav.cancelDelete")}
                    </button>
                  </div>
                }
              >
                <div class="session-action-glass flex items-center gap-0.5 rounded-lg px-1 py-0.5">
                  <Show when={canQuickReview()}>
                    <button
                      type="button"
                      aria-expanded={quickReviewOpen()}
                      onClick={(ev) => {
                        ev.stopPropagation();
                        if (rowRef) {
                          toggleQuickApprovalPopover(rowRef, { sessionID: props.session.id });
                        }
                      }}
                      class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--warn-text)] hover:bg-[var(--warn-surface)] transition-colors cursor-pointer"
                      title={t("leftNav.quickReviewTooltip")}
                    >
                      <ShieldAlert size={11} class="shrink-0" />
                      <span>{t("leftNav.quickReviewShort")}</span>
                    </button>
                  </Show>
                  <Show when={badge() === "awaiting"}>
                    <button
                      type="button"
                      data-testid="sidebar-dismiss-awaiting"
                      class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--warn-text)] hover:bg-[var(--warn-surface)] transition-colors cursor-pointer"
                      onClick={(ev) => {
                        ev.stopPropagation();
                        void dismissSessionAwaitingReply(props.session.id, props.session.directory);
                      }}
                      title={t("leftNav.dismissAwaitingReplyTooltip")}
                    >
                      <Check size={11} class="shrink-0 block" />
                      <span>{t("leftNav.dismissAwaitingReplyShort")}</span>
                    </button>
                  </Show>
                  <button
                    type="button"
                    class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                    onClick={(ev) => startEditing(ev)}
                  >
                    <Pencil size={11} class="shrink-0 block" />
                  </button>
                  <button
                    type="button"
                    class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                    onClick={(ev) => {
                      ev.stopPropagation();
                      openShareImageModal({ sessionID: props.session.id, session: props.session });
                    }}
                    title={t("leftNav.shareSessionImageTooltip")}
                  >
                    <ImageDown size={11.5} class="shrink-0 block" />
                  </button>
                  <button
                    type="button"
                    class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                    onClick={(ev) => {
                      ev.stopPropagation();
                      downloadSessionExport(props.session.id);
                    }}
                    title={t("leftNav.exportSessionTooltip")}
                  >
                    <Icon name="download" size="small" class="w-3 h-3" />
                  </button>
                  <Show
                    when={!isBusy()}
                    fallback={
                      <button
                        type="button"
                        disabled={stopping()}
                        onClick={(ev) => void handleStop(ev)}
                        class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--danger-text)] hover:bg-[var(--danger-surface)] transition-colors cursor-pointer disabled:opacity-50"
                        title={t("leftNav.stopTooltip")}
                      >
                        <Show
                          when={!stopping()}
                          fallback={<Spinner class="w-2.5 h-2.5 text-[var(--danger-text)]" />}
                        >
                          <Square size={9.5} class="shrink-0 fill-current" />
                        </Show>
                        <span>{t("leftNav.stopSession")}</span>
                      </button>
                    }
                  >
                    <Show when={!props.isArchived && props.onArchive}>
                      <button
                        type="button"
                        class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                        onClick={(ev) => {
                          ev.stopPropagation();
                          props.onArchive?.(ev, props.session.id);
                        }}
                        title={t("leftNav.archiveSessionTooltip")}
                      >
                        <Icon name="archive" size="small" class="w-3 h-3" />
                      </button>
                    </Show>

                    <Show when={props.isArchived && props.onUnarchive}>
                      <button
                        type="button"
                        class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                        onClick={(ev) => {
                          ev.stopPropagation();
                          props.onUnarchive?.(ev, props.session.id);
                        }}
                        title={t("leftNav.unarchiveSessionTooltip")}
                      >
                        <Icon name="reset" size="small" class="w-3 h-3" />
                      </button>
                    </Show>

                    <Show when={props.canDelete}>
                      <button
                        type="button"
                        class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-secondary)] hover:text-[var(--danger-text)] hover:bg-[var(--danger-surface)] transition-colors cursor-pointer"
                        onClick={(ev) => {
                          ev.stopPropagation();
                          setConfirmingDelete(true);
                        }}
                        title={t("leftNav.deleteSessionTooltip")}
                      >
                        <Icon name="trash" size="small" class="w-3 h-3" />
                      </button>
                    </Show>
                  </Show>
                </div>
              </Show>
            </div>
          </Show>
        </div>

        <Show when={hasVisibleSubagents() && !confirmingDelete()}>
          <button
            type="button"
            data-subagent-chevron
            data-subagent-badge
            aria-expanded={expanded()}
            title={
              expanded()
                ? t("leftNav.collapseSubagents")
                : t("leftNav.expandSubagents", { count: visibleSubagents().length })
            }
            onClick={(ev) => {
              ev.stopPropagation();
              setSubagentDrawerExpanded(props.session.id, !expanded(), hasVisibleSubagents());
            }}
            class={`relative z-20 shrink-0 -mr-1 inline-flex items-center gap-0.5 rounded-md px-1 py-0.5 text-[10.5px] font-mono leading-none tabular-nums select-none transition-colors cursor-pointer ${
              pendingSubagents() > 0
                ? "bg-[var(--warn-surface)] text-[var(--warn-text)] hover:opacity-85"
                : runningSubagents() > 0
                  ? "bg-[var(--accent-surface)] text-[var(--accent-primary)] hover:opacity-85"
                  : expanded()
                    ? "bg-[var(--bg-hover)]/70 text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    : "text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
            }`}
          >
            <Bot size={10.5} class="shrink-0" />
            <span>{visibleSubagents().length}</span>
            <span class="hoxi-chevron" data-open={expanded() ? "true" : "false"}>
              <Icon name="chevron-right" size="small" class="w-3 h-3" />
            </span>
          </button>
        </Show>

        <Show when={editing() && rowRef}>
          <SessionRenamePopover
            anchor={rowRef!}
            title={props.session.title || ""}
            onSave={commitEdit}
            onClose={() => setEditing(false)}
          />
        </Show>
      </div>

      <Show when={subagentsMounted()}>
        <div
          class="hoxi-drawer-grid"
          data-open={expanded() ? "true" : "false"}
          aria-hidden={!expanded()}
        >
          <div class="hoxi-drawer-inner min-h-0 min-w-0 overflow-hidden">
            <div class="ml-3.5 pl-2 my-0.5 border-l border-[var(--border-subtle)]/60 flex flex-col gap-0.5 min-w-0 overflow-hidden">
              <For each={subagentSlice().visible}>
                {(sub) => (
                  <SubagentNavRow
                    parentSessionID={props.session.id}
                    parentTitle={props.session.title}
                    session={sub}
                    active={workspace.activeSessionID === sub.id}
                    pendingSessions={props.pendingSessions}
                    onSelect={() => {
                      if (props.onSelectSubagent) {
                        props.onSelectSubagent(sub.id);
                      } else {
                        void selectSession(sub.id);
                      }
                    }}
                  />
                )}
              </For>
              <Show when={subagentSlice().hiddenCount > 0}>
                <button
                  type="button"
                  onClick={(ev) => {
                    ev.stopPropagation();
                    loadMoreSubagents(props.session.id);
                  }}
                  class="flex items-center rounded-md px-2 py-0.5 text-left text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--bg-hover)]/60 transition-colors cursor-pointer"
                >
                  {t("leftNav.showMoreSubagents", { count: subagentSlice().hiddenCount })}
                </button>
              </Show>
            </div>
          </div>
        </div>
      </Show>
    </div>
  );
}
