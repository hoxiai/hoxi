import { createSignal } from "solid-js";

// Distance at which the jump-to-bottom button appears.
const AWAY_THRESHOLD = 64;
// A reader re-joins the live tail once they reach the bottom threshold.
const REFOLLOW_THRESHOLD = 4;
// Distance when scrolling downward with wheel/trackpad within bottom padding to re-engage follow.
const DOWNWARD_REFOLLOW_THRESHOLD = 28;
// Without pointer events, only an explicit large upward scrollTop jump (>240px) counts as reading away.
const READ_AWAY_THRESHOLD = 240;
// Grace window after an explicit user scroll input (wheel/touch/key/scrollbar drag).
const USER_INPUT_GRACE_MS = 280;

/**
 * Returns true only when a primary-button pointerdown occurred on the scroller's
 * own scrollbar gutter (KiloCode `gutter()` pattern), never when clicking inside
 * transcript content, buttons, or cards.
 */
export function isScrollbarGutterPointerDown(
  scroller: HTMLElement,
  event: { button?: number; clientX?: number; clientY?: number; target?: EventTarget | null },
): boolean {
  if (typeof event.button === "number" && event.button !== 0) return false;
  if (event.target instanceof Node && event.target !== scroller) return false;
  const x = event.clientX;
  const y = event.clientY;
  if (typeof x !== "number" || typeof y !== "number" || !Number.isFinite(x) || !Number.isFinite(y)) {
    return false;
  }
  const rect = scroller.getBoundingClientRect();
  if (x < rect.left || x > rect.right || y < rect.top || y > rect.bottom) return false;
  const gutterWidth = scroller.offsetWidth - scroller.clientWidth;
  if (Number.isFinite(gutterWidth) && gutterWidth > 0) {
    return x >= rect.right - gutterWidth - 2;
  }
  // macOS overlay scrollbars report offsetWidth === clientWidth; clicks on the
  // overlay scrollbar track target `scroller` directly near the right edge.
  return x >= rect.right - 18;
}

/**
 * Returns true when a wheel gesture is either horizontal-dominant (e.g. scrolling
 * a wide code block/table on a trackpad) or consumed by a nested scrollable container
 * (`[data-scrollable]` or overflow-y/x auto/scroll) that can still scroll in that direction.
 */
export function isNestedScrollableWheelTarget(
  scroller: HTMLElement,
  target: EventTarget | null,
  deltaX: number,
  deltaY: number,
): boolean {
  if (Math.abs(deltaX) > Math.abs(deltaY)) return true;
  let node = target instanceof Element ? target : null;
  while (node && node !== scroller) {
    if (node instanceof HTMLElement) {
      const canScrollUp = deltaY < 0 && node.scrollTop > 0;
      const canScrollDown =
        deltaY > 0 && node.scrollTop + node.clientHeight < node.scrollHeight - 1;
      if (node.hasAttribute("data-scrollable") && node.scrollHeight > node.clientHeight + 1) {
        if (canScrollUp || canScrollDown) return true;
      }
      if (node.scrollHeight > node.clientHeight + 1 && (canScrollUp || canScrollDown)) {
        const style = window.getComputedStyle?.(node);
        const overflowY = style?.overflowY;
        if (overflowY === "auto" || overflowY === "scroll" || overflowY === "overlay") {
          return true;
        }
      }
    }
    node = node.parentElement;
  }
  return false;
}

const KEYBOARD_LINE_STEP_PX = 40;
const KEYBOARD_PAGE_RATIO = 0.85;

const BLOCKING_OVERLAY_SELECTOR = [
  '[role="dialog"]:not([data-state="closed"])',
  '[role="alertdialog"]:not([data-state="closed"])',
  '[role="menu"]:not([data-state="closed"])',
  '[role="listbox"]:not([data-state="closed"])',
  '[aria-modal="true"]:not([data-state="closed"])',
  '.hoxi-modal-panel:not([data-state="closed"])',
  '.hoxi-popover:not([data-state="closed"])',
  '[data-hoxi-side-chat-drawer="true"]',
].join(", ");

