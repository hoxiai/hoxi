// web/src/components/approval/QuickApprovalPopover.tsx
// In-place quick review popover anchored beside the left sidebar so users can
// inspect full approval context and decide without leaving their active session.
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { Portal } from "solid-js/web";
import {
  AlertTriangle,
  ArrowUpRight,
  Bot,
  ChevronLeft,
  ChevronRight,
  Folder,
  HelpCircle,
  X,
} from "lucide-solid";
import { Presence } from "../motion/Presence";
import ApprovalGateCard from "./ApprovalGateCard";
import { extractPlanPreview } from "./plan-consent-preview";
import {
  appSettings,
  collectActionableAttentionItems,
  findCachedSessionByID,
  isDestructivePermissionRequest,
  isPlaceholderSessionTitle,
  leftNavOpen,
  openSessionDeepLink,
  parseCollabSessionTitle,
  resolveRootSessionID,
  resolveSubagentTitle,
  stripWorktreePath,
  workspace,
  workspaceDisplayName,
  workspaceIdentityColor,
  type PendingAttentionItem,
} from "../../store/workspace";
import { t } from "../../i18n";

export interface QuickApprovalScope {
  surface?: "code" | "work";
  sessionID?: string;
  unfocusedOnly?: boolean;
}

interface QuickApprovalTarget {
  anchor: HTMLElement;
  scope: QuickApprovalScope;
  scopeKey: string;
}

const POPOVER_GAP_PX = 10;
const VIEWPORT_MARGIN_PX = 12;

const [popoverTarget, setPopoverTarget] = createSignal<QuickApprovalTarget | null>(null);
const [selectedItemKey, setSelectedItemKey] = createSignal<string | null>(null);

function makeScopeKey(scope: QuickApprovalScope = {}): string {
  return `${scope.surface ?? ""}|${scope.sessionID?.trim() ?? ""}|${scope.unfocusedOnly ? "1" : "0"}`;
}

export function openQuickApprovalPopover(
  anchor: HTMLElement,
  scope: QuickApprovalScope = {}
): void {
  const scopeKey = makeScopeKey(scope);
  setSelectedItemKey(null);
  setPopoverTarget({ anchor, scope, scopeKey });
}

export function toggleQuickApprovalPopover(
  anchor: HTMLElement,
  scope: QuickApprovalScope = {}
): void {
  const scopeKey = makeScopeKey(scope);
  const current = popoverTarget();
  if (current && current.scopeKey === scopeKey && current.anchor === anchor) {
    setPopoverTarget(null);
    return;
  }
  setSelectedItemKey(null);
  setPopoverTarget({ anchor, scope, scopeKey });
}

export function closeQuickApprovalPopover(): void {
  setPopoverTarget(null);
}

export function isQuickApprovalPopoverOpen(scope?: QuickApprovalScope): boolean {
  const current = popoverTarget();
  if (!current) return false;
  if (!scope) return true;
  return current.scopeKey === makeScopeKey(scope);
}

function QuestionPreviewCard(props: {
  item: Extract<PendingAttentionItem, { kind: "question" }>;
  onJump: () => void;
}) {
  const questions = createMemo(() => props.item.request.questions ?? []);
  const firstQuestion = createMemo(() => questions()[0]);
  const plan = createMemo(() => extractPlanPreview(props.item.request.plan));
  const extraCount = createMemo(() => Math.max(0, questions().length - 1));

  return (
    <div class="rounded-xl border border-[var(--accent-border)] bg-[var(--bg-elevated)] overflow-hidden shadow-sm">
      <div class="flex items-center gap-2 px-3.5 py-2 border-b border-[var(--border-subtle)] bg-[var(--accent-surface)]/45">
        <HelpCircle size={14} class="text-[var(--accent-primary)] shrink-0" />
        <span class="text-[12px] font-semibold text-[var(--text-primary)] truncate">
          {plan() ? t("approval.planConsentTitle") : t("approval.questionTitle")}
        </span>
      </div>

      <div class="px-3.5 py-2.5 space-y-2">
        <Show when={plan()?.title}>
          <div class="text-[12px] font-medium text-[var(--text-primary)] leading-snug">
            {plan()!.title}
          </div>
        </Show>

        <Show when={firstQuestion()}>
          {(q) => (
            <div class="space-y-1.5">
              <p class="text-[12.5px] font-medium text-[var(--text-primary)] leading-snug">
                {q().question}
              </p>
              <Show when={q().options?.length}>
                <div class="flex flex-wrap gap-1">
                  <For each={q().options.slice(0, 4)}>
                    {(opt) => (
                      <span class="rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2 py-0.5 text-[11px] text-[var(--text-secondary)]">
                        {opt.label}
                      </span>
                    )}
                  </For>
                </div>
              </Show>
            </div>
          )}
        </Show>

        <Show when={extraCount() > 0}>
          <div class="text-[11px] text-[var(--text-muted)]">
            {t("approval.quickReviewMoreQuestions", { count: extraCount() })}
          </div>
        </Show>

        <p class="text-[11.5px] leading-relaxed text-[var(--text-muted)]">
          {t("approval.quickReviewQuestionHint")}
        </p>
      </div>

      <div class="flex items-center justify-end px-3.5 py-2 border-t border-[var(--border-subtle)] bg-[var(--bg-panel)]/50">
        <button
          type="button"
          onClick={() => props.onJump()}
          class="inline-flex items-center gap-1.5 rounded-lg bg-[var(--accent-primary)] px-3 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 transition-opacity cursor-pointer"
        >
          <span>{t("approval.quickReviewGoAnswer")}</span>
          <ArrowUpRight size={13} />
        </button>
      </div>
    </div>
  );
}

