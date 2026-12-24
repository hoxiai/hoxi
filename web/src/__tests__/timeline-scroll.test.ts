import {
  createTimelineScroll,
  isInternalStreamMutationOnly,
  isStreamChunkMutationOnly,
  resolveTimelineKeyboardScroll,
} from "../components/timeline/timeline-scroll";
import { assertDeepEqual, assertEqual, describe, it } from "./test-harness";

describe("Timeline layout following", () => {
  it("follows resize and visibility changes, respects readers, and cancels pending work", () => {
    const g = globalThis as Record<string, unknown>;
    const originals = {
      requestAnimationFrame: g.requestAnimationFrame,
      cancelAnimationFrame: g.cancelAnimationFrame,
      ResizeObserver: g.ResizeObserver,
    };
    let nextFrame = 0;
    const frames = new Map<number, () => void>();
    let resized = () => {};
    let disconnected = false;
    const observed: unknown[] = [];
    g.requestAnimationFrame = (cb: () => void) => {
      frames.set(++nextFrame, cb);
      return nextFrame;
    };
    g.cancelAnimationFrame = (id: number) => frames.delete(id);
    g.ResizeObserver = class {
      constructor(cb: () => void) { resized = cb; }
      observe(target: unknown) { observed.push(target); }
      disconnect() { disconnected = true; }
    };
    const flush = () => {
      const pending = [...frames.values()];
      frames.clear();
      pending.forEach((cb) => cb());
    };
    try {
      let scrollTop = 0;
      const scroller = {
        get scrollTop() { return scrollTop; },
        set scrollTop(value: number) {
          scrollTop = Math.max(0, Math.min(value, this.scrollHeight - this.clientHeight));
        },
        scrollHeight: 1000,
        clientHeight: 400,
      };
      let enabled = true;
      const scroll = createTimelineScroll(() => scroller as HTMLDivElement, () => enabled);
      const dispose = scroll.observe({} as HTMLDivElement);
      assertEqual(observed.length, 2);
      scroll.resume();
      resized();
      assertEqual(scroller.scrollTop, 600);
      assertEqual(scroll.awayFromBottom(), false);
      assertEqual(frames.size, 0);
      flush();
      assertEqual(scroller.scrollTop, 600);
      assertEqual(scroll.awayFromBottom(), false);
      flush();

      // Tool output or an image grows without changing message/part counts.
      scroller.scrollHeight = 1200;
      resized();
      // The resize must be corrected before another animation frame is painted.
      assertEqual(scroller.scrollTop, 800);
      assertEqual(scroll.awayFromBottom(), false);
      flush();
      assertEqual(scroller.scrollTop, 800);
      flush();

      // Reasoning or tool previews can shrink as well as grow.
      scroller.scrollHeight = 1000;
      resized();
      assertEqual(scroller.scrollTop, 600);
      assertEqual(scroll.awayFromBottom(), false);
      flush();
      scroller.scrollHeight = 1200;
      resized();
      assertEqual(scroller.scrollTop, 800);
      flush();

      // Streaming growth can emit a scroll event before the resize callback.
      // Staying at the same offset must not be mistaken for reading history.
      scroller.scrollHeight = 1400;
      assertEqual(scroll.onScroll(), false);
      resized();
      assertEqual(scroller.scrollTop, 1000);
      flush();
      scroller.scrollHeight = 1200;
      resized();
      flush();

      scroller.scrollTop = 200;
      assertEqual(scroll.onScroll(), true);
      assertEqual(scroll.awayFromBottom(), true);
      resized();
      assertEqual(frames.size, 0);
      assertEqual(scroller.scrollTop, 200);

      // Explicitly returning to latest resumes following after reading history.
      scroll.resume();
      flush();
      assertEqual(scroller.scrollTop, 800);
      assertEqual(scroll.awayFromBottom(), false);
      flush();

      scroller.clientHeight = 0;
      scroller.scrollTop = 0;
      scroller.scrollHeight = 1500;
      resized();
      flush();
      assertEqual(scroller.scrollTop, 0);
      assertEqual(scroll.onScroll(), false);
      scroller.clientHeight = 400;
      resized();
      assertEqual(scroller.scrollTop, 1100);
      flush();
      assertEqual(scroller.scrollTop, 1100);
      flush();

      scroll.schedule();
      scroll.pause();
      scroller.scrollTop = 100;
      flush();
      assertEqual(scroller.scrollTop, 100);
      enabled = false;
      scroll.resume();
      resized();
      assertEqual(frames.size, 0);

      // Manual navigation works even with automatic following disabled.
      assertEqual(scroll.awayFromBottom(), true);
      scroll.jumpToBottom();
      assertEqual(scroller.scrollTop, 1100);
      assertEqual(scroll.awayFromBottom(), false);
      assertEqual(scroll.onScroll(), false);
      flush();
      // A scrollbar drag (pointer held) is reader intent even for small moves.
      scroll.setPointerScrolling(true);
      scroller.scrollTop = 1036; // Exactly 64px from the bottom.
      assertEqual(scroll.onScroll(), true);
      assertEqual(scroll.awayFromBottom(), true);
      // Hiding the button is not enough to re-follow: small upward reads must not
      // snap back on the next streamed frame.
      scroller.scrollTop = 1037;
      assertEqual(scroll.onScroll(), true);
      assertEqual(scroll.awayFromBottom(), false);
      scroller.scrollTop = 1096; // 4px from the bottom.
      assertEqual(scroll.onScroll(), false);

      // The user's upward scroll is honoured even while streaming re-anchors every frame.
      scroller.scrollTop = 1000;
      assertEqual(scroll.onScroll(), true);
      resized();
      assertEqual(scroller.scrollTop, 1000);
      scroll.setPointerScrolling(false);
      scroll.jumpToBottom();

      // A collapsing group clamps scrollTop upward; more output lands before the
      // scroll event is dispatched. That is not the reader scrolling away.
      enabled = true;
      scroller.scrollHeight = 1400;
      scroll.jumpToBottom();
      assertEqual(scroller.scrollTop, 1000);
      scroller.scrollHeight = 1250;
      scroller.scrollTop = 1000; // clamped to 850
      scroller.scrollHeight = 1290;
      assertEqual(scroll.onScroll(), false);
      resized();
      assertEqual(scroller.scrollTop, 890);
      // Without pointer events, a clear read-away still pauses following.
      scroller.scrollTop = 400;
      assertEqual(scroll.onScroll(), true);
      scroller.scrollHeight = 1500;
      resized();
      assertEqual(scroller.scrollTop, 400);
      scroller.scrollHeight = 1100;
      scroll.jumpToBottom();

      enabled = true;
      scroll.jumpToBottom();
      flush();
      scroller.scrollHeight = 1700;
      resized();
      assertEqual(scroller.scrollTop, 1300);
      flush();
      assertEqual(scroller.scrollTop, 1300);
      assertEqual(scroll.awayFromBottom(), false);
      flush();
      scroll.schedule();

      // Send Now starts following before removing the queued card. Its layout
      // shrink can emit a scroll event before ResizeObserver runs.
      scroller.scrollTop = 200;
      assertEqual(scroll.onScroll(), true);
      scroll.jumpToBottom();
      scroller.scrollHeight = 1400;
      scroller.scrollTop = 1000;
      assertEqual(scroll.onScroll(), false);
      resized();
      assertEqual(scroller.scrollTop, 1000);
      flush();
      scroller.scrollHeight = 1800;
      resized();
      // A small shrink-clamp (e.g. 5px) combined with a large burst of new
      // streamed content (>240px) must NOT be mistaken for reader upward scroll,
      // and onScroll() must immediately self-heal scrollTop to the bottom.
      scroller.scrollHeight = 1795;
      scroller.scrollTop = 1400; // clamped to 1395 (-5px)
      scroller.scrollHeight = 2150; // +355px burst before scroll event fires
      assertEqual(scroll.onScroll(), false);
      assertEqual(scroller.scrollTop, 1750);
      assertEqual(scroll.awayFromBottom(), false);

      // A large activity-group or reasoning collapse (>240px) clamping scrollTop
      // upward without user input must NOT pause following, and must self-heal.
      scroller.scrollHeight = 1600;
      scroller.scrollTop = 1750; // clamped to 1200 (-550px > READ_AWAY_THRESHOLD)
      scroller.scrollHeight = 1720; // +120px new step before scroll event fires
      assertEqual(scroll.onScroll(), false);
      assertEqual(scroll.isFollowing(), true);
      assertEqual(scroller.scrollTop, 1320);
      assertEqual(scroll.awayFromBottom(), false);
      scroller.scrollHeight = 2150;
      resized();

      // Scrolling down with wheel/trackpad into the bottom padding (<=28px)
      // re-engages auto-follow so there is no dead zone with a hidden button.
      scroller.scrollTop = 1400;
      assertEqual(scroll.onScroll(), true);
      assertEqual(scroll.isFollowing(), false);
      scroller.scrollTop = 1730; // 20px from bottom, moving down without pointer drag
      assertEqual(scroll.onScroll(), false);
      assertEqual(scroll.isFollowing(), true);

      // Prepending older turns at the top shifts scrollTop and scrollHeight by +delta;
      // noteTopPrepend(delta) must prevent onScroll() from misinterpreting the
      // compensated scrollTop increase as downward scrolling near the bottom.
      scroller.scrollTop = 1730;
      scroll.pause();
      assertEqual(scroll.isFollowing(), false);
      scroller.scrollHeight += 500;
      scroller.scrollTop += 500;
      scroll.noteTopPrepend(500);
      assertEqual(scroll.onScroll(), true);
      assertEqual(scroll.isFollowing(), false);

      scroll.schedule();
      dispose();
      assertEqual(disconnected, true);
      assertEqual(frames.size, 0);
    } finally {
      Object.assign(g, originals);
    }
  });

  it("ignores MutationObserver batches that only add or remove hoxi-stream-chunk spans", () => {
    const g = globalThis as Record<string, unknown>;
    const originalElement = g.Element;
    class FakeElement {
      classList: { contains: (cls: string) => boolean };
      constructor(classes: string[]) {
        this.classList = { contains: (cls: string) => classes.includes(cls) };
      }
    }
    g.Element = FakeElement;
    try {
      const chunkEl = new FakeElement(["hoxi-stream-chunk"]);
      const paragraphEl = new FakeElement(["prose"]);
      const makeRecord = (added: unknown[], removed: unknown[], type = "childList"): MutationRecord =>
        ({ type, addedNodes: added, removedNodes: removed }) as unknown as MutationRecord;

      assertEqual(isStreamChunkMutationOnly([makeRecord([chunkEl], [])]), true);
      assertEqual(isStreamChunkMutationOnly([makeRecord([], [chunkEl])]), true);
      assertEqual(isStreamChunkMutationOnly([makeRecord([chunkEl], [chunkEl])]), true);
      assertEqual(isStreamChunkMutationOnly([makeRecord([chunkEl, paragraphEl], [])]), false);
      assertEqual(isStreamChunkMutationOnly([makeRecord([], [paragraphEl])]), false);
      assertEqual(isStreamChunkMutationOnly([makeRecord([{ nodeType: 3 }], [])]), false);
      assertEqual(isStreamChunkMutationOnly([]), false);
    } finally {
      g.Element = originalElement;
    }
  });

  it("ignores childList mutations inside nested shell output scrollers while keeping outer mutations", () => {
    const g = globalThis as Record<string, unknown>;
    const originalElement = g.Element;
    class FakeElement {
      classList: { contains: (cls: string) => boolean };
      private insideShell: boolean;
      constructor(classes: string[], insideShell = false) {
        this.classList = { contains: (cls: string) => classes.includes(cls) };
        this.insideShell = insideShell;
      }
      closest(selector: string) {
        return selector === "[data-shell-output-scroller]" && this.insideShell ? this : null;
      }
    }
    g.Element = FakeElement;
    try {
      const shellPre = new FakeElement([], true);
      const outerDiv = new FakeElement([], false);
      const chunkEl = new FakeElement(["hoxi-stream-chunk"]);
      const makeRecord = (target: unknown, added: unknown[], removed: unknown[] = []): MutationRecord =>
        ({ type: "childList", target, addedNodes: added, removedNodes: removed }) as unknown as MutationRecord;

      assertEqual(isInternalStreamMutationOnly([makeRecord(shellPre, [{ nodeType: 3 }])]), true);
      assertEqual(isInternalStreamMutationOnly([makeRecord(shellPre, [{ nodeType: 3 }]), makeRecord(outerDiv, [chunkEl])]), true);
      assertEqual(isInternalStreamMutationOnly([makeRecord(outerDiv, [{ nodeType: 3 }])]), false);
      assertEqual(isInternalStreamMutationOnly([]), false);
    } finally {
      g.Element = originalElement;
    }
  });

  it("skips layout, overlay scans and history lookups for non-scroll keys and IME", () => {
    const unexpected = (): never => { throw new Error("unexpected keyboard scroll work"); };
    const scroller = {
      get clientHeight() { return unexpected(); },
      get scrollHeight() { return unexpected(); },
      get scrollTop() { return unexpected(); },
    };
    for (const event of [
      { key: "a" }, { key: "Escape" }, { key: "Process" }, { key: " ", isComposing: true },
      { key: "ArrowUp", keyCode: 229 }, { key: "End", ctrlKey: true }, { key: "Home", defaultPrevented: true },
    ]) {
      assertEqual(resolveTimelineKeyboardScroll(event, scroller, {
        hasBlockingOverlay: unexpected, get hasOlderTurns() { return unexpected(); },
      }), null);
    }
  });

  it("resolves keyboard scroll actions and guards modifiers, overlays, and boundaries", () => {
    const scroller = { scrollTop: 600, scrollHeight: 1600, clientHeight: 500 };

    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp" }, scroller), {
      nextTop: 560,
      upward: true,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "ArrowDown" }, scroller), {
      nextTop: 640,
      upward: false,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "PageUp" }, scroller), {
      nextTop: 175,
      upward: true,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "PageDown" }, scroller), {
      nextTop: 1025,
      upward: false,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "Home" }, scroller), {
      nextTop: 0,
      upward: true,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: "End" }, scroller), {
      nextTop: 1100,
      upward: false,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: " " }, scroller), {
      nextTop: 1025,
      upward: false,
      loadOlder: false,
    });
    assertDeepEqual(resolveTimelineKeyboardScroll({ key: " ", shiftKey: true }, scroller), {
      nextTop: 175,
      upward: true,
      loadOlder: false,
    });

    // Modifiers, IME, prevented events, hidden scrollers, and active overlays must not scroll.
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", shiftKey: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", metaKey: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", ctrlKey: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", altKey: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", defaultPrevented: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", isComposing: true }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp", keyCode: 229 }, scroller), null);
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp" }, { ...scroller, clientHeight: 0 }), null);
    assertEqual(
      resolveTimelineKeyboardScroll({ key: "ArrowUp" }, scroller, { hasBlockingOverlay: () => true }),
      null,
    );

    // At top edge: no-op without older turns, triggers loadOlder when earlier turns exist.
    const atTop = { ...scroller, scrollTop: 0 };
    assertEqual(resolveTimelineKeyboardScroll({ key: "ArrowUp" }, atTop), null);
    assertDeepEqual(
      resolveTimelineKeyboardScroll({ key: "ArrowUp" }, atTop, { hasOlderTurns: true }),
      { nextTop: 0, upward: true, loadOlder: true },
    );
  });
});
