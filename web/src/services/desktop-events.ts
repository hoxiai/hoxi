// web/src/services/desktop-events.ts
// Wails runtime event transport. The desktop host emits payload-less wake-ups;
// callers fetch the actual data through the gateway so early events are never lost.

export const DESKTOP_INTENT_EVENT = "hoxi:desktop-intent";

type WailsEventsOn = (eventName: string, callback: (...data: unknown[]) => void) => (() => void) | void;

function wailsEventsOn(): WailsEventsOn | null {
  if (typeof window === "undefined") return null;
  const runtime = (window as unknown as { runtime?: { EventsOn?: WailsEventsOn } }).runtime;
  return typeof runtime?.EventsOn === "function" ? runtime.EventsOn : null;
}

/**
 * Subscribes to desktop intent wake-ups. Returns the listener-specific
 * unsubscribe from `EventsOn`; never uses `EventsOff(name)`, which would drop
 * every listener registered for the event.
 */
export function onDesktopIntent(callback: () => void): () => void {
  if (typeof window === "undefined") return () => {};
  const listener = () => callback();
  const eventsOn = wailsEventsOn();
  const offWails = eventsOn ? eventsOn(DESKTOP_INTENT_EVENT, listener) : undefined;
  const hasDOMEvents =
    typeof window.addEventListener === "function" &&
    typeof window.removeEventListener === "function";
  if (hasDOMEvents) {
    window.addEventListener(DESKTOP_INTENT_EVENT, listener);
    window.addEventListener("focus", listener);
  }
  return () => {
    if (typeof offWails === "function") {
      offWails();
    }
    if (hasDOMEvents) {
      window.removeEventListener(DESKTOP_INTENT_EVENT, listener);
      window.removeEventListener("focus", listener);
    }
  };
}

/** Opens an external URL through the Wails host browser bridge or `window.open` fallback. */
export function openExternalBrowserURL(url: string): void {
  if (typeof window === "undefined" || !url) return;
  const runtime = (window as unknown as { runtime?: { BrowserOpenURL?: (target: string) => void } }).runtime;
  if (typeof runtime?.BrowserOpenURL === "function") {
    runtime.BrowserOpenURL(url);
    return;
  }
  window.open(url, "_blank", "noopener,noreferrer");
}

// Called only by explicit copy/paste gestures. Prefer Wails' native clipboard:
// WebKit's browser clipboard permission can expire while a page RPC is pending.
export async function writeDesktopClipboard(text: string): Promise<void> {
  const runtime = (typeof window === "undefined" ? undefined : window as unknown as {
    runtime?: { ClipboardSetText?: (value: string) => Promise<boolean> };
  })?.runtime;
  if (typeof runtime?.ClipboardSetText === "function") {
    if (!await runtime.ClipboardSetText(text)) throw new Error("Clipboard write failed");
    return;
  }
  if (typeof navigator === "undefined" || !navigator.clipboard?.writeText) throw new Error("Clipboard unavailable");
  await navigator.clipboard.writeText(text);
}

export async function readDesktopClipboard(): Promise<string> {
  const runtime = (typeof window === "undefined" ? undefined : window as unknown as {
    runtime?: { ClipboardGetText?: () => Promise<string> };
  })?.runtime;
  if (typeof runtime?.ClipboardGetText === "function") return runtime.ClipboardGetText();
  if (typeof navigator === "undefined" || !navigator.clipboard?.readText) throw new Error("Clipboard unavailable");
  return navigator.clipboard.readText();
}

export function fillDesktopComposer(text: string): void {
  if (typeof window !== "undefined") {
    window.dispatchEvent(new CustomEvent("hoxi:composer-fill", { detail: { text } }));
  }
}

export interface DesktopFileDropPayload {
  x: number;
  y: number;
  paths: string[];
}

type DesktopFileDropListener = (payload: DesktopFileDropPayload) => void;
type WailsOnFileDrop = (
  callback: (x: number, y: number, paths: string[]) => void,
  useDropTarget?: boolean
) => void;
type WailsOnFileDropOff = () => void;

interface WailsFileDropHost {
  runtime?: {
    OnFileDrop?: WailsOnFileDrop;
    OnFileDropOff?: WailsOnFileDropOff;
  };
  wails?: {
    flags?: {
      enableWailsDragAndDrop?: boolean;
    };
  };
}

const desktopFileDropListeners = new Set<DesktopFileDropListener>();
let desktopFileDropRegistered = false;

function wailsFileDropHost(): WailsFileDropHost | null {
  if (typeof window === "undefined") return null;
  return window as unknown as WailsFileDropHost;
}

function dispatchDesktopFileDrop(x: number, y: number, rawPaths: string[]): void {
  if (!Array.isArray(rawPaths) || rawPaths.length === 0) return;
  const paths = rawPaths
    .map((p) => (typeof p === "string" ? p.trim() : ""))
    .filter(Boolean);
  if (paths.length === 0) return;
  const payload: DesktopFileDropPayload = { x, y, paths };
  for (const listener of Array.from(desktopFileDropListeners)) {
    listener(payload);
  }
}

/**
 * Reports whether the Wails native file/folder drop bridge is active in the
 * current host window (provides real OS paths for dropped folders & files).
 */
export function isDesktopFileDropAvailable(): boolean {
  const host = wailsFileDropHost();
  return Boolean(
    host?.wails?.flags?.enableWailsDragAndDrop &&
      typeof host.runtime?.OnFileDrop === "function"
  );
}

/**
 * Subscribes to Wails native OS file/folder drops over elements marked with
 * `--wails-drop-target: drop`. Coordinates a shared listener set so multiple
 * subscribers never clash with Wails' single-callback `OnFileDrop` guard.
 */
export function onDesktopFileDrop(callback: DesktopFileDropListener): () => void {
  const host = wailsFileDropHost();
  if (!host || typeof host.runtime?.OnFileDrop !== "function") {
    return () => {};
  }
  desktopFileDropListeners.add(callback);
  if (!desktopFileDropRegistered) {
    desktopFileDropRegistered = true;
    host.runtime.OnFileDrop(dispatchDesktopFileDrop, true);
  }
  let active = true;
  return () => {
    if (!active) return;
    active = false;
    desktopFileDropListeners.delete(callback);
    if (desktopFileDropListeners.size === 0 && desktopFileDropRegistered) {
      desktopFileDropRegistered = false;
      host.runtime?.OnFileDropOff?.();
    }
  };
}