const EDITABLE_TARGET_SELECTOR = [
  "input",
  "textarea",
  "select",
  '[contenteditable=""]',
  '[contenteditable="true"]',
  '[contenteditable="plaintext-only"]',
  '[role="textbox"]',
  '[role="combobox"]',
  '[role="searchbox"]',
  ".xterm",
].join(", ");

const ARROW_WIDGET_SELECTOR = [
  '[role="menu"]',
  '[role="menubar"]',
  '[role="menuitem"]',
  '[role="listbox"]',
  '[role="option"]',
  '[role="tree"]',
  '[role="treeitem"]',
  '[role="grid"]',
  '[role="tablist"]',
  '[role="tab"]',
  '[role="slider"]',
  '[role="spinbutton"]',
  '[role="radiogroup"]',
  '[role="radio"]',
  "audio",
  "video",
  "iframe",
  "webview",
].join(", ");

const SPACE_ACTIVATABLE_SELECTOR = [
  "button",
  "a[href]",
  "summary",
  '[role="button"]',
  '[role="link"]',
  '[role="checkbox"]',
  '[role="switch"]',
].join(", ");

const EXTERNAL_PANE_SELECTOR =
  '#workspace-left-nav, #workspace-inspector-pane, [data-hoxi-side-chat-drawer="true"]';

function isVerticallyScrollableElement(node: HTMLElement): boolean {
  if (node.scrollHeight <= node.clientHeight + 1) return false;
  if (node.hasAttribute("data-scrollable")) return true;
  const style = typeof window !== "undefined" ? window.getComputedStyle?.(node) : undefined;
  const overflowY = style?.overflowY;
  return overflowY === "auto" || overflowY === "scroll" || overflowY === "overlay";
}

function hasOtherScrollableAncestor(
  target: Element,
  scroller: TimelineKeyboardScrollerLike,
  doc: Document | null,
): boolean {
  let node: Element | null = target;
  while (node && node !== doc?.body && node !== doc?.documentElement) {
    if (node === (scroller as unknown)) return false;
    if (typeof HTMLElement !== "undefined" && node instanceof HTMLElement) {
      if (isVerticallyScrollableElement(node)) return true;
    }
    node = node.parentElement;
  }
  return false;
}

export function hasVisibleBlockingOverlay(
  doc: Document | null | undefined = typeof document !== "undefined" ? document : null,
  options?: { includeSearch?: boolean },
): boolean {
  if (!doc || typeof doc.querySelectorAll !== "function") return false;
  const selector = options?.includeSearch
    ? `${BLOCKING_OVERLAY_SELECTOR}, [role="search"]`
    : BLOCKING_OVERLAY_SELECTOR;
  const nodes = doc.querySelectorAll(selector);
  for (let i = 0; i < nodes.length; i++) {
    const el = nodes[i];
    if (el.closest('[aria-hidden="true"]')) continue;
    if (typeof el.getBoundingClientRect === "function") {
      const rect = el.getBoundingClientRect();
      if (rect.width <= 0 && rect.height <= 0) continue;
    }
    return true;
  }
  return false;
}

export interface TimelineKeyboardScrollAction {
  nextTop: number;
  upward: boolean;
  loadOlder: boolean;
}

export interface TimelineKeyboardScrollEventLike {
  key: string;
  keyCode?: number;
  defaultPrevented?: boolean;
  isComposing?: boolean;
  metaKey?: boolean;
  ctrlKey?: boolean;
  altKey?: boolean;
  shiftKey?: boolean;
  target?: EventTarget | null;
}

export interface TimelineKeyboardScrollerLike {
  scrollTop: number;
  scrollHeight: number;
  clientHeight: number;
  contains?: (node: Node | null) => boolean;
}

