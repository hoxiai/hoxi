import { batch, createSignal } from "solid-js";
import { releaseMarkdownImageCache } from "./markdown-images";
import { releaseIdleSessionMemory } from "./session-transcripts";
import { releaseToolMemoryCaches } from "./tool-memory";

const [rendererMemoryLevel, setRendererMemoryLevel] = createSignal<0 | 1 | 2>(0);
const [isBackgroundRenderingSuspended, setBackgroundRenderingSuspended] = createSignal(false);
export { isBackgroundRenderingSuspended };
export const isReducedRendering = () => rendererMemoryLevel() > 0 || isBackgroundRenderingSuspended();
export const isRendererMemoryHigh = () => rendererMemoryLevel() === 2;

// Only release derived state. A page reload would also lose unsent drafts,
// attachments and the reader's position, even if the host kept running.
export function watchRendererMemory(
  target: EventTarget = window,
  page: (EventTarget & { readonly hidden: boolean; readonly documentElement?: HTMLElement }) | undefined =
    typeof document === "undefined" ? undefined : document,
): () => void {
  const trim = (aggressive = false) => {
    if (page?.hidden) setBackgroundRenderingSuspended(true);
    releaseMarkdownImageCache();
    releaseToolMemoryCaches(aggressive);
    releaseIdleSessionMemory(aggressive);
  };
  const visibilityChanged = () => {
    if (!page?.hidden) setBackgroundRenderingSuspended(false);
    else if (rendererMemoryLevel() > 0) trim(rendererMemoryLevel() === 2);
  };
  const handle = (event: Event) => {
    const level = (event as CustomEvent<unknown>).detail;
    if (level !== 0 && level !== 1 && level !== 2) return;
    batch(() => {
      // Keep graphics relief transient. Do not change the user's wallpaper or
      // motion settings, or invalidate styles on repeated high-memory samples.
      if ((level === 2) !== isRendererMemoryHigh()) {
        page?.documentElement?.toggleAttribute("data-renderer-memory-high", level === 2);
      }
      setRendererMemoryLevel(level);
      // A drop after unmounting rows must not recreate them in the background.
      if (level > 0) trim(level === 2);
    });
  };
  target.addEventListener("hoxi:renderer-memory", handle);
  page?.addEventListener("visibilitychange", visibilityChanged);
  return () => {
    target.removeEventListener("hoxi:renderer-memory", handle);
    page?.removeEventListener("visibilitychange", visibilityChanged);
    page?.documentElement?.removeAttribute("data-renderer-memory-high");
    setRendererMemoryLevel(0);
    setBackgroundRenderingSuspended(false);
  };
}
