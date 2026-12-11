// web/src/components/timeline/message-stream-parts.tsx
import { createEffect, createMemo, createSignal, For, Match, Show, Switch } from "solid-js";
import { AlertCircle, ExternalLink, Terminal } from "lucide-solid";
import ThoughtBox from "./ThoughtBox";
import ToolCard from "./ToolCard";
import MarkdownView from "./MarkdownView";
import MediaGalleryView from "./MediaGalleryView";
import StructuredRichView from "./StructuredRichView";
import { resolveSentSlashCommand } from "./composer-hooks";
import {
  expandInlineThinkingParts,
  extractVisibleAssistantText,
} from "./context-activity-parts";
import ContextActivityGroupComponent, {
  groupAssistantParts,
  hasLiveTailRenderedOutput,
  hasLiveTailWorkGroup,
  isContextToolPart as isContextTool,
  isExplorationPart,
  isTodoToolPart as isTodoTool,
  resolveMergedTurnParts,
  stabilizeTurnRenderItems,
  type TurnRenderItem,
} from "./ContextActivityGroupView";
import type { MessageInfo, MessagePart } from "../../services/sse-types";
import {
  defaultWorkspaceDir,
  downloadAttachmentTarget,
  isLoopbackMediaURL,
  openAttachmentContextMenu,
  openAttachmentInInspector,
  openImagePreview,
  openStagedMediaExternally,
  parseCollabPrompt,
  parseHoxiContextPrompt,
  resolveMediaPlaybackURL,
  savedFileToast,
  sessionDirectory,
  showAttachmentActionFeedback,
  workspace,
} from "../../store/workspace";
import { CollabPromptCard } from "./CollabPromptCard";
import { UserContextBlocks } from "./UserContextBlocks";
import { FileIcon, Icon } from "../icons";
import { t } from "../../i18n";
import { formatSimpleDateTime } from "../../i18n/format";
import { AssistantErrorCard, SessionRetryCard } from "./assistant-error-card";
import {
  ActionIconButton,
  extractCommand,
  extractDescription,
  extractTargetFile,
  formatToolDisplayName,
  getFilename,
  hasDistinctShellDescription,
  isShellTool,
  type ToolPart,
} from "./tool-card-helpers";
import { analyzeShellCommand } from "./shell-command-summary";
import ExecutionWaitingIndicator from "./ExecutionWaitingIndicator";
import StalledNotice from "./StalledNotice";
import { AssistantTurnFooter } from "./AssistantTurnFooter";

export {
  ActionIconButton,
  AssistantErrorCard,
  AssistantTurnFooter,
  groupAssistantParts,
  hasLiveTailRenderedOutput,
  hasLiveTailWorkGroup,
  isContextTool,
  isExplorationPart,
  isTodoTool,
  resolveMergedTurnParts,
  SessionRetryCard,
  stabilizeTurnRenderItems,
  type TurnRenderItem,
};

export function resolveActiveCycleStepLabel(
  cycleTurns: Array<{ info: MessageInfo; parts: MessagePart[] }>
): string | undefined {
  const runningTools: ToolPart[] = [];
  for (const turn of cycleTurns) {
    for (const part of turn.parts) {
      if (
        part.type === "tool" &&
        !isTodoTool(part) &&
        (part.state.status === "pending" || part.state.status === "running")
      ) {
        runningTools.push(part as ToolPart);
      }
    }
  }
  if (runningTools.length > 0) {
    const active = runningTools[runningTools.length - 1];
    const toolName = formatToolDisplayName(active.tool, active);
    const file = extractTargetFile(active);
    const cmd = extractCommand(active);
    const desc = extractDescription(active);
    const shellSummary = isShellTool(active.tool)
      ? hasDistinctShellDescription(desc, cmd)
        ? desc
        : analyzeShellCommand(cmd).summary
      : "";
    const detail = file ? getFilename(file) : shellSummary || (cmd ? `$ ${cmd}` : desc || "");
    const base = detail ? `${toolName} · ${detail}` : toolName;
    return runningTools.length > 1 ? `${base} (+${runningTools.length - 1})` : base;
  }
  const lastTurn = cycleTurns[cycleTurns.length - 1];
  if (lastTurn && !lastTurn.info.time?.completed) {
    const hasOpenReasoning = lastTurn.parts.some((p) => {
      if (p.type === "reasoning") return !p.time?.end;
      if (p.type === "text" && p.text && /^\s*</.test(p.text)) {
        return expandInlineThinkingParts([p]).some((ep) => ep.type === "reasoning" && !ep.time?.end);
      }
      return false;
    });
    if (hasOpenReasoning) return t("timeline.thinking");
  }
  return undefined;
}

