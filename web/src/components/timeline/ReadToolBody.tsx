// web/src/components/timeline/ReadToolBody.tsx
import { createMemo, For, Show } from "solid-js";
import type { ToolPart, ToolState } from "../../services/sse-types";
import {
  getFullToolOutput,
  openAttachmentContextMenu,
  openFileInInspector,
  openImagePreview,
} from "../../store/workspace";
import { t } from "../../i18n";
import { FileIcon, Icon } from "../icons";
import { MediaAttachmentPlayer } from "./MediaAttachmentPlayer";
import { processCarriageReturns } from "./terminal-output-text";
import ToolOutputView, { ToolErrorBlock } from "./ToolOutputView";
import { resolveToolRichView } from "./rich-view-spec";
import {
  classifyInternalArtifactPath,
  extractReadExtraParams,
  parseReadOutputStats,
} from "./read-tool-display";

export interface ToolMediaAttachmentItem {
  url: string;
  mime: string;
  filename?: string;
}

export function ToolMediaAttachmentsStrip(props: {
  attachments: ToolMediaAttachmentItem[];
  fallbackAlt: string;
}) {
  const liveAttachments = createMemo(() =>
    props.attachments.filter((att) => Boolean(att.url))
  );
  return (
    <Show when={liveAttachments().length > 0}>
      <div class="flex flex-wrap gap-2">
        <For each={liveAttachments()}>
          {(att) =>
            att.mime.startsWith("video/") || att.mime.startsWith("audio/") ? (
              <MediaAttachmentPlayer
                part={{
                  url: att.url,
                  mime: att.mime,
                  filename: att.filename || props.fallbackAlt,
                }}
                compact
              />
            ) : (
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  openImagePreview({
                    src: att.url,
                    alt: att.filename || props.fallbackAlt,
                    filename: att.filename,
                  });
                }}
                onContextMenu={(e) =>
                  openAttachmentContextMenu(e, {
                    kind: "image",
                    src: att.url,
                    filename: att.filename,
                    mime: att.mime,
                    onPreview: () =>
                      openImagePreview({
                        src: att.url,
                        alt: att.filename || props.fallbackAlt,
                        filename: att.filename,
                      }),
                  })
                }
                class="overflow-hidden rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] hover:border-[var(--accent-border)] transition-colors cursor-zoom-in"
              >
                <img
                  src={att.url}
                  alt={att.filename || props.fallbackAlt}
                  loading="lazy"
                  decoding="async"
                  class="max-h-56 w-auto object-contain block"
                />
              </button>
            )
          }
        </For>
      </div>
    </Show>
  );
}

/**
 * Dedicated expanded body for file/artifact `read` tools: replaces noisy raw
 * JSON parameter dumps and stats-only output boxes with a compact metadata
 * strip, optional extra options, media previews, and actual file content.
 */
