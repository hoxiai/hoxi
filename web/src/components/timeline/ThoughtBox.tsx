import { createEffect, createMemo, createSignal, onCleanup, Show } from "solid-js";
import type { MessagePart } from "../../services/sse-types";
import { appSettings, isSessionBusy } from "../../store/workspace";
import { Icon, LIVE_STATUS_SWAP_MS, TextReveal, TextShimmer } from "../icons";
import MarkdownView from "./MarkdownView";
import { t } from "../../i18n";
import { formatElapsedSeconds } from "./duration-label";
import { createDeferredOpen, createPresence } from "../motion/Presence";

type ReasoningPart = Extract<MessagePart, { type: "reasoning" }>;

export interface ReasoningHeading {
  title?: string;
  body: string;
}

function clean(value: string): string {
  return value
    .replace(/!?\[([^\]]+)\]\([^)]*\)/g, "$1")
    .replace(/!?\[([^\]]+)\]\([^)]*$/g, "$1")
    .replace(/!?\[([^\]\n]*)\]?$/g, "$1")
    .replace(/<[^>]+>/g, " ")
    .replace(/<[^>\n]*$/g, " ")
    .replace(/\*\*[ \t]*\*\*/g, " · ")
    .replace(/[`*_~]+/g, "")
    .replace(/\s+/g, " ")
    .trim();
}

const LEAKED_REASONING_OPEN_MARKERS = [
  "<｜DSML｜",
  "</｜DSML｜",
  "<invoke ",
  "<invoke>",
  "<parameter ",
  "<tool_call>",
  "<tool_call ",
];

const LEAKED_REASONING_CLOSE_MARKERS = [
  "</invoke>",
  "</parameter>",
  "</tool_call>",
  "</｜DSML｜",
  "<｜DSML｜",
];

const RUNAWAY_CLOSING_TAG_RE =
  /(?:<\/(?:invoke|parameter|tool_call|｜DSML｜[^>]{0,48})>\s*){6,}/;

export function hasLeakedReasoningToolMarkup(raw: string): boolean {
  if (!raw) return false;
  if (RUNAWAY_CLOSING_TAG_RE.test(raw)) return true;
  const hasClose = LEAKED_REASONING_CLOSE_MARKERS.some((m) => raw.includes(m));
  if (!hasClose) return false;
  return LEAKED_REASONING_OPEN_MARKERS.some((m) => raw.includes(m));
}

export function stripLeakedReasoningToolMarkup(raw: string): string {
  if (!raw) return "";
  const hasClose = LEAKED_REASONING_CLOSE_MARKERS.some((m) => raw.includes(m));
  if (!hasClose) return raw;

  let cutIdx = -1;
  const noteCandidate = (idx: number) => {
    if (idx >= 0 && (cutIdx < 0 || idx < cutIdx)) {
      cutIdx = idx;
    }
  };
  for (const m of LEAKED_REASONING_OPEN_MARKERS) {
    noteCandidate(raw.indexOf(m));
  }
  if (RUNAWAY_CLOSING_TAG_RE.test(raw)) {
    for (const m of LEAKED_REASONING_CLOSE_MARKERS) {
      noteCandidate(raw.indexOf(m));
    }
  }
  if (cutIdx < 0) return raw;

  let head = raw.slice(0, cutIdx).replace(/[ \t\r\n]+$/, "");
  if (head === "---") {
    head = "";
  } else if (head.endsWith("\n---")) {
    head = head.slice(0, -4).replace(/[ \t\r\n]+$/, "");
  }
  return head;
}

/**
 * Normalizes raw reasoning text from providers and Codex-style summary streams:
 * strips stray `<think>` / `<thinking>` wrappers, leaked DSML/XML tool-call
 * markup, and splits adjacent bold phase headings (`**Heading 1****Heading 2**`)
 * onto separate paragraph lines.
 */
export function normalizeReasoningText(raw: string): string {
  return stripLeakedReasoningToolMarkup(raw ?? "")
    .replace(/\[REDACTED\]/g, "")
    .replace(/<\/?think(?:ing)?>/gi, "")
    .replace(/<\/(?:t(?:h(?:i(?:n(?:k(?:i(?:n(?:g)?)?)?)?)?)?)?)?$/i, "")
    .replace(/^\s*I['’]m thinking through how to approach this\.?[ \t]*\r?\n+(?=\S)/i, "")
    .replace(/([^\s*])\*\*[ \t]*\*\*(?=[^\s*])/g, "$1**\n\n**")
    .replace(/([^\s*])\*\*[ \t]*\*\*$/g, "$1**")
    .replace(/\r\n?/g, "\n")
    .trim();
}

function visible(value: string): string {
  const closed = value.replace(/<!--[\s\S]*?-->/g, "");
  const start = closed.indexOf("<!--");
  if (start === -1) return closed.trim() ? value : "";
  const body = `${closed.slice(0, start)}${closed.slice(start + 4)}`;
  return body.trim() ? body.trimStart() : "";
}

function pick(src: string, expr: RegExp, group = 1): ReasoningHeading | undefined {
  const found = src.match(expr);
  const raw = found?.[group];
  if (!found || !raw) return undefined;

  const title = clean(raw);
  if (!title) return undefined;

  const body = src.slice(found[0].length).trimStart();
  return {
    title,
    body: visible(body),
  };
}

/**
 * Ported from @kilocode/kilo-ui/src/components/reasoning-heading.ts
 * Extracts markdown headings (`### ...`, `**...**`) from reasoning text
 * so the Thought header shows the live reasoning phase title.
 */
export function reasoningHeading(text: string, partial = false): ReasoningHeading {
  const src = normalizeReasoningText(text);
  if (partial && !src.includes("\n")) {
    const mark = src.startsWith("**") ? "**" : src.startsWith("__") ? "__" : "";
    if (mark && src.length > mark.length && !src.slice(mark.length).includes(mark)) {
      return {
        title: clean(src.slice(mark.length)),
        body: "",
      };
    }
  }

  return (
    pick(src, /^<h[1-6][^>]*>([\s\S]*?)<\/h[1-6]>[ \t]*(?:\n|$)?/i) ??
    pick(src, /^#{1,6}[ \t]+([^\n]+?)(?:[ \t]+#+[ \t]*)?(?:\n|$)/) ??
    pick(src, /^([^\n]+)\n(?:=+|-+)[ \t]*(?:\n|$)/) ??
    pick(src, /^(\*\*|__)([^\n]+?)\1[ \t]*(?:\n|$)/, 2) ?? {
      body: visible(src),
    }
  );
}

export function reasoningSummary(body: string): string {
  const line = body
    .split("\n")
    .map((item) => item.trim())
    .find((item) => item.length > 0);
  if (!line) return "";

  const text = clean(line);
  if (!text) return "";

  const end = text.search(/[.!?](?:\s|$)/);
  if (end !== -1 && end + 1 <= 85) return text.slice(0, end + 1);
  if (text.length <= 85) return text;

  const head = text.slice(0, 85).trimEnd();
  const cut = head.lastIndexOf(" ");
  return `${(cut > 0 ? head.slice(0, cut) : head).trimEnd()}…`;
}

/**
 * Extracts a live single-line ticker from streaming or completed reasoning text.
 * While streaming, prefers the most recent section heading (`### ...` or `**...**`)
 * or falls back to the latest non-empty thought line so the single-line header
 * continuously reflects current thinking progress without expanding a 240px box.
 */
export function liveReasoningTicker(rawText: string, isStreaming = false): string {
  const raw = rawText ?? "";
  if (!raw) return "";

  if (!isStreaming) {
    const src = normalizeReasoningText(raw.slice(0, 1024));
    if (!src) return "";
    const parsed = reasoningHeading(src.slice(0, 480), false);
    return parsed.title || reasoningSummary(parsed.body);
  }

  const tail = normalizeReasoningText(raw.slice(-1200)).slice(-600);
  if (!tail) return "";
  const lines = tail
    .split("\n")
    .map((line) => line.trim())
    .filter((line) => line.length > 0 && !line.startsWith("```"));

  for (let i = lines.length - 1; i >= 0; i--) {
    const line = lines[i];
    const atx = line.match(/^#{1,6}[ \t]+(.+?)(?:[ \t]+#+)?$/);
    if (atx?.[1]) {
      const title = clean(atx[1]);
      if (title) return reasoningSummary(title);
    }
    const bold = line.match(/^(\*\*|__)([^*_]+?)\1:?$/);
    if (bold?.[2]) {
      const title = clean(bold[2]);
      if (title) return reasoningSummary(title);
    }
    if (i === lines.length - 1 && (line.startsWith("**") || line.startsWith("__"))) {
      const partialTitle = clean(line.slice(2));
      if (partialTitle) return reasoningSummary(partialTitle);
    }
  }

  const headSrc = normalizeReasoningText(raw.slice(0, 720));
  const headTitle = reasoningHeading(headSrc.slice(0, 360), true).title;
  if (headTitle) return reasoningSummary(headTitle);

  const lastLine = lines[lines.length - 1];
  return lastLine ? reasoningSummary(lastLine) : "";
}

// Persistent open/collapse state across reactive updates (ported from kilocode)
const MAX_THOUGHT_BOX_OVERRIDE_ENTRIES = 512;
const userOpened = new Set<string>();
const userCollapsed = new Set<string>();

function addBoundedSetEntry(set: Set<string>, id: string): void {
  if (set.has(id)) {
    set.delete(id);
  } else if (set.size >= MAX_THOUGHT_BOX_OVERRIDE_ENTRIES) {
    const oldest = set.values().next().value;
    if (oldest !== undefined) set.delete(oldest);
  }
  set.add(id);
}

export default function ThoughtBox(props: {
  part: ReasoningPart;
  revealKey?: string;
  defaultOpen?: boolean;
}) {
  const streaming = () =>
    props.part.time?.end == null &&
    (!props.part.sessionID || isSessionBusy(props.part.sessionID));
  const hasContent = createMemo(() => {
    const raw = props.part.text ?? "";
    if (!raw) return false;
    if (normalizeReasoningText(raw.slice(0, 512)).length > 0) return true;
    return raw.length > 512 && normalizeReasoningText(raw).length > 0;
  });

  const partKey = () => (props.part.id || "").replace(/#thinking$/, "");

  const resolveDefaultOpen = () => {
    const id = partKey();
    if (userOpened.has(id)) return true;
    if (userCollapsed.has(id)) return false;
    return false;
  };

  const [open, setOpen] = createSignal(resolveDefaultOpen());
  const [animateToggle, setAnimateToggle] = createSignal(false);
  const bodyPresence = createPresence(() => open(), () => (animateToggle() ? 220 : 0));
  // Mount on open and unmount after the collapse transition; defer opening by two frames only on interactive toggles.
  const bodyOpen = createDeferredOpen(open, animateToggle);
  let bodyRef: HTMLDivElement | undefined;
  const [innerEl, setInnerEl] = createSignal<HTMLDivElement | undefined>();
  let userScrolledUp = false;
  let lastScrollTop = 0;
  let followFrame: number | undefined;

  const stopFollow = () => {
    if (followFrame !== undefined) {
      cancelAnimationFrame(followFrame);
      followFrame = undefined;
    }
  };

  const maxScrollTop = () =>
    bodyRef ? Math.max(0, bodyRef.scrollHeight - bodyRef.clientHeight) : 0;

  const tickFollow = () => {
    followFrame = undefined;
    if (!streaming() || !open() || userScrolledUp || !bodyRef) return;
    const target = maxScrollTop();
    const rest = target - bodyRef.scrollTop;
    if (Math.abs(rest) < 0.5) {
      bodyRef.scrollTop = target;
      return;
    }
    bodyRef.scrollTop += rest * 0.25;
    followFrame = requestAnimationFrame(tickFollow);
  };

  createEffect(() => {
    if (!bodyPresence.mounted()) {
      stopFollow();
      bodyRef = undefined;
      setInnerEl(undefined);
      userScrolledUp = false;
      lastScrollTop = 0;
    }
  });

  createEffect(() => {
    if (!props.revealKey) return;
    const id = partKey();
    if (id) {
      userCollapsed.delete(id);
      addBoundedSetEntry(userOpened, id);
    }
    setAnimateToggle(true);
    setOpen(true);
  });

  // Observe inner reasoning body height (KiloCode pattern): snap immediately on
  // initial mount, smooth lerp while streaming, synchronous pre-paint snap when settled.
  createEffect(() => {
    const inner = innerEl();
    if (!bodyPresence.mounted() || !inner) return;
    let initialSnap = true;
    const observer = new ResizeObserver(() => {
      if (!open() || userScrolledUp || !bodyRef) return;
      if (initialSnap) {
        initialSnap = false;
        bodyRef.scrollTop = maxScrollTop();
        return;
      }
      if (streaming()) {
        if (followFrame === undefined) {
          followFrame = requestAnimationFrame(tickFollow);
        }
        return;
      }
      bodyRef.scrollTop = maxScrollTop();
    });
    observer.observe(inner);
    onCleanup(() => observer.disconnect());
  });

  onCleanup(() => {
    stopFollow();
  });

  const onViewportScroll = (e: Event) => {
    const el = e.currentTarget as HTMLDivElement;
    const top = el.scrollTop;
    if (el.scrollHeight - el.clientHeight - top < 10) {
      userScrolledUp = false;
    } else if (top < lastScrollTop - 1) {
      userScrolledUp = true;
    }
    lastScrollTop = top;
  };

  const onViewportWheel = (e: WheelEvent) => {
    if (e.deltaY < 0) {
      userScrolledUp = true;
      stopFollow();
    }
  };

  const headerTitle = createMemo(() => {
    if (open() && !streaming()) {
      return reasoningHeading((props.part.text ?? "").slice(0, 360), false).title || "";
    }
    if (appSettings.reasoningDisplay === "collapsed" && streaming()) {
      return "";
    }
    return liveReasoningTicker(props.part.text ?? "", streaming());
  });

  const bodyContent = createMemo<string>((prev) => {
    if (!bodyPresence.mounted()) return "";
    if (!open()) return prev ?? "";
    const full = normalizeReasoningText(props.part.text ?? "");
    const parsed = reasoningHeading(full, streaming());
    if (parsed.body) return parsed.body;
    // While the opening heading line is still streaming in the header ticker,
    // keep the body empty so transitioning to line 2 stays monotonic ("" -> body)
    // instead of duplicating the heading and resetting MarkdownView's pacer.
    if (streaming() && parsed.title) return "";
    return full;
  }, "");

  const durationSec = () => {
    const t = props.part.time;
    if (!t || t.end == null) return 0;
    return Math.max(0, (t.end - t.start) / 1000);
  };

  const toggleOpen = () => {
    const id = partKey();
    const next = !open();
    if (next) {
      userCollapsed.delete(id);
      addBoundedSetEntry(userOpened, id);
    } else {
      userOpened.delete(id);
      addBoundedSetEntry(userCollapsed, id);
    }
    setAnimateToggle(true);
    setOpen(next);
  };

  const showThoughtPrefix = () => streaming() || !headerTitle();
  const triggerTitle = () =>
    headerTitle() ? `${streaming() ? t("timeline.thinking") : t("timeline.thought")} · ${headerTitle()}` : undefined;

  return (
    <Show when={hasContent() || streaming()}>
      <div>
        <button
          type="button"
          title={triggerTitle()}
          class="group/trigger flex w-full items-center justify-between gap-2 px-2 py-1 -mx-2 rounded-lg text-[13px] text-[var(--text-muted)]/85 hover:bg-[var(--bg-hover)]/60 hover:text-[var(--text-primary)] transition-colors cursor-pointer"
          onClick={toggleOpen}
        >
          <div class="flex items-center gap-2 min-w-0 flex-1">
            <span
              class={
                streaming()
                  ? "shrink-0 text-[var(--accent-primary)] inline-flex items-center"
                  : "shrink-0 text-[var(--text-faint)] group-hover/trigger:text-[var(--text-secondary)] transition-colors inline-flex items-center"
              }
            >
              <Icon name="brain" size="small" />
            </span>
            <Show when={showThoughtPrefix()}>
              <span
                class={
                  streaming()
                    ? "shrink-0 text-[var(--accent-primary)] font-medium"
                    : "shrink-0 text-[var(--text-muted)]/85 group-hover/trigger:text-[var(--text-secondary)] transition-colors"
                }
              >
                <TextShimmer
                  text={streaming() ? t("timeline.thinking") : t("timeline.thought")}
                  active={streaming()}
                />
              </span>
            </Show>
            <Show when={headerTitle()}>
              <span class="truncate text-[13px] font-normal text-[var(--text-muted)]/85 group-hover/trigger:text-[var(--text-secondary)] transition-colors max-w-[540px] inline-flex items-center gap-1.5 min-w-0">
                <Show when={showThoughtPrefix()}>
                  <span class="text-[var(--text-faint)] shrink-0">·</span>
                </Show>
                <Show when={streaming()} fallback={<span class="truncate">{headerTitle()}</span>}>
                  <TextReveal text={headerTitle()} truncate minSwapMs={LIVE_STATUS_SWAP_MS} />
                </Show>
              </span>
            </Show>
          </div>
          <div class="flex items-center gap-2 shrink-0 opacity-0 group-hover/trigger:opacity-100 transition-opacity">
            <Show when={!streaming() && durationSec() >= 0.05}>
              <span class="shrink-0 font-mono text-[12px] tabular-nums text-[var(--text-faint)]">
                {formatElapsedSeconds(durationSec())}
              </span>
            </Show>
            <span
              class="hoxi-chevron shrink-0 text-[var(--text-faint)]"
              data-open={open() ? "true" : "false"}
            >
              <Icon name="chevron-right" size="small" />
            </span>
          </div>
        </button>

        <Show when={bodyPresence.mounted()}>
          <div
            data-thought-box-body
            class={`grid ${
              animateToggle()
                ? "transition-[grid-template-rows,opacity,margin-top] duration-200 ease-out motion-reduce:transition-none"
                : ""
            } ${
              bodyOpen()
                ? "mt-1.5 grid-rows-[1fr] opacity-100"
                : "mt-0 grid-rows-[0fr] opacity-0 pointer-events-none"
            }`}
            aria-hidden={!open()}
            inert={!open()}
          >
            <div class="min-h-0 overflow-hidden">
              <div
                ref={bodyRef}
                data-scrollable
                onScroll={onViewportScroll}
                onWheel={onViewportWheel}
                class={`max-h-[240px] overflow-y-auto border-l-2 border-[var(--border-subtle)] px-3.5 py-2 text-[13px] leading-relaxed text-[var(--text-secondary)] selectable-text ${
                  streaming() ? "[scrollbar-width:none] [&::-webkit-scrollbar]:hidden" : ""
                }`}
              >
                <div ref={setInnerEl}>
                  <MarkdownView content={bodyContent()} streaming={streaming()} readOnly />
                </div>
              </div>
            </div>
          </div>
        </Show>
      </div>
    </Show>
  );
}
