// web/src/components/timeline/AssistantTurnFooter.tsx
import { createMemo, createSignal, onCleanup, Show } from "solid-js";
import { ArrowRightLeft, Check, Forward, ImageDown } from "lucide-solid";
import { hasLeakedReasoningToolMarkup, normalizeReasoningText } from "./ThoughtBox";
import { extractVisibleAssistantText } from "./context-activity-parts";
import { collectAssistantCycleAttachments } from "./context-activity-turns";
import { isTodoToolPart as isTodoTool } from "./ContextActivityGroupView";
import type { MessageInfo, MessagePart } from "../../services/sse-types";
import {
  canDelegateFromSession,
  canForwardReply,
  canRevertSession,
  copyMessageToClipboard,
  currentResultSessionID,
  dismissSessionAwaitingReply,
  isSessionAwaitingReply,
  isUserAbortError,
  openDelegationModal,
  openForwardModal,
  openShareImageModal,
  openTurnUndoPreview,
  resumePausedSession,
  retryLastUserPrompt,
  revertToHere,
  saveBlobWithFeedback,
  sessionDirectory,
  sessionDockRequests,
  surfaceMode,
  workspace,
} from "../../store/workspace";
import { Icon } from "../icons";
import { Presence } from "../motion/Presence";
import { t } from "../../i18n";
import { formatExactDateTime, formatSimpleDateTime } from "../../i18n/format";
import { ActionIconButton } from "./tool-card-helpers";
import {
  collectCycleChangedFiles,
  deriveMarkdownDownloadFilename,
} from "./tool-card-state";
import { formatElapsedSeconds } from "./duration-label";
import ChangedFilesSummary from "./ChangedFilesSummary";
import SandboxMergePromptCard from "./SandboxMergePromptCard";
import TurnGuidance from "./TurnGuidance";
import TurnTelemetryPopover from "./TurnTelemetryPopover";

function summaryTokenCount(info: MessageInfo): number {
  const usage = info.tokens?.summary;
  return usage ? usage.input + usage.output + usage.reasoning + usage.cacheRead + usage.cacheWrite : 0;
}

