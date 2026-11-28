// web/src/components/timeline/ModeSwitcher.tsx
import { createEffect, createMemo, createSignal, For, onCleanup, Show } from "solid-js";
import { Presence } from "../motion/Presence";
import {
  Bot,
  Bug,
  Check,
  ChevronDown,
  Compass,
  Hammer,
  MessageCircleQuestion,
  ShieldAlert,
  Sparkles,
  Wrench,
} from "lucide-solid";
import { DEFAULT_AGENTS, setActiveAgent, workspace } from "../../store/workspace";
import type { AgentInfo } from "../../services/api";
import {
  isWorkSurface,
  resolveSurfacePrimaryModes,
  surfaceExtension,
} from "../layout/surface-extension";
import { locale, t } from "../../i18n";

function formatAgentLabel(agentOrName: AgentInfo | string): string {
  const name = typeof agentOrName === "string" ? agentOrName : agentOrName.name;
  if (!name) return "Agent";
  if (surfaceExtension.enabled && surfaceExtension.formatModeLabel) {
    const custom = surfaceExtension.formatModeLabel(name, locale());
    if (custom) return custom;
  }
  const lower = name.toLowerCase();
  if (lower === "build") return t("timeline.buildMode");
  if (lower === "plan") return t("timeline.planMode");
  if (lower === "ask") return t("timeline.askMode");
  if (lower === "debug") return t("timeline.debugMode");
  return name
    .split(/[-_]/)
    .map((w) => w.charAt(0).toUpperCase() + w.slice(1))
    .join(" ");
}

function modeIcon(name: string, size = 12) {
  if (surfaceExtension.enabled && surfaceExtension.renderModeIcon) {
    const extIcon = surfaceExtension.renderModeIcon(name, size);
    if (extIcon) return extIcon;
  }
  const lower = name.toLowerCase();
  if (lower === "build") return <Hammer size={size} class="shrink-0" />;
  if (lower === "plan") return <Compass size={size} class="shrink-0" />;
  if (lower === "ask") return <MessageCircleQuestion size={size} class="shrink-0" />;
  if (lower === "debug") return <Bug size={size} class="shrink-0" />;
  if (lower === "debugger" || lower === "fix") return <Wrench size={size} class="shrink-0" />;
  return <Sparkles size={size} class="shrink-0" />;
}

function modeBadge(name: string): string | null {
  const lower = name.toLowerCase();
  if (lower === "ask") return t("timeline.askModeBadge");
  return null;
}