export default function ReadToolBody(props: {
  part: ToolPart;
  targetFile: string;
  lineRange?: string;
  attachments: ToolMediaAttachmentItem[];
  truncateOutput: (text: string) => string;
}) {
  const artifact = createMemo(() => classifyInternalArtifactPath(props.targetFile));
  const completedOutput = createMemo(() => {
    if (props.part.state.status !== "completed") return "";
    const raw =
      getFullToolOutput(props.part.id) ??
      (props.part.state as Extract<ToolState, { status: "completed" }>).output;
    return processCarriageReturns(props.truncateOutput(raw || ""));
  });
  const outputStats = createMemo(() => parseReadOutputStats(completedOutput()));
  const hasContentOutput = createMemo(
    () => Boolean(completedOutput().trim()) && !outputStats()
  );
  const extraParams = createMemo(() =>
    extractReadExtraParams(props.part.state.input, props.targetFile, Boolean(props.lineRange))
  );
  const hasExtraParams = () => Object.keys(extraParams()).length > 0;
  const showSummaryOnlyHint = () =>
    props.part.state.status === "completed" &&
    Boolean(outputStats()) &&
    props.attachments.length === 0;

  return (
    <div
      class="p-3 flex flex-col gap-2 text-[12px]"
      data-read-tool-body={artifact()?.kind ?? "file"}
    >
      <div class="flex flex-wrap items-center justify-between gap-2 min-w-0">
        <div class="flex flex-wrap items-center gap-1.5 min-w-0">
          <Show
            when={artifact()}
            fallback={
              <button
                type="button"
                onClick={(e) => {
                  e.stopPropagation();
                  openFileInInspector(props.targetFile);
                }}
                title={t("toolCard.openFile")}
                class="inline-flex items-center gap-1.5 min-w-0 max-w-full rounded bg-[var(--bg-inset)] px-2 py-0.5 font-mono text-[11px] text-[var(--text-secondary)] hover:text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] transition-colors cursor-pointer text-left"
              >
                <FileIcon node={{ path: props.targetFile, type: "file" }} class="w-3.5 h-3.5 shrink-0" />
                <span class="break-all">{props.targetFile}</span>
              </button>
            }
          >
            {(art) => (
              <span class="inline-flex items-center gap-1.5 rounded bg-[var(--bg-inset)] px-2 py-0.5 text-[11px] text-[var(--text-muted)]">
                <Icon name="glasses" size="small" class="shrink-0 text-[var(--text-faint)]" />
                <span>{art().action}</span>
                <span class="font-mono text-[var(--text-secondary)]">{art().label}</span>
              </span>
            )}
          </Show>

          <Show when={props.lineRange}>
            {(range) => (
              <span class="inline-flex items-center rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)] tabular-nums">
                L{range()}
              </span>
            )}
          </Show>

          <Show when={outputStats()}>
            {(stats) => (
              <span
                data-read-stats-pill="true"
                class="inline-flex items-center rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)] tabular-nums"
              >
                {stats().formatted}
              </span>
            )}
          </Show>
        </div>
      </div>

      <Show when={hasExtraParams()}>
        <div class="min-w-0">
          <div class="text-[11px] font-medium text-[var(--text-muted)] mb-1">
            {t("toolCard.arguments")}
          </div>
          <pre class="text-[12px] font-mono bg-[var(--bg-code)] border border-[var(--border-subtle)] p-2.5 rounded-lg overflow-auto max-h-40 text-[var(--text-secondary)] whitespace-pre-wrap break-all selectable-text">
            {JSON.stringify(extraParams(), null, 2)}
          </pre>
        </div>
      </Show>

      <ToolMediaAttachmentsStrip
        attachments={props.attachments}
        fallbackAlt={props.part.tool}
      />

      <Show when={hasContentOutput()}>
        <div class="min-w-0">
          <Show when={hasExtraParams()}>
            <div class="text-[11px] font-medium text-[var(--text-muted)] mb-1">
              {t("toolCard.output")}
            </div>
          </Show>
          <ToolOutputView
            richView={resolveToolRichView(props.part)}
            text={completedOutput()}
          />
        </div>
      </Show>

      <Show when={showSummaryOnlyHint()}>
        <div class="text-[11px] text-[var(--text-faint)]">
          {t("toolCard.readSummaryOnlyHint")}
        </div>
      </Show>

      <Show when={props.part.state.status === "error"}>
        <ToolErrorBlock
          error={(props.part.state as Extract<ToolState, { status: "error" }>).error}
        />
      </Show>
    </div>
  );
}

/** Kilo `Loaded` context files sub-rows rendered beneath an expanded `read` ToolCard. */
export function LoadedContextFilesDrawer(props: {
  files: string[];
  open: boolean;
  expanded: boolean;
}) {
  return (
    <div
      data-tool-card-loaded-body
      class="hoxi-drawer-grid"
      data-open={props.open ? "true" : "false"}
      aria-hidden={!props.expanded}
      inert={!props.expanded}
    >
      <div class="min-h-0 overflow-hidden">
        <div class="mt-1 pl-3 space-y-0.5">
          <For each={props.files}>
            {(filePath) => (
              <button
                type="button"
                onClick={() => openFileInInspector(filePath)}
                class="flex items-center gap-1.5 text-[12px] text-[var(--text-muted)] hover:text-[var(--text-primary)] transition-colors cursor-pointer py-0.5"
              >
                <Icon name="enter" size="small" class="text-[var(--text-faint)]" />
                <span>{t("toolCard.loaded")}</span>
                <FileIcon node={{ path: filePath, type: "file" }} class="w-3.5 h-3.5 shrink-0" />
                <span class="font-mono text-[12px] hover:underline truncate max-w-[360px]">
                  {filePath}
                </span>
              </button>
            )}
          </For>
        </div>
      </div>
    </div>
  );
}