export function basename(p: string): string {
  const parts = p.split("/").filter(Boolean);
  return parts.length ? parts[parts.length - 1] : "this project";
}

export function ContextActivityGroupView(props: {
  parts: MessagePart[];
  isLiveTail?: boolean;
  isActiveGroup?: boolean;
  startedAt?: number;
  revealKey?: string;
  defaultOpenReasoning?: boolean;
}) {
  return (
    <ContextActivityGroupComponent
      parts={props.parts}
      isLiveTail={props.isLiveTail}
      isActiveGroup={props.isActiveGroup}
      startedAt={props.startedAt}
      revealKey={props.revealKey}
      defaultOpenReasoning={props.defaultOpenReasoning}
      renderFallbackPart={(part, revealKey, defaultOpenReasoning) => (
        <PartView
          part={part}
          revealKey={revealKey}
          streaming={props.isLiveTail}
          defaultOpenReasoning={defaultOpenReasoning}
          inActivityGroup={true}
        />
      )}
    />
  );
}

export function TurnPromotedItemView(props: {
  item: Exclude<TurnRenderItem, { kind: "activity-group" }>;
  streaming?: boolean;
  defaultOpenReasoning?: boolean;
}) {
  return (
    <Switch>
      <Match when={props.item.kind === "single"}>
        <PartView
          part={(props.item as Extract<TurnRenderItem, { kind: "single" }>).part}
          streaming={props.streaming}
          defaultOpenReasoning={props.defaultOpenReasoning}
        />
      </Match>
      <Match when={props.item.kind === "media-gallery"}>
        <MediaGalleryView
          images={(props.item as Extract<TurnRenderItem, { kind: "media-gallery" }>).parts.map(
            (fp) => ({
              id: fp.id,
              src: fp.url,
              alt: fp.filename || "image",
              filename: fp.filename,
              downloadUrl: fp.url,
            })
          )}
        />
      </Match>
      <Match when={props.item.kind === "rich-view"}>
        <div data-part-id={(props.item as Extract<TurnRenderItem, { kind: "rich-view" }>).partID}>
          <StructuredRichView
            spec={(props.item as Extract<TurnRenderItem, { kind: "rich-view" }>).spec}
          />
        </div>
      </Match>
    </Switch>
  );
}

/** `streaming` marks the live tail of a busy session so its text paces and fades in softly. */
export function PartView(props: {
  part: MessagePart;
  revealKey?: string;
  streaming?: boolean;
  defaultOpenReasoning?: boolean;
  inActivityGroup?: boolean;
}) {
  const mayHaveInlineThinking = createMemo(() => {
    const raw = props.part;
    if (!raw || raw.type !== "text") return false;
    const text = raw.text ?? "";
    const firstNonWs = text.search(/\S/);
    return firstNonWs < 0 || text.charCodeAt(firstNonWs) === 60;
  });

  const expanded = createMemo<MessagePart[]>((prev) => {
    const raw = props.part;
    if (!raw) return prev && prev.length === 0 ? prev : [];
    if (!mayHaveInlineThinking()) {
      return prev && prev.length === 1 && prev[0] === raw ? prev : [raw];
    }
    const next = expandInlineThinkingParts([raw]);
    if (
      prev &&
      prev.length === next.length &&
      prev.every((item, idx) => item === next[idx])
    ) {
      return prev;
    }
    return next;
  });

  return (
    <div data-part-id={props.part?.id}>
      <For each={expanded()}>
        {(part, partIdx) => (
          <Switch>
            <Match when={part.type === "reasoning"}>
              <ThoughtBox
                part={part as Extract<MessagePart, { type: "reasoning" }>}
                revealKey={props.revealKey}
                defaultOpen={props.defaultOpenReasoning}
              />
            </Match>
            <Match when={part.type === "tool"}>
              <ToolCard part={part as Extract<MessagePart, { type: "tool" }>} />
            </Match>
            <Match when={part.type === "file"}>
              <AssistantFilePartView part={part as Extract<MessagePart, { type: "file" }>} />
            </Match>
            <Match when={part.type === "text"}>
              <div class={props.inActivityGroup ? "py-1 text-[13px] text-[var(--text-secondary)]" : undefined}>
                <MarkdownView
                  content={
                    mayHaveInlineThinking()
                      ? extractVisibleAssistantText((part as Extract<MessagePart, { type: "text" }>).text)
                      : (part as Extract<MessagePart, { type: "text" }>).text
                  }
                  density={props.inActivityGroup ? "compact" : "chat"}
                  streaming={Boolean(props.streaming) && partIdx() === expanded().length - 1}
                  blockScopeKey={part.messageID ? `${part.messageID}:${part.id}` : part.id}
                />
              </div>
            </Match>
          </Switch>
        )}
      </For>
    </div>
  );
}

