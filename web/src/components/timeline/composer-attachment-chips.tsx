// web/src/components/timeline/composer-attachment-chips.tsx
// Attachment, paste, active-command, context-mention chips, and autocomplete popover.
// Kept out of composer-subcomponents so the Work surface composer can reuse them
// without pulling in ModeSwitcher, which reads the surface extension back.
import { createEffect, For, Show } from "solid-js";
import {
  AlertCircle,
  AtSign,
  Check,
  Database,
  Globe,
  LoaderCircle,
  RefreshCw,
  Server,
  Slash,
  Sparkles,
  Terminal,
  X,
} from "lucide-solid";
import { FileIcon } from "../icons";
import { t } from "../../i18n";
import type { SkillSelection } from "../../services/api";
import { ComposerFileChips } from "./ComposerFileChips";
import { ComposerFolderChips } from "./ComposerFolderChips";
import { AppMentionAvatar } from "./AppMentionPill";
import { resolveSubagentVisual, SubagentAvatar } from "./SubagentAvatar";
import type {
  ActiveSlashCommandInfo,
  AutocompleteItem,
  CollapsedPasteItem,
  ContextMentionChipInfo,
  DroppedFolderItem,
  ImageItem,
} from "./composer-hooks";
import { openSettingsModal, type ComposerContextAttachment } from "../../store/workspace";
import { ComposerContextChips } from "./ComposerContextChips";
import { ComposerPasteChips } from "./ComposerPasteChips";

