// web/src/components/timeline/TaskTimelineBar.tsx
import { createEffect, createMemo, createSignal, For, Index, mapArray, on, onCleanup, onMount, Show } from "solid-js";
import { ImageDown, ListTree, MessageCircle, Search } from "lucide-solid";
import type { MessagePart, ToolPart } from "../../services/sse-types";
import type { MessageTurn } from "../../store/workspace";
import {
  buildTimelineActivity,
  createTimelineActivity,
  extractContextTitleFallback,
  isMacDesktopPlatform,
  isSideChatBusy,
  isTodoReadOrWriteTool,
  openShareImageModal,
  shareImageModal,
  sideChatEntriesFor,
  sideChatOpen,
  toggleSideChat,
  type TimelineActivityKind,
  type TimelineActivitySegment,
} from "../../store/workspace";
import "./task-timeline.css";
import TranscriptSearchBar from "./TranscriptSearchBar";
import { expandInlineThinkingParts, extractVisibleAssistantText } from "./context-activity-parts";
import { extractMarkdownHeadings } from "./markdown-parser";
import { extractDescription, formatToolDisplayName, isAgentReportTool } from "./tool-card-helpers";
import { resolveAgentReportView } from "./agent-report-display";
import { t } from "../../i18n";
import { formatElapsedSeconds } from "./duration-label";

export interface ActivityBarSegment {
  id: string;
  messageID: string;
  kind: TimelineActivityKind;
  color: string;
  label: string;
  heightPct: number;
  duration?: number;
  time?: { start: number; end?: number };
  messageIDs?: string[];
  stepCount?: number;
  running?: boolean;
}

export const MAX_RAIL_SEGMENTS = 72;

export function computeVisibleSegments(
  list: ActivityBarSegment[],
  focusSegmentIndex: number,
  maxSegments = MAX_RAIL_SEGMENTS
): ActivityBarSegment[] {
  if (list.length <= maxSegments) return list;
  const half = Math.floor(maxSegments / 2);
  let start = Math.max(0, focusSegmentIndex - half);
  let end = start + maxSegments;
  if (end > list.length) {
    end = list.length;
    start = Math.max(0, end - maxSegments);
  }
  return list.slice(start, end);
}

export function resolveSegmentDuration(
  seg: ActivityBarSegment,
  nowTimestamp?: number
): number | undefined {
  if (seg.duration !== undefined) return seg.duration;
  if (seg.time && !seg.time.end) {
    const current = nowTimestamp ?? Date.now();
    return Math.max(0, current - seg.time.start);
  }
  return undefined;
}

const KIND_COLOR: Record<ActivityBarSegment["kind"], string> = {
  error: "var(--status-danger)",
  task: "#38bdf8",
  edit: "#34d399",
  shell: "#fbbf24",
  explore: "#60a5fa",
  reasoning: "#a78bfa",
  text: "var(--text-muted)",
};

const projectActivityPart = (part: MessagePart) => expandInlineThinkingParts([part]);

function presentActivity(segment: TimelineActivitySegment, index: number): ActivityBarSegment {
  const primaryLabel = !segment.preview && segment.primaryPart
    ? classifyPart(segment.primaryPart, segment.completed)?.label : undefined;
  return {
    id: segment.id, messageID: segment.messageID, messageIDs: segment.messageIDs,
    kind: segment.kind, color: segment.primaryPart ? KIND_COLOR[segment.kind] : "var(--text-muted)",
    label: segment.preview ? `#${index} ${segment.preview}` : `#${index} ${primaryLabel ?? t("timeline.activityResponse")}`,
    heightPct: segment.heightPct, stepCount: segment.stepCount, running: segment.running,
    time: segment.time, duration: segment.duration,
  };
}

export function buildTurnSegments(turns: MessageTurn[]): ActivityBarSegment[] {
  return buildTimelineActivity(turns, projectActivityPart).map((segment, index) => presentActivity(segment, index+1));
}

function isSameStringList(a: string[] | undefined, b: string[] | undefined): boolean {
  if (a === b) return true;
  if (!a || !b || a.length !== b.length) return false;
  for (let i = 0; i < a.length; i++) {
    if (a[i] !== b[i]) return false;
  }
  return true;
}

