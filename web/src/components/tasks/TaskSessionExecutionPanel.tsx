// web/src/components/tasks/TaskSessionExecutionPanel.tsx
import { createEffect, createMemo, createSignal, onCleanup, Show, untrack } from "solid-js";
import { AlertCircle, ExternalLink, LoaderCircle } from "lucide-solid";
import { t } from "../../i18n";
import {
  isSessionBusy,
  loadSessionMessagesOnly,
  summarizeTaskSessionExecution,
  workspace,
} from "../../store/workspace";
import MarkdownView from "../timeline/MarkdownView";
import SubagentInlineTimeline from "../timeline/SubagentInlineTimeline";

const EXECUTION_POLL_MS = 2000;

/**
 * Inline execution progress drawer for a session-backed task row in Tasks inspector.
 * Lazily hydrates the child session's transcript on mount and streams live steps
 * without switching `workspace.activeSessionID` away from the current conversation.
 */
export default function TaskSessionExecutionPanel(props: {
  sessionID: string;
  running: boolean;
  onOpenSession: () => void;
}) {
  const [loading, setLoading] = createSignal(false);
  const [loadSettled, setLoadSettled] = createSignal(false);
  const childAlive = createMemo(() => props.running || isSessionBusy(props.sessionID));
  const summary = createMemo(() =>
    summarizeTaskSessionExecution(workspace.messagesBySession[props.sessionID])
  );

  let unmounted = false;
  onCleanup(() => {
    unmounted = true;
  });

  let prevSessionID = "";
  let prevRunning = false;
  let requestSeq = 0;
  let pollInFlight = false;

  const fetchMessages = async (sid: string, showSpinner: boolean, fromPoll = false) => {
    if (fromPoll && pollInFlight) return;
    const seq = ++requestSeq;
    if (fromPoll) pollInFlight = true;
    if (showSpinner) setLoading(true);
    try {
      await loadSessionMessagesOnly(sid);
    } catch {
      /* ignore; fallback state remains visible until SSE or next poll updates */
    } finally {
      if (fromPoll) pollInFlight = false;
      if (!unmounted && seq === requestSeq && props.sessionID === sid) {
        setLoading(false);
        setLoadSettled(true);
      }
    }
  };

  createEffect(() => {
    const sid = props.sessionID;
    const alive = childAlive();

    const sessionChanged = prevSessionID !== sid;
    const transitionedToSettled = !sessionChanged && prevRunning && !alive;
    prevSessionID = sid;
    prevRunning = alive;
    if (sessionChanged) setLoadSettled(false);

    const existing = untrack(() => workspace.messagesBySession[sid]);
    if (existing === undefined || existing.length === 0 || transitionedToSettled) {
      void fetchMessages(sid, existing === undefined);
    } else {
      setLoading(false);
      setLoadSettled(true);
    }

    if (alive) {
      const timer = setInterval(() => {
        if (typeof document !== "undefined" && document.hidden) return;
        if ((workspace.messagesBySession[sid]?.length ?? 0) === 0) {
          void fetchMessages(sid, false, true);
        }
      }, EXECUTION_POLL_MS);
      onCleanup(() => clearInterval(timer));
    }
  });

  const hasContent = () =>
    summary().stepCount > 0 ||
    Boolean(summary().latestReply) ||
    Boolean(summary().errorMessage);

  return (
    <div
      data-task-execution-panel={props.sessionID}
      class="ml-5 mr-1 mt-1 mb-1.5 rounded-lg border border-[var(--border-subtle)]/70 bg-[var(--bg-inset)]/55 px-2 py-1.5 space-y-1.5"
    >
      <Show when={summary().stepCount > 0}>
        <div class="max-h-60 overflow-y-auto">
          <SubagentInlineTimeline
            childSessionID={props.sessionID}
            parentRunning={props.running}
            class="space-y-0.5"
            hideEmptyFallback
          />
        </div>
      </Show>

      <Show when={summary().errorMessage}>
        {(errMsg) => (
          <div class="flex items-start gap-1.5 rounded-md border border-[var(--danger-border)]/50 bg-[var(--danger-surface)]/60 px-2 py-1.5 text-[11px] text-[var(--danger-text)]">
            <AlertCircle size={12} class="mt-0.5 shrink-0" />
            <div class="min-w-0 flex-1">
              <div class="font-medium">{t("tasks.executionError")}</div>
              <div class="break-words whitespace-pre-wrap opacity-90">{errMsg()}</div>
            </div>
          </div>
        )}
      </Show>

      <Show when={summary().latestReply}>
        {(reply) => (
          <div class="rounded-md border border-[var(--border-subtle)]/70 bg-[var(--bg-panel)]/85 px-2.5 py-1.5">
            <div class="mb-1 text-[10.5px] font-medium text-[var(--text-muted)]">
              {t("tasks.executionReply")}
            </div>
            <div class="max-h-48 overflow-y-auto text-[11.5px] selectable-text">
              <MarkdownView content={reply()} readOnly />
            </div>
          </div>
        )}
      </Show>

      <Show when={!hasContent()}>
        <div class="flex items-center gap-1.5 px-1 py-1 text-[11.5px] text-[var(--text-muted)]">
          <Show when={loading() || (!summary().loaded && !loadSettled()) || childAlive()}>
            <LoaderCircle size={11.5} class="shrink-0 animate-spin text-[var(--accent-primary)]" />
          </Show>
          <span>
            {loading() || (!summary().loaded && !loadSettled())
              ? t("tasks.loadingExecution")
              : childAlive()
                ? summary().hasReasoning
                  ? t("tasks.executionThinking")
                  : t("tasks.executionWaiting")
                : t("tasks.executionEmpty")}
          </span>
        </div>
      </Show>

      <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)]/50 pt-1 text-[10.5px] text-[var(--text-muted)]">
        <span class="font-mono tabular-nums text-[var(--text-faint)]">
          <Show when={summary().stepCount > 0}>
            {t("timeline.stepsCompleted", { count: summary().stepCount })}
          </Show>
        </span>
        <button
          type="button"
          onClick={(ev) => {
            ev.stopPropagation();
            props.onOpenSession();
          }}
          class="inline-flex cursor-pointer items-center gap-1 rounded px-1.5 py-0.5 font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--accent-primary)] transition-colors"
        >
          <span>{t("tasks.openFullSession")}</span>
          <ExternalLink size={10.5} class="shrink-0" />
        </button>
      </div>
    </div>
  );
}
