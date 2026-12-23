import type { PromptGhostSuggestion } from "../../store/workspace";
import { hasVisibleBlockingOverlay } from "./timeline-scroll";

export function isComposerIMEEvent(
  event: Pick<KeyboardEvent, "isComposing" | "key" | "keyCode">,
  composing: boolean,
): boolean {
  // WebKit can report isComposing=false for the Enter that commits IME text.
  return composing || event.isComposing || event.keyCode === 229 || event.key === "Process";
}

// macOS WKWebView and some third-party CJK IMEs can emit compositionend
// slightly before the committing Enter/Escape keydown with keyCode=13/27.
export const IME_POST_COMPOSITION_GUARD_MS = 50;

export interface IMECompositionGuard {
  onCompositionStart: () => void;
  onCompositionEnd: () => void;
  reset: () => void;
  isComposing: () => boolean;
  isIMEKeyEvent: (event: Pick<KeyboardEvent, "isComposing" | "key" | "keyCode">) => boolean;
}

export function createIMECompositionGuard(
  now: () => number = () => (typeof performance !== "undefined" ? performance.now() : Date.now()),
): IMECompositionGuard {
  let composing = false;
  let lastEndedAt = -Infinity;
  return {
    onCompositionStart() {
      composing = true;
    },
    onCompositionEnd() {
      composing = false;
      lastEndedAt = now();
    },
    reset() {
      composing = false;
      lastEndedAt = -Infinity;
    },
    isComposing() {
      return composing;
    },
    isIMEKeyEvent(event) {
      if (isComposerIMEEvent(event, composing)) return true;
      if (
        (event.key === "Enter" || event.key === "Escape") &&
        now() - lastEndedAt < IME_POST_COMPOSITION_GUARD_MS
      ) {
        return true;
      }
      return false;
    },
  };
}

export interface ComposerKeyDownDeps<TSuggestion = unknown> {
  isComposing: () => boolean;
  hasAutocomplete: () => boolean;
  getAutocompleteSuggestions: () => readonly TSuggestion[];
  getAutocompleteIndex: () => number;
  setAutocompleteIndex: (updater: (i: number) => number) => void;
  applyAutocomplete: (item: TSuggestion) => void;
  resetAutocomplete: () => void;
  getGhostSuggestion: () => PromptGhostSuggestion | null;
  acceptGhostSuggestion: (suggestion: PromptGhostSuggestion) => void;
  dismissGhostSuggestion: (normalized: string) => void;
  cancelQueuedEdit: () => boolean;
  isBusy: () => boolean;
  onStop: () => void;
  navigateHistory: (dir: "up" | "down") => string | null;
  applyHistoryText: (next: string) => void;
  getSendShortcut: () => "enter" | "mod-enter";
  canSteer?: () => boolean;
  onSend: () => void;
  onQueueSend?: () => void;
  onSteerSend?: () => void;
}

export function createComposerKeyDownHandler<TSuggestion>(
  deps: ComposerKeyDownDeps<TSuggestion>,
): (ev: KeyboardEvent) => void {
  return (ev: KeyboardEvent) => {
    if (isComposerIMEEvent(ev, deps.isComposing())) return;

    const list = deps.getAutocompleteSuggestions();
    if (deps.hasAutocomplete() && list.length > 0) {
      if (ev.key === "ArrowDown") {
        ev.preventDefault();
        deps.setAutocompleteIndex((i) => (i + 1) % list.length);
        return;
      }
      if (ev.key === "ArrowUp") {
        ev.preventDefault();
        deps.setAutocompleteIndex((i) => (i - 1 + list.length) % list.length);
        return;
      }
      if (ev.key === "Tab" || (ev.key === "Enter" && !ev.shiftKey && !ev.isComposing)) {
        ev.preventDefault();
        const chosen = list[deps.getAutocompleteIndex()];
        if (chosen) deps.applyAutocomplete(chosen);
        return;
      }
      if (ev.key === "Escape") {
        ev.preventDefault();
        deps.resetAutocomplete();
        return;
      }
    }

    const ghost = deps.getGhostSuggestion();
    if (
      ghost &&
      !ev.shiftKey &&
      !ev.metaKey &&
      !ev.ctrlKey &&
      !ev.altKey &&
      (ev.key === "Tab" || ev.key === "ArrowRight")
    ) {
      ev.preventDefault();
      deps.acceptGhostSuggestion(ghost);
      return;
    }

    if (ev.key === "Escape" && deps.cancelQueuedEdit()) {
      ev.preventDefault();
      return;
    }

    if (ev.key === "Escape" && deps.isBusy()) {
      ev.preventDefault();
      deps.onStop();
      return;
    }

    if (ev.key === "Escape" && ghost) {
      ev.preventDefault();
      deps.dismissGhostSuggestion(ghost.normalized);
      return;
    }

    if (
      ev.key === "Escape" &&
      !ev.defaultPrevented &&
      !ev.metaKey &&
      !ev.ctrlKey &&
      !ev.altKey &&
      !ev.shiftKey &&
      !hasVisibleBlockingOverlay(undefined, { includeSearch: true })
    ) {
      (ev.currentTarget as HTMLElement | null)?.blur?.();
      return;
    }

    if (
      (ev.key === "ArrowUp" || ev.key === "ArrowDown") &&
      !ev.shiftKey &&
      !ev.metaKey &&
      !ev.ctrlKey &&
      !ev.isComposing
    ) {
      const next = deps.navigateHistory(ev.key === "ArrowUp" ? "up" : "down");
      if (next !== null) {
        ev.preventDefault();
        deps.applyHistoryText(next);
        return;
      }
    }

    if (ev.key === "Enter" && !ev.isComposing) {
      const shouldSend =
        deps.getSendShortcut() === "mod-enter"
          ? ev.metaKey || ev.ctrlKey
          : !ev.shiftKey;
      if (shouldSend) {
        ev.preventDefault();
        if (deps.isBusy()) {
          if (ev.altKey && deps.onSteerSend && (deps.canSteer?.() ?? true)) {
            deps.onSteerSend();
          } else if (deps.onQueueSend) {
            deps.onQueueSend();
          } else {
            deps.onSend();
          }
        } else {
          deps.onSend();
        }
      }
    }
  };
}