export function isAudioFilePart(fp: { mime?: string; url?: string; filename?: string }): boolean {
  const m = (fp.mime || "").toLowerCase();
  return (
    m.startsWith("audio/") ||
    /^data:audio\//i.test(fp.url || "") ||
    /\.(mp3|wav|m4a|aac|ogg|oga|opus|flac)$/i.test(fp.filename || "")
  );
}

export function isVideoFilePart(fp: { mime?: string; url?: string; filename?: string }): boolean {
  const m = (fp.mime || "").toLowerCase();
  return (
    m.startsWith("video/") ||
    /^data:video\//i.test(fp.url || "") ||
    /\.(mp4|mov|webm|mkv|avi|m4v)$/i.test(fp.filename || "")
  );
}

export function MediaAttachmentPlayer(props: {
  part: Extract<MessagePart, { type: "file" }>;
  compact?: boolean;
}) {
  const audio = createMemo(() => isAudioFilePart(props.part));
  const video = createMemo(() => !audio() && isVideoFilePart(props.part));
  const mediaSrc = createMemo(() => resolveMediaPlaybackURL(props.part.url));
  const corsMode = createMemo(() => (isLoopbackMediaURL(mediaSrc()) ? "anonymous" : undefined));
  const [videoError, setVideoError] = createSignal(false);

  createEffect(() => {
    void mediaSrc();
    setVideoError(false);
  });

  return (
    <Switch>
      <Match when={audio()}>
        <div
          data-part-id={props.part.id}
          onContextMenu={(e) =>
            openAttachmentContextMenu(e, {
              kind: "audio",
              src: props.part.url,
              filename: props.part.filename,
              mime: props.part.mime,
            })
          }
          class={`my-1 flex flex-col gap-1.5 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-3 py-2 ${
            props.compact ? "w-[260px] max-w-full" : "w-[320px] max-w-full"
          }`}
        >
          <div class="flex items-center justify-between gap-2 text-[11px]">
            <span class="truncate font-mono text-[var(--text-secondary)]">
              {props.part.filename || "audio"}
            </span>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                void downloadAttachmentTarget({
                  kind: "audio",
                  src: props.part.url,
                  downloadUrl: mediaSrc(),
                  filename: props.part.filename || "audio",
                  mime: props.part.mime,
                }).then((ok) => {
                  if (!ok && savedFileToast()?.result.status !== "error") {
                    showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
                  }
                });
              }}
              class="shrink-0 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              title={t("timeline.downloadAudio")}
            >
              <Icon name="download" size="small" />
            </button>
          </div>
          <audio
            controls
            preload="metadata"
            crossOrigin={corsMode()}
            src={mediaSrc()}
            class="h-8 w-full"
          />
        </div>
      </Match>
      <Match when={video()}>
        <div
          data-part-id={props.part.id}
          onContextMenu={(e) =>
            openAttachmentContextMenu(e, {
              kind: "video",
              src: props.part.url,
              filename: props.part.filename,
              mime: props.part.mime,
            })
          }
          class={`my-1 overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] ${
            props.compact ? "max-w-[280px]" : "max-w-[460px]"
          }`}
        >
          <Show
            when={!videoError()}
            fallback={
              <div class="flex flex-col items-center justify-center gap-2 bg-[var(--bg-inset)] px-3 py-4 text-center">
                <AlertCircle size={16} class="text-amber-500" />
                <span class="text-[11px] leading-snug text-[var(--text-secondary)]">
                  {t("timeline.videoPlaybackFailed")}
                </span>
                <Show when={(props.part.url || "").startsWith("/api/hoxi/file/content?")}>
                  <button
                    type="button"
                    onClick={() => openStagedMediaExternally(props.part.url, "open")}
                    class="inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 cursor-pointer"
                  >
                    <ExternalLink size={11} />
                    <span>{t("inspector.files.openInDefaultApp")}</span>
                  </button>
                </Show>
              </div>
            }
          >
            <video
              controls
              preload="metadata"
              playsinline
              crossOrigin={corsMode()}
              src={mediaSrc()}
              onError={() => setVideoError(true)}
              class={`block w-full bg-black/85 object-contain ${
                props.compact ? "max-h-48" : "max-h-[340px]"
              }`}
            />
          </Show>
          <div class="flex items-center justify-between gap-2 px-2.5 py-1.5 text-[11px]">
            <span class="truncate font-mono text-[var(--text-secondary)]">
              {props.part.filename || "video"}
            </span>
            <button
              type="button"
              onClick={(e) => {
                e.stopPropagation();
                void downloadAttachmentTarget({
                  kind: "video",
                  src: props.part.url,
                  downloadUrl: mediaSrc(),
                  filename: props.part.filename || "video",
                  mime: props.part.mime,
                }).then((ok) => {
                  if (!ok && savedFileToast()?.result.status !== "error") {
                    showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
                  }
                });
              }}
              class="shrink-0 text-[var(--text-muted)] hover:text-[var(--text-primary)] cursor-pointer"
              title={t("timeline.downloadVideo")}
            >
              <Icon name="download" size="small" />
            </button>
          </div>
        </div>
      </Match>
    </Switch>
  );
}

