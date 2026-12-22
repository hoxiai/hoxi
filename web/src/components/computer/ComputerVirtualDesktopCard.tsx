import { createSignal, Show } from "solid-js";
import { Box, ChevronDown, ChevronRight, Hammer, Play, Square } from "lucide-solid";
import {
  createComputerVirtualDesktopController,
  type ComputerScope,
} from "../../store/workspace";
import { t } from "../../i18n";

export interface ComputerVirtualDesktopCardProps {
  scope: ComputerScope | null;
  onChanged?: () => void;
}

export default function ComputerVirtualDesktopCard(props: ComputerVirtualDesktopCardProps) {
  const vd = createComputerVirtualDesktopController(() => props.scope);
  const [expanded, setExpanded] = createSignal(false);

  const handleStart = async () => {
    await vd.start();
    props.onChanged?.();
  };

  const handleStop = async () => {
    await vd.stop();
    props.onChanged?.();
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
          <Box size={12} class="shrink-0 text-[var(--accent-primary)]" />
          <span class="truncate">{t("computer.virtualDesktopTitle")}</span>
        </button>

        <Show when={vd.status()}>
          {(info) => (
            <span
              class={`rounded px-1.5 py-0.5 text-[10px] font-medium shrink-0 ${
                info().active
                  ? "bg-[var(--ok-surface)] text-[var(--ok-text)]"
                  : info().available
                    ? "bg-[var(--bg-panel)] text-[var(--text-muted)]"
                    : "bg-[var(--warn-surface)] text-[var(--warn-text)]"
              }`}
            >
              {info().active
                ? t("computer.virtualDesktopActive")
                : info().available
                  ? (info().runtime || "OCI").toUpperCase()
                  : t("computer.virtualDesktopUnavailableShort")}
            </span>
          )}
        </Show>
      </div>

      <Show when={vd.error()}>
        <p role="alert" class="text-[10.5px] text-[var(--danger-text)] break-words">
          {vd.error()}
        </p>
      </Show>

      <Show when={expanded()}>
        <div class="space-y-2 pt-1 border-t border-[var(--border-subtle)]/50">
          <p class="text-[10.5px] leading-relaxed text-[var(--text-muted)]">
            {t("computer.virtualDesktopHint")}
          </p>

          <Show
            when={vd.status()?.available}
            fallback={
              <p class="text-[10.5px] text-[var(--warn-text)]">
                {t("computer.virtualDesktopNoRuntime")}
              </p>
            }
          >
            <Show
              when={vd.status()?.imageReady}
              fallback={
                <div class="space-y-1.5">
                  <p class="text-[10.5px] text-[var(--text-muted)]">
                    {t("computer.virtualDesktopImageMissing", {
                      image: vd.status()?.image ?? "hoxi-virtual-desktop:local",
                    })}
                  </p>
                  <button
                    type="button"
                    class="inline-flex items-center gap-1 rounded-md bg-[var(--accent-surface)] px-2 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
                    disabled={vd.building() || vd.busy()}
                    onClick={() => void vd.buildImage()}
                  >
                    <Hammer size={11} />
                    <span>
                      {t(
                        vd.building()
                          ? "computer.virtualDesktopBuilding"
                          : "computer.virtualDesktopBuildImage"
                      )}
                    </span>
                  </button>
                </div>
              }
            >
              <Show
                when={vd.status()?.active}
                fallback={
                  <div class="space-y-1.5">
                    <label class="flex items-center justify-between gap-2 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                      <span>{t("computer.virtualDesktopMountWorkspace")}</span>
                      <input
                        type="checkbox"
                        role="switch"
                        class="h-3.5 w-3.5 accent-[var(--accent-primary)] cursor-pointer"
                        checked={vd.mountWorkspace()}
                        disabled={vd.busy()}
                        onChange={(e) => vd.setMountWorkspace(e.currentTarget.checked)}
                      />
                    </label>
                    <Show when={vd.mountWorkspace()}>
                      <label class="flex items-center justify-between gap-2 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                        <span>{t("computer.virtualDesktopReadOnly")}</span>
                        <input
                          type="checkbox"
                          role="switch"
                          class="h-3.5 w-3.5 accent-[var(--accent-primary)] cursor-pointer"
                          checked={vd.workspaceReadOnly()}
                          disabled={vd.busy()}
                          onChange={(e) => vd.setWorkspaceReadOnly(e.currentTarget.checked)}
                        />
                      </label>
                    </Show>
                    <label class="flex items-center justify-between gap-2 text-[11px] text-[var(--text-secondary)] cursor-pointer select-none">
                      <span>{t("computer.virtualDesktopAllowNetwork")}</span>
                      <input
                        type="checkbox"
                        role="switch"
                        class="h-3.5 w-3.5 accent-[var(--accent-primary)] cursor-pointer"
                        checked={vd.allowNetwork()}
                        disabled={vd.busy()}
                        onChange={(e) => vd.setAllowNetwork(e.currentTarget.checked)}
                      />
                    </label>
                    <button
                      type="button"
                      class="inline-flex items-center gap-1 rounded-md bg-[var(--accent-surface)] px-2.5 py-1 text-[11px] font-medium text-[var(--accent-primary)] hover:opacity-90 disabled:opacity-40 cursor-pointer"
                      disabled={!props.scope || vd.busy()}
                      onClick={() => void handleStart()}
                    >
                      <Play size={11} />
                      <span>
                        {t(
                          vd.busy()
                            ? "computer.virtualDesktopStarting"
                            : "computer.virtualDesktopStart"
                        )}
                      </span>
                    </button>
                  </div>
                }
              >
                <div class="flex items-center justify-between gap-2">
                  <span class="font-mono text-[10.5px] text-[var(--text-muted)] truncate">
                    {vd.status()?.width ?? 1280}×{vd.status()?.height ?? 800} ·{" "}
                    {vd.status()?.networkDisabled
                      ? t("computer.virtualDesktopOffline")
                      : t("computer.virtualDesktopOnline")}
                  </span>
                  <button
                    type="button"
                    class="inline-flex items-center gap-1 rounded-md bg-[var(--danger-surface)] px-2 py-1 text-[11px] font-medium text-[var(--danger-text)] hover:opacity-90 disabled:opacity-40 cursor-pointer shrink-0"
                    disabled={vd.busy()}
                    onClick={() => void handleStop()}
                  >
                    <Square size={9} class="fill-current" />
                    <span>{t("computer.virtualDesktopStop")}</span>
                  </button>
                </div>
              </Show>
            </Show>
          </Show>
        </div>
      </Show>
    </div>
  );
}
