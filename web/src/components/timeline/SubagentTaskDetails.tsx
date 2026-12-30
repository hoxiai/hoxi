// web/src/components/timeline/SubagentTaskDetails.tsx
import { createMemo, Show } from "solid-js";
import { t } from "../../i18n";
import {
  copyAttachmentTextValue, extractChildSubagentSessionId, isSubtaskRowExpanded,
  sessionDockRequests, showAttachmentActionFeedback, toggleSubtaskRowExpanded,
} from "../../store/workspace";
import { Icon } from "../icons";
import MarkdownView, { stripInlineMarkdownFormatting } from "./MarkdownView";
import type { ToolPart } from "./tool-card-helpers";
import { resolveTaskModel } from "./tool-card-state";

// Keep protocol metadata out of the rendered Markdown and the copied report.
// Only peel off standalone trailers, not examples in the body of the report.
function extractTaskReport(part: ToolPart) {
  const state = part.state;
  const raw = state.status === "completed" ? state.output : state.status === "error" ? state.error : "";
  const wrapped = raw?.match(/<task_result>([\s\S]*?)<\/task_result>/);
  let text = (wrapped?.[1] ?? raw ?? "").trim();
  const footer = text.match(/(?:^|\n)\[subagent_id:\s*(sub_[\w-]+)\]$/);
  if (footer) text = text.slice(0, footer.index).trimEnd();
  const trailer = text.match(/(?:^|\n)<(subtask_receipt|executor_receipt)>\r?\n([\s\S]*?)\r?\n<\/\1>$/);
  if (trailer) text = text.slice(0, trailer.index).trimEnd();
  return { text, receipt: trailer?.[2].trim() ?? "", id: footer?.[1] };
}

