// web/src/components/timeline/tool-card-headers.tsx
import { createMemo, For, Show } from "solid-js";
import { isSessionBusy } from "../../store/workspace";
import { t } from "../../i18n";
import { FileIcon, Icon, TextShimmer } from "../icons";
import {
  extractDescription,
  getDirectory,
  getFilename,
  type ToolPart,
} from "./tool-card-helpers";
import { classifyInternalArtifactPath } from "./read-tool-display";

export function SkillReadRow(props: { part: ToolPart }) {
  const status = () => props.part.state.status;
  const skillName = createMemo(() => extractDescription(props.part));
  const interrupted = () =>
    (status() === "pending" || status() === "running") && !isSessionBusy(props.part.sessionID);
  const label = () => {
    if (interrupted()) return t("toolCard.skillReadInterrupted");
    switch (status()) {
      case "pending": return t("toolCard.skillReadPending");
      case "running": return t("toolCard.skillReading");
      case "error": return t("toolCard.skillReadFailed");
      case "completed": return skillName() ? t("toolCard.skillRead") : t("toolCard.skillListRead");
    }
  };
  const summary = () => (skillName() ? `${label()} · ${skillName()}` : label());
  const warning = () => status() === "error" || interrupted();

  return (
    <div class="flex items-center gap-2 min-w-0 py-1 text-[13px] text-[var(--text-muted)]">
      <Icon name={warning() ? "warning" : "brain"} size="small" class="shrink-0" />
      <span class="truncate" title={summary()}>{summary()}</span>
    </div>
  );
}

export function FileTargetHeader(props: {
  action: string;
  file: string;
  lineRange?: string;
  isRunning: boolean;
  emphasize?: boolean;
  warning?: boolean;
  allowInternalArtifact?: boolean;
  extraFiles?: string[];
  argPills?: string[];
  onOpenFile: () => void;
}) {
  const internalArtifact = createMemo(() =>
    props.allowInternalArtifact ? classifyInternalArtifactPath(props.file) : null
  );
  const dir = () => getDirectory(props.file);
  const extraCount = () => props.extraFiles?.length ?? 0;
  const extraBadge = () =>
    extraCount() === 1
      ? t("toolCard.moreFileBadge")
      : t("toolCard.moreFilesBadge", { count: extraCount() });

  const actionClass = () =>
    `text-[13px] transition-colors shrink-0 ${
      props.warning
        ? "text-[var(--warn-text)]/90 group-hover/tool:text-[var(--warn-text)]"
        : props.emphasize
          ? "text-[var(--text-secondary)] group-hover/tool:text-[var(--text-primary)]"
          : "text-[var(--text-muted)] group-hover/tool:text-[var(--text-secondary)]"
    }`;

  return (
    <Show
      when={internalArtifact()}
      fallback={
        <div class="flex items-center gap-1.5 min-w-0 flex-1">
          <span class={actionClass()}>
            <TextShimmer text={props.action} active={props.isRunning} />
          </span>
          <FileIcon
            node={{ path: props.file, type: "file" }}
            class={`w-3.5 h-3.5 shrink-0 transition-opacity ${
              props.emphasize || props.isRunning ? "opacity-95" : "opacity-75 group-hover/tool:opacity-100"
            }`}
          />
          <span class="flex items-baseline gap-1.5 min-w-0 overflow-hidden">
            <span class="inline-flex items-baseline min-w-0 shrink-0 max-w-full">
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  props.onOpenFile();
                }}
                class={`font-mono text-[13px] hover:text-[var(--accent-primary)] hover:underline truncate min-w-0 cursor-pointer transition-colors ${
                  props.warning
                    ? "text-[var(--warn-text)]/90 group-hover/tool:text-[var(--warn-text)]"
                    : props.emphasize
                      ? "font-medium text-[var(--text-primary)]/90 group-hover/tool:text-[var(--text-primary)]"
                      : props.isRunning
                        ? "font-medium text-[var(--text-secondary)]"
                        : "text-[var(--text-muted)] group-hover/tool:text-[var(--text-secondary)]"
                }`}
                title={props.file}
              >
                {getFilename(props.file)}
              </button>
              <Show when={props.lineRange}>
                {(range) => (
                  <span class="font-mono text-[12px] text-[var(--text-faint)] shrink-0">
                    :{range()}
                  </span>
                )}
              </Show>
            </span>
            <Show when={dir()}>
              <span
                class="hidden md:inline min-w-0 shrink truncate font-mono text-[12px] text-[var(--text-faint)]"
                title={props.file}
              >
                {dir()}/
              </span>
            </Show>
          </span>
          <Show when={extraCount() > 0}>
            <span
              class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] font-medium text-[var(--text-muted)] shrink-0"
              title={props.extraFiles?.join("\n")}
            >
              {extraBadge()}
            </span>
          </Show>
          <For each={props.argPills ?? []}>
            {(pill) => (
              <span class="hidden sm:inline-block font-mono text-[12px] text-[var(--text-faint)] truncate max-w-[200px]">
                {pill}
              </span>
            )}
          </For>
        </div>
      }
    >
      {(art) => (
        <div
          class="flex items-center gap-1.5 min-w-0 flex-1"
          data-internal-artifact-header={art().kind}
        >
          <span class={actionClass()}>
            <TextShimmer text={art().action} active={props.isRunning} />
          </span>
          <span class="inline-flex items-baseline min-w-0 truncate">
            <span class="font-mono text-[12px] text-[var(--text-secondary)] truncate">
              {art().label}
            </span>
            <Show when={props.lineRange}>
              {(range) => (
                <span class="font-mono text-[12px] text-[var(--text-faint)] shrink-0">
                  :{range()}
                </span>
              )}
            </Show>
          </span>
        </div>
      )}
    </Show>
  );
}