export function ComposerAutocompletePopover(props: {
  triggerMode: "file" | "command" | null;
  suggestions: AutocompleteItem[];
  selectedIndex: number;
  onSelectIndex: (idx: number) => void;
  onApply: (item: AutocompleteItem) => void;
}) {
  let listRef: HTMLDivElement | undefined;

  createEffect(() => {
    const idx = props.selectedIndex;
    if (!props.triggerMode || props.suggestions.length === 0) return;
    queueMicrotask(() => {
      const btn = listRef?.querySelector<HTMLButtonElement>(
        `[data-ac-index="${idx}"]`
      );
      btn?.scrollIntoView({ block: "nearest" });
    });
  });

  return (
    <Show when={props.triggerMode && props.suggestions.length > 0}>
      <div class="absolute bottom-full left-0 mb-2 w-full max-w-[32rem] rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 shadow-xl z-40">
        <div class="flex items-center justify-between gap-2 px-2.5 py-1 text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]">
          <span class="truncate">
            {props.triggerMode === "command"
              ? t("timeline.slashCommandsHeader")
              : t("timeline.mentionFileOrContextHeader")}
          </span>
          <Show when={props.triggerMode === "file"}>
            <button
              type="button"
              onMouseDown={(e) => e.preventDefault()}
              onClick={() => openSettingsModal("connections")}
              class="inline-flex shrink-0 items-center gap-1 rounded-md px-1.5 py-0.5 font-sans text-[10.5px] font-medium normal-case tracking-normal text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
            >
              <Server size={11} />
              <span>{t("timeline.mentionManageConnectionsBtn")}</span>
            </button>
          </Show>
        </div>
        <div ref={listRef} class="max-h-60 overflow-y-auto space-y-0.5">
          <For each={props.suggestions}>
            {(item, idx) => {
              const showGroupHeader = () => {
                if (props.triggerMode !== "file") return false;
                if (idx() === 0) return true;
                return props.suggestions[idx() - 1]?.type !== item.type;
              };
              const groupLabel = () => {
                switch (item.type) {
                  case "subagent":
                    return t("timeline.mentionGroupSubagents");
                  case "app":
                    return t("toolCard.appMeshMentionGroup");
                  case "profile":
                    return t("timeline.mentionGroupProfiles");
                  case "context":
                    return t("timeline.mentionGroupContext");
                  case "file":
                    return t("timeline.mentionGroupFiles");
                  default:
                    return "";
                }
              };
              const shortModel = () => {
                const raw = item.subagent?.model?.trim();
                if (!raw) return "";
                const slash = raw.indexOf("/");
                return slash >= 0 ? raw.slice(slash + 1) : raw;
              };
              return (
                <>
                  <Show when={showGroupHeader()}>
                    <div
                      class={`px-2.5 text-[10px] font-semibold uppercase tracking-wider text-[var(--text-faint)] ${
                        idx() === 0 ? "pt-0.5 pb-0.5" : "pt-2 pb-0.5 border-t border-[var(--border-subtle)] mt-1"
                      }`}
                    >
                      {groupLabel()}
                    </div>
                  </Show>
                  <button
                    type="button"
                    data-ac-index={idx()}
                    class={`w-full flex flex-col gap-0.5 rounded-lg px-2.5 py-1 text-left text-[13px] transition-colors cursor-pointer ${
                      idx() === props.selectedIndex
                        ? "bg-[var(--accent-surface)] text-[var(--accent-text)]"
                        : "text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                    }`}
                    onMouseEnter={() => props.onSelectIndex(idx())}
                    onClick={() => props.onApply(item)}
                  >
                    <span class="flex w-full items-center gap-2 min-w-0 font-mono">
                      {item.type === "subagent" ? (
                        <SubagentAvatar agent={item.subagent?.id || item.label} size="xs" />
                      ) : item.type === "app" ? (
                        <AppMentionAvatar
                          appId={item.app?.id || item.label.replace(/^@app:/i, "")}
                          name={item.app?.name}
                          iconUrl={item.app?.iconUrl}
                          iconBg={item.app?.iconBg}
                          iconGlyph={item.app?.iconGlyph}
                          size={16}
                        />
                      ) : item.type === "profile" ? (
                        item.profile?.kind === "ssh" ? (
                          <Terminal size={12} class="text-[var(--accent-primary)] shrink-0" />
                        ) : item.profile?.kind === "http_api" ? (
                          <Globe size={12} class="text-[var(--accent-primary)] shrink-0" />
                        ) : (
                          <Database size={12} class="text-[var(--accent-primary)] shrink-0" />
                        )
                      ) : item.source === "skill" ? (
                        <Sparkles size={12} class="text-[var(--accent-primary)] shrink-0" />
                      ) : item.type === "command" ? (
                        <Terminal size={12} class="text-[var(--accent-primary)] shrink-0" />
                      ) : item.type === "context" ? (
                        <AtSign size={12} class="text-[var(--accent-primary)] shrink-0" />
                      ) : item.type === "file" ? (
                        <FileIcon
                          node={{
                            path: item.label,
                            type: item.label.endsWith("/") ? "directory" : "file",
                          }}
                          class="w-3.5 h-3.5 shrink-0"
                        />
                      ) : null}
                      <Show
                        when={item.type === "app" && item.app}
                        fallback={
                          <span class="truncate">
                            {item.type === "context" ? item.label.replace(/^@/, "") : item.label}
                          </span>
                        }
                      >
                        <span class="truncate font-sans font-medium">{item.app!.name}</span>
                        <span class="shrink-0 font-mono text-[11px] text-[var(--text-faint)]">
                          {item.label}
                        </span>
                      </Show>
                      <Show when={item.hints && item.hints.length > 0}>
                        <span class="shrink-0 font-sans text-[11px] text-[var(--text-faint)]">
                          {item.hints!.join(" ")}
                        </span>
                      </Show>
                      <Show when={item.type === "app" && item.app}>
                        <span class="ml-auto flex shrink-0 items-center gap-1 font-sans">
                          <Show when={item.app!.delegateEnabled}>
                            <span class="rounded bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)]">
                              {t("toolCard.appMeshDelegateReady")}
                            </span>
                          </Show>
                          <Show when={(item.app!.capabilityCount ?? 0) > 0}>
                            <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-secondary)]">
                              {t("toolCard.appMeshCapabilityCount", { count: item.app!.capabilityCount! })}
                            </span>
                          </Show>
                          <Show when={item.app!.requiresAccount && (item.app!.accountCount ?? 0) === 0}>
                            <span class="rounded bg-amber-500/12 px-1.5 py-0.5 text-[10px] font-medium text-amber-600 dark:text-amber-400">
                              {t("toolCard.appMeshMentionUnboundAccount")}
                            </span>
                          </Show>
                          <Show when={item.app!.requiresAccount && (item.app!.accountCount ?? 0) > 1}>
                            <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-faint)]">
                              {t("toolCard.appMeshMentionAccountCount", { count: item.app!.accountCount! })}
                            </span>
                          </Show>
                        </span>
                      </Show>
                      <Show when={item.type === "profile" && item.profile}>
                        <span class="ml-auto flex shrink-0 items-center gap-1 font-sans">
                          <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] uppercase text-[var(--text-secondary)]">
                            {item.profile!.isGoPanel ? "gopanel" : item.profile!.kind}
                          </span>
                          <Show when={item.profile!.readOnly}>
                            <span class="rounded bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--ok-text)]">
                              RO
                            </span>
                          </Show>
                        </span>
                      </Show>
                      <Show when={item.type === "subagent" && item.subagent}>
                        <span class="ml-auto flex shrink-0 items-center gap-1 font-sans">
                          <Show when={item.subagent?.readOnly}>
                            <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10px] font-medium text-[var(--text-faint)]">
                              {t("models.subagentsReadOnlyLabel")}
                            </span>
                          </Show>
                          <Show when={shortModel()}>
                            <span class="max-w-[140px] truncate rounded bg-[var(--violet-surface)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--violet-text)]">
                              {shortModel()}
                            </span>
                          </Show>
                        </span>
                      </Show>
                      <Show when={item.source}>
                        <span class="ml-auto shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-sans text-[10px] font-medium uppercase tracking-wider text-[var(--text-faint)]">
                          {item.source === "skill"
                            ? t("skills.groupSkills")
                            : item.source === "mcp"
                            ? t("skills.groupMcp")
                            : t("skills.groupCommands")}
                        </span>
                      </Show>
                    </span>
                    <Show when={item.detail}>
                      <span class="w-full truncate font-sans text-[11px] leading-tight text-[var(--text-muted)]">
                        {item.detail}
                      </span>
                    </Show>
                  </button>
                </>
              );
            }}
          </For>
        </div>
      </div>
    </Show>
  );
}

