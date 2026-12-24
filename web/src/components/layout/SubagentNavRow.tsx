import { createEffect, createMemo, createSignal, onCleanup, Show } from "solid-js";
import { ShieldAlert, Square } from "lucide-solid";
import {
  resolveSessionDelegatedAgent,
  resolveSubagentTitle,
  stripSubagentTitleSuffix,
  setWorkspace,
  workspace,
} from "../../store/workspace";
import { stopSessionTask } from "../../store/workspace-session-messages";
import type { SessionInfo } from "../../services/sse-types";
import { ArcSpinner, Spinner } from "../icons";
import ComputerActivityMark from "../computer/ComputerActivityMark";
import { resolveSubagentVisual, SubagentGlyph } from "../timeline/SubagentAvatar";
import { t } from "../../i18n";
import { badgeFor } from "./left-nav-helpers";
import {
  isQuickApprovalPopoverOpen,
  toggleQuickApprovalPopover,
} from "../approval/QuickApprovalPopover";
import {
  formatExactTime,
  useSessionNavTime,
} from "./session-time-helpers";

export interface SubagentNavRowProps {
  parentSessionID: string;
  parentTitle?: string;
  session: SessionInfo;
  active: boolean;
  pendingSessions: Set<string>;
  onSelect: () => void;
}

export function SubagentNavRow(props: SubagentNavRowProps) {
  let rowRef: HTMLDivElement | undefined;
  const [stopping, setStopping] = createSignal(false);

  const status = () => workspace.statusBySession[props.session.id]?.type;
  const isBusy = () => status() === "busy" || status() === "retry";
  const badge = () => badgeFor(props.session.id, props.pendingSessions, status());
  const canQuickReview = () => badge() === "approval" && !props.active;
  const quickReviewOpen = () =>
    canQuickReview() && isQuickApprovalPopoverOpen({ sessionID: props.session.id });

  createEffect(() => {
    if (props.active && workspace.unreadCompletedBySession[props.session.id]) {
      setWorkspace("unreadCompletedBySession", props.session.id, false);
    }
  });

  createEffect((prevActive) => {
    const active = props.active;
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

  const delegatedAgent = createMemo(() => resolveSessionDelegatedAgent(props.session.id));
  const agentVisual = createMemo(() => resolveSubagentVisual(delegatedAgent() || "subagent"));

  const displayTitle = createMemo(
    () =>
      resolveSubagentTitle(
        props.parentSessionID,
        props.session.id,
        props.session.title,
        props.parentTitle,
      ).label ||
      stripSubagentTitleSuffix(props.session.title) ||
      props.session.title ||
      t("leftNav.untitled"),
  );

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
      ref={rowRef}
      data-subagent-row={props.session.id}
      class={`group/subrow relative flex items-center justify-between gap-1 rounded-md px-2 py-1 cursor-pointer min-w-0 overflow-hidden transition-colors duration-120 ${
        quickReviewOpen()
          ? "bg-[var(--warn-surface)]/65 text-[var(--text-primary)] ring-1 ring-[var(--warn-border)]"
          : props.active
            ? "bg-[var(--bg-selected)] text-[var(--text-primary)] font-medium"
            : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)]/60 hover:text-[var(--text-primary)]"
      }`}
      onClick={() => props.onSelect()}
    >
      <div class="flex items-center gap-1.5 min-w-0 flex-1 mr-1 overflow-hidden">
        <Show
          when={badge() !== "approval"}
          fallback={
            <Show
              when={canQuickReview()}
              fallback={
                <span class="shrink-0 w-1.5 h-1.5 rounded-full bg-[var(--warn)] animate-pulse" />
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
                <span class="w-1.5 h-1.5 rounded-full bg-[var(--warn)] animate-pulse" />
              </button>
            </Show>
          }
        >
          <SubagentGlyph
            agent={delegatedAgent() || "subagent"}
            size={12}
            class={
              isBusy() || props.active
                ? `${agentVisual().textClass} opacity-90`
                : "text-[var(--text-faint)] opacity-80"
            }
          />
        </Show>

        <ComputerActivityMark sessionID={props.session.id} />
        <span
          class="truncate text-[12px] leading-snug min-w-0 flex-1"
          title={rowTooltip()}
        >
          {displayTitle()}
        </span>
      </div>

      <div
        class={`flex items-center gap-1 shrink-0 text-[11px] font-mono transition-opacity duration-120 ease-out ${
          isBusy() || canQuickReview()
            ? "group-hover/subrow:opacity-0 group-hover/subrow:invisible"
            : ""
        }`}
      >
        <Show
          when={!isBusy()}
          fallback={
            <span
              class="inline-flex items-center text-[var(--accent-primary)] shrink-0 select-none"
              title={
                badge() === "approval"
                  ? t("timeline.waitingApprovalBadge")
                  : t("common.working")
              }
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

      <Show when={isBusy() || canQuickReview()}>
        <div
          class="absolute right-1 top-1/2 -translate-y-1/2 flex items-center z-10 invisible opacity-0 pointer-events-none group-hover/subrow:visible group-hover/subrow:opacity-100 group-hover/subrow:pointer-events-auto transition-opacity duration-120 ease-out"
          onClick={(ev) => ev.stopPropagation()}
        >
          <div class="session-action-glass flex items-center gap-0.5 rounded-md px-1 py-0.5">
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
                class="inline-flex items-center gap-1 rounded px-1 py-0.5 text-[10.5px] font-medium text-[var(--warn-text)] hover:bg-[var(--warn-surface)] transition-colors cursor-pointer"
                title={t("leftNav.quickReviewTooltip")}
              >
                <ShieldAlert size={10} class="shrink-0" />
                <span>{t("leftNav.quickReviewShort")}</span>
              </button>
            </Show>
            <Show when={isBusy()}>
              <button
                type="button"
                disabled={stopping()}
                onClick={(ev) => void handleStop(ev)}
                class="inline-flex items-center gap-1 rounded px-1 py-0.5 text-[10.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--danger-text)] hover:bg-[var(--danger-surface)] transition-colors cursor-pointer disabled:opacity-50"
                title={t("leftNav.stopTooltip")}
              >
                <Show
                  when={!stopping()}
                  fallback={<Spinner class="w-2.5 h-2.5 text-[var(--danger-text)]" />}
                >
                  <Square size={8.5} class="shrink-0 fill-current" />
                </Show>
                <span>{t("leftNav.stopSession")}</span>
              </button>
            </Show>
          </div>
        </div>
      </Show>
    </div>
  );
}
