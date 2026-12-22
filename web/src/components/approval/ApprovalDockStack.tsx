// web/src/components/approval/ApprovalDockStack.tsx
// Renders docked permission approvals above the composer. A single pending
// request renders directly; multiple concurrent requests (e.g. parallel
// subagents) paginate cleanly with key-pinning so new arrivals never cause
// click-drift or crush the conversation timeline.
import { createEffect, createMemo, createSignal, Show } from "solid-js";
import { ChevronLeft, ChevronRight } from "lucide-solid";
import type { PermissionRequest } from "../../services/sse-types";
import { t } from "../../i18n";
import ApprovalGateCard from "./ApprovalGateCard";

export default function ApprovalDockStack(props: { requests: PermissionRequest[] }) {
  const [pinnedID, setPinnedID] = createSignal<string | null>(null);

  const activeRequest = createMemo<PermissionRequest | undefined>(() => {
    const list = props.requests;
    if (list.length === 0) return undefined;
    const pinned = pinnedID();
    if (pinned) {
      const found = list.find((r) => r.id === pinned);
      if (found) return found;
    }
    return list[0];
  });

  createEffect(() => {
    const req = activeRequest();
    if (req && pinnedID() !== req.id) {
      setPinnedID(req.id);
    } else if (!req && pinnedID() !== null) {
      setPinnedID(null);
    }
  });

  const activeIndex = createMemo(() => {
    const req = activeRequest();
    if (!req) return 0;
    const idx = props.requests.findIndex((r) => r.id === req.id);
    return idx >= 0 ? idx : 0;
  });

  const step = (delta: -1 | 1) => {
    const list = props.requests;
    if (list.length <= 1) return;
    const nextIdx = (activeIndex() + delta + list.length) % list.length;
    setPinnedID(list[nextIdx].id);
  };

  return (
    <Show when={activeRequest()}>
      {(req) => (
        <div class="mb-2.5 space-y-1.5">
          <Show when={props.requests.length > 1}>
            <div class="flex items-center justify-between gap-2 px-1 text-[11.5px] text-[var(--text-secondary)]">
              <span class="font-medium tabular-nums">
                {t("approval.pendingCount", {
                  current: activeIndex() + 1,
                  total: props.requests.length,
                })}
              </span>
              <div class="inline-flex items-center gap-0.5 rounded-lg border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-0.5 py-0.5">
                <button
                  type="button"
                  onClick={() => step(-1)}
                  aria-label={t("approval.quickReviewPrev")}
                  title={t("approval.quickReviewPrev")}
                  class="inline-flex h-5 w-5 items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <ChevronLeft size={12.5} />
                </button>
                <span class="px-1 font-mono text-[11px] tabular-nums text-[var(--text-secondary)]">
                  {`${activeIndex() + 1} / ${props.requests.length}`}
                </span>
                <button
                  type="button"
                  onClick={() => step(1)}
                  aria-label={t("approval.quickReviewNext")}
                  title={t("approval.quickReviewNext")}
                  class="inline-flex h-5 w-5 items-center justify-center rounded text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] transition-colors cursor-pointer"
                >
                  <ChevronRight size={12.5} />
                </button>
              </div>
            </div>
          </Show>
          <Show when={req().id} keyed>
            {(_id) => {
              const current = () => activeRequest();
              return (
                <Show when={current()}>
                  {(resolved) => <ApprovalGateCard request={resolved()} />}
                </Show>
              );
            }}
          </Show>
        </div>
      )}
    </Show>
  );
}
