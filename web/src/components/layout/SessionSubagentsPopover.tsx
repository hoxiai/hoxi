// web/src/components/layout/SessionSubagentsPopover.tsx
import {
  createEffect,
  createMemo,
  createSignal,
  For,
  Match,
  on,
  onCleanup,
  Show,
  Switch,
} from "solid-js";
import { Portal } from "solid-js/web";
import {
  ArrowLeft,
  Bot,
  Check,
  CircleAlert,
  ListTree,
  PauseCircle,
  Square,
} from "lucide-solid";
import type { SessionInfo } from "../../services/sse-types";
import {
  countRunningSubagents,
  listRootSubagentSessions,
  resolveRootSessionID,
  resolveSessionDelegatedAgent,
  resolveSubagentSessionStatus,
  resolveSubagentTitle,
  selectSession,
  sessionsWithPendingPermission,
  setWorkspace,
  stopSessionTask,
  stripSubagentTitleSuffix,
  workspace,
  type SubagentSessionStatus,
} from "../../store/workspace";
import { t } from "../../i18n";
import { ArcSpinner, DiffChanges, Spinner } from "../icons";
import { Presence, type PresenceState } from "../motion/Presence";
import { prefersFilePreview } from "../inspector/file-navigation";
import { resolveSubagentVisual } from "../timeline/SubagentAvatar";
import { collectCycleChangedFiles } from "../timeline/tool-card-state";
import { useAnchoredPopover } from "./anchored-popover";
import { formatExactTime, useSessionNavTime } from "./session-time-helpers";

const EMPTY_PENDING_SET: ReadonlySet<string> = new Set();

const STATUS_RANK: Record<SubagentSessionStatus, number> = {
  approval: 0,
  running: 1,
  error: 2,
  interrupted: 2,
  completed: 3,
};

