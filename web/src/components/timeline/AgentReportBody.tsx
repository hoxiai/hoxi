// web/src/components/timeline/AgentReportBody.tsx
import { createMemo, Show } from "solid-js";
import type { ToolPart, ToolState } from "../../services/sse-types";
import { selectSession, workspace } from "../../store/workspace";
import { Icon } from "../icons";
import { t } from "../../i18n";
import { resolveAgentReportView } from "./agent-report-display";
import { processCarriageReturns } from "./terminal-output-text";
import ToolOutputView, { ToolErrorBlock } from "./ToolOutputView";

/**
 * Dedicated expanded body for `agent_report` async/system events:
 * renders a clean metadata strip (source badge, exit code, subagent jump link)
 * plus the sanitized event body without leaking internal `sender` JSON arguments.
 */
export default function AgentReportBody(props: { part: ToolPart }) {
  const view = createMemo(() => {
    const meta = props.part.state.status !== "pending" ? props.part.state.metadata : undefined;
    const childID =
      (typeof meta?.sessionId === "string" && meta.sessionId.trim()) ||
      (typeof meta?.sessionID === "string" && meta.sessionID.trim()) ||
      undefined;
    const subagentTitle = childID
      ? workspace.sessions.find((s) => s.id === childID)?.title
      : undefined;
    return resolveAgentReportView(props.part, { subagentTitle });
  });

  const hasHeaderMeta = () =>
    Boolean(view().sourceLabel || view().exitCode !== undefined || view().childSessionID);

  return (
    <div class="p-3 space-y-2 text-[12px]" data-agent-report-body={view().kind}>
      <Show when={hasHeaderMeta()}>
        <div class="flex flex-wrap items-center justify-between gap-2">
          <div class="flex flex-wrap items-center gap-1.5 min-w-0">
            <Show when={view().sourceLabel}>
              {(source) => (
                <span class="inline-flex items-center gap-1 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)]">
                  <span class="font-sans text-[var(--text-faint)]">{t("toolCard.systemMessageSource")}</span>
                  <span class="truncate max-w-[220px]">{source()}</span>
                </span>
              )}
            </Show>
            <Show when={view().exitCode !== undefined}>
              <span
                class={`inline-flex items-center rounded px-1.5 py-0.5 font-mono text-[11px] ${
                  view().exitCode !== 0
                    ? "bg-[var(--danger-surface)] text-[var(--danger-text)]"
                    : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                }`}
              >
                exit {view().exitCode}
              </span>
            </Show>
          </div>
          <Show when={view().childSessionID}>
            {(subId) => (
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  void selectSession(subId());
                }}
                class="inline-flex items-center gap-1 rounded-md px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] transition-colors cursor-pointer"
              >
                <Icon name="task" size="small" />
                <span>{t("timeline.openSubagent")}</span>
              </button>
            )}
          </Show>
        </div>
      </Show>

      <Show when={props.part.state.status === "error"}>
        <ToolErrorBlock error={(props.part.state as Extract<ToolState, { status: "error" }>).error} />
      </Show>

      <Show when={props.part.state.status !== "error" && view().body}>
        <ToolOutputView text={processCarriageReturns(view().body)} />
      </Show>
    </div>
  );
}
