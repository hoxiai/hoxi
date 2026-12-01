// web/src/components/models/CustomEndpointUnsavedDialog.tsx
import { createEffect, onCleanup, Show, type Accessor } from "solid-js";
import { AlertTriangle, Check, LoaderCircle } from "lucide-solid";
import { t } from "../../i18n";
import { Presence } from "../motion/Presence";

interface CustomEndpointUnsavedDialogProps {
  open: Accessor<boolean>;
  canSave: Accessor<boolean>;
  saving: Accessor<boolean>;
  onStay: () => void;
  onDiscard: () => void;
  onSaveAndLeave: () => void;
}

export default function CustomEndpointUnsavedDialog(props: CustomEndpointUnsavedDialogProps) {
  createEffect(() => {
    if (!props.open()) return;
    const onKeyDown = (e: KeyboardEvent) => {
      if (e.key !== "Escape") return;
      e.preventDefault();
      e.stopPropagation();
      if (!props.saving()) props.onStay();
    };
    window.addEventListener("keydown", onKeyDown, true);
    onCleanup(() => window.removeEventListener("keydown", onKeyDown, true));
  });

  return (
    <Presence when={props.open()}>
      {(state) => (
        <div
          data-state={state()}
          class="hoxi-modal-backdrop fixed inset-0 z-50 flex items-center justify-center p-4"
          onClick={() => !props.saving() && props.onStay()}
        >
          <div
            class="hoxi-modal-panel hoxi-elevation-4 w-full max-w-[420px] rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-panel)] p-5 shadow-2xl space-y-4"
            onClick={(e) => e.stopPropagation()}
          >
            <div class="flex items-start gap-3">
              <div class="mt-0.5 flex h-8 w-8 shrink-0 items-center justify-center rounded-xl bg-[var(--warn-surface)] text-[var(--warn-text)]">
                <AlertTriangle size={16} />
              </div>
              <div class="space-y-1 min-w-0">
                <h3 class="text-[14px] font-semibold text-[var(--text-primary)]">
                  {t("models.unsavedChangesTitle")}
                </h3>
                <p class="text-[12px] leading-relaxed text-[var(--text-secondary)]">
                  {props.canSave()
                    ? t("models.unsavedChangesBody")
                    : t("models.unsavedIncompleteBody")}
                </p>
              </div>
            </div>
            <div class="flex items-center justify-end gap-2 pt-1">
              <button
                type="button"
                disabled={props.saving()}
                onClick={props.onStay}
                class="rounded-xl border border-[var(--border-subtle)] bg-[var(--bg-elevated)] px-3 py-1.5 text-[12px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer disabled:opacity-50"
              >
                {t("models.stayHere")}
              </button>
              <button
                type="button"
                disabled={props.saving()}
                onClick={props.onDiscard}
                class="rounded-xl border border-[var(--danger-border)] bg-[var(--danger-surface)] px-3 py-1.5 text-[12px] font-medium text-[var(--danger-text)] hover:opacity-90 cursor-pointer disabled:opacity-50"
              >
                {t("models.discardChanges")}
              </button>
              <Show when={props.canSave()}>
                <button
                  type="button"
                  disabled={props.saving()}
                  onClick={props.onSaveAndLeave}
                  class="inline-flex items-center gap-1.5 rounded-xl bg-[var(--accent-primary)] px-3.5 py-1.5 text-[12px] font-medium text-[var(--accent-foreground)] hover:opacity-90 cursor-pointer disabled:opacity-50"
                >
                  <Show when={!props.saving()} fallback={<LoaderCircle size={12} class="animate-spin" />}>
                    <Check size={12} />
                  </Show>
                  {t("models.saveAndLeave")}
                </button>
              </Show>
            </div>
          </div>
        </div>
      )}
    </Presence>
  );
}