export default function QuickApprovalPopover() {
  const [panelRef, setPanelRef] = createSignal<HTMLDivElement | undefined>();
  const [position, setPosition] = createSignal<{ top: number; left: number }>({
    top: VIEWPORT_MARGIN_PX,
    left: VIEWPORT_MARGIN_PX,
  });

  onCleanup(() => {
    setPopoverTarget(null);
    setSelectedItemKey(null);
  });

  const activeRootID = createMemo(() => {
    const id = workspace.activeSessionID;
    return id ? resolveRootSessionID(id) || id : null;
  });

  const items = createMemo<PendingAttentionItem[]>(() => {
    const target = popoverTarget();
    if (!target) return [];
    const { scope } = target;
    return collectActionableAttentionItems({
      surface: scope.surface,
      sessionID: scope.sessionID,
      excludeRootSessionID: scope.unfocusedOnly ? activeRootID() : undefined,
    });
  });

  const itemsByKey = createMemo(() => new Map(items().map((item) => [item.key, item])));

  // Keep the user locked onto the exact request key they are viewing even if
  // new requests arrive in the background, preventing click-drift races.
  const currentKey = createMemo<string | null>(() => {
    const list = items();
    if (list.length === 0) return null;
    const pinned = selectedItemKey();
    if (pinned && list.some((item) => item.key === pinned)) return pinned;
    return list[0].key;
  });

  createEffect(() => {
    const key = currentKey();
    if (key && selectedItemKey() !== key) {
      setSelectedItemKey(key);
    }
  });

  const currentItem = createMemo<PendingAttentionItem | undefined>(() => {
    const key = currentKey();
    return key ? itemsByKey().get(key) : undefined;
  });

  const currentIndex = createMemo(() => {
    const key = currentKey();
    if (!key) return -1;
    return items().findIndex((item) => item.key === key);
  });

  const isOpen = createMemo(() => Boolean(popoverTarget() && currentKey()));

  // Auto-close when all pending items in scope resolve, the reviewed session
  // becomes active (already docked in ComposerShelf), sidebar hides, a modal
  // takes focus, or the anchor element unmounts.
  createEffect(() => {
    const target = popoverTarget();
    if (!target) return;
    const scopedSession = target.scope.sessionID?.trim();
    if (
      items().length === 0 ||
      Boolean(scopedSession && workspace.activeSessionID === scopedSession) ||
      !leftNavOpen() ||
      appSettings.modalOpen ||
      workspace.workspaceModalMode !== null ||
      !target.anchor.isConnected
    ) {
      setPopoverTarget(null);
    }
  });

  const updatePosition = () => {
    const target = popoverTarget();
    const panelEl = panelRef();
    if (!target || !panelEl) return;
    if (!target.anchor.isConnected) {
      setPopoverTarget(null);
      return;
    }
    const rect = target.anchor.getBoundingClientRect();
    if (rect.width === 0 && rect.height === 0) {
      setPopoverTarget(null);
      return;
    }
    const width = panelEl.offsetWidth;
    const height = panelEl.offsetHeight;
    const preferredLeft = rect.right + POPOVER_GAP_PX;
    const left =
      preferredLeft + width <= window.innerWidth - VIEWPORT_MARGIN_PX
        ? preferredLeft
        : Math.max(VIEWPORT_MARGIN_PX, window.innerWidth - width - VIEWPORT_MARGIN_PX);
    const preferredTop = rect.top - 8;
    const maxTop = Math.max(VIEWPORT_MARGIN_PX, window.innerHeight - height - VIEWPORT_MARGIN_PX);
    const top = Math.max(VIEWPORT_MARGIN_PX, Math.min(preferredTop, maxTop));
    setPosition({ top, left });
  };

  createEffect(() => {
    if (!isOpen()) return;
    const target = popoverTarget();
    const panelEl = panelRef();
    if (!target || !panelEl) return;
    updatePosition();
    const observer = new ResizeObserver(updatePosition);
    observer.observe(panelEl);
    observer.observe(target.anchor);
    const handleScroll = (ev: Event) => {
      if (ev.target instanceof Node && panelEl.contains(ev.target)) return;
      updatePosition();
    };
    window.addEventListener("resize", updatePosition);
    window.addEventListener("scroll", handleScroll, true);
    onCleanup(() => {
      observer.disconnect();
      window.removeEventListener("resize", updatePosition);
      window.removeEventListener("scroll", handleScroll, true);
    });
  });

  createEffect(() => {
    if (!isOpen()) return;
    const handlePointerDown = (ev: PointerEvent) => {
      const target = popoverTarget();
      const panelEl = panelRef();
      const node = ev.target as Node | null;
      if (!node) return;
      if (panelEl?.contains(node)) return;
      if (target?.anchor.contains(node)) return;
      setPopoverTarget(null);
    };
    const handleKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && !ev.defaultPrevented) {
        ev.preventDefault();
        setPopoverTarget(null);
      }
    };
    window.addEventListener("pointerdown", handlePointerDown);
    window.addEventListener("keydown", handleKeyDown);
    onCleanup(() => {
      window.removeEventListener("pointerdown", handlePointerDown);
      window.removeEventListener("keydown", handleKeyDown);
    });
  });

  const stepItem = (delta: -1 | 1) => {
    const list = items();
    if (list.length <= 1) return;
    const idx = currentIndex();
    const nextIdx = idx < 0 ? 0 : (idx + delta + list.length) % list.length;
    setSelectedItemKey(list[nextIdx].key);
  };

  const jumpToItemSession = (item: PendingAttentionItem) => {
    setPopoverTarget(null);
    openSessionDeepLink({
      sessionID: item.rootSessionID,
      directory: item.directory,
      surface: item.surface,
    });
  };

  const itemContext = createMemo(() => {
    const item = currentItem();
    if (!item) return null;
    const baseDir = stripWorktreePath(item.directory) || item.directory || "";
    const projectName = baseDir ? workspaceDisplayName(baseDir) : "";
    const projectColor = baseDir ? workspaceIdentityColor(baseDir) : undefined;
    const rootSession = findCachedSessionByID(item.rootSessionID);
    const rawTitle = rootSession?.title || "";
    const sessionTitle = isPlaceholderSessionTitle(rawTitle)
      ? t("leftNav.newThread")
      : parseCollabSessionTitle(rawTitle)?.cleanTitle || rawTitle || t("leftNav.untitled");
    let subagentLabel = "";
    if (item.subagentSessionID) {
      const subSession = findCachedSessionByID(item.subagentSessionID);
      subagentLabel =
        resolveSubagentTitle(
          item.rootSessionID,
          item.subagentSessionID,
          subSession?.title,
          rootSession?.title
        ).label || "";
    }
    return { baseDir, projectName, projectColor, sessionTitle, subagentLabel };
  });

  return (
    <Presence when={isOpen()}>
      {(state) => (
        <Portal>
          <div
            ref={setPanelRef}
            role="dialog"
            aria-label={t("approval.quickReviewTitle")}
            data-state={state()}
            data-quick-approval-popover="true"
            class="hoxi-popover fixed z-[45] flex flex-col w-[min(460px,calc(100vw-24px))] max-h-[min(560px,calc(100vh-24px))] rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] shadow-2xl overflow-hidden"
            style={{
              top: `${position().top}px`,
              left: `${position().left}px`,
              "--hoxi-origin": "top left",
            }}
            onClick={(ev) => ev.stopPropagation()}
          >
            {/* Context Header: Project + Session + Pager + Jump + Close */}
            <Show when={currentItem()}>
              {(item) => (
                <div class="flex items-center justify-between gap-2 border-b border-[var(--border-subtle)] bg-[var(--bg-inset)]/70 px-3 py-2 shrink-0">
                  <div class="flex items-center gap-1.5 min-w-0 flex-1">
                    <Show when={itemContext()?.projectName}>
                      <span
                        class="inline-flex items-center gap-1 rounded-md border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-1.5 py-0.5 text-[11px] font-medium text-[var(--text-secondary)] shrink-0 max-w-[130px]"
                        title={itemContext()?.baseDir}
                      >
                        <Folder
                          size={11}
                          class="shrink-0"
                          style={
                            itemContext()?.projectColor
                              ? { color: itemContext()!.projectColor }
                              : undefined
                          }
                        />
                        <span class="truncate">{itemContext()!.projectName}</span>
                      </span>
                    </Show>
                    <span
                      class="truncate text-[12px] font-medium text-[var(--text-primary)] min-w-0"
                      title={itemContext()?.sessionTitle}
                    >
                      {itemContext()?.sessionTitle}
                    </span>
                    <Show when={itemContext()?.subagentLabel}>
                      <span
                        class="inline-flex items-center gap-1 rounded-md bg-[var(--accent-surface)] px-1.5 py-0.5 text-[10.5px] font-medium text-[var(--accent-primary)] shrink-0 max-w-[110px]"
                        title={itemContext()!.subagentLabel}
                      >
                        <Bot size={10.5} class="shrink-0" />
                        <span class="truncate">{itemContext()!.subagentLabel}</span>
                      </span>
                    </Show>
                  </div>

                  <div class="flex items-center gap-1 shrink-0">
                    <Show when={items().length > 1}>
                      <div class="inline-flex items-center gap-0.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-0.5 py-0.5">
                        <button
                          type="button"
                          onClick={() => stepItem(-1)}
                          aria-label={t("approval.quickReviewPrev")}
                          title={t("approval.quickReviewPrev")}
                          class="inline-flex h-5 w-5 items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                        >
                          <ChevronLeft size={12.5} />
                        </button>
                        <span class="px-1 font-mono text-[11px] tabular-nums text-[var(--text-secondary)]">
                          {`${currentIndex() + 1} / ${items().length}`}
                        </span>
                        <button
                          type="button"
                          onClick={() => stepItem(1)}
                          aria-label={t("approval.quickReviewNext")}
                          title={t("approval.quickReviewNext")}
                          class="inline-flex h-5 w-5 items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                        >
                          <ChevronRight size={12.5} />
                        </button>
                      </div>
                    </Show>

                    <button
                      type="button"
                      onClick={() => jumpToItemSession(item())}
                      title={t("approval.quickReviewOpenSession")}
                      class="inline-flex items-center gap-1 rounded-lg px-2 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:bg-[var(--accent-surface)] transition-colors cursor-pointer"
                    >
                      <span>{t("approval.quickReviewOpenSession")}</span>
                      <ArrowUpRight size={12} />
                    </button>

                    <button
                      type="button"
                      onClick={() => closeQuickApprovalPopover()}
                      aria-label={t("common.close")}
                      title={t("common.close")}
                      class="inline-flex h-6 w-6 items-center justify-center rounded-lg text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                    >
                      <X size={13} />
                    </button>
                  </div>
                </div>
              )}
            </Show>

            {/* Body: keyed strictly by request ID so local card state never leaks */}
            <div class="flex-1 min-h-0 overflow-y-auto p-2.5 space-y-2">
              <Show when={currentKey()} keyed>
                {(key) => {
                  const item = () => itemsByKey().get(key);
                  return (
                    <Show when={item()}>
                      {(resolved) => (
                        <Show
                          when={resolved().kind === "permission"}
                          fallback={
                            <QuestionPreviewCard
                              item={
                                resolved() as Extract<PendingAttentionItem, { kind: "question" }>
                              }
                              onJump={() => jumpToItemSession(resolved())}
                            />
                          }
                        >
                          {(() => {
                            const permItem = () =>
                              resolved() as Extract<PendingAttentionItem, { kind: "permission" }>;
                            return (
                              <>
                                <ApprovalGateCard request={permItem().request} />
                                <Show when={isDestructivePermissionRequest(permItem().request)}>
                                  <div class="flex items-center justify-between gap-2 rounded-lg border border-[var(--danger-border)]/70 bg-[var(--danger-surface)]/55 px-2.5 py-1.5 text-[11px] text-[var(--danger-text)]">
                                    <span class="inline-flex items-center gap-1.5 min-w-0">
                                      <AlertTriangle size={12} class="shrink-0" />
                                      <span class="leading-snug">
                                        {t("approval.quickReviewHighRiskHint")}
                                      </span>
                                    </span>
                                    <button
                                      type="button"
                                      onClick={() => jumpToItemSession(permItem())}
                                      class="shrink-0 font-medium underline hover:opacity-80 cursor-pointer"
                                    >
                                      {t("approval.quickReviewViewContext")}
                                    </button>
                                  </div>
                                </Show>
                              </>
                            );
                          })()}
                        </Show>
                      )}
                    </Show>
                  );
                }}
              </Show>
            </div>
          </div>
        </Portal>
      )}
    </Presence>
  );
}
