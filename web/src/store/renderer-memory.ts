import { createSignal } from "solid-js";
import { releaseMarkdownImageCache } from "./markdown-images";
import { releaseIdleSessionMemory } from "./session-transcripts";

const [rendererMemoryLevel, setRendererMemoryLevel] = createSignal<0 | 1 | 2>(0);
export const isReducedRendering = () => rendererMemoryLevel() > 0;
export const isRendererMemoryHigh = () => rendererMemoryLevel() === 2;

// Only release derived state. A page reload would also lose unsent drafts,
// attachments and the reader's position, even if the host kept running.
export function watchRendererMemory(target: EventTarget = window): () => void {
  const handle = (event: Event) => {
    const level = (event as CustomEvent<unknown>).detail;
    if (level !== 0 && level !== 1 && level !== 2) return;
    setRendererMemoryLevel(level);
    if (level > 0) {
      releaseMarkdownImageCache();
      releaseIdleSessionMemory();
    }
  };
  target.addEventListener("hoxi:renderer-memory", handle);
  return () => {
    target.removeEventListener("hoxi:renderer-memory", handle);
    setRendererMemoryLevel(0);
  };
}
