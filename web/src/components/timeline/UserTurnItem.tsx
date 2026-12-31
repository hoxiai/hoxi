// web/src/components/timeline/UserTurnItem.tsx
import { createMemo, createSignal, For, Index, onCleanup, Show } from "solid-js";
import type { MessagePart } from "../../services/sse-types";
import type { MessageTurn } from "../../store/workspace";
import {
  canForkSession,
  canRevertSession,
  copyMessageToClipboard,
  extractUserTurnAppMentions,
  extractUserTurnSubagent,
  forkFromMessage,
  formatContextPromptForClipboard,
  isMessagePendingSteer,
  isRecallingSteerMessage,
  openAttachmentContextMenu,
  openAttachmentInInspector,
  openImagePreview,
  parseCollabPrompt,
  recallPendingSteer,
  restoreUndeliveredSteerDraft,
  hasEditingQueuedPrompt,
  resolveTurnSkillStatus,
  revertToHere,
  sessionDirectory,
  workspace,
} from "../../store/workspace";
import { FileIcon, Icon } from "../icons";
import { DelegatedAppBadge } from "./AppMentionPill";
import { DelegatedAgentBadge } from "./DelegatedAgentBadge";
import {
  ActionIconButton,
  formatMessageTime,
  isAudioFilePart,
  isVideoFilePart,
  MediaAttachmentPlayer,
  UserTextPartView,
} from "./message-stream-parts";
import { t } from "../../i18n";

