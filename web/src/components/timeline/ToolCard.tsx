// web/src/components/timeline/ToolCard.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import {
  extractChildSubagentSessionId,
  browserKeychainHint,
  canRevertSession,
  isSessionBusy,
  isBrowserEngineMissing,
  isSubagentToolAlive,
  isSubagentToolInterrupted,
  openFileInInspector,
  openImagePreview,
  openVideoPreview,
  resolveSessionDelegatedAgent,
  resolveSubagentTitle,
  revertToHere,
  selectSession,
  sessionsWithPendingPermission,
  setWorkspace,
  stopSessionToolCommand,
} from "../../store/workspace";
import { inlineToolMediaRevision } from "../../store/tool-memory";
import { t } from "../../i18n";
import { DiffChanges, Icon, Spinner, TextShimmer, ToolStatusTitle } from "../icons";
import { openTimelineFile, prefersFilePreview } from "../inspector/file-navigation";
import { createDeferredOpen, createPresence } from "../motion/Presence";
import SubagentInlineTimeline, {
  useSubagentTelemetry,
} from "./SubagentInlineTimeline";
import SubagentTaskDetails from "./SubagentTaskDetails";
import { DelegatedAgentBadge } from "./DelegatedAgentBadge";

import {
  ActionIconButton,
  extractCommand, extractDescription, extractExitCode,
  extractShellOutput, extractTargetFile, formatToolDisplayName,
  InlineDiagnosticsDisplay, isAgentReportTool, isBrowserTool, isComputerTool, isEditingTool, isMcpTool, isQuestionTool, isReadTool, isShellTool, isShellAwaitingFirstOutput,
  isTaskTool, isTodoTool, kiloToolIconName, processCarriageReturns, resolveToolMediaAttachments,
  ToolCardExpandedBody, type ToolPart,
} from "./tool-card-helpers";
import { resolveAgentReportView } from "./agent-report-display";
import { resolveMcpToolDisplay } from "./mcp-tool-display";
import { parseReadOutputStats } from "./read-tool-display";
import { LoadedContextFilesDrawer } from "./ReadToolBody";
import { FileTargetHeader, SkillReadRow } from "./tool-card-headers";
import { isSkillTool } from "./tool-taxonomy";
import { extractToolErrorText, firstShellDiagnostic, resolveCollapsedToolErrorBadge } from "./ToolOutputView";
import ToolMissingMediaCard from "./ToolMissingMediaCard";
import ToolMcpScopeUpgradeCard from "./ToolMcpScopeUpgradeCard";
import BrowserEnginePicker from "../inspector/BrowserEnginePicker";
import {
  extractTargetFiles, resolveLoadedContextFiles, resolveReadLineRange, resolveTaskModel, resolveTaskSubagentType, resolveToolArgPills,
  resolveToolFileDiagnostics, resolveToolFileDiffs,
  resolveToolTodoItems,
} from "./tool-card-state";
import { formatElapsedSeconds, startAdaptiveElapsedTimer } from "./duration-label";
import { analyzeShellCommand } from "./shell-command-summary";
import { resolveShellStep } from "./shell-step-display";

// Silence shorter than this is normal model latency, not worth flagging.
const RUNNER_IDLE_HINT_SECONDS = 15;

export { extractTargetFile, kiloToolIconName, processCarriageReturns };

// Expansion chosen by the reader survives remounts (session switches unmount the
// transcript), like ThoughtBox and activity groups; otherwise the layout shrinks
// and the restored reading position lands on different content.
const MAX_TOOL_CARD_EXPANSION_ENTRIES = 512;
const toolCardExpansion = new Map<string, boolean>();

export default function ToolCard(props: { part: ToolPart; defaultExpanded?: boolean }) {
  return (
    <Show
      when={isSkillTool(props.part.tool)}
      fallback={<ExpandableToolCard part={props.part} defaultExpanded={props.defaultExpanded} />}
    >
      <SkillReadRow part={props.part} />
    </Show>
  );
}

