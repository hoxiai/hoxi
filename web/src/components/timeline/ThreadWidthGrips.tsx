// web/src/components/timeline/ThreadWidthGrips.tsx
import { createSignal, onCleanup } from "solid-js";
import { t } from "../../i18n";
import {
  clampThreadWidthPx,
  resetThreadMaxWidth,
  setThreadMaxWidthPx,
} from "../../store/workspace";

export default function ThreadWidthGrips(props: {
  columnEl: () => HTMLDivElement | undefined;
}) {
  const [draggingSide, setDraggingSide] = createSignal<"left" | "right" | null>(null);
  let activeCleanup: (() => void) | null = null;

  const stopDrag = () => {
    if (activeCleanup) {
      activeCleanup();
      activeCleanup = null;
    }
    setDraggingSide(null);
  };

  onCleanup(stopDrag);

  const startDrag = (side: "left" | "right", ev: PointerEvent) => {
    if (ev.button !== 0) return;
    const col = props.columnEl();
    if (!col) return;
    ev.preventDefault();
    stopDrag();

    const target = ev.currentTarget as HTMLElement | null;
    const pointerId = ev.pointerId;
    try {
      target?.setPointerCapture(pointerId);
    } catch {
      /* ignore if synthetic event */
    }
    const style = window.getComputedStyle(col);
    const padX = (parseFloat(style.paddingLeft) || 0) + (parseFloat(style.paddingRight) || 0);
    const startWidth = Math.max(320, col.getBoundingClientRect().width - padX);
    const startX = ev.clientX;
    const sign = side === "right" ? 1 : -1;
    let latest = startWidth;
    let hasMoved = false;

    setDraggingSide(side);
    const prevCursor = document.body.style.cursor;
    document.body.style.cursor = "col-resize";

    const onMove = (moveEv: PointerEvent) => {
      if (Math.abs(moveEv.clientX - startX) < 2 && !hasMoved) return;
      hasMoved = true;
      const delta = (moveEv.clientX - startX) * sign * 2;
      latest = clampThreadWidthPx(startWidth + delta);
      setThreadMaxWidthPx(latest, false);
    };

    const finish = (commit: boolean) => {
      if (commit && hasMoved) {
        setThreadMaxWidthPx(latest, true);
      }
      stopDrag();
    };
    const onPointerUp = () => finish(true);
    const onAbort = () => finish(false);

    window.addEventListener("pointermove", onMove);
    window.addEventListener("pointerup", onPointerUp);
    window.addEventListener("pointercancel", onAbort);
    window.addEventListener("blur", onAbort);

    activeCleanup = () => {
      try {
        if (target?.hasPointerCapture?.(pointerId)) {
          target.releasePointerCapture(pointerId);
        }
      } catch {
        /* ignore */
      }
      window.removeEventListener("pointermove", onMove);
      window.removeEventListener("pointerup", onPointerUp);
      window.removeEventListener("pointercancel", onAbort);
      window.removeEventListener("blur", onAbort);
      document.body.style.cursor = prevCursor;
    };
  };

  const tip = () => t("timeline.threadWidthGripTooltip");

  return (
    <>
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label={tip()}
        title={tip()}
        tabIndex={-1}
        data-dragging={draggingSide() === "left" ? "true" : undefined}
        onPointerDown={(ev) => startDrag("left", ev)}
        onDblClick={() => resetThreadMaxWidth()}
        class="hoxi-thread-grip -left-1 z-10 hidden md:flex"
      />
      <div
        role="separator"
        aria-orientation="vertical"
        aria-label={tip()}
        title={tip()}
        tabIndex={-1}
        data-dragging={draggingSide() === "right" ? "true" : undefined}
        onPointerDown={(ev) => startDrag("right", ev)}
        onDblClick={() => resetThreadMaxWidth()}
        class="hoxi-thread-grip -right-1 z-10 hidden md:flex"
      />
    </>
  );
}