export function AssistantTurnFooter(props: {
  info: MessageInfo;
  parts: MessagePart[];
  turns?: Array<{ info: MessageInfo; parts: MessagePart[] }>;
  turnIndex?: number;
  /** Newest user turn index; avoids rescanning every turn per footer. */
  latestUserIndex?: number;
  isSessionBusy?: boolean;
}) {
  const [copied, setCopied] = createSignal(false);
  const [downloaded, setDownloaded] = createSignal(false);
  const [resuming, setResuming] = createSignal(false);
  const [dismissingAwaiting, setDismissingAwaiting] = createSignal(false);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let downloadTimer: ReturnType<typeof setTimeout> | undefined;
  let savingMarkdown = false;

  onCleanup(() => {
    if (copyTimer !== undefined) clearTimeout(copyTimer);
    if (downloadTimer !== undefined) clearTimeout(downloadTimer);
  });

  const isLatestTurn = createMemo(() => {
    if (!props.turns || typeof props.turnIndex !== "number") return true;
    if (props.turnIndex === props.turns.length - 1) return true;
    if (!props.info.time?.completed && !props.info.error) {
      return props.turns.slice(props.turnIndex + 1).every((t) => t.info.role === "user");
    }
    return false;
  });

  // Commit belongs to the latest exchange only; historical cards keep their
  // revert/view actions but must not offer to commit today's tree.
  const isLatestExchange = createMemo(() => {
    if (!props.turns || typeof props.turnIndex !== "number") return true;
    if (typeof props.latestUserIndex === "number") return props.turnIndex > props.latestUserIndex;
    let lastUserIndex = -1;
    props.turns.forEach((turn, index) => {
      if (turn.info.role === "user") lastUserIndex = index;
    });
    return props.turnIndex > lastUserIndex;
  });

  const interruptMode = createMemo<"stopped" | null>(() => {
    const sessionInterrupt = workspace.interruptedBySession[props.info.sessionID];
    if (isLatestTurn() && sessionInterrupt) {
      return sessionInterrupt;
    }
    if (isUserAbortError(props.info)) {
      return "stopped";
    }
    return null;
  });

  const isTruncatedTurn = createMemo(() => {
    if (interruptMode() || !props.info.time?.completed || props.info.error) return false;
    if (props.info.finish === "length" || props.info.finish === "interrupted") return true;
    const hasTools = props.parts.some((p) => p.type === "tool");
    const hasVisibleText = props.parts.some(
      (p) => p.type === "text" && Boolean(extractVisibleAssistantText(p.text).trim())
    );
    if (hasTools || hasVisibleText) return false;
    return props.parts.some(
      (p) => p.type === "reasoning" && hasLeakedReasoningToolMarkup(p.text)
    );
  });

  const isTurnExecuting = createMemo(() =>
    Boolean(props.isSessionBusy && !interruptMode() && isLatestTurn())
  );

  const fallbackReasoningText = () =>
    props.parts
      .filter((p): p is Extract<MessagePart, { type: "reasoning" }> => p.type === "reasoning")
      .map((p) => normalizeReasoningText(p.text))
      .filter(Boolean)
      .join("\n\n")
      .trim();

  const cycleSummary = createMemo(() => {
    if (isTurnExecuting()) return null;
    if (props.info.error && !isUserAbortError(props.info)) return null;
    const list = props.turns;
    const idx = props.turnIndex;

    if (list && typeof idx === "number") {
      const next = list[idx + 1];
      // Intermediate step in a multi-step assistant response cycle
      if (next && next.info.role === "assistant") return null;
      if (
        !next &&
        !props.info.time?.completed &&
        props.parts.length === 0
      ) {
        return null;
      }

      let startIdx = idx;
      while (startIdx > 0 && list[startIdx - 1]?.info.role === "assistant") {
        startIdx--;
      }
      const cycleTurns = list.slice(startIdx, idx + 1);
      const created = cycleTurns[0]?.info.time?.created || props.info.time?.created;
      const completed = props.info.time?.completed;
      let toolCount = 0;
      let providerID = props.info.providerID || "";
      let modelID = props.info.modelID || "";
      let inputTokens = 0;
      let outputTokens = 0;
      let reasoningTokens = 0;
      let cacheReadTokens = 0;
      let summaryTokens = 0;
      let cost = 0;
      let serviceTier = props.info.serviceTier || "";
      const textChunks: string[] = [];

      for (const step of cycleTurns) {
        if (step.info.providerID) providerID = step.info.providerID;
        if (step.info.modelID) modelID = step.info.modelID;
        if (step.info.serviceTier) serviceTier = step.info.serviceTier;
        inputTokens += step.info.tokens?.input ?? 0;
        outputTokens += step.info.tokens?.output ?? 0;
        reasoningTokens += step.info.tokens?.reasoning ?? 0;
        cacheReadTokens += step.info.tokens?.cache?.read ?? 0;
        summaryTokens += summaryTokenCount(step.info);
        cost += step.info.cost ?? 0;
        for (const p of step.parts) {
          if (p.type === "tool" && !isTodoTool(p)) toolCount++;
        }
      }

      const ownTexts = props.parts
        .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
        .map((p) => extractVisibleAssistantText(p.text).trim())
        .filter(Boolean);

      if (ownTexts.length > 0) {
        textChunks.push(...ownTexts);
      } else {
        for (let i = cycleTurns.length - 1; i >= 0; i--) {
          const stepTexts = cycleTurns[i].parts
            .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
            .map((p) => extractVisibleAssistantText(p.text).trim())
            .filter(Boolean);
          if (stepTexts.length > 0) {
            textChunks.push(...stepTexts);
            break;
          }
        }
      }

      const revertMessageID =
        (startIdx > 0 && list[startIdx - 1]?.info.role === "user"
          ? list[startIdx - 1]?.info.id
          : cycleTurns[0]?.info.id) || props.info.id;
      const replyText = textChunks.join("\n\n").trim();

      return {
        created,
        completed,
        toolCount,
        providerID,
        modelID,
        inputTokens,
        outputTokens,
        reasoningTokens,
        cacheReadTokens,
        summaryTokens,
        cost,
        serviceTier,
        replyText,
        finalText: replyText || fallbackReasoningText(),
        attachments: collectAssistantCycleAttachments(cycleTurns),
        changedFiles: collectCycleChangedFiles(cycleTurns, props.info.sessionID, {
          trackSessionDiffs: isLatestExchange(),
        }),
        revertMessageID,
      };
    }

    const texts = props.parts
      .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
      .map((t) => extractVisibleAssistantText(t.text).trim())
      .filter(Boolean)
      .join("\n\n")
      .trim();
    const toolCount = props.parts.filter((p) => p.type === "tool" && !isTodoTool(p)).length;
    return {
      created: props.info.time?.created,
      completed: props.info.time?.completed,
      toolCount,
      providerID: props.info.providerID || "",
      modelID: props.info.modelID || "",
      inputTokens: props.info.tokens?.input ?? 0,
      outputTokens: props.info.tokens?.output ?? 0,
      reasoningTokens: props.info.tokens?.reasoning ?? 0,
      cacheReadTokens: props.info.tokens?.cache?.read ?? 0,
      summaryTokens: summaryTokenCount(props.info),
      cost: props.info.cost ?? 0,
      serviceTier: props.info.serviceTier || "",
      replyText: texts,
      finalText: texts || fallbackReasoningText(),
      attachments: collectAssistantCycleAttachments([{ parts: props.parts }]),
      changedFiles: collectCycleChangedFiles(
        [{ info: props.info, parts: props.parts }],
        props.info.sessionID,
        { trackSessionDiffs: isLatestExchange() }
      ),
      revertMessageID: props.info.id,
    };
  });

  const durationLabel = createMemo(() => {
    const summary = cycleSummary();
    if (!summary?.created || !summary?.completed || summary.completed <= summary.created) {
      return "";
    }
    const sec = (summary.completed - summary.created) / 1000;
    if (sec < 0.05) return "";
    return formatElapsedSeconds(sec);
  });

  const hasTelemetry = createMemo(() => {
    const summary = cycleSummary();
    if (!summary) return false;
    return Boolean(
      durationLabel() ||
      summary.modelID ||
      summary.providerID ||
      summary.inputTokens > 0 ||
      summary.outputTokens > 0
    );
  });

  const timestampMs = createMemo(() => {
    const summary = cycleSummary();
    if (!summary) return 0;
    return summary.completed || summary.created || 0;
  });

  const timestampLabel = createMemo(() => formatSimpleDateTime(timestampMs()));
  const timestampTitle = createMemo(() => formatExactDateTime(timestampMs()));

  const copyResponse = async () => {
    const summary = cycleSummary();
    if (!summary) return;
    const text = summary.finalText;
    const attachments = summary.attachments;
    if (!text && attachments.length === 0) return;
    const dir = sessionDirectory(props.info.sessionID) || workspace.rootDir || undefined;
    try {
      const ok = await copyMessageToClipboard({
        text,
        attachments,
        sourceSessionID: props.info.sessionID,
        sourceDirectory: dir,
      });
      if (!ok) return;
      setCopied(true);
      if (copyTimer !== undefined) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => setCopied(false), 1800);
    } catch {
      /* ignore */
    }
  };

  const openShareImage = () => {
    openShareImageModal({
      sessionID: props.info.sessionID,
      focusMessageID: props.info.id,
    });
  };

  const downloadMarkdown = async () => {
    if (savingMarkdown) return;
    const text = cycleSummary()?.finalText;
    if (!text) return;
    savingMarkdown = true;
    try {
      const content = text.endsWith("\n") ? text : `${text}\n`;
      const blob = new Blob([content], { type: "text/markdown;charset=utf-8" });
      const filename = deriveMarkdownDownloadFilename(text, props.info.sessionID);
      const result = await saveBlobWithFeedback(blob, filename);
      if (result.status === "saved") {
        setDownloaded(true);
        if (downloadTimer !== undefined) clearTimeout(downloadTimer);
        downloadTimer = setTimeout(() => setDownloaded(false), 1800);
      }
    } finally {
      savingMarkdown = false;
    }
  };

  const onResume = async () => {
    if (resuming()) return;
    setResuming(true);
    try {
      await resumePausedSession(props.info.sessionID);
    } finally {
      setResuming(false);
    }
  };

  const showTruncatedControls = createMemo(
    () => !interruptMode() && isTruncatedTurn()
  );
  const awaitingSession = createMemo(() => {
    if (!isLatestExchange() || !isLatestTurn() || props.isSessionBusy) return null;
    const sess = workspace.sessions.find((s) => s.id === props.info.sessionID);
    if (!sess || sess.parentID) return null;
    if (sessionDockRequests(sess.id).waiting) return null;
    if (!isSessionAwaitingReply(sess.id, sess.awaitingReply)) return null;
    return sess;
  });
  const onDismissAwaiting = async () => {
    const sess = awaitingSession();
    if (!sess || dismissingAwaiting()) return;
    setDismissingAwaiting(true);
    try {
      await dismissSessionAwaitingReply(sess.id, sess.directory);
    } finally {
      setDismissingAwaiting(false);
    }
  };
  const canGuide = createMemo(() => isLatestExchange() && isLatestTurn() && !interruptMode() &&
    !props.isSessionBusy && !showTruncatedControls());
  const resultSessionID = createMemo(() => canGuide() ? currentResultSessionID(props.info) : undefined);
  const canSurgicalUndo = createMemo(() => {
    if (props.isSessionBusy) return false;
    const sess = workspace.sessions.find((s) => s.id === props.info.sessionID);
    if (sess?.parentID) return false;
    if (sess?.runtime === "opencode") return false;
    return true;
  });

  return (
    <Show when={cycleSummary()}>
      {(summary) => (
        <Show
          when={
            !isTurnExecuting() &&
            (summary().changedFiles.length > 0 ||
              summary().finalText.length > 0 ||
              summary().attachments.length > 0 ||
              summary().toolCount > 0 ||
              hasTelemetry() ||
              (Boolean(summary().completed) && Boolean(timestampLabel())) ||
              showTruncatedControls() ||
              Boolean(awaitingSession()))
          }
        >
          <div class="mt-4 space-y-2 select-none">
            <ChangedFilesSummary
              files={summary().changedFiles}
              resultSessionID={resultSessionID()}
              onSurgicalUndo={
                canSurgicalUndo()
                  ? () => void openTurnUndoPreview(props.info.sessionID, props.info.id)
                  : undefined
              }
              onUndo={
                canRevertSession(props.info.sessionID)
                  ? () => void revertToHere(props.info.sessionID, summary().revertMessageID)
                  : undefined
              }
            />

            <Show when={canGuide()}>
              <TurnGuidance info={props.info} files={summary().changedFiles} />
            </Show>
            {/* Staging a prompt changes latestUserIndex immediately. Let the
                outgoing sandbox card collapse, but disable actions at once. */}
            <Presence when={isLatestExchange() && !interruptMode()} exitMs={180}>
              {(phase) => (
                <SandboxMergePromptCard
                  exiting={phase() === "exit"}
                  sessionID={props.info.sessionID}
                  messageID={props.info.id}
                  changedFiles={summary().changedFiles}
                />
              )}
            </Presence>

            <div class="flex items-center gap-2 flex-wrap text-[12px] text-[var(--text-faint)]">
              <Show when={awaitingSession()}>
                <button
                  type="button"
                  data-testid="turn-dismiss-awaiting"
                  disabled={dismissingAwaiting()}
                  onClick={() => void onDismissAwaiting()}
                  title={t("leftNav.awaitingReplyBadge")}
                  class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-inset)]/60 px-2 py-0.5 text-[11.5px] font-medium text-[var(--text-secondary)] hover:border-[var(--warn-border)] hover:bg-[var(--warn-surface)] hover:text-[var(--warn-text)] disabled:opacity-50 transition-colors cursor-pointer"
                >
                  <Check size={11.5} class="shrink-0 text-[var(--warn)]" />
                  <span>{t("leftNav.dismissAwaitingReplyTooltip")}</span>
                </button>
              </Show>

              <Show when={showTruncatedControls()}>
                <span class="inline-flex items-center gap-1 font-medium text-[var(--warn-text)]">
                  <span class="font-mono text-[11px] leading-none">⏸</span>
                  <span>{t("timeline.turnTruncated")}</span>
                </span>
              </Show>

              <Show when={isLatestTurn() && showTruncatedControls() && !props.isSessionBusy}>
                <button
                  type="button"
                  disabled={resuming()}
                  onClick={() => void onResume()}
                  title={t("timeline.resumeTooltip")}
                  class="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[12px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] disabled:opacity-50 transition-colors cursor-pointer"
                >
                  <span class="text-[11px] leading-none">▶</span>
                  <span>{t("timeline.resume")}</span>
                </button>
                <button
                  type="button"
                  onClick={() => void retryLastUserPrompt(props.info.sessionID)}
                  class="inline-flex items-center gap-1 rounded-md px-2 py-0.5 text-[12px] text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer"
                >
                  <span>↺</span>
                  <span>{t("timeline.retryTask")}</span>
                </button>
              </Show>

              <div
                data-turn-hover-actions="true"
                class="hoxi-turn-hover-actions flex items-center gap-2"
              >
                <Show when={summary().finalText.length > 0 || summary().attachments.length > 0 || hasTelemetry()}>
                  <div class="flex items-center gap-1">
                    <Show when={summary().finalText.length > 0 || summary().attachments.length > 0}>
                      <ActionIconButton label={copied() ? t("common.copied") : t("common.copy")} onClick={() => void copyResponse()}>
                        <Show when={copied()} fallback={<Icon name="copy" size="small" />}>
                          <Icon name="check" size="small" class="text-[var(--ok-text)]" />
                        </Show>
                      </ActionIconButton>
                    </Show>
                    <Show when={summary().finalText.length > 0}>
                      <Show when={summary().replyText && canForwardReply(props.info.sessionID)}>
                        {/* Keep a tab stop in the faded toolbar; :focus-within reveals it. */}
                        <ActionIconButton class="visible" label={t("forward.title")} onClick={() =>
                          openForwardModal(props.info.sessionID, props.info.id, summary().replyText, summary().changedFiles)
                        }>
                          <Forward size={13} />
                        </ActionIconButton>
                      </Show>
                      <ActionIconButton label={downloaded() ? t("timeline.downloadedMarkdown") : t("timeline.downloadMarkdown")} onClick={downloadMarkdown}>
                        <Show when={downloaded()} fallback={<Icon name="download" size="small" />}>
                          <Icon name="check" size="small" class="text-[var(--ok-text)]" />
                        </Show>
                      </ActionIconButton>
                      <ActionIconButton label={t("share.shareTurnTooltip")} onClick={openShareImage}>
                        <ImageDown size={13} />
                      </ActionIconButton>
                      <Show when={surfaceMode() !== "work" && canDelegateFromSession(props.info.sessionID)}>
                        <ActionIconButton
                          label={t("delegation.actionDelegateFromTurn")}
                          onClick={() =>
                            openDelegationModal({
                              sourceSessionID: props.info.sessionID,
                              sourceMessageID: props.info.id,
                              initialContextNote: summary().finalText.slice(0, 2000),
                            })
                          }
                        >
                          <ArrowRightLeft size={13} />
                        </ActionIconButton>
                      </Show>
                    </Show>

                    <Show when={hasTelemetry()}>
                      <TurnTelemetryPopover
                        durationLabel={durationLabel()}
                        durationMs={Math.max(0, (summary().completed || 0) - (summary().created || 0))}
                        providerID={summary().providerID}
                        modelID={summary().modelID}
                        toolCount={summary().toolCount}
                        inputTokens={summary().inputTokens}
                        outputTokens={summary().outputTokens}
                        reasoningTokens={summary().reasoningTokens}
                        cacheReadTokens={summary().cacheReadTokens}
                        summaryTokens={summary().summaryTokens}
                        cost={summary().cost}
                        serviceTier={summary().serviceTier}
                      />
                    </Show>
                  </div>
                </Show>

                <Show when={timestampLabel()}>
                  <span
                    class="font-mono text-[12px] tabular-nums text-[var(--text-faint)]"
                    title={timestampTitle()}
                  >
                    {timestampLabel()}
                  </span>
                </Show>
              </div>
            </div>
          </div>
        </Show>
      )}
    </Show>
  );
}
