import { createEffect, onCleanup, onMount } from "solid-js";
import {
  BrowserPointerTracker, browserPoint, observeBrowserZoom, observeBrowserInputCancellation,
  type BrowserAction, type BrowserMenuPoint, type BrowserPreviewScale,
} from "../../store/workspace";
import { t } from "../../i18n";

interface Props {
  image: string;
  width: number;
  height: number;
  identity: string;
  isCurrent: boolean;
  onAction: (action: BrowserAction) => void;
  onKeyboardFocus: () => void;
  onContextMenu: (point: BrowserMenuPoint) => void;
  scale: BrowserPreviewScale;
  passive: boolean;
}

export default function BrowserPreview(props: Props) {
  let scroller!: HTMLDivElement;
  let image!: HTMLImageElement;
  let captured: number | null = null;
  let hostContextPress = false;
  let userScrolled = false;
  let lastProgrammaticLeft = 0;
  let lastProgrammaticTop = 0;
  const pointer = new BrowserPointerTracker();

  // Size the image itself, not an object-fit box: getBoundingClientRect must
  // always describe the entire page, including portions panned out of view.
  function previewWidth() {
    const atHeight = props.height > 0 ? `${100 * props.width / props.height}cqh` : "100%";
    switch (props.scale) {
      case "fill": return `max(100%, ${atHeight})`;
      case "contain": return `min(100%, ${atHeight})`;
      case "fit": return "100%";
      default: return `${props.width * Number(props.scale)}px`;
    }
  }

  function positionPreview() {
    if (!scroller) return;
    // Center wide desktop pages, keep their top visible, and leave both
    // edges reachable. Ordinary frame updates or panel-height changes must
    // not undo a user's manual pan or scroll position.
    const nextLeft = props.scale === "fill" ? (scroller.scrollWidth - scroller.clientWidth) / 2 : 0;
    scroller.scrollLeft = nextLeft;
    scroller.scrollTop = 0;
    lastProgrammaticLeft = scroller.scrollLeft;
    lastProgrammaticTop = scroller.scrollTop;
  }

  function handleScrollerScroll() {
    if (
      Math.abs(scroller.scrollLeft - lastProgrammaticLeft) > 1 ||
      Math.abs(scroller.scrollTop - lastProgrammaticTop) > 1
    ) {
      userScrolled = true;
    }
  }

  function wheel(event: WheelEvent) {
    event.preventDefault();
    if (event.ctrlKey || props.passive) return;
    const unit = event.deltaMode === 1 ? 16 : event.deltaMode === 2 ? scroller.clientHeight : 1;
    const dx = event.shiftKey && !event.deltaX ? event.deltaY : event.deltaX;
    const dy = event.shiftKey && !event.deltaX ? 0 : event.deltaY;
    // Panning is local. Never navigate history or take control of Chrome
    // just because a horizontal swipe reached the edge of a zoomed preview.
    const horizontal = Math.abs(dx) > Math.abs(dy);
    const wide = scroller.scrollWidth > scroller.clientWidth;
    if (horizontal && wide) {
      scroller.scrollLeft += dx * unit;
      userScrolled = true;
      return;
    }
    const bottom = scroller.scrollHeight - scroller.clientHeight;
    if (!horizontal && ((dy > 0 && scroller.scrollTop < bottom - 0.5) || (dy < 0 && scroller.scrollTop > 0.5))) {
      scroller.scrollTop += dy * unit;
      userScrolled = true;
      return;
    }
    if (!props.isCurrent) return;
    const at = point(event.clientX, event.clientY);
    const remoteUnit = event.deltaMode === 2 ? props.height : unit;
    if (at) props.onAction({ action: "wheel", ...at, deltaX: wide ? 0 : dx * remoteUnit, deltaY: dy * remoteUnit });
  }

  function cancel() {
    // A scope or tab change resets the tracker first, so this only releases
    // a press made on the page still shown, even while its frame is replaced.
    const action = pointer.cancel();
    if (action) props.onAction(action);
    if (captured !== null && image?.hasPointerCapture(captured)) image.releasePointerCapture(captured);
    captured = null;
    hostContextPress = false;
  }

  createEffect(() => {
    // The old connection owns remote cleanup; never release into a new scope.
    if (!pointer.bind(props.identity)) return;
    hostContextPress = false;
    if (captured !== null && image?.hasPointerCapture(captured)) image.releasePointerCapture(captured);
    captured = null;
  });

  function point(clientX: number, clientY: number, clamp = false) {
    return browserPoint(image.getBoundingClientRect(), clientX, clientY, { width: props.width, height: props.height }, clamp);
  }

  function handlePointer(event: PointerEvent) {
    // Keep remote selection/focus intact while opening the host menu. Shift
    // preserves access to the page's own right-button interactions.
    if (event.type === "pointerdown" && !pointer.pressed && !event.shiftKey && (event.button === 2 || (event.button === 0 && event.ctrlKey))) {
      hostContextPress = true;
      event.preventDefault(); return;
    }
    if (hostContextPress && !pointer.pressed) {
      if (event.type === "pointerup") hostContextPress = false;
      event.preventDefault(); return;
    }
    if (!event.isPrimary || !pointer.accepts(event.type as "pointerdown" | "pointermove" | "pointerup", props.isCurrent)) return;
    const at = point(event.clientX, event.clientY, pointer.pressed);
    if (!at) return;
    if (event.type === "pointerdown") {
      event.preventDefault();
      if (event.button === 3 || event.button === 4) {
        props.onAction({ action: event.button === 3 ? "back" : "forward" });
        return;
      }
      image.setPointerCapture(event.pointerId);
      captured = event.pointerId;
      props.onKeyboardFocus();
    }
    for (const action of pointer.handle(event as PointerEvent & { type: "pointerdown" | "pointermove" | "pointerup" }, at)) props.onAction(action);
    if (event.type === "pointerup" && !pointer.pressed && captured !== null) {
      if (image.hasPointerCapture(captured)) image.releasePointerCapture(captured);
      captured = null;
    }
  }

  createEffect(() => {
    void props.identity;
    void props.scale;
    userScrolled = false;
    positionPreview();
  });

  onMount(() => {
    const observer = new ResizeObserver(() => {
      if (!userScrolled) positionPreview();
    });
    observer.observe(scroller);
    observer.observe(image);
    onCleanup(() => observer.disconnect());
    const stopZoom = observeBrowserZoom(image, (scaleFactor, x, y) => {
      if (!props.isCurrent || pointer.pressed) return;
      const bounds = image.getBoundingClientRect();
      const at = point(Number.isFinite(x) && x >= bounds.left && x <= bounds.right ? x : bounds.left + bounds.width / 2,
        Number.isFinite(y) && y >= bounds.top && y <= bounds.bottom ? y : bounds.top + bounds.height / 2);
      if (at && scaleFactor !== 1) props.onAction({ action: "zoom", ...at, scaleFactor });
    });
    const stopCancellation = observeBrowserInputCancellation(cancel);
    onCleanup(() => { stopZoom(); stopCancellation(); cancel(); });
  });

  return <div ref={scroller} onScroll={handleScrollerScroll} class="absolute inset-0 flex items-start overflow-auto overscroll-contain [container-type:size] [overflow-anchor:none]">
    <img ref={image} src={props.image} alt={t("inspector.browser.viewport")} inert={props.passive}
      draggable={false} class="m-auto block h-auto w-full max-w-none shrink-0 select-none touch-none"
      style={{ width: previewWidth(), "aspect-ratio": `${props.width} / ${props.height}` }}
      onPointerDown={handlePointer} onPointerMove={handlePointer} onPointerUp={handlePointer}
      onPointerCancel={cancel} onLostPointerCapture={cancel}
      onAuxClick={event => event.preventDefault()}
      onContextMenu={event => {
        event.preventDefault();
        if (event.shiftKey || !props.isCurrent) return;
        const at = point(event.clientX, event.clientY);
        if (at) { cancel(); props.onContextMenu({ ...at, clientX: event.clientX, clientY: event.clientY }); }
      }}
      onWheel={wheel} />
  </div>;
}