export function UserTurnItem(props: {
  turn: MessageTurn;
  index: number;
  globalIndex: number;
  allTurns: MessageTurn[];
  enterClass: string;
  isSessionBusy: boolean;
  isTaskActive: boolean;
  isHighlighted: boolean;
}) {
  const [copied, setCopied] = createSignal(false);
  const [recallFeedback, setRecallFeedback] = createSignal<"alreadyRunning" | "failed" | null>(null);
  let copyTimer: ReturnType<typeof setTimeout> | undefined;
  let feedbackTimer: ReturnType<typeof setTimeout> | undefined;
  let unmounted = false;

  onCleanup(() => {
    unmounted = true;
    if (copyTimer !== undefined) clearTimeout(copyTimer);
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
  });

  const turnSessionID = () => props.turn.info.sessionID || workspace.activeSessionID;
  const isPendingSteer = () => props.turn.info.steerDelivery !== "not_delivered" &&
    props.turn.info.steerDelivery !== "consumed" && isMessagePendingSteer(turnSessionID(), props.turn.info.id);
  const isRecalling = () => isRecallingSteerMessage(props.turn.info.id);

  const visibleRecallFeedback = () => {
    const fb = recallFeedback();
    if (!fb) return null;
    return !isPendingSteer() || fb === "failed" ? fb : null;
  };

  const showRecallFeedback = (kind: "alreadyRunning" | "failed", durationMs = 2500) => {
    if (unmounted) return;
    setRecallFeedback(kind);
    if (feedbackTimer !== undefined) clearTimeout(feedbackTimer);
    feedbackTimer = setTimeout(() => {
      feedbackTimer = undefined;
      setRecallFeedback(null);
    }, durationMs);
  };

  const onRecallSteer = async () => {
    const sid = turnSessionID();
    if (!sid || isRecalling()) return;
    try {
      const outcome = await recallPendingSteer(sid, props.turn.info.id);
      if (unmounted) return;
      if (outcome.alreadyConsumed) {
        showRecallFeedback("alreadyRunning", 2500);
      }
    } catch (err) {
      if (unmounted) return;
      console.error("recall steer failed:", err);
      showRecallFeedback("failed", 2800);
    }
  };

  const onCopyUserMessage = async () => {
    const rawText = props.turn.parts
      .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
      .map((p) => p.text)
      .join("\n")
      .trim();
    const text = formatContextPromptForClipboard(rawText);
    const sid = turnSessionID() || undefined;
    const dir = sessionDirectory(sid ?? null) || workspace.rootDir || undefined;
    const attachments = props.turn.parts
      .filter((p): p is Extract<MessagePart, { type: "file" }> => p.type === "file" && Boolean(p.url?.trim()))
      .map((p) => ({
        url: p.url,
        mime: p.mime,
        filename: p.filename,
        sourceSessionID: sid,
        sourceDirectory: dir,
      }));
    if (!text && attachments.length === 0) return;
    try {
      const ok = await copyMessageToClipboard({
        text,
        attachments,
        sourceSessionID: sid,
        sourceDirectory: dir,
      });
      if (!ok || unmounted) return;
      setCopied(true);
      if (copyTimer !== undefined) clearTimeout(copyTimer);
      copyTimer = setTimeout(() => {
        copyTimer = undefined;
        setCopied(false);
      }, 1600);
    } catch {
      /* ignore */
    }
  };

  const onForkFromMessage = async () => {
    const id = workspace.activeSessionID;
    if (!id) return;
    try {
      await forkFromMessage(id, props.turn.info.id);
    } catch (err) {
      console.error("fork failed:", err);
    }
  };

  const onRevertToMessage = async () => {
    const id = workspace.activeSessionID;
    if (!id) return;
    try {
      await revertToHere(id, props.turn.info.id);
    } catch (err) {
      console.error("revert failed:", err);
    }
  };

  const collabRole = createMemo(() => {
    for (const part of props.turn.parts) {
      if (part.type === "text" && part.text) {
        const parsed = parseCollabPrompt(part.text);
        if (parsed) return parsed.role;
      }
    }
    return null;
  });

  const bubbleClass = () => {
    const role = collabRole();
    const pendingCls = isPendingSteer()
      ? " border-dashed border-[var(--accent-primary)]/60"
      : "";
    if (role === "pm") {
      return `max-w-[88%] rounded-2xl border border-[var(--violet-border)]/80 border-l-[3px] border-l-[var(--violet-text)]/70 bg-[var(--violet-surface)]/80 px-3.5 py-2.5 space-y-2${pendingCls}`;
    }
    if (role === "op") {
      return `max-w-[88%] rounded-2xl border border-[var(--accent-border)]/85 border-l-[3px] border-l-[var(--accent-primary)]/80 bg-[var(--accent-surface)]/80 px-3.5 py-2.5 space-y-2${pendingCls}`;
    }
    if (role === "qa") {
      return `max-w-[88%] rounded-2xl border border-[var(--warn-border)]/80 border-l-[3px] border-l-[var(--warn-text)]/75 bg-[var(--warn-surface)]/70 px-3.5 py-2.5 space-y-2${pendingCls}`;
    }
    if (isPendingSteer()) {
      return "max-w-[88%] rounded-2xl border border-dashed border-[var(--accent-primary)]/60 bg-[var(--accent-surface)]/85 px-3.5 py-2.5 space-y-2";
    }
    return "max-w-[88%] rounded-2xl border border-[var(--accent-border)]/75 bg-[var(--accent-surface)] px-3.5 py-2.5 space-y-2";
  };

  const delegatedSubagent = createMemo(() => extractUserTurnSubagent(props.turn.parts));
  const delegatedApps = createMemo(() => extractUserTurnAppMentions(props.turn.parts));

  const turnSkillStatus = createMemo(() =>
    resolveTurnSkillStatus(props.allTurns, props.globalIndex, props.isSessionBusy)
  );

  return (
    <div
      data-turn-id={props.turn.info.id}
      data-pending-steer={isPendingSteer() ? "true" : undefined}
      class={`${props.enterClass}group/turn flex flex-col items-end rounded-xl transition-colors ${
        props.index === 0 ? "mt-0" : "mt-6"
      } ${
        props.isHighlighted
          ? "ring-2 ring-[var(--accent-primary)] p-1.5"
          : ""
      }`}
    >
      <div class={bubbleClass()}>
        <Show when={Boolean(delegatedSubagent()) || delegatedApps().length > 0 || Boolean(turnSkillStatus())}>
          <div class="flex flex-wrap items-center gap-1.5">
            <Show when={delegatedSubagent()}>
              {(sub) => (
                <DelegatedAgentBadge
                  agent={sub().id}
                  readOnly={sub().readOnly}
                  model={sub().model}
                  size="sm"
                />
              )}
            </Show>
            <For each={delegatedApps()}>
              {(appId) => <DelegatedAppBadge appId={appId} size="sm" />}
            </For>
            <Show when={turnSkillStatus()}>
              {(skillInfo) => {
                const statusLabel = () => {
                  const st = skillInfo().status;
                  const name = skillInfo().skill.name;
                  switch (st) {
                    case "requested":
                      return `${name} · ${t("skills.statusRequested")}`;
                    case "loading":
                      return `${name} · ${t("skills.statusLoading")}`;
                    case "loaded":
                      return `${name} · ${t("skills.statusLoaded")}`;
                    case "error":
                      return `${name} · ${t("skills.statusError")}`;
                    case "unconfirmed":
                      return `${name} · ${t("skills.statusUnconfirmed")}`;
                  }
                };
                const statusClass = () => {
                  switch (skillInfo().status) {
                    case "loaded":
                      return "border-emerald-500/30 bg-emerald-500/10 text-emerald-500";
                    case "error":
                      return "border-[var(--danger-border)] bg-[var(--danger-surface)] text-[var(--danger-text)]";
                    case "unconfirmed":
                      return "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-muted)]";
                    default:
                      return "border-[var(--accent-border)] bg-[var(--bg-panel)]/85 text-[var(--accent-text)]";
                  }
                };
                return (
                  <span
                    class={`inline-flex items-center gap-1.5 rounded-md border px-2 py-0.5 font-mono text-[11px] font-medium ${statusClass()}`}
                  >
                    <Icon name="brain" size="small" class="shrink-0" />
                    <span>{statusLabel()}</span>
                  </span>
                );
              }}
            </Show>
          </div>
        </Show>
        <Index each={props.turn.parts}>
          {(part) => (
            <>
              <Show when={part().type === "file"}>
                {(() => {
                  const fp = part() as Extract<MessagePart, { type: "file" }>;
                  const isImg =
                    (fp.mime || "").toLowerCase().startsWith("image/") ||
                    /^data:image\//i.test(fp.url || "") ||
                    /\.(png|jpe?g|webp|gif|bmp|tiff?|svg|heic|heif|avif)$/i.test(
                      fp.filename || ""
                    );
                  const extLabel =
                    (fp.mime || "").toLowerCase() === "application/pdf" ||
                    /\.pdf$/i.test(fp.filename || "")
                      ? "PDF"
                      : ((fp.filename || "").split(".").pop() || "FILE")
                          .toUpperCase()
                          .slice(0, 4);
                  const isSheet =
                    /\.(xlsx|xls|ods|csv|tsv)$/i.test(fp.filename || "") ||
                    (fp.mime || "").includes("spreadsheet") ||
                    (fp.mime || "").includes("excel") ||
                    (fp.mime || "").includes("csv");
                  const isMedia = !isImg && (isAudioFilePart(fp) || isVideoFilePart(fp));
                  const badgeColor = isSheet
                    ? "text-emerald-500"
                    : extLabel === "PDF"
                      ? "text-rose-500"
                      : "text-[var(--accent-primary)]";
                  return (
                    <Show
                      when={isImg}
                      fallback={
                        <Show
                          when={isMedia}
                          fallback={
                            <a
                              data-part-id={fp.id}
                              href={fp.url}
                              target="_blank"
                              rel="noreferrer"
                              download={fp.filename || "attachment"}
                              onContextMenu={(e) =>
                                openAttachmentContextMenu(e, {
                                  kind: "file",
                                  src: fp.url,
                                  filename: fp.filename,
                                  mime: fp.mime,
                                  sessionID: turnSessionID() || undefined,
                                  directory: sessionDirectory(turnSessionID()) || workspace.rootDir || undefined,
                                })
                              }
                              onClick={(e) => {
                                if (e.metaKey || e.ctrlKey || e.shiftKey || e.altKey) return;
                                if (openAttachmentInInspector(fp.url, fp.filename)) {
                                  e.preventDefault();
                                }
                              }}
                              class="inline-flex items-center gap-2 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-primary)] hover:border-[var(--accent-border)] transition-colors max-w-[260px]"
                            >
                              <FileIcon
                                node={{
                                  path: fp.filename || "file.txt",
                                  type: "file",
                                }}
                                class="h-4 w-4 shrink-0"
                              />
                              <span class="truncate font-mono text-[12px]">
                                {fp.filename || "attachment"}
                              </span>
                              <span class={`ml-auto shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] font-semibold ${badgeColor}`}>
                                {extLabel}
                              </span>
                            </a>
                          }
                        >
                          <MediaAttachmentPlayer part={fp} compact />
                        </Show>
                      }
                    >
                      <button
                        type="button"
                        data-part-id={fp.id}
                        onClick={() =>
                          openImagePreview({
                            src: fp.url,
                            alt: fp.filename || "attachment",
                            filename: fp.filename,
                          })
                        }
                        onContextMenu={(e) =>
                          openAttachmentContextMenu(e, {
                            kind: "image",
                            src: fp.url,
                            filename: fp.filename,
                            mime: fp.mime,
                            sessionID: turnSessionID() || undefined,
                            directory: sessionDirectory(turnSessionID()) || workspace.rootDir || undefined,
                            onPreview: () =>
                              openImagePreview({
                                src: fp.url,
                                alt: fp.filename || "attachment",
                                filename: fp.filename,
                              }),
                          })
                        }
                        title={t("timeline.previewImageTooltip")}
                        class="block max-w-[260px] overflow-hidden rounded-lg border border-[var(--border-subtle)] cursor-zoom-in transition-colors hover:border-[var(--accent-border)]"
                      >
                        <img
                          src={fp.url}
                          alt={fp.filename || "attachment"}
                          class="max-h-48 w-auto object-contain block"
                        />
                      </button>
                    </Show>
                  );
                })()}
              </Show>
              <Show when={part().type === "text"}>
                <UserTextPartView
                  part={part() as Extract<MessagePart, { type: "text" }>}
                  forceExpand={props.isHighlighted}
                />
              </Show>
            </>
          )}
        </Index>
      </div>

      {/* User Message Pending Steer Bar / Hover Actions & Metadata */}
      <div
        data-turn-hover-actions="true"
        data-visible={
          isPendingSteer() || recallFeedback() || props.turn.info.steerDelivery === "not_delivered"
            ? "true"
            : undefined
        }
        class="hoxi-turn-hover-actions mt-1 flex flex-wrap items-center justify-end gap-1.5 px-1 text-[12px] text-[var(--text-faint)]"
      >
        <Show when={isPendingSteer()}>
          <span
            data-testid="pending-steer-badge"
            class="inline-flex items-center gap-1.5 rounded-full border border-[var(--accent-border)]/75 bg-[var(--accent-surface)]/80 px-2 py-0.5 text-[11px] font-medium text-[var(--accent-text)]"
          >
            <span class="h-1.5 w-1.5 rounded-full bg-[var(--accent-primary)] animate-pulse" />
            <span>
              {props.turn.info.steerMode === "append"
                ? t("timeline.steerAppendPendingBadge")
                : t("timeline.steerPendingBadge")}
            </span>
          </span>
          <button
            type="button"
            data-action="recall-steer"
            disabled={isRecalling()}
            title={t("timeline.recallSteerTooltip")}
            onClick={() => void onRecallSteer()}
            class="inline-flex items-center gap-1 rounded-full border border-[var(--accent-border)]/80 bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] font-medium text-[var(--accent-text)] hover:border-[var(--accent-primary)]/65 hover:bg-[var(--accent-surface)] disabled:cursor-not-allowed disabled:opacity-55 transition-colors cursor-pointer"
          >
            <Icon name="arrow-undo-down" size="small" class="shrink-0" />
            <span>
              {isRecalling()
                ? t("timeline.recallingSteerBtn")
                : t("timeline.recallSteerBtn")}
            </span>
          </button>
        </Show>

        <Show when={props.turn.info.steerDelivery === "not_delivered"}>
          <span class="px-1 text-[11px] text-[var(--danger-text)]">{t("timeline.steerNotDelivered")}</span>
          <button
            type="button"
            disabled={hasEditingQueuedPrompt(turnSessionID())}
            onClick={() => restoreUndeliveredSteerDraft(props.turn.info.sessionID, props.turn.info.id)}
            class="rounded-full border border-[var(--border-default)] px-2 py-0.5 text-[11px] hover:bg-[var(--accent-surface)] disabled:opacity-55"
          >
            {t("timeline.restoreSteerDraft")}
          </button>
        </Show>

        <Show when={visibleRecallFeedback()}>
          {(feedback) => (
            <span
              data-testid="recall-steer-feedback"
              class={`mr-1 text-[11px] ${
                feedback() === "failed"
                  ? "text-[var(--danger-text)]"
                  : "text-[var(--text-muted)]"
              }`}
            >
              {feedback() === "failed"
                ? t("timeline.recallSteerFailed")
                : t("timeline.recallSteerAlreadyRunning")}
            </span>
          )}
        </Show>

        <Show when={!isPendingSteer() && formatMessageTime(props.turn.info.time?.created)}>
          <span class="mr-1 font-mono text-[12px]">{formatMessageTime(props.turn.info.time?.created)}</span>
        </Show>

        <ActionIconButton
          label={copied() ? t("common.copied") : t("common.copy")}
          onClick={() => void onCopyUserMessage()}
        >
          <Show
            when={copied()}
            fallback={<Icon name="copy" size="small" />}
          >
            <Icon name="check" size="small" class="text-[var(--ok-text)]" />
          </Show>
        </ActionIconButton>

        <Show when={props.isTaskActive && !isPendingSteer()}>
          <ActionIconButton
            disabled={!canForkSession(workspace.activeSessionID)}
            label={
              !canForkSession(workspace.activeSessionID)
                ? t("timeline.runnerFeatureUnsupported")
                : t("timeline.forkBtn")
            }
            onClick={() => void onForkFromMessage()}
          >
            <Icon name="fork" size="small" />
          </ActionIconButton>

          <ActionIconButton
            disabled={!canRevertSession(workspace.activeSessionID)}
            variant="warn"
            label={
              !canRevertSession(workspace.activeSessionID)
                ? props.isSessionBusy
                  ? t("timeline.revertWhileBusy")
                  : t("timeline.runnerFeatureUnsupported")
                : t("timeline.revertBtn")
            }
            onClick={() => void onRevertToMessage()}
          >
            <Icon name="arrow-undo-down" size="small" />
          </ActionIconButton>
        </Show>
      </div>
    </div>
  );
}
