// web/src/components/models/SubagentRosterCard.tsx
import type { JSX } from "solid-js";
import { Show } from "solid-js";
import {
  AtSign,
  Check,
  ChevronDown,
  ChevronUp,
  MessageSquarePlus,
  Pencil,
  Trash2,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  defaultBuiltinSubagentDescription,
  displaySubagentDescription,
  type ConnectedProviderGroup,
  type SubagentEntry,
  type updateSubagent,
} from "../../store/workspace";
import { HelpTip } from "../settings/setting-controls";
import { DelegatedAgentBadge } from "../timeline/DelegatedAgentBadge";
import { SubagentAvatar } from "../timeline/SubagentAvatar";
import ModelRolePicker from "./ModelRolePicker";

export interface SubagentRosterCardProps {
  entry: SubagentEntry;
  connectedGroups: ConnectedProviderGroup[];
  promptOpen: boolean;
  editing: boolean;
  editDesc: string;
  editPrompt: string;
  canDelegateInChat: boolean;
  saveIndicator: JSX.Element;
  onSaveEntry: (id: string, patch: Parameters<typeof updateSubagent>[1]) => void;
  onStartEdit: (entry: SubagentEntry) => void;
  onCancelEdit: () => void;
  onSaveEdit: (id: string) => void;
  onEditDescChange: (value: string) => void;
  onEditPromptChange: (value: string) => void;
  onDelete: (entry: SubagentEntry) => void;
  onTogglePrompt: (id: string) => void;
  onDelegateInChat: (entry: SubagentEntry) => void;
}