export function resolveTimelineKeyboardScroll(
  event: TimelineKeyboardScrollEventLike,
  scroller: TimelineKeyboardScrollerLike | null | undefined,
  options?: {
    hasOlderTurns?: boolean;
    hasBlockingOverlay?: () => boolean;
    document?: Document | null;
  },
): TimelineKeyboardScrollAction | null {
  if (!scroller || scroller.clientHeight <= 0) return null;
  if (
    event.defaultPrevented ||
    event.isComposing ||
    event.keyCode === 229 ||
    event.key === "Process"
  ) {
    return null;
  }
  if (event.metaKey || event.ctrlKey || event.altKey) return null;
  if (event.shiftKey && event.key !== " ") return null;

  const maxTop = Math.max(0, scroller.scrollHeight - scroller.clientHeight);
  const pageStep = Math.max(
    KEYBOARD_LINE_STEP_PX,
    Math.round(scroller.clientHeight * KEYBOARD_PAGE_RATIO),
  );
  let upward = false;
  let rawTop = scroller.scrollTop;
  switch (event.key) {
    case "ArrowUp":
      upward = true;
      rawTop = scroller.scrollTop - KEYBOARD_LINE_STEP_PX;
      break;
    case "ArrowDown":
      upward = false;
      rawTop = scroller.scrollTop + KEYBOARD_LINE_STEP_PX;
      break;
    case "PageUp":
      upward = true;
      rawTop = scroller.scrollTop - pageStep;
      break;
    case "PageDown":
      upward = false;
      rawTop = scroller.scrollTop + pageStep;
      break;
    case "Home":
      upward = true;
      rawTop = 0;
      break;
    case "End":
      upward = false;
      rawTop = maxTop;
      break;
    case " ":
      upward = Boolean(event.shiftKey);
      rawTop = scroller.scrollTop + (upward ? -pageStep : pageStep);
      break;
    default:
      return null;
  }

  const doc = options?.document ?? (typeof document !== "undefined" ? document : null);
  const blocked = options?.hasBlockingOverlay
    ? options.hasBlockingOverlay()
    : hasVisibleBlockingOverlay(doc);
  if (blocked) return null;

  const targetEl =
    typeof Element !== "undefined" && event.target instanceof Element ? event.target : null;
  const activeEl =
    targetEl && targetEl !== doc?.body && targetEl !== doc?.documentElement
      ? targetEl
      : (doc?.activeElement ?? targetEl);

  if (activeEl && activeEl !== doc?.body && activeEl !== doc?.documentElement) {
    if (
      (activeEl as HTMLElement).isContentEditable ||
      activeEl.closest(EDITABLE_TARGET_SELECTOR)
    ) {
      return null;
    }
    if (activeEl.closest(ARROW_WIDGET_SELECTOR)) return null;
    if (event.key === " " && activeEl.closest(SPACE_ACTIVATABLE_SELECTOR)) return null;

    const insideScroller =
      typeof scroller.contains === "function" && scroller.contains(activeEl);
    if (insideScroller) {
      if (
        activeEl !== (scroller as unknown) &&
        isNestedScrollableWheelTarget(scroller as HTMLElement, activeEl, 0, upward ? -1 : 1)
      ) {
        return null;
      }
    } else {
      if (activeEl.closest(EXTERNAL_PANE_SELECTOR)) return null;
      if (hasOtherScrollableAncestor(activeEl, scroller, doc)) return null;
    }
  }

  const nextTop = Math.max(0, Math.min(maxTop, rawTop));
  const moved = Math.abs(nextTop - scroller.scrollTop) >= 0.5;
  const loadOlder = upward && Boolean(options?.hasOlderTurns);
  if (!moved && !loadOlder) return null;

  return { nextTop, upward, loadOlder };
}

/** True while the transcript scroller is pinned to the live tail. */
export function isFollowingLiveTail(scroller: HTMLElement): boolean {
  return scroller.dataset?.followTail === "true";
}

/**
 * Returns true when a MutationObserver batch consists solely of transient
 * `<span class="hoxi-stream-chunk">` insertions/removals from `StreamRevealText`.
 * Actual line-wrap height growth is already observed synchronously by
 * `ResizeObserver`, so skipping `schedule()` for chunk-only DOM churn avoids
 * redundant 60/120Hz layout reads (`scrollHeight`) while streaming within a line.
 */
function isStreamChunkRecord(record: MutationRecord): boolean {
  if (record.type !== "childList") return false;
  for (let i = 0; i < record.addedNodes.length; i++) {
    const node = record.addedNodes[i];
    if (!(node instanceof Element) || !node.classList.contains("hoxi-stream-chunk")) {
      return false;
    }
  }
  for (let i = 0; i < record.removedNodes.length; i++) {
    const node = record.removedNodes[i];
    if (!(node instanceof Element) || !node.classList.contains("hoxi-stream-chunk")) {
      return false;
    }
  }
  return true;
}

