// web/src/components/delegation/DelegationSessionBanner.tsx
// Sticky bidirectional cross-workspace link strip shown at the top of a session
// timeline when the conversation was delegated from another workspace (incoming)
// or has delegated tasks out to other workspaces (outgoing).
import { createEffect, createMemo, createSignal, For, Match, Show, Switch } from "solid-js";
import {
  AlertCircle,
  ArrowLeft,
  ArrowRightLeft,
  Check,
  CheckCircle2,
  CornerUpLeft,
  ExternalLink,
  GitBranch,
  LoaderCircle,
  MessageCircleQuestion,
  Plus,
  Unlink,
  X,
} from "lucide-solid";
import { t } from "../../i18n";
import {
  bringDelegationResultBack,
  canDelegateFromSession,
  effectiveDelegationStatus,
  flushPendingDelegationComposerFill,
  getSessionDelegations,
  isSessionBusy,
  jumpToDelegationSession,
  loadSessionDelegations,
  openDelegationModal,
  resolveParentSessionID,
  sessionsWithPendingPermission,
  unlinkDelegation,
  workspace,
  type DelegationItem,
  type EffectiveDelegationStatus,
} from "../../store/workspace";
import { isWorkSurface } from "../layout/surface-extension";
import { extractVisibleAssistantText } from "../timeline/context-activity-parts";

// Bounded per-session selection state (FIFO cap 64) so remounts preserve the
// currently inspected outgoing delegation without leaking unbounded memory.
const MAX_UI_ENTRIES = 64;
const expandedOutgoingBySession = new Map<string, string>();
const expandedIncomingContextBySession = new Map<string, boolean>();

function rememberBounded<T>(map: Map<string, T>, key: string, value: T): void {
  if (map.has(key)) map.delete(key);
  map.set(key, value);
  while (map.size > MAX_UI_ENTRIES) {
    const oldest = map.keys().next().value;
    if (oldest !== undefined) map.delete(oldest);
  }
}

function statusLabel(status: EffectiveDelegationStatus): string {
  switch (status) {
    case "approval":
      return t("delegation.statusApproval");
    case "running":
      return t("delegation.statusRunning");
    case "awaiting":
      return t("delegation.statusAwaiting");
    case "error":
      return t("delegation.statusError");
    default:
      return t("delegation.statusCompleted");
  }
}

function DelegationStatusIcon(props: { status: EffectiveDelegationStatus }) {
  return (
    <Switch fallback={<CheckCircle2 size={11.5} class="shrink-0 text-[var(--ok-text)]" />}>
      <Match when={props.status === "approval"}>
        <span
          class="h-2 w-2 shrink-0 rounded-full bg-[var(--warn)] animate-pulse"
          title={t("delegation.statusApproval")}
        />
      </Match>
      <Match when={props.status === "running"}>
        <LoaderCircle size={11.5} class="shrink-0 animate-spin text-[var(--accent-primary)]" />
      </Match>
      <Match when={props.status === "awaiting"}>
        <MessageCircleQuestion size={11.5} class="shrink-0 text-[var(--warn-text)]" />
      </Match>
      <Match when={props.status === "error"}>
        <AlertCircle size={11.5} class="shrink-0 text-[var(--danger-text)]" />
      </Match>
    </Switch>
  );
}

function latestAssistantReplyForSession(sessionID: string): string {
  const turns = workspace.messagesBySession[sessionID] ?? [];
  for (let i = turns.length - 1; i >= 0; i--) {
    const turn = turns[i];
    if (turn.info.role !== "assistant") continue;
    const chunks = turn.parts
      .filter((p): p is Extract<typeof p, { type: "text" }> => p.type === "text")
      .map((p) => extractVisibleAssistantText(p.text).trim())
      .filter(Boolean);
    if (chunks.length > 0) {
      return chunks.join("\n\n").slice(0, 2400);
    }
  }
  return "";
}

