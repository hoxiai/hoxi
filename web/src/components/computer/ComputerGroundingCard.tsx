import { createSignal, For, Show } from "solid-js";
import { ChevronDown, ChevronRight, Crosshair } from "lucide-solid";
import { createComputerGroundingController } from "../../store/workspace";
import { t } from "../../i18n";

export default function ComputerGroundingCard() {
  const grounding = createComputerGroundingController();
  const [expanded, setExpanded] = createSignal(false);

  const destinationLabel = () => {
    const c = grounding.config();
    if (!c.providerID || !c.modelID) return "";
    return `${c.providerID}/${c.modelID}`;
  };

  const savedModelMissing = () => {
    const key = grounding.selectedKey();
    if (!key) return false;
    return !grounding.modelChoices().some((item) => item.key === key);
  };

  return (
    <div class="rounded-xl bg-[var(--bg-inset)]/60 px-2.5 py-2 space-y-1.5">
      <div class="flex items-center justify-between gap-2">
        <button
          type="button"
          class="inline-flex min-w-0 items-center gap-1 text-[11.5px] font-medium text-[var(--text-secondary)] hover:text-[var(--text-primary)] cursor-pointer"
          aria-expanded={expanded()}
          onClick={() => setExpanded((prev) => !prev)}
        >
          <Show when={expanded()} fallback={<ChevronRight size={12} class="shrink-0" />}>
            <ChevronDown size={12} class="shrink-0" />
          </Show>
          <Crosshair size={12} class="shrink-0 text-[var(--accent-primary)]" />
          <span class="truncate">{t("computer.groundingTitle")}</span>
        </button>

        <input
          type="checkbox"
          role="switch"
          aria-label={t("computer.groundingTitle")}
          class="h-3.5 w-3.5 accent-[var(--accent-primary)] cursor-pointer disabled:opacity-40"
          checked={Boolean(grounding.config().enabled)}
          disabled={!grounding.loaded() || grounding.saving() || (!grounding.config().enabled && grounding.modelChoices().length === 0 && !grounding.selectedKey())}
          onChange={(e) => {
            const el = e.currentTarget;
            const want = el.checked;
            el.checked = Boolean(grounding.config().enabled);
            void grounding.setEnabled(want).then((ok) => {
              if (!ok) el.checked = Boolean(grounding.config().enabled);
            });
          }}
        />
      </div>

      <Show when={grounding.config().enabled && destinationLabel()}>
        <p class="text-[10.5px] leading-snug text-[var(--text-muted)] truncate" title={destinationLabel()}>
          {t("computer.groundingDestination", { target: destinationLabel() })}
        </p>
      </Show>

      <Show when={grounding.error()}>
        <p role="alert" class="text-[10.5px] text-[var(--danger-text)] break-words">
          {grounding.error()}
        </p>
      </Show>

      <Show when={expanded()}>
        <div class="space-y-2 pt-1 border-t border-[var(--border-subtle)]/50">
          <p class="text-[10.5px] leading-relaxed text-[var(--text-muted)]">
            {t("computer.groundingHint")}
          </p>

          <Show
            when={grounding.modelChoices().length > 0 || Boolean(grounding.selectedKey())}
            fallback={
              <p class="text-[10.5px] text-[var(--warn-text)]">
                {t("computer.groundingNoModels")}
              </p>
            }
          >
            <select
              class="w-full h-7 rounded-md border border-transparent bg-[var(--bg-panel)] px-2 text-[11px] text-[var(--text-primary)] outline-none focus:border-[var(--accent-border)]"
              aria-label={t("computer.groundingModelLabel")}
              value={grounding.selectedKey()}
              disabled={!grounding.loaded() || grounding.saving()}
              onChange={(e) => {
                const el = e.currentTarget;
                const want = el.value;
                void grounding.selectModel(want).then((ok) => {
                  if (!ok) el.value = grounding.selectedKey();
                });
              }}
            >
              <option value="" selected={grounding.selectedKey() === ""}>
                {t("computer.groundingSelectPlaceholder")}
              </option>
              <Show when={savedModelMissing()}>
                <option value={grounding.selectedKey()} selected>
                  {grounding.config().providerID} · {grounding.config().modelID}
                </option>
              </Show>
              <For each={grounding.modelChoices()}>
                {(item) => (
                  <option value={item.key} selected={item.key === grounding.selectedKey()}>
                    {item.providerName} · {item.modelName}
                  </option>
                )}
              </For>
            </select>
          </Show>

          <label class="flex items-center justify-between gap-2 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
            <span>{t("computer.groundingRefine")}</span>
            <input
              type="checkbox"
              role="switch"
              class="h-3.5 w-3.5 accent-[var(--accent-primary)] cursor-pointer"
              checked={Boolean(grounding.config().refine)}
              disabled={!grounding.loaded() || grounding.saving()}
              onChange={(e) => {
                const el = e.currentTarget;
                const want = el.checked;
                el.checked = Boolean(grounding.config().refine);
                void grounding.setRefine(want).then((ok) => {
                  if (!ok) el.checked = Boolean(grounding.config().refine);
                });
              }}
            />
          </label>
        </div>
      </Show>
    </div>
  );
}