function SubagentPopoverRow(props: {
  rootID: string;
  rootTitle?: string;
  session: SessionInfo;
  status: SubagentSessionStatus;
  active: boolean;
  onSelect: () => void;
}) {
  const [stopping, setStopping] = createSignal(false);
  const isBusy = () => props.status === "running";
  const delegatedAgent = createMemo(() => resolveSessionDelegatedAgent(props.session.id));
  const agentVisual = createMemo(() => resolveSubagentVisual(delegatedAgent() || "subagent"));

  const displayTitle = createMemo(
    () =>
      resolveSubagentTitle(
        props.rootID,
        props.session.id,
        props.session.title,
        props.rootTitle,
      ).label ||
      stripSubagentTitleSuffix(props.session.title) ||
      props.session.title ||
      t("leftNav.untitled"),
  );

  const finishedTimestamp = () => {
    const local = workspace.sessionFinishedAt[props.session.id];
    const updated = props.session.time?.updated;
    const created = props.session.time?.created;
    return Math.max(local || 0, updated || 0, created || 0);
  };
  const timeText = useSessionNavTime(() => (isBusy() ? 0 : finishedTimestamp()));
  const fullDateTooltip = () => formatExactTime(finishedTimestamp());

  const diffStats = createMemo(() => {
    const turns = workspace.messagesBySession[props.session.id];
    if (!turns || turns.length === 0) return undefined;
    const changed = collectCycleChangedFiles(turns, props.session.id);
    let additions = 0;
    let deletions = 0;
    for (const d of changed) {
      additions += d.additions ?? 0;
      deletions += d.deletions ?? 0;
    }
    return additions > 0 || deletions > 0 ? { additions, deletions } : undefined;
  });

  const rowTooltip = () => {
    const base = props.session.title || displayTitle();
    const agent = delegatedAgent();
    const titled =
      agent && !base.toLowerCase().includes(`@${agent.toLowerCase()}`)
        ? `@${agent} · ${base}`
        : base;
    return !isBusy() && fullDateTooltip() ? `${titled}\n${fullDateTooltip()}` : titled;
  };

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

  return (
    <div
      role="menuitem"
      tabIndex={0}
      data-header-subagent-row={props.session.id}
      onClick={() => props.onSelect()}
      onKeyDown={(ev) => {
        if (ev.target !== ev.currentTarget) return;
        if (ev.key === "Enter" || ev.key === " ") {
          ev.preventDefault();
          props.onSelect();
        }
      }}
      title={rowTooltip()}
      class={`group/popsub relative flex items-center justify-between gap-2 rounded-lg px-2 py-1.5 cursor-pointer min-w-0 transition-colors ${
        props.active
          ? "bg-[var(--bg-selected)] text-[var(--text-primary)] font-medium"
          : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]/75 hover:text-[var(--text-primary)]"
      }`}
    >
      <div class="flex items-center gap-2 min-w-0 flex-1">
        <span class="inline-flex h-3.5 w-3.5 shrink-0 items-center justify-center">
          <Switch
            fallback={<Check size={12} class="text-[var(--ok-text)] opacity-75" />}
          >
            <Match when={props.status === "approval"}>
              <span
                class="h-1.5 w-1.5 rounded-full bg-[var(--warn)] animate-pulse"
                title={t("timeline.waitingApprovalBadge")}
              />
            </Match>
            <Match when={props.status === "running"}>
              <span class="inline-flex text-[var(--accent-primary)]" title={t("common.working")}>
                <ArcSpinner active={true} />
              </span>
            </Match>
            <Match when={props.status === "error"}>
              <CircleAlert size={12} class="text-[var(--danger-text)]" />
            </Match>
            <Match when={props.status === "interrupted"}>
              <PauseCircle size={12} class="text-[var(--warn-text)]" />
            </Match>
          </Switch>
        </span>

        <span class="truncate text-[12.5px] leading-snug min-w-0 flex-1">
          {displayTitle()}
        </span>
      </div>

      <div
        class={`flex items-center gap-1.5 shrink-0 ${
          isBusy() ? "group-hover/popsub:opacity-0 group-hover/popsub:invisible" : ""
        }`}
      >
        <Show when={delegatedAgent()}>
          {(agentID) => (
            <span
              class={`font-mono text-[11px] truncate max-w-[84px] ${
                isBusy() || props.active
                  ? `${agentVisual().textClass} opacity-85`
                  : "text-[var(--text-faint)]"
              }`}
            >
              @{agentID()}
            </span>
          )}
        </Show>

        <Show when={!prefersFilePreview() && diffStats()}>
          {(stats) => <DiffChanges changes={stats()} class="text-[10.5px] tabular-nums" />}
        </Show>

        <Show when={!isBusy() && timeText()}>
          <span
            class="text-[10.5px] text-[var(--text-faint)] tabular-nums font-mono select-none"
            title={fullDateTooltip()}
          >
            {timeText()}
          </span>
        </Show>
      </div>

      <Show when={isBusy()}>
        <div
          class="absolute right-1.5 top-1/2 -translate-y-1/2 flex items-center invisible opacity-0 pointer-events-none group-hover/popsub:visible group-hover/popsub:opacity-100 group-hover/popsub:pointer-events-auto transition-opacity duration-120"
          onClick={(ev) => ev.stopPropagation()}
        >
          <div class="session-action-glass flex items-center rounded-md px-0.5 py-0.5">
            <button
              type="button"
              disabled={stopping()}
              onClick={(ev) => void handleStop(ev)}
              title={t("leftNav.stopTooltip")}
              class="inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--danger-text)] hover:bg-[var(--danger-surface)] transition-colors cursor-pointer disabled:opacity-50"
            >
              <Show
                when={!stopping()}
                fallback={<Spinner class="w-2.5 h-2.5 text-[var(--danger-text)]" />}
              >
                <Square size={8.5} class="shrink-0 fill-current" />
              </Show>
              <span>{t("leftNav.stopSession")}</span>
            </button>
          </div>
        </div>
      </Show>
    </div>
  );
}

