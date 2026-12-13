// web/src/components/timeline/ShellOutputView.tsx
// Renders Shell ToolCard output with ANSI SGR color styling and clickable
// workspace `path:line` error/stack references that jump straight into Inspector.
import { createEffect, createMemo, For, onCleanup, Show } from "solid-js";
import { t } from "../../i18n";
import { isTesterPortalMode, openFileInInspector } from "../../store/workspace";
import {
  parseShellOutputRuns,
  stabilizeShellOutputRuns,
  type AnsiRun,
  type AnsiStyle,
} from "./ansi-output";

const MAX_RICH_RENDER_CHARS = 32 * 1024;
const BOTTOM_REFOLLOW_PX = 4;
const DOWNWARD_REFOLLOW_PX = 12;

function styleObj(style?: AnsiStyle) {
  if (!style) return undefined;
  return {
    color: style.fg,
    "background-color": style.bg,
    "font-weight": style.bold ? "600" : undefined,
    opacity: style.dim ? "0.68" : undefined,
    "font-style": style.italic ? "italic" : undefined,
    "text-decoration": style.underline ? "underline" : undefined,
  };
}

function createPlainRunNode(text: string): Node | string {
  return typeof document !== "undefined" ? document.createTextNode(text) : text;
}

export default function ShellOutputView(props: {
  rawOutput: string;
  plainOutput: string;
  autoFollow?: boolean;
  setRef?: (el: HTMLPreElement | undefined) => void;
}) {
  let preRef: HTMLPreElement | undefined;
  let userScrolledUp = false;
  let lastScrollTop = 0;

  const rawOutput = createMemo(() => props.rawOutput || "");
  const plainOutput = createMemo(() => props.plainOutput || "");
  const useRich = createMemo(() => rawOutput().length <= MAX_RICH_RENDER_CHARS);
  const runs = createMemo<AnsiRun[]>((prev) => {
    if (!useRich()) return [];
    const parsed = parseShellOutputRuns(rawOutput());
    return prev && prev.length > 0 ? stabilizeShellOutputRuns(prev, parsed) : parsed;
  });

  const pinToBottom = () => {
    if (!preRef || userScrolledUp) return;
    preRef.scrollTop = preRef.scrollHeight;
    lastScrollTop = preRef.scrollTop;
  };

  const onScroll = () => {
    if (!preRef) return;
    const top = preRef.scrollTop;
    const distance = preRef.scrollHeight - preRef.clientHeight - top;
    if (distance <= BOTTOM_REFOLLOW_PX || (top > lastScrollTop + 1 && distance <= DOWNWARD_REFOLLOW_PX)) {
      userScrolledUp = false;
    } else if (top < lastScrollTop - 2) {
      userScrolledUp = true;
    }
    lastScrollTop = top;
  };

  const onWheel = (e: WheelEvent) => {
    if (e.deltaY < 0 && preRef && preRef.scrollTop > 0) {
      userScrolledUp = true;
    }
  };

  // Pin to the live tail synchronously in the same frame after DOM reconciliation,
  // avoiding a nested rAF that paints a 1-frame scroll jump before restoring scrollTop.
  createEffect(() => {
    if (!props.autoFollow) return;
    void runs();
    void plainOutput();
    pinToBottom();
  });

  // Keep pinned while the collapsible drawer animates its height open (0fr -> 1fr).
  createEffect(() => {
    if (!props.autoFollow || !preRef || typeof ResizeObserver !== "function") return;
    const el = preRef;
    pinToBottom();
    const observer = new ResizeObserver(pinToBottom);
    observer.observe(el);
    onCleanup(() => observer.disconnect());
  });

  onCleanup(() => {
    props.setRef?.(undefined);
    preRef = undefined;
  });

  const renderRun = (run: AnsiRun) => {
    if (run.fileRef) {
      const refTarget = run.fileRef;
      return (
        <Show
          when={!isTesterPortalMode()}
          fallback={
            run.style ? (
              <span style={styleObj(run.style)}>{run.text}</span>
            ) : (
              createPlainRunNode(run.text)
            )
          }
        >
          <button
            type="button"
            onClick={(ev) => {
              ev.stopPropagation();
              openFileInInspector(refTarget.path, refTarget.line);
            }}
            title={t("toolCard.openFileLineTooltip", {
              file: refTarget.path,
              line: refTarget.line,
            })}
            style={styleObj(run.style)}
            class="inline font-mono text-[#79c0ff] underline decoration-[#79c0ff]/45 underline-offset-2 hover:text-[#a5d6ff] hover:decoration-[#a5d6ff] cursor-pointer"
          >
            {run.text}
          </button>
        </Show>
      );
    }
    if (run.style) {
      return <span style={styleObj(run.style)}>{run.text}</span>;
    }
    return createPlainRunNode(run.text);
  };

  return (
    <pre
      ref={(el) => {
        preRef = el;
        props.setRef?.(el);
      }}
      data-scrollable
      data-shell-output-scroller="true"
      onScroll={onScroll}
      onWheel={onWheel}
      class="max-h-[260px] overflow-auto px-3.5 py-2.5 text-[12px] leading-[1.55] text-[#e6edf3] whitespace-pre-wrap break-all selectable-text"
    >
      <Show when={useRich()} fallback={plainOutput()}>
        <For each={runs()}>{(run) => renderRun(run)}</For>
      </Show>
    </pre>
  );
}
