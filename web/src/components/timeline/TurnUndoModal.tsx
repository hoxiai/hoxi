// web/src/components/timeline/TurnUndoModal.tsx
import { For, onCleanup, onMount, Show } from "solid-js";
import { AlertTriangle, CheckCircle2, RefreshCw, Undo2, X } from "lucide-solid";
import { t } from "../../i18n";
import {
  closeTurnUndoModal,
  confirmTurnUndo,
  openTurnUndoPreview,
  turnUndoModal,
} from "../../store/workspace";

export function TurnUndoModal() {
  onMount(() => {
    const onKeyDown = (ev: KeyboardEvent) => {
      if (ev.key === "Escape" && turnUndoModal()) {
        ev.preventDefault();
        closeTurnUndoModal();
      }
    };
    window.addEventListener("keydown", onKeyDown);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown));
  });

  const actionBadgeClass = (action: string) => {
    switch (action) {
      case "delete":
        return "bg-[var(--danger-surface)] text-[var(--danger-text)]";
      case "restore":
        return "bg-[var(--ok-surface)] text-[var(--ok-text)]";
      default:
        return "bg-[var(--bg-inset)] text-[var(--text-secondary)]";
    }
  };

  const actionLabel = (action: string) => {
    switch (action) {
      case "delete":
        return t("timeline.turnUndoActionDelete");
      case "restore":
        return t("timeline.turnUndoActionRestore");
      default:
        return t("timeline.turnUndoActionModify");
    }
  };

  return (
    <Show when={turnUndoModal()}>
      {(state) => (
        <div
          class="fixed inset-0 z-50 flex items-center justify-center bg-black/45 p-4 backdrop-blur-[2px]"
          onClick={(e) => {
            if (e.target === e.currentTarget) closeTurnUndoModal();
          }}
        >
          <div class="w-full max-w-lg rounded-2xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] shadow-2xl overflow-hidden">
            <div class="flex items-center justify-between gap-3 border-b border-[var(--border-subtle)] px-4 py-3">
              <div class="flex items-center gap-2 min-w-0">
                <Undo2 size={15} class="text-[var(--accent-primary)] shrink-0" />
                <span class="text-[13.5px] font-semibold text-[var(--text-primary)] truncate">
                  {state().preview?.turnIndex
                    ? t("timeline.turnUndoTitleWithTurn", { turn: state().preview!.turnIndex })
                    : t("timeline.turnUndoTitle")}
                </span>
              </div>
              <button
                type="button"
                onClick={closeTurnUndoModal}
                aria-label={t("common.close")}
                class="rounded-lg p-1 text-[var(--text-muted)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)] cursor-pointer"
              >
                <X size={15} />
              </button>
            </div>

            <div class="max-h-[60vh] overflow-y-auto px-4 py-3.5 space-y-3 text-[12.5px]">
              <p class="text-[12px] text-[var(--text-muted)]">
                {t("timeline.turnUndoSubtitle")}
              </p>

              <Show when={state().loading}>
                <div class="py-6 text-center text-[var(--text-muted)]">
                  {t("timeline.turnUndoLoading")}
                </div>
              </Show>

              <Show when={state().appliedCount !== null}>
                <div class="flex items-center gap-2 rounded-xl border border-[var(--ok-border)] bg-[var(--ok-surface)] px-3.5 py-2.5 text-[var(--ok-text)]">
                  <CheckCircle2 size={15} class="shrink-0" />
                  <span>{t("timeline.turnUndoApplied", { count: state().appliedCount ?? 0 })}</span>
                </div>
              </Show>

              <Show when={state().error}>
                <div class="flex items-start gap-2 rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-3.5 py-2.5 text-[var(--danger-text)]">
                  <AlertTriangle size={15} class="mt-0.5 shrink-0" />
                  <span class="break-words">{state().error}</span>
                </div>
              </Show>

              <Show when={state().appliedCount === null ? state().preview : null}>
                {(preview) => (
                  <>
                    <Show when={preview().files.length > 0}>
                      <div class="space-y-1.5">
                        <div class="text-[11.5px] font-medium text-[var(--text-secondary)]">
                          {t("timeline.turnUndoAffectedFiles", { count: preview().files.length })}
                        </div>
                        <div class="rounded-xl border border-[var(--border-subtle)] divide-y divide-[var(--border-subtle)]/60 overflow-hidden">
                          <For each={preview().files}>
                            {(file) => (
                              <div class="flex items-center justify-between gap-2 px-3 py-2 bg-[var(--bg-inset)]/40">
                                <span class="truncate font-mono text-[12px] text-[var(--text-primary)]">
                                  {file.path}
                                </span>
                                <div class="flex items-center gap-2 shrink-0">
                                  <span class="font-mono text-[11px] tabular-nums text-[var(--text-muted)]">
                                    <Show when={file.additions > 0}>
                                      <span class="text-[var(--ok-text)]">+{file.additions}</span>
                                    </Show>
                                    <Show when={file.additions > 0 && file.deletions > 0}>
                                      <span> </span>
                                    </Show>
                                    <Show when={file.deletions > 0}>
                                      <span class="text-[var(--danger-text)]">-{file.deletions}</span>
                                    </Show>
                                  </span>
                                  <span class={`rounded-md px-1.5 py-0.5 text-[10.5px] font-medium ${actionBadgeClass(file.action)}`}>
                                    {actionLabel(file.action)}
                                  </span>
                                </div>
                              </div>
                            )}
                          </For>
                        </div>
                      </div>
                    </Show>

                    <Show when={preview().conflicts.length > 0}>
                      <div class="space-y-1.5">
                        <div class="text-[11.5px] font-medium text-[var(--danger-text)]">
                          {t("timeline.turnUndoConflictsTitle", { count: preview().conflicts.length })}
                        </div>
                        <div class="space-y-1.5">
                          <For each={preview().conflicts}>
                            {(conflict) => (
                              <div class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)]/70 px-3 py-2 text-[11.5px] text-[var(--danger-text)]">
                                <Show when={conflict.path}>
                                  <div class="font-mono font-semibold">{conflict.path}</div>
                                </Show>
                                <div class="opacity-90">{conflict.reason}</div>
                              </div>
                            )}
                          </For>
                        </div>
                      </div>
                    </Show>
                  </>
                )}
              </Show>
            </div>

            <div class="flex items-center justify-between gap-2 border-t border-[var(--border-subtle)] px-4 py-2.5 bg-[var(--bg-inset)]/30">
              <button
                type="button"
                disabled={state().loading || state().applying}
                onClick={() => void openTurnUndoPreview(state().sessionID, state().messageID)}
                class="inline-flex items-center gap-1 rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-2.5 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] disabled:opacity-40 cursor-pointer"
              >
                <RefreshCw size={12} />
                <span>{t("timeline.turnUndoRefreshBtn")}</span>
              </button>
              <div class="flex items-center gap-2">
                <button
                  type="button"
                  onClick={closeTurnUndoModal}
                  class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-panel)] px-3 py-1.5 text-[12px] text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] cursor-pointer"
                >
                  {state().appliedCount !== null ? t("common.close") : t("common.cancel")}
                </button>
                <Show when={state().appliedCount === null}>
                  <button
                    type="button"
                    disabled={state().loading || state().applying || !state().preview?.canApply}
                    onClick={() => void confirmTurnUndo()}
                    class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] disabled:opacity-40 cursor-pointer"
                  >
                    <Undo2 size={13} />
                    <span>
                      {state().applying
                        ? t("timeline.turnUndoApplyingBtn")
                        : t("timeline.turnUndoConfirmBtn")}
                    </span>
                  </button>
                </Show>
              </div>
            </div>
          </div>
        </div>
      )}
    </Show>
  );
}