export function ComposerAttachmentChips(props: {
  images: ImageItem[];
  folders?: DroppedFolderItem[];
  activeDirectory?: string;
  onRemoveFolder?: (id: string) => void;
  onAddFolderToWorkspace?: (folder: DroppedFolderItem) => void;
  isAddingFolder?: (folderPath: string) => boolean;
  pastes: CollapsedPasteItem[];
  contexts?: ComposerContextAttachment[];
  onRemoveContext?: (id: string) => void;
  onRemoveContextItem?: (attachmentId: string, itemIndex: number) => void;
  activeCommand?: ActiveSlashCommandInfo | null;
  onRemoveCommand?: () => void;
  contextMentions?: ContextMentionChipInfo[];
  onRemoveMention?: (token: string) => void;
  pendingCount?: number;
  notice?: string | null;
  onDismissNotice?: () => void;
  selectedSkill?: SkillSelection | null;
  skillNotice?: string | null;
  onDismissSkillNotice?: () => void;
  onRemoveSkill?: () => void;
  onInspectSkill?: (skill: SkillSelection) => void;
  selectedSubagent?: string | null;
  selectedSubagentMeta?: { readOnly?: boolean; model?: string } | null;
  onRemoveSubagent?: () => void;
  onOpenSubagents?: () => void;
  onRemoveImage: (id: string) => void;
  onUpdatePaste?: (id: string, content: string) => void;
  onRemovePaste: (id: string) => void;
}) {
  return (
    <>
      <Show when={props.notice}>
        <div class="mb-2 flex items-center justify-between gap-2 rounded-lg border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2.5 py-1.5 text-[12px] text-[var(--danger-text)]">
          <span class="inline-flex items-center gap-1.5 min-w-0">
            <AlertCircle size={13} class="shrink-0" />
            <span class="truncate">{props.notice}</span>
          </span>
          <Show when={props.onDismissNotice}>
            <button
              type="button"
              onClick={() => props.onDismissNotice?.()}
              class="shrink-0 opacity-75 hover:opacity-100 cursor-pointer"
            >
              <X size={12} />
            </button>
          </Show>
        </div>
      </Show>

      <Show when={props.skillNotice}>
        <div class="mb-2 flex items-center justify-between gap-2 rounded-lg border border-amber-500/30 bg-amber-500/10 px-2.5 py-1.5 text-[12px] text-amber-500">
          <span class="inline-flex items-center gap-1.5 min-w-0">
            <AlertCircle size={13} class="shrink-0" />
            <span class="truncate">{props.skillNotice}</span>
          </span>
          <Show when={props.onDismissSkillNotice}>
            <button
              type="button"
              onClick={() => props.onDismissSkillNotice?.()}
              class="shrink-0 opacity-75 hover:opacity-100 cursor-pointer"
            >
              <X size={12} />
            </button>
          </Show>
        </div>
      </Show>

      <Show
        when={
          Boolean(props.activeCommand) ||
          Boolean(props.selectedSubagent) ||
          Boolean(props.selectedSkill) ||
          (props.contextMentions?.length ?? 0) > 0 ||
          props.images.length > 0 ||
          (props.folders?.length ?? 0) > 0 ||
          props.pastes.length > 0 ||
          (props.contexts?.length ?? 0) > 0 ||
          (props.pendingCount ?? 0) > 0
        }
      >
        <div class="mb-2 flex flex-wrap items-center gap-1.5">
          <Show when={props.activeCommand}>
            {(cmd) => (
              <div
                class="inline-flex max-w-full items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] text-[var(--accent-text)]"
                title={cmd().description || `/${cmd().name}`}
              >
                <Terminal size={11} class="shrink-0 text-[var(--accent-primary)]" />
                <span class="shrink-0 font-mono font-semibold text-[var(--accent-primary)]">
                  /{cmd().name}
                </span>
                <Show
                  when={
                    cmd().hintSlots &&
                    cmd().hintSlots!.length > 0 &&
                    !(cmd().hasArgs && cmd().hintSlots!.length === 1 && cmd().hintSlots![0] === "<args>")
                  }
                >
                  <span class="inline-flex shrink-0 items-center gap-1 font-mono text-[10px]">
                    <For each={cmd().hintSlots!}>
                      {(slot, slotIdx) => {
                        const isActiveSlot = () =>
                          slotIdx() === cmd().activeArgIndex ||
                          (slotIdx() === cmd().hintSlots!.length - 1 &&
                            cmd().activeArgIndex >= cmd().hintSlots!.length);
                        const isFilledSlot = () => slotIdx() < cmd().activeArgIndex && !isActiveSlot();
                        return (
                          <span
                            class={`rounded px-1.5 py-0.5 transition-colors ${
                              isActiveSlot()
                                ? "border border-[var(--accent-border)] bg-[var(--bg-panel)] font-semibold text-[var(--accent-primary)]"
                                : isFilledSlot()
                                  ? "bg-[var(--bg-panel)]/50 text-[var(--text-faint)]"
                                  : "bg-[var(--bg-panel)]/65 text-[var(--text-muted)]"
                            }`}
                          >
                            {slot}
                          </span>
                        );
                      }}
                    </For>
                  </span>
                </Show>
                <Show when={cmd().description}>
                  <span class="max-w-[260px] truncate text-[11px] text-[var(--text-secondary)]">
                    · {cmd().description}
                  </span>
                </Show>
                <Show when={cmd().agent}>
                  <span class="shrink-0 rounded bg-[var(--bg-panel)]/75 px-1.5 py-0.5 font-mono text-[10px] font-medium text-[var(--text-muted)]">
                    {cmd().agent}
                  </span>
                </Show>
                <Show when={cmd().subtask}>
                  <span class="shrink-0 rounded bg-[var(--bg-panel)]/75 px-1.5 py-0.5 font-mono text-[10px] font-medium text-[var(--text-muted)]">
                    subtask
                  </span>
                </Show>
                <Show when={props.onRemoveCommand}>
                  <button
                    type="button"
                    onClick={() => props.onRemoveCommand?.()}
                    title={t("timeline.removeSlashCommand")}
                    class="shrink-0 text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
                  >
                    <X size={11} />
                  </button>
                </Show>
              </div>
            )}
          </Show>
          <For each={props.contextMentions ?? []}>
            {(m) => (
              <div
                data-mention-kind={m.kind}
                data-mention-token={m.token}
                title={m.title || `${m.label} · ${m.summary}`}
                class={`inline-flex max-w-full items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px] ${
                  m.status === "error"
                    ? "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]"
                    : m.status === "empty"
                      ? "border-amber-500/35 bg-amber-500/10 text-amber-600 dark:text-amber-400"
                      : m.kind === "app"
                        ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--accent-text)]"
                        : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-secondary)]"
                }`}
              >
                <Show
                  when={m.kind === "app"}
                  fallback={
                    <Show
                      when={m.kind === "profile"}
                      fallback={<Slash size={11} class="shrink-0 text-[var(--accent-primary)]" />}
                    >
                      <Database size={11} class="shrink-0 text-[var(--accent-primary)]" />
                    </Show>
                  }
                >
                  <AppMentionAvatar
                    appId={m.token.replace(/^@app:/i, "")}
                    name={m.label}
                    iconUrl={m.iconUrl}
                    iconBg={m.iconBg}
                    iconGlyph={m.iconGlyph}
                    size={14}
                  />
                </Show>
                <span
                  class={
                    m.kind === "app"
                      ? "truncate font-medium"
                      : "font-mono font-medium text-[var(--text-primary)]"
                  }
                >
                  {m.label}
                </span>
                <Show when={m.kind === "app" && m.label !== m.token}>
                  <span class="shrink-0 font-mono text-[10.5px] opacity-75">{m.token}</span>
                </Show>
                <span
                  class={`truncate text-[11px] ${
                    m.status === "error" || m.status === "empty"
                      ? "opacity-90"
                      : m.kind === "app"
                        ? "text-[var(--text-secondary)]"
                        : "text-[var(--text-muted)]"
                  }`}
                >
                  · {m.summary}
                </span>
                <Show when={m.status === "truncated"}>
                  <span class="rounded bg-amber-500/15 px-1 py-0.5 text-[11px] font-medium text-amber-500">
                    {t("timeline.mentionStatusTruncated")}
                  </span>
                </Show>
                <Show when={props.onRemoveMention}>
                  <button
                    type="button"
                    onClick={() => props.onRemoveMention?.(m.token)}
                    class="shrink-0 text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
                  >
                    <X size={11} />
                  </button>
                </Show>
              </div>
            )}
          </For>
          <Show when={props.selectedSubagent}>
            {(subagentID) => (
              <div
                class={`inline-flex items-center gap-1.5 rounded-lg border px-2 py-1 text-[11px] ${resolveSubagentVisual(subagentID()).badgeClass}`}
              >
                <button
                  type="button"
                  onClick={() => props.onOpenSubagents?.()}
                  title={t("timeline.delegatedSubagentChipTitle", { id: subagentID() })}
                  class="inline-flex items-center gap-1.5 font-mono font-medium hover:underline cursor-pointer"
                >
                  <SubagentAvatar agent={subagentID()} size="xs" />
                  <span>@{subagentID()}</span>
                </button>
                <Show when={props.selectedSubagentMeta?.readOnly}>
                  <span class="rounded bg-[var(--bg-panel)]/70 px-1 py-0.5 text-[10px] font-medium text-[var(--text-muted)]">
                    {t("models.subagentsReadOnlyLabel")}
                  </span>
                </Show>
                <button
                  type="button"
                  onClick={() => props.onRemoveSubagent?.()}
                  title={t("timeline.removeDelegatedSubagent")}
                  class="text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
                >
                  <X size={11} />
                </button>
              </div>
            )}
          </Show>
          <Show when={props.selectedSkill}>
            {(skill) => (
              <div class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] text-[var(--accent-text)]">
                <button
                  type="button"
                  onClick={() => props.onInspectSkill?.(skill())}
                  title={t("skills.selectedInComposer", { name: skill().name })}
                  class="inline-flex items-center gap-1.5 font-mono font-medium hover:underline cursor-pointer"
                >
                  <Sparkles size={11} class="shrink-0 text-[var(--accent-primary)]" />
                  <span>{t("skills.composerPillPrefix")}: {skill().name}</span>
                </button>
                <button
                  type="button"
                  onClick={() => props.onRemoveSkill?.()}
                  title={t("skills.removeFromComposer")}
                  class="text-[var(--text-muted)] hover:text-[var(--danger-text)] cursor-pointer"
                >
                  <X size={11} />
                </button>
              </div>
            )}
          </Show>
          <ComposerFileChips items={props.images} onRemove={props.onRemoveImage} />
          <Show when={(props.folders?.length ?? 0) > 0 && props.onRemoveFolder}>
            <ComposerFolderChips
              folders={props.folders ?? []}
              activeDirectory={props.activeDirectory}
              onRemove={(id) => props.onRemoveFolder?.(id)}
              onAddToWorkspace={props.onAddFolderToWorkspace}
              isAdding={props.isAddingFolder}
            />
          </Show>

          <Show when={(props.pendingCount ?? 0) > 0}>
            <div class="inline-flex items-center gap-1.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1 text-[11px] text-[var(--text-muted)]">
              <LoaderCircle size={12} class="animate-spin text-[var(--accent-primary)]" />
              <span>{t("timeline.attachmentReading")}</span>
            </div>
          </Show>

          <Show when={props.pastes.length > 0}>
            <ComposerPasteChips
              pastes={props.pastes}
              onUpdatePaste={props.onUpdatePaste}
              onRemovePaste={props.onRemovePaste}
            />
          </Show>
          <Show when={(props.contexts?.length ?? 0) > 0 && props.onRemoveContext}>
            <ComposerContextChips
              contexts={props.contexts ?? []}
              onRemoveContext={(id) => props.onRemoveContext?.(id)}
              onRemoveContextItem={props.onRemoveContextItem}
            />
          </Show>
        </div>
      </Show>
    </>
  );
}