function reportPreview(text: string) {
  const head = text.slice(0, 512)
    .replace(/^[ \t]*(?:```[^\n]*|~~~[^\n]*|#{1,6}\s+|[-*+>]\s+|\d+[.)]\s+)/gm, "")
    .replace(/\s+/g, " ");
  return stripInlineMarkdownFormatting(head) + (text.length > 512 ? "…" : "");
}

async function copyText(value: string) {
  const ok = await copyAttachmentTextValue(value);
  showAttachmentActionFeedback(ok ? t("common.copied") : t("timeline.copyTextFailed"), ok ? "ok" : "error");
}

const toggleClass = "flex min-w-0 items-center gap-1 py-0.5 text-left font-medium hover:text-[var(--text-primary)] cursor-pointer";
const actionClass = "inline-flex shrink-0 items-center gap-1 py-0.5 text-[11px] hover:text-[var(--text-primary)] cursor-pointer";
const railClass = "ml-1.5 mt-1 min-w-0 border-l-2 pl-3 [overflow-wrap:anywhere] selectable-text";

export default function SubagentTaskDetails(props: { part: ToolPart; running: boolean }) {
  const key = (section: string) => `subagent:${props.part.sessionID}:${props.part.id}:${section}`;
  const promptOpen = () => isSubtaskRowExpanded(key("prompt"));
  const failed = () => props.part.state.status === "error";
  const receiptOpen = () => isSubtaskRowExpanded(key("receipt"));
  const prompt = createMemo(() => {
    const value = props.part.state.input?.prompt;
    return typeof value === "string" ? value.trim() : "";
  });
  const report = createMemo(() => extractTaskReport(props.part));
  const longReport = createMemo(() => report().text.length > 1000 || report().text.split("\n", 16).length >= 16);
  // Short errors start open; a long log should not push the conversation off screen.
  const openByDefault = () => failed() && !longReport();
  const reportKey = () => key(openByDefault() ? "error-dismissed" : failed() ? "error" : "report");
  const reportOpen = () => openByDefault() !== isSubtaskRowExpanded(reportKey());
  const notice = createMemo(() => {
    if (props.running) return sessionDockRequests(extractChildSubagentSessionId(props.part)).waiting;
    const status = report().receipt.match(/^status: (\w+)\r?$/m)?.[1];
    if (status === "step_limit_reached") return t("toolCard.subagentStepLimit");
    if (status === "yielded_for_user_steer") return t("toolCard.subagentYielded");
    return "";
  });
  const routingLabel = () => {
    switch (props.part.state.metadata?.routing) {
      case "agent_config": return t("models.subagentsModelLabel");
      case "inherit_parent": return t("models.subagentsFollowPrimary");
      case "orchestrator_executor": return t("models.executorModelTitle");
      default: return t("models.subagentsExecutionModel");
    }
  };
  let reportToggle: HTMLButtonElement | undefined;

  return (
    <div class="mt-1 ml-3 min-w-0 space-y-1 pl-3 text-[12px] text-[var(--text-muted)]">
      <Show when={resolveTaskModel(props.part)}>
        {(model) => <div class="break-all">{routingLabel()} · <code>{model()}</code></div>}
      </Show>
      <Show when={prompt()}>
        <div>
          <button type="button" class={toggleClass} aria-expanded={promptOpen()}
            onClick={() => toggleSubtaskRowExpanded(key("prompt"))}>
            <Icon name={promptOpen() ? "chevron-down" : "chevron-right"} size="small" />
            {t("toolCard.subagentPrompt")}
          </button>
          <Show when={promptOpen()}>
            <pre class={`${railClass} whitespace-pre-wrap border-[var(--border-subtle)] text-[var(--text-secondary)]`}>{prompt()}</pre>
          </Show>
        </div>
      </Show>
      <Show when={notice()} fallback={props.running && <div class="italic text-[var(--text-faint)]">{t("toolCard.subagentAwaitingReport")}</div>}>
        <div class="font-medium text-[var(--warn-text)]">{notice()}</div>
      </Show>
      <Show when={report().text || report().receipt}>
        <div>
          <div class="@container flex min-w-0 flex-wrap items-center gap-x-2">
            <button ref={reportToggle} type="button" aria-expanded={reportOpen()}
              class={`${toggleClass} ${reportOpen() ? "flex-auto" : "flex-1"} ${failed() ? "text-[var(--danger-text)]" : ""}`}
              onClick={() => toggleSubtaskRowExpanded(reportKey())}>
              <Icon name={reportOpen() ? "chevron-down" : "chevron-right"} size="small" />
              <span class="shrink-0">{failed() ? t("toolCard.error") : t("toolCard.subagentReport")}</span>
              <Show when={!reportOpen()}>
                <span class="ml-1 truncate font-normal">{report().text ? reportPreview(report().text) : t("toolCard.subagentReceipt")}</span>
                <Show when={longReport()}>
                  <span class="ml-auto hidden shrink-0 text-[11px] @sm:inline">{t("toolCard.subagentFullReport")}</span>
                </Show>
              </Show>
            </button>
            <Show when={reportOpen()}>
              <Show when={report().id}>
                {(id) => <button type="button" class={actionClass} onClick={() => void copyText(id())}>{t("toolCard.subagentCopyID")}</button>}
              </Show>
              <button type="button" class={actionClass} onClick={() => void copyText(report().text || report().receipt)}>
                <Icon name="copy" size="small" />{t("common.copy")}
              </button>
            </Show>
          </div>
          <Show when={reportOpen()}>
            <div class={`${railClass} ${failed() ? "border-[var(--danger-border)]" : "border-[var(--border-subtle)]"}`}>
              <Show when={report().text}>
                <Show when={!failed()} fallback={<div class="whitespace-pre-wrap text-[var(--danger-text)]">{report().text}</div>}>
                  <MarkdownView content={report().text} density="compact" readOnly />
                </Show>
              </Show>
              <Show when={report().receipt}>
                <Show when={report().text}>
                  <button type="button" class={`${toggleClass} mt-1`} aria-expanded={receiptOpen()}
                    onClick={() => toggleSubtaskRowExpanded(key("receipt"))}>
                    <Icon name={receiptOpen() ? "chevron-down" : "chevron-right"} size="small" />
                    {t("toolCard.subagentReceipt")}
                  </button>
                </Show>
                <Show when={!report().text || receiptOpen()}>
                  <pre class="whitespace-pre-wrap">{report().receipt}</pre>
                </Show>
              </Show>
              <Show when={longReport()}>
                <button type="button" class={`${actionClass} mt-1`} onClick={() => {
                  toggleSubtaskRowExpanded(reportKey());
                  reportToggle?.focus({ preventScroll: true });
                  reportToggle?.scrollIntoView({ block: "nearest" });
                }}>{t("toolCard.subagentCollapseReport")}</button>
              </Show>
            </div>
          </Show>
        </div>
      </Show>
    </div>
  );
}