function AssistantFilePartView(props: { part: Extract<MessagePart, { type: "file" }> }) {
  const isImg = createMemo(() => {
    const fp = props.part;
    return (
      (fp.mime || "").toLowerCase().startsWith("image/") ||
      /^data:image\//i.test(fp.url || "") ||
      /\.(png|jpe?g|webp|gif|bmp|tiff?|svg|heic|heif|avif)$/i.test(fp.filename || "")
    );
  });
  const isMedia = createMemo(
    () => !isImg() && (isAudioFilePart(props.part) || isVideoFilePart(props.part))
  );

  return (
    <Show
      when={isImg()}
      fallback={
        <Show
          when={isMedia()}
          fallback={
            <a
              href={props.part.url}
              target="_blank"
              rel="noreferrer"
              download={props.part.filename || "attachment"}
              onContextMenu={(e) =>
                openAttachmentContextMenu(e, {
                  kind: "file",
                  src: props.part.url,
                  filename: props.part.filename,
                  mime: props.part.mime,
                })
              }
              onClick={(e) => {
                if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                if (openAttachmentInInspector(props.part.url, props.part.filename)) {
                  e.preventDefault();
                }
              }}
              class="my-1 inline-flex max-w-[320px] items-center gap-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-3 py-2 text-[12px] text-[var(--text-primary)] hover:border-[var(--accent-border)] transition-colors"
            >
              <FileIcon node={{ path: props.part.filename || "file.bin", type: "file" }} class="h-4 w-4 shrink-0" />
              <span class="truncate font-mono">{props.part.filename || "attachment"}</span>
            </a>
          }
        >
          <MediaAttachmentPlayer part={props.part} />
        </Show>
      }
    >
      <div class="group/genimg relative my-1.5 inline-block max-w-full sm:max-w-[520px]">
        <button
          type="button"
          onClick={() =>
            openImagePreview({
              src: props.part.url,
              alt: props.part.filename || "generated-image",
              filename: props.part.filename,
            })
          }
          onContextMenu={(e) =>
            openAttachmentContextMenu(e, {
              kind: "image",
              src: props.part.url,
              filename: props.part.filename,
              mime: props.part.mime,
              onPreview: () =>
                openImagePreview({
                  src: props.part.url,
                  alt: props.part.filename || "generated-image",
                  filename: props.part.filename,
                }),
            })
          }
          title={t("timeline.previewImageTooltip")}
          class="block max-w-full overflow-hidden rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-inset)] cursor-zoom-in transition-colors hover:border-[var(--accent-border)]"
        >
          <img
            src={props.part.url}
            alt={props.part.filename || "generated-image"}
            loading="lazy"
            decoding="async"
            class="block max-h-[420px] max-w-full object-contain"
          />
        </button>
        <button
          type="button"
          onClick={(e) => {
            e.stopPropagation();
            void downloadAttachmentTarget({
              kind: "image",
              src: props.part.url,
              filename: props.part.filename || "generated.png",
              mime: props.part.mime,
            }).then((ok) => {
              if (!ok && savedFileToast()?.result.status !== "error") {
                showAttachmentActionFeedback(t("timeline.downloadFailed"), "error");
              }
            });
          }}
          title={t("timeline.downloadImage")}
          class="absolute right-2 bottom-2 inline-flex items-center gap-1 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)]/90 px-2 py-1 text-[11px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:border-[var(--accent-border)] opacity-0 group-hover/genimg:opacity-100 focus-visible:opacity-100 transition-opacity group-hover/genimg:backdrop-blur-sm focus-visible:backdrop-blur-sm cursor-pointer"
        >
          <Icon name="download" size="small" />
        </button>
      </div>
    </Show>
  );
}