export function ComposerEnhancePreview(props: {
  state: { original: string; enhanced: string } | null;
  error: string | null;
  enhancing: boolean;
  onRegenerate: () => void;
  onAccept: () => void;
  onDiscard: () => void;
}) {
  return (
    <>
      <Show when={props.state}>
        {(state) => (
          <div class="mt-2 rounded-xl border border-[var(--accent-border)] bg-[var(--accent-surface)]/35 px-2.5 py-2">
            <div class="flex items-center gap-1.5">
              <Sparkles size={12} class="text-[var(--accent-primary)]" />
              <span class="text-[11px] font-semibold text-[var(--text-primary)]">
                {t("timeline.enhancedPromptTitle")}
              </span>
              <div class="ml-auto flex items-center gap-1">
                <button
                  type="button"
                  class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-0.5 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer disabled:opacity-40"
                  disabled={props.enhancing}
                  onClick={props.onRegenerate}
                >
                  <RefreshCw size={10} class={props.enhancing ? "animate-spin" : ""} />
                  {t("timeline.enhanceRegenerate")}
                </button>
                <button
                  type="button"
                  class="inline-flex items-center gap-1 rounded-md bg-[var(--accent-primary)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--accent-foreground)] hover:opacity-90 cursor-pointer"
                  onClick={props.onAccept}
                >
                  <Check size={10} />
                  {t("timeline.enhanceAccept")}
                </button>
                <button
                  type="button"
                  class="inline-flex h-5 w-5 items-center justify-center rounded-md text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                  title={t("timeline.enhanceDiscard")}
                  onClick={props.onDiscard}
                >
                  <X size={11} />
                </button>
              </div>
            </div>
            <div class="mt-1.5 max-h-40 overflow-y-auto whitespace-pre-wrap text-[12px] leading-relaxed text-[var(--text-secondary)] selectable-text">
              {state().enhanced}
            </div>
          </div>
        )}
      </Show>
      <Show when={props.error}>
        <p class="mt-1.5 text-[11px] text-[var(--danger-text)]">{props.error}</p>
      </Show>
    </>
  );
}