function SessionSubagentsPanel(props: {
  rootID: string;
  rootTitle?: string;
  activeID: string | null;
  subagents: SessionInfo[];
  pendingSessions: ReadonlySet<string>;
  runningCount: number;
  isViewingSubagent: boolean;
  showTasksPanelFooter: boolean;
  state: PresenceState;
  positionStyle: { top: string; left: string };
  setPanelRef: (el: HTMLDivElement | undefined) => void;
  onSelectSession: (sessionID: string) => void;
  onClose: () => void;
}) {
  onCleanup(() => props.setPanelRef(undefined));

  const subagentsByID = createMemo(() => {
    const map = new Map<string, SessionInfo>();
    for (const s of props.subagents) map.set(s.id, s);
    return map;
  });

  const sortedSubagentIDs = createMemo(() =>
    props.subagents
      .map((session) => ({
        id: session.id,
        session,
        status: resolveSubagentSessionStatus(session.id, props.pendingSessions),
      }))
      .sort((a, b) => {
        const rankDiff = STATUS_RANK[a.status] - STATUS_RANK[b.status];
        if (rankDiff !== 0) return rankDiff;
        const ta = Math.max(
          workspace.sessionFinishedAt[a.id] || 0,
          a.session.time?.updated || 0,
          a.session.time?.created || 0,
        );
        const tb = Math.max(
          workspace.sessionFinishedAt[b.id] || 0,
          b.session.time?.updated || 0,
          b.session.time?.created || 0,
        );
        return tb !== ta ? tb - ta : a.id.localeCompare(b.id);
      })
      .map((item) => item.id),
  );

  return (
    <div
      ref={props.setPanelRef}
      role="menu"
      data-header-subagents-popover
      data-state={props.state}
      style={{ ...props.positionStyle, "--hoxi-origin": "top right" }}
      class="hoxi-popover fixed z-[100] w-[350px] max-w-[calc(100vw-24px)] overflow-hidden rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] shadow-xl text-xs"
    >
      <div class="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)]/60 px-3 py-2">
        <div class="flex items-center gap-1.5 min-w-0">
          <span class="text-[11.5px] font-semibold text-[var(--text-primary)]">
            {t("header.subagentsTitle")}
          </span>
          <span class="font-mono text-[11px] tabular-nums text-[var(--text-faint)]">
            {props.subagents.length}
          </span>
          <Show when={props.runningCount > 0}>
            <span class="text-[11px] text-[var(--accent-primary)] truncate">
              · {t("header.subagentsRunningSummary", { count: props.runningCount })}
            </span>
          </Show>
        </div>

        <Show when={props.isViewingSubagent}>
          <button
            type="button"
            onClick={() => {
              props.onClose();
              props.onSelectSession(props.rootID);
            }}
            class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)]/70 transition-colors cursor-pointer shrink-0"
          >
            <ArrowLeft size={11} />
            <span>{t("timeline.backToMainSession")}</span>
          </button>
        </Show>
      </div>

      <div class="max-h-[280px] overflow-y-auto p-1 space-y-0.5">
        <For each={sortedSubagentIDs()}>
          {(subID) => (
            <Show when={subagentsByID().get(subID)}>
              {(session) => (
                <SubagentPopoverRow
                  rootID={props.rootID}
                  rootTitle={props.rootTitle}
                  session={session()}
                  status={resolveSubagentSessionStatus(subID, props.pendingSessions)}
                  active={props.activeID === subID}
                  onSelect={() => {
                    props.onClose();
                    props.onSelectSession(subID);
                  }}
                />
              )}
            </Show>
          )}
        </For>
      </div>

      <Show when={props.showTasksPanelFooter}>
        <div class="border-t border-[var(--border-subtle)]/60 p-1">
          <button
            type="button"
            onClick={() => {
              props.onClose();
              setWorkspace({ inspectorOpen: true, inspectorTab: "tasks" });
            }}
            class="flex w-full items-center justify-center gap-1.5 rounded-lg px-2 py-1.5 text-[11.5px] text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          >
            <ListTree size={12} class="shrink-0" />
            <span>{t("header.subagentsOpenTasksPanel")}</span>
          </button>
        </div>
      </Show>
    </div>
  );
}

export interface SessionSubagentsPopoverProps {
  /** Override the conversation session ID (defaults to `workspace.activeSessionID`). */
  sessionID?: string | null;
  /** Custom navigation handler for selecting a subagent or returning to the main session. */
  onSelectSession?: (sessionID: string) => void;
  /** Hide the footer shortcut to open the right Inspector Tasks tab. */
  hideTasksPanelFooter?: boolean;
}

/**
 * Quiet conversation-scoped subagent trigger & popover for headers and compact session viewers.
 * Renders nothing when the current conversation has never spawned subagents.
 */