export function DelegationSessionBanner() {
  const [selectionRev, setSelectionRev] = createSignal(0);
  const [sendingBackID, setSendingBackID] = createSignal<string | null>(null);
  const [unlinkingID, setUnlinkingID] = createSignal<string | null>(null);

  const activeID = () => workspace.activeSessionID;
  const isChildSubagent = createMemo(() => Boolean(resolveParentSessionID(activeID())));

  // Load delegations whenever the active root code session changes.
  createEffect(() => {
    const sid = activeID();
    if (!sid || isWorkSurface() || isChildSubagent()) return;
    void loadSessionDelegations(sid);
  });

  // Deliver any queued cross-workspace result into the composer once navigation lands.
  createEffect(() => {
    void workspace.activeSessionID;
    void workspace.bootstrappingSessions;
    flushPendingDelegationComposerFill();
  });

  const data = createMemo(() => {
    const sid = activeID();
    if (!sid || isWorkSurface() || isChildSubagent()) return undefined;
    return getSessionDelegations(sid);
  });

  const incoming = createMemo(() => data()?.incoming ?? null);
  const outgoing = createMemo(() => data()?.outgoing ?? []);
  const pendingAttention = createMemo(() => sessionsWithPendingPermission());

  const selectedOutgoingID = createMemo(() => {
    void selectionRev();
    const sid = activeID();
    if (!sid) return "";
    const remembered = expandedOutgoingBySession.get(sid) ?? "";
    if (!remembered) return "";
    return outgoing().some((item) => item.id === remembered) ? remembered : "";
  });

  const selectedOutgoing = createMemo(() => {
    const id = selectedOutgoingID();
    return id ? outgoing().find((item) => item.id === id) ?? null : null;
  });

  const incomingContextOpen = createMemo(() => {
    void selectionRev();
    const sid = activeID();
    return Boolean(sid && expandedIncomingContextBySession.get(sid));
  });

  const toggleOutgoing = (delegationID: string) => {
    const sid = activeID();
    if (!sid) return;
    const next = selectedOutgoingID() === delegationID ? "" : delegationID;
    if (next) {
      rememberBounded(expandedOutgoingBySession, sid, next);
    } else {
      expandedOutgoingBySession.delete(sid);
    }
    setSelectionRev((n) => n + 1);
  };

  const toggleIncomingContext = () => {
    const sid = activeID();
    if (!sid) return;
    rememberBounded(expandedIncomingContextBySession, sid, !incomingContextOpen());
    setSelectionRev((n) => n + 1);
  };

  const onBringResultBack = async (item: DelegationItem) => {
    if (sendingBackID()) return;
    setSendingBackID(item.id);
    try {
      const preferred =
        item.targetSessionID === activeID()
          ? latestAssistantReplyForSession(item.targetSessionID)
          : "";
      await bringDelegationResultBack(item, preferred);
    } finally {
      setSendingBackID(null);
    }
  };

  const onUnlink = async (item: DelegationItem) => {
    if (unlinkingID()) return;
    setUnlinkingID(item.id);
    try {
      await unlinkDelegation(item);
      const sid = activeID();
      if (sid && expandedOutgoingBySession.get(sid) === item.id) {
        expandedOutgoingBySession.delete(sid);
        setSelectionRev((n) => n + 1);
      }
    } finally {
      setUnlinkingID(null);
    }
  };

  const hasAny = createMemo(() => Boolean(incoming() || outgoing().length > 0));

  return (
    <Show when={hasAny()}>
      <div
        data-delegation-session-banner
        class="border-b border-[var(--border-subtle)] bg-[var(--bg-elevated)]/90 backdrop-blur-md text-[12px]"
      >
        {/* Incoming bar (Target Session B showing origin Workspace A) */}
        <Show when={incoming()}>
          {(item) => {
            const sourceWorkspace = () =>
              item().sourceWorkspaceName || item().sourceDirectory;
            const originLabel = () =>
              item().sourceSessionTitle
                ? t("delegation.incomingOrigin", {
                    workspace: sourceWorkspace(),
                    session: item().sourceSessionTitle || "",
                  })
                : t("delegation.incomingOriginWorkspaceOnly", {
                    workspace: sourceWorkspace(),
                  });
            const canSendBack = () =>
              !item().sourceMissing &&
              !isSessionBusy(item().targetSessionID) &&
              Boolean(
                item().resultSummary ||
                  latestAssistantReplyForSession(item().targetSessionID)
              );
            return (
              <div class="px-5 py-1.5">
                <div class="flex items-center justify-between gap-2.5 flex-wrap">
                  <div class="flex items-center gap-2 min-w-0 flex-1 overflow-hidden">
                    <span class="inline-flex shrink-0 items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2 py-0.5 text-[11px] font-semibold leading-none text-[var(--accent-primary)]">
                      <ArrowRightLeft size={10.5} class="shrink-0" />
                      <span>{t("delegation.incomingBadge")}</span>
                    </span>

                    <button
                      type="button"
                      disabled={item().sourceMissing}
                      onClick={() =>
                        jumpToDelegationSession(
                          item().sourceSessionID,
                          item().sourceDirectory,
                          item().sourceMessageID,
                          item().sourceProjectID
                        )
                      }
                      title={originLabel()}
                      class="inline-flex items-center gap-1.5 min-w-0 rounded-md px-1.5 py-0.5 text-[12px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] disabled:opacity-50 disabled:cursor-not-allowed transition-colors cursor-pointer"
                    >
                      <span
                        class="h-2 w-2 shrink-0 rounded-full"
                        style={{
                          background: item().sourceWorkspaceColor || "var(--accent-primary)",
                        }}
                      />
                      <span class="truncate">{originLabel()}</span>
                    </button>

                    <Show when={item().sourceMissing}>
                      <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10.5px] text-[var(--text-faint)]">
                        {t("delegation.sourceMissing")}
                      </span>
                    </Show>

                    <Show when={item().sentBackAt}>
                      <span class="inline-flex shrink-0 items-center gap-1 rounded-md border border-[var(--ok-border)]/60 bg-[var(--ok-surface)]/70 px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--ok-text)]">
                        <Check size={10} />
                        <span>{t("delegation.sentBackBadge")}</span>
                      </span>
                    </Show>

                    <Show when={item().contextNote}>
                      <button
                        type="button"
                        onClick={toggleIncomingContext}
                        class="shrink-0 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-0.5 text-[11px] text-[var(--text-secondary)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                      >
                        {t("delegation.incomingContextToggle")}
                      </button>
                    </Show>
                  </div>

                  <div class="flex shrink-0 items-center gap-1.5">
                    <Show when={canSendBack()}>
                      <button
                        type="button"
                        data-delegation-send-back
                        disabled={sendingBackID() === item().id}
                        onClick={() => void onBringResultBack(item())}
                        class="inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2 py-0.5 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
                      >
                        <CornerUpLeft size={11} class="shrink-0" />
                        <span>
                          {t("delegation.sendResultBack", { workspace: sourceWorkspace() })}
                        </span>
                      </button>
                    </Show>

                    <Show when={!item().sourceMissing}>
                      <button
                        type="button"
                        data-delegation-jump-source
                        onClick={() =>
                          jumpToDelegationSession(
                            item().sourceSessionID,
                            item().sourceDirectory,
                            item().sourceMessageID,
                            item().sourceProjectID
                          )
                        }
                        class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] hover:border-[var(--accent-border)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                      >
                        <ArrowLeft size={11} class="shrink-0" />
                        <span>{t("delegation.jumpToSource")}</span>
                      </button>
                    </Show>

                    <button
                      type="button"
                      disabled={unlinkingID() === item().id}
                      onClick={() => void onUnlink(item())}
                      title={t("delegation.unlinkTooltip")}
                      aria-label={t("delegation.unlinkButton")}
                      class="inline-flex h-6 w-6 items-center justify-center rounded-md text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                    >
                      <Unlink size={11.5} />
                    </button>
                  </div>
                </div>

                <Show when={incomingContextOpen() && item().contextNote}>
                  <div class="mt-2 max-h-32 overflow-y-auto whitespace-pre-wrap rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-2 font-mono text-[11px] leading-relaxed text-[var(--text-secondary)]">
                    {item().contextNote}
                  </div>
                </Show>
              </div>
            );
          }}
        </Show>

        {/* Outgoing strip (Source Session A showing delegated Target Workspaces) */}
        <Show when={outgoing().length > 0}>
          <div class="px-5 py-1.5">
            <div class="flex items-center gap-1.5 flex-wrap">
              <span class="inline-flex shrink-0 items-center gap-1 text-[11px] font-medium text-[var(--text-muted)] mr-0.5">
                <ArrowRightLeft size={11.5} class="text-[var(--accent-primary)]" />
                <span>
                  {outgoing().length > 1
                    ? t("delegation.outgoingCount", { count: outgoing().length })
                    : t("delegation.outgoingLabel")}
                </span>
              </span>

              <For each={outgoing()}>
                {(item) => {
                  const status = createMemo(() =>
                    effectiveDelegationStatus(item, pendingAttention())
                  );
                  const active = () => selectedOutgoingID() === item.id;
                  const targetName = () => item.targetWorkspaceName || item.targetDirectory;
                  return (
                    <button
                      type="button"
                      data-delegation-pill={item.id}
                      onClick={() => toggleOutgoing(item.id)}
                      title={`${targetName()} · ${item.targetSessionTitle || item.title} (${statusLabel(status())})`}
                      class={`inline-flex max-w-[260px] items-center gap-1.5 rounded-full border px-2.5 py-0.5 text-[11.5px] transition-colors cursor-pointer ${
                        active()
                          ? "border-[var(--accent-border)] bg-[var(--accent-surface)] text-[var(--text-primary)]"
                          : "border-[var(--border-subtle)] bg-[var(--bg-panel)] text-[var(--text-secondary)] hover:border-[var(--border-strong)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      <DelegationStatusIcon status={status()} />
                      <span
                        class="h-1.5 w-1.5 shrink-0 rounded-full"
                        style={{
                          background: item.targetWorkspaceColor || "var(--accent-primary)",
                        }}
                      />
                      <span class="shrink-0 font-medium text-[var(--text-primary)]">
                        {targetName()}
                      </span>
                      <span class="truncate text-[var(--text-muted)]">
                        · {item.targetSessionTitle || item.title}
                      </span>
                      <Show when={item.sentBackAt}>
                        <Check size={10.5} class="shrink-0 text-[var(--ok-text)]" />
                      </Show>
                    </button>
                  );
                }}
              </For>

              <Show when={canDelegateFromSession(activeID())}>
                <button
                  type="button"
                  onClick={() => openDelegationModal()}
                  title={t("delegation.actionDelegateToWorkspace")}
                  aria-label={t("delegation.actionDelegateToWorkspace")}
                  class="inline-flex h-5 w-5 items-center justify-center rounded-full border border-dashed border-[var(--border-subtle)] text-[var(--text-muted)] hover:border-[var(--accent-border)] hover:text-[var(--accent-primary)] transition-colors cursor-pointer"
                >
                  <Plus size={11} />
                </button>
              </Show>
            </div>

            {/* Expandable preview card for the selected outgoing delegation */}
            <Show when={selectedOutgoing()}>
              {(item) => {
                const status = createMemo(() =>
                  effectiveDelegationStatus(item(), pendingAttention())
                );
                const targetName = () =>
                  item().targetWorkspaceName || item().targetDirectory;
                return (
                  <div
                    data-delegation-detail={item().id}
                    class="mt-2 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] p-3 shadow-xs space-y-2"
                  >
                    <div class="flex items-start justify-between gap-2">
                      <div class="min-w-0 flex-1 space-y-0.5">
                        <div class="flex items-center gap-1.5 flex-wrap">
                          <span
                            class="h-2 w-2 shrink-0 rounded-full"
                            style={{
                              background:
                                item().targetWorkspaceColor || "var(--accent-primary)",
                            }}
                          />
                          <span class="font-semibold text-[var(--text-primary)]">
                            {targetName()}
                          </span>
                          <span class="text-[var(--text-muted)] truncate">
                            · {item().targetSessionTitle || item().title}
                          </span>
                          <span class="inline-flex items-center gap-1 rounded-md bg-[var(--bg-inset)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--text-secondary)]">
                            <DelegationStatusIcon status={status()} />
                            <span>{statusLabel(status())}</span>
                          </span>
                          <Show when={item().sandboxMode === "worktree"}>
                            <span class="inline-flex items-center gap-0.5 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[10px] text-[var(--text-faint)]">
                              <GitBranch size={9.5} />
                              <span>worktree</span>
                            </span>
                          </Show>
                          <Show when={item().sentBackAt}>
                            <span class="inline-flex items-center gap-0.5 rounded bg-[var(--ok-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--ok-text)]">
                              <Check size={10} />
                              <span>{t("delegation.sentBackBadge")}</span>
                            </span>
                          </Show>
                        </div>
                      </div>

                      <button
                        type="button"
                        onClick={() => toggleOutgoing(item().id)}
                        aria-label={t("common.close")}
                        class="inline-flex h-5 w-5 shrink-0 items-center justify-center rounded text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                      >
                        <X size={12} />
                      </button>
                    </div>

                    <Show when={item().error}>
                      <div class="rounded-lg border border-[var(--danger-border)]/70 bg-[var(--danger-surface)]/70 px-2.5 py-1.5 text-[11.5px] text-[var(--danger-text)]">
                        {item().error}
                      </div>
                    </Show>

                    <div class="space-y-1">
                      <div class="text-[10.5px] font-medium text-[var(--text-faint)]">
                        {t("delegation.summaryHeading", { workspace: targetName() })}
                      </div>
                      <Show
                        when={item().resultSummary}
                        fallback={
                          <div class="rounded-lg bg-[var(--bg-inset)] px-2.5 py-2 text-[11.5px] text-[var(--text-faint)]">
                            {item().targetMissing
                              ? t("delegation.targetMissing")
                              : t("delegation.summaryPending")}
                          </div>
                        }
                      >
                        <div class="max-h-36 overflow-y-auto whitespace-pre-wrap break-words rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-inset)] px-2.5 py-2 text-[11.5px] leading-relaxed text-[var(--text-secondary)]">
                          {item().resultSummary}
                        </div>
                      </Show>
                    </div>

                    <div class="flex items-center justify-between gap-2 pt-0.5 flex-wrap">
                      <div class="flex items-center gap-1.5 flex-wrap">
                        <Show when={!item().targetMissing}>
                          <button
                            type="button"
                            data-delegation-jump-target
                            onClick={() =>
                              jumpToDelegationSession(
                                item().targetSessionID,
                                item().targetDirectory,
                                undefined,
                                item().targetProjectID
                              )
                            }
                            class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--text-primary)] hover:border-[var(--accent-border)] transition-colors cursor-pointer"
                          >
                            <ExternalLink size={11.5} />
                            <span>
                              {t("delegation.jumpToTarget", { workspace: targetName() })}
                            </span>
                          </button>
                        </Show>

                        <Show when={item().resultSummary || status() === "completed"}>
                          <button
                            type="button"
                            data-delegation-insert-result
                            disabled={sendingBackID() === item().id}
                            onClick={() => void onBringResultBack(item())}
                            class="inline-flex items-center gap-1 rounded-md border border-[var(--accent-border)] bg-[var(--accent-surface)] px-2.5 py-1 text-[11.5px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-50 transition-opacity cursor-pointer"
                          >
                            <CornerUpLeft size={11.5} />
                            <span>{t("delegation.insertResultIntoComposer")}</span>
                          </button>
                        </Show>
                      </div>

                      <button
                        type="button"
                        disabled={unlinkingID() === item().id}
                        onClick={() => void onUnlink(item())}
                        title={t("delegation.unlinkTooltip")}
                        class="inline-flex items-center gap-1 rounded-md px-2 py-1 text-[11px] text-[var(--text-faint)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                      >
                        <Unlink size={11} />
                        <span>{t("delegation.unlinkButton")}</span>
                      </button>
                    </div>
                  </div>
                );
              }}
            </Show>
          </div>
        </Show>
      </div>
    </Show>
  );
}