export function isSameActivitySegment(
  a: ActivityBarSegment | undefined,
  b: ActivityBarSegment
): boolean {
  if (a === b) return true;
  if (!a) return false;
  return (
    a.id === b.id &&
    a.messageID === b.messageID &&
    a.kind === b.kind &&
    a.color === b.color &&
    a.label === b.label &&
    a.heightPct === b.heightPct &&
    a.duration === b.duration &&
    a.stepCount === b.stepCount &&
    a.running === b.running &&
    a.time?.start === b.time?.start &&
    a.time?.end === b.time?.end &&
    isSameStringList(a.messageIDs, b.messageIDs)
  );
}

export function stabilizeTurnSegments(
  prev: ActivityBarSegment[] | undefined,
  next: ActivityBarSegment[]
): ActivityBarSegment[] {
  if (!prev || prev.length === 0) return next;
  let allSame = prev.length === next.length;
  for (let i = 0; i < next.length; i++) {
    if (isSameActivitySegment(prev[i], next[i])) {
      next[i] = prev[i];
    } else {
      allSame = false;
    }
  }
  return allSame ? prev : next;
}

function classifyPart(
  part: MessagePart,
  isTurnCompleted: boolean
): {
  kind: ActivityBarSegment["kind"];
  color: string;
  label: string;
  weight: number;
} | null {
  if (part.type === "reasoning") {
    if (!isTurnCompleted && !part.time?.end) {
      return {
        kind: "reasoning",
        color: "#a78bfa",
        label: t("timeline.thinking"),
        weight: 60,
      };
    }
    const len = part.text?.length ?? 0;
    if (len === 0) return null;
    return {
      kind: "reasoning",
      color: "#a78bfa",
      label: t("timeline.activityLength", { label: t("timeline.thought"), count: len }),
      weight: Math.min(100, Math.max(30, Math.round(len / 25))),
    };
  }
  if (part.type === "text") {
    if (!isTurnCompleted) {
      return {
        kind: "text",
        color: "var(--text-muted)",
        label: t("timeline.activityResponse"),
        weight: 55,
      };
    }
    const len = part.text?.length ?? 0;
    if (len === 0) return null;
    return {
      kind: "text",
      color: "var(--text-muted)",
      label: t("timeline.activityLength", { label: t("timeline.activityResponse"), count: len }),
      weight: Math.min(90, Math.max(25, Math.round(len / 30))),
    };
  }
  if (part.type === "tool") {
    const tp = part as ToolPart;
    const name = (tp.tool || "").toLowerCase();
    const displayTool = formatToolDisplayName(tp.tool, tp);
    if (isTodoReadOrWriteTool(name)) return null;
    if (isAgentReportTool(name)) {
      const view = resolveAgentReportView(tp);
      const label = view.summary ? `${view.action}: ${view.summary}` : view.action;
      if (view.isFailure) {
        return { kind: "error", color: "var(--status-danger)", label, weight: 95 };
      }
      if (view.kind === "background_task") {
        return { kind: "shell", color: "#fbbf24", label, weight: 70 };
      }
      if (view.kind === "subagent_report") {
        return { kind: "task", color: "#38bdf8", label, weight: 80 };
      }
      return { kind: "explore", color: "var(--text-muted)", label, weight: 40 };
    }
    if (tp.state.status === "error") {
      const desc = extractDescription(tp);
      return {
        kind: "error",
        color: "var(--status-danger)",
        label: desc ? `${t("toolCard.stateError")}: ${displayTool} · ${desc}` : `${t("toolCard.stateError")}: ${displayTool}`,
        weight: 95,
      };
    }
    if (name === "edit" || name === "write" || name === "patch" || name === "multiedit" || name === "apply_patch") {
      const target = String(tp.state.input?.filePath || tp.state.input?.path || displayTool);
      return {
        kind: "edit",
        color: "#34d399",
        label: `${displayTool}: ${target}`,
        weight: 85,
      };
    }
    if (name === "bash" || name === "shell") {
      const cmd = String(tp.state.input?.command || "bash");
      return {
        kind: "shell",
        color: "#fbbf24",
        label: `${displayTool}: ${cmd}`,
        weight: 75,
      };
    }
    if (name === "task") {
      return {
        kind: "task",
        color: "#38bdf8",
        label: `${displayTool}: ${String(tp.state.input?.description || "task")}`,
        weight: 90,
      };
    }
    const detail = String(tp.state.input?.filePath || tp.state.input?.path || tp.state.input?.pattern || "") || extractDescription(tp);
    return {
      kind: "explore",
      color: "#60a5fa",
      label: detail ? `${displayTool}: ${detail}` : displayTool,
      weight: 50,
    };
  }
  return null;
}

