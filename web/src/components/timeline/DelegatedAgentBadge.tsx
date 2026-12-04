// web/src/components/timeline/DelegatedAgentBadge.tsx
// Unified `@agent` badge for delegated tasks, subagent tool calls, convoy rows,
// user turn bubbles, and subagent session headers.
import { Show } from "solid-js";
import { t } from "../../i18n";
import { normalizeAgentID } from "../../store/workspace";
import { resolveSubagentVisual, SubagentGlyph } from "./SubagentAvatar";

export interface DelegatedAgentBadgeProps {
  agent: string;
  model?: string;
  readOnly?: boolean;
  size?: "xs" | "sm";
  tone?: "auto" | "accent" | "violet" | "neutral";
  title?: string;
  class?: string;
}

export function DelegatedAgentBadge(props: DelegatedAgentBadgeProps) {
  const cleanAgent = () => normalizeAgentID(props.agent);

  const tooltip = () => {
    if (props.title) return props.title;
    const id = cleanAgent();
    if (!id) return "";
    const base = props.readOnly
      ? t("timeline.delegatedAgentTooltipReadOnly", { id })
      : t("timeline.delegatedAgentTooltip", { id });
    return props.model?.trim() ? `${base} · ${props.model.trim()}` : base;
  };

  const sizeClass = () =>
    props.size === "xs"
      ? "gap-1 px-1.5 py-0.5 text-[10.5px] leading-none"
      : "gap-1.5 px-2 py-0.5 text-[11px] leading-tight";

  const toneClass = () => {
    switch (props.tone) {
      case "neutral":
        return "border-[var(--border-subtle)] bg-[var(--bg-inset)] text-[var(--text-secondary)]";
      case "accent":
        return "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-text)]";
      case "violet":
        return "border-[var(--violet-border)] bg-[var(--violet-surface)] text-[var(--violet-text)]";
      case "auto":
      default:
        return resolveSubagentVisual(cleanAgent()).badgeClass;
    }
  };

  const iconSize = () => (props.size === "xs" ? 10 : 11);

  return (
    <Show when={cleanAgent()}>
      {(id) => (
        <span
          class={`inline-flex max-w-full shrink-0 items-center rounded-md border font-mono font-medium ${sizeClass()} ${toneClass()} ${props.class ?? ""}`}
          title={tooltip()}
        >
          <SubagentGlyph agent={id()} size={iconSize()} class="opacity-95" />
          <span class="truncate">@{id()}</span>
        </span>
      )}
    </Show>
  );
}
