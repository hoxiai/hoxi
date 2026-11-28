// web/src/components/timeline/AwaitingReplyBanner.tsx
import { createMemo, createSignal, Show } from "solid-js";
import { Check, MessageCircleQuestion } from "lucide-solid";
import {
  dismissSessionAwaitingReply,
  isSessionAwaitingReply,
  isSessionBusy,
  workspace,
} from "../../store/workspace";
import { t } from "../../i18n";

/**
 * Compact follow-up banner shown above the composer when the last completed
 * assistant reply ended with an explicit confirmation prompt and no blocking
 * approval/question card is currently active.
 */
export default function AwaitingReplyBanner() {
  const [dismissing, setDismissing] = createSignal(false);

  const session = createMemo(() => {
    const id = workspace.activeSessionID;
    if (!id) return null;
    return workspace.sessions.find((s) => s.id === id) ?? null;
  });

  const visible = createMemo(() => {
    const cur = session();
    if (!cur || cur.parentID) return false;
    if (isSessionBusy(cur.id)) return false;
    if (
      workspace.pendingPermissions.some((p) => p.sessionID === cur.id) ||
      workspace.pendingQuestions.some((q) => q.sessionID === cur.id)
    ) {
      return false;
    }
    return isSessionAwaitingReply(cur.id, cur.awaitingReply);
  });

  const handleDismiss = async () => {
    const cur = session();
    if (!cur || dismissing()) return;
    setDismissing(true);
    try {
      await dismissSessionAwaitingReply(cur.id, cur.directory);
    } finally {
      setDismissing(false);
    }
  };

  return (
    <Show when={visible()}>
      <div
        data-testid="awaiting-reply-banner"
        class="inline-flex max-w-full items-center gap-2 rounded-full border border-[var(--warn-border)]/75 bg-[var(--warn-surface)] px-3 py-1 text-[12px] text-[var(--warn-text)]"
      >
        <MessageCircleQuestion size={13.5} class="shrink-0 text-[var(--warn)]" />
        <span class="truncate">{t("timeline.awaitingReplyBanner")}</span>
        <button
          type="button"
          disabled={dismissing()}
          onClick={() => void handleDismiss()}
          class="inline-flex shrink-0 items-center gap-1 rounded-full border border-[var(--warn-border)]/70 bg-[var(--bg-elevated)]/85 px-2 py-0.5 text-[11px] font-medium text-[var(--text-primary)] hover:bg-[var(--bg-hover)] transition-colors cursor-pointer disabled:opacity-60"
        >
          <Check size={11} class="shrink-0" />
          <span>{t("timeline.dismissAwaitingReply")}</span>
        </button>
      </div>
    </Show>
  );
}