/** On-demand transcript navigation and activity history. */
export default function TaskTimelineBar(props: {
  sessionID: string | null;
  turns: MessageTurn[];
  activeMatchTurnID?: string | null;
  readingTurnID?: string | null;
  onJumpToTurn: (messageID: string, partID?: string) => void;
  onToggleSearch: () => void;
  searchOpen: boolean;
  controlsVisible: boolean;
  onCloseSearch: () => void;
  onSearchMatch: (messageID: string | null, partID?: string) => void;
  onWheel?: (event: WheelEvent) => void;
}) {
  const [activeSegment, setActiveSegment] = createSignal<string | null>(null);
  const [interacting, setInteracting] = createSignal(false);
  const isMac = isMacDesktopPlatform();
  const sideChatBusy = createMemo(() => isSideChatBusy(props.sessionID));
  const hasSideChatEntries = createMemo(() => sideChatEntriesFor(props.sessionID).length > 0);
  const sideChatTooltip = () =>
    `${t("timeline.sideChatToggleTitle")} (${isMac ? "⌘/" : "Ctrl+/"})`;
  let rail: HTMLDivElement | undefined;
  let resumeTimer: ReturnType<typeof setTimeout> | undefined;
  onCleanup(() => clearTimeout(resumeTimer));
  const pauseFollowing = () => {
    setInteracting(true);
    clearTimeout(resumeTimer);
    resumeTimer = setTimeout(() => setInteracting(false), 1500);
  };
  const handleRailWheel = (event: WheelEvent) => {
    pauseFollowing();
    const target = event.currentTarget as HTMLElement | null;
    if (target && activeSegment() && target.scrollHeight > target.clientHeight + 1) {
      const canScrollUp = event.deltaY < 0 && target.scrollTop > 0;
      const canScrollDown =
        event.deltaY > 0 && target.scrollTop + target.clientHeight < target.scrollHeight - 1;
      if (canScrollUp || canScrollDown) {
        return;
      }
    }
    if (props.onWheel) {
      event.preventDefault();
      props.onWheel(event);
    }
  };
  const [now, setNow] = createSignal(Date.now());
  const activity = createTimelineActivity(() => props.turns, projectActivityPart);
  const presented = mapArray(activity, (segment, index) => createMemo<ActivityBarSegment>((previous) => {
    const next = presentActivity(segment, index()+1);
    return isSameActivitySegment(previous, next) ? previous! : next;
  }));
  const segments = createMemo(() => presented().map((segment) => segment()));
  const hasRunningSegment = createMemo(() => segments().some((seg) => seg.running));
  createEffect(() => {
    if (!hasRunningSegment()) return;
    setNow(Date.now());
    const timer = setInterval(() => setNow(Date.now()), 1000);
    onCleanup(() => clearInterval(timer));
  });
  const [navOpen, setNavOpen] = createSignal(false);
  let actions: HTMLDivElement | undefined;
  let navButton: HTMLButtonElement | undefined;
  const onRailKeyDown = (event: KeyboardEvent) => {
    if (event.key === "Escape" && (navOpen() || props.searchOpen)) {
      event.preventDefault();
      event.stopPropagation();
      const button = navButton;
      setNavOpen(false);
      props.onCloseSearch();
      button?.focus();
    }
  };
  const [navTab, setNavTab] = createSignal<"turns" | "sections">("turns");
  let sectionJumpRafId = 0;
  onCleanup(() => {
    if (sectionJumpRafId) cancelAnimationFrame(sectionJumpRafId);
  });

  createEffect(on(() => props.sessionID, () => {
    setNavOpen(false);
    setNavTab("turns");
    setActiveSegment(null);
    props.onCloseSearch();
  }));
  createEffect(() => {
    if (props.searchOpen) setNavOpen(false);
  });
  onMount(() => {
    const dismiss = (event: PointerEvent) => {
      if (actions && !actions.contains(event.target as Node) && !rail?.contains(event.target as Node)) {
        setNavOpen(false);
        props.onCloseSearch();
      }
    };
    document.addEventListener("pointerdown", dismiss);
    onCleanup(() => {
      document.removeEventListener("pointerdown", dismiss);
    });
  });
  const focusSegmentIndex = createMemo(() => {
    const list = segments();
    if (list.length === 0) return -1;
    const locate = (id: string | null | undefined) => {
      if (!id) return -1;
      return list.findIndex((seg) => seg.messageIDs?.includes(id) || seg.messageID === id);
    };
    const readingIndex = locate(props.readingTurnID);
    if (readingIndex >= 0) return readingIndex;
    const matchIndex = locate(props.activeMatchTurnID);
    if (matchIndex >= 0) return matchIndex;
    return list.length - 1;
  });

  const visibleSegments = createMemo(() => {
    return computeVisibleSegments(segments(), focusSegmentIndex(), MAX_RAIL_SEGMENTS);
  });

  const maxDuration = createMemo(() =>
    Math.max(1, ...segments().map((seg) => resolveSegmentDuration(seg, now()) ?? 0))
  );
  const focusedSegment = createMemo(() => {
    const readingID = props.readingTurnID;
    if (!readingID) return segments().at(-1)?.id;
    return (
      segments().find((seg) => seg.messageIDs?.includes(readingID) || seg.messageID === readingID)?.id ??
      segments().at(-1)?.id
    );
  });
  const detailSegment = createMemo(() => segments().find((seg) => seg.id === activeSegment()));
  const [detailTop, setDetailTop] = createSignal(0);
  const showDetail = (id: string, element: HTMLButtonElement) => {
    setActiveSegment(id);
    const bounds = element.getBoundingClientRect();
    setDetailTop(bounds.top + bounds.height / 2 - (rail?.getBoundingClientRect().top ?? 0));
  };
  createEffect(() => {
    const id = focusedSegment();
    if (interacting() || activeSegment()) return;
    queueMicrotask(() => {
      const node = rail?.querySelector<HTMLButtonElement>(`[data-segment-id="${CSS.escape(id ?? "")}"]`);
      const scroller = node?.parentElement;
      if (node && scroller) {
        const top = node.offsetTop;
        if (top < scroller.scrollTop || top + node.offsetHeight > scroller.scrollTop + scroller.clientHeight) {
          scroller.scrollTop = top - scroller.clientHeight / 2;
        }
      }
    });
  });

  const userTurns = createMemo(() => {
    return props.turns
      .filter((turn) => turn.info.role === "user")
      .map((turn, idx) => {
        const raw = turn.parts
          .filter((p): p is Extract<MessagePart, { type: "text" }> => p.type === "text")
          .map((p) => p.text)
          .join(" ")
          .trim();
        const txt = extractContextTitleFallback(raw).replace(/\s+/g, " ").trim();
        return {
          id: turn.info.id,
          index: idx + 1,
          preview: txt.slice(0, 72) || `#${idx + 1}`,
        };
      });
  });

  // Lazily extracted per text part only while the outline dropdown is open (0ms cost when closed).
  // Per-part extraction keeps duplicate-heading slugs aligned with each MarkdownView in the DOM.
  const assistantSections = createMemo(() => {
    if (!navOpen()) return [];
    const out: Array<{ messageID: string; partID: string; slug: string; text: string; level: number }> = [];
    for (const turn of props.turns) {
      if (turn.info.role !== "assistant") continue;
      for (const part of turn.parts) {
        if (part.type !== "text") continue;
        const body = extractVisibleAssistantText(part.text);
        if (!body || !body.includes("#")) continue;
        for (const h of extractMarkdownHeadings(body)) {
          if (h.level <= 3) {
            out.push({
              messageID: turn.info.id,
              partID: part.id,
              slug: h.slug,
              text: h.text,
              level: h.level,
            });
          }
          if (out.length >= 60) return out;
        }
      }
    }
    return out;
  });

  const jumpToSection = (messageID: string, partID: string, slug: string) => {
    setNavOpen(false);
    props.onJumpToTurn(messageID, partID);
    if (sectionJumpRafId) cancelAnimationFrame(sectionJumpRafId);
    sectionJumpRafId = requestAnimationFrame(() => {
      sectionJumpRafId = 0;
      const escapedSlug = CSS.escape(slug);
      const partEl = document.querySelector<HTMLElement>(`[data-part-id="${CSS.escape(partID)}"]`);
      const turnEl = document.querySelector<HTMLElement>(`[data-turn-id="${CSS.escape(messageID)}"]`);
      const target =
        partEl?.querySelector<HTMLElement>(`[data-heading-slug="${escapedSlug}"]`) ??
        turnEl?.querySelector<HTMLElement>(`[data-heading-slug="${escapedSlug}"]`);
      target?.scrollIntoView({ behavior: "smooth", block: "start" });
    });
  };

  return (
    <Show when={props.turns.length > 0}>
      <nav onKeyDown={onRailKeyDown} class="task-transcript-navigation" aria-label={t("timeline.timelineLabel")}>
        <div ref={actions} class="task-activity-actions"
          aria-hidden={sideChatOpen()}
          classList={{
            "is-suppressed": sideChatOpen(),
            "is-visible": !sideChatOpen() && (props.controlsVisible || navOpen() || props.searchOpen || Boolean(props.sessionID && shareImageModal()?.sessionID === props.sessionID) || sideChatBusy()),
          }}>
          <TranscriptSearchBar open={props.searchOpen} turns={props.turns} sessionID={props.sessionID}
            onClose={props.onCloseSearch} onActiveTurnChange={props.onSearchMatch} />
          <Show when={props.sessionID}>
            <button
              type="button"
              data-timeline-side-chat-toggle
              onClick={() => {
                props.onCloseSearch();
                setNavOpen(false);
                toggleSideChat();
              }}
              class="task-activity-icon relative"
              classList={{ "is-active": sideChatOpen() }}
              aria-label={t("timeline.sideChatTitle")}
              aria-expanded={sideChatOpen()}
              title={sideChatTooltip()}
            >
              <MessageCircle size={13} />
              <Show when={sideChatBusy() || hasSideChatEntries()}>
                <span
                  aria-hidden="true"
                  class={`absolute top-1 right-1 h-1.5 w-1.5 rounded-full bg-[var(--accent-primary)] ${
                    sideChatBusy() ? "animate-pulse" : "opacity-75"
                  }`}
                />
              </Show>
            </button>
          </Show>
          <button type="button" onClick={() => { setNavOpen(false); props.onToggleSearch(); }}
            class="task-activity-icon" classList={{ "is-active": props.searchOpen }}
            aria-label={t("timeline.searchTooltip")} aria-expanded={props.searchOpen}
            title={t("timeline.searchTooltip")}>
            <Search size={13} />
          </button>
          <Show when={userTurns().length > 0}>
            <button
              ref={navButton}
              type="button"
              onClick={() => {
                props.onCloseSearch();
                setNavOpen((v) => !v);
              }}
              class="task-activity-icon" classList={{ "is-active": navOpen() }}
              aria-label={`${t("timeline.turnsMenuTooltip")} (${t("timeline.turnsCount", { count: userTurns().length })})`}
              aria-expanded={navOpen()}
              title={t("timeline.turnsCount", { count: userTurns().length })}
            >
              <ListTree size={13} />
            </button>
          </Show>
          <Show when={props.sessionID}>
            {(sessionID) => (
              <button
                type="button"
                onClick={() => {
                  props.onCloseSearch();
                  setNavOpen(false);
                  openShareImageModal({ sessionID: sessionID() });
                }}
                class="task-activity-icon"
                classList={{ "is-active": shareImageModal()?.sessionID === sessionID() }}
                aria-label={t("share.shareSessionTooltip")}
                title={t("share.shareSessionTooltip")}
              >
                <ImageDown size={13} />
              </button>
            )}
          </Show>

          {/* MessageNav Dropdown (Prompts + on-demand Assistant Section Outline) */}
          <Show when={navOpen()}>
            <div class="task-activity-menu rounded-xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 shadow-xl">
              <div class="mb-1 flex items-center justify-between gap-2 px-1.5 py-0.5">
                <span class="text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]">
                  {navTab() === "sections" && assistantSections().length >= 2
                    ? t("timeline.outlineTabSections")
                    : t("timeline.turnsMenuTitle")}
                </span>
                <Show when={assistantSections().length >= 2}>
                  <div class="inline-flex items-center rounded-md bg-[var(--bg-inset)] p-0.5 text-[10.5px]">
                    <button
                      type="button"
                      onClick={() => setNavTab("turns")}
                      class={`rounded px-1.5 py-0.5 transition-colors cursor-pointer ${
                        navTab() === "turns"
                          ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                          : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {t("timeline.outlineTabTurns")}
                    </button>
                    <button
                      type="button"
                      onClick={() => setNavTab("sections")}
                      class={`rounded px-1.5 py-0.5 transition-colors cursor-pointer ${
                        navTab() === "sections"
                          ? "bg-[var(--bg-panel)] text-[var(--text-primary)] font-medium shadow-2xs"
                          : "text-[var(--text-muted)] hover:text-[var(--text-primary)]"
                      }`}
                    >
                      {t("timeline.outlineTabSections")}
                    </button>
                  </div>
                </Show>
              </div>
              <Show
                when={navTab() === "sections" && assistantSections().length >= 2}
                fallback={
                  <div class="max-h-56 overflow-y-auto space-y-0.5">
                    <For each={userTurns()}>
                      {(u) => (
                        <button
                          type="button"
                          onClick={() => {
                            setNavOpen(false);
                            props.onJumpToTurn(u.id);
                          }}
                          class="flex w-full items-center gap-2 rounded-lg px-2 py-1.5 text-left text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                        >
                          <span class="shrink-0 rounded bg-[var(--bg-inset)] px-1.5 py-0.5 font-mono text-[11px] text-[var(--text-muted)]">
                            #{u.index}
                          </span>
                          <span class="truncate">{u.preview}</span>
                        </button>
                      )}
                    </For>
                  </div>
                }
              >
                <div class="max-h-56 overflow-y-auto space-y-0.5">
                  <For each={assistantSections()}>
                    {(sec) => (
                      <button
                        type="button"
                        onClick={() => jumpToSection(sec.messageID, sec.partID, sec.slug)}
                        style={{ "padding-left": `${Math.max(0, sec.level - 1) * 10 + 8}px` }}
                        class="flex w-full items-center gap-1.5 rounded-lg pr-2 py-1 text-left text-[11.5px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
                        title={sec.text}
                      >
                        <span class="truncate">{sec.text}</span>
                      </button>
                    )}
                  </For>
                </div>
              </Show>
            </div>
          </Show>
        </div>
        <div ref={rail} class="task-reading-rail" aria-label={t("timeline.timelineLabel")}
          onMouseLeave={() => setActiveSegment(null)}>
          <div class="task-reading-nodes" onWheel={handleRailWheel} onPointerDown={pauseFollowing}
            onTouchMove={pauseFollowing} onKeyDown={pauseFollowing} onScroll={() => setActiveSegment(null)}>
            <Index each={visibleSegments()}>{(seg) => {
              const highlighted = () => (activeSegment() ?? focusedSegment()) === seg().id;
              const duration = () => resolveSegmentDuration(seg(), now());
              return <button type="button" class="task-reading-node" data-segment-id={seg().id}
                aria-label={seg().label} aria-current={focusedSegment() === seg().id ? "step" : undefined}
                onMouseEnter={(event) => showDetail(seg().id, event.currentTarget)}
                onFocus={(event) => showDetail(seg().id, event.currentTarget)} onBlur={() => setActiveSegment(null)}
                onClick={() => props.onJumpToTurn(seg().messageID)}>
                <span style={{ background: highlighted() ? seg().color : "var(--text-faint)",
                  width: highlighted() ? `${Math.min(100, 20 + 80 * Math.sqrt((duration() ?? 0) / maxDuration()))}%` : "30%",
                  opacity: highlighted() ? 1 : 0.4 }} />
              </button>;
            }}</Index>
          </div>
          <Show when={detailSegment()}>{(seg) => {
            const duration = () => resolveSegmentDuration(seg(), now());
            return (
              <div class="task-reading-detail" style={{ top: `${detailTop()}px` }}>
                {seg().label}
                <Show when={(seg().stepCount ?? 0) > 0}>
                  <span class="task-activity-history-duration">
                    {t("timeline.stepsCompleted", { count: seg().stepCount ?? 0 })}
                  </span>
                </Show>
                <Show when={duration() !== undefined}>
                  <span class="task-activity-history-duration">{formatElapsedSeconds((duration() ?? 0) / 1000)}</span>
                </Show>
              </div>
            );
          }}</Show>
        </div>
      </nav>
    </Show>
  );
}