export default function ModeSwitcher() {
  const [open, setOpen] = createSignal(false);
  let buttonRef: HTMLButtonElement | undefined;
  let menuRef: HTMLDivElement | undefined;

  const agents = createMemo(() => {
    const merged = resolveSurfacePrimaryModes(workspace.agents || []);
    if (isWorkSurface() && surfaceExtension.hideCodeComposerControls) {
      return merged.filter((a) => a.name.toLowerCase() !== "debug");
    }
    return merged;
  });
  const currentMode = () => {
    const raw = workspace.activeMode || "build";
    if (!surfaceExtension.enabled) {
      const matched = agents().find((a) => a.name.toLowerCase() === raw.toLowerCase());
      if (!matched && !DEFAULT_AGENTS.some((a) => a.name.toLowerCase() === raw.toLowerCase())) {
        return "build";
      }
    }
    return raw;
  };
  const currentAgent = createMemo(() =>
    agents().find((a) => a.name.toLowerCase() === currentMode().toLowerCase())
  );

  // Click outside listener
  createEffect(() => {
    if (!open()) return;
    const handleClick = (e: MouseEvent) => {
      const target = e.target as Node;
      if (
        menuRef &&
        !menuRef.contains(target) &&
        buttonRef &&
        !buttonRef.contains(target)
      ) {
        setOpen(false);
      }
    };
    window.addEventListener("pointerdown", handleClick);
    onCleanup(() => window.removeEventListener("pointerdown", handleClick));
  });

  const onSelectMode = (name: string) => {
    setActiveAgent(name);
    setOpen(false);
  };

  const cycleMode = () => {
    const list = agents();
    if (list.length <= 1) return;
    const currentIndex = list.findIndex((a) => a.name === currentMode());
    const nextIndex = (currentIndex + 1) % list.length;
    setActiveAgent(list[nextIndex].name);
  };

  const isDefaultBuild = () =>
    !isWorkSurface() && currentMode().toLowerCase() === "build";
  const currentModeLabel = () => formatAgentLabel(currentAgent() || currentMode());
  const modeTooltip = () => t("timeline.modeTooltip", { mode: currentModeLabel() });

  return (
    <div class="relative inline-block shrink-0">
      <button
        ref={buttonRef}
        type="button"
        onClick={() => setOpen((v) => !v)}
        class={`inline-flex h-7 shrink-0 items-center justify-center whitespace-nowrap rounded-lg transition-colors cursor-pointer select-none ${
          isDefaultBuild() ? "w-7" : "gap-1.5 px-2 text-[12px] font-medium"
        } ${
          open()
            ? "bg-[var(--accent-surface)] text-[var(--accent-primary)]"
            : currentMode() === "plan"
              ? "bg-[var(--violet-surface)] text-[var(--violet-text)] hover:brightness-105"
              : isDefaultBuild()
                ? "text-[var(--text-muted)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
                : "text-[var(--text-secondary)] hover:text-[var(--text-primary)] hover:bg-[var(--bg-hover)]"
        }`}
        title={modeTooltip()}
        aria-label={modeTooltip()}
      >
        <span
          class={`inline-flex shrink-0 ${
            isDefaultBuild() && !open() ? "" : "text-[var(--accent-primary)]"
          }`}
        >
          {modeIcon(currentMode(), isDefaultBuild() ? 14 : 12)}
        </span>
        <Show when={!isDefaultBuild()}>
          <span>{currentModeLabel()}</span>
          <ChevronDown
            size={11}
            class={`shrink-0 text-[var(--text-muted)] transition-transform duration-200 ${
              open() ? "rotate-180" : ""
            }`}
          />
        </Show>
      </button>

      {/* Floating Mode Switcher Popover */}
      <Presence when={open()}>
        {(state) => (
        <div
          ref={menuRef}
          data-state={state()}
          class="hoxi-popover absolute bottom-full left-0 mb-2 w-[270px] rounded-2xl border border-[var(--border-strong)] bg-[var(--bg-elevated)] p-1.5 shadow-xl z-50"
          style={{ "--hoxi-origin": "bottom left" }}
        >
          <div class="px-2.5 py-1.5 flex items-center justify-between border-b border-[var(--border-subtle)] mb-1">
            <span class="text-[11px] font-semibold uppercase tracking-wider text-[var(--text-faint)]">
              {t("timeline.agentModes")}
            </span>
          </div>

          <div class="space-y-1">
            <For each={agents()}>
              {(agent) => {
                const isSelected = () =>
                  agent.name.toLowerCase() === currentMode().toLowerCase();
                const badge = modeBadge(agent.name);
                const dedicatedModel = () => {
                  const m = workspace.globalConfig?.agent?.[agent.name]?.model;
                  return typeof m === "string" && m ? m : null;
                };

                return (
                  <button
                    type="button"
                    onClick={() => onSelectMode(agent.name)}
                    class={`w-full flex items-start gap-2.5 rounded-xl px-2.5 py-2 text-left transition-colors cursor-pointer ${
                      isSelected()
                        ? "bg-[var(--accent-surface)] text-[var(--text-primary)]"
                        : "text-[var(--text-secondary)] hover:bg-[var(--bg-hover)] hover:text-[var(--text-primary)]"
                    }`}
                  >
                    <div
                      class={`mt-0.5 p-1 rounded-lg shrink-0 ${
                        isSelected()
                          ? "bg-[var(--accent-primary)] text-[var(--accent-foreground)]"
                          : "bg-[var(--bg-inset)] text-[var(--text-muted)]"
                      }`}
                    >
                      {modeIcon(agent.name)}
                    </div>

                    <div class="flex-1 min-w-0">
                      <div class="flex items-center justify-between gap-1.5">
                        <span
                          class={`text-[12px] font-medium ${
                            isSelected() ? "text-[var(--accent-primary)] font-semibold" : ""
                          }`}
                        >
                          {formatAgentLabel(agent)}
                        </span>
                        <div class="flex items-center gap-1 shrink-0">
                          <Show when={dedicatedModel()}>
                            {(mKey) => (
                              <span
                                class="rounded bg-[var(--accent-surface)] px-1.5 py-[1px] font-mono text-[11px] text-[var(--accent-primary)] truncate max-w-[100px]"
                                title={mKey()}
                              >
                                {mKey().split("/").pop()}
                              </span>
                            )}
                          </Show>
                          <Show when={badge}>
                            <span
                              class={`rounded px-1.5 py-[1px] text-[11px] font-medium uppercase tracking-wider ${
                                agent.name === "plan"
                                  ? "bg-[var(--violet-surface)] text-[var(--violet-text)] border border-[var(--violet-border)]"
                                  : "bg-[var(--bg-inset)] text-[var(--text-muted)] border border-[var(--border-subtle)]"
                              }`}
                            >
                              {badge}
                            </span>
                          </Show>
                        </div>
                      </div>

                      <Show when={agent.description}>
                        <p class="mt-0.5 text-[11px] leading-snug text-[var(--text-muted)] line-clamp-2">
                          {(surfaceExtension.enabled &&
                            surfaceExtension.formatModeDescription?.(agent.name, locale())) ||
                            agent.description}
                        </p>
                      </Show>
                    </div>

                    <Show when={isSelected()}>
                      <Check size={14} class="shrink-0 text-[var(--accent-primary)] mt-1" />
                    </Show>
                  </button>
                );
              }}
            </For>
          </div>
        </div>
        )}
      </Presence>
    </div>
  );
}