export function isStreamChunkMutationOnly(records: Iterable<MutationRecord>): boolean {
  let sawRecord = false;
  for (const record of records) {
    sawRecord = true;
    if (!isStreamChunkRecord(record)) return false;
  }
  return sawRecord;
}

/**
 * Ignores internal streaming churn that cannot grow the outer timeline without
 * also firing ResizeObserver (StreamRevealText chunks and nested shell output).
 */
export function isInternalStreamMutationOnly(records: Iterable<MutationRecord>): boolean {
  let sawRecord = false;
  for (const record of records) {
    sawRecord = true;
    if (isStreamChunkRecord(record)) continue;
    const target = record.target;
    if (
      record.type === "childList" &&
      typeof Element !== "undefined" &&
      target instanceof Element &&
      typeof target.closest === "function" &&
      target.closest("[data-shell-output-scroller]")
    ) {
      continue;
    }
    return false;
  }
  return sawRecord;
}

// Keep following layout changes without pulling readers away from older messages.
export function createTimelineScroll(
  getScroller: () => HTMLDivElement | undefined,
  enabled: () => boolean,
) {
  let following = true;
  let frame: number | undefined;
  let previousScrollTop = 0;
  let previousScrollHeight = 0;
  // Scrollbar drags and touch scrolls emit only scroll events, so upward movement
  // counts as reader intent only while one of them is in progress.
  let pointerScrolling = false;
  let lastUserInputAt = 0;
  const [awayFromBottom, setAwayFromBottom] = createSignal(false);

  const distanceFromBottom = (scroller: HTMLElement) =>
    scroller.scrollHeight - scroller.scrollTop - scroller.clientHeight;

  const syncOverflowAnchor = (scroller?: HTMLElement) => {
    const el = scroller ?? getScroller();
    if (!el?.style) return;
    // Disable native browser scroll anchoring while JS auto-follow is active so
    // WebKit doesn't fight ResizeObserver's jumpToBottom() during streaming;
    // re-enable it when the reader scrolls up so their reading position stays anchored.
    const nextAnchor = enabled() && following ? "none" : "auto";
    if (el.style.overflowAnchor !== nextAnchor) {
      el.style.overflowAnchor = nextAnchor;
    }
    if (el.dataset) {
      const nextFollow = enabled() && following ? "true" : "false";
      if (el.dataset.followTail !== nextFollow) {
        el.dataset.followTail = nextFollow;
      }
    }
  };

  const updatePosition = () => {
    const scroller = getScroller();
    if (scroller && scroller.clientHeight > 0) {
      setAwayFromBottom(distanceFromBottom(scroller) >= AWAY_THRESHOLD);
    }
    syncOverflowAnchor(scroller);
  };

  const jumpToBottom = () => {
    const scroller = getScroller();
    if (!scroller || scroller.clientHeight === 0) return;
    following = true;
    lastUserInputAt = 0;
    syncOverflowAnchor(scroller);
    scroller.scrollTop = scroller.scrollHeight;
    previousScrollTop = scroller.scrollTop;
    previousScrollHeight = scroller.scrollHeight;
    setAwayFromBottom(false);
  };

  const smoothToBottom = () => {
    // Direct scrollTop assignment (KiloCode pattern) avoids WebKit's 300ms async
    // smooth scroll animation fighting live ResizeObserver/MutationObserver pins.
    jumpToBottom();
  };

  const schedule = () => {
    syncOverflowAnchor();
    if (!enabled() || !following || frame !== undefined) return;
    frame = requestAnimationFrame(() => {
      frame = undefined;
      const scroller = getScroller();
      if (!scroller || !enabled() || !following || scroller.clientHeight === 0) return;
      jumpToBottom();
    });
  };

  return {
    schedule,
    awayFromBottom,
    updatePosition,
    jumpToBottom,
    smoothToBottom,
    isFollowing() {
      return following;
    },
    markUserScrollInput() {
      lastUserInputAt = Date.now();
    },
    noteTopPrepend(delta: number) {
      if (!(delta > 0)) return;
      previousScrollTop += delta;
      previousScrollHeight += delta;
    },
    resume() {
      following = true;
      lastUserInputAt = 0;
      const scroller = getScroller();
      if (scroller) {
        previousScrollTop = scroller.scrollTop;
        previousScrollHeight = scroller.scrollHeight;
      }
      syncOverflowAnchor(scroller);
      schedule();
    },
    pause() {
      following = false;
      const scroller = getScroller();
      if (scroller) {
        previousScrollTop = scroller.scrollTop;
        previousScrollHeight = scroller.scrollHeight;
      }
      syncOverflowAnchor(scroller);
      if (frame !== undefined) cancelAnimationFrame(frame);
      frame = undefined;
    },
    // Wheel and keyboard intent call pause() directly, before their async scroll lands.
    setPointerScrolling(active: boolean) {
      pointerScrolling = active;
      if (active) lastUserInputAt = Date.now();
    },
    onScroll() {
      const scroller = getScroller();
      if (!scroller || scroller.clientHeight === 0) return false;
      // Upward movement alone is not reader intent: when content shrinks the
      // browser clamps scrollTop upward, and if more output lands before the
      // scroll event is dispatched it looks like distanceFromBottom grew.
      // Compare actual upward scrollTop delta (`upwardDelta`) rather than `distance`.
      const currentTop = scroller.scrollTop;
      const currentHeight = scroller.scrollHeight;
      const heightDelta = currentHeight - previousScrollHeight;
      const previousDistance = Math.max(
        0,
        previousScrollHeight - previousScrollTop - scroller.clientHeight
      );
      const distance = distanceFromBottom(scroller);
      const upwardDelta =
        heightDelta < 0
          ? Math.max(0, previousScrollTop + heightDelta - currentTop)
          : previousScrollTop - currentTop;
      const heightChanged = heightDelta !== 0;
      const movedUp = upwardDelta > 1;
      const movedDown = currentTop - previousScrollTop > 1 && previousDistance - distance > 1;
      previousScrollTop = currentTop;
      previousScrollHeight = currentHeight;
      const hasRecentUserInput =
        pointerScrolling ||
        (lastUserInputAt > 0 && Date.now() - lastUserInputAt < USER_INPUT_GRACE_MS);

      if (
        distance <= REFOLLOW_THRESHOLD ||
        (!pointerScrolling && movedDown && distance <= DOWNWARD_REFOLLOW_THRESHOLD)
      ) {
        following = true;
        lastUserInputAt = 0;
      } else if (movedUp && (hasRecentUserInput || (!heightChanged && upwardDelta > READ_AWAY_THRESHOLD))) {
        following = false;
      } else if (following && enabled() && !hasRecentUserInput && distance > 0) {
        // Self-healing pin (KiloCode pattern): if a same-frame DOM swap clamped
        // scrollTop upward without user input, re-pin immediately before paint.
        scroller.scrollTop = scroller.scrollHeight;
        previousScrollTop = scroller.scrollTop;
        previousScrollHeight = scroller.scrollHeight;
      }
      updatePosition();
      return !following;
    },
    observe(content: HTMLDivElement) {
      const pinOrUpdate = () => {
        if (enabled() && following && !pointerScrolling) {
          // ResizeObserver and MutationObserver run before paint; follow now.
          if (frame !== undefined) cancelAnimationFrame(frame);
          frame = undefined;
          jumpToBottom();
        } else {
          updatePosition();
        }
      };
      const observer = new ResizeObserver(pinOrUpdate);
      observer.observe(content);
      const scroller = getScroller();
      if (scroller) {
        syncOverflowAnchor(scroller);
        observer.observe(scroller);
      }
      let mutationObserver: MutationObserver | undefined;
      if (typeof MutationObserver === "function" && typeof Node !== "undefined" && content instanceof Node) {
        mutationObserver = new MutationObserver((records) => {
          if (isInternalStreamMutationOnly(records)) return;
          schedule();
        });
        mutationObserver.observe(content, {
          childList: true,
          subtree: true,
        });
      }
      schedule();
      return () => {
        observer.disconnect();
        mutationObserver?.disconnect();
        if (frame !== undefined) cancelAnimationFrame(frame);
      };
    },
  };
}