export function SubagentRosterCard(props: SubagentRosterCardProps) {
  const sourceBadge = () => {
    switch (props.entry.source) {
      case "builtin":
        return {
          label: t("models.subagentsBuiltinBadge"),
          cls: "bg-[var(--accent-surface)] text-[var(--accent-primary)]",
        };
      case "project":
        return {
          label: t("models.subagentsSourceProject"),
          cls: "bg-[var(--violet-surface)] text-[var(--violet-text)]",
        };
      default:
        return {
          label: t("models.subagentsSourceGlobal"),
          cls: "bg-[var(--bg-inset)] text-[var(--text-secondary)]",
        };
    }
  };

  const descriptionText = () => displaySubagentDescription(props.entry);

  return (
    <div class="rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)]/40 px-4 py-3 space-y-2.5">
      <div class="flex flex-wrap items-center justify-between gap-2">
        <div class="flex min-w-0 flex-wrap items-center gap-2">
          <SubagentAvatar agent={props.entry.id} size="lg" />
          <DelegatedAgentBadge agent={props.entry.id} readOnly={props.entry.readOnly} model={props.entry.model} size="sm" />
          <span class={`shrink-0 rounded-full px-1.5 py-0.5 text-[10px] font-medium ${sourceBadge().cls}`}>
            {sourceBadge().label}
          </span>
          <Show when={!props.entry.disabled}>
            <span
              class={`inline-flex shrink-0 items-center gap-1 rounded-full px-1.5 py-0.5 font-mono text-[10px] ${
                props.entry.hidden
                  ? "bg-[var(--bg-inset)] text-[var(--text-faint)]"
                  : "border border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-muted)]"
              }`}
              title={
                props.entry.hidden
                  ? t("models.subagentsHiddenHint")
                  : t("models.subagentsMentionVisibleBadge", { id: props.entry.id })
              }
            >
              <AtSign size={9.5} class="shrink-0" />
              <span>
                {props.entry.hidden
                  ? t("models.subagentsMentionHiddenBadge")
                  : t("models.subagentsMentionVisibleBadge", { id: props.entry.id })}
              </span>
            </span>
          </Show>
          <Show when={props.entry.readOnly}>
            <span class="shrink-0 rounded-full bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] text-[var(--text-muted)]">
              {t("models.subagentsReadOnlyLabel")}
            </span>
          </Show>
          <Show when={props.entry.disabled}>
            <span class="shrink-0 rounded-full bg-rose-500/10 px-1.5 py-0.5 text-[10px] text-rose-400">
              {t("models.subagentsDisabledLabel")}
            </span>
          </Show>
        </div>
        <div class="flex shrink-0 items-center gap-1.5">
          {props.saveIndicator}
          <Show when={!props.entry.disabled && props.canDelegateInChat}>
            <button
              type="button"
              onClick={() => props.onDelegateInChat(props.entry)}
              title={t("models.subagentsDelegateTooltip", { id: props.entry.id })}
              class="inline-flex items-center gap-1 rounded-lg border border-[var(--violet-border)] bg-[var(--violet-surface)] px-2 py-1 text-[11px] font-medium text-[var(--violet-text)] hover:opacity-90 transition-opacity cursor-pointer"
            >
              <MessageSquarePlus size={11.5} class="shrink-0" />
              <span>{t("models.subagentsDelegateAction")}</span>
            </button>
          </Show>
          <button
            type="button"
            onClick={() => props.onStartEdit(props.entry)}
            class="rounded-lg p-1.5 text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
            title={t("models.agentEditMode")}
          >
            <Pencil size={13} />
          </button>
          <Show when={!props.entry.builtin && props.entry.source === "global"}>
            <button
              type="button"
              onClick={() => props.onDelete(props.entry)}
              class="rounded-lg p-1.5 text-[var(--text-faint)] hover:bg-rose-500/10 hover:text-rose-400 cursor-pointer"
              title={t("models.subagentsDelete")}
            >
              <Trash2 size={13} />
            </button>
          </Show>
        </div>
      </div>

      <Show when={!props.editing && descriptionText()}>
        <p class="text-[12px] leading-snug text-[var(--text-muted)]">
          {descriptionText()}
        </p>
      </Show>

      <Show when={props.entry.source === "project"}>
        <div class="text-[11px] text-[var(--text-faint)]">
          {t("models.subagentsProjectReadOnlyNote")}
        </div>
      </Show>

      <div class="grid grid-cols-1 gap-3 sm:grid-cols-2">
        <div class="space-y-1">
          <span class="text-[11px] font-medium uppercase tracking-wider text-[var(--text-faint)]">
            {t("models.subagentsModelLabel")}
          </span>
          <ModelRolePicker
            value={props.entry.model}
            groups={props.connectedGroups}
            allowEmpty
            emptyLabel={t("models.subagentsFollowPrimary")}
            triggerClass="w-full"
            onChange={(value) => props.onSaveEntry(props.entry.id, { model: value || null })}
          />
          <Show when={props.entry.model.includes("/") && !props.connectedGroups.some((group) =>
            group.models.some((item) => item.fullKey === props.entry.model)
          )}>
            <p class="text-[11px] text-[var(--warn-text)] break-all">
              {t("models.subagentsModelUnavailable", { model: props.entry.model })}
            </p>
          </Show>
        </div>

        <div class="space-y-1">
          <div class="flex items-center gap-1.5">
            <span class="text-[11px] font-medium uppercase tracking-wider text-[var(--text-faint)]">
              {t("models.subagentsStepsLabel")}
            </span>
            <HelpTip text={t("models.subagentsStepsHint")} size={12} />
          </div>
          <div class="flex items-center gap-2">
            <input
              type="number"
              min={0}
              max={200}
              value={props.entry.steps || ""}
              placeholder={t("models.subagentsStepsUnlimited")}
              onChange={(event) => {
                const raw = Number(event.currentTarget.value);
                const steps = Number.isFinite(raw) && raw > 0 ? Math.min(200, Math.floor(raw)) : 0;
                props.onSaveEntry(props.entry.id, { steps: steps || null });
              }}
              class="w-32 rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
            />
          </div>
        </div>
      </div>

      <div class="flex flex-wrap items-center gap-3 border-t border-[var(--border-subtle)] pt-2">
        <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={props.entry.readOnly}
            onChange={(event) =>
              props.onSaveEntry(props.entry.id, { readOnly: event.currentTarget.checked })
            }
            class="rounded accent-[var(--accent-primary)] cursor-pointer"
          />
          <span>{t("models.subagentsReadOnlyLabel")}</span>
          <HelpTip text={t("models.subagentsReadOnlyHint")} size={12} />
        </label>

        <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={props.entry.hidden}
            onChange={(event) =>
              props.onSaveEntry(props.entry.id, { hidden: event.currentTarget.checked })
            }
            class="rounded accent-[var(--accent-primary)] cursor-pointer"
          />
          <span>{t("models.subagentsHiddenLabel")}</span>
        </label>

        <label class="inline-flex items-center gap-1.5 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
          <input
            type="checkbox"
            checked={props.entry.disabled}
            onChange={(event) =>
              props.onSaveEntry(props.entry.id, { disable: event.currentTarget.checked })
            }
            class="rounded accent-[var(--accent-primary)] cursor-pointer"
          />
          <span>{t("models.subagentsDisabledLabel")}</span>
        </label>

        <Show when={props.entry.prompt && !props.editing}>
          <button
            type="button"
            onClick={() => props.onTogglePrompt(props.entry.id)}
            class="ml-auto inline-flex items-center gap-1 text-[11px] font-medium text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer select-none"
          >
            <span>
              {props.promptOpen ? t("models.subagentsHidePrompt") : t("models.subagentsShowPrompt")}
            </span>
            <Show when={props.promptOpen} fallback={<ChevronDown size={11} />}>
              <ChevronUp size={11} />
            </Show>
          </button>
        </Show>
      </div>

      <Show when={props.editing}>
        <div class="space-y-2 border-t border-[var(--border-subtle)] pt-2">
          <input
            type="text"
            value={props.editDesc}
            placeholder={
              props.entry.builtin
                ? defaultBuiltinSubagentDescription(props.entry.id) || t("models.subagentsDescLabel")
                : t("models.subagentsDescLabel")
            }
            onInput={(event) => props.onEditDescChange(event.currentTarget.value)}
            class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
          />
          <textarea
            rows={5}
            value={props.editPrompt}
            placeholder={
              props.entry.builtin
                ? t("models.subagentsBuiltinPromptPlaceholder")
                : t("models.subagentsPromptLabel")
            }
            onInput={(event) => props.onEditPromptChange(event.currentTarget.value)}
            class="w-full rounded-xl border border-[var(--border-strong)] bg-[var(--bg-panel)] px-3 py-2 font-mono text-[11px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-primary)]"
          />
          <div class="flex items-center justify-end gap-2">
            <button
              type="button"
              onClick={() => props.onCancelEdit()}
              class="rounded-xl px-3 py-1 text-[12px] font-medium text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
            >
              {t("models.cancelEdit")}
            </button>
            <button
              type="button"
              onClick={() => props.onSaveEdit(props.entry.id)}
              class="inline-flex items-center gap-1 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 cursor-pointer"
            >
              <Check size={12} />
              {t("models.saveAgentChanges")}
            </button>
          </div>
        </div>
      </Show>

      <Show when={props.promptOpen && props.entry.prompt && !props.editing}>
        <pre class="max-h-48 overflow-y-auto rounded-xl bg-[var(--bg-inset)] p-2.5 font-mono text-[11px] whitespace-pre-wrap text-[var(--text-secondary)]">
          {props.entry.prompt}
        </pre>
      </Show>
    </div>
  );
}