function ExpandableToolCard(props: { part: ToolPart; defaultExpanded?: boolean }) {
  const initiallyExpanded = toolCardExpansion.get(props.part.id) ?? Boolean(props.defaultExpanded);
  const [expanded, setExpandedSignal] = createSignal(initiallyExpanded);
  const [animateToggle, setAnimateToggle] = createSignal(false);
  const bodyPresence = createPresence(() => expanded(), () => (animateToggle() ? 180 : 0));
  const drawerOpen = createDeferredOpen(expanded, animateToggle);
  const setExpanded = (next: boolean) => {
    if (toolCardExpansion.has(props.part.id)) {
      toolCardExpansion.delete(props.part.id);
    } else if (toolCardExpansion.size >= MAX_TOOL_CARD_EXPANSION_ENTRIES) {
      const oldest = toolCardExpansion.keys().next().value;
      if (oldest !== undefined) toolCardExpansion.delete(oldest);
    }
    toolCardExpansion.set(props.part.id, next);
    setAnimateToggle(true);
    setExpandedSignal(next);
  };
  const [elapsed, setElapsed] = createSignal(0);
  const [copiedCmd, setCopiedCmd] = createSignal(false);
  const [stoppingCmd, setStoppingCmd] = createSignal(false);
  const [stopFailed, setStopFailed] = createSignal(false);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;

  onCleanup(() => {
    if (copyTimer !== undefined) clearTimeout(copyTimer);
  });

  const status = () => props.part.state.status;
  const isShell = () => isShellTool(props.part.tool);
  const isEdit = () => isEditingTool(props.part.tool);
  const isRead = () => isReadTool(props.part.tool);
  const isTodo = () => isTodoTool(props.part.tool);
  const isTask = () => isTaskTool(props.part.tool);
  const isQuestion = () => isQuestionTool(props.part.tool);
  const isAgentReport = () => isAgentReportTool(props.part.tool);
  const agentReport = createMemo(() => (isAgentReport() ? resolveAgentReportView(props.part) : undefined));

  const isRunning = createMemo(() => {
    const s = status();
    if (s !== "pending" && s !== "running") return false;
    if (isTask()) return isSubagentToolAlive(props.part, props.part.sessionID);
    return isSessionBusy(props.part.sessionID);
  });

  const isInterruptedTool = createMemo(() =>
    isTask()
      ? isSubagentToolInterrupted(props.part, props.part.sessionID)
      : (status() === "pending" || status() === "running") && !isRunning()
  );

  const targetFile = createMemo(() => extractTargetFile(props.part));
  const extraTargetFiles = createMemo(() => extractTargetFiles(props.part).slice(1));
  const shellCmd = createMemo(() => (isShell() ? extractCommand(props.part) : ""));
  const description = createMemo(() => extractDescription(props.part));
  const shellIntent = createMemo(() => (isShell() ? analyzeShellCommand(shellCmd()) : undefined));
  const shellStep = createMemo(
    () => (isShell() ? resolveShellStep(props.part, shellCmd(), shellIntent(), description()) : undefined),
    undefined,
    {
      equals: (a, b) =>
        a === b ||
        (Boolean(a && b) &&
          a!.action === b!.action &&
          a!.detail === b!.detail &&
          a!.specific === b!.specific &&
          a!.target === b!.target),
    }
  );
  const toolIconName = createMemo(() => {
    const intent = shellIntent();
    if (intent) {
      if (intent.kind === "read" && intent.targetFile) return "glasses";
      if (intent.kind === "search" && intent.searchPattern) return "magnifying-glass-menu";
      if (intent.kind === "list" && !shellStep()?.specific) return "bullet-list";
    }
    return kiloToolIconName(props.part.tool, props.part);
  });
  const shellOut = createMemo(() =>
    isShell() && bodyPresence.mounted() ? extractShellOutput(props.part.state, props.part.id) : ""
  );
  const awaitingFirstOutput = createMemo(() =>
    !!shellCmd() &&
    isShellAwaitingFirstOutput(props.part, isRunning(), elapsed()) &&
    !sessionsWithPendingPermission().has(props.part.sessionID)
  );

  const loadedFiles = createMemo(() =>
    isRead() && bodyPresence.mounted() ? resolveLoadedContextFiles(props.part) : []
  );
  const readLineRange = createMemo(() => (isRead() ? resolveReadLineRange(props.part) : undefined));
  const readOutputStats = createMemo(() =>
    isRead() && props.part.state.status === "completed" ? parseReadOutputStats(props.part.state.output) : null
  );
  const toolArgPills = createMemo(() => resolveToolArgPills(props.part));
  const todoItems = createMemo(() => (isTodo() ? resolveToolTodoItems(props.part) : []));
  const childSessionID = createMemo<string | undefined>(() =>
    isTask() ? extractChildSubagentSessionId(props.part) : undefined
  );
  const linkedSubagentID = createMemo<string | undefined>(
    () => childSessionID() ?? agentReport()?.childSessionID
  );
  const taskAgentID = createMemo(() =>
    isTask()
      ? resolveTaskSubagentType(props.part) || resolveSessionDelegatedAgent(childSessionID())
      : ""
  );
  const subagentTelemetry = useSubagentTelemetry(childSessionID, isRunning);
  // A task's description often restates the session title; shorten or replace it.
  const headerDescription = createMemo(() => {
    const desc = description();
    if (isMcpTool(props.part.tool)) {
      return { label: desc, full: resolveMcpToolDisplay(props.part)?.full || desc };
    }
    if (!isTask() || !desc) return { label: desc, full: desc };
    return resolveSubagentTitle(props.part.sessionID, childSessionID(), desc);
  });
  // Antigravity / Claude Code subagents: child sessions written by the parent's CLI turn.
  const isRunnerSubagent = () => isTask() && Boolean(props.part.state.metadata?.runner);
  // Reuses the 0.1s elapsed ticker as the clock instead of starting another timer.
  const idleSeconds = createMemo(() => {
    const s = props.part.state;
    const last = isRunnerSubagent() ? Number(s.metadata?.lastActivityAt) || 0 : 0;
    if (!last || !isRunning() || s.status !== "running") return 0;
    const now = s.time.start + elapsed() * 1000;
    return Math.max(0, Math.floor((now - last) / 1000));
  });
  const fileDiffs = createMemo(() =>
    resolveToolFileDiffs(props.part, isEdit(), targetFile() || "")
  );
  const fileDiff = createMemo(() => fileDiffs()[0]);
  const totalDiffStats = createMemo(() => {
    if (prefersFilePreview()) return undefined;
    if (isTask()) return subagentTelemetry().diffStats;
    const list = fileDiffs();
    if (!list.length) return undefined;
    return list.reduce(
      (acc, d) => ({
        additions: acc.additions + (d.additions || 0),
        deletions: acc.deletions + (d.deletions || 0),
      }),
      { additions: 0, deletions: 0 }
    );
  });
  const fileDiagnostics = createMemo(() =>
    bodyPresence.mounted() ? resolveToolFileDiagnostics(props.part, isEdit(), targetFile() || "") : []
  );
  const mediaAttachments = createMemo(() => { inlineToolMediaRevision(); return resolveToolMediaAttachments(props.part.state); });

  const toolTiming = createMemo(
    () => {
      const s = props.part.state;
      return {
        status: s.status,
        start: s.status === "pending" ? 0 : s.time?.start ?? 0,
        end: s.status === "completed" || s.status === "error" ? s.time?.end ?? 0 : 0,
      };
    },
    undefined,
    { equals: (a, b) => a.status === b.status && a.start === b.start && a.end === b.end }
  );

  // Live duration ticker while actively running (100ms under 60s, 1s thereafter)
  createEffect(() => {
    const timing = toolTiming();
    if (timing.status === "running" && isRunning()) {
      const start = timing.start;
      const stop = startAdaptiveElapsedTimer(
        () => start,
        (nowMs) => setElapsed(Math.max(0, (nowMs - start) / 1000))
      );
      onCleanup(stop);
    } else if (timing.status === "completed" || timing.status === "error") {
      setElapsed(Math.max(0, (timing.end - timing.start) / 1000));
    } else {
      setElapsed(0);
    }
  });

  const copyCommand = async (e: MouseEvent) => {
    e.stopPropagation();
    const text = shellCmd() && shellOut() ? `$ ${shellCmd()}\n${shellOut()}` : shellCmd() || shellOut();
    if (!text) return;
    try {
      await navigator.clipboard.writeText(text);
      setCopiedCmd(true);
      if (copyTimer !== undefined) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copyTimer = undefined;
        setCopiedCmd(false);
      }, 1600);
    } catch {
      /* ignore */
    }
  };

  const isStoppedByUser = () =>
    Boolean(
      (props.part.state as { metadata?: Record<string, unknown> }).metadata?.stoppedByUser
    );

  const shellExitCode = createMemo(() => (isShell() ? extractExitCode(props.part.state) : undefined));
  const hasNonZeroShellExit = () =>
    isShell() && status() === "completed" && !isStoppedByUser() && shellExitCode() !== undefined && shellExitCode() !== 0;
  const isWarningTool = () => status() === "error" || isInterruptedTool() || hasNonZeroShellExit() || Boolean(agentReport()?.isFailure);
  const collapsedErrorBadge = createMemo(() =>
    resolveCollapsedToolErrorBadge(props.part, shellExitCode() ?? agentReport()?.exitCode, isStoppedByUser())
  );
  const diagnostic = createMemo(() => collapsedErrorBadge() && !expanded() ? firstShellDiagnostic(props.part) : "");

  const stopCommand = async (e: MouseEvent) => {
    e.stopPropagation();
    if (stoppingCmd()) return;
    setStoppingCmd(true);
    setStopFailed(false);
    try {
      const stopped = await stopSessionToolCommand(props.part.sessionID, {
        callID: props.part.callID,
        partID: props.part.id,
        command: shellCmd(),
      });
      // The backend refuses when no process matches or the match is ambiguous;
      // say so instead of leaving the button looking inert.
      if (!stopped) setStopFailed(true);
    } finally {
      setStoppingCmd(false);
    }
  };

  const isSubagentPopoverMode = () => Boolean(isTask() && childSessionID());

  const hasBody = () => expanded() && !isSubagentPopoverMode();

  return (
    <div>
      <div class="group/tool relative">
        {/* Clean borderless single-line tool trigger (keep @container off the expanded scroller for WebKit) */}
        <div
          class={`@container/tool flex items-center justify-between px-2 py-1 -mx-2 rounded-lg cursor-pointer select-none transition-colors gap-2 ${
            expanded()
              ? "bg-[var(--bg-hover)]/70"
              : "hover:bg-[var(--bg-hover)]/60"
          }`}
          onClick={() => setExpanded(!expanded())}
        >
          <div class="flex items-center gap-2 min-w-0 flex-1">
            {/* Status / Tool Icon */}
            <Show
              when={!isRunning()}
              fallback={
                <span class="shrink-0 text-[var(--accent-primary)] inline-flex items-center">
                  <Spinner class="w-3.5 h-3.5" />
                </span>
              }
            >
              <span
                class={
                  isWarningTool()
                    ? "shrink-0 text-[var(--warn-text)]/85 inline-flex items-center"
                    : isEdit()
                      ? "shrink-0 text-[var(--text-muted)] group-hover/tool:text-[var(--text-primary)] transition-colors inline-flex items-center"
                      : "shrink-0 text-[var(--text-faint)] group-hover/tool:text-[var(--text-secondary)] transition-colors inline-flex items-center"
                }
              >
                <Icon
                  name={isWarningTool() ? "warning" : toolIconName()}
                  size="small"
                />
              </span>
            </Show>

            {/* Tool Title & Semantic Target */}
            <Show
              when={!isShell()}
              fallback={
                <Show
                  when={shellIntent()?.kind === "read" && shellIntent()?.targetFile}
                  fallback={
                    <Show
                      when={shellIntent()?.kind === "search" && shellIntent()?.searchPattern}
                      fallback={
                        <div class="flex items-center gap-2 min-w-0 flex-1">
                          <span
                            title={shellStep()?.action}
                            class={`min-w-0 text-[13px] transition-colors truncate ${
                              isWarningTool()
                                ? "text-[var(--warn-text)]/90 group-hover/tool:text-[var(--warn-text)]"
                                : isRunning()
                                  ? "font-medium text-[var(--text-primary)]"
                                  : "text-[var(--text-muted)] group-hover/tool:text-[var(--text-secondary)]"
                            }`}
                          >
                            <TextShimmer text={shellStep()?.action ?? ""} active={isRunning()} />
                          </span>
                          <Show when={shellStep()?.detail}>
                            {(detail) => (
                              <span class="min-w-0 max-w-[55%] shrink-0 truncate font-mono text-[12px] text-[var(--text-faint)]" title={detail()}>
                                {detail()}
                              </span>
                            )}
                          </Show>
                        </div>
                      }
                    >
                      {(pattern) => (
                        <div class="flex items-center gap-2 min-w-0 flex-1">
                          <span class="text-[13px] text-[var(--text-muted)] group-hover/tool:text-[var(--text-secondary)] transition-colors shrink-0">
                            <TextShimmer text={t("toolCard.actionSearch")} active={isRunning()} />
                          </span>
                          <span class="font-mono text-[12px] text-[var(--text-muted)] truncate">
                            "{pattern()}"
                          </span>
                          <Show when={shellIntent()?.searchPath}>
                            {(p) => (
                              <span class="hidden sm:inline-block font-mono text-[12px] text-[var(--text-faint)] truncate max-w-[200px]">
                                {p()}
                              </span>
                            )}
                          </Show>
                        </div>
                      )}
                    </Show>
                  }
                >
                  {(file) => (
                    <FileTargetHeader
                      action={t("toolCard.actionRead")}
                      file={file()}
                      lineRange={shellIntent()?.lineRange}
                      isRunning={isRunning()}
                      warning={isWarningTool()}
                      allowInternalArtifact={true}
                      onOpenFile={() => openFileInInspector(file())}
                    />
                  )}
                </Show>
              }
            >
              <Show
                when={targetFile()}
                fallback={
                  <div class="flex items-center gap-2 min-w-0 flex-1">
                    <span
                      class={`text-[13px] transition-colors shrink-0 ${
                        isWarningTool()
                          ? "text-[var(--warn-text)]/90 group-hover/tool:text-[var(--warn-text)]"
                          : isRunning()
                            ? "font-medium text-[var(--text-secondary)]"
                            : "text-[var(--text-muted)] group-hover/tool:text-[var(--text-secondary)]"
                      }`}
                    >
                      <Show
                        when={isTodo()}
                        fallback={
                          <TextShimmer
                            text={formatToolDisplayName(props.part.tool, props.part)}
                            active={isRunning()}
                          />
                        }
                      >
                        <ToolStatusTitle
                          active={isRunning()}
                          activeText={t("toolCard.updatingTodos")}
                          doneText={t("toolCard.actionTodo")}
                        />
                      </Show>
                    </span>
                    <Show when={taskAgentID()}>
                      {(agentID) => (
                        <DelegatedAgentBadge
                          agent={agentID()}
                          model={resolveTaskModel(props.part)}
                          readOnly={props.part.state.metadata?.readOnly === true}
                          size="xs"
                        />
                      )}
                    </Show>
                    <Show when={headerDescription().label}>
                      <span
                        class="text-[13px] text-[var(--text-muted)] truncate"
                        title={headerDescription().full}
                      >
                        {headerDescription().label}
                      </span>
                    </Show>
                    <Show when={isTask() && isRunning() && subagentTelemetry().currentStepLabel}>
                      <span class="inline-block font-mono text-[11px] text-[var(--text-faint)] truncate max-w-[220px]">
                        · {subagentTelemetry().currentStepLabel}
                      </span>
                    </Show>
                    <Show when={todoItems().length > 0}>
                      <span class="font-mono text-[12px] text-[var(--text-faint)]">
                        {todoItems().filter((t) => t.status === "completed").length}/
                        {todoItems().length}
                      </span>
                    </Show>
                    <For each={toolArgPills()}>
                      {(pill) => (
                        <span class="hidden sm:inline-block font-mono text-[12px] text-[var(--text-faint)] truncate max-w-[240px]">
                          {pill}
                        </span>
                      )}
                    </For>
                  </div>
                }
              >
                {(file) => (
                  <FileTargetHeader
                    action={formatToolDisplayName(props.part.tool, props.part)}
                    file={file()}
                    lineRange={readLineRange()}
                    isRunning={isRunning()}
                    emphasize={isEdit()}
                    warning={isWarningTool()}
                    allowInternalArtifact={isRead()}
                    extraFiles={extraTargetFiles()}
                    argPills={toolArgPills()}
                    onOpenFile={() =>
                      isEdit()
                        ? openTimelineFile(fileDiff() ?? file(), fileDiffs(), "file")
                        : openFileInInspector(file())
                    }
                  />
                )}
              </Show>
            </Show>
          </div>

          {/* Right side: Subagent Resume / link / Diff +/- stats / Exit code / Revert / Duration / Chevron */}
          <div class="flex items-center gap-2 shrink-0">
            <Show when={!expanded() && awaitingFirstOutput()}>
              <span class="hidden @lg/tool:inline text-[11px] text-[var(--text-muted)]" title={t("toolCard.outputPendingHint")}>
                {t("toolCard.waitingForOutput")}
              </span>
            </Show>
            <Show when={idleSeconds() >= RUNNER_IDLE_HINT_SECONDS}>
              <span class="hidden sm:inline font-mono text-[11px] text-[var(--text-faint)]">
                {t("toolCard.lastActivity", { seconds: idleSeconds() })}
              </span>
            </Show>

            <Show when={isTask() && subagentTelemetry().stepCount > 0}>
              <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)]">
                {t("timeline.stepsCompleted", { count: subagentTelemetry().stepCount })}
              </span>
            </Show>

            <Show when={linkedSubagentID()}>
              {(subId) => (
                <ActionIconButton
                  variant="accent"
                  label={t("timeline.openSubagent")}
                  onClick={(e) => {
                    e.stopPropagation();
                    void selectSession(subId());
                  }}
                >
                  <Icon name="task" size="small" />
                </ActionIconButton>
              )}
            </Show>

            <Show when={isBrowserTool(props.part.tool, props.part)}>
              <ActionIconButton
                variant="accent"
                label={t("toolCard.openBrowser")}
                onClick={(e) => {
                  e.stopPropagation();
                  setWorkspace({ inspectorOpen: true, inspectorTab: "browser" });
                }}
              >
                <Icon name="window-cursor" size="small" />
              </ActionIconButton>
            </Show>

            <Show when={isComputerTool(props.part.tool, props.part)}>
              <ActionIconButton
                variant="accent"
                label={t("computer.open")}
                onClick={(e) => {
                  e.stopPropagation();
                  setWorkspace({ inspectorOpen: true, inspectorTab: "computer" });
                }}
              >
                <Icon name="window-cursor" size="small" />
              </ActionIconButton>
            </Show>

            <Show
              when={
                !expanded() &&
                mediaAttachments().some(
                  (a) => a.mime.startsWith("image/") || a.mime.startsWith("video/")
                )
              }
            >
              {(() => {
                const firstImage = () =>
                  mediaAttachments().find((a) => a.mime.startsWith("image/"));
                const firstVideo = () =>
                  mediaAttachments().find((a) => a.mime.startsWith("video/"));
                return (
                  <ActionIconButton
                    variant="accent"
                    label={
                      firstImage()
                        ? t("timeline.previewImageTooltip")
                        : t("timeline.previewVideoTooltip")
                    }
                    onClick={(e) => {
                      e.stopPropagation();
                      const img = firstImage();
                      if (img) {
                        openImagePreview({
                          src: img.url,
                          alt: img.filename || props.part.tool,
                          filename: img.filename,
                        });
                        return;
                      }
                      const vid = firstVideo();
                      if (vid) {
                        openVideoPreview({
                          src: vid.url,
                          alt: vid.filename || props.part.tool,
                          filename: vid.filename,
                          mime: vid.mime,
                          autoplay: true,
                        });
                      }
                    }}
                  >
                    <Icon name={firstImage() ? "photo" : "video"} size="small" />
                  </ActionIconButton>
                );
              })()}
            </Show>

            <Show when={totalDiffStats()}>
              {(stats) => <DiffChanges changes={stats()} />}
            </Show>

            <Show when={isEdit() && status() === "completed"}>
              <ActionIconButton
                variant="warn"
                disabled={!canRevertSession(props.part.sessionID)}
                label={isSessionBusy(props.part.sessionID) ? t("timeline.revertWhileBusy") : t("toolCard.undo")}
                onClick={(e) => {
                  e.stopPropagation();
                  void revertToHere(props.part.sessionID, props.part.messageID, props.part.id);
                }}
                class="opacity-0 group-hover/tool:opacity-100"
              >
                <Icon name="arrow-undo-down" size="small" />
              </ActionIconButton>
            </Show>

            <Show when={shellCmd() && isRunning() && !expanded()}>
              <button
                type="button"
                disabled={stoppingCmd()}
                onClick={(e) => void stopCommand(e)}
                title={t("toolCard.stopCommandTooltip")}
                class="-my-1 inline-flex items-center gap-1 rounded-md border border-[var(--danger-border)] bg-[var(--danger-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--danger-text)] hover:opacity-90 disabled:opacity-60 transition-opacity cursor-pointer"
              >
                <span class="inline-block w-2 h-2 rounded-[1.5px] bg-current shrink-0" />
                <span class={stoppingCmd() ? "" : "hidden group-hover/tool:inline"}>
                  {stoppingCmd() ? t("toolCard.stoppingCommand") : t("toolCard.stopCommand")}
                </span>
              </button>
            </Show>

            <Show when={isShell() && !isRunning() && isStoppedByUser()}>
              <span class="rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)]">
                {t("toolCard.stoppedByUser")}
              </span>
            </Show>

            <Show when={diagnostic()}>
              {(location) => (
                <span class="hidden @xl/tool:inline-block max-w-[200px] truncate font-mono text-[11px] text-[var(--warn-text)]" title={location()}>
                  {location()}
                </span>
              )}
            </Show>
            <Show when={collapsedErrorBadge()}>
              {(badge) => (
                <span
                  data-tool-error-badge="true"
                  class="inline-block max-w-[140px] sm:max-w-[200px] truncate rounded bg-[var(--danger-surface)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--danger-text)]"
                  title={extractToolErrorText(props.part) || badge()}
                >
                  {badge()}
                </span>
              )}
            </Show>

            <Show when={isShell() && isRunning() && stopFailed()}>
              <span
                class="rounded bg-[var(--danger-surface)] px-1.5 py-0.5 text-[11px] text-[var(--danger-text)]"
                title={t("toolCard.stopCommandFailedTooltip")}
              >
                {t("toolCard.stopCommandFailed")}
              </span>
            </Show>

            <Show when={!expanded() && readOutputStats()}>
              {(stats) => (
                <span data-read-header-stats="true" class="hidden sm:inline-block shrink-0 font-mono text-[11px] text-[var(--text-faint)] tabular-nums">
                  {stats().formatted}
                </span>
              )}
            </Show>

            <Show when={elapsed() >= 0.05}>
              <span
                class={`font-mono text-[12px] text-[var(--text-faint)] tabular-nums transition-opacity ${
                  isRunning() ? "" : "opacity-0 group-hover/tool:opacity-100"
                }`}
              >
                {formatElapsedSeconds(elapsed())}
              </span>
            </Show>

            <span
              class="hoxi-chevron text-[var(--text-faint)] opacity-0 group-hover/tool:opacity-100 transition-opacity"
              data-open={expanded() ? "true" : "false"}
            >
              <Icon name="chevron-right" size="small" />
            </span>
          </div>
        </div>

        <ToolMissingMediaCard part={props.part} />
        <ToolMcpScopeUpgradeCard part={props.part} />
        <Show when={isBrowserTool(props.part.tool, props.part) && props.part.state.status === "error" && isBrowserEngineMissing(props.part.state.error)}>
          <BrowserEnginePicker recovery />
        </Show>
        <Show when={isBrowserTool(props.part.tool, props.part) && props.part.state.status === "error" && browserKeychainHint(props.part.state.error)}>
          {hint => <p role="alert" class="my-1 rounded-lg border border-[var(--border-subtle)] p-2.5 text-xs leading-relaxed text-[var(--text-secondary)]">{hint()}</p>}
        </Show>

        {/* Inline nested step list for Subagent `task` tool calls */}
        <Show when={bodyPresence.mounted() && isTask() && childSessionID()}>
          {(subId) => (
            <div
              data-tool-card-subagent-body
              class="hoxi-drawer-grid"
              data-open={drawerOpen() ? "true" : "false"}
              aria-hidden={!expanded()}
              inert={!expanded()}
            >
              <div class="min-h-0 overflow-hidden">
                <SubagentInlineTimeline
                  childSessionID={subId()}
                  parentRunning={isRunning()}
                />
                <SubagentTaskDetails part={props.part} running={isRunning()} />
              </div>
            </div>
          )}
        </Show>

        {/* Collapsible Body Container (strictly closed by default) */}
        <Show when={bodyPresence.mounted() && !isSubagentPopoverMode()}>
          <div
            data-tool-card-body
            class="hoxi-drawer-grid"
            data-open={drawerOpen() && !isSubagentPopoverMode() ? "true" : "false"}
            aria-hidden={!hasBody()}
            inert={!hasBody()}
          >
            <div class="min-h-0 overflow-hidden">
              <div class="mt-1 ml-3 overflow-hidden border-l-2 border-[var(--border-subtle)] pl-3">
                {/* Inline Post-Edit LSP Compiler/Type Diagnostics */}
                <Show when={fileDiagnostics().length > 0}>
                  <InlineDiagnosticsDisplay diagnostics={fileDiagnostics()} />
                </Show>

                <ToolCardExpandedBody
                  part={props.part}
                  isShell={isShell()}
                  isExpanded={expanded()}
                  isRunning={isRunning()}
                  awaitingFirstOutput={awaitingFirstOutput()}
                  stoppingCmd={stoppingCmd()}
                  onStopCommand={(e) => void stopCommand(e)}
                  isEdit={isEdit()}
                  isRead={isRead()}
                  targetFile={targetFile()}
                  readLineRange={readLineRange()}
                  isTodo={isTodo()}
                  isQuestion={isQuestion()}
                  shellCmd={shellCmd()}
                  shellOut={shellOut()}
                  copiedCmd={copiedCmd()}
                  onCopyCommand={(e) => void copyCommand(e)}
                  todoItems={todoItems()}
                  fileDiff={fileDiff()}
                  fileDiffs={fileDiffs()}
                />
              </div>
            </div>
          </div>
        </Show>
      </div>

      {/* Kilo `Loaded` context files sub-rows under `read` tool */}
      <Show when={bodyPresence.mounted() && loadedFiles().length > 0}>
        <LoadedContextFilesDrawer
          files={loadedFiles()}
          open={drawerOpen()}
          expanded={expanded()}
        />
      </Show>
    </div>
  );
}