export default function SessionSubagentsPopover(props: SessionSubagentsPopoverProps = {}) {
  const [open, setOpen] = createSignal(false);
  const [panelRef, setPanelRef] = createSignal<HTMLDivElement | undefined>();
  let triggerRef: HTMLButtonElement | undefined;

  const activeID = () =>
    props.sessionID !== undefined ? props.sessionID : workspace.activeSessionID;
  const handleSelectSession = (targetID: string) => {
    if (props.onSelectSession) {
      props.onSelectSession(targetID);
    } else {
      void selectSession(targetID);
    }
  };
  const rootID = createMemo(() => {
    const id = activeID();
    return id ? resolveRootSessionID(id) || id : null;
  });
  const rootTitle = createMemo(() => {
    const id = rootID();
    return id ? workspace.sessions.find((s) => s.id === id)?.title : undefined;
  });
  const isViewingSubagent = createMemo(
    () => Boolean(activeID() && rootID() && activeID() !== rootID()),
  );

  const subagents = createMemo(() => listRootSubagentSessions(activeID()));
  const totalCount = () => subagents().length;

  const pendingSessions = createMemo(() =>
    totalCount() > 0 ? sessionsWithPendingPermission() : EMPTY_PENDING_SET,
  );
  const runningCount = createMemo(() =>
    totalCount() > 0 ? countRunningSubagents(subagents()) : 0,
  );
  const pendingCount = createMemo(() => {
    if (totalCount() === 0) return 0;
    const pending = pendingSessions();
    let count = 0;
    for (const sub of subagents()) {
      if (pending.has(sub.id)) count++;
    }
    return count;
  });

  const anchored = useAnchoredPopover({
    anchor: () => triggerRef,
    panel: () => (open() ? panelRef() : undefined),
    align: "end",
    gap: 6,
    margin: 12,
  });

  createEffect(on(rootID, () => setOpen(false)));
  createEffect(() => {
    if (totalCount() === 0) setOpen(false);
  });

  createEffect(() => {
    if (!open()) return;
    const onPointerDown = (ev: PointerEvent) => {
      const target = ev.target as Node;
      const panel = panelRef();
      if (panel && !panel.contains(target) && triggerRef && !triggerRef.contains(target)) {
        setOpen(false);
      }
    };
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key !== "Escape") return;
      ev.preventDefault();
      ev.stopPropagation();
      const restoreFocus = Boolean(panelRef()?.contains(document.activeElement));
      setOpen(false);
      if (restoreFocus) triggerRef?.focus();
    };
    const onWindowBlur = () => {
      if (document.activeElement?.tagName === "IFRAME") setOpen(false);
    };
    window.addEventListener("pointerdown", onPointerDown, true);
    window.addEventListener("keydown", onKeyDown, true);
    window.addEventListener("blur", onWindowBlur);
    onCleanup(() => {
      window.removeEventListener("pointerdown", onPointerDown, true);
      window.removeEventListener("keydown", onKeyDown, true);
      window.removeEventListener("blur", onWindowBlur);
    });
  });

  const triggerTooltip = () => {
    if (pendingCount() > 0) {
      return t("header.subagentsApprovalTooltip", {
        pending: pendingCount(),
        total: totalCount(),
      });
    }
    if (runningCount() > 0) {
      return t("header.subagentsRunningTooltip", {
        running: runningCount(),
        total: totalCount(),
      });
    }
    return t("header.subagentsTriggerTooltip", { count: totalCount() });
  };

  const countLabel = () => {
    if (runningCount() > 0 && runningCount() < totalCount()) {
      return `${runningCount()}/${totalCount()}`;
    }
    return String(totalCount());
  };

  const showTasksPanelFooter = () =>
    !props.hideTasksPanelFooter &&
    !(workspace.inspectorOpen && workspace.inspectorTab === "tasks");

  return (
    <Show when={totalCount() > 0 && rootID()}>
      {(rid) => (
        <div
          class="relative inline-flex shrink-0 items-center"
          style={{ "--wails-draggable": "no-drag" } as any}
        >
          <button
            ref={triggerRef}
            type="button"
            data-header-subagents-trigger
            aria-expanded={open()}
            aria-haspopup="menu"
            aria-label={triggerTooltip()}
            title={triggerTooltip()}
            onClick={() => setOpen((v) => !v)}
            class={`hoxi-press inline-flex items-center gap-1 rounded-lg px-1.5 py-0.5 text-[12px] font-mono tabular-nums transition-colors cursor-pointer ${
              pendingCount() > 0
                ? "bg-[var(--warn-surface)] text-[var(--warn-text)] hover:opacity-90"
                : runningCount() > 0
                  ? "bg-[var(--accent-surface)]/80 text-[var(--accent-primary)] hover:bg-[var(--accent-surface)]"
                  : open()
                    ? "bg-[var(--bg-hover)] text-[var(--text-primary)]"
                    : "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
            }`}
          >
            <Show
              when={pendingCount() === 0}
              fallback={<span class="h-1.5 w-1.5 rounded-full bg-[var(--warn)] animate-pulse shrink-0" />}
            >
              <Show
                when={runningCount() > 0}
                fallback={<Bot size={12} class="shrink-0 opacity-75" />}
              >
                <span class="inline-flex items-center shrink-0">
                  <ArcSpinner active={true} />
                </span>
              </Show>
            </Show>
            <span>{countLabel()}</span>
          </button>

          <Presence when={open()}>
            {(state) => (
              <Portal>
                <SessionSubagentsPanel
                  rootID={rid()}
                  rootTitle={rootTitle()}
                  activeID={activeID()}
                  subagents={subagents()}
                  pendingSessions={pendingSessions()}
                  runningCount={runningCount()}
                  isViewingSubagent={isViewingSubagent()}
                  showTasksPanelFooter={showTasksPanelFooter()}
                  state={state()}
                  positionStyle={anchored.positionStyle()}
                  setPanelRef={setPanelRef}
                  onSelectSession={handleSelectSession}
                  onClose={() => setOpen(false)}
                />
              </Portal>
            )}
          </Presence>
        </div>
      )}
    </Show>
  );
}