const USER_PROMPT_FOLD_LINES = 10;
const USER_PROMPT_FOLD_CHARS = 600;
const MAX_EXPANDED_USER_PROMPTS = 512;

// Survives session-switch remounts so restored reading positions keep their layout.
const expandedUserPrompts = new Set<string>();

export function UserTextPartView(props: {
  part: Extract<MessagePart, { type: "text" }>;
  forceExpand?: boolean;
}) {
  const [expanded, setExpandedSignal] = createSignal(expandedUserPrompts.has(props.part.id));
  const setExpanded = (next: boolean) => {
    if (next) {
      expandedUserPrompts.delete(props.part.id);
      if (expandedUserPrompts.size >= MAX_EXPANDED_USER_PROMPTS) {
        const oldest = expandedUserPrompts.values().next().value;
        if (oldest !== undefined) expandedUserPrompts.delete(oldest);
      }
      expandedUserPrompts.add(props.part.id);
    } else {
      expandedUserPrompts.delete(props.part.id);
    }
    setExpandedSignal(next);
  };
  let containerRef: HTMLDivElement | undefined;

  const collab = createMemo(() => parseCollabPrompt(props.part.text || ""));
  const parsed = createMemo(() =>
    collab() ? { envelopes: [], bodyText: "", hasContext: false } : parseHoxiContextPrompt(props.part.text || "")
  );
  const bodyText = () => parsed().bodyText;

  const lineCount = createMemo(() => {
    const text = bodyText();
    let count = 1;
    for (let i = 0; i < text.length; i++) {
      if (text.charCodeAt(i) === 10) count++;
    }
    return count;
  });

  const isCollapsible = createMemo(
    () =>
      lineCount() > USER_PROMPT_FOLD_LINES ||
      bodyText().length > USER_PROMPT_FOLD_CHARS
  );

  const isExpanded = createMemo(() => expanded() || Boolean(props.forceExpand));
  const slashCommand = createMemo(() => {
    const raw = bodyText();
    if (!raw.trimStart().startsWith("/")) return null;
    const dir =
      sessionDirectory(props.part.sessionID) ||
      workspace.rootDir ||
      defaultWorkspaceDir() ||
      undefined;
    return resolveSentSlashCommand(raw, dir);
  });

  const toggleExpanded = () => {
    const next = !expanded();
    if (!next && containerRef) {
      const scroller = containerRef.closest(".timeline-result-scroll") as HTMLElement | null;
      if (scroller) {
        const containerRect = containerRef.getBoundingClientRect();
        const scrollerRect = scroller.getBoundingClientRect();
        if (containerRect.top < scrollerRect.top) {
          const offsetDelta = containerRect.top - scrollerRect.top - 12;
          setExpanded(false);
          scroller.scrollTop = Math.max(0, scroller.scrollTop + offsetDelta);
          return;
        }
      }
    }
    setExpanded(next);
  };

  return (
    <Show when={Boolean(props.part.text)}>
      <div ref={containerRef} data-part-id={props.part.id}>
        <Show
          when={collab()}
          fallback={
            <>
              <Show when={parsed().hasContext}>
                <UserContextBlocks
                  envelopes={parsed().envelopes}
                  partId={props.part.id}
                  forceExpand={props.forceExpand}
                />
              </Show>
              <Show when={Boolean(bodyText())}>
                <div
                  class={`whitespace-pre-wrap break-words leading-[1.65] text-[var(--text-primary)] selectable-text ${
                    isCollapsible() && !isExpanded()
                      ? "max-h-[196px] overflow-hidden [mask-image:linear-gradient(to_bottom,black_65%,transparent_100%)]"
                      : ""
                  }`}
                  style={{ "font-size": "var(--app-chat-text-size)" }}
                >
                  <Show when={slashCommand()} fallback={bodyText()}>
                    {(cmd) => (
                      <>
                        <span
                          title={cmd().command.description || cmd().command.rawToken}
                          class={`inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--bg-panel)]/85 px-1.5 py-0.5 align-baseline font-mono text-[12px] font-semibold text-[var(--accent-primary)] ${
                            cmd().restText && !cmd().restText.startsWith("\n") ? "mr-1.5" : ""
                          }`}
                        >
                          <Terminal size={11} class="shrink-0" />
                          <span>{cmd().command.rawToken}</span>
                        </span>
                        {cmd().restText}
                      </>
                    )}
                  </Show>
                </div>
                <Show when={isCollapsible() && !props.forceExpand}>
                  <button
                    type="button"
                    onClick={toggleExpanded}
                    class="mt-1 inline-flex items-center gap-1 rounded px-1.5 py-0.5 text-[12px] font-medium text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer select-none"
                  >
                    <Icon
                      name="chevron-down"
                      size="small"
                      class={`transition-transform duration-150 ${expanded() ? "rotate-180" : ""}`}
                    />
                    <span>
                      {expanded()
                        ? t("timeline.collapsePrompt")
                        : lineCount() > USER_PROMPT_FOLD_LINES
                          ? t("timeline.expandPromptLines", { count: lineCount() })
                          : t("timeline.expandPrompt")}
                    </span>
                  </button>
                </Show>
              </Show>
            </>
          }
        >
          {(parsedCollab) => (
            <CollabPromptCard
              parsed={parsedCollab()}
              partId={props.part.id}
              forceExpand={props.forceExpand}
            />
          )}
        </Show>
      </div>
    </Show>
  );
}

export function formatMessageTime(ts?: number): string {
  return formatSimpleDateTime(ts);
}

export function LiveExecutionControlBar(props: {
  sessionID: string | null;
  isSessionBusy: boolean;
  showThinking: boolean;
  awaitingApproval?: boolean;
  completedSteps?: number;
  steps?: import("../../services/sse-types").ToolPart[];
  startedAt?: number;
  activeStepLabel?: string;
  lastTurnRole?: string;
}) {
  return (
    <>
      <Show when={props.showThinking}>
        <ExecutionWaitingIndicator
          awaitingApproval={props.awaitingApproval}
          completedSteps={props.completedSteps ?? 0}
          steps={props.steps ?? []}
          startedAt={props.startedAt}
          activeStepLabel={props.activeStepLabel}
        />
      </Show>

      <Show when={props.isSessionBusy && props.sessionID}>
        {(id) => <StalledNotice stalledSince={workspace.stalledSinceBySession[id()]} />}
      </Show>
    </>
  );
}
