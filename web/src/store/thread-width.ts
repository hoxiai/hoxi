// web/src/store/thread-width.ts
import { createSignal } from "solid-js";
import { readStorageItem, removeStorageItem, writeStorageItem } from "./workspace-state";

export const THREAD_WIDTH_STORAGE_KEY = "hoxi.threadMaxWidth";
export const MIN_THREAD_WIDTH_PX = 560;
export const MAX_THREAD_WIDTH_PX = 1440;

export function clampThreadWidthPx(px: number): number {
  if (!Number.isFinite(px)) return MIN_THREAD_WIDTH_PX;
  return Math.round(Math.min(MAX_THREAD_WIDTH_PX, Math.max(MIN_THREAD_WIDTH_PX, px)));
}

function loadInitialThreadWidth(): number | null {
  const raw = readStorageItem(THREAD_WIDTH_STORAGE_KEY);
  if (!raw) return null;
  const parsed = Number(raw);
  if (!Number.isFinite(parsed) || parsed <= 0) return null;
  return clampThreadWidthPx(parsed);
}

const [threadMaxWidthPx, setThreadMaxWidthSignal] = createSignal<number | null>(
  loadInitialThreadWidth(),
);

export { threadMaxWidthPx };

export function syncThreadWidthToDOM(px: number | null = threadMaxWidthPx()): void {
  if (typeof document === "undefined") return;
  if (px === null) {
    document.documentElement.style.removeProperty("--thread-max-width");
  } else {
    document.documentElement.style.setProperty("--thread-max-width", `${clampThreadWidthPx(px)}px`);
  }
}

export function setThreadMaxWidthPx(px: number | null, persist = true): void {
  if (px === null) {
    setThreadMaxWidthSignal(null);
    if (persist) removeStorageItem(THREAD_WIDTH_STORAGE_KEY);
    syncThreadWidthToDOM(null);
    return;
  }
  const clamped = clampThreadWidthPx(px);
  setThreadMaxWidthSignal(clamped);
  if (persist) writeStorageItem(THREAD_WIDTH_STORAGE_KEY, String(clamped));
  syncThreadWidthToDOM(clamped);
}

export function resetThreadMaxWidth(): void {
  setThreadMaxWidthPx(null, true);
}

syncThreadWidthToDOM();
